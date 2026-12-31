// Copyright 2026 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package common

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
)

// Numerical compatibility policy
//
// The CROWler persists and transports unstructured JSON documents whose
// numerical values are frequently identifiers supplied by external systems.
// A Go float64 (IEEE-754 binary64) represents all integers up to 2^53 exactly
// and has a limited number of decimal significant digits, so decoding such
// documents into float64 silently rounds larger identifiers.
//
// This package therefore applies one shared policy to externally supplied
// JSON numbers:
//
//   - A number that is exactly representable as an IEEE-754 binary64 value is
//     kept as a JSON number. The original token is retained via json.Number.
//     A narrow serialization exception canonicalizes extreme but safe
//     exponent-canceling spellings whose very long integer coefficient exceeds
//     ordinary JSON decoders' reliable digit window, so consumers do not
//     truncate them to a different value.
//   - An integral value must satisfy both exact binary64 integer equality (the
//     decimal integer is compared against the exact rational value of the
//     parsed float64) and decimal serialization equivalence:
//     strconv.FormatFloat(value, 'f', -1, 64) must equal the canonical decimal
//     integer text. Exact binary64 representability alone is not sufficient:
//     some exact integers have a shortest decimal serialization that differs
//     from their original token digits when formatted or persisted by another
//     consumer.
//   - A non-integral value is kept numeric only when its decimal value equals
//     the canonical shortest decimal representation of the parsed float64
//     (decimal round-trip equivalence). Ordinary values such as 0.1 therefore
//     remain numeric, while a high-precision decimal that would round is
//     preserved as text.
//   - Values that overflow or underflow binary64 are preserved as their exact
//     original token text so that no precision is lost.
//   - Tokens that PostgreSQL JSONB numeric storage would reject or overflow are
//     also preserved as exact strings before any zero stripping. The check is
//     applied to the original representation (scale, integral magnitude and
//     zero-token exponent limits) so ordinary zeros and decimals remain
//     numeric while extreme representations such as 0e9999999999, 0e-20000 or
//     long zero fractions do not fail persistence on PostgreSQL.
//   - When a value is converted to text, the original token text is used
//     verbatim (for example 18119920003820391.0 stays
//     "18119920003820391.0", not a reformatted equivalent).
//
// The implementation is deliberately bounded. Exponents are parsed with
// saturation, no big integer is constructed unless the canonical integer has
// at most 309 decimal digits (the maximum finite float64 magnitude), and
// comparison of fractions is textual after decimal canonicalization. Hostile
// exponents such as 1e1000000000 therefore cannot trigger unbounded allocation.

const (
	// maxJSONExponentMagnitude bounds exponent arithmetic. Larger magnitudes
	// saturate, which is sufficient to classify them as overflow/underflow
	// and PostgreSQL-incompatible.
	maxJSONExponentMagnitude int64 = 2_000_000_000
	// maxFloat64IntegralDigits is the maximum number of decimal digits in
	// the largest finite binary64 value (1.7976931348623157e308).
	maxFloat64IntegralDigits = 309
	// maxFloat64DecimalDigits is the maximum number of significant decimal
	// digits in a shortest round-trip binary64 representation.
	maxFloat64DecimalDigits = 17
	// maxPortableJSONIntegerDigits is the number of original integer
	// coefficient digits that ordinary JSON decoders using Go's legacy
	// decimal conversion buffer (800 digits) can decode reliably. Larger
	// integer coefficients with a compensating exponent are emitted in their
	// bounded canonical spelling when serialized.
	maxPortableJSONIntegerDigits = 800
	// PostgreSQL JSONB numeric input limits. PostgreSQL stores JSON numbers as
	// numeric values that support at most 131072 digits before the decimal point
	// and 16383 digits after it. The parser also rejects zero-token exponents
	// above 2^30-1. Tokens outside these original-representation limits must be
	// preserved as exact JSON strings rather than retained as numeric tokens.
	pgNumericMaxScale          int64 = 16383
	pgNumericMaxIntegralDigits int64 = 131072
	pgNumericMaxZeroExponent   int64 = 1073741823
)

type canonicalJSONNumber struct {
	negative          bool
	zero              bool
	digits            string // canonical coefficient without leading/trailing zeroes
	exp10             int64  // saturated base-10 exponent applied to digits
	rawIntegerDigits  int    // original integer coefficient digit count
	rawFracDigits     int    // original fraction digit count (before canonicalization)
	rawExponent       int64  // original signed exponent (saturated at maxJSONExponentMagnitude)
	exponentSaturated bool   // original exponent magnitude exceeded maxJSONExponentMagnitude
}

type analyzedJSONNumber struct {
	safe      bool
	value     float64
	wireToken string
}

// NormalizeJSONNumber applies the numerical compatibility policy to a decoded
// json.Number. Safe values are returned as json.Number; compatible tokens keep
// their original spelling while extreme safe tokens use the canonical wire
// spelling so ordinary JSON marshaling of the normalized value is portable.
// Unsafe values are returned as their exact original token string.
func NormalizeJSONNumber(number json.Number) (any, error) {
	analyzed, err := analyzeJSONNumberToken(number.String())
	if err != nil {
		return nil, err
	}
	if !analyzed.safe {
		return number.String(), nil
	}
	return json.Number(analyzed.wireToken), nil
}

// NormalizeJSONNumberToken validates a JSON number token and either returns
// json.Number(token) when it is exactly safe for binary64 consumers or the
// exact token string when converting it to a binary64 number would lose
// information. Invalid JSON number syntax is rejected with an error.
//
// This token-level classifier retains the original spelling of safe tokens.
// NormalizeJSONNumber, NormalizeJSONValue and DecodeJSONUseNumber apply the
// narrow canonical spelling exception for extreme exponent-canceling
// representations that ordinary JSON decoders can truncate, and
// JSONNumberForEncoding (or PrepareJSONValueForEncoding) applies the same
// exception at serialization boundaries.
func NormalizeJSONNumberToken(token string) (any, error) {
	analyzed, err := analyzeJSONNumberToken(token)
	if err != nil {
		return nil, err
	}
	if analyzed.safe {
		return json.Number(token), nil
	}
	return token, nil
}

// JSONNumberForEncoding returns the json.Number spelling to emit in a JSON
// document. Safe numbers retain their original token unless the original
// integer coefficient exceeds the portable decoding bound, in which case the
// bounded canonical decimal spelling is used so ordinary JSON consumers decode
// the same mathematical value. Unsafe and invalid numbers are returned
// unchanged.
func JSONNumberForEncoding(number json.Number) json.Number {
	analyzed, err := analyzeJSONNumberToken(number.String())
	if err != nil || !analyzed.safe {
		return number
	}
	return json.Number(analyzed.wireToken)
}

// PrepareJSONValueForEncoding recursively applies JSONNumberForEncoding to
// JSON-like containers without changing other Go types or values. Containers
// are copied only when at least one nested number changes spelling.
func PrepareJSONValueForEncoding(value any) any {
	prepared, _ := prepareJSONValueForEncoding(value)
	return prepared
}

func prepareJSONValueForEncoding(value any) (any, bool) {
	switch typed := value.(type) {
	case json.Number:
		wire := JSONNumberForEncoding(typed)
		return wire, wire != typed
	case map[string]any:
		if typed == nil {
			return typed, false
		}
		var prepared map[string]any
		for key, item := range typed {
			clean, changed := prepareJSONValueForEncoding(item)
			if !changed {
				continue
			}
			if prepared == nil {
				prepared = make(map[string]any, len(typed))
				for existingKey, existingItem := range typed {
					prepared[existingKey] = existingItem
				}
			}
			prepared[key] = clean
		}
		if prepared == nil {
			return typed, false
		}
		return prepared, true
	case []any:
		if typed == nil {
			return typed, false
		}
		var prepared []any
		for index, item := range typed {
			clean, changed := prepareJSONValueForEncoding(item)
			if !changed {
				continue
			}
			if prepared == nil {
				prepared = make([]any, len(typed))
				copy(prepared, typed)
			}
			prepared[index] = clean
		}
		if prepared == nil {
			return typed, false
		}
		return prepared, true
	case []map[string]any:
		if typed == nil {
			return typed, false
		}
		var prepared []map[string]any
		for index, item := range typed {
			clean, changed := prepareJSONValueForEncoding(item)
			if !changed {
				continue
			}
			if prepared == nil {
				prepared = make([]map[string]any, len(typed))
				copy(prepared, typed)
			}
			prepared[index] = clean.(map[string]any)
		}
		if prepared == nil {
			return typed, false
		}
		return prepared, true
	default:
		return value, false
	}
}

// JSONNumberFloat64 converts a JSON number to float64 through the shared
// numerical compatibility policy using its bounded canonical representation.
// It returns an error for invalid, unsafe or non-representable tokens instead
// of reparsing the original token with a potentially lossy conversion.
func JSONNumberFloat64(number json.Number) (float64, error) {
	analyzed, err := analyzeJSONNumberToken(number.String())
	if err != nil {
		return 0, err
	}
	if !analyzed.safe {
		return 0, fmt.Errorf("JSON number %q is not safely representable as float64", number.String())
	}
	return analyzed.value, nil
}

func analyzeJSONNumberToken(token string) (analyzedJSONNumber, error) {
	canonical, err := parseCanonicalJSONNumber(token)
	if err != nil {
		return analyzedJSONNumber{}, err
	}
	if !canonical.postgresNumericCompatible() {
		return analyzedJSONNumber{wireToken: token}, nil
	}
	if canonical.zero {
		value := 0.0
		if canonical.negative {
			value = math.Copysign(0, -1)
		}
		return analyzedJSONNumber{safe: true, value: value, wireToken: token}, nil
	}
	if canonical.exp10 >= 0 {
		value, integer, ok := canonical.exactIntegralFloat64()
		if !ok {
			return analyzedJSONNumber{wireToken: token}, nil
		}
		wireToken := token
		if canonical.requiresPortableCanonicalSpelling() {
			wireToken = integer.String()
		}
		return analyzedJSONNumber{safe: true, value: value, wireToken: wireToken}, nil
	}

	value, shortest, ok := canonical.exactFractionalFloat64()
	if !ok {
		return analyzedJSONNumber{wireToken: token}, nil
	}
	wireToken := token
	if canonical.requiresPortableCanonicalSpelling() {
		wireToken = shortest
	}
	return analyzedJSONNumber{safe: true, value: value, wireToken: wireToken}, nil
}

func (n canonicalJSONNumber) requiresPortableCanonicalSpelling() bool {
	return n.rawIntegerDigits > maxPortableJSONIntegerDigits
}

func (n canonicalJSONNumber) exactIntegralFloat64() (float64, *big.Int, bool) {
	if !canonicalIntegralFitsFloat64(n) {
		return 0, nil, false
	}
	integer, err := n.toBigInt()
	if err != nil {
		return 0, nil, false
	}
	// Convert the bounded canonical big.Int (at most 309 digits) directly to
	// float64, never reparsing the potentially huge original token spelling.
	value, _ := integer.Float64()
	if math.IsNaN(value) || math.IsInf(value, 0) || value == 0 {
		return 0, nil, false
	}
	if math.Trunc(value) != value {
		return 0, nil, false
	}
	exact := new(big.Rat).SetFloat64(value)
	if exact == nil ||
		!exact.IsInt() ||
		exact.Num().Cmp(integer) != 0 ||
		strconv.FormatFloat(value, 'f', -1, 64) != integer.String() {
		return 0, nil, false
	}
	return value, integer, true
}

func (n canonicalJSONNumber) exactFractionalFloat64() (float64, string, bool) {
	if len(n.digits) > maxFloat64DecimalDigits {
		return 0, "", false
	}
	// Parse a short scientific form built from the bounded canonical digits
	// and exponent rather than the potentially huge original token.
	value, err := strconv.ParseFloat(n.canonicalScientificToken(), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) || value == 0 {
		return 0, "", false
	}
	shortest := strconv.FormatFloat(value, 'g', -1, 64)
	other, err := parseCanonicalJSONNumber(shortest)
	if err != nil || !n.equal(other) {
		return 0, "", false
	}
	return value, shortest, true
}

func (n canonicalJSONNumber) canonicalScientificToken() string {
	var builder strings.Builder
	if n.negative {
		builder.WriteByte('-')
	}
	builder.WriteString(n.digits)
	builder.WriteByte('e')
	builder.WriteString(strconv.FormatInt(n.exp10, 10))
	return builder.String()
}

// postgresNumericCompatible reports whether the original numeric token can be
// persisted as a PostgreSQL JSONB numeric value without overflow or rejection.
// The checks are intentionally based on the original representation before
// insignificant zeroes are stripped: PostgreSQL rejects tokens such as
// "1.000...000" (more than 16383 fractional digits) and
// "1000...000e-20000" (effective scale > 16383) even when their mathematical
// value is an ordinary integer.
func (n canonicalJSONNumber) postgresNumericCompatible() bool {
	if n.exponentSaturated {
		return false
	}
	scale := int64(n.rawFracDigits) - n.rawExponent
	if scale > pgNumericMaxScale {
		return false
	}
	if n.zero {
		return n.rawExponent <= pgNumericMaxZeroExponent
	}
	magnitude := int64(len(n.digits)) - 1 + n.exp10
	return magnitude <= pgNumericMaxIntegralDigits-1
}

func canonicalIntegralFitsFloat64(number canonicalJSONNumber) bool {
	if number.exp10 > maxFloat64IntegralDigits {
		return false
	}
	totalDigits := int64(len(number.digits)) + number.exp10
	return totalDigits > 0 && totalDigits <= maxFloat64IntegralDigits
}

func (n canonicalJSONNumber) toBigInt() (*big.Int, error) {
	text := n.digits + strings.Repeat("0", int(n.exp10))
	value, ok := new(big.Int).SetString(text, 10)
	if !ok {
		return nil, errors.New("invalid decimal integer")
	}
	if n.negative {
		value.Neg(value)
	}
	return value, nil
}

func (n canonicalJSONNumber) equal(other canonicalJSONNumber) bool {
	if n.zero || other.zero {
		return n.zero && other.zero
	}
	return n.negative == other.negative && n.digits == other.digits && n.exp10 == other.exp10
}

func parseCanonicalJSONNumber(token string) (canonicalJSONNumber, error) {
	if token == "" {
		return canonicalJSONNumber{}, errors.New("empty JSON number")
	}
	index := 0
	negative := false
	if token[index] == '-' {
		negative = true
		index++
		if index >= len(token) {
			return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q", token)
		}
	}
	if token[index] == '+' {
		return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q", token)
	}

	intStart := index
	if token[index] == '0' {
		index++
		if index < len(token) && token[index] >= '0' && token[index] <= '9' {
			return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q: leading zero", token)
		}
	} else if token[index] >= '1' && token[index] <= '9' {
		for index < len(token) && token[index] >= '0' && token[index] <= '9' {
			index++
		}
	} else {
		return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q", token)
	}
	intDigits := token[intStart:index]

	fracDigits := ""
	if index < len(token) && token[index] == '.' {
		index++
		fracStart := index
		for index < len(token) && token[index] >= '0' && token[index] <= '9' {
			index++
		}
		if fracStart == index {
			return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q: missing fraction digits", token)
		}
		fracDigits = token[fracStart:index]
	}

	var exponent int64
	exponentSaturated := false
	if index < len(token) && (token[index] == 'e' || token[index] == 'E') {
		index++
		expNegative := false
		if index < len(token) && (token[index] == '+' || token[index] == '-') {
			expNegative = token[index] == '-'
			index++
		}
		if index >= len(token) || token[index] < '0' || token[index] > '9' {
			return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q: missing exponent digits", token)
		}
		for index < len(token) && token[index] >= '0' && token[index] <= '9' {
			digit := int64(token[index] - '0')
			if exponentSaturated {
				index++
				continue
			}
			if exponent > (maxJSONExponentMagnitude-digit)/10 {
				exponent = maxJSONExponentMagnitude
				exponentSaturated = true
			} else {
				exponent = exponent*10 + digit
			}
			index++
		}
		if expNegative {
			exponent = -exponent
		}
	}
	if index != len(token) {
		return canonicalJSONNumber{}, fmt.Errorf("invalid JSON number %q", token)
	}

	allDigits := intDigits + fracDigits
	rawFracDigits := len(fracDigits)
	exp10 := saturatedSub(exponent, int64(rawFracDigits))

	trimmedLeading := strings.TrimLeft(allDigits, "0")
	if trimmedLeading == "" {
		return canonicalJSONNumber{
			negative:          negative,
			zero:              true,
			rawIntegerDigits:  len(intDigits),
			rawFracDigits:     rawFracDigits,
			rawExponent:       exponent,
			exponentSaturated: exponentSaturated,
		}, nil
	}
	trimmedTrailing := strings.TrimRight(trimmedLeading, "0")
	trailingZeros := int64(len(trimmedLeading) - len(trimmedTrailing))
	exp10 = saturatedAdd(exp10, trailingZeros)
	return canonicalJSONNumber{
		negative:          negative,
		digits:            trimmedTrailing,
		exp10:             exp10,
		rawIntegerDigits:  len(intDigits),
		rawFracDigits:     rawFracDigits,
		rawExponent:       exponent,
		exponentSaturated: exponentSaturated,
	}, nil
}

func saturatedAdd(a, b int64) int64 {
	if b > 0 && a > maxJSONExponentMagnitude-b {
		return maxJSONExponentMagnitude
	}
	if b < 0 && a < -maxJSONExponentMagnitude-b {
		return -maxJSONExponentMagnitude
	}
	return a + b
}

func saturatedSub(a, b int64) int64 {
	if b > maxJSONExponentMagnitude {
		b = maxJSONExponentMagnitude
	}
	if b < 0 && a > maxJSONExponentMagnitude+b {
		return maxJSONExponentMagnitude
	}
	if b > 0 && a < -maxJSONExponentMagnitude+b {
		return -maxJSONExponentMagnitude
	}
	return a - b
}

// NormalizeJSONValue recursively applies the numerical compatibility policy
// to unstructured Go values. Ordinary representable numbers stay numeric,
// unsafe numbers become exact strings, and native Go integer types are also
// checked (safe values keep their original Go type). Valid JSON encoded in
// json.RawMessage is decoded with UseNumber and normalized; invalid raw bytes
// are left as their textual value.
func NormalizeJSONValue(value any) (any, error) {
	switch typed := value.(type) {
	case nil:
		return nil, nil
	case json.Number:
		return NormalizeJSONNumber(typed)
	case string:
		return typed, nil
	case bool:
		return typed, nil
	case json.RawMessage:
		if len(bytes.TrimSpace(typed)) == 0 {
			return "", nil
		}
		decoded, err := DecodeJSONUseNumber(typed)
		if err != nil {
			return string(typed), nil
		}
		return decoded, nil
	case *json.RawMessage:
		if typed == nil {
			return nil, nil
		}
		return NormalizeJSONValue(json.RawMessage(*typed))
	case []byte:
		return string(typed), nil
	case *string:
		if typed == nil {
			return nil, nil
		}
		return *typed, nil
	case int:
		return normalizeNativeInteger(strconv.FormatInt(int64(typed), 10), typed)
	case int8:
		return normalizeNativeInteger(strconv.FormatInt(int64(typed), 10), typed)
	case int16:
		return normalizeNativeInteger(strconv.FormatInt(int64(typed), 10), typed)
	case int32:
		return normalizeNativeInteger(strconv.FormatInt(int64(typed), 10), typed)
	case int64:
		return normalizeNativeInteger(strconv.FormatInt(typed, 10), typed)
	case uint:
		return normalizeNativeInteger(strconv.FormatUint(uint64(typed), 10), typed)
	case uint8:
		return normalizeNativeInteger(strconv.FormatUint(uint64(typed), 10), typed)
	case uint16:
		return normalizeNativeInteger(strconv.FormatUint(uint64(typed), 10), typed)
	case uint32:
		return normalizeNativeInteger(strconv.FormatUint(uint64(typed), 10), typed)
	case uint64:
		return normalizeNativeInteger(strconv.FormatUint(typed, 10), typed)
	case uintptr:
		return normalizeNativeInteger(strconv.FormatUint(uint64(typed), 10), typed)
	case float32:
		if math.IsNaN(float64(typed)) || math.IsInf(float64(typed), 0) {
			return nil, nil
		}
		return typed, nil
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return nil, nil
		}
		return typed, nil
	case map[string]any:
		normalized := make(map[string]any, len(typed))
		for key, item := range typed {
			value, err := NormalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			normalized[key] = value
		}
		return normalized, nil
	case []any:
		normalized := make([]any, len(typed))
		for index, item := range typed {
			value, err := NormalizeJSONValue(item)
			if err != nil {
				return nil, err
			}
			normalized[index] = value
		}
		return normalized, nil
	case map[string]string:
		normalized := make(map[string]any, len(typed))
		for key, item := range typed {
			normalized[key] = item
		}
		return normalized, nil
	case []string:
		normalized := make([]any, len(typed))
		for index, item := range typed {
			normalized[index] = item
		}
		return normalized, nil
	default:
		return normalizeReflectedJSONValue(reflect.ValueOf(value))
	}
}

func normalizeNativeInteger(token string, original any) (any, error) {
	normalized, err := NormalizeJSONNumberToken(token)
	if err != nil {
		return nil, err
	}
	if _, ok := normalized.(json.Number); ok {
		return original, nil
	}
	return normalized, nil
}

func normalizeReflectedJSONValue(value reflect.Value) (any, error) {
	if !value.IsValid() {
		return nil, nil
	}
	switch value.Kind() {
	case reflect.Interface, reflect.Pointer:
		if value.IsNil() {
			return nil, nil
		}
		return NormalizeJSONValue(value.Elem().Interface())
	case reflect.String:
		if number, ok := value.Interface().(json.Number); ok {
			return NormalizeJSONNumber(number)
		}
		return value.String(), nil
	case reflect.Bool:
		return value.Bool(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		original := value.Interface()
		return normalizeNativeInteger(strconv.FormatInt(value.Int(), 10), original)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		original := value.Interface()
		return normalizeNativeInteger(strconv.FormatUint(value.Uint(), 10), original)
	case reflect.Float32:
		number := value.Float()
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, nil
		}
		return value.Interface(), nil
	case reflect.Float64:
		number := value.Float()
		if math.IsNaN(number) || math.IsInf(number, 0) {
			return nil, nil
		}
		return number, nil
	case reflect.Map:
		if value.Type().Key().Kind() == reflect.String {
			normalized := make(map[string]any, value.Len())
			iterator := value.MapRange()
			for iterator.Next() {
				item, err := NormalizeJSONValue(iterator.Value().Interface())
				if err != nil {
					return nil, err
				}
				normalized[iterator.Key().String()] = item
			}
			return normalized, nil
		}
		return normalizeViaJSONEncoding(value.Interface())
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return []any{}, nil
		}
		if value.Type().Elem().Kind() == reflect.Uint8 {
			// json.Marshal encodes byte slices as base64 strings. Preserve that
			// contract while still normalizing named string/byte values.
			if value.Kind() == reflect.Slice {
				return value.Interface(), nil
			}
		}
		normalized := make([]any, value.Len())
		for index := 0; index < value.Len(); index++ {
			item, err := NormalizeJSONValue(value.Index(index).Interface())
			if err != nil {
				return nil, err
			}
			normalized[index] = item
		}
		return normalized, nil
	default:
		// Structs and named scalar/special types are normalized through their
		// JSON representation so custom MarshalJSON and field tags stay intact
		// while embedded large integers still follow the shared policy.
		return normalizeViaJSONEncoding(value.Interface())
	}
}

func normalizeViaJSONEncoding(value any) (any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return DecodeJSONUseNumber(raw)
}

// DecodeJSONUseNumber decodes a single JSON document with json.Decoder.UseNumber
// and applies NormalizeJSONValue recursively. Trailing non-whitespace content
// is rejected.
func DecodeJSONUseNumber(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	return NormalizeJSONValue(decoded)
}

// DecodeJSONStringUseNumber is DecodeJSONUseNumber for string input.
func DecodeJSONStringUseNumber(data string) (any, error) {
	return DecodeJSONUseNumber([]byte(data))
}

// NormalizeJSONNumbers is an alias for NormalizeJSONValue.
func NormalizeJSONNumbers(value any) (any, error) {
	return NormalizeJSONValue(value)
}

// DecodeJSONDocument is an alias for DecodeJSONUseNumber.
func DecodeJSONDocument(data []byte) (any, error) {
	return DecodeJSONUseNumber(data)
}

// NormalizeJSONDocument decodes a JSON document with UseNumber, applies the
// numerical compatibility policy, and re-encodes it. Ordinary representable
// numbers remain JSON numbers and unsafe numerical tokens become exact JSON
// strings.
func NormalizeJSONDocument(data []byte) ([]byte, error) {
	decoded, err := DecodeJSONUseNumber(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(PrepareJSONValueForEncoding(decoded))
}

// NormalizeJSONDocumentString is NormalizeJSONDocument for string input.
func NormalizeJSONDocumentString(data string) (string, error) {
	normalized, err := NormalizeJSONDocument([]byte(data))
	if err != nil {
		return "", err
	}
	return string(normalized), nil
}

// CanonicalizeJSONDocumentForEncoding applies the narrow JSON wire spelling
// exception to safe extreme json.Number tokens in a JSON document without
// changing other tokens or converting unsafe numbers to strings. It is used at
// raw JSON readback boundaries where historical stored tokens must otherwise be
// preserved.
func CanonicalizeJSONDocumentForEncoding(data []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multiple JSON values")
		}
		return nil, err
	}
	prepared, changed := prepareJSONValueForEncoding(decoded)
	if !changed {
		return data, nil
	}
	return json.Marshal(prepared)
}

// NormalizeJSONBytes is an alias for NormalizeJSONDocument.
func NormalizeJSONBytes(data []byte) ([]byte, error) {
	return NormalizeJSONDocument(data)
}

func legacyJSONMapValue(value any) any {
	switch typed := value.(type) {
	case json.Number:
		number, err := JSONNumberFloat64(typed)
		if err != nil {
			return typed.String()
		}
		return number
	case map[string]any:
		for key, item := range typed {
			typed[key] = legacyJSONMapValue(item)
		}
		return typed
	case []any:
		for index, item := range typed {
			typed[index] = legacyJSONMapValue(item)
		}
		return typed
	default:
		return value
	}
}
