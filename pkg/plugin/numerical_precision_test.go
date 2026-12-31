package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

func TestEnginePluginParamsProtectNativeIntegerAndJSONNumberValues(t *testing.T) {
	plugin := NewJSPlugin(`// name: precision_params
// type: engine_plugin
result = {
	id: params.id,
	id_type: typeof params.id,
	uint_id: params.uint_id,
	json_id: params.json_id,
	nested_id: params.nested[0],
	nested_small: params.nested[1],
	small: params.small,
	small_type: typeof params.small,
	fraction: params.fraction,
	quoted: params.quoted,
	leading: params.leading,
	labels: params.crowler_meta.object_type,
	meta_user: params.crowler_meta.meta_data.username,
	meta_account: params.crowler_meta.meta_data.account_id
};
params.from_plugin = "set";
params.crowler_meta.extra = "value";
`)
	params := map[string]interface{}{
		"id":       int64(18119920003820392),
		"uint_id":  uint64(18446744073709549568),
		"json_id":  json.Number("18119920003820392"),
		"nested":   []interface{}{json.Number("9007199254740993"), int64(42)},
		"small":    int64(42),
		"fraction": json.Number("0.1"),
		"quoted":   "18119920003820392",
		"leading":  "00123",
		"crowler_meta": map[string]interface{}{
			"object_type": []string{"product", "0021"},
			"meta_data":   map[string]interface{}{"username": "alice", "account_id": int64(18119920003820392)},
		},
	}

	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, params)
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	for key, want := range map[string]interface{}{
		"id":           "18119920003820392",
		"id_type":      "string",
		"uint_id":      "18446744073709549568",
		"json_id":      "18119920003820392",
		"nested_id":    "9007199254740993",
		"nested_small": float64(42),
		"small":        float64(42),
		"small_type":   "number",
		"fraction":     float64(0.1),
		"quoted":       "18119920003820392",
		"leading":      "00123",
		"meta_user":    "alice",
		"meta_account": "18119920003820392",
	} {
		if got := result[key]; !reflect.DeepEqual(got, want) {
			t.Fatalf("result[%q] = %T(%v), want %T(%v); result=%#v", key, got, got, want, want, result)
		}
	}
	switch labels := result["labels"].(type) {
	case []string:
		if len(labels) != 2 || labels[0] != "product" || labels[1] != "0021" {
			t.Fatalf("result labels = %T(%v), want [product 0021]", result["labels"], result["labels"])
		}
	case []interface{}:
		if len(labels) != 2 || labels[0] != "product" || labels[1] != "0021" {
			t.Fatalf("result labels = %T(%v), want [product 0021]", result["labels"], result["labels"])
		}
	default:
		t.Fatalf("result labels = %T(%v), want [product 0021]", result["labels"], result["labels"])
	}

	if params["from_plugin"] != "set" {
		t.Fatalf("mutable params not synchronized: %#v", params)
	}
	meta, ok := params["crowler_meta"].(map[string]interface{})
	if !ok {
		t.Fatalf("crowler_meta type = %T, want map", params["crowler_meta"])
	}
	if meta["extra"] != "value" {
		t.Fatalf("crowler_meta extra = %#v", meta["extra"])
	}
	metaData, ok := meta["meta_data"].(map[string]interface{})
	if !ok || metaData["username"] != "alice" {
		t.Fatalf("crowler_meta meta_data lost existing values: %#v", meta["meta_data"])
	}
	labelsAfter, ok := meta["object_type"].([]string)
	if !ok || len(labelsAfter) != 2 || labelsAfter[0] != "product" || labelsAfter[1] != "0021" {
		t.Fatalf("crowler_meta labels = %T(%v)", meta["object_type"], meta["object_type"])
	}
}

func TestEnginePluginFetchJSONProtectsUnsafeNumbers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":18119920003820392,"small":42,"items":["1234","true","null"],"nested":{"id":9007199254740993},"quoted":"18119920003820392"}`)
	}))
	defer server.Close()

	plugin := NewJSPlugin(fmt.Sprintf(`// name: precision_fetch
// type: engine_plugin
var response = fetch(%q);
var data = response.json();
result = {
	id: data.id,
	id_type: typeof data.id,
	small: data.small,
	small_type: typeof data.small,
	items: data.items,
	nested_id: data.nested.id,
	quoted: data.quoted
};
`, server.URL))
	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, map[string]interface{}{})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	if result["id"] != "18119920003820392" || result["id_type"] != "string" {
		t.Fatalf("fetch id = %#v type=%#v", result["id"], result["id_type"])
	}
	if result["small"] != float64(42) || result["small_type"] != "number" {
		t.Fatalf("fetch small = %#v type=%#v", result["small"], result["small_type"])
	}
	if result["nested_id"] != "9007199254740993" || result["quoted"] != "18119920003820392" {
		t.Fatalf("fetch nested/quoted = %#v %#v", result["nested_id"], result["quoted"])
	}
	items, ok := result["items"].([]interface{})
	if !ok || len(items) != 3 || items[0] != "1234" || items[1] != "true" || items[2] != "null" {
		t.Fatalf("fetch items = %T(%v)", result["items"], result["items"])
	}
}

func TestEnginePluginRunQueryProtectsNativeDriverIntegers(t *testing.T) {
	handler := newPluginSourceSQLiteHandler(t)
	plugin := NewJSPlugin(`// name: precision_run_query
// type: engine_plugin
var rows = runQuery("SELECT 18119920003820392 AS id, 42 AS small, '18119920003820392' AS quoted, '00123' AS leading");
result = { data: rows };
`)
	result, err := plugin.ExecuteContext(context.Background(), nil, &handler, 5, map[string]interface{}{})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	rows, ok := result["data"].([]interface{})
	if !ok || len(rows) != 2 {
		t.Fatalf("runQuery result = %T(%v)", result["data"], result["data"])
	}
	row := rows[0].(map[string]interface{})
	if row["id"] != "18119920003820392" || row["small"] != float64(42) ||
		row["quoted"] != "18119920003820392" || row["leading"] != "00123" {
		t.Fatalf("runQuery row = %#v", row)
	}
	summary := rows[1].(map[string]interface{})
	if summary["rows"] != float64(1) {
		t.Fatalf("runQuery summary = %#v", summary)
	}
}

func TestEnginePluginExternalDBQueryProtectsNativeDriverIntegers(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "external-precision.sqlite")
	configJSON, err := json.Marshal(map[string]interface{}{"db_type": "sqlite", "db_name": dbPath, "timeout": 5})
	if err != nil {
		t.Fatal(err)
	}
	plugin := NewJSPlugin(fmt.Sprintf(`// name: precision_external_db
// type: engine_plugin
var cfg = JSON.stringify(%s);
var rows = externalDBQuery(cfg, "SELECT 9223372036854775807 AS max_id, 42 AS small, '00123' AS leading");
result = { data: rows };
`, configJSON))
	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, map[string]interface{}{})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	rows, ok := result["data"].([]interface{})
	if !ok || len(rows) != 1 {
		t.Fatalf("externalDBQuery result = %T(%v)", result["data"], result["data"])
	}
	row := rows[0].(map[string]interface{})
	if row["max_id"] != "9223372036854775807" || row["small"] != float64(42) || row["leading"] != "00123" {
		t.Fatalf("externalDBQuery row = %#v", row)
	}
}

func TestEnginePluginKVStoreGetProtectsStoredNativeIntegers(t *testing.T) {
	oldKV := cmn.KVStore
	cmn.KVStore = cmn.NewKeyValueStore()
	t.Cleanup(func() { cmn.KVStore = oldKV })

	props := cmn.NewKVStoreEmptyProperty()
	props.CtxID = "precision-ctx"
	if err := cmn.KVStore.Set("precision", map[string]interface{}{
		"id":     int64(18119920003820392),
		"uint":   uint64(18446744073709549568),
		"json":   json.Number("9007199254740993"),
		"small":  int64(42),
		"items":  []int64{18119920003820392, 42},
		"quoted": "18119920003820392",
	}, props); err != nil {
		t.Fatalf("KVStore.Set: %v", err)
	}

	plugin := NewJSPlugin(`// name: precision_kv
// type: engine_plugin
var stored = getKV("precision", "precision-ctx");
result = {
	id: stored.value.id,
	uint_id: stored.value.uint,
	json_id: stored.value.json,
	small: stored.value.small,
	small_type: typeof stored.value.small,
	items: stored.value.items,
	quoted: stored.value.quoted
};
setKV("from-js", "precision-ctx", "18119920003820392", {
	persistent: false,
	static: false,
	session_valid: true,
	source: "test"
});
`)
	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, map[string]interface{}{})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	if result["id"] != "18119920003820392" || result["uint_id"] != "18446744073709549568" ||
		result["json_id"] != "9007199254740993" || result["small"] != float64(42) ||
		result["small_type"] != "number" || result["quoted"] != "18119920003820392" {
		t.Fatalf("getKV result = %#v", result)
	}
	items, ok := result["items"].([]interface{})
	if !ok || len(items) != 2 || items[0] != "18119920003820392" || items[1] != float64(42) {
		t.Fatalf("getKV items = %T(%v)", result["items"], result["items"])
	}
	stored, _, err := cmn.KVStore.Get("from-js", "precision-ctx")
	if err != nil || stored != "18119920003820392" {
		t.Fatalf("setKV stored = %#v err=%v", stored, err)
	}
}

func TestEnginePluginNestedCallPluginPreservesUnsafeNumbers(t *testing.T) {
	registry := NewJSPluginRegister()
	caller := NewJSPlugin(`// name: precision_caller
// type: engine_plugin
result = callPlugin("precision_callee", {
	id: params.id,
	uint_id: params.uint_id,
	nested: params.nested,
	small: params.small
});
`)
	callee := NewJSPlugin(`// name: precision_callee
// type: engine_plugin
result = {
	id: params.id,
	id_type: typeof params.id,
	uint_id: params.uint_id,
	nested_id: params.nested[0],
	small: params.small,
	small_type: typeof params.small,
	depth: typeof params.__call_depth
};
`)
	registry.Register(caller.Name, *caller)
	registry.Register(callee.Name, *callee)
	registeredCaller, ok := registry.GetPlugin(caller.Name)
	if !ok {
		t.Fatal("caller plugin was not registered")
	}

	result, err := registeredCaller.ExecuteContext(context.Background(), nil, nil, 5, map[string]interface{}{
		"id":      int64(18119920003820392),
		"uint_id": uint64(18446744073709549568),
		"nested":  []interface{}{json.Number("9007199254740993")},
		"small":   int64(42),
	})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	if result["id"] != "18119920003820392" || result["id_type"] != "string" ||
		result["uint_id"] != "18446744073709549568" || result["nested_id"] != "9007199254740993" ||
		result["small"] != float64(42) || result["small_type"] != "number" || result["depth"] != "number" {
		t.Fatalf("nested callPlugin result = %#v", result)
	}
}

func TestEnginePluginNamedCrowlerMetaMapPreservesSynchronization(t *testing.T) {
	type namedCrowlerMeta map[string]interface{}
	plugin := NewJSPlugin(`// name: precision_named_meta
// type: engine_plugin
result = {
	labels: params.crowler_meta.object_type,
	user: params.crowler_meta.meta_data.username,
	account: params.crowler_meta.meta_data.account_id
};
params.crowler_meta.extra = "value";
`)
	meta := namedCrowlerMeta{
		"object_type": []string{"product"},
		"meta_data":   map[string]interface{}{"username": "alice", "account_id": int64(18119920003820392)},
	}
	params := map[string]interface{}{"crowler_meta": meta}
	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, params)
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	if result["user"] != "alice" || result["account"] != "18119920003820392" {
		t.Fatalf("named crowler_meta result = %#v", result)
	}
	synced, ok := params["crowler_meta"].(map[string]interface{})
	if !ok {
		t.Fatalf("synced crowler_meta type = %T", params["crowler_meta"])
	}
	if synced["extra"] != "value" {
		t.Fatalf("crowler_meta extra = %#v", synced["extra"])
	}
	metaData, ok := synced["meta_data"].(map[string]interface{})
	if !ok || metaData["username"] != "alice" {
		t.Fatalf("crowler_meta meta_data = %#v", synced["meta_data"])
	}
	labels, ok := synced["object_type"].([]string)
	if !ok || len(labels) != 1 || labels[0] != "product" {
		t.Fatalf("crowler_meta object_type = %T(%v)", synced["object_type"], synced["object_type"])
	}
}

func TestEnginePluginRuntimeConvertsExtremeSafeExponentTokens(t *testing.T) {
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractional := "15" + strings.Repeat("0", 16382) + "e-16383"
	tenth := "1" + strings.Repeat("0", 16382) + "e-16383"
	over := "1" + strings.Repeat("0", 16384) + "e-16384"

	plugin := NewJSPlugin(`// name: precision_extreme_exponent
// type: engine_plugin
result = {
	boundary: params.boundary,
	boundary_type: typeof params.boundary,
	negative: params.negative,
	fractional: params.fractional,
	fractional_type: typeof params.fractional,
	tenth: params.tenth,
	nested: params.nested[0],
	unsafe: params.unsafe,
	unsafe_type: typeof params.unsafe,
	over: params.over
};
`)
	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, map[string]interface{}{
		"boundary":   json.Number(boundary),
		"negative":   json.Number("-" + boundary),
		"fractional": json.Number(fractional),
		"tenth":      json.Number(tenth),
		"nested":     []interface{}{json.Number(boundary)},
		"unsafe":     json.Number("18119920003820391"),
		"over":       json.Number(over),
	})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	for key, want := range map[string]interface{}{
		"boundary":        float64(1),
		"boundary_type":   "number",
		"negative":        float64(-1),
		"fractional":      float64(1.5),
		"fractional_type": "number",
		"tenth":           float64(0.1),
		"nested":          float64(1),
		"unsafe":          "18119920003820391",
		"unsafe_type":     "string",
		"over":            over,
	} {
		if got := result[key]; !reflect.DeepEqual(got, want) {
			t.Fatalf("result[%q] = %T(%v), want %T(%v)", key, got, got, want, want)
		}
	}
}

func TestEnginePluginFetchJSONConvertsExtremeSafeExponentTokens(t *testing.T) {
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractional := "15" + strings.Repeat("0", 16382) + "e-16383"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"boundary":%s,"fractional":%s,"ordinary":42}`, boundary, fractional)
	}))
	defer server.Close()

	plugin := NewJSPlugin(fmt.Sprintf(`// name: precision_extreme_fetch
// type: engine_plugin
var data = fetch(%q).json();
result = {
	boundary: data.boundary,
	boundary_type: typeof data.boundary,
	fractional: data.fractional,
	ordinary: data.ordinary
};
`, server.URL))
	result, err := plugin.ExecuteContext(context.Background(), nil, nil, 5, map[string]interface{}{})
	if err != nil {
		t.Fatalf("ExecuteContext error: %v", err)
	}
	if result["boundary"] != float64(1) || result["boundary_type"] != "number" ||
		result["fractional"] != float64(1.5) || result["ordinary"] != float64(42) {
		t.Fatalf("fetch extreme exponent result = %#v", result)
	}
}
