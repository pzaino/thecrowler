package main

import (
	"context"
	"encoding/json"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestPerformAddSourcePersistsLoadValidation(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	handler, cleanup := setupSourceAPITestDB(t)
	t.Cleanup(cleanup)

	minCount := 1
	request := addSourceRequest{
		URL:        "https://example.test/load-validation-persisted",
		Restricted: 1,
		Config: cfg.SourceConfig{
			Version:       "1.0",
			FormatVersion: "1.0.0",
			SourceName:    "load-validation-persisted",
			CrawlingConfig: cfg.CrawlingConfig{
				Site:       "https://example.test/load-validation-persisted",
				SourceType: "website",
				LoadValidation: &cfg.LoadValidationConfig{Groups: []cfg.LoadValidationGroup{{
					URLPattern: ".*/account/.*",
					Scope:      "all_crawled",
					Validations: []cfg.LoadValidation{{
						DOMChecks: []cfg.LoadValidationDOMCheck{{
							Selector: "#account",
							Conditions: []cfg.LoadValidationDOMCondition{{
								Type:     "exists",
								MinCount: &minCount,
							}},
						}},
					}},
					OnFail: "skip",
				}}},
			},
		},
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	response, err := performAddSourceContext(context.Background(), string(body), postQuery, &handler)
	if err != nil {
		t.Fatalf("performAddSourceContext: %v", err)
	}
	if response.SourceID == 0 {
		t.Fatal("source was not created")
	}

	db := handler.(*sourceAPITestHandler).db
	var storedConfig string
	if err := db.QueryRow(`SELECT config FROM Sources WHERE source_id = ?`, response.SourceID).Scan(&storedConfig); err != nil {
		t.Fatalf("read stored config: %v", err)
	}
	var stored cfg.SourceConfig
	if err := json.Unmarshal([]byte(storedConfig), &stored); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	if stored.CrawlingConfig.LoadValidation == nil {
		t.Fatal("stored config lost load_validation")
	}
	group := stored.CrawlingConfig.LoadValidation.Groups[0]
	if group.URLPattern != ".*/account/.*" || group.OnFail != "skip" {
		t.Fatalf("stored group = %+v", group)
	}
	if got := group.Validations[0].DOMChecks[0].Conditions[0].MinCount; got == nil || *got != 1 {
		t.Fatalf("stored min_count = %v, want 1", got)
	}
}
