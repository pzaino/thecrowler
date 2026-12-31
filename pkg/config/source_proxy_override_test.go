package config

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	yamlv2 "gopkg.in/yaml.v2"
	yamlv3 "gopkg.in/yaml.v3"

	"github.com/pzaino/thecrowler/v2/pkg/jsonschema"
)

func TestSourceProxyDecodingAndNormalization(t *testing.T) {
	t.Run("json canonical no_proxy", func(t *testing.T) {
		var crawling CrawlingConfig
		if err := json.Unmarshal([]byte(`{"site":"https://example.test/","proxy":"no_proxy"}`), &crawling); err != nil {
			t.Fatal(err)
		}
		if crawling.Proxy != ProxySourceNoProxySentinel || crawling.ProxyURL != "" {
			t.Fatalf("proxy=%q alias=%q", crawling.Proxy, crawling.ProxyURL)
		}
	})

	t.Run("json nested alias no_proxy normalizes to canonical", func(t *testing.T) {
		var crawling CrawlingConfig
		if err := json.Unmarshal([]byte(`{"site":"https://example.test/","proxy_url":"  no_proxy  "}`), &crawling); err != nil {
			t.Fatal(err)
		}
		if crawling.Proxy != ProxySourceNoProxySentinel || crawling.ProxyURL != "" {
			t.Fatalf("proxy=%q alias=%q", crawling.Proxy, crawling.ProxyURL)
		}
		encoded, err := json.Marshal(crawling)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), `"proxy_url"`) {
			t.Fatalf("canonical serialization duplicated the alias: %s", encoded)
		}
		if !strings.Contains(string(encoded), `"proxy":"no_proxy"`) {
			t.Fatalf("canonical serialization lost the proxy: %s", encoded)
		}
	})

	t.Run("json root legacy proxy_url preserved through typed source", func(t *testing.T) {
		raw := json.RawMessage(`{
			"version":"1.0.0","format_version":"1.0.0","source_name":"legacy",
			"proxy_url":"no_proxy",
			"crawling_config":{"site":"https://example.test/","source_type":"website"}
		}`)
		decoded, err := DecodeSourceConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		if decoded.ProxyURL != ProxySourceNoProxySentinel || decoded.CrawlingConfig.Proxy != "" {
			t.Fatalf("root legacy=%q nested=%q", decoded.ProxyURL, decoded.CrawlingConfig.Proxy)
		}
		encoded, err := json.Marshal(decoded)
		if err != nil {
			t.Fatal(err)
		}
		reloaded, err := DecodeSourceConfig(encoded)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.ProxyURL != ProxySourceNoProxySentinel {
			t.Fatalf("root legacy lost on round trip: %q", reloaded.ProxyURL)
		}
	})

	t.Run("json nested equivalent spellings accepted", func(t *testing.T) {
		var crawling CrawlingConfig
		err := json.Unmarshal([]byte(`{"site":"https://example.test/","proxy":"HTTP://Proxy.Example:3128/","proxy_url":"http://proxy.example:3128"}`), &crawling)
		if err != nil {
			t.Fatalf("equivalent nested proxy spellings rejected: %v", err)
		}
		if crawling.Proxy != "HTTP://Proxy.Example:3128/" || crawling.ProxyURL != "" {
			t.Fatalf("normalized proxy=%q alias=%q", crawling.Proxy, crawling.ProxyURL)
		}
	})

	t.Run("json nested contradictory values rejected", func(t *testing.T) {
		for _, raw := range []string{
			`{"site":"https://example.test/","proxy":"http://a:1","proxy_url":"http://b:2"}`,
			`{"site":"https://example.test/","proxy":"no_proxy","proxy_url":"http://b:2"}`,
			`{"site":"https://example.test/","proxy":"http://a:1","proxy_url":"no_proxy"}`,
		} {
			var crawling CrawlingConfig
			err := json.Unmarshal([]byte(raw), &crawling)
			if err == nil || !strings.Contains(err.Error(), "contradictory") {
				t.Fatalf("raw %s: error = %v, want contradictory proxy rejection", raw, err)
			}
		}
	})

	t.Run("json non-string proxy values rejected", func(t *testing.T) {
		for _, field := range []string{"proxy", "proxy_url"} {
			for _, value := range []string{`null`, `123`, `true`, `[]`, `{}`} {
				raw := `{"site":"https://example.test/","` + field + `":` + value + `}`
				var crawling CrawlingConfig
				if err := json.Unmarshal([]byte(raw), &crawling); err == nil {
					t.Fatalf("%s=%s accepted", field, value)
				}
			}
		}
	})

	t.Run("json invalid proxy values rejected", func(t *testing.T) {
		for _, field := range []string{"proxy", "proxy_url"} {
			for _, value := range []string{
				"NO_PROXY",
				"http://bad host:1",
				"http://proxy.example",
				"ftp://proxy.example:21",
				"http://user:pass@proxy.example:3128",
				"http://proxy.example:3128/path",
			} {
				raw := `{"site":"https://example.test/","` + field + `":"` + value + `"}`
				var crawling CrawlingConfig
				if err := json.Unmarshal([]byte(raw), &crawling); err == nil {
					t.Fatalf("%s=%q accepted", field, value)
				}
			}
		}
	})

	t.Run("programmatic alias-only serialization is canonical", func(t *testing.T) {
		encoded, err := json.Marshal(CrawlingConfig{Site: "https://example.test/", ProxyURL: "no_proxy"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), `"proxy_url"`) {
			t.Fatalf("alias was persisted: %s", encoded)
		}
		if !strings.Contains(string(encoded), `"proxy":"no_proxy"`) {
			t.Fatalf("canonical field missing: %s", encoded)
		}
	})

	t.Run("yaml v2 and v3 accept canonical alias and root legacy", func(t *testing.T) {
		docs := map[string]string{
			"canonical": "version: 1.0.0\nformat_version: 1.0.0\nsource_name: x\ncrawling_config:\n  site: https://example.test/\n  proxy: no_proxy\n",
			"alias":     "version: 1.0.0\nformat_version: 1.0.0\nsource_name: x\ncrawling_config:\n  site: https://example.test/\n  proxy_url: no_proxy\n",
			"legacy":    "version: 1.0.0\nformat_version: 1.0.0\nsource_name: x\nproxy_url: no_proxy\ncrawling_config:\n  site: https://example.test/\n",
		}
		for name, doc := range docs {
			var v2 SourceConfig
			if err := yamlv2.Unmarshal([]byte(doc), &v2); err != nil {
				t.Fatalf("yaml v2 %s: %v", name, err)
			}
			var v3 SourceConfig
			if err := yamlv3.Unmarshal([]byte(doc), &v3); err != nil {
				t.Fatalf("yaml v3 %s: %v", name, err)
			}
			for label, got := range map[string]SourceConfig{"v2": v2, "v3": v3} {
				if name == "legacy" {
					if got.ProxyURL != "no_proxy" || got.CrawlingConfig.Proxy != "" {
						t.Fatalf("%s %s: root=%q nested=%q", label, name, got.ProxyURL, got.CrawlingConfig.Proxy)
					}
					continue
				}
				if got.CrawlingConfig.Proxy != "no_proxy" || got.CrawlingConfig.ProxyURL != "" {
					t.Fatalf("%s %s: proxy=%q alias=%q", label, name, got.CrawlingConfig.Proxy, got.CrawlingConfig.ProxyURL)
				}
			}
		}
	})

	t.Run("yaml null and non-string rejected", func(t *testing.T) {
		for _, doc := range []string{
			"version: 1.0.0\nformat_version: 1.0.0\nsource_name: x\ncrawling_config:\n  site: https://example.test/\n  proxy: null\n",
			"version: 1.0.0\nformat_version: 1.0.0\nsource_name: x\ncrawling_config:\n  site: https://example.test/\n  proxy: 123\n",
			"version: 1.0.0\nformat_version: 1.0.0\nsource_name: x\ncrawling_config:\n  site: https://example.test/\n  proxy_url: [no_proxy]\n",
		} {
			var v2 SourceConfig
			if err := yamlv2.Unmarshal([]byte(doc), &v2); err == nil {
				t.Fatalf("yaml v2 accepted malformed proxy: %s", doc)
			}
			var v3 SourceConfig
			if err := yamlv3.Unmarshal([]byte(doc), &v3); err == nil {
				t.Fatalf("yaml v3 accepted malformed proxy: %s", doc)
			}
		}
	})

	t.Run("yaml serialization canonicalizes nested alias and preserves root legacy", func(t *testing.T) {
		alias := SourceConfig{
			Version: "1.0.0", FormatVersion: "1.0.0", SourceName: "yaml-alias",
			CrawlingConfig: CrawlingConfig{Site: "https://example.test/", ProxyURL: "no_proxy"},
		}
		for name, marshal := range map[string]func(interface{}) ([]byte, error){
			"v2": yamlv2.Marshal,
			"v3": yamlv3.Marshal,
		} {
			encoded, err := marshal(alias)
			if err != nil {
				t.Fatalf("yaml %s marshal: %v", name, err)
			}
			text := string(encoded)
			if !strings.Contains(text, "proxy: no_proxy") || strings.Contains(text, "proxy_url: no_proxy") {
				t.Fatalf("yaml %s alias was not canonicalized: %s", name, text)
			}
		}
		legacy := SourceConfig{
			Version: "1.0.0", FormatVersion: "1.0.0", SourceName: "yaml-legacy",
			ProxyURL:       "http://legacy:8888",
			CrawlingConfig: CrawlingConfig{Site: "https://example.test/"},
		}
		encoded, err := yamlv3.Marshal(legacy)
		if err != nil {
			t.Fatalf("yaml legacy marshal: %v", err)
		}
		if !strings.Contains(string(encoded), "proxy_url: http://legacy:8888") {
			t.Fatalf("yaml serialization lost root legacy proxy_url: %s", encoded)
		}
	})

	t.Run("unrelated custom configuration preserved", func(t *testing.T) {
		raw := json.RawMessage(`{
			"version":"1.0.0","format_version":"1.0.0","source_name":"custom",
			"crawling_config":{"site":"https://example.test/","proxy_url":"no_proxy"},
			"custom":{"extension":{"keep":true}}
		}`)
		got, err := DecodeSourceConfig(raw)
		if err != nil {
			t.Fatal(err)
		}
		ext, ok := got.Custom["extension"].(map[string]interface{})
		if !ok || ext["keep"] != true {
			t.Fatalf("custom extension lost: %#v", got.Custom)
		}
		if got.CrawlingConfig.Proxy != "no_proxy" {
			t.Fatalf("proxy = %q", got.CrawlingConfig.Proxy)
		}
	})
}

func TestDecodeSourceSessionConfigProxyAliases(t *testing.T) {
	session, err := DecodeSourceSessionConfig(json.RawMessage(`{
		"version":"1.0.0","format_version":"1.0.0","source_name":"x",
		"proxy_url":"http://legacy:8888",
		"crawling_config":{"site":"https://example.test/","proxy_url":"no_proxy"},
		"custom":{"extension":true}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if session.CrawlingConfig.Proxy != "no_proxy" || session.CrawlingConfig.ProxyURL != "" {
		t.Fatalf("session proxy=%q alias=%q", session.CrawlingConfig.Proxy, session.CrawlingConfig.ProxyURL)
	}
	if session.Custom["extension"] != true {
		t.Fatalf("custom lost: %#v", session.Custom)
	}

	// The full stored source decoder keeps the root legacy alias separately.
	full, err := DecodeSourceConfig(json.RawMessage(`{
		"version":"1.0.0","format_version":"1.0.0","source_name":"x",
		"proxy_url":"http://legacy:8888",
		"crawling_config":{"site":"https://example.test/","proxy_url":"no_proxy"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if full.ProxyURL != "http://legacy:8888" || full.CrawlingConfig.Proxy != "no_proxy" {
		t.Fatalf("full root=%q nested=%q", full.ProxyURL, full.CrawlingConfig.Proxy)
	}
}

func TestValidateSourceProtocolOptionsProxyAndSticky(t *testing.T) {
	base := func() SourceConfig {
		return SourceConfig{
			Version:       "1.0.0",
			FormatVersion: "1.0.0",
			SourceName:    "proxy-validation",
			CrawlingConfig: CrawlingConfig{
				Site:       "https://example.test/",
				SourceType: "website",
			},
		}
	}

	for _, tc := range []struct {
		name string
		edit func(*SourceConfig)
	}{
		{"canonical no_proxy", func(s *SourceConfig) { s.CrawlingConfig.Proxy = "no_proxy" }},
		{"canonical padded no_proxy", func(s *SourceConfig) { s.CrawlingConfig.Proxy = "  no_proxy  " }},
		{"nested alias no_proxy", func(s *SourceConfig) { s.CrawlingConfig.ProxyURL = "no_proxy" }},
		{"root legacy no_proxy", func(s *SourceConfig) { s.ProxyURL = "no_proxy" }},
		{"explicit sticky opt-out with direct", func(s *SourceConfig) {
			value := false
			s.CrawlingConfig.StickySession = &value
			s.CrawlingConfig.Proxy = "no_proxy"
		}},
		{"custom vdi direct without sticky", func(s *SourceConfig) {
			s.Custom = map[string]interface{}{"vdi": []interface{}{map[string]interface{}{"proxy_url": "no_proxy"}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := base()
			tc.edit(&source)
			if err := ValidateSourceProtocolOptions(source); err != nil {
				t.Fatalf("valid source rejected: %v", err)
			}
		})
	}

	for _, tc := range []struct {
		name string
		edit func(*SourceConfig)
	}{
		{"uppercase canonical", func(s *SourceConfig) { s.CrawlingConfig.Proxy = "NO_PROXY" }},
		{"malformed canonical", func(s *SourceConfig) { s.CrawlingConfig.Proxy = "http://bad host:1" }},
		{"malformed alias", func(s *SourceConfig) { s.CrawlingConfig.ProxyURL = "ftp://proxy:21" }},
		{"contradictory nested", func(s *SourceConfig) {
			s.CrawlingConfig.Proxy = "http://a:1"
			s.CrawlingConfig.ProxyURL = "http://b:2"
		}},
		{"sticky true with canonical direct", func(s *SourceConfig) {
			value := true
			s.CrawlingConfig.StickySession = &value
			s.CrawlingConfig.Proxy = "no_proxy"
		}},
		{"sticky true with alias direct", func(s *SourceConfig) {
			value := true
			s.CrawlingConfig.StickySession = &value
			s.CrawlingConfig.ProxyURL = "no_proxy"
		}},
		{"sticky true with root legacy direct", func(s *SourceConfig) {
			value := true
			s.CrawlingConfig.StickySession = &value
			s.ProxyURL = "no_proxy"
		}},
		{"sticky true with custom vdi direct", func(s *SourceConfig) {
			value := true
			s.CrawlingConfig.StickySession = &value
			s.Custom = map[string]interface{}{"vdi": []interface{}{map[string]interface{}{"proxy_url": "no_proxy"}}}
		}},
		{"custom sticky profile with canonical direct", func(s *SourceConfig) {
			s.CrawlingConfig.Proxy = "no_proxy"
			s.Custom = map[string]interface{}{"vdi": []interface{}{map[string]interface{}{"sticky_session": map[string]interface{}{
				"proxy_url": "http://microproxy:8081", "api_url": "http://microproxy:8094",
				"token_env": "TOKEN", "provider": "provider",
			}}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := base()
			tc.edit(&source)
			if err := ValidateSourceProtocolOptions(source); err == nil {
				t.Fatal("invalid proxy configuration accepted")
			}
		})
	}
}

func TestSourceProxySchemaContract(t *testing.T) {
	schemaData, err := os.ReadFile("../../schemas/crowler-source-config-schema.json")
	if err != nil {
		t.Fatal(err)
	}
	schema := &jsonschema.Schema{}
	if err := schema.UnmarshalJSON(schemaData); err != nil {
		t.Fatalf("schema unmarshal: %v", err)
	}

	doc := func(rootExtra, nestedExtra string) string {
		root := ""
		if rootExtra != "" {
			root = `,"proxy_url":` + rootExtra
		}
		return `{"version":"1.0.0","format_version":"1.0.0","source_name":"schema-proxy"` + root +
			`,"crawling_config":{"site":"https://example.test/","source_type":"website"` + nestedExtra + `}}`
	}

	valid := []string{
		doc("", `,"proxy":"no_proxy"`),
		doc("", `,"proxy":"  no_proxy  "`),
		doc("", `,"proxy":""`),
		doc("", `,"proxy":"   "`),
		doc("", `,"proxy":"http://proxy.example:3128"`),
		doc("", `,"proxy":"https://proxy.example:8443/"`),
		doc("", `,"proxy":"socks5://[::1]:1080"`),
		doc("", `,"proxy_url":"no_proxy"`),
		doc(`"no_proxy"`, ""),
	}
	for _, source := range valid {
		issues, err := schema.ValidateBytes(context.Background(), []byte(source))
		if err != nil {
			t.Fatalf("schema validation error for %s: %v", source, err)
		}
		if len(issues) != 0 {
			t.Fatalf("valid source rejected: %s: %v", source, issues)
		}
	}

	invalid := []string{
		doc("", `,"proxy":"NO_PROXY"`),
		doc("", `,"proxy":"ftp://proxy.example:21"`),
		doc("", `,"proxy":"http://proxy.example"`),
		doc("", `,"proxy":"http://user:pass@proxy.example:3128"`),
		doc("", `,"proxy":"http://proxy.example:3128/path"`),
		doc("", `,"proxy":"http://proxy.example:99999"`),
		doc("", `,"proxy":123`),
		doc("", `,"proxy_url":"NO_PROXY"`),
		doc(`"NO_PROXY"`, ""),
	}
	for _, source := range invalid {
		issues, err := schema.ValidateBytes(context.Background(), []byte(source))
		if err != nil {
			t.Fatalf("schema validation error for %s: %v", source, err)
		}
		if len(issues) == 0 {
			t.Fatalf("invalid source accepted: %s", source)
		}
	}
}

func TestResolveEffectiveVDISourceNoProxyAcrossVDIs(t *testing.T) {
	vdia := testVDI("vdi-a", "http://proxy-a.example:3128", StickySessionConfig{})
	vdib := testVDI("vdi-b", "http://proxy-b.example:3128", StickySessionConfig{})
	vdiDirect := testVDI("vdi-c", "", StickySessionConfig{})
	merged := []Selenium{vdia, vdib, vdiDirect}
	original := append([]Selenium(nil), merged...)

	for _, source := range []SourceConfig{
		{CrawlingConfig: CrawlingConfig{Proxy: "no_proxy"}},
		{CrawlingConfig: CrawlingConfig{ProxyURL: "no_proxy"}},
	} {
		for index, leased := range merged {
			selection, err := ResolveEffectiveVDI(EffectiveVDIInput{
				Leased: leased, LeasedIndex: index, Merged: merged, Source: source,
			})
			if err != nil {
				t.Fatalf("vdi index %d rejected direct source: %v", index, err)
			}
			if selection.Sticky || selection.Proxy.URL != "" || selection.Proxy.Source != ProxySourceNoProxy || !selection.Proxy.ExplicitDirect {
				t.Fatalf("vdi index %d selection proxy = %+v sticky=%t", index, selection.Proxy, selection.Sticky)
			}
			if selection.Browser.ProxyURL != "" {
				t.Fatalf("vdi index %d browser proxy = %q, want direct", index, selection.Browser.ProxyURL)
			}
			if selection.Browser.Name != leased.Name || selection.Browser.Host != leased.Host ||
				selection.Browser.Port != leased.Port || selection.Browser.Type != leased.Type {
				t.Fatalf("vdi index %d identity changed: %+v", index, selection.Browser)
			}
			// Repeating the resolution is stable.
			again, err := ResolveEffectiveVDI(EffectiveVDIInput{
				Leased: leased, LeasedIndex: index, Merged: merged, Source: source,
			})
			if err != nil || again.Proxy != selection.Proxy || again.Browser.ProxyURL != "" {
				t.Fatalf("vdi index %d repeat = %+v err=%v", index, again.Proxy, err)
			}
		}
	}

	// VDI-specific overrides remain functional, and the global entries were
	// never mutated by any source resolution.
	customSource := SourceConfig{Custom: map[string]interface{}{
		"vdi": []interface{}{
			map[string]interface{}{},
			map[string]interface{}{"proxy_url": "http://custom-b.example:9090"},
			map[string]interface{}{},
		},
	}}
	selection, err := ResolveEffectiveVDI(EffectiveVDIInput{
		Leased: vdib, LeasedIndex: 1, Merged: merged, Source: customSource,
	})
	if err != nil {
		t.Fatalf("custom vdi override rejected: %v", err)
	}
	if selection.Proxy.URL != "http://custom-b.example:9090" || selection.Proxy.Source != ProxySourceCustomVDI {
		t.Fatalf("custom vdi selection = %+v", selection.Proxy)
	}
	for i := range original {
		if !reflect.DeepEqual(original[i], merged[i]) {
			t.Fatalf("global VDI %d mutated:\noriginal=%+v\ncurrent=%+v", i, original[i], merged[i])
		}
	}
}

func TestResolveEffectiveVDIDirectSuppressesInheritedStickyAndRejectsExplicitConflict(t *testing.T) {
	profile := testStickyProfile("global-provider")
	t.Run("inherited sticky default suppressed", func(t *testing.T) {
		leased := testVDI("vdi-1", profile.ProxyURL, profile)
		selection, err := ResolveEffectiveVDI(EffectiveVDIInput{
			Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased},
			Source: SourceConfig{CrawlingConfig: CrawlingConfig{Proxy: "no_proxy"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if selection.Sticky || selection.Proxy.URL != "" || selection.Proxy.Source != ProxySourceNoProxy || !selection.Proxy.ExplicitDirect {
			t.Fatalf("selection = %+v proxy=%+v", selection, selection.Proxy)
		}
	})

	t.Run("standby sticky profile suppressed", func(t *testing.T) {
		leased := testVDI("vdi-1", "http://127.0.0.1:8080", profile)
		selection, err := ResolveEffectiveVDI(EffectiveVDIInput{
			Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased},
			Source: SourceConfig{CrawlingConfig: CrawlingConfig{Proxy: "no_proxy"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if selection.Sticky || selection.Proxy.URL != "" || selection.Proxy.Source != ProxySourceNoProxy {
			t.Fatalf("selection = %+v proxy=%+v", selection, selection.Proxy)
		}
	})

	t.Run("explicit sticky opt-out with direct", func(t *testing.T) {
		leased := testVDI("vdi-1", profile.ProxyURL, profile)
		disabled := false
		selection, err := ResolveEffectiveVDI(EffectiveVDIInput{
			Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased},
			Source: SourceConfig{CrawlingConfig: CrawlingConfig{Proxy: "no_proxy", StickySession: &disabled}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if selection.Sticky || selection.Proxy.Source != ProxySourceNoProxy || !selection.Proxy.ExplicitDirect {
			t.Fatalf("selection = %+v proxy=%+v", selection, selection.Proxy)
		}
	})

	t.Run("explicit sticky true with direct rejected", func(t *testing.T) {
		leased := testVDI("vdi-1", profile.ProxyURL, profile)
		enabled := true
		if _, err := ResolveEffectiveVDI(EffectiveVDIInput{
			Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased},
			Source: SourceConfig{CrawlingConfig: CrawlingConfig{Proxy: "no_proxy", StickySession: &enabled}},
		}); err == nil {
			t.Fatal("sticky_session:true with no_proxy was accepted")
		}
	})

	t.Run("custom sticky profile with direct rejected", func(t *testing.T) {
		standby := profile
		standby.ProxyURL = "http://127.0.0.1:8091"
		leased := testVDI("vdi-1", "http://127.0.0.1:8080", StickySessionConfig{}, standby)
		if _, err := ResolveEffectiveVDI(EffectiveVDIInput{
			Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased},
			Source: SourceConfig{
				CrawlingConfig: CrawlingConfig{Proxy: "no_proxy"},
				Custom: map[string]interface{}{"vdi": []interface{}{map[string]interface{}{
					"sticky_session": map[string]interface{}{
						"proxy_url": standby.ProxyURL, "api_url": standby.APIURL,
						"vdi_api_url": standby.VDIAPIURL, "token_env": standby.TokenEnv, "provider": standby.Provider,
					},
				}}},
			},
		}); err == nil {
			t.Fatal("custom sticky profile with no_proxy was accepted")
		}
	})
}

func TestResolveEffectiveVDIRootLegacyProxyFromTypedSourceWithoutRaw(t *testing.T) {
	decoded, err := DecodeSourceConfig(json.RawMessage(`{
		"version":"1.0.0","format_version":"1.0.0","source_name":"legacy-typed",
		"proxy_url":"no_proxy",
		"crawling_config":{"site":"https://example.test/","source_type":"website"}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	leased := testVDI("vdi-1", "http://vdi-default:8080", StickySessionConfig{})
	selection, err := ResolveEffectiveVDI(EffectiveVDIInput{
		Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased}, Source: decoded,
	})
	if err != nil {
		t.Fatalf("typed legacy root proxy rejected without Raw: %v", err)
	}
	if selection.Proxy.URL != "" || selection.Proxy.Source != ProxySourceNoProxy || !selection.Proxy.ExplicitDirect {
		t.Fatalf("selection proxy = %+v, want explicit direct from typed root legacy", selection.Proxy)
	}

	// A concrete typed legacy proxy still outranks custom.vdi and the VDI
	// default when only the typed SourceConfig is supplied.
	typed := SourceConfig{
		ProxyURL: "http://legacy-typed:8888",
		Custom: map[string]interface{}{"vdi": []interface{}{
			map[string]interface{}{"proxy_url": "http://custom:9999"},
		}},
	}
	resolution, err := ResolveSourceProxy(EffectiveVDIInput{
		Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased}, Source: typed,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resolution.URL != "http://legacy-typed:8888" || resolution.Source != ProxySourceLegacy {
		t.Fatalf("typed legacy resolution = %+v, want legacy value", resolution)
	}
}

func TestResolveEffectiveVDINoProxyRejectsExplicitStickyProxyConflict(t *testing.T) {
	profile := testStickyProfile("replacement")
	leased := testVDI("vdi-1", "http://ordinary:8080", StickySessionConfig{}, profile)
	disabled := false

	for _, tc := range []struct {
		name string
		edit func(*SourceConfig)
	}{
		{
			name: "custom vdi sticky listener",
			edit: func(s *SourceConfig) {
				s.Custom = map[string]interface{}{"vdi": []interface{}{
					map[string]interface{}{"proxy_url": profile.ProxyURL},
				}}
			},
		},
		{
			name: "typed root legacy sticky listener",
			edit: func(s *SourceConfig) {
				s.ProxyURL = profile.ProxyURL
			},
		},
		{
			name: "explicit sticky opt-out plus custom sticky listener",
			edit: func(s *SourceConfig) {
				s.CrawlingConfig.StickySession = &disabled
				s.Custom = map[string]interface{}{"vdi": []interface{}{
					map[string]interface{}{"proxy_url": profile.ProxyURL},
				}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := SourceConfig{CrawlingConfig: CrawlingConfig{Proxy: "no_proxy"}}
			tc.edit(&source)
			if _, err := ResolveEffectiveVDI(EffectiveVDIInput{
				Leased: leased, LeasedIndex: 0, Merged: []Selenium{leased}, Source: source,
			}); err == nil {
				t.Fatal("explicit direct with an explicit sticky listener proxy was accepted")
			}
		})
	}
}
