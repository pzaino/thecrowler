package scraper

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	rs "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

type precisionPageDriver struct {
	vdi.WebDriver
	source string
}

func (d *precisionPageDriver) SessionID() string           { return "precision-session" }
func (d *precisionPageDriver) Title() (string, error)      { return "precision fixture", nil }
func (d *precisionPageDriver) PageSource() (string, error) { return d.source, nil }
func (d *precisionPageDriver) FindElements(string, string) ([]vdi.WebElement, error) {
	return nil, nil
}

type staticPrecisionPlugin struct {
	value interface{}
}

func (p staticPrecisionPlugin) RunPlugin(context.Context, PluginRequest) (interface{}, error) {
	return p.value, nil
}

type capturingEnvSetter struct {
	key   string
	value interface{}
}

func (s *capturingEnvSetter) SetEnvironment(_ context.Context, key string, value interface{}, _ EnvironmentProperties) error {
	s.key, s.value = key, value
	return nil
}

func TestExecuteRulePreservesNumericalPrecisionAndSupportedValues(t *testing.T) {
	payload := `{"id":18119920003820391,"small":42,"fraction":0.1,"nested":[9007199254740993,{"ok":true}],"empty":[],"none":null,"quoted":"18119920003820391","lead":"00123"}`
	driver := vdi.WebDriver(&precisionPageDriver{
		source: `<html><body><div id="payload">` + payload + `</div><div id="plain">9007199254740993</div><div id="ordinary">42</div></body></html>`,
	})
	rule := &rs.ScrapingRule{
		RuleName: "precision",
		Elements: []rs.Element{
			{Key: "payload", Selectors: []rs.Selector{{SelectorType: "css", Selector: "#payload", Extract: rs.ItemToExtract{Type: "text"}}}},
			{Key: "plain", Selectors: []rs.Selector{{SelectorType: "css", Selector: "#plain", Extract: rs.ItemToExtract{Type: "text"}}}},
			{Key: "ordinary", Selectors: []rs.Selector{{SelectorType: "css", Selector: "#ordinary", Extract: rs.ItemToExtract{Type: "text"}}}},
		},
	}
	fragment, err := ExecuteRule(context.Background(), NoopRuntime(), rule, &driver)
	if err != nil {
		t.Fatalf("ExecuteRule error: %v", err)
	}
	document := "{" + fragment + "}"
	if !json.Valid([]byte(document)) {
		t.Fatalf("ExecuteRule returned invalid JSON: %s", document)
	}
	for _, want := range []string{
		`"id":"18119920003820391"`,
		`"small":42`,
		`"fraction":0.1`,
		`"nested":["9007199254740993",{"ok":true}]`,
		`"empty":[]`,
		`"none":null`,
		`"quoted":"18119920003820391"`,
		`"lead":"00123"`,
		`"plain":"9007199254740993"`,
		`"ordinary":42`,
	} {
		if !strings.Contains(document, want) {
			t.Fatalf("document missing %s: %s", want, document)
		}
	}
}

func TestApplyRulePluginSelectorAndPostProcessingPreservePrecision(t *testing.T) {
	plugin := staticPrecisionPlugin{value: map[string]interface{}{
		"id":    int64(18119920003820391),
		"small": int64(42),
		"note":  "replace_me",
	}}
	runtime := &Runtime{Plugins: plugin}
	rule := &rs.ScrapingRule{
		RuleName: "plugin precision",
		Elements: []rs.Element{{
			Key:       "data",
			Selectors: []rs.Selector{{SelectorType: "plugin_call", Selector: "precision-plugin"}},
		}},
		PostProcessing: []rs.PostProcessingStep{{
			Type:    "replace",
			Details: map[string]interface{}{"target": "replace_me", "replacement": "done"},
		}},
	}
	result, err := ApplyRule(context.Background(), runtime, rule, nil)
	if err != nil {
		t.Fatalf("ApplyRule error: %v", err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	// The legacy ApplyRule contract keeps plugin map results as JSON strings;
	// ExecuteRule later expands them. Verify the nested JSON itself preserved
	// the exact identifier token and ordinary numeric value.
	dataString, ok := result["data"].(string)
	if !ok {
		t.Fatalf("ApplyRule data type = %T, want nested JSON string", result["data"])
	}
	if !strings.Contains(string(encoded), `\"id\":\"18119920003820391\"`) {
		t.Fatalf("ApplyRule result lost exact identifier: %s", encoded)
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(dataString)
	if err != nil {
		t.Fatal(err)
	}
	data := decoded.(map[string]interface{})
	if data["id"] != "18119920003820391" {
		t.Fatalf("id = %T(%v), want exact string", data["id"], data["id"])
	}
	if number, ok := data["small"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("small = %T(%v), want json.Number(42)", data["small"], data["small"])
	}
	if data["note"] != "done" {
		t.Fatalf("note = %#v, want done", data["note"])
	}
}

func TestApplyRulesGroupPostProcessingPreservesPrecision(t *testing.T) {
	plugin := staticPrecisionPlugin{value: map[string]interface{}{
		"id":    uint64(3399890918314978290),
		"other": uint64(18119920003820391),
		"text":  "before replacement",
	}}
	runtime := &Runtime{Plugins: plugin}
	group := &rs.RuleGroup{
		GroupName: "precision group",
		ScrapingRules: []rs.ScrapingRule{{
			RuleName: "plugin rule",
			Elements: []rs.Element{{
				Key:       "data",
				Selectors: []rs.Selector{{SelectorType: "plugin_call", Selector: "precision-plugin"}},
			}},
		}},
		PostProcessing: []rs.PostProcessingStep{{
			Type:    "replace",
			Details: map[string]interface{}{"target": "replacement", "replacement": "complete"},
		}},
	}
	result, err := ApplyRulesGroup(context.Background(), runtime, group, nil)
	if err != nil {
		t.Fatalf("ApplyRulesGroup error: %v", err)
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	document := string(encoded)
	for _, want := range []string{`3399890918314978290`, `18119920003820391`, `before complete`} {
		if !strings.Contains(document, want) {
			t.Fatalf("ApplyRulesGroup result missing %s: %s", want, document)
		}
	}
	dataString, ok := result["data"].(string)
	if !ok {
		t.Fatalf("ApplyRulesGroup data type = %T, want nested JSON string", result["data"])
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(dataString)
	if err != nil {
		t.Fatal(err)
	}
	data := decoded.(map[string]interface{})
	if data["id"] != "3399890918314978290" || data["other"] != "18119920003820391" || data["text"] != "before complete" {
		t.Fatalf("ApplyRulesGroup nested data = %#v", data)
	}
}

func TestPostProcessingSetEnvReceivesPreservedToken(t *testing.T) {
	setter := &capturingEnvSetter{}
	runtime := &Runtime{EnvSetter: setter}
	step := &rs.PostProcessingStep{
		Type:    "set_env",
		Details: map[string]interface{}{"env_key": "large_id"},
	}
	_, err := ApplyPostProcessingStep(context.Background(), runtime, "rule", 0, step,
		[]byte(`{"large_id":18119920003820391,"small":42}`))
	if err != nil {
		t.Fatalf("ApplyPostProcessingStep error: %v", err)
	}
	if setter.key != "large_id" || setter.value != "18119920003820391" {
		t.Fatalf("env value = %s %T(%v), want exact string", setter.key, setter.value, setter.value)
	}
}

type staticPrecisionAgent struct {
	value interface{}
}

func (a staticPrecisionAgent) RunAgent(context.Context, AgentRequest) (interface{}, error) {
	return a.value, nil
}

type staticHTTPTransform struct {
	body []byte
}

func (h staticHTTPTransform) TransformHTTP(context.Context, HTTPTransformRequest) ([]byte, error) {
	return h.body, nil
}

func TestExecuteRuleAgentSelectorPreservesPrecision(t *testing.T) {
	runtime := &Runtime{Agents: staticPrecisionAgent{value: map[string]interface{}{
		"id":    int64(18119920003820391),
		"small": int64(42),
	}}}
	rule := &rs.ScrapingRule{
		RuleName: "agent precision",
		Elements: []rs.Element{{
			Key: "agent",
			Selectors: []rs.Selector{{
				SelectorType: "agent_call",
				Selector:     "precision-agent",
				AgentCall:    &rs.AgentCall{AgentName: "precision-agent"},
			}},
		}},
	}
	fragment, err := ExecuteRule(context.Background(), runtime, rule, nil)
	if err != nil {
		t.Fatalf("ExecuteRule error: %v", err)
	}
	document := "{" + fragment + "}"
	if !strings.Contains(document, `"id":"18119920003820391"`) || !strings.Contains(document, `"small":42`) {
		t.Fatalf("agent output lost precision: %s", document)
	}
}

func TestPostProcessingHTTPTransformPreservesPrecision(t *testing.T) {
	driver := vdi.WebDriver(&precisionPageDriver{source: `<html><body><p>alpha</p></body></html>`})
	runtime := &Runtime{HTTP: staticHTTPTransform{body: []byte(`{"id":18119920003820391,"small":42,"nested":[9007199254740993]}`)}}
	rule := &rs.ScrapingRule{
		RuleName: "http transform precision",
		Elements: []rs.Element{{
			Key:       "text",
			Selectors: []rs.Selector{{SelectorType: "css", Selector: "p", Extract: rs.ItemToExtract{Type: "text"}}},
		}},
		PostProcessing: []rs.PostProcessingStep{{
			Type: "external_api",
			Details: map[string]interface{}{
				"api_url": "https://example.invalid/transform",
				"timeout": 1,
			},
		}},
	}
	fragment, err := ExecuteRule(context.Background(), runtime, rule, &driver)
	if err != nil {
		t.Fatalf("ExecuteRule error: %v", err)
	}
	document := "{" + fragment + "}"
	for _, want := range []string{`"id":"18119920003820391"`, `"small":42`, `"nested":["9007199254740993"]`} {
		if !strings.Contains(document, want) {
			t.Fatalf("HTTP transform output missing %s: %s", want, document)
		}
	}
}
