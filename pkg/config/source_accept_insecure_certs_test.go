package config

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"gopkg.in/yaml.v2"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

func TestCrawlingConfigAcceptInsecureCertsStrictBool(t *testing.T) {
	for _, tc := range []struct {
		name    string
		raw     string
		want    *bool
		wantErr bool
	}{
		{"omitted", `{"site":"https://example.test/"}`, nil, false},
		{"true", `{"site":"https://example.test/","accept_insecure_certs":true}`, boolPtr(true), false},
		{"false", `{"site":"https://example.test/","accept_insecure_certs":false}`, boolPtr(false), false},
		{"null", `{"site":"https://example.test/","accept_insecure_certs":null}`, nil, true},
		{"string", `{"site":"https://example.test/","accept_insecure_certs":"true"}`, nil, true},
		{"number", `{"site":"https://example.test/","accept_insecure_certs":1}`, nil, true},
		{"object", `{"site":"https://example.test/","accept_insecure_certs":{}}`, nil, true},
		{"array", `{"site":"https://example.test/","accept_insecure_certs":[]}`, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var crawling CrawlingConfig
			err := json.Unmarshal([]byte(tc.raw), &crawling)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected decode error")
				}
				if !strings.Contains(err.Error(), "accept_insecure_certs") {
					t.Fatalf("error must name the field, got: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected decode error: %v", err)
			}
			if tc.want == nil {
				if crawling.AcceptInsecureCerts != nil {
					t.Fatalf("omitted key decoded to %v, want nil", *crawling.AcceptInsecureCerts)
				}
				return
			}
			if crawling.AcceptInsecureCerts == nil || *crawling.AcceptInsecureCerts != *tc.want {
				t.Fatalf("accept_insecure_certs = %v, want %v", crawling.AcceptInsecureCerts, *tc.want)
			}
		})
	}
}

func TestCrawlingConfigAcceptInsecureCertsYAMLStrictBool(t *testing.T) {
	valid := []byte("site: https://example.test/\naccept_insecure_certs: true\n")
	var crawling CrawlingConfig
	if err := yaml.Unmarshal(valid, &crawling); err != nil {
		t.Fatalf("valid YAML rejected: %v", err)
	}
	if crawling.AcceptInsecureCerts == nil || !*crawling.AcceptInsecureCerts {
		t.Fatalf("YAML accept_insecure_certs lost: %v", crawling.AcceptInsecureCerts)
	}
	for _, raw := range []string{
		"site: https://example.test/\naccept_insecure_certs: null\n",
		"site: https://example.test/\naccept_insecure_certs: \"true\"\n",
		"site: https://example.test/\naccept_insecure_certs: 1\n",
	} {
		var decoded CrawlingConfig
		if err := yaml.Unmarshal([]byte(raw), &decoded); err == nil {
			t.Fatalf("malformed YAML accepted: %q", raw)
		}
	}
}

func TestCombineConfigAcceptInsecureCertsAndIsolation(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"omitted", `{"crawling_config":{"site":"https://example.test/"}}`, false},
		{"explicit false", `{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":false}}`, false},
		{"explicit true", `{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := mergeTestBase()
			if _, err := CombineConfig(base, json.RawMessage(tc.raw)); err != nil {
				t.Fatalf("CombineConfig: %v", err)
			}
			decoded, err := DecodeSourceConfig(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("DecodeSourceConfig: %v", err)
			}
			if got := decoded.CrawlingConfig.EffectiveAcceptInsecureCerts(); got != tc.want {
				t.Fatalf("effective accept_insecure_certs = %v, want %v", got, tc.want)
			}
		})
	}

	base := mergeTestBase()
	permissiveRaw := json.RawMessage(
		`{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":true}}`)
	strictRaw := json.RawMessage(
		`{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":false}}`)
	omittedRaw := json.RawMessage(
		`{"crawling_config":{"site":"https://example.test/"}}`)
	for _, raw := range []json.RawMessage{permissiveRaw, strictRaw, omittedRaw} {
		if _, err := CombineConfig(base, raw); err != nil {
			t.Fatalf("CombineConfig: %v", err)
		}
	}
	permissive, err := DecodeSourceConfig(permissiveRaw)
	if err != nil {
		t.Fatal(err)
	}
	strict, err := DecodeSourceConfig(strictRaw)
	if err != nil {
		t.Fatal(err)
	}
	omitted, err := DecodeSourceConfig(omittedRaw)
	if err != nil {
		t.Fatal(err)
	}
	if !permissive.CrawlingConfig.EffectiveAcceptInsecureCerts() ||
		strict.CrawlingConfig.EffectiveAcceptInsecureCerts() ||
		omitted.CrawlingConfig.EffectiveAcceptInsecureCerts() {
		t.Fatalf("certificate policy leaked between sources: permissive=%v strict=%v omitted=%v",
			permissive.CrawlingConfig.EffectiveAcceptInsecureCerts(),
			strict.CrawlingConfig.EffectiveAcceptInsecureCerts(),
			omitted.CrawlingConfig.EffectiveAcceptInsecureCerts())
	}
}

func TestCombineConfigRejectsMalformedAcceptInsecureCerts(t *testing.T) {
	for _, raw := range []string{
		`{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":null}}`,
		`{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":"true"}}`,
		`{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":1}}`,
		`{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":[]}}`,
	} {
		if _, err := CombineConfig(*NewConfig(), json.RawMessage(raw)); err == nil {
			t.Fatalf("malformed source document accepted: %s", raw)
		}
	}
}

func TestCrawlingConfigIsEmptyDetectsAcceptInsecureCertsOnlyOverride(t *testing.T) {
	if !(CrawlingConfig{}).IsEmpty() {
		t.Fatal("zero CrawlingConfig must be empty")
	}
	for _, value := range []bool{true, false} {
		if (CrawlingConfig{AcceptInsecureCerts: boolPtr(value)}).IsEmpty() {
			t.Fatalf("accept_insecure_certs-only override (%v) must not be treated as empty", value)
		}
	}
}

func TestAcceptInsecureCertsRoundTripThroughStoredDocument(t *testing.T) {
	for _, value := range []bool{true, false} {
		source := SourceConfig{
			Version:       "1.0",
			FormatVersion: "1.0.0",
			SourceName:    "certificate policy round trip",
			CrawlingConfig: CrawlingConfig{
				Site:                "https://example.test/",
				AcceptInsecureCerts: boolPtr(value),
			},
		}
		encoded, err := json.Marshal(source)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		var decoded SourceConfig
		if err := json.Unmarshal(encoded, &decoded); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if decoded.CrawlingConfig.AcceptInsecureCerts == nil ||
			*decoded.CrawlingConfig.AcceptInsecureCerts != value {
			t.Fatalf("accept_insecure_certs=%v lost in round trip: %v", value, decoded.CrawlingConfig.AcceptInsecureCerts)
		}
		stored, err := DecodeSourceConfig(encoded)
		if err != nil {
			t.Fatalf("DecodeSourceConfig: %v", err)
		}
		if stored.CrawlingConfig.AcceptInsecureCerts == nil ||
			*stored.CrawlingConfig.AcceptInsecureCerts != value {
			t.Fatalf("stored decode lost accept_insecure_certs=%v", value)
		}
		session, err := DecodeSourceSessionConfig(encoded)
		if err != nil {
			t.Fatalf("DecodeSourceSessionConfig: %v", err)
		}
		if session.CrawlingConfig.AcceptInsecureCerts == nil ||
			*session.CrawlingConfig.AcceptInsecureCerts != value {
			t.Fatalf("session decode lost accept_insecure_certs=%v", value)
		}
	}
}

func TestSourceExampleAcceptInsecureCertsSchemas(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-source-config-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(schemaData); err != nil {
		t.Fatalf("unmarshal source schema: %v", err)
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"../../examples/source-accept-insecure-certs.json", true},
		{"../../examples/source-reject-insecure-certs.json", false},
	} {
		raw, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatalf("read %s: %v", tc.path, err)
		}
		issues, err := schema.ValidateBytes(context.Background(), raw)
		if err != nil {
			t.Fatalf("validate %s: %v", tc.path, err)
		}
		if len(issues) != 0 {
			t.Fatalf("%s schema violations: %v", tc.path, issues)
		}
		var decoded SourceConfig
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decode %s: %v", tc.path, err)
		}
		if decoded.CrawlingConfig.AcceptInsecureCerts == nil ||
			*decoded.CrawlingConfig.AcceptInsecureCerts != tc.want {
			t.Fatalf("%s accept_insecure_certs = %v, want %v",
				tc.path, decoded.CrawlingConfig.AcceptInsecureCerts, tc.want)
		}
	}
}

func TestSourceSchemaSupportsAcceptInsecureCerts(t *testing.T) {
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
	rawProperty := crawling["accept_insecure_certs"]
	if len(rawProperty) == 0 {
		t.Fatal("crawling_config.accept_insecure_certs schema missing")
	}
	var property struct {
		Type    string `json:"type"`
		Default *bool  `json:"default"`
	}
	if err := json.Unmarshal(rawProperty, &property); err != nil {
		t.Fatal(err)
	}
	if property.Type != "boolean" {
		t.Fatalf("accept_insecure_certs schema type = %q, want boolean", property.Type)
	}
	if property.Default == nil || *property.Default {
		t.Fatalf("accept_insecure_certs schema default = %v, want false", property.Default)
	}

	wrapper := json.RawMessage(`{"type":"object","properties":{"accept_insecure_certs":` + string(rawProperty) + `},"required":["accept_insecure_certs"]}`)
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(wrapper); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		document   string
		wantIssues bool
	}{
		{"true", `{"accept_insecure_certs":true}`, false},
		{"false", `{"accept_insecure_certs":false}`, false},
		{"null", `{"accept_insecure_certs":null}`, true},
		{"number", `{"accept_insecure_certs":1}`, true},
		{"object", `{"accept_insecure_certs":{}}`, true},
		{"array", `{"accept_insecure_certs":[]}`, true},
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
