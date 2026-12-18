package database

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func stickySourceConfigForTest(sticky bool) cfg.SourceConfig {
	value := sticky
	return cfg.SourceConfig{
		Version:       "1.0",
		FormatVersion: "1.0.0",
		SourceName:    "sticky-test",
		CrawlingConfig: cfg.CrawlingConfig{
			Site:          "https://example.test/",
			SourceType:    "website",
			StickySession: &value,
		},
	}
}

func TestValidateSourceConfigStickyProtocolBoundary(t *testing.T) {
	if err := validateSourceConfig(stickySourceConfigForTest(true)); err != nil {
		t.Fatalf("browser-backed sticky source rejected: %v", err)
	}

	emailType := stickySourceConfigForTest(true)
	emailType.CrawlingConfig.SourceType = "email"
	if err := validateSourceConfig(emailType); err == nil {
		t.Fatal("email source_type accepted sticky_session")
	}

	emailConfig := stickySourceConfigForTest(true)
	emailConfig.Email = &cfg.EmailSourceConfig{}
	if err := validateSourceConfig(emailConfig); err == nil {
		t.Fatal("email configuration accepted sticky_session")
	}

	imapSite := stickySourceConfigForTest(true)
	imapSite.CrawlingConfig.Site = "imaps://mail.example.test:993"
	if err := validateSourceConfig(imapSite); err == nil {
		t.Fatal("IMAP site accepted sticky_session")
	}

	networkSite := stickySourceConfigForTest(true)
	networkSite.CrawlingConfig.Site = "null://host"
	if err := validateSourceConfig(networkSite); err == nil {
		t.Fatal("network-only site accepted sticky_session")
	}

	disabled := stickySourceConfigForTest(false)
	disabled.CrawlingConfig.Site = "imaps://mail.example.test:993"
	if err := validateSourceConfig(disabled); err != nil {
		t.Fatalf("non-sticky email source rejected: %v", err)
	}
}

func TestValidateSourceConfigCanonicalProxy(t *testing.T) {
	valid := stickySourceConfigForTest(false)
	valid.CrawlingConfig.Proxy = "http://regular-proxy:3128"
	if err := validateSourceConfig(valid); err != nil {
		t.Fatalf("valid canonical proxy rejected: %v", err)
	}

	for _, tc := range []struct {
		name string
		edit func(*cfg.SourceConfig)
	}{
		{"canonical no_proxy", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "no_proxy" }},
		{"canonical padded no_proxy", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "  no_proxy  " }},
		{"nested alias no_proxy", func(c *cfg.SourceConfig) { c.CrawlingConfig.ProxyURL = "no_proxy" }},
		{"root legacy no_proxy", func(c *cfg.SourceConfig) { c.ProxyURL = "no_proxy" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := stickySourceConfigForTest(false)
			tc.edit(&config)
			if err := validateSourceConfig(config); err != nil {
				t.Fatalf("valid direct proxy rejected: %v", err)
			}
		})
	}

	for _, tc := range []struct {
		name string
		edit func(*cfg.SourceConfig)
	}{
		{"malformed", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "http://bad host:1" }},
		{"missing port", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "http://proxy.example" }},
		{"credentials", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "http://user:pass@proxy.example:3128" }},
		{"path", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "http://proxy.example:3128/path" }},
		{"uppercase sentinel", func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "NO_PROXY" }},
		{"malformed alias", func(c *cfg.SourceConfig) { c.CrawlingConfig.ProxyURL = "ftp://proxy:21" }},
		{"contradictory nested", func(c *cfg.SourceConfig) {
			c.CrawlingConfig.Proxy = "http://a.example:1"
			c.CrawlingConfig.ProxyURL = "http://b.example:2"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := stickySourceConfigForTest(false)
			tc.edit(&config)
			err := validateSourceConfig(config)
			if err == nil || !strings.Contains(err.Error(), "crawling_config.proxy") {
				t.Fatalf("error = %v, want a crawling_config.proxy rejection", err)
			}
		})
	}
}

func TestCreateSourcePersistsExplicitDirectProxyDecision(t *testing.T) {
	handler, db := openSourcePolicyTestDB(t)
	_ = db
	leased := cfg.Selenium{Name: "vdi-1", Host: "selenium-vdi-1", Port: 4444, Type: "chrome", ProxyURL: "http://vdi-default:8080"}

	for _, tc := range []struct {
		name      string
		url       string
		edit      func(*cfg.SourceConfig)
		canonical bool
		root      bool
	}{
		{
			name: "canonical", url: "https://example.test/direct-canonical",
			edit: func(c *cfg.SourceConfig) { c.CrawlingConfig.Proxy = "no_proxy" }, canonical: true,
		},
		{
			name: "nested alias", url: "https://example.test/direct-alias",
			edit: func(c *cfg.SourceConfig) { c.CrawlingConfig.ProxyURL = " no_proxy " }, canonical: true,
		},
		{
			name: "root legacy", url: "https://example.test/direct-root",
			edit: func(c *cfg.SourceConfig) { c.ProxyURL = "no_proxy" }, root: true,
		},
		{
			name: "legacy precedence", url: "https://example.test/direct-precedence",
			edit: func(c *cfg.SourceConfig) {
				c.CrawlingConfig.Proxy = "no_proxy"
				c.ProxyURL = "http://legacy:8888"
			}, canonical: true, root: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := stickySourceConfigForTest(false)
			config.CrawlingConfig.Site = tc.url
			config.CrawlingConfig.SourceType = "website"
			config.CrawlingConfig.Proxy = ""
			config.CrawlingConfig.ProxyURL = ""
			config.ProxyURL = ""
			tc.edit(&config)
			sourceID, err := CreateSourceContext(context.Background(), handler, &Source{URL: tc.url}, config)
			if err != nil {
				t.Fatalf("CreateSourceContext: %v", err)
			}
			var storedConfig string
			if err := db.QueryRow(`SELECT config FROM Sources WHERE source_id = ?`, sourceID).Scan(&storedConfig); err != nil {
				t.Fatalf("read stored config: %v", err)
			}
			if tc.canonical && !strings.Contains(storedConfig, `"proxy":"no_proxy"`) {
				t.Fatalf("canonical direct decision missing from stored config: %s", storedConfig)
			}
			if tc.canonical && strings.Contains(storedConfig, `"proxy_url":" no_proxy "`) {
				t.Fatalf("nested alias was persisted instead of canonical field: %s", storedConfig)
			}
			if tc.root && !strings.Contains(storedConfig, `"proxy_url":"no_proxy"`) && !strings.Contains(storedConfig, `"proxy_url":"http://legacy:8888"`) {
				t.Fatalf("root legacy proxy_url was not preserved: %s", storedConfig)
			}
			decoded, err := cfg.DecodeSourceConfig(json.RawMessage(storedConfig))
			if err != nil {
				t.Fatalf("decode stored config: %v", err)
			}
			if tc.canonical && decoded.CrawlingConfig.Proxy != "no_proxy" {
				t.Fatalf("stored canonical proxy = %q", decoded.CrawlingConfig.Proxy)
			}
			if !tc.canonical && decoded.CrawlingConfig.Proxy != "" {
				t.Fatalf("root legacy unexpectedly populated nested proxy: %q", decoded.CrawlingConfig.Proxy)
			}
			resolution, err := cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
				Leased:      leased,
				LeasedIndex: 0,
				Merged:      []cfg.Selenium{leased},
				Source:      decoded,
				Raw:         json.RawMessage(storedConfig),
			})
			if err != nil {
				t.Fatalf("ResolveSourceProxy: %v", err)
			}
			if resolution.URL != "" || resolution.Source != cfg.ProxySourceNoProxy || !resolution.ExplicitDirect {
				t.Fatalf("resolution = %+v, want explicit direct", resolution)
			}
		})
	}

	t.Run("contradictory nested configuration rejected at creation", func(t *testing.T) {
		config := stickySourceConfigForTest(false)
		config.CrawlingConfig.Proxy = "http://a.example:1"
		config.CrawlingConfig.ProxyURL = "http://b.example:2"
		if _, err := CreateSourceContext(context.Background(), handler, &Source{URL: "https://example.test/direct-conflict"}, config); err == nil {
			t.Fatal("contradictory nested proxy configuration was persisted")
		}
	})
}
