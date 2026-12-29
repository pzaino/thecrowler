package common

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSensitivePathMiddlewareBlocksProtectedPathsBeforeNext(t *testing.T) {
	paths := []string{
		"/.env",
		"/v1/.env",
		"/v1/api/.env",
		"/v1/event/.env",
		"/v1/api/.env/",
		"/v1/api/%2eenv",
		"/v1/api/%252eenv",
		"/v1/%2e%2e/.env",
		"/v1/api/..%2f.env",
		"/v1/api/.env.local",
		"/v1/api/%2e%65nv",
		"/v1/api\\/.env",
		"/v1/.git/config",
		"/v1/credentials",
		"/v1/secret.key",
		"/v1/config/config.yaml",
		"/v1/backup.sqlite",
		"/v1/api/%00.env",
	}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodHead}
	for _, path := range paths {
		for _, method := range methods {
			t.Run(method+" "+path, func(t *testing.T) {
				called := false
				h := SensitivePathMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					called = true
					w.WriteHeader(http.StatusNoContent)
				}))
				req := httptest.NewRequest(method, path, nil)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusNotFound {
					t.Fatalf("status = %d, want 404 (body=%q)", rec.Code, rec.Body.String())
				}
				if called {
					t.Fatal("next handler was called for sensitive path")
				}
			})
		}
	}
}

func TestSensitivePathMiddlewareAllowsOrdinaryAPIAndEventPaths(t *testing.T) {
	for _, path := range []string{"/v1/health", "/v1/search/pages?q=test", "/v1/config/vdis/chrome", "/v1/event/list", "/v1/docs"} {
		called := false
		h := SensitivePathMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNoContent || !called {
			t.Fatalf("%s: status=%d called=%v", path, rec.Code, called)
		}
	}
}

func TestIsSensitiveRequestRejectsMalformedRequest(t *testing.T) {
	if !IsSensitiveRequest(nil) {
		t.Fatal("nil request must fail closed")
	}
	req := &http.Request{URL: nil}
	if !IsSensitiveRequest(req) {
		t.Fatal("nil URL must fail closed")
	}
}

func TestSensitivePathMiddlewareAllowCanExemptExactPluginPaths(t *testing.T) {
	allowedPath := "/.env"
	h := SensitivePathMiddlewareAllow(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), func(r *http.Request) bool {
		return r.URL.Path == allowedPath
	})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.env", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("exempt sensitive path status = %d, want 204", rec.Code)
	}
	for _, path := range []string{"/v1/.env", "/v1/api/.env", "/v1/event/.env"} {
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("non-exempt sensitive path %s status = %d, want 404", path, rec.Code)
		}
	}
}
