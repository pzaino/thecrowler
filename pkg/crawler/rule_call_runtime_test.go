package crawler

import (
	"strings"
	"testing"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
)

func TestRuleCallRuntimeStateDepthAndBudget(t *testing.T) {
	s := newRuleCallRuntimeState()
	s.maxDepth = 1
	s.maxPerSource = 1
	if err := s.beforeCall("1", "loop-a"); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if err := s.beforeCall("1", "loop-b"); err == nil {
		t.Fatal("expected depth error")
	}
	s.afterCall("loop-a")
	if err := s.beforeCall("1", "loop-c"); err == nil {
		t.Fatal("expected per-source budget error")
	}
}

func TestRuleCallRuntimeStateLoopDetection(t *testing.T) {
	s := newRuleCallRuntimeState()
	if err := s.beforeCall("1", "loop-a"); err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if err := s.beforeCall("1", "loop-a"); err == nil {
		t.Fatal("expected loop detection error")
	}
}

func TestInterpolateRuleCallParamCompatibility(t *testing.T) {
	oldKV := cmn.KVStore
	cmn.KVStore = cmn.NewKeyValueStore()
	t.Cleanup(func() { cmn.KVStore = oldKV })

	ctx := &ProcessContext{
		SelID:  7,
		source: &cdb.Source{ID: 19, URL: "https://example.test/source"},
	}
	props := cmn.NewKVStoreProperty(false, false, true, false, "security-test", ctx.GetContextID(), "string")
	for key, value := range map[string]string{
		"rule_key":      "rule-secret-value",
		"o'reilly_key":  "apostrophe-rule-secret",
		"recursive_key": "{{rule_key}}",
	} {
		if err := cmn.KVStore.Set(key, value, props); err != nil {
			t.Fatalf("KVStore.Set(%q): %v", key, err)
		}
	}

	tests := []struct {
		name  string
		input string
		want  interface{}
	}{
		{name: "ordinary string", input: "O'Reilly", want: "O'Reilly"},
		{name: "kvstore reference", input: "{{rule_key}}", want: "rule-secret-value"},
		{name: "kvstore reference surrounding whitespace", input: "  {{  rule_key  }}  ", want: "rule-secret-value"},
		{name: "kvstore key with apostrophe", input: "{{o'reilly_key}}", want: "apostrophe-rule-secret"},
		{name: "kvstore value is not recursively interpolated", input: "{{recursive_key}}", want: "{{rule_key}}"},
		{name: "missing kvstore key preserves original value", input: "{{missing_key}}", want: "{{missing_key}}"},
		{name: "source URL reference", input: "%source_url%", want: "https://example.test/source"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := interpolateRuleCallParam(ctx, nil, tt.input); got != tt.want {
				t.Fatalf("interpolateRuleCallParam(%q) = %T(%v), want %T(%v)", tt.input, got, got, tt.want, tt.want)
			}
		})
	}
}

func TestExecuteRuleCallLoggingEscapesControlCharactersAndRedactsParameters(t *testing.T) {
	oldKV := cmn.KVStore
	cmn.KVStore = cmn.NewKeyValueStore()
	t.Cleanup(func() { cmn.KVStore = oldKV })

	const secret = "rule-call-synthetic-secret-8e3c1a"
	ctx := &ProcessContext{
		SelID:  7,
		source: &cdb.Source{ID: 19, URL: "https://example.test/source"},
		re:     &rules.RuleEngine{},
		config: cfg.Config{Plugins: cfg.PluginsConfig{PluginsTimeout: 1}},
	}
	pluginName := "missing\nplugin\t\x1b[31m-tail"
	caller := "caller\r\x1b[32m-tail"
	logs := captureCrawlerLogs(t, cmn.DbgLvlError, func() {
		result := executeRuleCall(ctx, nil, RuleCallRequest{
			Kind:       RuleCallKindPlugin,
			PluginName: pluginName,
			Caller:     caller,
			RuleName:   "security-rule",
			RuleFamily: "security-family",
			RuleGroup:  "security-group",
			Params:     map[string]interface{}{"secret": secret},
		})
		if result.Success {
			t.Fatal("executeRuleCall unexpectedly succeeded for missing plugin")
		}
	})
	if strings.Contains(logs, secret) {
		t.Fatalf("rule call diagnostic logs exposed parameter secret: %s", logs)
	}
	for _, rawControl := range []string{"\r", "\t", "\x1b"} {
		if strings.Contains(logs, rawControl) {
			t.Fatalf("rule call diagnostic logs contain raw control sequence %q: %q", rawControl, logs)
		}
	}
	if strings.Contains(logs, "missing\nplugin") || strings.Contains(logs, "caller\r") {
		t.Fatalf("rule call diagnostic logs contain forged raw line content: %q", logs)
	}
	if !strings.Contains(logs, `missing\nplugin\t\x1b[31m-tail`) || !strings.Contains(logs, `caller\r\x1b[32m-tail`) {
		t.Fatalf("rule call diagnostic logs do not contain safely escaped fields: %q", logs)
	}
	if strings.Count(logs, "\n") != 1 {
		t.Fatalf("rule call error produced %d log lines, want 1: %q", strings.Count(logs, "\n"), logs)
	}
}

func TestExecuteRuleCallSuccessLoggingEscapesControlCharacters(t *testing.T) {
	ctx := newSecurityTestContext(t, "")
	pluginName := "rule_success\nplugin\t\x1b[31m-tail"
	caller := "rule_caller\r\x1b[32m-tail"
	registerSecurityTestPlugin(t, ctx, pluginName, securityProbePluginScript("secret"))
	const secret = "rule-call-success-secret-4f2a8c"
	logs := captureCrawlerLogs(t, cmn.DbgLvlDebug3, func() {
		result := executeRuleCall(ctx, nil, RuleCallRequest{
			Kind:       RuleCallKindPlugin,
			PluginName: pluginName,
			Caller:     caller,
			RuleName:   "security-rule",
			RuleFamily: "security-family",
			RuleGroup:  "security-group",
			Params:     map[string]interface{}{"secret": secret},
		})
		if !result.Success {
			t.Fatalf("executeRuleCall failed: %s", result.Error)
		}
	})
	if strings.Contains(logs, secret) {
		t.Fatalf("rule call success log exposed parameter secret: %s", logs)
	}
	for _, rawControl := range []string{"\r", "\t", "\x1b"} {
		if strings.Contains(logs, rawControl) {
			t.Fatalf("rule call success log contains raw control sequence %q: %q", rawControl, logs)
		}
	}
	if !strings.Contains(logs, `rule_success\nplugin\t\x1b[31m-tail`) ||
		!strings.Contains(logs, `rule_caller\r\x1b[32m-tail`) {
		t.Fatalf("rule call success log does not contain safely escaped fields: %q", logs)
	}
	if strings.Count(logs, "\n") != 1 {
		t.Fatalf("rule call success produced %d log lines, want 1: %q", strings.Count(logs, "\n"), logs)
	}
}
