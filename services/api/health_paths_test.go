package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestAPIHealthAndReadinessRejectDescendants(t *testing.T) {
	withAPITestConfig(t, func(c *cfg.Config) { c.API.Return404 = true })
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", healthCheckHandler)
	mux.HandleFunc("/v1/health/", healthCheckHandler)
	mux.HandleFunc("/v1/ready", readyCheckHandler)
	mux.HandleFunc("/v1/ready/", readyCheckHandler)

	for _, path := range []string{"/v1/health", "/v1/health/", "/v1/ready", "/v1/ready/"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200: %s", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{
		"/v1/health/child", "/v1/health/child/deeper", "/v1/health/anything",
		"/v1/ready/child", "/v1/ready/child/deeper", "/v1/ready/anything",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404: %s", path, rec.Code, rec.Body.String())
		}
	}
}
