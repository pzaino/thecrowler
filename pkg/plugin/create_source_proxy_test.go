package plugin

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/robertkrimen/otto"
)

func newPluginSourceSQLiteHandler(t *testing.T) cdb.Handler {
	t.Helper()
	path := filepath.Join(t.TempDir(), "plugin-proxy.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if _, err := raw.Exec(`
		CREATE TABLE Sources (
			source_id INTEGER PRIMARY KEY AUTOINCREMENT,
			source_uid VARCHAR(64) NOT NULL DEFAULT '',
			url TEXT NOT NULL UNIQUE,
			name TEXT NOT NULL DEFAULT '',
			priority TEXT NOT NULL DEFAULT '',
			sub_priority INTEGER NOT NULL DEFAULT 0,
			category_id INTEGER NOT NULL DEFAULT 0,
			usr_id INTEGER NOT NULL DEFAULT 0,
			restricted INTEGER NOT NULL DEFAULT 0,
			flags INTEGER NOT NULL DEFAULT 0,
			config TEXT,
			details TEXT,
			disabled BOOLEAN NOT NULL DEFAULT FALSE,
			status TEXT NOT NULL DEFAULT 'new',
			last_updated_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
			deleted_at TIMESTAMP
		);`); err != nil {
		raw.Close()
		t.Fatalf("create Sources table: %v", err)
	}
	_ = raw.Close()
	configuration := cfg.Config{Database: cfg.Database{Type: "sqlite", DBName: path}}
	handler, err := cdb.NewHandler(configuration)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	if err := handler.Connect(configuration); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { _ = handler.Close() })
	return handler
}

func TestJSCreateSourcePreservesProxyAliasAndSentinel(t *testing.T) {
	handler := newPluginSourceSQLiteHandler(t)
	vm := otto.New()
	if err := addJSAPICreateSource(context.Background(), vm, &handler); err != nil {
		t.Fatalf("addJSAPICreateSource: %v", err)
	}

	cases := []struct {
		name       string
		proxyLine  string
		sourceURL  string
		wantRoot   bool
		wantNested bool
	}{
		{
			name:       "nested compatibility alias",
			proxyLine:  `config.crawling_config.proxy_url = "no_proxy";`,
			sourceURL:  "https://example.test/js-proxy-alias",
			wantNested: true,
		},
		{
			name:       "canonical field",
			proxyLine:  `config.crawling_config.proxy = "no_proxy";`,
			sourceURL:  "https://example.test/js-proxy-canonical",
			wantNested: true,
		},
		{
			name:      "root legacy property",
			proxyLine: `config.proxy_url = "no_proxy";`,
			sourceURL: "https://example.test/js-proxy-root",
			wantRoot:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			script := `
				var config = {
					version: "1.0.0",
					format_version: "1.0.0",
					source_name: "plugin-proxy",
					crawling_config: {
						site: "` + tc.sourceURL + `",
						source_type: "website"
					}
				};
				` + tc.proxyLine + `
				createSource({url: "` + tc.sourceURL + `", restricted: 1}, config);
			`
			result, err := vm.Run(script)
			if err != nil {
				t.Fatalf("plugin script: %v", err)
			}
			sourceID, err := result.ToInteger()
			if err != nil || sourceID <= 0 {
				t.Fatalf("createSource returned %v (%v)", result, err)
			}
			source, err := cdb.GetSourceByIDContext(context.Background(), &handler, uint64(sourceID))
			if err != nil {
				t.Fatalf("GetSourceByIDContext: %v", err)
			}
			if source.Config == nil {
				t.Fatal("stored source config missing")
			}
			stored := string(*source.Config)
			decoded, err := cfg.DecodeSourceConfig(*source.Config)
			if err != nil {
				t.Fatalf("DecodeSourceConfig: %v", err)
			}
			if tc.wantNested {
				if !strings.Contains(stored, `"proxy":"no_proxy"`) || strings.Contains(stored, `"proxy_url":"no_proxy"`) {
					t.Fatalf("nested proxy was not canonicalized: %s", stored)
				}
				if decoded.CrawlingConfig.Proxy != "no_proxy" {
					t.Fatalf("decoded nested proxy = %q", decoded.CrawlingConfig.Proxy)
				}
			}
			if tc.wantRoot {
				if !strings.Contains(stored, `"proxy_url":"no_proxy"`) {
					t.Fatalf("root legacy proxy_url was discarded: %s", stored)
				}
				if decoded.ProxyURL != "no_proxy" || decoded.CrawlingConfig.Proxy != "" {
					t.Fatalf("decoded root=%q nested=%q", decoded.ProxyURL, decoded.CrawlingConfig.Proxy)
				}
			}
			leased := cfg.Selenium{Name: "vdi-1", Host: "selenium-vdi-1", Port: 4444, Type: "chrome", ProxyURL: "http://vdi-default:8080"}
			resolution, err := cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
				Leased: leased, LeasedIndex: 0, Merged: []cfg.Selenium{leased},
				Source: decoded, Raw: *source.Config,
			})
			if err != nil {
				t.Fatalf("ResolveSourceProxy: %v", err)
			}
			if resolution.URL != "" || resolution.Source != cfg.ProxySourceNoProxy || !resolution.ExplicitDirect {
				t.Fatalf("resolution = %+v, want explicit direct", resolution)
			}
			var rawConfig map[string]interface{}
			if err := json.Unmarshal(*source.Config, &rawConfig); err != nil {
				t.Fatalf("stored config not valid JSON: %v", err)
			}
		})
	}

	t.Run("invalid sentinel rejected", func(t *testing.T) {
		script := `
			var config = {
				version: "1.0.0",
				format_version: "1.0.0",
				source_name: "plugin-proxy-invalid",
				crawling_config: {site: "https://example.test/js-proxy-invalid", source_type: "website", proxy: "NO_PROXY"}
			};
			createSource({url: "https://example.test/js-proxy-invalid", restricted: 1}, config);
		`
		result, err := vm.Run(script)
		if err != nil {
			t.Fatalf("plugin script: %v", err)
		}
		if !result.IsUndefined() {
			t.Fatalf("invalid proxy configuration was accepted: %v", result)
		}
	})
}
