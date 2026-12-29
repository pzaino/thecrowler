package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/time/rate"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
)

func sensitiveProbeScript(name, endpoint string) string {
	return fmt.Sprintf(`// name: %s
// description: synthetic sensitive path probe
// type: api_plugin
// version: 1.0.0
// api_endpoint: %s
// api_methods: GET
// api_auth: none
// api_auth_type: none
result = {synthetic: true, probe: %q};`, name, endpoint, endpoint)
}

func TestAPISensitivePathPluginRoutesRespectAllowlistAndMiddleware(t *testing.T) {
	oldPlugins := apiPlugins
	oldAllowed := allowedAPIPlugins
	oldNetworks := allowedAPINetworks
	oldLimiter := limiter
	sensitivePluginRoutesMu.RLock()
	oldRoutes := make(map[string]struct{}, len(sensitivePluginRoutes))
	for k := range sensitivePluginRoutes {
		oldRoutes[k] = struct{}{}
	}
	sensitivePluginRoutesMu.RUnlock()
	t.Cleanup(func() {
		apiPlugins = oldPlugins
		allowedAPIPlugins = oldAllowed
		allowedAPINetworks = oldNetworks
		limiter = oldLimiter
		sensitivePluginRoutesMu.Lock()
		sensitivePluginRoutes = oldRoutes
		sensitivePluginRoutesMu.Unlock()
	})

	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Plugins.Enabled = true
		c.API.Plugins.Allowed = []string{"env_probe_one", "env_probe_two"}
		c.API.Auth = cfg.AuthConfig{Enabled: false}
		c.API.Return404 = true
	})
	limiter = rate.NewLimiter(rate.Inf, 0)
	allowedAPINetworks = nil
	apiPlugins = plg.NewJSPluginRegister()
	for _, probe := range []struct {
		name     string
		endpoint string
	}{
		{"env_probe_one", "/.env"},
		{"env_probe_two", "/v1/api/.env"},
	} {
		plugin := plg.NewJSPlugin(sensitiveProbeScript(probe.name, probe.endpoint))
		if plugin == nil || plugin.API == nil || plugin.API.EndPoint != probe.endpoint {
			t.Fatalf("failed to construct probe plugin %s: %#v", probe.name, plugin)
		}
		apiPlugins.Register(plugin.Name, *plugin)
	}
	initAllowedAPIPlugins()
	mux := http.NewServeMux()
	registered := []string{}
	registerAPIPluginRoutes(mux, &registered)
	if len(registered) != 2 {
		t.Fatalf("registered plugins = %v, want 2", registered)
	}
	dispatcher := cmn.SensitivePathMiddlewareAllow(mux, isRegisteredSensitiveAPIPluginRequest)

	for _, endpoint := range []string{"/.env", "/v1/api/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d: %s", endpoint, rec.Code, rec.Body.String())
		}
		var payload map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("plugin response is not JSON: %v (%s)", err, rec.Body.String())
		}
		if payload["synthetic"] != true || payload["probe"] != endpoint {
			t.Fatalf("plugin response = %#v", payload)
		}
	}

	// Normal method checks still apply to plugin endpoints.
	rec := httptest.NewRecorder()
	dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/api/.env", nil))
	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Header().Get("Allow"), http.MethodGet) {
		t.Fatalf("plugin method guard status=%d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	// Unregistered sensitive paths and unknown paths stay 404.
	for _, path := range []string{"/v1/.env", "/v1/event/.env", "/v1/does-not-exist"} {
		rec = httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unregistered path %s status = %d, want 404", path, rec.Code)
		}
	}

	// CIDR filtering remains active for sensitive plugin routes.
	_, deniedNet, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	allowedAPINetworks = []*net.IPNet{deniedNet}
	rec = httptest.NewRecorder()
	dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("CIDR-denied plugin status = %d, want 403", rec.Code)
	}
	allowedAPINetworks = nil

	// Rate limiting remains active for sensitive plugin routes.
	limiter = rate.NewLimiter(0, 0)
	rec = httptest.NewRecorder()
	dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited plugin status = %d, want 429", rec.Code)
	}
	limiter = rate.NewLimiter(rate.Inf, 0)

	// Authentication middleware remains active when configured.
	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Plugins.Enabled = true
		c.API.Plugins.Allowed = []string{"env_probe_one", "env_probe_two"}
		c.API.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "crowler-api",
			HMACSecret: "plugin-sensitive-test-secret-32-bytes", TokenTTL: 60,
		}
		c.API.Return404 = true
	})
	initAllowedAPIPlugins()
	authMux := http.NewServeMux()
	authRegistered := []string{}
	registerAPIPluginRoutes(authMux, &authRegistered)
	authDispatcher := cmn.SensitivePathMiddlewareAllow(authMux, isRegisteredSensitiveAPIPluginRequest)
	rec = httptest.NewRecorder()
	authDispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated sensitive plugin status = %d, want 401: %s", rec.Code, rec.Body.String())
	}

	// Fail closed when the plugin is not allowlisted: route is not registered
	// and the sensitive path still returns 404.
	withAPITestConfig(t, func(c *cfg.Config) {
		c.API.Plugins.Enabled = true
		c.API.Plugins.Allowed = nil
		c.API.Auth = cfg.AuthConfig{Enabled: false}
		c.API.Return404 = true
	})
	initAllowedAPIPlugins()
	closedMux := http.NewServeMux()
	closedRegistered := []string{}
	registerAPIPluginRoutes(closedMux, &closedRegistered)
	if len(closedRegistered) != 0 {
		t.Fatalf("non-allowlisted plugins registered: %v", closedRegistered)
	}
	closedDispatcher := cmn.SensitivePathMiddlewareAllow(closedMux, isRegisteredSensitiveAPIPluginRequest)
	rec = httptest.NewRecorder()
	closedDispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("non-allowlisted sensitive plugin status = %d, want 404", rec.Code)
	}
}
