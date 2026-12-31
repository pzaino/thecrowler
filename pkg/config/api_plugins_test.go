package config

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	yamlv3 "gopkg.in/yaml.v3"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

func sameStringList(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestAPIPluginsYAMLConfigurationParsing(t *testing.T) {
	tests := []struct {
		name        string
		pluginsYAML string
		wantEnabled bool
		wantTimeout int
		wantAllowed []string
	}{
		{
			name:        "omitted allowlist",
			pluginsYAML: "enabled: true\n    timeout: 30\n",
			wantEnabled: true,
			wantTimeout: 30,
		},
		{
			name:        "canonical empty allowlist",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allow: []\n",
			wantEnabled: true,
			wantTimeout: 30,
		},
		{
			name:        "canonical wildcard",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allow: [\"*\"]\n",
			wantEnabled: true,
			wantTimeout: 30,
			wantAllowed: []string{"*"},
		},
		{
			name:        "canonical named entries preserve normalization input",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allow: [\" alpha \", beta, alpha]\n",
			wantEnabled: true,
			wantTimeout: 30,
			wantAllowed: []string{" alpha ", "beta", "alpha"},
		},
		{
			name:        "legacy allowed alias",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allowed: [legacy, \"*\"]\n",
			wantEnabled: true,
			wantTimeout: 30,
			wantAllowed: []string{"legacy", "*"},
		},
		{
			name:        "legacy explicit empty allowlist",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allowed: []\n",
			wantEnabled: true,
			wantTimeout: 30,
		},
		{
			name:        "both properties prefer legacy",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allow: [canonical]\n    allowed: [legacy]\n",
			wantEnabled: true,
			wantTimeout: 30,
			wantAllowed: []string{"legacy"},
		},
		{
			name:        "both properties legacy explicit empty wins",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allow: [\"*\"]\n    allowed: []\n",
			wantEnabled: true,
			wantTimeout: 30,
		},
		{
			name:        "both properties canonical empty does not override legacy",
			pluginsYAML: "enabled: true\n    timeout: 30\n    allow: []\n    allowed: [legacy]\n",
			wantEnabled: true,
			wantTimeout: 30,
			wantAllowed: []string{"legacy"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := "crawler:\n  workers: 1\napi:\n  plugins:\n    " + tc.pluginsYAML
			parsed, err := ParseConfig([]byte(raw))
			if err != nil {
				t.Fatalf("ParseConfig: %v", err)
			}
			plugins := parsed.API.Plugins
			if plugins.Enabled != tc.wantEnabled || plugins.Timeout != tc.wantTimeout {
				t.Fatalf("parsed plugins enabled=%v timeout=%d, want %v/%d",
					plugins.Enabled, plugins.Timeout, tc.wantEnabled, tc.wantTimeout)
			}
			if !sameStringList(plugins.Allowed, tc.wantAllowed) {
				t.Fatalf("parsed allowlist = %#v, want %#v", plugins.Allowed, tc.wantAllowed)
			}
		})
	}
}

func TestAPIPluginsJSONConfigParsingMatchesYAML(t *testing.T) {
	parsed, err := ParseConfig([]byte(`{"crawler":{"workers":1},"api":{"plugins":{"enabled":true,"timeout":30,"allow":["*"]}}}`))
	if err != nil {
		t.Fatalf("ParseConfig JSON: %v", err)
	}
	if !parsed.API.Plugins.Enabled || parsed.API.Plugins.Timeout != 30 ||
		!sameStringList(parsed.API.Plugins.Allowed, []string{"*"}) {
		t.Fatalf("parsed JSON plugins = %+v, want wildcard allowlist", parsed.API.Plugins)
	}
}

func TestAPIPluginsYAMLv3AliasAndPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		yaml string
		want []string
	}{
		{
			name: "canonical",
			yaml: "api:\n  plugins:\n    enabled: true\n    allow: [canonical]\n",
			want: []string{"canonical"},
		},
		{
			name: "legacy alias",
			yaml: "api:\n  plugins:\n    enabled: true\n    allowed: [legacy]\n",
			want: []string{"legacy"},
		},
		{
			name: "both prefer legacy including explicit empty",
			yaml: "api:\n  plugins:\n    enabled: true\n    allow: [\"*\"]\n    allowed: []\n",
			want: nil,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var doc struct {
				API struct {
					Plugins APIPlugins `yaml:"plugins"`
				} `yaml:"api"`
			}
			if err := yamlv3.Unmarshal([]byte(tc.yaml), &doc); err != nil {
				t.Fatalf("yaml.v3 unmarshal: %v", err)
			}
			if !sameStringList(doc.API.Plugins.Allowed, tc.want) {
				t.Fatalf("yaml.v3 allowlist = %#v, want %#v", doc.API.Plugins.Allowed, tc.want)
			}
		})
	}
}

func TestAPIPluginsConflictWarningAndPrecedence(t *testing.T) {
	oldWriter := log.Writer()
	oldFlags := log.Flags()
	var output strings.Builder
	log.SetOutput(&output)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})

	parsed, err := ParseConfig([]byte(`
crawler:
  workers: 1
api:
  plugins:
    enabled: true
    allow: [canonical]
    allowed: [legacy]
`))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if !sameStringList(parsed.API.Plugins.Allowed, []string{"legacy"}) {
		t.Fatalf("conflicting allowlist = %#v, want legacy precedence", parsed.API.Plugins.Allowed)
	}
	logText := output.String()
	if !strings.Contains(logText, "conflicting") || !strings.Contains(logText, `"allow"`) ||
		!strings.Contains(logText, `"allowed"`) || !strings.Contains(logText, "precedence") {
		t.Fatalf("conflicting configuration warning missing or unclear: %q", logText)
	}
}

func TestAPIPluginsLoadConfigFileCompatibility(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want []string
	}{
		{
			name: "canonical allow file",
			body: "crawler:\n  workers: 1\napi:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [canonical]\n",
			want: []string{"canonical"},
		},
		{
			name: "legacy allowed file",
			body: "crawler:\n  workers: 1\napi:\n  plugins:\n    enabled: true\n    timeout: 30\n    allowed: [legacy]\n",
			want: []string{"legacy"},
		},
		{
			name: "conflicting file prefers legacy",
			body: "crawler:\n  workers: 1\napi:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n    allowed: []\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			loaded, err := LoadConfig(path)
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if !loaded.API.Plugins.Enabled || loaded.API.Plugins.Timeout != 30 {
				t.Fatalf("loaded plugin settings enabled=%v timeout=%d", loaded.API.Plugins.Enabled, loaded.API.Plugins.Timeout)
			}
			if !sameStringList(loaded.API.Plugins.Allowed, tc.want) {
				t.Fatalf("loaded allowlist = %#v, want %#v", loaded.API.Plugins.Allowed, tc.want)
			}
		})
	}
}

func TestAPIPluginsSchemaAndDefaultParity(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-config-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemaDocument struct {
		Properties map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaData, &schemaDocument); err != nil {
		t.Fatal(err)
	}
	pluginsRaw := schemaDocument.Properties["api"].Properties["plugins"]
	if len(pluginsRaw) == 0 {
		t.Fatal("api.plugins schema not found")
	}
	pluginsSchema := &jsonschema.Schema{}
	if err := pluginsSchema.UnmarshalJSON(pluginsRaw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		raw   string
		valid bool
	}{
		{name: "enabled with omitted allowlist", raw: `{"enabled":true}`, valid: true},
		{name: "canonical empty", raw: `{"enabled":true,"timeout":30,"allow":[]}`, valid: true},
		{name: "canonical wildcard", raw: `{"enabled":true,"timeout":30,"allow":["*"]}`, valid: true},
		{name: "literal partial wildcard", raw: `{"enabled":true,"allow":["plugin_*"]}`, valid: true},
		{name: "legacy alias", raw: `{"enabled":true,"allowed":["legacy"]}`, valid: true},
		{name: "conflicting properties accepted with runtime precedence", raw: `{"enabled":true,"allow":["canonical"],"allowed":["legacy"]}`, valid: true},
		{name: "allow must be array", raw: `{"enabled":true,"allow":"*"}`, valid: false},
		{name: "allow items must be strings", raw: `{"enabled":true,"allow":[1]}`, valid: false},
		{name: "unknown property rejected", raw: `{"enabled":true,"unknown":[]}`, valid: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := pluginsSchema.ValidateBytes(context.Background(), []byte(tc.raw))
			if err != nil {
				t.Fatalf("schema validation error: %v", err)
			}
			if got := len(issues) == 0; got != tc.valid {
				t.Fatalf("schema valid = %v, want %v: %v", got, tc.valid, issues)
			}
		})
	}
	if strings.Contains(string(pluginsRaw), "If empty, all plugins are allowed") {
		t.Fatal("api.plugins schema still describes an empty allowlist as allow-all")
	}
	var pluginsSchemaMap map[string]interface{}
	if err := json.Unmarshal(pluginsRaw, &pluginsSchemaMap); err != nil {
		t.Fatal(err)
	}
	properties, _ := pluginsSchemaMap["properties"].(map[string]interface{})
	allowProperty, _ := properties["allow"].(map[string]interface{})
	description, _ := allowProperty["description"].(string)
	if !strings.Contains(description, `"*"`) || !strings.Contains(description, "denies all") ||
		!strings.Contains(description, "allowed") {
		t.Fatalf("api.plugins.allow schema description incomplete: %q", description)
	}

	// config.default must use the canonical key and load through the runtime
	// parser with plugins disabled and the explicit wildcard allowlist used as
	// the shipped first-time-user default.
	defaultData, err := os.ReadFile("../../config.default")
	if err != nil {
		t.Fatal(err)
	}
	var defaultDoc map[string]interface{}
	if err := yamlv3.Unmarshal(defaultData, &defaultDoc); err != nil {
		t.Fatalf("parse config.default: %v", err)
	}
	apiSection, _ := defaultDoc["api"].(map[string]interface{})
	pluginsSection, _ := apiSection["plugins"].(map[string]interface{})
	if _, ok := pluginsSection["allow"]; !ok {
		t.Fatal("config.default api.plugins does not use canonical key allow")
	}
	if _, ok := pluginsSection["allowed"]; ok {
		t.Fatal("config.default still documents deprecated api.plugins.allowed")
	}
	parsedDefault, err := ParseConfig(defaultData)
	if err != nil {
		t.Fatalf("ParseConfig(config.default): %v", err)
	}
	if parsedDefault.API.Plugins.Enabled {
		t.Fatal("config.default enables API plugins by default")
	}
	if !sameStringList(parsedDefault.API.Plugins.Allowed, []string{"*"}) {
		t.Fatalf("config.default API plugin allowlist = %#v, want [\"*\"]", parsedDefault.API.Plugins.Allowed)
	}
}
