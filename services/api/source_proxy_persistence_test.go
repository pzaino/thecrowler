package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestPerformAddSourcePersistsExplicitDirectProxySpellings(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	handler, cleanup := setupSourceAPITestDB(t)
	t.Cleanup(cleanup)
	db := handler.(*sourceAPITestHandler).db

	cases := []struct {
		name          string
		url           string
		rootExtra     string
		nestedExtra   string
		wantCanonical bool
		wantRoot      bool
	}{
		{
			name:          "canonical",
			url:           "https://example.test/proxy-canonical",
			nestedExtra:   `,"proxy":"no_proxy"`,
			wantCanonical: true,
		},
		{
			name:          "nested alias normalized",
			url:           "https://example.test/proxy-alias",
			nestedExtra:   `,"proxy_url":" no_proxy "`,
			wantCanonical: true,
		},
		{
			name:      "root legacy preserved",
			url:       "https://example.test/proxy-root",
			rootExtra: `,"proxy_url":"no_proxy"`,
			wantRoot:  true,
		},
		{
			name:          "canonical wins over root legacy",
			url:           "https://example.test/proxy-precedence",
			rootExtra:     `,"proxy_url":"http://legacy:8888"`,
			nestedExtra:   `,"proxy":"no_proxy"`,
			wantCanonical: true,
			wantRoot:      true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"url":"` + tc.url + `","restricted":1,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"` + tc.name + `"` + tc.rootExtra +
				`,"crawling_config":{"site":"` + tc.url + `","source_type":"website"` + tc.nestedExtra + `}}}`
			response, err := performAddSourceContext(context.Background(), body, postQuery, &handler)
			if err != nil {
				t.Fatalf("performAddSourceContext: %v", err)
			}
			if response.SourceID == 0 {
				t.Fatal("source was not created")
			}
			var storedConfig string
			if err := db.QueryRow(`SELECT config FROM Sources WHERE source_id = ?`, response.SourceID).Scan(&storedConfig); err != nil {
				t.Fatalf("read stored config: %v", err)
			}
			if tc.wantCanonical && !strings.Contains(storedConfig, `"proxy":"no_proxy"`) {
				t.Fatalf("stored config missing canonical proxy: %s", storedConfig)
			}
			if tc.wantCanonical && strings.Contains(storedConfig, `"proxy_url":" no_proxy "`) {
				t.Fatalf("nested alias persisted instead of canonical field: %s", storedConfig)
			}
			if tc.wantRoot && !strings.Contains(storedConfig, `"proxy_url":`) {
				t.Fatalf("root legacy proxy_url was discarded: %s", storedConfig)
			}
			decoded, err := cfg.DecodeSourceConfig(json.RawMessage(storedConfig))
			if err != nil {
				t.Fatalf("decode stored config: %v", err)
			}
			leased := cfg.Selenium{Name: "vdi-1", Host: "selenium-vdi-1", Port: 4444, Type: "chrome", ProxyURL: "http://vdi-default:8080"}
			resolution, err := cfg.ResolveSourceProxy(cfg.EffectiveVDIInput{
				Leased: leased, LeasedIndex: 0, Merged: []cfg.Selenium{leased},
				Source: decoded, Raw: json.RawMessage(storedConfig),
			})
			if err != nil {
				t.Fatalf("ResolveSourceProxy: %v", err)
			}
			if resolution.URL != "" || resolution.Source != cfg.ProxySourceNoProxy || !resolution.ExplicitDirect {
				t.Fatalf("resolution = %+v, want explicit direct", resolution)
			}
		})
	}

	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "uppercase sentinel",
			body: `{"url":"https://example.test/proxy-invalid-upper","restricted":1,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"upper","crawling_config":{"site":"https://example.test/proxy-invalid-upper","source_type":"website","proxy":"NO_PROXY"}}}`,
		},
		{
			name: "contradictory nested values",
			body: `{"url":"https://example.test/proxy-invalid-conflict","restricted":1,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"conflict","crawling_config":{"site":"https://example.test/proxy-invalid-conflict","source_type":"website","proxy":"http://a.example:1","proxy_url":"http://b.example:2"}}}`,
		},
		{
			name: "non-string canonical",
			body: `{"url":"https://example.test/proxy-invalid-type","restricted":1,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"type","crawling_config":{"site":"https://example.test/proxy-invalid-type","source_type":"website","proxy":123}}}`,
		},
	} {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			_, err := performAddSourceContext(context.Background(), tc.body, postQuery, &handler)
			if err == nil {
				t.Fatal("invalid proxy configuration was accepted")
			}
			if !isSourceConfigValidationError(err) {
				t.Fatalf("invalid proxy error was not classified as an invalid source configuration: %v", err)
			}
		})
	}
}

func TestPerformUpdateSourcePersistsProxyAlias(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	handler, cleanup := setupSourceAPITestDB(t)
	t.Cleanup(cleanup)
	db := handler.(*sourceAPITestHandler).db

	create := `{"url":"https://example.test/proxy-update","restricted":1,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"proxy-update","crawling_config":{"site":"https://example.test/proxy-update","source_type":"website","proxy":"http://initial:3128"}}}`
	added, err := performAddSourceContext(context.Background(), create, postQuery, &handler)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	update := `{"source_id":` + jsonNumber(added.SourceID) + `,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"proxy-update","crawling_config":{"site":"https://example.test/proxy-update","source_type":"website","proxy_url":"no_proxy"}}}`
	if _, err := performUpdateSourceContext(context.Background(), update, postQuery, &handler); err != nil {
		t.Fatalf("update: %v", err)
	}
	var storedConfig string
	if err := db.QueryRow(`SELECT config FROM Sources WHERE source_id = ?`, added.SourceID).Scan(&storedConfig); err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	if !strings.Contains(storedConfig, `"proxy":"no_proxy"`) || strings.Contains(storedConfig, `"proxy_url"`) {
		t.Fatalf("update did not persist canonical proxy decision: %s", storedConfig)
	}
}

func jsonNumber(value uint64) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
