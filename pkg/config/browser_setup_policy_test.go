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
	"encoding/json"
	"os"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBrowserSetupPolicyDefaultsAndNormalization(t *testing.T) {
	tests := []struct {
		name   string
		policy string
		want   string
	}{
		{name: "omitted", policy: "", want: BrowserSetupPolicyAlways},
		{name: "always", policy: "always", want: BrowserSetupPolicyAlways},
		{name: "session start", policy: "on_session_start", want: BrowserSetupPolicyOnSessionStart},
		{name: "session start normalized", policy: " On_Session_Start ", want: BrowserSetupPolicyOnSessionStart},
		{name: "unrecognized falls back to historical", policy: "sometimes", want: BrowserSetupPolicyAlways},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := Config{Crawler: Crawler{BrowserSetupPolicy: tc.policy}}
			c.validateCrawler()
			if got := c.Crawler.BrowserSetupPolicy; got != tc.want {
				t.Fatalf("validated policy = %q, want %q", got, tc.want)
			}
			if got := c.EffectiveBrowserSetupPolicy(); got != tc.want {
				t.Fatalf("effective policy = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseConfigDefaultsBrowserSetupPolicy(t *testing.T) {
	parsed, err := ParseConfig([]byte("crawler:\n  workers: 1\n"))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	if parsed.Crawler.BrowserSetupPolicy != BrowserSetupPolicyAlways {
		t.Fatalf("omitted browser_setup_policy = %q, want %q",
			parsed.Crawler.BrowserSetupPolicy, BrowserSetupPolicyAlways)
	}

	parsed, err = ParseConfig([]byte("crawler:\n  workers: 1\n  browser_setup_policy: On_Session_Start\n"))
	if err != nil {
		t.Fatalf("ParseConfig explicit policy: %v", err)
	}
	if parsed.Crawler.BrowserSetupPolicy != BrowserSetupPolicyOnSessionStart {
		t.Fatalf("explicit browser_setup_policy = %q, want %q",
			parsed.Crawler.BrowserSetupPolicy, BrowserSetupPolicyOnSessionStart)
	}
}

func TestCombineConfigsSourceBrowserPolicyOverrides(t *testing.T) {
	base := Config{Crawler: Crawler{
		ChangeUserAgent:    "never",
		BrowserSetupPolicy: BrowserSetupPolicyAlways,
	}}
	source := SourceConfig{Custom: map[string]interface{}{
		"crawler": map[string]interface{}{
			"change_useragent":     " ALWAYS ",
			"browser_setup_policy": " On_Session_Start ",
		},
	}}

	got := CombineConfigs(base, source)
	if got.Crawler.ChangeUserAgent != "always" {
		t.Fatalf("merged change_useragent = %q, want always", got.Crawler.ChangeUserAgent)
	}
	if got.Crawler.BrowserSetupPolicy != BrowserSetupPolicyOnSessionStart {
		t.Fatalf("merged browser_setup_policy = %q, want %q",
			got.Crawler.BrowserSetupPolicy, BrowserSetupPolicyOnSessionStart)
	}
	if base.Crawler.ChangeUserAgent != "never" || base.Crawler.BrowserSetupPolicy != BrowserSetupPolicyAlways {
		t.Fatalf("CombineConfigs mutated the base configuration: %+v", base.Crawler)
	}
}

func TestCombineConfigSourceBrowserPolicyJSONOverride(t *testing.T) {
	base := Config{Crawler: Crawler{
		ChangeUserAgent:    "never",
		BrowserSetupPolicy: BrowserSetupPolicyAlways,
	}}
	raw := json.RawMessage(`{
		"crawling_config":{"site":"https://example.test/","source_type":"website"},
		"custom":{"crawler":{
			"change_useragent":"On_Start",
			"browser_setup_policy":"on_session_start"
		}}
	}`)
	got, err := CombineConfig(base, raw)
	if err != nil {
		t.Fatalf("CombineConfig: %v", err)
	}
	if got.Crawler.ChangeUserAgent != "on_start" {
		t.Fatalf("merged change_useragent = %q, want on_start", got.Crawler.ChangeUserAgent)
	}
	if got.Crawler.BrowserSetupPolicy != BrowserSetupPolicyOnSessionStart {
		t.Fatalf("merged browser_setup_policy = %q, want %q",
			got.Crawler.BrowserSetupPolicy, BrowserSetupPolicyOnSessionStart)
	}
}

func TestCombineConfigsSourceBrowserPolicyInheritsWhenOmitted(t *testing.T) {
	base := Config{Crawler: Crawler{
		ChangeUserAgent:    "on_start",
		BrowserSetupPolicy: BrowserSetupPolicyOnSessionStart,
	}}
	got := CombineConfigs(base, SourceConfig{Custom: map[string]interface{}{
		"crawler": map[string]interface{}{"workers": float64(2)},
	}})
	if got.Crawler.ChangeUserAgent != "on_start" {
		t.Fatalf("omitted change_useragent = %q, want inherited on_start", got.Crawler.ChangeUserAgent)
	}
	if got.Crawler.BrowserSetupPolicy != BrowserSetupPolicyOnSessionStart {
		t.Fatalf("omitted browser_setup_policy = %q, want inherited %q",
			got.Crawler.BrowserSetupPolicy, BrowserSetupPolicyOnSessionStart)
	}
}

func TestCombineConfigsSourceBrowserPolicyEmptyUsesHistoricalDefault(t *testing.T) {
	base := Config{Crawler: Crawler{BrowserSetupPolicy: BrowserSetupPolicyOnSessionStart}}
	got := CombineConfigs(base, SourceConfig{Custom: map[string]interface{}{
		"crawler": map[string]interface{}{"browser_setup_policy": ""},
	}})
	if got.Crawler.BrowserSetupPolicy != BrowserSetupPolicyAlways {
		t.Fatalf("empty source policy = %q, want historical %q",
			got.Crawler.BrowserSetupPolicy, BrowserSetupPolicyAlways)
	}
}

func TestBrowserSetupPolicySchemaAndDefaultParity(t *testing.T) {
	load := func(path string) map[string]interface{} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var value map[string]interface{}
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		return value
	}

	global := load("../../schemas/crowler-config-schema.json")
	crawler := global["properties"].(map[string]interface{})["crawler"].(map[string]interface{})
	globalField := crawler["properties"].(map[string]interface{})["browser_setup_policy"].(map[string]interface{})
	if globalField["default"] != BrowserSetupPolicyAlways {
		t.Fatalf("global browser_setup_policy default = %v, want %q", globalField["default"], BrowserSetupPolicyAlways)
	}
	if !schemaEnumContains(globalField, BrowserSetupPolicyOnSessionStart) {
		t.Fatal("global schema does not allow on_session_start")
	}

	source := load("../../schemas/crowler-source-config-schema.json")
	custom := source["properties"].(map[string]interface{})["custom"].(map[string]interface{})
	customProps := custom["properties"].(map[string]interface{})
	crawlerOverride := customProps["crawler"].(map[string]interface{})
	overrideProps := crawlerOverride["properties"].(map[string]interface{})
	sourceField := overrideProps["browser_setup_policy"].(map[string]interface{})
	if !schemaEnumContains(sourceField, BrowserSetupPolicyOnSessionStart) {
		t.Fatal("source schema does not allow custom.crawler.browser_setup_policy=on_session_start")
	}
	if _, ok := overrideProps["change_useragent"]; !ok {
		t.Fatal("source schema does not expose custom.crawler.change_useragent")
	}

	raw, err := os.ReadFile("../../config.default")
	if err != nil {
		t.Fatalf("read config.default: %v", err)
	}
	var defaults map[string]interface{}
	if err := yaml.Unmarshal(raw, &defaults); err != nil {
		t.Fatalf("parse config.default: %v", err)
	}
	crawlerDefaults := defaults["crawler"].(map[string]interface{})
	if got := crawlerDefaults["browser_setup_policy"]; got != BrowserSetupPolicyAlways {
		t.Fatalf("config.default browser_setup_policy = %v, want %q", got, BrowserSetupPolicyAlways)
	}
}

func schemaEnumContains(field map[string]interface{}, want string) bool {
	values, ok := field["enum"].([]interface{})
	if !ok {
		return false
	}
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestCombineConfigsSourceBrowserPolicyIsIsolated(t *testing.T) {
	base := Config{Crawler: Crawler{BrowserSetupPolicy: BrowserSetupPolicyAlways}}
	first := CombineConfigs(base, SourceConfig{Custom: map[string]interface{}{
		"crawler": map[string]interface{}{"browser_setup_policy": "on_session_start"},
	}})
	second := CombineConfigs(base, SourceConfig{Custom: map[string]interface{}{
		"crawler": map[string]interface{}{"browser_setup_policy": "always"},
	}})
	if first.Crawler.BrowserSetupPolicy != BrowserSetupPolicyOnSessionStart {
		t.Fatalf("first source policy = %q", first.Crawler.BrowserSetupPolicy)
	}
	if second.Crawler.BrowserSetupPolicy != BrowserSetupPolicyAlways {
		t.Fatalf("second source policy = %q", second.Crawler.BrowserSetupPolicy)
	}
	if base.Crawler.BrowserSetupPolicy != BrowserSetupPolicyAlways {
		t.Fatalf("base policy changed to %q", base.Crawler.BrowserSetupPolicy)
	}
}
