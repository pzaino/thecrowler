package config

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

func TestStickySessionProfileParsesAndNormalizes(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    proxy_url: http://microproxy-vdi1:8080
    sticky_session:
      proxy_url: HTTP://MicroProxy-VDI1:8081/
      api_url: http://microproxy-vdi1:8094
      vdi_api_url: HTTP://127.0.0.1:8094/
      token_env: MICROPROXY_VDI1_SESSION_API_KEY
      provider: residential-sticky
`))
	if err != nil {
		t.Fatalf("ParseConfig rejected a valid sticky profile: %v", err)
	}
	profile := cfg.Selenium[0].StickySession
	if !profile.Configured() {
		t.Fatalf("profile not configured: %+v", profile)
	}
	if profile.ProxyURL != "http://microproxy-vdi1:8081" {
		t.Fatalf("proxy_url normalized to %q", profile.ProxyURL)
	}
	if profile.APIURL != "http://microproxy-vdi1:8094" {
		t.Fatalf("api_url = %q", profile.APIURL)
	}
	if profile.VDIAPIURL != "http://127.0.0.1:8094" {
		t.Fatalf("vdi_api_url = %q", profile.VDIAPIURL)
	}
}

func TestStickySessionProfileRejectsIncompleteOrUnsafeValues(t *testing.T) {
	tests := []struct {
		name    string
		proxy   string
		api     string
		token   string
		prov    string
		wantErr string
	}{
		{"valid", `"http://microproxy-vdi1:8081"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", ""},
		{"missing provider", `"http://microproxy-vdi1:8081"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", `""`, "requires proxy_url"},
		{"missing token", `"http://microproxy-vdi1:8081"`, `"http://microproxy-vdi1:8094"`, `""`, "residential-sticky", "requires proxy_url"},
		{"bad proxy scheme", `"ftp://microproxy-vdi1:21"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.proxy_url"},
		{"proxy credentials", `"http://user:pass@microproxy-vdi1:8081"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.proxy_url"},
		{"proxy path", `"http://microproxy-vdi1:8081/api"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.proxy_url"},
		{"proxy query", `"http://microproxy-vdi1:8081?x=1"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.proxy_url"},
		{"proxy no port", `"http://microproxy-vdi1"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.proxy_url"},
		{"api no port", `"http://microproxy-vdi1:8081"`, `"http://microproxy-vdi1"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.api_url"},
		{"api userinfo", `"http://microproxy-vdi1:8081"`, `"http://user@microproxy-vdi1:8094"`, "MICROPROXY_KEY", "residential-sticky", "sticky_session.api_url"},
		{"bad token env", `"http://microproxy-vdi1:8081"`, `"http://microproxy-vdi1:8094"`, `"NOT-A-NAME"`, "residential-sticky", "token_env"},
		{"provider whitespace", `"http://microproxy-vdi1:8081"`, `"http://microproxy-vdi1:8094"`, "MICROPROXY_KEY", `"residential sticky"`, "provider"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw := `
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    sticky_session:
      proxy_url: ` + tc.proxy + `
      api_url: ` + tc.api + `
      token_env: ` + tc.token + `
      provider: ` + tc.prov + `
`
			_, err := ParseConfig([]byte(raw))
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected rejection: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}
}

func TestStickySessionProfileRejectsInvalidVDIAPIURL(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
	}{
		{"path", `"http://127.0.0.1:8094/api"`},
		{"credentials", `"http://user:pass@127.0.0.1:8094"`},
		{"no port", `"http://127.0.0.1"`},
		{"query", `"http://127.0.0.1:8094?x=1"`},
		{"unsupported scheme", `"ftp://127.0.0.1:21"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := `
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    sticky_session:
      proxy_url: "http://microproxy-vdi1:8081"
      api_url: "http://microproxy-vdi1:8094"
      vdi_api_url: ` + tc.url + `
      token_env: MICROPROXY_KEY
      provider: residential-sticky
`
			if _, err := ParseConfig([]byte(raw)); err == nil || !strings.Contains(err.Error(), "vdi_api_url") {
				t.Fatalf("error = %v, want vdi_api_url rejection", err)
			}
		})
	}
}

func TestStickySessionProfileAbsentIsValid(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
`))
	if err != nil {
		t.Fatalf("ParseConfig rejected an absent profile: %v", err)
	}
	if !cfg.Selenium[0].StickySession.IsEmpty() {
		t.Fatalf("absent profile = %+v", cfg.Selenium[0].StickySession)
	}
}

func TestStickySessionApprovedProfiles(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    proxy_url: "http://127.0.0.1:8080"
    approved_sticky_profiles:
      - proxy_url: "http://127.0.0.1:8081"
        api_url: "http://microproxy-vdi1:8094"
        vdi_api_url: "http://127.0.0.1:8094"
        token_env: MICROPROXY_A_TOKEN
        provider: provider-a
      - proxy_url: "http://127.0.0.1:8082"
        api_url: "http://microproxy-vdi1:8095"
        token_env: MICROPROXY_B_TOKEN
        provider: provider-b
`))
	if err != nil {
		t.Fatalf("approved profiles rejected: %v", err)
	}
	if len(cfg.Selenium[0].ApprovedStickyProfiles) != 2 {
		t.Fatalf("approved profiles = %+v", cfg.Selenium[0].ApprovedStickyProfiles)
	}
	if cfg.Selenium[0].ApprovedStickyProfiles[0].TokenEnv != "MICROPROXY_A_TOKEN" {
		t.Fatalf("profile order/normalization changed: %+v", cfg.Selenium[0].ApprovedStickyProfiles)
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"incomplete", `
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    approved_sticky_profiles:
      - proxy_url: "http://127.0.0.1:8081"
        api_url: "http://microproxy-vdi1:8094"
        token_env: KEY
`},
		{"duplicate listener", `
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    sticky_session:
      proxy_url: "http://127.0.0.1:8081"
      api_url: "http://microproxy-vdi1:8094"
      token_env: KEY
      provider: p
    approved_sticky_profiles:
      - proxy_url: "http://127.0.0.1:8081"
        api_url: "http://microproxy-vdi1:8095"
        token_env: OTHER_KEY
        provider: q
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseConfig([]byte(tc.body)); err == nil {
				t.Fatal("invalid approved profile was accepted")
			}
		})
	}
}

func TestStickySessionDefaultAndApprovedProfilesRemainDistinct(t *testing.T) {
	cfg, err := ParseConfig([]byte(`
vdi:
  - name: vdi-1
    type: chrome
    host: selenium-vdi1
    port: 4444
    proxy_url: "http://127.0.0.1:8081"
    sticky_session:
      proxy_url: "http://127.0.0.1:8081"
      api_url: "http://microproxy-vdi1:8094"
      token_env: MICROPROXY_DEFAULT_TOKEN
      provider: default-provider
    approved_sticky_profiles:
      - proxy_url: "http://127.0.0.1:8091"
        api_url: "http://microproxy-vdi1:8095"
        token_env: MICROPROXY_ALT_TOKEN
        provider: alt-provider
`))
	if err != nil {
		t.Fatalf("default plus approved profiles rejected: %v", err)
	}
	if len(cfg.Selenium[0].ApprovedStickyProfiles) != 1 {
		t.Fatalf("approved allowlist absorbed the default: %+v", cfg.Selenium[0].ApprovedStickyProfiles)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("second validation rejected the config: %v", err)
	}
	profiles, err := ApprovedStickyProfiles(cfg.Selenium[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 2 {
		t.Fatalf("effective profiles = %+v", profiles)
	}
}

func TestStickySessionSchemaContract(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-config-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schemaDocument struct {
		Properties map[string]struct {
			Items struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaData, &schemaDocument); err != nil {
		t.Fatal(err)
	}
	stickyRaw := schemaDocument.Properties["vdi"].Items.Properties["sticky_session"]
	if len(stickyRaw) == 0 {
		t.Fatal("vdi[].sticky_session schema missing")
	}
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(stickyRaw); err != nil {
		t.Fatal(err)
	}
	valid := `{
		"proxy_url":"http://microproxy-vdi1:8081",
		"api_url":"http://microproxy-vdi1:8094",
		"vdi_api_url":"http://127.0.0.1:8094",
		"token_env":"MICROPROXY_VDI1_SESSION_API_KEY",
		"provider":"residential-sticky"
	}`
	issues, err := schema.ValidateBytes(context.Background(), []byte(valid))
	if err != nil {
		t.Fatalf("schema validation error: %v", err)
	}
	if len(issues) != 0 {
		t.Fatalf("valid profile rejected: %v", issues)
	}
	for _, tc := range []struct {
		name string
		doc  string
	}{
		{"missing api", `{"proxy_url":"http://microproxy-vdi1:8081","token_env":"KEY","provider":"p"}`},
		{"missing token", `{"proxy_url":"http://microproxy-vdi1:8081","api_url":"http://microproxy-vdi1:8094","provider":"p"}`},
		{"missing provider", `{"proxy_url":"http://microproxy-vdi1:8081","api_url":"http://microproxy-vdi1:8094","token_env":"KEY"}`},
		{"unknown field", `{"proxy_url":"http://microproxy-vdi1:8081","api_url":"http://microproxy-vdi1:8094","token_env":"KEY","provider":"p","token":"secret"}`},
		{"wrong type", `{"proxy_url":8081,"api_url":"http://microproxy-vdi1:8094","token_env":"KEY","provider":"p"}`},
		{"wrong vdi type", `{"proxy_url":"http://microproxy-vdi1:8081","api_url":"http://microproxy-vdi1:8094","vdi_api_url":8094,"token_env":"KEY","provider":"p"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues, err := schema.ValidateBytes(context.Background(), []byte(tc.doc))
			if err != nil {
				t.Fatalf("schema validation error: %v", err)
			}
			if len(issues) == 0 {
				t.Fatal("invalid profile passed schema validation")
			}
		})
	}
}

func TestApprovedStickyProfilesSchemaContract(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-config-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Properties map[string]struct {
			Items struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(schemaData, &document); err != nil {
		t.Fatal(err)
	}
	raw := document.Properties["vdi"].Items.Properties["approved_sticky_profiles"]
	if len(raw) == 0 {
		t.Fatal("vdi[].approved_sticky_profiles schema missing")
	}
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	valid := `[{"proxy_url":"http://127.0.0.1:8091","api_url":"http://microproxy-vdi1:8095","vdi_api_url":"http://127.0.0.1:8095","token_env":"MICROPROXY_ALT_KEY","provider":"alt"}]`
	if issues, err := schema.ValidateBytes(context.Background(), []byte(valid)); err != nil || len(issues) != 0 {
		t.Fatalf("valid approved profile rejected: %v %v", issues, err)
	}
	invalid := `[{"proxy_url":"http://127.0.0.1:8091","api_url":"http://microproxy-vdi1:8095","token_env":"MICROPROXY_ALT_KEY","provider":"alt","token":"secret"}]`
	if issues, err := schema.ValidateBytes(context.Background(), []byte(invalid)); err != nil {
		t.Fatalf("schema validation error: %v", err)
	} else if len(issues) == 0 {
		t.Fatal("approved profile with token value passed schema validation")
	}
}
