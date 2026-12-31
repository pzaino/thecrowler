package common

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeJSONNumberTokenPolicy(t *testing.T) {
	largeDigits := "1" + strings.Repeat("0", 17999)
	tests := []struct {
		name       string
		token      string
		wantString bool
	}{
		{name: "zero", token: "0"},
		{name: "negative zero", token: "-0"},
		{name: "zero fraction", token: "-0.0"},
		{name: "zero ordinary exponent", token: "0e10"},
		{name: "zero huge exponent", token: "0e9999999999", wantString: true},
		{name: "zero huge negative exponent", token: "0e-20000", wantString: true},
		{name: "negative zero huge negative exponent", token: "-0e-20000", wantString: true},
		{name: "positive integer", token: "42"},
		{name: "negative integer", token: "-42"},
		{name: "ordinary fraction", token: "0.1"},
		{name: "exact decimal fraction", token: "12.5"},
		{name: "max safe integer", token: "9007199254740991"},
		{name: "two to fifty three", token: "9007199254740992"},
		{name: "unsafe integer", token: "9007199254740993", wantString: true},
		{name: "two to fifty three plus two", token: "9007199254740994"},
		{name: "negative unsafe integer", token: "-9007199254740993", wantString: true},
		{name: "odd large identifier", token: "18119920003820391", wantString: true},
		{name: "even large identifier not aligned", token: "3399890918314978290", wantString: true},
		{name: "power of ten offset identifier", token: "1000000000000000100", wantString: true},
		{name: "exponent integral unsafe", token: "9007199254740993e0", wantString: true},
		{name: "decimal integral unsafe", token: "18119920003820391.0", wantString: true},
		{name: "high precision fraction", token: "0.123456789012345678901", wantString: true},
		{name: "overflow exponent", token: "1e400", wantString: true},
		{name: "underflow exponent", token: "1e-400", wantString: true},
		{name: "huge positive exponent", token: "1e2147483647", wantString: true},
		{name: "huge negative exponent", token: "1e-2147483647", wantString: true},
		{name: "huge negative signed exponent", token: "-1e999999999999999999999999", wantString: true},
		{name: "huge digit integer", token: largeDigits, wantString: true},
		{name: "fraction with trailing zero remains ordinary", token: "12.50"},
		{name: "exponent integral safe", token: "9007199254740992e0"},
		{name: "negative exponent integral safe", token: "1.25e2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeJSONNumberToken(tt.token)
			if err != nil {
				t.Fatalf("NormalizeJSONNumberToken(%q) error = %v", tt.token, err)
			}
			if tt.wantString {
				asString, ok := got.(string)
				if !ok {
					t.Fatalf("NormalizeJSONNumberToken(%q) = %T(%v), want string", tt.token, got, got)
				}
				if asString != tt.token {
					t.Fatalf("string value = %q, want exact original token %q", asString, tt.token)
				}
				return
			}
			asNumber, ok := got.(json.Number)
			if !ok {
				t.Fatalf("NormalizeJSONNumberToken(%q) = %T(%v), want json.Number", tt.token, got, got)
			}
			if asNumber.String() != tt.token {
				t.Fatalf("json.Number token = %q, want exact original token %q", asNumber.String(), tt.token)
			}
		})
	}
}

func TestNormalizeJSONNumberTokenRejectsInvalidTokens(t *testing.T) {
	for _, token := range []string{"", "+1", "01", "-01", ".5", "1.", "1e", "1e+", "--1", "1 2", "0x10", "Infinity", "NaN", "- 1", "1.2.3"} {
		if value, err := NormalizeJSONNumberToken(token); err == nil {
			t.Fatalf("NormalizeJSONNumberToken(%q) = %#v, want error", token, value)
		}
	}
}

func TestNormalizeJSONValuePreservesNativeAndNestedTypes(t *testing.T) {
	safeInt, err := NormalizeJSONValue(int64(42))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := safeInt.(int64); !ok || got != 42 {
		t.Fatalf("safe int normalization = %T(%v), want int64(42)", safeInt, safeInt)
	}
	unsafeInt, err := NormalizeJSONValue(int64(9007199254740993))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := unsafeInt.(string); !ok || got != "9007199254740993" {
		t.Fatalf("unsafe int normalization = %T(%v), want exact string", unsafeInt, unsafeInt)
	}
	safeUint, err := NormalizeJSONValue(uint64(12))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := safeUint.(uint64); !ok || got != 12 {
		t.Fatalf("safe uint normalization = %T(%v), want uint64(12)", safeUint, safeUint)
	}
	unsafeUint, err := NormalizeJSONValue(uint64(18119920003820391))
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := unsafeUint.(string); !ok || got != "18119920003820391" {
		t.Fatalf("unsafe uint normalization = %T(%v), want exact string", unsafeUint, unsafeUint)
	}

	type holder struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	normalized, err := NormalizeJSONValue(holder{ID: 9007199254740993, Name: "kept"})
	if err != nil {
		t.Fatal(err)
	}
	object := normalized.(map[string]any)
	if object["id"] != "9007199254740993" || object["name"] != "kept" {
		t.Fatalf("struct normalization = %#v", object)
	}

	reflected := map[string]any{
		"nested": []any{
			int(42),
			int64(9007199254740993),
			json.Number("0.123456789012345678901"),
			"0012345",
			nil,
			true,
			[]any{},
		},
	}
	normalized, err = NormalizeJSONValue(reflected)
	if err != nil {
		t.Fatal(err)
	}
	items := normalized.(map[string]any)["nested"].([]any)
	if items[0] != int(42) {
		t.Fatalf("nested safe int = %#v", items[0])
	}
	if items[1] != "9007199254740993" {
		t.Fatalf("nested unsafe int = %#v", items[1])
	}
	if items[2] != "0.123456789012345678901" {
		t.Fatalf("nested unsafe number = %#v", items[2])
	}
	if items[3] != "0012345" {
		t.Fatalf("leading zero identifier changed: %#v", items[3])
	}
	if items[4] != nil || items[5] != true {
		t.Fatalf("null/bool changed: %#v %#v", items[4], items[5])
	}
	if arr, ok := items[6].([]any); !ok || len(arr) != 0 {
		t.Fatalf("empty array changed: %#v", items[6])
	}
}

func TestDecodeJSONUseNumberPreservesNestedPrecisionAndStrings(t *testing.T) {
	input := `{
		"zero": 0,
		"negzero": -0,
		"small": 42,
		"fraction": 0.1,
		"unsafe": 18119920003820391,
		"unsafe_decimal": 18119920003820391.0,
		"unsafe_exp": 9007199254740993e0,
		"huge": 1e400,
		"tiny": 1e-400,
		"precise_fraction": 0.123456789012345678901,
		"quoted_id": "18119920003820391",
		"leading_zero_id": "0012345",
		"nested": {"ids": [9007199254740993, "9007199254740993", null, true, {}]},
		"empty": []
	}`
	decoded, err := DecodeJSONStringUseNumber(input)
	if err != nil {
		t.Fatal(err)
	}
	object := decoded.(map[string]any)
	if _, ok := object["zero"].(json.Number); !ok {
		t.Fatalf("zero type = %T", object["zero"])
	}
	if object["negzero"].(json.Number).String() != "-0" {
		t.Fatalf("negative zero token = %#v", object["negzero"])
	}
	if object["small"].(json.Number).String() != "42" || object["fraction"].(json.Number).String() != "0.1" {
		t.Fatalf("safe numbers changed: %#v %#v", object["small"], object["fraction"])
	}
	for key, want := range map[string]string{
		"unsafe":           "18119920003820391",
		"unsafe_decimal":   "18119920003820391.0",
		"unsafe_exp":       "9007199254740993e0",
		"huge":             "1e400",
		"tiny":             "1e-400",
		"precise_fraction": "0.123456789012345678901",
	} {
		if got, ok := object[key].(string); !ok || got != want {
			t.Fatalf("%s = %T(%v), want exact %q", key, object[key], object[key], want)
		}
	}
	if object["quoted_id"] != "18119920003820391" || object["leading_zero_id"] != "0012345" {
		t.Fatalf("string values changed: %#v %#v", object["quoted_id"], object["leading_zero_id"])
	}
	nested := object["nested"].(map[string]any)["ids"].([]any)
	if nested[0] != "9007199254740993" || nested[1] != "9007199254740993" || nested[2] != nil || nested[3] != true {
		t.Fatalf("nested values = %#v", nested)
	}
	if arr, ok := object["empty"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("empty array = %#v", object["empty"])
	}

	normalized, err := NormalizeJSONDocument([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(normalized) {
		t.Fatalf("normalized document is not valid JSON: %s", normalized)
	}
	var roundTrip map[string]any
	if err := json.Unmarshal(normalized, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if roundTrip["unsafe"] != "18119920003820391" {
		t.Fatalf("marshaled unsafe identifier = %#v", roundTrip["unsafe"])
	}
}

func TestLegacyJSONMapHelpersKeepSafeFloatsAndStringifyUnsafeNumbers(t *testing.T) {
	result, err := JSONStrToMap(`{"age":30,"id":18119920003820391,"quote":"18119920003820391","nested":{"ratio":0.1,"big":9007199254740993}}`)
	if err != nil {
		t.Fatal(err)
	}
	if result["age"] != float64(30) {
		t.Fatalf("age = %T(%v), want float64(30)", result["age"], result["age"])
	}
	if result["id"] != "18119920003820391" {
		t.Fatalf("id = %T(%v), want string", result["id"], result["id"])
	}
	if result["quote"] != "18119920003820391" {
		t.Fatalf("quoted id changed: %#v", result["quote"])
	}
	nested := result["nested"].(map[string]any)
	if nested["ratio"] != float64(0.1) || nested["big"] != "9007199254740993" {
		t.Fatalf("nested map = %#v", nested)
	}

	converted := ConvertStringToMap(`{"age":30,"id":18119920003820391}`)
	if converted["age"] != float64(30) || converted["id"] != "18119920003820391" {
		t.Fatalf("ConvertStringToMap = %#v", converted)
	}
}

func TestNormalizeJSONNumberTokenDecimalSerializationEquivalence(t *testing.T) {
	tests := []struct {
		name       string
		token      string
		wantString bool
	}{
		{name: "exact integer but unstable decimal serialization", token: "18119920003820392", wantString: true},
		{name: "negative exact integer unstable serialization", token: "-18119920003820392", wantString: true},
		{name: "decimal notation unstable serialization", token: "18119920003820392.0", wantString: true},
		{name: "exponent notation unstable serialization", token: "18119920003820392e0", wantString: true},
		{name: "exact integer serialization changes digits", token: "1000000000000000128", wantString: true},
		{name: "uint64 max exact integer unstable serialization", token: "18446744073709549568", wantString: true},
		{name: "max safe integer", token: "9007199254740991"},
		{name: "two to fifty three", token: "9007199254740992"},
		{name: "unsafe integer", token: "9007199254740993", wantString: true},
		{name: "two to fifty three plus two", token: "9007199254740994"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeJSONNumberToken(tt.token)
			if err != nil {
				t.Fatalf("NormalizeJSONNumberToken(%q) error = %v", tt.token, err)
			}
			if tt.wantString {
				asString, ok := got.(string)
				if !ok || asString != tt.token {
					t.Fatalf("NormalizeJSONNumberToken(%q) = %T(%v), want exact string", tt.token, got, got)
				}
				return
			}
			asNumber, ok := got.(json.Number)
			if !ok || asNumber.String() != tt.token {
				t.Fatalf("NormalizeJSONNumberToken(%q) = %T(%v), want json.Number with original token", tt.token, got, got)
			}
		})
	}
}

func TestNormalizeJSONNumberTokenNativeIntegerSerializationEquivalence(t *testing.T) {
	tests := []struct {
		name       string
		value      any
		wantString string
	}{
		{name: "int64 unstable", value: int64(18119920003820392), wantString: "18119920003820392"},
		{name: "negative int64 unstable", value: int64(-18119920003820392), wantString: "-18119920003820392"},
		{name: "int64 changed decimal", value: int64(1000000000000000128), wantString: "1000000000000000128"},
		{name: "uint64 unstable", value: uint64(18446744073709549568), wantString: "18446744073709549568"},
		{name: "int64 unsafe odd", value: int64(9007199254740993), wantString: "9007199254740993"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeJSONValue(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			if text, ok := got.(string); !ok || text != tt.wantString {
				t.Fatalf("NormalizeJSONValue(%T(%v)) = %T(%v), want exact string %q", tt.value, tt.value, got, got, tt.wantString)
			}
		})
	}
	for _, tt := range []struct {
		name  string
		value any
	}{
		{name: "int64 safe max", value: int64(9007199254740991)},
		{name: "int64 safe power", value: int64(9007199254740992)},
		{name: "uint64 safe even", value: uint64(9007199254740994)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeJSONValue(tt.value)
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.value {
				t.Fatalf("NormalizeJSONValue(%T(%v)) = %T(%v), want original value", tt.value, tt.value, got, got)
			}
		})
	}
}

func TestNormalizeJSONNumberTokenPostgreSQLJSONBCompatibility(t *testing.T) {
	longFraction := "1." + strings.Repeat("0", 20000)
	longZeroFraction := "0." + strings.Repeat("0", 20000)
	canonicalCancel := "1" + strings.Repeat("0", 20000) + "e-20000"
	boundaryFromExponent := "1" + strings.Repeat("0", 16383) + "e-16383"
	boundaryOverExponent := "1" + strings.Repeat("0", 16384) + "e-16384"
	tests := []struct {
		name       string
		token      string
		wantString bool
	}{
		{name: "zero", token: "0"},
		{name: "negative zero", token: "-0"},
		{name: "zero decimal", token: "0.0"},
		{name: "zero ordinary exponent", token: "0e10"},
		{name: "zero negative ordinary exponent", token: "0e-10"},
		{name: "zero huge positive exponent", token: "0e9999999999", wantString: true},
		{name: "zero negative extreme exponent", token: "0e-20000", wantString: true},
		{name: "negative zero negative extreme exponent", token: "-0e-20000", wantString: true},
		{name: "long fraction trailing zeros", token: longFraction, wantString: true},
		{name: "long zero fraction", token: longZeroFraction, wantString: true},
		{name: "mathematically canceling exponent and coefficient", token: canonicalCancel, wantString: true},
		{name: "scale boundary accepted", token: "0." + strings.Repeat("0", 16383)},
		{name: "scale boundary plus one", token: "0." + strings.Repeat("0", 16384), wantString: true},
		{name: "negative exponent scale boundary", token: "0e-16383"},
		{name: "negative exponent scale boundary plus one", token: "0e-16384", wantString: true},
		{name: "fraction scale boundary accepted", token: "1." + strings.Repeat("0", 16383)},
		{name: "fraction scale boundary plus one", token: "1." + strings.Repeat("0", 16384), wantString: true},
		{name: "canceling exponent scale boundary accepted", token: boundaryFromExponent},
		{name: "canceling exponent scale boundary plus one", token: boundaryOverExponent, wantString: true},
		{name: "zero exponent boundary accepted", token: "0e1073741823"},
		{name: "zero exponent boundary plus one", token: "0e1073741824", wantString: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NormalizeJSONNumberToken(tt.token)
			if err != nil {
				t.Fatalf("NormalizeJSONNumberToken error = %v", err)
			}
			if tt.wantString {
				text, ok := got.(string)
				if !ok || text != tt.token {
					t.Fatalf("got %T len=%d, want exact string len=%d", got, len(tt.token), len(tt.token))
				}
				return
			}
			number, ok := got.(json.Number)
			if !ok || number.String() != tt.token {
				t.Fatalf("got %T, want json.Number with original token", got)
			}
		})
	}
}

func TestNormalizeJSONValueForRuntimePreservesUnsafeNativeIntegersAndStrings(t *testing.T) {
	type specialObject struct{ Value int64 }
	special := &specialObject{Value: 18119920003820392}
	value := map[string]any{
		"id":         int64(18119920003820392),
		"uint_id":    uint64(18446744073709549568),
		"json_id":    json.Number("18119920003820392"),
		"small":      int64(42),
		"fraction":   json.Number("0.1"),
		"quoted":     "18119920003820392",
		"leading":    "00123",
		"json_small": json.Number("42"),
		"nested":     []any{json.Number("18119920003820392"), json.Number("42")},
		"labels":     []string{"product", "0021"},
		"special":    special,
	}
	normalized := NormalizeJSONValueForRuntime(value).(map[string]any)
	if normalized["id"] != "18119920003820392" {
		t.Fatalf("id = %T(%v), want exact string", normalized["id"], normalized["id"])
	}
	if normalized["uint_id"] != "18446744073709549568" {
		t.Fatalf("uint_id = %T(%v), want exact string", normalized["uint_id"], normalized["uint_id"])
	}
	if normalized["json_id"] != "18119920003820392" {
		t.Fatalf("json_id = %T(%v), want exact string", normalized["json_id"], normalized["json_id"])
	}
	if normalized["small"] != float64(42) || normalized["fraction"] != float64(0.1) || normalized["json_small"] != float64(42) {
		t.Fatalf("safe numbers = %#v %#v %#v", normalized["small"], normalized["fraction"], normalized["json_small"])
	}
	if normalized["quoted"] != "18119920003820392" || normalized["leading"] != "00123" {
		t.Fatalf("strings changed: %#v %#v", normalized["quoted"], normalized["leading"])
	}
	nested := normalized["nested"].([]any)
	if nested[0] != "18119920003820392" || nested[1] != float64(42) {
		t.Fatalf("nested = %#v", nested)
	}
	labels, ok := normalized["labels"].([]string)
	if !ok || len(labels) != 2 || labels[0] != "product" || labels[1] != "0021" {
		t.Fatalf("labels = %#v", normalized["labels"])
	}
	if normalized["special"] != special {
		t.Fatalf("special Go object changed: %#v", normalized["special"])
	}
}

func TestJSONNumberExtremeSafeExponentCanonicalSerialization(t *testing.T) {
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	overBoundary := "1" + strings.Repeat("0", 16384) + "e-16384"
	negativeBoundary := "-" + boundary
	fractionalBoundary := "15" + strings.Repeat("0", 16382) + "e-16383"
	tenthBoundary := "1" + strings.Repeat("0", 16382) + "e-16383"
	tests := []struct {
		name      string
		token     string
		wantWire  string
		wantValue float64
	}{
		{name: "boundary", token: boundary, wantWire: "1", wantValue: 1},
		{name: "negative boundary", token: negativeBoundary, wantWire: "-1", wantValue: -1},
		{name: "fractional boundary", token: fractionalBoundary, wantWire: "1.5", wantValue: 1.5},
		{name: "negative fractional boundary", token: "-" + fractionalBoundary, wantWire: "-1.5", wantValue: -1.5},
		{name: "non-integral coefficient boundary", token: "1234" + strings.Repeat("0", 16380) + "e-16383", wantWire: "1.234", wantValue: 1.234},
		{name: "tenth boundary", token: tenthBoundary, wantWire: "0.1", wantValue: 0.1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			normalized, err := NormalizeJSONNumberToken(tt.token)
			if err != nil {
				t.Fatalf("NormalizeJSONNumberToken error = %v", err)
			}
			number, ok := normalized.(json.Number)
			if !ok || number.String() != tt.token {
				t.Fatalf("normalized = %T, want original-token json.Number", normalized)
			}
			value, err := JSONNumberFloat64(number)
			if err != nil || value != tt.wantValue {
				t.Fatalf("JSONNumberFloat64 = %v, %v; want %v", value, err, tt.wantValue)
			}
			if wire := JSONNumberForEncoding(number); wire.String() != tt.wantWire {
				t.Fatalf("JSONNumberForEncoding = %q, want %q", wire.String(), tt.wantWire)
			}
			normalizedNumber, err := NormalizeJSONNumber(number)
			if err != nil {
				t.Fatalf("NormalizeJSONNumber error = %v", err)
			}
			wireNumber, ok := normalizedNumber.(json.Number)
			if !ok || wireNumber.String() != tt.wantWire {
				t.Fatalf("NormalizeJSONNumber = %T(%v), want json.Number(%q)", normalizedNumber, normalizedNumber, tt.wantWire)
			}
			normalizedValue, err := NormalizeJSONValue(number)
			if err != nil {
				t.Fatalf("NormalizeJSONValue error = %v", err)
			}
			directRaw, err := json.Marshal(normalizedValue)
			if err != nil {
				t.Fatalf("marshal normalized value: %v", err)
			}
			if string(directRaw) != tt.wantWire {
				t.Fatalf("direct marshaled normalized value = %s, want %s", directRaw, tt.wantWire)
			}
			var directDecoded any
			if err := json.Unmarshal(directRaw, &directDecoded); err != nil {
				t.Fatalf("ordinary decode direct normalized value: %v", err)
			}
			if directDecoded != tt.wantValue {
				t.Fatalf("direct normalized value decoded = %T(%v), want %v", directDecoded, directDecoded, tt.wantValue)
			}

			prepared := PrepareJSONValueForEncoding(map[string]any{"value": number})
			raw, err := json.Marshal(prepared)
			if err != nil {
				t.Fatalf("marshal prepared value: %v", err)
			}
			if string(raw) != `{"value":`+tt.wantWire+`}` {
				t.Fatalf("prepared JSON = %s, want canonical wire token", raw)
			}
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("ordinary decode prepared JSON: %v", err)
			}
			if decoded["value"] != tt.wantValue {
				t.Fatalf("ordinary decoded value = %T(%v), want %v", decoded["value"], decoded["value"], tt.wantValue)
			}

			document := []byte(`{"value":` + tt.token + `}`)
			normalizedDocument, err := NormalizeJSONDocument(document)
			if err != nil {
				t.Fatalf("NormalizeJSONDocument error = %v", err)
			}
			if string(normalizedDocument) != `{"value":`+tt.wantWire+`}` {
				t.Fatalf("normalized document = %s, want canonical wire token", normalizedDocument)
			}
			var documentDecoded map[string]any
			if err := json.Unmarshal(normalizedDocument, &documentDecoded); err != nil {
				t.Fatalf("ordinary decode normalized document: %v", err)
			}
			if documentDecoded["value"] != tt.wantValue {
				t.Fatalf("normalized document decoded = %T(%v), want %v", documentDecoded["value"], documentDecoded["value"], tt.wantValue)
			}
			repeated, err := NormalizeJSONDocument(normalizedDocument)
			if err != nil {
				t.Fatalf("repeated NormalizeJSONDocument error = %v", err)
			}
			if string(repeated) != string(normalizedDocument) {
				t.Fatalf("repeated normalization changed document: %s -> %s", normalizedDocument, repeated)
			}
			var repeatedDecoded map[string]any
			if err := json.Unmarshal(repeated, &repeatedDecoded); err != nil {
				t.Fatalf("ordinary decode repeated document: %v", err)
			}
			if repeatedDecoded["value"] != tt.wantValue {
				t.Fatalf("repeated document decoded = %T(%v), want %v", repeatedDecoded["value"], repeatedDecoded["value"], tt.wantValue)
			}
			decodedUseNumber, err := DecodeJSONUseNumber(document)
			if err != nil {
				t.Fatalf("DecodeJSONUseNumber error = %v", err)
			}
			decodedNumber, ok := decodedUseNumber.(map[string]any)["value"].(json.Number)
			if !ok || decodedNumber.String() != tt.wantWire {
				t.Fatalf("DecodeJSONUseNumber value = %T(%v), want json.Number(%q)", decodedUseNumber.(map[string]any)["value"], decodedUseNumber.(map[string]any)["value"], tt.wantWire)
			}
			converted := ConvertMapToJSON(map[string]interface{}{"value": number})
			if string(converted) != `{"value":`+tt.wantWire+`}` {
				t.Fatalf("ConvertMapToJSON = %s, want canonical wire token", converted)
			}
			convertedMap, err := JSONStrToMap(string(document))
			if err != nil {
				t.Fatalf("JSONStrToMap error = %v", err)
			}
			if convertedMap["value"] != tt.wantValue {
				t.Fatalf("JSONStrToMap value = %T(%v), want %v", convertedMap["value"], convertedMap["value"], tt.wantValue)
			}
		})
	}

	t.Run("scale boundary plus one stays exact string", func(t *testing.T) {
		normalized, err := NormalizeJSONNumberToken(overBoundary)
		if err != nil {
			t.Fatal(err)
		}
		if text, ok := normalized.(string); !ok || text != overBoundary {
			t.Fatalf("normalized = %T, want exact original string", normalized)
		}
		document, err := NormalizeJSONDocument([]byte(`{"value":` + overBoundary + `}`))
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal(document, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["value"] != overBoundary {
			t.Fatalf("decoded over-boundary value = %T(len=%d), want exact string", decoded["value"], len(overBoundary))
		}
	})

	t.Run("unsafe token is not canonicalized", func(t *testing.T) {
		unsafe := json.Number("18119920003820391")
		if got := JSONNumberForEncoding(unsafe); got != unsafe {
			t.Fatalf("JSONNumberForEncoding(unsafe) = %q, want unchanged", got.String())
		}
		if _, err := JSONNumberFloat64(unsafe); err == nil {
			t.Fatal("JSONNumberFloat64 accepted unsafe identifier")
		}
	})
}

func TestJSONNumberForEncodingPreservesCompatibleSpellings(t *testing.T) {
	zeroBoundary := "0." + strings.Repeat("0", 16383)
	fractionBoundary := "1." + strings.Repeat("0", 16383)
	tokens := []string{
		"0",
		"-0",
		"42",
		"0.1",
		"12.50",
		"1.25e2",
		"9007199254740992e0",
		zeroBoundary,
		fractionBoundary,
		"0e-16383",
	}
	for _, token := range tokens {
		if got := normalizedJSONNumberTokenForTest(t, token); got != token {
			t.Fatalf("normalized token = %q, want %q", got, token)
		}
		number := json.Number(token)
		if got := JSONNumberForEncoding(number); got != number {
			t.Fatalf("JSONNumberForEncoding(%q) = %q, want unchanged", token, got.String())
		}
		document, err := NormalizeJSONDocument([]byte(`{"value":` + token + `}`))
		if err != nil {
			t.Fatalf("NormalizeJSONDocument(%q): %v", token, err)
		}
		if !strings.Contains(string(document), `"value":`+token) {
			t.Fatalf("normalized document for %q changed compatible spelling: %s", token, document)
		}
	}
}

func TestJSONNumberForEncodingPreservesZeroScaleBoundaryThroughOrdinaryDecode(t *testing.T) {
	zeroBoundary := "0." + strings.Repeat("0", 16383)
	document, err := NormalizeJSONDocument([]byte(`{"zero":` + zeroBoundary + `,"ordinary":0.1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(document), zeroBoundary) {
		t.Fatalf("zero scale boundary token was reformatted: len=%d", len(document))
	}
	var decoded map[string]any
	if err := json.Unmarshal(document, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["zero"] != float64(0) || decoded["ordinary"] != float64(0.1) {
		t.Fatalf("decoded values = %#v", decoded)
	}
}

func normalizedJSONNumberTokenForTest(t *testing.T, token string) string {
	t.Helper()
	got, err := NormalizeJSONNumberToken(token)
	if err != nil {
		t.Fatalf("NormalizeJSONNumberToken(%q): %v", token, err)
	}
	number, ok := got.(json.Number)
	if !ok {
		t.Fatalf("NormalizeJSONNumberToken(%q) = %T, want json.Number", token, got)
	}
	return number.String()
}

func TestNormalizeJSONValueForRuntimeConvertsExtremeSafeExponentTokens(t *testing.T) {
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	overBoundary := "1" + strings.Repeat("0", 16384) + "e-16384"
	fractional := "15" + strings.Repeat("0", 16382) + "e-16383"
	value := map[string]any{
		"boundary":          json.Number(boundary),
		"negative":          json.Number("-" + boundary),
		"fractional":        json.Number(fractional),
		"safe_fraction":     json.Number("1." + strings.Repeat("0", 16383)),
		"zero_boundary":     json.Number("0." + strings.Repeat("0", 16383)),
		"unsafe":            json.Number("18119920003820391"),
		"over":              json.Number(overBoundary),
		"nested_boundary":   []any{json.Number(boundary)},
		"ordinary_fraction": json.Number("0.1"),
	}
	normalized := NormalizeJSONValueForRuntime(value).(map[string]any)
	if normalized["boundary"] != float64(1) || normalized["negative"] != float64(-1) ||
		normalized["fractional"] != float64(1.5) || normalized["safe_fraction"] != float64(1) ||
		normalized["zero_boundary"] != float64(0) || normalized["ordinary_fraction"] != float64(0.1) {
		t.Fatalf("runtime numeric values = %#v", normalized)
	}
	if normalized["unsafe"] != "18119920003820391" || normalized["over"] != overBoundary {
		t.Fatalf("runtime unsafe values = %#v %#v", normalized["unsafe"], normalized["over"])
	}
	nested := normalized["nested_boundary"].([]any)
	if nested[0] != float64(1) {
		t.Fatalf("runtime nested boundary = %#v", nested[0])
	}
}

func TestDecodeJSONUseNumberStrictDocumentBoundariesAndPrecision(t *testing.T) {
	valid := `{"integer":42,"fraction":0.1,"large":18119920003820391,"extreme":1` + strings.Repeat("0", 16383) + `e-16383,"quoted":"18119920003820391","leading_zero":"00123"}`
	decoded, err := DecodeJSONStringUseNumber(valid + " \n\t")
	if err != nil {
		t.Fatalf("DecodeJSONUseNumber valid document with trailing whitespace: %v", err)
	}
	object := decoded.(map[string]interface{})
	if number, ok := object["integer"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("integer = %T(%v), want json.Number(42)", object["integer"], object["integer"])
	}
	if number, ok := object["fraction"].(json.Number); !ok || number.String() != "0.1" {
		t.Fatalf("fraction = %T(%v), want json.Number(0.1)", object["fraction"], object["fraction"])
	}
	if object["large"] != "18119920003820391" || object["quoted"] != "18119920003820391" ||
		object["leading_zero"] != "00123" {
		t.Fatalf("precision/string values = %#v", object)
	}
	if number, ok := object["extreme"].(json.Number); !ok || number.String() != "1" {
		t.Fatalf("extreme exponent = %T(%v), want canonical json.Number(1)", object["extreme"], object["extreme"])
	}

	invalid := []string{
		``,
		`{"unterminated":`,
		`{"missing_value":,"ok":true}`,
		`{"value":42} trailing`,
		`{"value":42}{"second":1}`,
		`{"value":42} null`,
		`[1, 2, ]`,
		`{"bad_number":01}`,
	}
	for _, input := range invalid {
		if value, err := DecodeJSONUseNumber([]byte(input)); err == nil {
			t.Fatalf("DecodeJSONUseNumber(%q) = %#v, want error", input, value)
		}
		if value, err := DecodeJSONStringUseNumber(input); err == nil {
			t.Fatalf("DecodeJSONStringUseNumber(%q) = %#v, want error", input, value)
		}
	}
}
