// Copyright 2023 Paolo Fabio Zaino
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

package config

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

func TestCheckForRobotsDefaultDisabled(t *testing.T) {
	cfg := NewConfig()
	if cfg.Crawler.CheckForRobots {
		t.Fatal("check_for_robots must default to false")
	}
}

// TestCheckForRobotsSourceOverrideMatrix is the precedence table for the
// source-scoped robots opt-in: omitted inherits, explicit values win.
func TestCheckForRobotsSourceOverrideMatrix(t *testing.T) {
	for _, tc := range []struct {
		name        string
		global      bool
		source      *bool
		effective   bool
		wantPresent bool
	}{
		{"omitted inherits disabled", false, nil, false, false},
		{"omitted inherits enabled", true, nil, true, false},
		{"explicit true enables", false, boolPtr(true), true, true},
		{"explicit false disables", true, boolPtr(false), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := mergeTestBase()
			base.Crawler.CheckForRobots = tc.global
			merged := CombineConfigs(base, SourceConfig{
				CrawlingConfig: CrawlingConfig{CheckForRobots: tc.source},
			})
			if merged.Crawler.CheckForRobots != tc.effective {
				t.Fatalf("effective = %v, want %v", merged.Crawler.CheckForRobots, tc.effective)
			}
			// The process-global configuration is copied by value and must
			// never receive a source override.
			if base.Crawler.CheckForRobots != tc.global {
				t.Fatalf("base config mutated: %v -> %v", tc.global, base.Crawler.CheckForRobots)
			}
			// Two merged sources must not share state.
			other := CombineConfigs(base, SourceConfig{
				CrawlingConfig: CrawlingConfig{CheckForRobots: boolPtr(!tc.effective)},
			})
			if other.Crawler.CheckForRobots == merged.Crawler.CheckForRobots && tc.source != nil {
				t.Fatal("merged source configurations shared the robots policy")
			}
		})
	}
}

func TestCheckForRobotsStrictBoolean(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{"omitted", `{"site":"https://example.test/"}`, false},
		{"true", `{"site":"https://example.test/","check_for_robots":true}`, false},
		{"false", `{"site":"https://example.test/","check_for_robots":false}`, false},
		{"null", `{"site":"https://example.test/","check_for_robots":null}`, true},
		{"string", `{"site":"https://example.test/","check_for_robots":"false"}`, true},
		{"number", `{"site":"https://example.test/","check_for_robots":1}`, true},
		{"array", `{"site":"https://example.test/","check_for_robots":[]}`, true},
		{"object", `{"site":"https://example.test/","check_for_robots":{}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var crawling CrawlingConfig
			err := json.Unmarshal([]byte(tc.raw), &crawling)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected a decode error")
				}
				if !strings.Contains(err.Error(), "check_for_robots") {
					t.Fatalf("error must name the field, got: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected decode error: %v", err)
			}
			switch tc.name {
			case "omitted":
				if crawling.CheckForRobots != nil {
					t.Fatal("an omitted key must decode to nil (inherit)")
				}
			case "true":
				if crawling.CheckForRobots == nil || !*crawling.CheckForRobots {
					t.Fatal("explicit true was not preserved")
				}
			case "false":
				if crawling.CheckForRobots == nil || *crawling.CheckForRobots {
					t.Fatal("explicit false was not preserved")
				}
			}
		})
	}
}

func TestCrawlingConfigIsEmptyDetectsRobotsOnlyOverride(t *testing.T) {
	if !(CrawlingConfig{}).IsEmpty() {
		t.Fatal("a zero crawling config must be empty")
	}
	for _, value := range []bool{true, false} {
		if (CrawlingConfig{CheckForRobots: boolPtr(value)}).IsEmpty() {
			t.Fatalf("a robots-only override (%v) must not be treated as empty", value)
		}
	}
}

// TestCheckForRobotsStoredDocumentRoundTrip proves an explicit false survives
// persistence and reload rather than degrading to "inherit".
func TestCheckForRobotsStoredDocumentRoundTrip(t *testing.T) {
	disabled := false
	source := SourceConfig{
		Version:       "1.0",
		FormatVersion: "1.0.0",
		SourceName:    "robots round trip",
		CrawlingConfig: CrawlingConfig{
			Site:           "https://example.test/",
			CheckForRobots: &disabled,
		},
	}
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	stored, err := DecodeSourceConfig(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if stored.CrawlingConfig.CheckForRobots == nil || *stored.CrawlingConfig.CheckForRobots {
		t.Fatalf("explicit false lost: %v", stored.CrawlingConfig.CheckForRobots)
	}
	session, err := DecodeSourceSessionConfig(raw)
	if err != nil {
		t.Fatalf("session decode: %v", err)
	}
	if session.CrawlingConfig.CheckForRobots == nil || *session.CrawlingConfig.CheckForRobots {
		t.Fatalf("session decode lost explicit false: %v", session.CrawlingConfig.CheckForRobots)
	}

	base := mergeTestBase()
	base.Crawler.CheckForRobots = true
	if got := CombineConfigs(base, stored); got.Crawler.CheckForRobots {
		t.Fatal("stored explicit false must disable robots checking")
	}
}

// TestCheckForRobotsSchemaAndDefaultParity keeps the two authoritative
// schemas and the shipped example aligned with the Go contract.
func TestCheckForRobotsSchemaAndDefaultParity(t *testing.T) {
	loadSchema := func(path string) map[string]interface{} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var schema map[string]interface{}
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		return schema
	}
	property := func(schema map[string]interface{}, section string) map[string]interface{} {
		properties, ok := schema["properties"].(map[string]interface{})
		if !ok {
			t.Fatal("schema has no properties")
		}
		block, ok := properties[section].(map[string]interface{})
		if !ok {
			t.Fatalf("schema has no %s section", section)
		}
		fields, ok := block["properties"].(map[string]interface{})
		if !ok {
			t.Fatalf("schema %s has no properties", section)
		}
		field, ok := fields["check_for_robots"].(map[string]interface{})
		if !ok {
			t.Fatalf("schema %s has no check_for_robots property", section)
		}
		return field
	}

	global := property(loadSchema("../../schemas/crowler-config-schema.json"), "crawler")
	if global["type"] != "boolean" {
		t.Fatalf("global check_for_robots type = %v, want boolean", global["type"])
	}
	if global["default"] != false {
		t.Fatalf("global check_for_robots default = %v, want false", global["default"])
	}
	globalDescription, _ := global["description"].(string)
	lowerGlobalDescription := strings.ToLower(globalDescription)
	if !strings.Contains(lowerGlobalDescription, "best-effort") ||
		!strings.Contains(globalDescription, "RFC 9309") ||
		strings.Contains(lowerGlobalDescription, "deny the origin") {
		t.Fatalf("global schema description does not describe best-effort handling and its RFC 9309 difference: %q", globalDescription)
	}

	sourceSchema := loadSchema("../../schemas/crowler-source-config-schema.json")
	source := property(sourceSchema, "crawling_config")
	if source["type"] != "boolean" {
		t.Fatalf("source check_for_robots type = %v, want boolean", source["type"])
	}
	sourceDescription, _ := source["description"].(string)
	lowerSourceDescription := strings.ToLower(sourceDescription)
	if !strings.Contains(lowerSourceDescription, "best-effort") ||
		!strings.Contains(sourceDescription, "RFC 9309") ||
		strings.Contains(lowerSourceDescription, "deny the origin") {
		t.Fatalf("source schema description does not describe best-effort handling and its RFC 9309 difference: %q", sourceDescription)
	}
	crawling := sourceSchema["properties"].(map[string]interface{})["crawling_config"].(map[string]interface{})
	if crawling["additionalProperties"] != false {
		t.Fatal("source crawling_config must keep additionalProperties:false")
	}

	raw, err := os.ReadFile("../../config.default")
	if err != nil {
		t.Fatalf("read config.default: %v", err)
	}
	var defaultConfig map[string]interface{}
	if err := yaml.Unmarshal(raw, &defaultConfig); err != nil {
		t.Fatalf("parse config.default: %v", err)
	}
	crawlerSection, ok := defaultConfig["crawler"].(map[string]interface{})
	if !ok {
		t.Fatal("config.default has no crawler section")
	}
	if value, present := crawlerSection["check_for_robots"]; !present || value != false {
		t.Fatalf("config.default crawler.check_for_robots = %v (present=%v), want false", value, present)
	}

	// Validate the shipped per-source example and the malformed-value
	// contract through the authoritative schema.
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(mustReadFile(t, "../../schemas/crowler-source-config-schema.json")); err != nil {
		t.Fatalf("parse source schema: %v", err)
	}
	example := mustReadFile(t, "../../examples/source-crawling-options.json")
	issues, err := schema.ValidateBytes(context.Background(), example)
	if err != nil {
		t.Fatalf("schema validation error: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("shipped example rejected by the source schema: %v", issues)
	}

	sourceCrawlingSection := sourceSchema["properties"].(map[string]interface{})["crawling_config"].(map[string]interface{})
	wrapper := map[string]interface{}{
		"type":       "object",
		"properties": map[string]interface{}{"check_for_robots": sourceCrawlingSection["properties"].(map[string]interface{})["check_for_robots"]},
		"required":   []string{"check_for_robots"},
	}
	wrapperRaw, err := json.Marshal(wrapper)
	if err != nil {
		t.Fatalf("marshal wrapper schema: %v", err)
	}
	valueSchema := &jsonschema.Schema{}
	if err := valueSchema.UnmarshalJSON(wrapperRaw); err != nil {
		t.Fatalf("parse value schema: %v", err)
	}
	for _, tc := range []struct {
		name       string
		document   string
		wantIssues bool
	}{
		{"true", `{"check_for_robots":true}`, false},
		{"false", `{"check_for_robots":false}`, false},
		{"null", `{"check_for_robots":null}`, true},
		{"number", `{"check_for_robots":1}`, true},
		{"object", `{"check_for_robots":{}}`, true},
		{"array", `{"check_for_robots":[]}`, true},
	} {
		t.Run("schema "+tc.name, func(t *testing.T) {
			issues, err := valueSchema.ValidateBytes(context.Background(), []byte(tc.document))
			if err != nil {
				t.Fatalf("schema validation error: %v", err)
			}
			if got := len(issues) != 0; got != tc.wantIssues {
				t.Fatalf("issues = %v, want issues = %v: %v", got, tc.wantIssues, issues)
			}
		})
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}
