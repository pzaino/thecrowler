package crawler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
	rs "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	scraper "github.com/pzaino/thecrowler/v2/pkg/scraper"
)

func securityProbePluginScript(fields ...string) string {
	var script strings.Builder
	script.WriteString("// name: security_probe_plugin\n// type: engine_plugin\nresult = {\n")
	for _, field := range fields {
		script.WriteString(field)
		script.WriteString(": params.")
		script.WriteString(field)
		script.WriteString(",\n")
	}
	script.WriteString("};\n")
	return script.String()
}

func newSecurityTestContext(t *testing.T, sourceConfig string) *ProcessContext {
	t.Helper()
	oldKV := cmn.KVStore
	cmn.KVStore = cmn.NewKeyValueStore()
	t.Cleanup(func() { cmn.KVStore = oldKV })

	var configPtr *json.RawMessage
	if sourceConfig != "" {
		raw := json.RawMessage(sourceConfig)
		configPtr = &raw
	}
	return &ProcessContext{
		SelID: 41,
		source: &cdb.Source{
			ID:     73,
			UID:    "security-test-source-uid",
			URL:    "https://example.test/source",
			Config: configPtr,
		},
		re:     &rs.RuleEngine{},
		config: cfg.Config{Plugins: cfg.PluginsConfig{PluginsTimeout: 5}},
	}
}

func registerSecurityTestPlugin(t *testing.T, ctx *ProcessContext, registryName, script string) {
	t.Helper()
	if ctx == nil || ctx.re == nil {
		t.Fatal("security test context is missing rule engine")
	}
	plugin := plg.NewJSPlugin(script)
	ctx.re.JSPlugins.Register(registryName, *plugin)
}

func setSecurityTestKV(t *testing.T, ctx *ProcessContext, key string, value interface{}) {
	t.Helper()
	props := cmn.NewKVStoreProperty(false, false, true, false, "security-test", ctx.GetContextID(), "string")
	if err := cmn.KVStore.Set(key, value, props); err != nil {
		t.Fatalf("KVStore.Set(%q): %v", key, err)
	}
}

func runSecurityProbePipeline(t *testing.T, ctx *ProcessContext, pluginName string, pageInfo *PageInfo, parameters map[string]interface{}, data []byte) ([]byte, map[string]interface{}) {
	t.Helper()
	step := &rs.PostProcessingStep{
		Type: "plugin_call",
		Details: map[string]interface{}{
			"plugin_name": pluginName,
			"parameters":  parameters,
		},
	}
	runtime := newScraperRuntimeAdapterWithPageInfo(ctx, nil, pageInfo)
	output, err := scraper.ApplyPostProcessingStep(context.Background(), runtime, "security-rules", 0, step, data)
	if err != nil {
		t.Fatalf("ApplyPostProcessingStep error: %v", err)
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(string(output))
	if err != nil {
		t.Fatalf("decode plugin output: %v: %s", err, output)
	}
	object, ok := decoded.(map[string]interface{})
	if !ok {
		t.Fatalf("plugin output type = %T, want map", decoded)
	}
	return output, object
}

func captureCrawlerLogs(t *testing.T, level cmn.DbgLevel, fn func()) string {
	t.Helper()
	oldLevel := cmn.GetDebugLevel()
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	oldPrefix := log.Prefix()
	var buffer bytes.Buffer
	cmn.SetDebugLevel(level)
	log.SetOutput(&buffer)
	log.SetFlags(0)
	log.SetPrefix("")
	defer func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
		log.SetPrefix(oldPrefix)
		cmn.SetDebugLevel(oldLevel)
	}()
	fn()
	return buffer.String()
}

func TestCustomScriptPluginPipelineIsolatesCollectedDataFromInterpolation(t *testing.T) {
	ctx := newSecurityTestContext(t, `{"meta_data":{"source_secret":"meta-secret-value"}}`)
	pluginName := "security_probe_isolation"
	registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript(
		"json_data", "xhr", "meta_data", "kv_value", "env_value", "literal",
	))
	setSecurityTestKV(t, ctx, "test_key", "kv-isolation-secret")
	t.Setenv("CROWLER_TEST_VARIABLE", "env-isolation-secret")

	pageInfo := &PageInfo{ScrapedData: []ScrapedItem{{
		"apostrophe":   "O'Reilly",
		"double_quote": `say "hello"`,
		"backslash":    `C:\path\to\file`,
		"kv_literal":   "{{test_key}}",
		"env_literal":  "${CROWLER_TEST_VARIABLE}",
		"nested": map[string]interface{}{
			"kv":  "{{test_key}}",
			"env": "${CROWLER_TEST_VARIABLE}",
		},
		"array": []interface{}{
			"{{test_key}}",
			"${CROWLER_TEST_VARIABLE}",
		},
		"plugin_name": "collected-plugin-name",
		"parameters":  map[string]interface{}{"kv": "{{test_key}}"},
		"json_data":   "{{test_key}}",
		"XhR": []map[string]interface{}{{
			"body": "{{test_key}}",
			"env":  "${CROWLER_TEST_VARIABLE}",
		}},
	}}}
	data := []byte(`{
		"data_field":"{{test_key}}",
		"nested_data":{"env":"${CROWLER_TEST_VARIABLE}"},
		"XHR":{"body":"${CROWLER_TEST_VARIABLE}"}
	}`)
	parameters := map[string]interface{}{
		"kv_value":  "{{test_key}}",
		"env_value": "${CROWLER_TEST_VARIABLE}",
		"literal":   "O'Reilly",
	}

	_, result := runSecurityProbePipeline(t, ctx, pluginName, pageInfo, parameters, data)
	jsonData, ok := result["json_data"].(map[string]interface{})
	if !ok {
		t.Fatalf("json_data type = %T, want map", result["json_data"])
	}
	for key, want := range map[string]interface{}{
		"apostrophe":   "O'Reilly",
		"double_quote": `say "hello"`,
		"backslash":    `C:\path\to\file`,
		"kv_literal":   "{{test_key}}",
		"env_literal":  "${CROWLER_TEST_VARIABLE}",
		"plugin_name":  "collected-plugin-name",
		"json_data":    "{{test_key}}",
		"data_field":   "{{test_key}}",
	} {
		if got := jsonData[key]; got != want {
			t.Fatalf("json_data[%q] = %T(%v), want %T(%v)", key, got, got, want, want)
		}
	}
	nested, ok := jsonData["nested"].(map[string]interface{})
	if !ok || nested["kv"] != "{{test_key}}" || nested["env"] != "${CROWLER_TEST_VARIABLE}" {
		t.Fatalf("json_data.nested = %#v", jsonData["nested"])
	}
	nestedData, ok := jsonData["nested_data"].(map[string]interface{})
	if !ok || nestedData["env"] != "${CROWLER_TEST_VARIABLE}" {
		t.Fatalf("json_data.nested_data = %#v", jsonData["nested_data"])
	}
	array, ok := jsonData["array"].([]interface{})
	if !ok || len(array) != 2 || array[0] != "{{test_key}}" || array[1] != "${CROWLER_TEST_VARIABLE}" {
		t.Fatalf("json_data.array = %#v", jsonData["array"])
	}
	parametersInData, ok := jsonData["parameters"].(map[string]interface{})
	if !ok || parametersInData["kv"] != "{{test_key}}" {
		t.Fatalf("json_data.parameters = %#v", jsonData["parameters"])
	}
	for key := range jsonData {
		if strings.EqualFold(key, "xhr") {
			t.Fatalf("json_data unexpectedly contains XHR key %q: %#v", key, jsonData)
		}
	}
	xhr, ok := result["xhr"].([]interface{})
	if !ok || len(xhr) != 2 {
		t.Fatalf("xhr = %#v, want collected and data XHR entries", result["xhr"])
	}
	collectedXHR, ok := xhr[0].(map[string]interface{})
	if !ok || collectedXHR["body"] != "{{test_key}}" || collectedXHR["env"] != "${CROWLER_TEST_VARIABLE}" {
		t.Fatalf("xhr[0] = %#v", xhr[0])
	}
	ruleXHR, ok := xhr[1].(map[string]interface{})
	if !ok || ruleXHR["body"] != "${CROWLER_TEST_VARIABLE}" {
		t.Fatalf("xhr[1] = %#v", xhr[1])
	}
	if result["kv_value"] != "kv-isolation-secret" || result["env_value"] != "env-isolation-secret" || result["literal"] != "O'Reilly" {
		t.Fatalf("explicit parameters = %#v", result)
	}
	metaData, ok := result["meta_data"].(map[string]interface{})
	if !ok || metaData["source_secret"] != "meta-secret-value" {
		t.Fatalf("meta_data = %#v", result["meta_data"])
	}
}

func TestCustomScriptPluginParameterInterpolationCompatibility(t *testing.T) {
	ctx := newSecurityTestContext(t, "")
	pluginName := "security_probe_interpolation"
	registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript(
		"json_data", "xhr", "meta_data",
		"kv_value", "env_value",
		"whitespace_kv", "whitespace_env",
		"missing_kv", "missing_env",
		"apostrophe_key_value", "recursive", "recursive_env", "literal",
	))
	setSecurityTestKV(t, ctx, "test_key", "kv-secret-value")
	setSecurityTestKV(t, ctx, "o'reilly_key", "apostrophe-secret-value")
	setSecurityTestKV(t, ctx, "recursive_key", "{{test_key}}")
	t.Setenv("CROWLER_TEST_VARIABLE", "env-secret-value")
	t.Setenv("CROWLER_RECURSIVE_ENV", "${CROWLER_TEST_VARIABLE}")
	t.Setenv("CROWLER_TEST_MISSING", "")

	parameters := map[string]interface{}{
		"kv_value":             "{{test_key}}",
		"env_value":            "${CROWLER_TEST_VARIABLE}",
		"whitespace_kv":        " \t{{test_key}} \n",
		"whitespace_env":       "  ${CROWLER_TEST_VARIABLE}  ",
		"missing_kv":           "{{missing_key}}",
		"missing_env":          "${CROWLER_TEST_MISSING}",
		"apostrophe_key_value": "{{o'reilly_key}}",
		"recursive":            "{{recursive_key}}",
		"recursive_env":        "${CROWLER_RECURSIVE_ENV}",
		"literal":              "O'Reilly",
	}
	pageInfo := &PageInfo{ScrapedData: []ScrapedItem{{
		"collected": "value",
		"xhr":       []interface{}{map[string]interface{}{"url": "https://example.test/xhr"}},
	}}}
	_, result := runSecurityProbePipeline(t, ctx, pluginName, pageInfo, parameters, []byte(`{"rule":"value"}`))
	for key, want := range map[string]interface{}{
		"kv_value":             "kv-secret-value",
		"env_value":            "env-secret-value",
		"whitespace_kv":        "kv-secret-value",
		"whitespace_env":       "env-secret-value",
		"missing_kv":           "",
		"missing_env":          "",
		"apostrophe_key_value": "apostrophe-secret-value",
		"recursive":            "{{test_key}}",
		"recursive_env":        "${CROWLER_TEST_VARIABLE}",
		"literal":              "O'Reilly",
	} {
		if got := result[key]; got != want {
			t.Fatalf("result[%q] = %T(%v), want %T(%v)", key, got, got, want, want)
		}
	}
	jsonData, ok := result["json_data"].(map[string]interface{})
	if !ok || jsonData["collected"] != "value" || jsonData["rule"] != "value" {
		t.Fatalf("json_data = %#v", result["json_data"])
	}
	xhr, ok := result["xhr"].([]interface{})
	if !ok || len(xhr) != 1 {
		t.Fatalf("xhr = %#v", result["xhr"])
	}
	entry, ok := xhr[0].(map[string]interface{})
	if !ok || entry["url"] != "https://example.test/xhr" {
		t.Fatalf("xhr[0] = %#v", xhr[0])
	}
}

func TestCustomScriptPluginReturningJSONDocumentCompatibility(t *testing.T) {
	ctx := newSecurityTestContext(t, "")
	pluginName := "security_probe_json_document"
	registerSecurityTestPlugin(t, ctx, pluginName, `// name: security_probe_json_document
// type: engine_plugin
result = JSON.stringify({
  ok: true,
  literal: params.literal,
  collected: params.json_data.value
});
`)
	parameters := map[string]interface{}{"literal": "O'Reilly"}
	_, result := runSecurityProbePipeline(t, ctx, pluginName, nil, parameters, []byte(`{"value":"{{test_key}}"}`))
	if result["ok"] != true || result["literal"] != "O'Reilly" || result["collected"] != "{{test_key}}" {
		t.Fatalf("JSON document plugin result = %#v", result)
	}
}

func TestCustomScriptPluginParameterLoggingRedactsSecretsAndControls(t *testing.T) {
	const (
		kvSecret      = "kv-synthetic-secret-9f3c2b"
		envSecret     = "env-synthetic-secret-7a1d4e"
		directSecret  = "direct-synthetic-secret-5c8e0f"
		collectedJSON = "collected-json-secret-2b7e1a"
		collectedXHR  = "collected-xhr-secret-6d4a9c"
		metaSecret    = "metadata-secret-3e8f7d"
		metaNested    = "metadata-nested-secret-1a6c4b"
		ctrlKVSecret  = "ctrl-kv-secret-8b2d5e"
		ctrlEnvSecret = "ctrl-env-secret-4f9a0c"
		controlValue  = "line1\nline2\r\t\x1b[31m[forged]"
		pluginName    = "security_probe\nname\t\x1b[31m-tail"
	)
	ctx := newSecurityTestContext(t, `{"meta_data":{"source_secret":"`+metaSecret+`","nested":{"token":"`+metaNested+`"}}}`)
	registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript(
		"json_data", "xhr", "meta_data",
		"kv_value", "env_value", "api_token", "control_value", "literal",
	))
	setSecurityTestKV(t, ctx, "test_key", kvSecret)
	setSecurityTestKV(t, ctx, "ctrl_key", ctrlKVSecret)
	t.Setenv("CROWLER_TEST_VARIABLE", envSecret)
	t.Setenv("CROWLER_CTRL_ENV", ctrlEnvSecret)

	pageInfo := &PageInfo{ScrapedData: []ScrapedItem{{
		"collected_secret": collectedJSON,
		"kv_literal":       "{{test_key}}",
		"nested":           map[string]interface{}{"env": "${CROWLER_TEST_VARIABLE}"},
		"XHR":              []interface{}{map[string]interface{}{"body": collectedXHR, "ref": "{{test_key}}"}},
	}}}
	parameters := map[string]interface{}{
		"kv_value":              "{{test_key}}",
		"env_value":             "${CROWLER_TEST_VARIABLE}",
		"api_token":             directSecret,
		"control_value":         controlValue,
		"literal":               "O'Reilly",
		"param\nname\t\x1b[31m": "{{ctrl_key}}",
		"env_param\r\x1b[32m":   "${CROWLER_CTRL_ENV}",
		"missing_kv\ncontrol":   "{{missing\nkey\x1b[31m}}",
		"missing_env\ncontrol":  "${CROWLER_MISSING_\nKEY\x1b[31m}",
	}
	data := []byte(`{"rule_collected":"` + collectedJSON + `"}`)

	var result map[string]interface{}
	logs := captureCrawlerLogs(t, cmn.DbgLvlDebug5, func() {
		_, result = runSecurityProbePipeline(t, ctx, pluginName, pageInfo, parameters, data)
	})
	for _, secret := range []string{
		kvSecret, envSecret, directSecret, collectedJSON, collectedXHR,
		metaSecret, metaNested, ctrlKVSecret, ctrlEnvSecret, controlValue,
		"line1", "line2", "[forged]",
	} {
		if strings.Contains(logs, secret) {
			t.Fatalf("diagnostic logs exposed synthetic secret %q: %s", secret, logs)
		}
	}
	for _, rawControl := range []string{"\r", "\t", "\x1b"} {
		if strings.Contains(logs, rawControl) {
			t.Fatalf("diagnostic logs contain raw control sequence %q: %q", rawControl, logs)
		}
	}
	if strings.Contains(logs, "security_probe\nname") || strings.Contains(logs, "param\nname") {
		t.Fatalf("diagnostic logs contain forged raw newline: %q", logs)
	}
	if !strings.Contains(logs, `security_probe\nname\t\x1b[31m-tail`) {
		t.Fatalf("diagnostic logs do not contain safely escaped plugin name: %q", logs)
	}
	for _, useful := range []string{
		"Processing ",
		"parameters for plugin",
		"Resolved KVStore reference",
		"Resolved environment variable reference",
		"Processing meta_data for plugin",
		"entries",
	} {
		if !strings.Contains(logs, useful) {
			t.Fatalf("diagnostic logs missing useful information %q: %q", useful, logs)
		}
	}

	if result["kv_value"] != kvSecret || result["env_value"] != envSecret ||
		result["api_token"] != directSecret || result["control_value"] != controlValue ||
		result["literal"] != "O'Reilly" {
		t.Fatalf("plugin received modified values: %#v", result)
	}
	jsonData, ok := result["json_data"].(map[string]interface{})
	if !ok || jsonData["collected_secret"] != collectedJSON || jsonData["rule_collected"] != collectedJSON ||
		jsonData["kv_literal"] != "{{test_key}}" {
		t.Fatalf("plugin json_data = %#v", result["json_data"])
	}
	xhr, ok := result["xhr"].([]interface{})
	if !ok || len(xhr) != 1 {
		t.Fatalf("plugin xhr = %#v", result["xhr"])
	}
	xhrEntry, ok := xhr[0].(map[string]interface{})
	if !ok || xhrEntry["body"] != collectedXHR || xhrEntry["ref"] != "{{test_key}}" {
		t.Fatalf("plugin xhr[0] = %#v", xhr[0])
	}
	metaData, ok := result["meta_data"].(map[string]interface{})
	if !ok || metaData["source_secret"] != metaSecret {
		t.Fatalf("plugin meta_data = %#v", result["meta_data"])
	}
	metaNestedData, ok := metaData["nested"].(map[string]interface{})
	if !ok || metaNestedData["token"] != metaNested {
		t.Fatalf("plugin meta_data.nested = %#v", metaData["nested"])
	}

	var level4Result map[string]interface{}
	level4Logs := captureCrawlerLogs(t, cmn.DbgLvlDebug4, func() {
		_, level4Result = runSecurityProbePipeline(t, ctx, pluginName, pageInfo, parameters, data)
	})
	if level4Result["kv_value"] != kvSecret || level4Result["env_value"] != envSecret {
		t.Fatalf("Debug4 execution changed plugin values: %#v", level4Result)
	}
	if !strings.Contains(level4Logs, "Processing ") || !strings.Contains(level4Logs, "parameters for plugin") {
		t.Fatalf("Debug4 logs missing parameter count diagnostic: %q", level4Logs)
	}
	for _, forbidden := range []string{
		"Resolved KVStore reference", "Resolved environment variable reference",
		kvSecret, envSecret, directSecret, collectedJSON, collectedXHR, metaSecret,
	} {
		if strings.Contains(level4Logs, forbidden) {
			t.Fatalf("Debug4 logs emitted %q: %q", forbidden, level4Logs)
		}
	}
	for _, rawControl := range []string{"\r", "\t", "\x1b"} {
		if strings.Contains(level4Logs, rawControl) {
			t.Fatalf("Debug4 logs contain raw control sequence %q: %q", rawControl, level4Logs)
		}
	}

	var quietResult map[string]interface{}
	quietLogs := captureCrawlerLogs(t, cmn.DbgLvlInfo, func() {
		_, quietResult = runSecurityProbePipeline(t, ctx, pluginName, pageInfo, parameters, data)
	})
	if quietResult["kv_value"] != kvSecret || quietResult["env_value"] != envSecret {
		t.Fatalf("quiet execution changed plugin values: %#v", quietResult)
	}
	for _, quietForbidden := range []string{
		"Processing ", "Resolved KVStore reference", "Resolved environment variable reference",
		"Processing meta_data", kvSecret, envSecret, directSecret, collectedJSON, collectedXHR, metaSecret,
	} {
		if strings.Contains(quietLogs, quietForbidden) {
			t.Fatalf("debug-level filtering emitted %q at Info level: %q", quietForbidden, quietLogs)
		}
	}
	for _, rawControl := range []string{"\r", "\t", "\x1b"} {
		if strings.Contains(quietLogs, rawControl) {
			t.Fatalf("Info-level logs contain raw control sequence %q: %q", rawControl, quietLogs)
		}
	}
}

func TestCustomActionRulePluginLoggingRedactsSensitiveValues(t *testing.T) {
	const (
		kvSecret      = "cc-kv-secret-7c2e1a"
		envSecret     = "cc-env-secret-3b8f4d"
		collectedData = "cc-collected-secret-9d1a6f"
		metaSecret    = "cc-meta-secret-5e2b7c"
	)
	ctx := newSecurityTestContext(t, `{"meta_data":{"source_secret":"`+metaSecret+`"}}`)
	pluginName := "security_probe_custom_action\nplugin\t\x1b[31m"
	registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript(
		"json_data", "meta_data", "kv_value", "env_value", "literal",
	))
	setSecurityTestKV(t, ctx, "cc_test_key", kvSecret)
	t.Setenv("CROWLER_CC_TEST_VARIABLE", envSecret)
	data := []byte(`{"collected":"` + collectedData + `","literal":"{{cc_test_key}}"}`)
	step := &rs.PostProcessingStep{
		Type: "plugin_call",
		Details: map[string]interface{}{
			"plugin_name": pluginName,
			"parameters": map[string]interface{}{
				"kv_value":  "{{cc_test_key}}",
				"env_value": "${CROWLER_CC_TEST_VARIABLE}",
				"literal":   "O'Reilly",
			},
		},
	}
	var err error
	logs := captureCrawlerLogs(t, cmn.DbgLvlDebug5, func() {
		err = processCCCustomJSStep(ctx, step, &data)
	})
	if err != nil {
		t.Fatalf("processCCCustomJSStep error: %v", err)
	}
	for _, secret := range []string{kvSecret, envSecret, collectedData, metaSecret} {
		if strings.Contains(logs, secret) {
			t.Fatalf("custom action diagnostic logs exposed secret %q: %s", secret, logs)
		}
	}
	if strings.Contains(logs, "\x1b") || strings.Contains(logs, "custom_action\nplugin") {
		t.Fatalf("custom action diagnostic logs contain raw control characters: %q", logs)
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(string(data))
	if err != nil {
		t.Fatalf("decode custom action plugin output: %v: %s", err, data)
	}
	result := decoded.(map[string]interface{})
	if result["kv_value"] != kvSecret || result["env_value"] != envSecret || result["literal"] != "O'Reilly" {
		t.Fatalf("custom action plugin values = %#v", result)
	}
	jsonData := result["json_data"].(map[string]interface{})
	if jsonData["collected"] != collectedData || jsonData["literal"] != "{{cc_test_key}}" {
		t.Fatalf("custom action plugin json_data = %#v", jsonData)
	}
	metaData := result["meta_data"].(map[string]interface{})
	if metaData["source_secret"] != metaSecret {
		t.Fatalf("custom action plugin meta_data = %#v", metaData)
	}
}

func TestExecuteCCPluginActionRuleLoggingRedactsSensitiveValues(t *testing.T) {
	const (
		kvSecret = "cc-action-kv-secret-6a1d9e"
		envKey   = "CROWLER_CC_ACTION_SECRET"
	)
	ctx := newSecurityTestContext(t, "")
	pluginName := "security_probe_cc_action"
	registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript("json_data", "kv_value", "env_value"))
	setSecurityTestKV(t, ctx, "cc_action_key", kvSecret)
	t.Setenv(envKey, "cc-action-env-secret-2f7b4c")
	rule := &rs.ActionRule{
		RuleName:   "security action rule",
		ActionType: "custom",
		Selectors: []rs.Selector{{
			SelectorType: "plugin_call",
			Selector:     pluginName,
			Details: map[string]interface{}{
				"parameters": map[string]interface{}{
					"kv_value":  "{{cc_action_key}}",
					"env_value": "${" + envKey + "}",
				},
			},
		}},
	}
	data := []byte(`{"value":"vv-secret-4c1a2d"}`)
	logs := captureCrawlerLogs(t, cmn.DbgLvlDebug5, func() {
		if err := executeCCPluginActionRule(ctx, rule, &data); err != nil {
			t.Fatalf("executeCCPluginActionRule error: %v", err)
		}
	})
	for _, secret := range []string{kvSecret, "cc-action-env-secret-2f7b4c", "vv-secret-4c1a2d"} {
		if strings.Contains(logs, secret) {
			t.Fatalf("custom action rule diagnostic logs exposed secret %q: %s", secret, logs)
		}
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(string(data))
	if err != nil {
		t.Fatalf("decode action rule output: %v: %s", err, data)
	}
	result := decoded.(map[string]interface{})
	if result["kv_value"] != kvSecret || result["env_value"] != "cc-action-env-secret-2f7b4c" {
		t.Fatalf("action rule plugin values = %#v", result)
	}
	jsonData := result["json_data"].(map[string]interface{})
	if jsonData["value"] != "vv-secret-4c1a2d" {
		t.Fatalf("action rule json_data = %#v", jsonData)
	}
}

func TestScraperRuntimeAdapterFailureLoggingEscapesControlCharacters(t *testing.T) {
	adapter := &scraperRuntimeAdapter{}
	logs := captureCrawlerLogs(t, cmn.DbgLvlError, func() {
		adapter.ReportFailure(context.Background(), scraper.Failure{
			RuleName: "rule\nname",
			Step:     3,
			Kind:     "plugin_call\r",
			Name:     "plugin\tname\x1b[31m",
			Err:      errors.New("failure\nrecord\r\t\x1b[31m"),
		})
	})
	for _, rawControl := range []string{"\r", "\t", "\x1b"} {
		if strings.Contains(logs, rawControl) {
			t.Fatalf("scraper failure log contains raw control sequence %q: %q", rawControl, logs)
		}
	}
	if strings.Contains(logs, "rule\nname") || strings.Contains(logs, "plugin\tname") || strings.Contains(logs, "failure\nrecord") {
		t.Fatalf("scraper failure log contains forged raw record content: %q", logs)
	}
	if strings.Count(logs, "\n") != 1 {
		t.Fatalf("scraper failure log produced %d lines, want 1: %q", strings.Count(logs, "\n"), logs)
	}
	for _, escaped := range []string{`rule\nname`, `plugin\tname\x1b[31m`, `failure\nrecord\r\t\x1b[31m`} {
		if !strings.Contains(logs, escaped) {
			t.Fatalf("scraper failure log missing escaped representation %q: %q", escaped, logs)
		}
	}
}

func TestCustomScriptPluginPipelineEncapsulatesScalarAndObjectXHR(t *testing.T) {
	tests := []struct {
		name string
		xhr  interface{}
		want []interface{}
	}{
		{
			name: "scalar collected XHR",
			xhr:  "{{test_key}}",
			want: []interface{}{"{{test_key}}"},
		},
		{
			name: "object collected XHR",
			xhr:  map[string]interface{}{"body": "{{test_key}}"},
			want: []interface{}{map[string]interface{}{"body": "{{test_key}}"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := newSecurityTestContext(t, "")
			pluginName := "security_probe_xhr_encapsulation"
			registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript("json_data", "xhr"))
			setSecurityTestKV(t, ctx, "test_key", "kv-xhr-secret")
			pageInfo := &PageInfo{ScrapedData: []ScrapedItem{{"title": "collected", "xhr": tt.xhr}}}
			_, result := runSecurityProbePipeline(t, ctx, pluginName, pageInfo, map[string]interface{}{}, []byte(`{"value":"rule"}`))
			xhr, ok := result["xhr"].([]interface{})
			if !ok || len(xhr) != len(tt.want) {
				t.Fatalf("xhr = %#v, want %#v", result["xhr"], tt.want)
			}
			if len(tt.want) == 1 {
				switch want := tt.want[0].(type) {
				case string:
					if xhr[0] != want {
						t.Fatalf("xhr[0] = %#v, want %q", xhr[0], want)
					}
				case map[string]interface{}:
					got, ok := xhr[0].(map[string]interface{})
					if !ok || got["body"] != want["body"] {
						t.Fatalf("xhr[0] = %#v, want %#v", xhr[0], want)
					}
				}
			}
			jsonData, ok := result["json_data"].(map[string]interface{})
			if !ok || jsonData["title"] != "collected" || jsonData["value"] != "rule" {
				t.Fatalf("json_data = %#v", result["json_data"])
			}
			for key := range jsonData {
				if strings.EqualFold(key, "xhr") {
					t.Fatalf("json_data unexpectedly contains XHR key %q: %#v", key, jsonData)
				}
			}
		})
	}
}
