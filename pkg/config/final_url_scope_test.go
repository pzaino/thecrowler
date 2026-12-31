package config

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

// TestCrawlingConfigEnforceFinalURLScopeStrictBool proves the new source-only
// option follows the same strict boolean contract as the other crawling
// overrides: omitted is nil, true/false are preserved, and malformed values are
// rejected instead of silently enabling or disabling a security check.
func TestCrawlingConfigEnforceFinalURLScopeStrictBool(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		want    *bool
		wantErr bool
	}{
		{"omitted", `{"site":"https://example.test/"}`, nil, false},
		{"true", `{"site":"https://example.test/","enforce_final_url_scope":true}`, boolPtr(true), false},
		{"false", `{"site":"https://example.test/","enforce_final_url_scope":false}`, boolPtr(false), false},
		{"null", `{"site":"https://example.test/","enforce_final_url_scope":null}`, nil, true},
		{"string", `{"site":"https://example.test/","enforce_final_url_scope":"true"}`, nil, true},
		{"number", `{"site":"https://example.test/","enforce_final_url_scope":1}`, nil, true},
		{"object", `{"site":"https://example.test/","enforce_final_url_scope":{}}`, nil, true},
		{"array", `{"site":"https://example.test/","enforce_final_url_scope":[]}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var crawling CrawlingConfig
			err := json.Unmarshal([]byte(tc.raw), &crawling)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected a decode error")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected decode error: %v", err)
			}
			if tc.want == nil {
				if crawling.EnforceFinalURLScope != nil {
					t.Fatalf("omitted key decoded to %v, want nil", *crawling.EnforceFinalURLScope)
				}
				return
			}
			if crawling.EnforceFinalURLScope == nil || *crawling.EnforceFinalURLScope != *tc.want {
				t.Fatalf("enforce_final_url_scope = %v, want %v", crawling.EnforceFinalURLScope, *tc.want)
			}
		})
	}
}

// TestCombineConfigEnforceFinalURLScope proves the raw source-document path
// used by CrawlWebsite accepts the opt-in and rejects malformed values before
// the browser starts.
func TestCombineConfigEnforceFinalURLScope(t *testing.T) {
	valid := json.RawMessage(`{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":true}}`)
	if _, err := CombineConfig(*NewConfig(), valid); err != nil {
		t.Fatalf("valid source document rejected: %v", err)
	}
	for _, raw := range []string{
		`{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":null}}`,
		`{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":"true"}}`,
		`{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":1}}`,
	} {
		if _, err := CombineConfig(*NewConfig(), json.RawMessage(raw)); err == nil {
			t.Fatalf("malformed source document accepted: %s", raw)
		}
	}
}

// TestCrawlingConfigEnforceFinalURLScopeRoundTrip proves the option survives the
// API/stored-document marshal-unmarshal path.
func TestCrawlingConfigEnforceFinalURLScopeRoundTrip(t *testing.T) {
	src := SourceConfig{
		Version:       "1.0",
		FormatVersion: "1.0.0",
		SourceName:    "scope-round-trip",
		CrawlingConfig: CrawlingConfig{
			Site:                 "https://example.test/",
			SourceType:           "website",
			EnforceFinalURLScope: boolPtr(true),
		},
	}
	raw, err := json.Marshal(src)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded SourceConfig
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.CrawlingConfig.EnforceFinalURLScope == nil || !*decoded.CrawlingConfig.EnforceFinalURLScope {
		t.Fatalf("enforce_final_url_scope lost in round trip: %v", decoded.CrawlingConfig.EnforceFinalURLScope)
	}
}

// TestSourceSchemaSupportsEnforceFinalURLScope pins the public source schema
// property and its boolean type.
func TestSourceSchemaSupportsEnforceFinalURLScope(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-source-config-schema.json")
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
	crawling := schemaDocument.Properties["crawling_config"].Properties
	rawProperty := crawling["enforce_final_url_scope"]
	if len(rawProperty) == 0 {
		t.Fatal("crawling_config.enforce_final_url_scope schema missing")
	}
	var property struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(rawProperty, &property); err != nil {
		t.Fatal(err)
	}
	if property.Type != "boolean" {
		t.Fatalf("enforce_final_url_scope schema type = %q, want boolean", property.Type)
	}

	wrapper := json.RawMessage(`{"type":"object","properties":{"enforce_final_url_scope":` + string(rawProperty) + `},"required":["enforce_final_url_scope"]}`)
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(wrapper); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		document   string
		wantIssues bool
	}{
		{"true", `{"enforce_final_url_scope":true}`, false},
		{"false", `{"enforce_final_url_scope":false}`, false},
		{"null", `{"enforce_final_url_scope":null}`, true},
		{"number", `{"enforce_final_url_scope":1}`, true},
		{"object", `{"enforce_final_url_scope":{}}`, true},
		{"array", `{"enforce_final_url_scope":[]}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := schema.ValidateBytes(context.Background(), []byte(tc.document))
			if err != nil {
				t.Fatalf("schema validation error: %v", err)
			}
			if got := len(issues) != 0; got != tc.wantIssues {
				t.Fatalf("issues = %v, want issues = %v: %v", got, tc.wantIssues, issues)
			}
		})
	}
}
