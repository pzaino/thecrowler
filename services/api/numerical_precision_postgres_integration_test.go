//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestPostgresCollectedDataReadbackPreservesNumericalPrecision(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	oldHandler := dbHandler
	oldGate := dbAdmission
	oldConfig := config
	t.Cleanup(func() {
		dbHandler = oldHandler
		dbAdmission = oldGate
		config = oldConfig
	})
	dbHandler = handler
	dbAdmission = newDBAdmissionGate(1)
	config = cfg.Config{}
	config.API.Return404 = false

	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	marker := "pg-precision-" + suffix
	var sourceID, indexID, objectID uint64
	t.Cleanup(func() {
		_, _ = handler.Exec(`DELETE FROM WebObjectsIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM WebObjects WHERE object_id = $1`, objectID)
		_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
	})

	if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
		VALUES ($1, $2, $3, 0) RETURNING source_id`,
		"pg-precision-"+suffix, "pg-precision-"+suffix, "https://pg-precision-"+suffix+".invalid/").Scan(&sourceID); err != nil {
		t.Fatalf("insert source: %v", err)
	}
	pageURL := "https://pg-precision-" + suffix + ".invalid/" + marker
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
		VALUES ($1, $2, $3) RETURNING index_id`,
		pageURL, "page "+marker, "summary "+marker).Scan(&indexID); err != nil {
		t.Fatalf("insert page: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`, sourceID, indexID); err != nil {
		t.Fatalf("link source index: %v", err)
	}
	longFraction := "1." + strings.Repeat("0", 20000)
	longZeroFraction := "0." + strings.Repeat("0", 20000)
	canceling := "1" + strings.Repeat("0", 20000) + "e-20000"
	scaleBoundary := "0." + strings.Repeat("0", 16383)
	details := fmt.Sprintf(`{
		"scraped_data": {
			"primary": "18119920003820391",
			"secondary": "9007199254740993",
			"small": 42,
			"fraction": 0.1,
			"zero_huge": "0e9999999999",
			"zero_negative": "0e-20000",
			"long_fraction": %q,
			"long_zero_fraction": %q,
			"canceling": %q,
			"scale_boundary": %s,
			"nested": ["18119920003820391", {"ok": true}, "0e-20000"],
			"empty": [],
			"none": null
		}
	}`, longFraction, longZeroFraction, canceling, scaleBoundary)
	if err := handler.QueryRow(`INSERT INTO WebObjects (object_hash, object_link, object_type, object_content, object_html, details)
		VALUES ($1, 'db', 'application/json', 'content', '<pre>content</pre>', $2::jsonb) RETURNING object_id`,
		"pg-precision-object-"+suffix, details).Scan(&objectID); err != nil {
		t.Fatalf("insert web object: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`, indexID, objectID); err != nil {
		t.Fatalf("link web object: %v", err)
	}

	rec := httptest.NewRecorder()
	webScrapedDataHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/collected_data?q="+marker, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("collected_data status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`"primary":"18119920003820391"`,
		`"secondary":"9007199254740993"`,
		`"small":42`,
		`"fraction":0.1`,
		`"zero_huge":"0e9999999999"`,
		`"zero_negative":"0e-20000"`,
		`"nested":["18119920003820391",{"ok":true},"0e-20000"]`,
		`"empty":[]`,
		`"none":null`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("PostgreSQL collected-data response missing %s", want)
		}
	}
	var response map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	items := response["items"].([]interface{})
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	// Also exercise the direct search path.
	direct, err := performScrapedDataSearch(ctx, marker, getQuery, &handler)
	if err != nil {
		t.Fatalf("performScrapedDataSearch: %v", err)
	}
	if len(direct.Items) != 1 {
		t.Fatalf("direct items = %d", len(direct.Items))
	}
	scraped := direct.Items[0].Details
	if scraped["primary"] != "18119920003820391" || scraped["secondary"] != "9007199254740993" {
		t.Fatalf("direct details = %#v", scraped)
	}
	if number, ok := scraped["small"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("direct small = %T(%v)", scraped["small"], scraped["small"])
	}
	for key, want := range map[string]string{
		"zero_huge":          "0e9999999999",
		"zero_negative":      "0e-20000",
		"long_fraction":      longFraction,
		"long_zero_fraction": longZeroFraction,
		"canceling":          canceling,
	} {
		got, ok := scraped[key].(string)
		if !ok || got != want {
			t.Fatalf("direct %s = %T(len=%d), want exact string len=%d", key, scraped[key], len(got), len(want))
		}
	}
	if number, ok := scraped["scale_boundary"].(json.Number); !ok || number.String() != scaleBoundary {
		t.Fatalf("direct scale_boundary = %T(len=%d), want numeric token len=%d", scraped["scale_boundary"], len(fmt.Sprint(scraped["scale_boundary"])), len(scaleBoundary))
	}
}
