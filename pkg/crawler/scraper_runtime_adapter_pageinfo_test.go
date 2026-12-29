package crawler

import (
	"encoding/json"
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
