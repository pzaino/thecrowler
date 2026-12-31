package crawler

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestScraperRuntimeAdapterParamsWithPageInfoSeparatesXHRFromJSONData(t *testing.T) {
	pageInfo := &PageInfo{ScrapedData: []ScrapedItem{
		{"title": "collected"},
		{"xhr": []map[string]interface{}{{"url": "https://example.test/api"}}},
	}}
	adapter := &scraperRuntimeAdapter{pageInfo: pageInfo}

	params := adapter.paramsWithPageInfo(
		map[string]interface{}{"json_data": map[string]interface{}{"existing": true, "xhr": []interface{}{map[string]interface{}{"url": "https://example.test/param"}}}},
		[]byte(`{"rule":"value","xhr":[{"url":"https://example.test/rule"}]}`),
	)
	jsonData, ok := params["json_data"].(map[string]interface{})
	if !ok {
		t.Fatalf("json_data type = %T, want map[string]interface{}", params["json_data"])
	}
	if jsonData["existing"] != true || jsonData["rule"] != "value" || jsonData["title"] != "collected" {
		t.Fatalf("json_data did not preserve existing/rule/collected values: %#v", jsonData)
	}
	if _, exists := jsonData["xhr"]; exists {
		t.Fatalf("json_data should not contain xhr: %#v", jsonData["xhr"])
	}
	xhr, ok := params["xhr"].([]interface{})
	if !ok || len(xhr) != 3 {
		t.Fatalf("xhr = %#v, want collected, parameter, and rule XHR entries", params["xhr"])
	}
	wantURLs := []string{"https://example.test/api", "https://example.test/param", "https://example.test/rule"}
	for i, want := range wantURLs {
		entry, ok := xhr[i].(map[string]interface{})
		if !ok || entry["url"] != want {
			t.Fatalf("xhr[%d] = %#v, want URL %q", i, xhr[i], want)
		}
	}
}

func TestScraperRuntimeAdapterParamsWithPageInfoProtectsUnsafeNumbers(t *testing.T) {
	type specialRuntimeValue struct{ marker string }
	special := &specialRuntimeValue{marker: "unchanged"}
	pageInfo := &PageInfo{ScrapedData: []ScrapedItem{{
		"id":      json.Number("18119920003820392"),
		"small":   json.Number("42"),
		"quoted":  "18119920003820392",
		"leading": "00123",
		"items":   []interface{}{json.Number("9007199254740993"), "1234"},
	}}}
	adapter := &scraperRuntimeAdapter{pageInfo: pageInfo}
	params := adapter.paramsWithPageInfo(map[string]interface{}{
		"native_id": int64(18119920003820392),
		"special":   special,
	}, []byte(`{"rule_id":9007199254740993,"small":42,"explicit":"00123"}`))

	jsonData, ok := params["json_data"].(map[string]interface{})
	if !ok {
		t.Fatalf("json_data type = %T, want map", params["json_data"])
	}
	if jsonData["id"] != "18119920003820392" || jsonData["small"] != float64(42) ||
		jsonData["rule_id"] != "9007199254740993" || jsonData["quoted"] != "18119920003820392" ||
		jsonData["leading"] != "00123" || jsonData["explicit"] != "00123" {
		t.Fatalf("json_data = %#v", jsonData)
	}
	items, ok := jsonData["items"].([]interface{})
	if !ok || len(items) != 2 || items[0] != "9007199254740993" || items[1] != "1234" {
		t.Fatalf("json_data.items = %#v", jsonData["items"])
	}
	if params["native_id"] != "18119920003820392" {
		t.Fatalf("native_id = %T(%v), want exact string", params["native_id"], params["native_id"])
	}
	if params["special"] != special {
		t.Fatalf("special runtime object changed: %#v", params["special"])
	}
}

func TestScraperRuntimeAdapterParamsWithPageInfoEncapsulatesCollectedVariables(t *testing.T) {
	pageInfo := &PageInfo{ScrapedData: []ScrapedItem{{
		"apostrophe":   "O'Reilly",
		"double_quote": `say "hello"`,
		"backslash":    `C:\path\to\file`,
		"kv_literal":   "{{test_key}}",
		"env_literal":  "${TEST_VARIABLE}",
		"nested": map[string]interface{}{
			"kv":    "{{test_key}}",
			"env":   "${TEST_VARIABLE}",
			"quote": `nested "quoted"`,
		},
		"array": []interface{}{
			"{{test_key}}",
			"${TEST_VARIABLE}",
			`back\slash`,
		},
		"plugin_name": "collected-plugin-name",
		"parameters":  map[string]interface{}{"value": "{{test_key}}"},
		"json_data":   "{{test_key}}",
		"XhR":         []map[string]interface{}{{"body": "{{test_key}}", "env": "${TEST_VARIABLE}"}},
	}}}
	adapter := &scraperRuntimeAdapter{pageInfo: pageInfo}
	params := adapter.paramsWithPageInfo(
		map[string]interface{}{
			"explicit": "  {{explicit_key}}  ",
			"literal":  "O'Reilly",
		},
		[]byte(`{"data_kv":"{{test_key}}","data_nested":{"env":"${TEST_VARIABLE}"},"XHR":{"body":"${TEST_VARIABLE}"}}`),
	)

	jsonData, ok := params["json_data"].(map[string]interface{})
	if !ok {
		t.Fatalf("json_data type = %T, want map[string]interface{}", params["json_data"])
	}
	for key, want := range map[string]interface{}{
		"apostrophe":   "O'Reilly",
		"double_quote": `say "hello"`,
		"backslash":    `C:\path\to\file`,
		"kv_literal":   "{{test_key}}",
		"env_literal":  "${TEST_VARIABLE}",
		"plugin_name":  "collected-plugin-name",
		"json_data":    "{{test_key}}",
		"data_kv":      "{{test_key}}",
	} {
		if got := jsonData[key]; got != want {
			t.Fatalf("json_data[%q] = %T(%v), want %T(%v)", key, got, got, want, want)
		}
	}
	nested, ok := jsonData["nested"].(map[string]interface{})
	if !ok || nested["kv"] != "{{test_key}}" || nested["env"] != "${TEST_VARIABLE}" || nested["quote"] != `nested "quoted"` {
		t.Fatalf("json_data.nested = %#v", jsonData["nested"])
	}
	dataNested, ok := jsonData["data_nested"].(map[string]interface{})
	if !ok || dataNested["env"] != "${TEST_VARIABLE}" {
		t.Fatalf("json_data.data_nested = %#v", jsonData["data_nested"])
	}
	array, ok := jsonData["array"].([]interface{})
	if !ok || len(array) != 3 || array[0] != "{{test_key}}" || array[1] != "${TEST_VARIABLE}" || array[2] != `back\slash` {
		t.Fatalf("json_data.array = %#v", jsonData["array"])
	}
	parameters, ok := jsonData["parameters"].(map[string]interface{})
	if !ok || parameters["value"] != "{{test_key}}" {
		t.Fatalf("json_data.parameters = %#v", jsonData["parameters"])
	}
	for key := range jsonData {
		if strings.EqualFold(key, "xhr") {
			t.Fatalf("json_data unexpectedly contains XHR key %q: %#v", key, jsonData)
		}
	}
	if params["explicit"] != "  {{explicit_key}}  " || params["literal"] != "O'Reilly" {
		t.Fatalf("explicit parameters changed: %#v", params)
	}
	xhr, ok := params["xhr"].([]interface{})
	if !ok || len(xhr) != 2 {
		t.Fatalf("xhr = %#v, want collected and data XHR entries", params["xhr"])
	}
	first, ok := xhr[0].(map[string]interface{})
	if !ok || first["body"] != "{{test_key}}" || first["env"] != "${TEST_VARIABLE}" {
		t.Fatalf("xhr[0] = %#v", xhr[0])
	}
	second, ok := xhr[1].(map[string]interface{})
	if !ok || second["body"] != "${TEST_VARIABLE}" {
		t.Fatalf("xhr[1] = %#v", xhr[1])
	}
}

func TestScraperRuntimeAdapterParamsWithPageInfoEncapsulatesScalarAndObjectXHR(t *testing.T) {
	tests := []struct {
		name       string
		scraped    ScrapedItem
		data       string
		wantValues []interface{}
	}{
		{
			name:       "scalar collected xhr",
			scraped:    ScrapedItem{"xhr": "{{test_key}}"},
			wantValues: []interface{}{"{{test_key}}"},
		},
		{
			name:       "object collected xhr",
			scraped:    ScrapedItem{"xhr": map[string]interface{}{"body": "{{test_key}}"}},
			wantValues: []interface{}{map[string]interface{}{"body": "{{test_key}}"}},
		},
		{
			name:       "mixed case collected xhr",
			scraped:    ScrapedItem{"XhR": []interface{}{map[string]interface{}{"body": "${TEST_VARIABLE}"}}},
			wantValues: []interface{}{map[string]interface{}{"body": "${TEST_VARIABLE}"}},
		},
		{
			name:       "scalar rule data xhr",
			scraped:    ScrapedItem{"title": "collected"},
			data:       `{"XHR":"${TEST_VARIABLE}"}`,
			wantValues: []interface{}{"${TEST_VARIABLE}"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pageInfo := &PageInfo{ScrapedData: []ScrapedItem{tt.scraped}}
			adapter := &scraperRuntimeAdapter{pageInfo: pageInfo}
			var data []byte
			if tt.data != "" {
				data = []byte(tt.data)
			}
			params := adapter.paramsWithPageInfo(nil, data)
			xhr, ok := params["xhr"].([]interface{})
			if !ok {
				t.Fatalf("xhr type = %T, want []interface{}", params["xhr"])
			}
			if !reflect.DeepEqual(xhr, tt.wantValues) {
				t.Fatalf("xhr = %#v, want %#v", xhr, tt.wantValues)
			}
			if jsonData, ok := params["json_data"].(map[string]interface{}); ok {
				for key := range jsonData {
					if strings.EqualFold(key, "xhr") {
						t.Fatalf("json_data unexpectedly contains XHR key %q: %#v", key, jsonData)
					}
				}
			}
		})
	}
}
