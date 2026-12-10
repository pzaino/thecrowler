package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

var sourceURLIntegrityCases = []string{
	"http://example.com/",
	"http://example.com",
	"https://example.com/path/",
	"https://example.com/path",
	"https://example.com/path///",
	"https://example.com/SomePath/",
	"https://example.com/a//b/",
	"https://example.com/a%2Fb/",
	"https://example.com/?q=ABC",
	"https://example.com/?q=abc/",
	"https://example.com/?q=a+b",
	"https://example.com/?q=a%2Bb",
	"https://example.com/?q=%252F",
	"https://example.com/?url=https%3A%2F%2Fexample.org%2F",
	"https://example.com/?b=2&a=1",
	"https://example.com/?a=1&a=2",
	"https://example.com/path/#section/",
	"https://example.com:443/path/",
	"https://example.com/path?",
}

func TestExtractSourceAddQueryOrBodyDecodesGETOnce(t *testing.T) {
	for _, original := range sourceURLIntegrityCases {
		t.Run(original, func(t *testing.T) {
			target := "/v1/source/add?q=" + url.QueryEscape(original) +
				"&offset=1&limit=10&details=search-only"
			req := httptest.NewRequest("GET", target, nil)
			got, err := extractSourceAddQueryOrBody(req)
			if err != nil {
				t.Fatalf("extractSourceAddQueryOrBody() error = %v", err)
			}
			if got != original {
				t.Fatalf("extracted URL = %q, want %q", got, original)
			}
		})
	}
}

func TestExtractSourceAddQueryOrBodyKeepsPOSTBodyUnchanged(t *testing.T) {
	body := `{"url":"https://example.com/a%2Fb/","restricted":1}`
	req := httptest.NewRequest("POST", "/v1/source/add", strings.NewReader(body))
	got, err := extractSourceAddQueryOrBody(req)
	if err != nil {
		t.Fatalf("extractSourceAddQueryOrBody() error = %v", err)
	}
	if got != body {
		t.Fatalf("extracted body = %q, want %q", got, body)
	}

	replayed, err := io.ReadAll(req.Body)
	if err != nil {
		t.Fatalf("read replay body: %v", err)
	}
	if string(replayed) != body {
		t.Fatalf("replayed body = %q, want %q", string(replayed), body)
	}
}

func TestExtractSourceAddQueryOrBodyRequiresQ(t *testing.T) {
	req := httptest.NewRequest("GET", "/v1/source/add", nil)
	if _, err := extractSourceAddQueryOrBody(req); err == nil {
		t.Fatal("extractSourceAddQueryOrBody() error = nil, want missing q error")
	}
}

func TestExtractSourceAddQueryOrBodyKeepsPaginationValidation(t *testing.T) {
	for _, target := range []string{
		"/v1/source/add?q=http%3A%2F%2Fexample.com%2F&offset=nope",
		"/v1/source/add?q=http%3A%2F%2Fexample.com%2F&offset=-1",
		"/v1/source/add?q=http%3A%2F%2Fexample.com%2F&limit=nope",
		"/v1/source/add?q=http%3A%2F%2Fexample.com%2F&limit=-1",
	} {
		t.Run(target, func(t *testing.T) {
			req := httptest.NewRequest("GET", target, nil)
			if _, err := extractSourceAddQueryOrBody(req); err == nil {
				t.Fatal("extractSourceAddQueryOrBody() error = nil, want pagination validation error")
			}
		})
	}
}

// TestExtractQueryOrBodySearchContractIsUnchanged protects the existing search
// request extraction, including its historical double decode and pagination
// suffix. Fix B is scoped to source/add.
func TestExtractQueryOrBodySearchContractIsUnchanged(t *testing.T) {
	target := "/v1/search?q=" + url.QueryEscape("https://example.com/?q=%252F") +
		"&offset=1&limit=10&details=abc"
	req := httptest.NewRequest("GET", target, nil)
	got, err := extractQueryOrBody(req)
	if err != nil {
		t.Fatalf("extractQueryOrBody() error = %v", err)
	}
	want := "https://example.com/?q=%2F&offset:1&limit:10&details:abc"
	if got != want {
		t.Fatalf("search extraction = %q, want %q", got, want)
	}
}

func TestAddSourceHandlerPersistsAuthoritativeURL(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	for _, original := range sourceURLIntegrityCases {
		t.Run("GET/"+original, func(t *testing.T) {
			handler := setupUpdateSourceTest(t)
			target := "/v1/source/add?q=" + url.QueryEscape(original) +
				"&offset=1&limit=10&details=search-only"
			rec := httptest.NewRecorder()
			addSourceHandler(rec, httptest.NewRequest("GET", target, nil))
			assertSourceAddPersistedURL(t, handler, original, rec)
		})

		t.Run("POST/"+original, func(t *testing.T) {
			handler := setupUpdateSourceTest(t)
			body, err := json.Marshal(addSourceRequest{URL: original, Restricted: 1})
			if err != nil {
				t.Fatalf("marshal request: %v", err)
			}
			rec := httptest.NewRecorder()
			addSourceHandler(rec, httptest.NewRequest("POST", "/v1/source/add", strings.NewReader(string(body))))
			assertSourceAddPersistedURL(t, handler, original, rec)
		})
	}
}

func assertSourceAddPersistedURL(t *testing.T, handler cdb.Handler, original string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != 201 {
		t.Fatalf("status = %d, want 201; body=%s", rec.Code, rec.Body.String())
	}
	db := handler.(*sourceAPITestHandler).db
	var sourceID uint64
	var persisted string
	if err := db.QueryRow(`SELECT source_id, url FROM Sources ORDER BY source_id DESC LIMIT 1`).Scan(&sourceID, &persisted); err != nil {
		t.Fatalf("read persisted URL: %v", err)
	}
	want := cdb.NormalizeSourceURL(original)
	if persisted != want {
		t.Fatalf("persisted URL = %q, want %q (original %q)", persisted, want, original)
	}

	retrieved, err := cdb.GetSourceByIDContext(context.Background(), &handler, sourceID)
	if err != nil {
		t.Fatalf("GetSourceByIDContext: %v", err)
	}
	if retrieved.URL != want {
		t.Fatalf("retrieved URL = %q, want %q", retrieved.URL, want)
	}
}
