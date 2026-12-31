package plugin

import (
	"encoding/json"
	"testing"
)

func TestPluginJSONRuntimeValuePreservesUnsafeIdentifiers(t *testing.T) {
	result, err := normalizeVMExport(`{"id":18119920003820391,"small":42,"nested":[9007199254740993,{"ratio":0.1}]}`)
	if err != nil {
		t.Fatal(err)
	}
	if result["id"] != "18119920003820391" {
		t.Fatalf("id = %T(%v), want exact string", result["id"], result["id"])
	}
	if result["small"] != float64(42) {
		t.Fatalf("small = %T(%v), want float64(42)", result["small"], result["small"])
	}
	nested := result["nested"].([]interface{})
	if nested[0] != "9007199254740993" {
		t.Fatalf("nested unsafe id = %T(%v)", nested[0], nested[0])
	}
	if nested[1].(map[string]interface{})["ratio"] != float64(0.1) {
		t.Fatalf("nested ratio = %#v", nested[1])
	}
	normalized, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if string(normalized) != `{"id":"18119920003820391","nested":["9007199254740993",{"ratio":0.1}],"small":42}` {
		t.Fatalf("normalized plugin result = %s", normalized)
	}
}
