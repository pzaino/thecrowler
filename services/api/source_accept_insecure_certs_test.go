package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestAddSourceRequestAcceptInsecureCertsStrictBoolean(t *testing.T) {
	base := `{"url":"https://example.test/","restricted":1,"config":{"version":"1.0","format_version":"1.0.0","source_name":"cert-policy","crawling_config":{"site":"https://example.test/"%s}}}`
	for _, tc := range []struct {
		name    string
		extra   string
		wantErr bool
	}{
		{"omitted", "", false},
		{"explicit true", `,"accept_insecure_certs":true`, false},
		{"explicit false", `,"accept_insecure_certs":false`, false},
		{"null", `,"accept_insecure_certs":null`, true},
		{"string", `,"accept_insecure_certs":"true"`, true},
		{"number", `,"accept_insecure_certs":1`, true},
		{"object", `,"accept_insecure_certs":{}`, true},
		{"array", `,"accept_insecure_certs":[]`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := decodeAddSource(t, strings.Replace(base, "%s", tc.extra, 1))
			if tc.wantErr && err == nil {
				t.Fatal("expected request rejection")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected rejection: %v", err)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "accept_insecure_certs") {
				t.Fatalf("error must name the offending field, got: %v", err)
			}
		})
	}
}

func TestPerformAddAndUpdateSourcePersistAcceptInsecureCerts(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	handler, cleanup := setupSourceAPITestDB(t)
	t.Cleanup(cleanup)
	db := handler.(*sourceAPITestHandler).db
	sourceURL := "https://example.test/certificate-policy"

	trueValue := true
	addRequest := addSourceRequest{
		URL:        sourceURL,
		Restricted: 1,
		Config: cfg.SourceConfig{
			Version:       "1.0.0",
			FormatVersion: "1.0.0",
			SourceName:    "certificate-policy",
			CrawlingConfig: cfg.CrawlingConfig{
				Site:                sourceURL,
				SourceType:          "website",
				AcceptInsecureCerts: &trueValue,
			},
		},
	}
	body, err := json.Marshal(addRequest)
	if err != nil {
		t.Fatalf("marshal add request: %v", err)
	}
	added, err := performAddSourceContext(context.Background(), string(body), postQuery, &handler)
	if err != nil {
		t.Fatalf("performAddSourceContext: %v", err)
	}

	var storedConfig string
	if err := db.QueryRow(`SELECT config FROM Sources WHERE source_id = ?`, added.SourceID).Scan(&storedConfig); err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	var stored cfg.SourceConfig
	if err := json.Unmarshal([]byte(storedConfig), &stored); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	if stored.CrawlingConfig.AcceptInsecureCerts == nil || !*stored.CrawlingConfig.AcceptInsecureCerts {
		t.Fatalf("stored accept_insecure_certs=true lost: %s", storedConfig)
	}
	// API source readback uses the same typed configuration shape.
	responseConfig, err := json.Marshal(SourceConfigResponse(stored))
	if err != nil {
		t.Fatalf("marshal readback config: %v", err)
	}
	if !strings.Contains(string(responseConfig), `"accept_insecure_certs":true`) {
		t.Fatalf("source config readback lost accept_insecure_certs: %s", responseConfig)
	}

	falseValue := false
	updateRequest := updateSourceRequest{
		SourceID: int64(added.SourceID), //nolint:gosec // test source ID
		Config: &SourceConfigRequest{
			Version:       "1.0.0",
			FormatVersion: "1.0.0",
			SourceName:    "certificate-policy",
			CrawlingConfig: cfg.CrawlingConfig{
				Site:                sourceURL,
				SourceType:          "website",
				AcceptInsecureCerts: &falseValue,
			},
		},
	}
	updateBody, err := json.Marshal(updateRequest)
	if err != nil {
		t.Fatalf("marshal update request: %v", err)
	}
	if _, err := performUpdateSourceContext(context.Background(), string(updateBody), postQuery, &handler); err != nil {
		t.Fatalf("performUpdateSourceContext: %v", err)
	}
	if err := db.QueryRow(`SELECT config FROM Sources WHERE source_id = ?`, added.SourceID).Scan(&storedConfig); err != nil {
		t.Fatalf("read updated config: %v", err)
	}
	stored = cfg.SourceConfig{}
	if err := json.Unmarshal([]byte(storedConfig), &stored); err != nil {
		t.Fatalf("decode updated config: %v", err)
	}
	if stored.CrawlingConfig.AcceptInsecureCerts == nil || *stored.CrawlingConfig.AcceptInsecureCerts {
		t.Fatalf("updated explicit accept_insecure_certs=false lost: %s", storedConfig)
	}
}

func TestAddSourceRejectsMalformedAcceptInsecureCerts(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	handler, cleanup := setupSourceAPITestDB(t)
	t.Cleanup(cleanup)
	body := `{"url":"https://example.test/invalid-cert","restricted":1,"config":{"version":"1.0.0","format_version":"1.0.0","source_name":"invalid-cert","crawling_config":{"site":"https://example.test/invalid-cert","accept_insecure_certs":"true"}}}`
	_, err := performAddSourceContext(context.Background(), body, postQuery, &handler)
	if err == nil {
		t.Fatal("malformed accept_insecure_certs was accepted")
	}
	if !isSourceConfigValidationError(err) {
		t.Fatalf("error was not classified as invalid source configuration: %v", err)
	}
}
