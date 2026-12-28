package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
)

func withAPITestConfig(t *testing.T, mutate func(*cfg.Config)) {
	t.Helper()
	old := config
	config = cfg.Config{}
	if mutate != nil {
		mutate(&config)
	}
	t.Cleanup(func() { config = old })
}

func TestAPIRouteWrappersBlockSensitivePaths(t *testing.T) {
	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Auth = cfg.AuthConfig{Enabled: true, Mode: "local"}
		c.API.Return404 = true
	})
	paths := []string{"/.env", "/v1/.env", "/v1/api/.env", "/v1/event/.env", "/v1/api/%2eenv", "/v1/%252eenv", "/v1/api/..%2f.env"}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodOptions}
	wrappers := map[string]func(http.HandlerFunc) http.Handler{
		"public":                 withPublicMiddlewares,
		"authenticated_public":   withAuthenticatedPublicMiddlewares,
		"plugin":                 withAPIPluginMiddlewares,
		"authenticated_internal": func(h http.HandlerFunc) http.Handler { return withMiddlewares(h) },
	}
	for name, wrap := range wrappers {
		for _, path := range paths {
			for _, method := range methods {
				t.Run(name+" "+method+" "+path, func(t *testing.T) {
					called := false
					h := wrap(func(w http.ResponseWriter, r *http.Request) {
						called = true
						w.WriteHeader(http.StatusNoContent)
					})
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
					if rec.Code != http.StatusNotFound {
						t.Fatalf("status = %d, want 404", rec.Code)
					}
					if called {
						t.Fatal("handler called for sensitive path")
					}
				})
			}
		}
	}
}

func TestAPIMethodGuards(t *testing.T) {
	withAPITestConfig(t, nil)
	tests := []struct {
		name    string
		method  string
		handler http.HandlerFunc
		path    string
	}{
		{"health", http.MethodPost, healthCheckHandler, "/v1/health"},
		{"ready", http.MethodPost, readyCheckHandler, "/v1/ready"},
		{"docs", http.MethodPost, docsHandler, "/v1/docs"},
		{"openapi", http.MethodDelete, openapiHandler, "/v1/openapi.json"},
		{"search general", http.MethodDelete, searchHandler, "/v1/search/general"},
		{"add source", http.MethodDelete, addSourceHandler, "/v1/source/add"},
		{"update source", http.MethodGet, updateSourceHandler, "/v1/source/update"},
		{"status", http.MethodPost, singleURLstatusHandler, "/v1/source/status"},
		{"owner add", http.MethodGet, addOwnerHandler, "/v1/owner/add"},
		{"category add", http.MethodGet, addCategoryHandler, "/v1/category/add"},
		{"vdi config", http.MethodPost, vdiConfigListHandler, "/v1/config/vdis"},
		{"config provider", http.MethodPost, informationSeedConfigProviderHandler, "/v1/config/information_seed/providers/x"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handler(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("status = %d, want 405: %s", rec.Code, rec.Body.String())
			}
		})
	}
	rec := httptest.NewRecorder()
	handleSearchFunctionEndpoint(rec, httptest.NewRequest(http.MethodPut, "/v1/search/pages", nil), "pages#search", "pages", "q", true, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("search function PUT status = %d, want 405", rec.Code)
	}
}

func TestAPISourceRemoveAndVacuumSupportPostWithDeprecatedGetHeaders(t *testing.T) {
	setupSourceOwnershipTest(t)
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		handler http.HandlerFunc
		wantDep bool
	}{
		{"remove GET deprecated", http.MethodGet, "/v1/source/remove", removeSourceHandler, true},
		{"remove POST supported", http.MethodPost, "/v1/source/remove", removeSourceHandler, false},
		{"vacuum GET deprecated", http.MethodGet, "/v1/source/vacuum", vacuumSourceHandler, true},
		{"vacuum POST supported", http.MethodPost, "/v1/source/vacuum", vacuumSourceHandler, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			tc.handler(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if tc.wantDep && rec.Header().Get("Deprecation") != "true" {
				t.Fatalf("missing Deprecation header: %v", rec.Header())
			}
			if !tc.wantDep && rec.Header().Get("Deprecation") != "" {
				t.Fatalf("POST unexpectedly carries Deprecation header")
			}
			if rec.Code == http.StatusMethodNotAllowed {
				t.Fatalf("supported method rejected with 405")
			}
		})
	}
}

func TestAPIRoleMiddlewareRequiresAdminForMutations(t *testing.T) {
	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Auth = cfg.AuthConfig{Enabled: true, Mode: "local"}
	})
	called := false
	handler := requireRoles(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}), roleAdmin)
	identityRequest := func(roles ...string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/v1/owner/add", nil)
		return req.WithContext(auth.ContextWithIdentity(context.Background(), auth.Identity{Subject: "7", Roles: roles}))
	}
	for _, tc := range []struct {
		name     string
		req      *http.Request
		wantCode int
	}{
		{"missing identity", httptest.NewRequest(http.MethodPost, "/", nil), http.StatusUnauthorized},
		{"ordinary user", identityRequest(roleUser), http.StatusForbidden},
		{"admin", identityRequest(roleAdmin), http.StatusNoContent},
		{"superadmin", identityRequest(roleSuperAdmin), http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, tc.req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantCode)
			}
		})
	}
	if !called {
		t.Fatal("authorized admin never reached handler")
	}
	// Deliberately disabled auth preserves trusted-network behavior.
	withAPITestConfig(t, func(c *cfg.Config) { c.API.Auth = cfg.AuthConfig{Enabled: false} })
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("auth-disabled role middleware status = %d", rec.Code)
	}
}

func TestAuthorizeSourceStatusReadOwnerAdminOnly(t *testing.T) {
	setupSourceOwnershipTest(t)
	insertOwnedSource(t, dbHandler, 42, "https://owner-status.example/", 7)
	requestFor := func(identity *auth.Identity) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/v1/source/status?q=https://owner-status.example/", nil)
		if identity != nil {
			req = req.WithContext(auth.ContextWithIdentity(context.Background(), *identity))
		}
		return req
	}
	owner := sourceOwnershipIdentity(7, "owner-1", "user")
	other := sourceOwnershipIdentity(8, "owner-2", "user")
	admin := sourceOwnershipIdentity(9, "admin-1", "admin")
	if _, err := authorizeSourceStatusRead(requestFor(nil), "https://owner-status.example/", false); !errors.Is(err, errSourceUnauthenticated) {
		t.Fatalf("unauthenticated error = %v", err)
	}
	if _, err := authorizeSourceStatusRead(requestFor(&owner), "https://owner-status.example/", false); err != nil {
		t.Fatalf("owner read rejected: %v", err)
	}
	if _, err := authorizeSourceStatusRead(requestFor(&other), "https://owner-status.example/", false); !errors.Is(err, errSourceForbidden) {
		t.Fatalf("other owner error = %v", err)
	}
	if _, err := authorizeSourceStatusRead(requestFor(&admin), "https://owner-status.example/", false); err != nil {
		t.Fatalf("admin read rejected: %v", err)
	}
	if _, err := authorizeSourceStatusRead(requestFor(&owner), "https://owner-status.example/", true); !errors.Is(err, errSourceForbidden) {
		t.Fatalf("admin-only owner error = %v", err)
	}
	if _, err := authorizeSourceStatusRead(requestFor(&admin), "", true); err != nil {
		t.Fatalf("admin admin-only list rejected: %v", err)
	}
}

func TestAPIErrorResponsesRedact5xxAndMapOversizedBodies(t *testing.T) {
	rec := httptest.NewRecorder()
	handleErrorAndRespond(rec, errors.New("database failure: postgres://user:top-secret@host/db"), nil, "query failed", http.StatusInternalServerError, http.StatusOK)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "top-secret") || strings.Contains(body, "postgres://") {
		t.Fatalf("500 response leaked internal error: %s", body)
	}
	var envelope map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("response not JSON: %v", err)
	}

	rec = httptest.NewRecorder()
	handleErrorAndRespond(rec, errAPIRequestBodyTooLarge, nil, "request failed", http.StatusBadRequest, http.StatusOK)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body status = %d, want 413", rec.Code)
	}
}

func TestAPIDecodeJSONIsBounded(t *testing.T) {
	withAPITestConfig(t, func(c *cfg.Config) { c.API.MaxRequestBodySize = 8 })
	var dst map[string]interface{}
	if err := decodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":1}`)), &dst); err != nil {
		t.Fatalf("small body rejected: %v", err)
	}
	if err := decodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"a":"0123456789"}`)), &dst); !errors.Is(err, errAPIRequestBodyTooLarge) {
		t.Fatalf("oversize decodeJSON error = %v", err)
	}
	var trailing map[string]interface{}
	if err := decodeJSON(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{} {}`)), &trailing); err == nil {
		t.Fatal("trailing JSON accepted")
	}
}

func TestAPIPluginAllowlistIsFailClosed(t *testing.T) {
	oldPlugins := apiPlugins
	oldAllowed := allowedAPIPlugins
	t.Cleanup(func() { apiPlugins = oldPlugins; allowedAPIPlugins = oldAllowed })
	plugin := plg.JSPlugin{
		Name: "probe",
		API:  &plg.APIMetadata{EndPoint: "/v1/plugin/probe", Methods: []string{"GET"}},
	}
	apiPlugins = plg.NewJSPluginRegister()
	apiPlugins.Register("probe", plugin)

	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Plugins.Enabled = true
		c.API.Plugins.Allowed = nil
	})
	initAllowedAPIPlugins()
	mux := http.NewServeMux()
	registered := []string{}
	registerAPIPluginRoutes(mux, &registered)
	if len(registered) != 0 {
		t.Fatalf("empty allowlist registered plugins: %v", registered)
	}
	if _, pattern := mux.Handler(httptest.NewRequest(http.MethodGet, "/v1/plugin/probe", nil)); pattern != "" {
		t.Fatalf("empty allowlist installed route pattern %q", pattern)
	}

	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Plugins.Enabled = true
		c.API.Plugins.Allowed = []string{"probe"}
	})
	initAllowedAPIPlugins()
	mux = http.NewServeMux()
	registered = nil
	registerAPIPluginRoutes(mux, &registered)
	if len(registered) != 1 || registered[0] != "probe" {
		t.Fatalf("allowlisted plugin not registered: %v", registered)
	}
}

func TestDynamicLoopbackHTTPAssessment(t *testing.T) {
	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "crowler-api",
			HMACSecret: "loopback-assessment-secret-32-bytes", TokenTTL: 60,
		}
		c.API.CORS = cfg.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://console.example"}}
		c.API.Return404 = true
	})
	oldLimiter := limiter
	limiter = rate.NewLimiter(rate.Inf, 0)
	t.Cleanup(func() { limiter = oldLimiter })

	handler := withAuthenticatedPublicMiddlewares(func(w http.ResponseWriter, r *http.Request) {
		if !requireHTTPMethods(w, r, http.MethodGet) {
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second}

	sensitive := []string{"/.env", "/v1/.env", "/v1/api/.env", "/v1/event/.env", "/v1/api/%2eenv", "/v1/%252eenv"}
	for _, path := range sensitive {
		req, err := http.NewRequest(http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("dynamic sensitive path %s status = %d, want 404", path, resp.StatusCode)
		}
	}

	req, _ := http.NewRequest(http.MethodGet, server.URL+"/v1/health", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("dynamic unauthenticated ordinary path status = %d, want 401", resp.StatusCode)
	}

	preflight, _ := http.NewRequest(http.MethodOptions, server.URL+"/v1/health", nil)
	preflight.Header.Set("Origin", "https://console.example")
	preflight.Header.Set("Access-Control-Request-Method", http.MethodGet)
	resp, err = client.Do(preflight)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("dynamic CORS preflight status = %d, want 204", resp.StatusCode)
	}
	if resp.Header.Get("Access-Control-Allow-Origin") != "https://console.example" {
		t.Fatalf("dynamic preflight origin header = %q", resp.Header.Get("Access-Control-Allow-Origin"))
	}
}

func TestAPISourceRemoveAndVacuumPOSTBodyParsing(t *testing.T) {
	handler := setupSourceOwnershipTest(t)
	insertOwnedSource(t, handler, 42, "https://post-remove.example/", 8)
	owner := sourceOwnershipIdentity(7, "owner-1", "user")
	for _, tc := range []struct {
		name string
		path string
		body string
		fn   http.HandlerFunc
	}{
		{"remove url", "/v1/source/remove", `{"url":"https://post-remove.example/"}`, removeSourceHandler},
		{"remove source_id", "/v1/source/remove", `{"source_id":42}`, removeSourceHandler},
		{"vacuum url", "/v1/source/vacuum", `{"url":"https://post-remove.example/"}`, vacuumSourceHandler},
		{"vacuum source_id", "/v1/source/vacuum", `{"source_id":42}`, vacuumSourceHandler},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := sourceMutationRequest(http.MethodPost, tc.path, tc.body, &owner)
			rec := httptest.NewRecorder()
			tc.fn(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403: %s", rec.Code, rec.Body.String())
			}
		})
	}
	// Malformed/empty POST bodies are client errors rather than 500.
	for _, path := range []string{"/v1/source/remove", "/v1/source/vacuum"} {
		fn := removeSourceHandler
		if strings.Contains(path, "vacuum") {
			fn = vacuumSourceHandler
		}
		req := sourceMutationRequest(http.MethodPost, path, `{invalid`, &owner)
		rec := httptest.NewRecorder()
		fn(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s malformed JSON status = %d, want 400", path, rec.Code)
		}
	}
}
