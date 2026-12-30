package main

import (
	"encoding/json"
	"fmt"
	stdlog "log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/time/rate"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
)

func withAPIPluginTestGlobals(t *testing.T) {
	t.Helper()
	oldConfig := config
	oldPlugins := apiPlugins
	oldAllowed := allowedAPIPlugins
	oldNetworks := allowedAPINetworks
	oldLimiter := limiter
	sensitivePluginRoutesMu.RLock()
	oldRoutes := make(map[string]struct{}, len(sensitivePluginRoutes))
	for route := range sensitivePluginRoutes {
		oldRoutes[route] = struct{}{}
	}
	sensitivePluginRoutesMu.RUnlock()
	t.Cleanup(func() {
		config = oldConfig
		apiPlugins = oldPlugins
		allowedAPIPlugins = oldAllowed
		allowedAPINetworks = oldNetworks
		limiter = oldLimiter
		sensitivePluginRoutesMu.Lock()
		sensitivePluginRoutes = oldRoutes
		sensitivePluginRoutesMu.Unlock()
	})
}

func parseAPIPluginTestConfig(t *testing.T, apiYAML string) cfg.Config {
	t.Helper()
	raw := "crawler:\n  workers: 1\n" + apiYAML
	parsed, err := cfg.ParseConfig([]byte(raw))
	if err != nil {
		t.Fatalf("ParseConfig: %v", err)
	}
	return *parsed
}

func newAPITestPlugin(name, endpoint string, methods ...string) plg.JSPlugin {
	if len(methods) == 0 {
		methods = []string{http.MethodGet}
	}
	return plg.JSPlugin{
		Name:        name,
		Description: "synthetic API plugin " + name,
		PType:       "api_plugin",
		Script:      fmt.Sprintf("result = { plugin: %q };", name),
		API: &plg.APIMetadata{
			EndPoint: endpoint,
			Methods:  methods,
			Auth:     "none",
			AuthType: "none",
		},
	}
}

func registerAPITestPlugin(reg *plg.JSPluginRegister, name, endpoint string, methods ...string) {
	reg.Register(name, newAPITestPlugin(name, endpoint, methods...))
}

func registerAPITestPluginRoutes(t *testing.T) (*http.ServeMux, []string) {
	t.Helper()
	mux := http.NewServeMux()
	registered := []string{}
	registerAPIPluginRoutes(mux, &registered)
	return mux, registered
}

func assertRegisteredPluginNames(t *testing.T, got, want []string) {
	t.Helper()
	counts := make(map[string]int, len(got))
	for _, name := range got {
		counts[name]++
	}
	if len(got) != len(want) {
		t.Fatalf("registered plugins = %v, want %v", got, want)
	}
	for _, name := range want {
		if counts[name] != 1 {
			t.Fatalf("registered plugins = %v, want %q exactly once", got, name)
		}
	}
	for name, count := range counts {
		if count != 1 {
			t.Fatalf("registered plugins = %v contains %q %d times", got, name, count)
		}
	}
}

func expectedAllowedKeys(enabled bool, allowed []string) map[string]bool {
	keys := map[string]bool{}
	if !enabled {
		return keys
	}
	for _, name := range allowed {
		name = strings.TrimSpace(name)
		if name != "" {
			keys[name] = true
		}
	}
	return keys
}

func TestAPIPluginAllowlistWildcardBehavior(t *testing.T) {
	tests := []struct {
		name        string
		apiYAML     string
		plugins     map[string]string
		want        []string
		enabled     bool
		allowConfig []string
	}{
		{
			name:        "disabled plugins remain disabled with wildcard",
			apiYAML:     "api:\n  plugins:\n    enabled: false\n    allow: [\"*\"]\n",
			plugins:     map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			enabled:     false,
			allowConfig: []string{"*"},
		},
		{
			name:    "enabled with omitted allowlist denies all",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n",
			plugins: map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			enabled: true,
		},
		{
			name:        "enabled with empty allowlist denies all",
			apiYAML:     "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: []\n",
			plugins:     map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			enabled:     true,
			allowConfig: []string{},
		},
		{
			name:        "explicitly named plugin",
			apiYAML:     "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [beta]\n",
			plugins:     map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			want:        []string{"beta"},
			enabled:     true,
			allowConfig: []string{"beta"},
		},
		{
			name:    "wildcard only authorizes multiple installed plugins",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n",
			plugins: map[string]string{
				"alpha": "/v1/plugin/alpha",
				"beta":  "/v1/plugin/beta",
				"gamma": "/v1/plugin/gamma",
			},
			want:        []string{"alpha", "beta", "gamma"},
			enabled:     true,
			allowConfig: []string{"*"},
		},
		{
			name:    "wildcard combined with named plugins",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [beta, \"*\"]\n",
			plugins: map[string]string{
				"alpha": "/v1/plugin/alpha",
				"beta":  "/v1/plugin/beta",
				"gamma": "/v1/plugin/gamma",
			},
			want:        []string{"alpha", "beta", "gamma"},
			enabled:     true,
			allowConfig: []string{"beta", "*"},
		},
		{
			name:        "whitespace surrounding wildcard is normalized",
			apiYAML:     "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\" * \"]\n",
			plugins:     map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			want:        []string{"alpha", "beta"},
			enabled:     true,
			allowConfig: []string{" * "},
		},
		{
			name:        "whitespace surrounding named plugin is normalized",
			apiYAML:     "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\" beta \"]\n",
			plugins:     map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			want:        []string{"beta"},
			enabled:     true,
			allowConfig: []string{" beta "},
		},
		{
			name:        "duplicate allowlist entries do not duplicate registration",
			apiYAML:     "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [alpha, alpha, \"*\", \"*\", \" alpha \"]\n",
			plugins:     map[string]string{"alpha": "/v1/plugin/alpha", "beta": "/v1/plugin/beta"},
			want:        []string{"alpha", "beta"},
			enabled:     true,
			allowConfig: []string{"alpha", "alpha", "*", "*", " alpha "},
		},
		{
			name:    "partial wildcard is a literal plugin name",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"plugin_*\"]\n",
			plugins: map[string]string{
				"plugin_one": "/v1/plugin/one",
				"plugin_two": "/v1/plugin/two",
				"plugin_*":   "/v1/plugin/literal",
			},
			want:        []string{"plugin_*"},
			enabled:     true,
			allowConfig: []string{"plugin_*"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withAPIPluginTestGlobals(t)
			config = parseAPIPluginTestConfig(t, tc.apiYAML)
			apiPlugins = plg.NewJSPluginRegister()
			names := make([]string, 0, len(tc.plugins))
			for name, endpoint := range tc.plugins {
				registerAPITestPlugin(apiPlugins, name, endpoint)
				names = append(names, name)
			}
			initAllowedAPIPlugins()
			if got, want := allowedAPIPlugins, expectedAllowedKeys(tc.enabled, tc.allowConfig); len(got) != len(want) {
				t.Fatalf("allowedAPIPlugins = %#v, want keys %#v", got, want)
			} else {
				for key := range want {
					if !got[key] {
						t.Fatalf("allowedAPIPlugins = %#v, missing %q", got, key)
					}
				}
				for key := range got {
					if !want[key] {
						t.Fatalf("allowedAPIPlugins = %#v, unexpected %q", got, key)
					}
				}
			}
			mux, registered := registerAPITestPluginRoutes(t)
			assertRegisteredPluginNames(t, registered, tc.want)
			allowedNames := make(map[string]bool, len(tc.want))
			for _, name := range tc.want {
				allowedNames[name] = true
			}
			for name, endpoint := range tc.plugins {
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, endpoint, nil))
				if allowedNames[name] {
					if rec.Code != http.StatusOK {
						t.Fatalf("GET %s for %s status = %d, want 200: %s", endpoint, name, rec.Code, rec.Body.String())
					}
				} else if rec.Code != http.StatusNotFound {
					t.Fatalf("GET %s for unauthorized %s status = %d, want 404", endpoint, name, rec.Code)
				}
			}
		})
	}
}

func TestAPIPluginAllowlistRejectsMissingOrInvalidMetadataWithWildcard(t *testing.T) {
	withAPIPluginTestGlobals(t)
	config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n")
	apiPlugins = plg.NewJSPluginRegister()

	registerAPITestPlugin(apiPlugins, "valid_plugin", "/v1/plugin/valid")
	apiPlugins.Register("nil_api", plg.JSPlugin{Name: "nil_api", PType: "api_plugin"})
	apiPlugins.Register("empty_endpoint", plg.JSPlugin{
		Name: "empty_endpoint", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "", Methods: []string{http.MethodGet}},
	})
	apiPlugins.Register("empty_methods", plg.JSPlugin{
		Name: "empty_methods", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "/v1/plugin/empty-methods"},
	})
	apiPlugins.Register("invalid_endpoint", plg.JSPlugin{
		Name: "invalid_endpoint", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "v1/plugin/invalid", Methods: []string{http.MethodGet}},
	})
	apiPlugins.Register("invalid_method", plg.JSPlugin{
		Name: "invalid_method", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "/v1/plugin/invalid-method", Methods: []string{"TRACE"}},
	})
	apiPlugins.Register("root_catchall", plg.JSPlugin{
		Name: "root_catchall", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "/", Methods: []string{http.MethodGet}},
	})
	apiPlugins.Register("v1_catchall", plg.JSPlugin{
		Name: "v1_catchall", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "/v1/", Methods: []string{http.MethodGet}},
	})
	apiPlugins.Register("trailing_sensitive", plg.JSPlugin{
		Name: "trailing_sensitive", PType: "api_plugin",
		API: &plg.APIMetadata{EndPoint: "/.env/", Methods: []string{http.MethodGet}},
	})
	apiPlugins.Register("lib_with_api_metadata", plg.JSPlugin{
		Name: "lib_with_api_metadata", PType: "lib_plugin",
		Script: "result = {ok: true};",
		API:    &plg.APIMetadata{EndPoint: "/v1/plugin/lib", Methods: []string{http.MethodGet}},
	})
	badMethods := plg.NewJSPlugin(`// name: bad_methods
// description: invalid API method metadata
// type: api_plugin
// api_endpoint: /v1/plugin/bad-methods
// api_methods: TRACE
result = {ok: true};`)
	if badMethods == nil || badMethods.API == nil || len(badMethods.API.Methods) != 0 {
		t.Fatalf("invalid method metadata was not rejected by plugin parsing: %#v", badMethods)
	}
	apiPlugins.Register(badMethods.Name, *badMethods)
	registerAPITestPlugin(apiPlugins, "valid_after_invalid", "/v1/plugin/valid-after")

	initAllowedAPIPlugins()
	mux, registered := registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, registered, []string{"valid_plugin", "valid_after_invalid"})
	for _, endpoint := range []string{"/v1/plugin/valid", "/v1/plugin/valid-after"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("valid plugin route %s status = %d: %s", endpoint, rec.Code, rec.Body.String())
		}
	}
	for _, endpoint := range []string{
		"/v1/plugin/empty-methods",
		"/v1/plugin/bad-methods",
		"/v1/plugin/invalid",
		"/v1/plugin/invalid-method",
		"/v1/plugin/lib",
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("invalid or ineligible metadata route %s status = %d, want 404", endpoint, rec.Code)
		}
	}

	// Catch-all/trailing-slash endpoint metadata is rejected, and sensitive
	// paths remain protected at the dispatch boundary even with wildcard.
	dispatcher := cmn.SensitivePathMiddlewareAllow(mux, isRegisteredSensitiveAPIPluginRequest)
	for _, path := range []string{"/.env", "/.env/", "/v1/.env", "/v1/api/.env", "/v1/event/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("sensitive path %s status = %d, want 404 with wildcard catch-all plugins", path, rec.Code)
		}
	}
}

func TestAPIPluginAllowlistCanonicalAndLegacyYAMLPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		apiYAML string
		want    []string
	}{
		{
			name:    "canonical allow only",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [canonical]\n",
			want:    []string{"canonical"},
		},
		{
			name:    "legacy allowed only",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allowed: [legacy]\n",
			want:    []string{"legacy"},
		},
		{
			name:    "both properties legacy takes precedence",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [canonical]\n    allowed: [legacy]\n",
			want:    []string{"legacy"},
		},
		{
			name:    "legacy explicit empty blocks canonical wildcard",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n    allowed: []\n",
			want:    nil,
		},
		{
			name:    "legacy wildcard takes precedence over canonical named list",
			apiYAML: "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [canonical]\n    allowed: [\"*\"]\n",
			want:    []string{"canonical", "legacy"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withAPIPluginTestGlobals(t)
			config = parseAPIPluginTestConfig(t, tc.apiYAML)
			apiPlugins = plg.NewJSPluginRegister()
			registerAPITestPlugin(apiPlugins, "canonical", "/v1/plugin/canonical")
			registerAPITestPlugin(apiPlugins, "legacy", "/v1/plugin/legacy")
			initAllowedAPIPlugins()
			_, registered := registerAPITestPluginRoutes(t)
			assertRegisteredPluginNames(t, registered, tc.want)
		})
	}
}

func TestAPIPluginWildcardDoesNotRegisterRepeatedPluginTwice(t *testing.T) {
	withAPIPluginTestGlobals(t)
	config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n")
	apiPlugins = plg.NewJSPluginRegister()
	plugin := newAPITestPlugin("alpha", "/v1/plugin/alpha")
	apiPlugins.Register("alpha", plugin)
	apiPlugins.Register("alpha", plugin)
	if len(apiPlugins.Order) != 2 {
		t.Fatalf("fixture plugin order = %v, want duplicate registry entry fixture", apiPlugins.Order)
	}
	initAllowedAPIPlugins()
	mux, registered := registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, registered, []string{"alpha"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/plugin/alpha", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("repeated plugin route status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAPIPluginWildcardLoadsNewlyInstalledPluginsWithoutConfigChange(t *testing.T) {
	withAPIPluginTestGlobals(t)
	pluginDir := t.TempDir()
	config = parseAPIPluginTestConfig(t, fmt.Sprintf(`
api:
  plugins:
    enabled: true
    timeout: 30
    allow: ["*"]
plugins:
  locations:
    - type: local
      path:
        - %q
`, filepath.Join(pluginDir, "*.js")))
	if err := os.WriteFile(filepath.Join(pluginDir, "alpha.js"),
		[]byte(sensitiveProbeScript("alpha_plugin", "/v1/plugin/alpha")), 0o600); err != nil {
		t.Fatal(err)
	}
	// Missing endpoint metadata must be skipped even though the wildcard is active.
	if err := os.WriteFile(filepath.Join(pluginDir, "missing_endpoint.js"),
		[]byte("// name: missing_endpoint\n// description: missing endpoint metadata\n// type: api_plugin\n// api_methods: GET\nresult = {ok: true};"), 0o600); err != nil {
		t.Fatal(err)
	}

	apiPlugins = plg.NewJSPluginRegister().LoadPluginsFromConfig(&config, "api_plugin")
	initAllowedAPIPlugins()
	mux, registered := registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, registered, []string{"alpha_plugin"})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/plugin/alpha", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("alpha plugin route status = %d: %s", rec.Code, rec.Body.String())
	}

	// Installing and loading another eligible API plugin requires no plugin
	// allowlist configuration change when the explicit wildcard is active.
	if err := os.WriteFile(filepath.Join(pluginDir, "beta.js"),
		[]byte(sensitiveProbeScript("beta_plugin", "/v1/plugin/beta")), 0o600); err != nil {
		t.Fatal(err)
	}
	apiPlugins = plg.NewJSPluginRegister().LoadPluginsFromConfig(&config, "api_plugin")
	initAllowedAPIPlugins()
	mux, registered = registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, registered, []string{"alpha_plugin", "beta_plugin"})
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/plugin/beta", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("newly installed plugin route status = %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAPIPluginWildcardSafeRegistrationSkipsInvalidPatternsCollisionsAndBuiltIns(t *testing.T) {
	withAPIPluginTestGlobals(t)
	config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n")
	apiPlugins = plg.NewJSPluginRegister()
	registerAPITestPlugin(apiPlugins, "before", "/v1/plugin/before")
	registerAPITestPlugin(apiPlugins, "invalid_pattern", "/v1/{bad-name}")
	registerAPITestPlugin(apiPlugins, "duplicate_one", "/v1/plugin/same")
	apiPlugins.Register("duplicate_two", newAPITestPlugin("duplicate_two", "/v1/plugin/same"))
	registerAPITestPlugin(apiPlugins, "builtin_collision", "/v1/health")
	registerAPITestPlugin(apiPlugins, "after", "/v1/plugin/after")

	initAllowedAPIPlugins()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/health", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	registered := []string{}
	registerAPIPluginRoutes(mux, &registered)
	assertRegisteredPluginNames(t, registered, []string{"before", "duplicate_one", "after"})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/plugin/same", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("duplicate endpoint first plugin status = %d: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("duplicate endpoint response is not JSON: %v (%s)", err, rec.Body.String())
	}
	if payload["plugin"] != "duplicate_one" {
		t.Fatalf("duplicate endpoint resolved to %#v, want duplicate_one", payload)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/health", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("built-in route status = %d, want 204 (plugin collision must not replace it)", rec.Code)
	}
	for _, endpoint := range []string{"/v1/plugin/before", "/v1/plugin/after"} {
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("valid plugin route %s status = %d: %s", endpoint, rec.Code, rec.Body.String())
		}
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/plugin/does-not-exist", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unregistered path status = %d, want 404", rec.Code)
	}
}

func TestAPIPluginAllowlistNormalizesWhitespaceMethods(t *testing.T) {
	withAPIPluginTestGlobals(t)
	config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n")
	apiPlugins = plg.NewJSPluginRegister()
	plugin := newAPITestPlugin("method_plugin", "  /v1/plugin/method  ", " get ", "post", "GET")
	apiPlugins.Register("method_plugin", plugin)
	initAllowedAPIPlugins()
	mux, registered := registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, registered, []string{"method_plugin"})

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(method, "/v1/plugin/method", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s normalized method route status = %d: %s", method, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v1/plugin/method", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("normalized method guard status=%d allow=%q, want 405 with normalized Allow", rec.Code, rec.Header().Get("Allow"))
	}
}

func TestAPIPluginWildcardReloadRefreshesRoutesAndAuthorization(t *testing.T) {
	withAPIPluginTestGlobals(t)
	oldMux := http.DefaultServeMux
	oldRoutes := cmn.GetAPIRoutes()
	oldHub := apiWSHub
	oldReload := initAllForReload
	apiMuxMu.RLock()
	oldActiveMux := activeAPIMux
	oldInitialized := apiRoutesInitialized.Load()
	apiMuxMu.RUnlock()
	t.Cleanup(func() {
		initAllForReload = oldReload
		cmn.ReplaceAPIRoutes(oldRoutes)
		http.DefaultServeMux = oldMux
		apiWSHub = oldHub
		apiMuxMu.Lock()
		activeAPIMux = oldActiveMux
		apiRoutesInitialized.Store(oldInitialized)
		apiMuxMu.Unlock()
	})
	initAllForReload = func(_ *string, c *cfg.Config, _ **rate.Limiter) error {
		apiPlugins = plg.NewJSPluginRegister().LoadPluginsFromConfig(c, "api_plugin")
		return initAllowedAPICIDRs()
	}

	pluginDir := t.TempDir()
	config = parseAPIPluginTestConfig(t, fmt.Sprintf(`
api:
  enable_default: false
  enable_console: false
  enable_api_docs: false
  return_404: true
  plugins:
    enabled: true
    timeout: 30
    allow: ["*"]
plugins:
  locations:
    - type: local
      path:
        - %q
`, filepath.Join(pluginDir, "*.js")))
	limiter = rate.NewLimiter(rate.Inf, 0)
	allowedAPINetworks = nil
	for file, script := range map[string]string{
		"alpha.js": sensitiveProbeScript("alpha_plugin", "/v1/plugin/alpha"),
		"env.js":   sensitiveProbeScript("env_probe", "/.env"),
	} {
		if err := os.WriteFile(filepath.Join(pluginDir, file), []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	apiPlugins = plg.NewJSPluginRegister().LoadPluginsFromConfig(&config, "api_plugin")
	http.DefaultServeMux = http.NewServeMux()
	initAPIv1()
	setActiveAPIMux(http.DefaultServeMux)
	initialHub := apiWSHub
	if initialHub == nil {
		t.Fatal("initAPIv1 did not initialize the WebSocket hub")
	}

	dispatcher := newAPIServerHandler()
	for _, path := range []string{"/v1/plugin/alpha", "/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("initial wildcard plugin route %s status = %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	// A newly installed/loaded plugin becomes routable after reload without
	// changing the wildcard allowlist configuration, and the live hub is kept.
	// api.websocket changes require a restart, so reusing the hub across a
	// changed configuration is intentional and documented.
	config.API.WebSocket.Enabled = !config.API.WebSocket.Enabled
	config.API.WebSocket.AllowedOrigins = []string{"https://changed.example"}
	if err := os.WriteFile(filepath.Join(pluginDir, "beta.js"),
		[]byte(sensitiveProbeScript("beta_plugin", "/v1/plugin/beta")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := reloadAPIAfterConfigSignal(nil, &config, &limiter); err != nil {
		t.Fatalf("reloadAPIAfterConfigSignal: %v", err)
	}
	if apiWSHub != initialHub {
		t.Fatal("route reload replaced the live WebSocket hub despite restart-only websocket settings")
	}
	dispatcher = newAPIServerHandler()
	for _, path := range []string{"/v1/plugin/alpha", "/v1/plugin/beta", "/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("reloaded wildcard plugin route %s status = %d: %s", path, rec.Code, rec.Body.String())
		}
	}
	if _, pattern := http.DefaultServeMux.Handler(httptest.NewRequest(http.MethodGet, "/v1/health", nil)); pattern != "/v1/health" {
		t.Fatalf("reloaded router missing static health route: %q", pattern)
	}

	// Removing the wildcard / emptying the allowlist and reloading must remove
	// previously registered plugin routes and sensitive-path exemptions rather
	// than failing open.
	config.API.Plugins.Allowed = []string{}
	if err := reloadAPIAfterConfigSignal(nil, &config, &limiter); err != nil {
		t.Fatalf("reloadAPIAfterConfigSignal empty allowlist: %v", err)
	}
	dispatcher = newAPIServerHandler()
	for _, path := range []string{"/v1/plugin/alpha", "/v1/plugin/beta", "/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("empty allowlist reload left plugin route %s accessible: status=%d", path, rec.Code)
		}
	}
	for _, route := range cmn.GetAPIRoutes() {
		if strings.HasPrefix(route.Path, "/v1/plugin/") {
			t.Fatalf("reload left plugin route metadata registered: %+v", route)
		}
	}

	// Disabling API plugins must also win even if a wildcard list remains, and
	// stale sensitive-path exemptions from the enabled state must be cleared.
	config.API.Plugins.Enabled = false
	config.API.Plugins.Allowed = []string{"*"}
	if err := reloadAPIAfterConfigSignal(nil, &config, &limiter); err != nil {
		t.Fatalf("reloadAPIAfterConfigSignal disabled: %v", err)
	}
	dispatcher = newAPIServerHandler()
	for _, path := range []string{"/v1/plugin/alpha", "/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("disabled plugins reload left %s accessible: status=%d", path, rec.Code)
		}
	}
	if isRegisteredSensitiveAPIPluginRequest(httptest.NewRequest(http.MethodGet, "/.env", nil)) {
		t.Fatal("disabled plugins reload left stale sensitive-path exemption")
	}
}

func TestAPIRouteMetadataReloadIsAtomicDuringConcurrentDocsRequests(t *testing.T) {
	withAPIPluginTestGlobals(t)
	oldMux := http.DefaultServeMux
	oldRoutes := cmn.GetAPIRoutes()
	oldHub := apiWSHub
	oldReload := initAllForReload
	apiMuxMu.RLock()
	oldActiveMux := activeAPIMux
	oldInitialized := apiRoutesInitialized.Load()
	apiMuxMu.RUnlock()
	t.Cleanup(func() {
		initAllForReload = oldReload
		cmn.ReplaceAPIRoutes(oldRoutes)
		http.DefaultServeMux = oldMux
		apiWSHub = oldHub
		apiMuxMu.Lock()
		activeAPIMux = oldActiveMux
		apiRoutesInitialized.Store(oldInitialized)
		apiMuxMu.Unlock()
	})

	config = parseAPIPluginTestConfig(t, `
api:
  enable_default: false
  enable_console: false
  enable_api_docs: true
  return_404: true
  plugins:
    enabled: true
    timeout: 30
    allow: ["*"]
`)
	config.API.EnableAPIDocs = true
	limiter = rate.NewLimiter(rate.Inf, 0)
	allowedAPINetworks = nil
	apiPlugins = plg.NewJSPluginRegister()
	registerAPITestPlugin(apiPlugins, "alpha_plugin", "/v1/plugin/alpha")
	http.DefaultServeMux = http.NewServeMux()
	initAPIv1()
	setActiveAPIMux(http.DefaultServeMux)
	dispatcher := newAPIServerHandler()

	checkDocs := func() error {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/openapi.json", nil))
		if rec.Code != http.StatusOK {
			return fmt.Errorf("openapi status = %d: %s", rec.Code, rec.Body.String())
		}
		var spec struct {
			Paths map[string]json.RawMessage `json:"paths"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &spec); err != nil {
			return fmt.Errorf("openapi response is not JSON: %v", err)
		}
		if _, ok := spec.Paths["/v1/health"]; !ok {
			return fmt.Errorf("openapi response missing /v1/health")
		}
		if _, ok := spec.Paths["/v1/plugin/alpha"]; !ok {
			return fmt.Errorf("openapi response missing /v1/plugin/alpha")
		}
		rec = httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/docs", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/v1/health") {
			return fmt.Errorf("docs response incomplete: status=%d body=%s", rec.Code, rec.Body.String())
		}
		return nil
	}
	if err := checkDocs(); err != nil {
		t.Fatalf("initial documents check: %v", err)
	}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	errCh := make(chan error, 8)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := checkDocs(); err != nil {
					select {
					case errCh <- err:
					default:
					}
					return
				}
			}
		}()
	}
	for i := 0; i < 25; i++ {
		if err := reloadAPIRoutes(); err != nil {
			t.Fatalf("reloadAPIRoutes: %v", err)
		}
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent docs request observed invalid reload state: %v", err)
	}
}

func TestAllowedAPICIDRsReloadReplacesAndSynchronizes(t *testing.T) {
	withAPIPluginTestGlobals(t)
	config = parseAPIPluginTestConfig(t, "api:\n  allowed_ips: [\"10.0.0.0/8\"]\n")
	if err := initAllowedAPICIDRs(); err != nil {
		t.Fatalf("initAllowedAPICIDRs: %v", err)
	}
	assertSnapshot := func(want int) {
		t.Helper()
		if got := len(allowedAPINetworkSnapshot()); got != want {
			t.Fatalf("allowed CIDR snapshot len = %d, want %d", got, want)
		}
	}
	assertSnapshot(1)
	handler := CIDRFilterMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	request := func(ip string) int {
		req := httptest.NewRequest(http.MethodGet, "/v1/health", nil)
		req.RemoteAddr = ip
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if got := request("10.1.2.3:1234"); got != http.StatusNoContent {
		t.Fatalf("allowed CIDR request status = %d, want 204", got)
	}
	if got := request("192.168.1.10:1234"); got != http.StatusForbidden {
		t.Fatalf("denied CIDR request status = %d, want 403", got)
	}

	config.API.AllowedIPs = []string{"192.168.0.0/16"}
	if err := initAllowedAPICIDRs(); err != nil {
		t.Fatalf("initAllowedAPICIDRs replacement: %v", err)
	}
	assertSnapshot(1)
	if got := request("10.1.2.3:1234"); got != http.StatusForbidden {
		t.Fatalf("old CIDR remained authorized after reload: status=%d", got)
	}
	if got := request("192.168.1.10:1234"); got != http.StatusNoContent {
		t.Fatalf("replacement CIDR request status = %d, want 204", got)
	}

	config.API.AllowedIPs = nil
	if err := initAllowedAPICIDRs(); err != nil {
		t.Fatalf("initAllowedAPICIDRs clear: %v", err)
	}
	assertSnapshot(0)
	if got := request("10.1.2.3:1234"); got != http.StatusNoContent {
		t.Fatalf("empty CIDR reload did not remove old restriction: status=%d", got)
	}

	// Concurrent request filtering while CIDR lists are replaced must be
	// race-free (verified under go test -race).
	replaceAllowedAPICIDRs([]string{"10.0.0.0/8"})
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = request("10.1.2.3:1234")
				}
			}
		}(i)
	}
	for i := 0; i < 100; i++ {
		if i%2 == 0 {
			replaceAllowedAPICIDRs([]string{"10.0.0.0/8"})
		} else {
			replaceAllowedAPICIDRs(nil)
		}
	}
	close(stop)
	wg.Wait()
}

func TestAPIPluginWildcardStartupLogging(t *testing.T) {
	oldWriter := stdlog.Writer()
	oldFlags := stdlog.Flags()
	var output strings.Builder
	stdlog.SetOutput(&output)
	stdlog.SetFlags(0)
	t.Cleanup(func() {
		stdlog.SetOutput(oldWriter)
		stdlog.SetFlags(oldFlags)
	})

	t.Run("wildcard only is not counted as one plugin", func(t *testing.T) {
		withAPIPluginTestGlobals(t)
		output.Reset()
		config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [\"*\"]\n")
		initAllowedAPIPlugins()
		logText := output.String()
		if !strings.Contains(logText, `operator explicitly authorized all eligible API plugins with wildcard "*"`) ||
			!strings.Contains(logText, "named plugins also configured: 0") {
			t.Fatalf("wildcard startup log missing or unclear: %q", logText)
		}
		if strings.Contains(logText, "allowlist loaded (1 plugins)") {
			t.Fatalf("wildcard was incorrectly reported as one authorized plugin: %q", logText)
		}
	})

	t.Run("wildcard with named plugin reports named count separately", func(t *testing.T) {
		withAPIPluginTestGlobals(t)
		output.Reset()
		config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: true\n    timeout: 30\n    allow: [probe, \" * \"]\n")
		initAllowedAPIPlugins()
		logText := output.String()
		if !strings.Contains(logText, `operator explicitly authorized all eligible API plugins with wildcard "*"`) ||
			!strings.Contains(logText, "named plugins also configured: 1") {
			t.Fatalf("wildcard startup log missing or unclear: %q", logText)
		}
	})

	t.Run("disabled wildcard emits no active wildcard log", func(t *testing.T) {
		withAPIPluginTestGlobals(t)
		output.Reset()
		config = parseAPIPluginTestConfig(t, "api:\n  plugins:\n    enabled: false\n    allow: [\"*\"]\n")
		initAllowedAPIPlugins()
		if strings.Contains(output.String(), "operator explicitly authorized all eligible API plugins") {
			t.Fatalf("disabled wildcard emitted active authorization log: %q", output.String())
		}
	})
}

func TestAPISensitivePathPluginRoutesWildcardAuthorizationPreservesSecurity(t *testing.T) {
	withAPIPluginTestGlobals(t)
	config = parseAPIPluginTestConfig(t, `
api:
  plugins:
    enabled: true
    timeout: 30
    allow: ["*"]
  return_404: true
`)
	config.API.Auth = cfg.AuthConfig{Enabled: false}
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
	mux, registered := registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, registered, []string{"env_probe_one", "env_probe_two"})
	dispatcher := cmn.SensitivePathMiddlewareAllow(mux, isRegisteredSensitiveAPIPluginRequest)

	for _, endpoint := range []string{"/.env", "/v1/api/.env"} {
		rec := httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, endpoint, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("wildcard GET %s status = %d: %s", endpoint, rec.Code, rec.Body.String())
		}
		var payload map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("plugin response is not JSON: %v (%s)", err, rec.Body.String())
		}
		if payload["synthetic"] != true || payload["probe"] != endpoint {
			t.Fatalf("plugin response = %#v", payload)
		}
	}

	// Method restrictions remain active.
	rec := httptest.NewRecorder()
	dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/api/.env", nil))
	if rec.Code != http.StatusMethodNotAllowed || !strings.Contains(rec.Header().Get("Allow"), http.MethodGet) {
		t.Fatalf("method guard status=%d allow=%q", rec.Code, rec.Header().Get("Allow"))
	}

	// Unregistered sensitive and unknown paths remain 404.
	for _, path := range []string{"/v1/.env", "/v1/event/.env", "/v1/does-not-exist"} {
		rec = httptest.NewRecorder()
		dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("unregistered path %s status = %d, want 404", path, rec.Code)
		}
	}

	// CIDR filtering remains active.
	_, deniedNet, err := net.ParseCIDR("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	allowedAPINetworks = []*net.IPNet{deniedNet}
	rec = httptest.NewRecorder()
	dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("CIDR-denied wildcard plugin status = %d, want 403", rec.Code)
	}
	allowedAPINetworks = nil

	// Rate limiting remains active.
	limiter = rate.NewLimiter(0, 0)
	rec = httptest.NewRecorder()
	dispatcher.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited wildcard plugin status = %d, want 429", rec.Code)
	}
	limiter = rate.NewLimiter(rate.Inf, 0)

	// Authentication remains active when configured.
	config.API.Auth = cfg.AuthConfig{
		Enabled: true, Mode: "local", Issuer: "crowler", Audience: "crowler-api",
		HMACSecret: "plugin-wildcard-test-secret-32-bytes", TokenTTL: 60,
	}
	initAllowedAPIPlugins()
	authMux, authRegistered := registerAPITestPluginRoutes(t)
	assertRegisteredPluginNames(t, authRegistered, []string{"env_probe_one", "env_probe_two"})
	authDispatcher := cmn.SensitivePathMiddlewareAllow(authMux, isRegisteredSensitiveAPIPluginRequest)
	for _, token := range []string{"", "not-a-valid-token"} {
		rec = httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/v1/api/.env", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		authDispatcher.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("wildcard plugin auth token=%q status = %d, want 401: %s", token, rec.Code, rec.Body.String())
		}
	}
}
