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
	"encoding/json"
	"fmt"
	"reflect"
)

// NormalizeJSONValueForRuntime prepares an unstructured Go/JSON value for a
// scripting runtime such as the embedded JavaScript engine.
//
// The shared numerical compatibility policy is applied first. Values proven
// safe for binary64 and decimal serialization are converted to float64 for
// JavaScript Number compatibility; unsafe identifiers are preserved as exact
// strings so they can never be silently rounded into a JavaScript Number.
//
// Only JSON-like containers (string-keyed maps, slices/arrays and interfaces)
// are traversed. Other Go values, such as structs, pointers, functions and
// special runtime objects, are returned unchanged. Existing string values are
// never reparsed as JSON.
func NormalizeJSONValueForRuntime(value any) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case json.Number:
		return runtimeScalarValue(typed)
	case string, bool:
		return typed
	case []byte:
		// Preserve binary/byte data and special runtime slices as-is.
		return typed
	case map[string]any:
		if typed == nil {
			return typed
		}
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			out[key] = NormalizeJSONValueForRuntime(item)
		}
		return out
	case []any:
		if typed == nil {
			return typed
		}
		out := make([]any, len(typed))
		for index, item := range typed {
			out[index] = NormalizeJSONValueForRuntime(item)
		}
		return out
	default:
		return normalizeRuntimeReflectedValue(reflect.ValueOf(value))
	}
}

func runtimeScalarValue(value any) any {
	switch typed := value.(type) {
	case nil:
		return nil
	case string:
		return typed
	case bool:
		return typed
	case json.Number:
		normalized, err := NormalizeJSONNumber(typed)
		if err != nil {
			return typed.String()
		}
		if text, ok := normalized.(json.Number); ok {
			if parsed, parseErr := text.Float64(); parseErr == nil {
				return parsed
			}
			return text.String()
		}
		return normalized
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64, uintptr,
		float32, float64:
		rv := reflect.ValueOf(typed)
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			text := fmt.Sprintf("%d", rv.Int())
			normalized, err := NormalizeJSONNumberToken(text)
			if err != nil {
				return typed
			}
			if unsafe, ok := normalized.(string); ok {
				return unsafe
			}
			return float64(rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			text := fmt.Sprintf("%d", rv.Uint())
			normalized, err := NormalizeJSONNumberToken(text)
			if err != nil {
				return typed
			}
			if unsafe, ok := normalized.(string); ok {
				return unsafe
			}
			return float64(rv.Uint())
		case reflect.Float32, reflect.Float64:
			return rv.Float()
		}
		return typed
	default:
		// Named numeric types and other scalar aliases.
		normalized, err := NormalizeJSONValue(value)
		if err != nil {
			return value
		}
		if text, ok := normalized.(string); ok {
			return text
		}
		rv := reflect.ValueOf(normalized)
		if !rv.IsValid() {
			return nil
		}
		switch rv.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return float64(rv.Int())
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			return float64(rv.Uint())
		case reflect.Float32, reflect.Float64:
			return rv.Float()
		default:
			return normalized
		}
	}
}

func normalizeRuntimeReflectedValue(value reflect.Value) any {
	if !value.IsValid() {
		return nil
	}
	switch value.Kind() {
	case reflect.Interface:
		if value.IsNil() {
			return nil
		}
		return NormalizeJSONValueForRuntime(value.Elem().Interface())
	case reflect.Pointer:
		// Preserve pointers to special Go-backed runtime objects.
		return value.Interface()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Bool, reflect.String:
		return runtimeScalarValue(value.Interface())
	case reflect.Map:
		if value.IsNil() {
			return value.Interface()
		}
		if value.Type().Key().Kind() != reflect.String {
			// Leave special runtime maps with non-string keys untouched.
			return value.Interface()
		}
		mapType := value.Type()
		elemType := mapType.Elem()
		keys := make([]reflect.Value, 0, value.Len())
		normalized := make([]any, 0, value.Len())
		preserveType := true
		iterator := value.MapRange()
		for iterator.Next() {
			keys = append(keys, iterator.Key())
			item := NormalizeJSONValueForRuntime(iterator.Value().Interface())
			normalized = append(normalized, item)
			if item == nil {
				switch elemType.Kind() {
				case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
				default:
					preserveType = false
				}
			} else if !reflect.TypeOf(item).AssignableTo(elemType) {
				preserveType = false
			}
		}
		if preserveType {
			// Preserve named map types (for example http.Header or CrowlerMeta)
			// when every normalized value remains assignable to the element type.
			out := reflect.MakeMapWithSize(mapType, len(keys))
			for index, key := range keys {
				item := normalized[index]
				var itemValue reflect.Value
				if item == nil {
					itemValue = reflect.Zero(elemType)
				} else {
					itemValue = reflect.ValueOf(item)
				}
				out.SetMapIndex(key, itemValue)
			}
			return out.Interface()
		}
		out := make(map[string]any, len(keys))
		for index, key := range keys {
			out[key.String()] = normalized[index]
		}
		return out
	case reflect.Slice, reflect.Array:
		if value.Kind() == reflect.Slice && value.IsNil() {
			return value.Interface()
		}
		elemKind := value.Type().Elem().Kind()
		if elemKind == reflect.Uint8 || elemKind == reflect.String {
			// Preserve byte slices and string slices (including query/header
			// values and crowler_meta object_type labels).
			return value.Interface()
		}
		out := make([]any, value.Len())
		for index := 0; index < value.Len(); index++ {
			out[index] = NormalizeJSONValueForRuntime(value.Index(index).Interface())
		}
		return out
	default:
		// Preserve structs, functions, channels and other special Go objects.
		return value.Interface()
	}
}
