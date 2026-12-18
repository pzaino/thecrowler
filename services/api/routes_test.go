package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"golang.org/x/time/rate"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestInitAPIv1RegistersSearchConsoleAndDocsRoutes(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = false
	config.API.EnableConsole = true
	config.API.EnableAPIDocs = true
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()

	registeredRoutes := []string{
		"/v1/health",
		"/v1/health/",
		"/v1/ready",
		"/v1/ready/",
		"/v1/timeseries/metrics",
		"/v1/timeseries/capabilities",
		"/v1/timeseries",
		"/v1/timeseries/observations",
		"/v1/timeseries/drilldown",
		"/v1/timeseries/dimensions",
		"/v1/search/general",
		"/v1/search/netinfo",
		"/v1/search/httpinfo",
		"/v1/search/screenshot",
		"/v1/search/webobject",
		"/v1/search/correlated_sites",
		"/v1/search/collected_data",
		"/v1/search/correlated_sources",
		"/v1/search/pages",
		"/v1/search/webobjects_by_source",
		"/v1/search/webobjects_by_source_uid",
		"/v1/search/source_status_by_uid",
		"/v1/search/source_uid_by_name",
		"/v1/search/source_uid_by_url",
		"/v1/search/scraped_data",
		"/v1/search/scraped_data_field",
		"/v1/search/artifacts",
		"/v1/search/artifacts_field",
		"/v1/search/artifacts_fields",
		"/v1/search/artifacts_attribute",
		"/v1/search/objects_attribute",
		"/v1/search/objects_attributes",
		"/v1/source/add",
		"/v1/console/source/pages",
		"/v1/source/remove",
		"/v1/source/update",
		"/v1/source/vacuum",
		"/v1/source/status",
		"/v1/source/statuses",
		"/v1/source/statuses/filter",
		"/v1/config/information_seed/providers",
		"/v1/config/vdis",
		"/v1/information_seed/add",
		"/v1/information_seed/status",
		"/v1/information_seed/list",
		"/v1/information_seed/sources",
		"/v1/information_seed/candidates",
		"/v1/information_seed/retry",
		"/v1/information_seed/disable",
		"/v1/information_seed/update",
		"/v1/information_seed/remove",
		//"/v1/information_seed/{id}/diagnostics", // this test requires extra logic to handle {id}
		"/v1/information_seed/list",
		"/v1/owner/add",
		"/v1/owner/update",
		"/v1/owner/remove",
		"/v1/category/add",
		"/v1/category/update",
		"/v1/category/remove",
		"/v1/openapi.json",
		"/v1/docs",
	}
	for _, route := range registeredRoutes {
		t.Run(route, func(t *testing.T) {
			_, pattern := http.DefaultServeMux.Handler(httptest.NewRequest(http.MethodGet, route, nil))
			if pattern != route {
				t.Fatalf("registered pattern for %q = %q, want %q", route, pattern, route)
			}
		})
	}

	plannedOrUnregisteredRoutes := []string{
		"/v1/information-seed/add",
		"/v1/owner/list",
		"/v1/category/list",
	}
	for _, route := range plannedOrUnregisteredRoutes {
		t.Run(route, func(t *testing.T) {
			_, pattern := http.DefaultServeMux.Handler(httptest.NewRequest(http.MethodGet, route, nil))
			if pattern != "" {
				t.Fatalf("unexpected registered pattern for %q = %q", route, pattern)
			}
		})
	}
}

func TestTimeSeriesRoutesAppearInOpenAPI(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = false
	config.API.EnableAPIDocs = true
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()
	spec := cmn.BuildOpenAPISpec(cmn.GetAPIRoutes(), cmn.OpenAPIOptions{Title: "test", Version: "v1"})
	for _, path := range []string{"/v1/timeseries/capabilities", "/v1/timeseries/metrics", "/v1/timeseries", "/v1/timeseries/observations", "/v1/timeseries/drilldown", "/v1/timeseries/dimensions"} {
		operation, ok := spec.Paths[path]["get"]
		if !ok {
			t.Fatalf("OpenAPI specification is missing GET %s", path)
		}
		if operation.Responses["200"].Content["application/json"].Schema == nil {
			t.Fatalf("OpenAPI response schema is missing for GET %s", path)
		}
	}
}

func TestInitAPIv1OmitsDefaultAndConsoleRoutesWhenDisabled(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = true
	config.API.EnableConsole = false
	config.API.EnableAPIDocs = false
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()

	registeredRoutes := []string{"/v1/health", "/v1/health/", "/v1/ready", "/v1/ready/"}
	for _, route := range registeredRoutes {
		t.Run(route, func(t *testing.T) {
			_, pattern := http.DefaultServeMux.Handler(httptest.NewRequest(http.MethodGet, route, nil))
			if pattern != route {
				t.Fatalf("registered pattern for %q = %q, want %q", route, pattern, route)
			}
		})
	}

	unregisteredRoutes := []string{
		"/v1/timeseries/metrics",
		"/v1/timeseries/capabilities",
		"/v1/timeseries",
		"/v1/timeseries/observations",
		"/v1/timeseries/drilldown",
		"/v1/timeseries/dimensions",
		"/v1/search/general",
		"/v1/search/pages",
		"/v1/search/artifacts",
		"/v1/source/add",
		"/v1/information_seed/list",
		"/v1/openapi.json",
		"/v1/docs",
	}
	for _, route := range unregisteredRoutes {
		t.Run(route, func(t *testing.T) {
			_, pattern := http.DefaultServeMux.Handler(httptest.NewRequest(http.MethodGet, route, nil))
			if pattern != "" {
				t.Fatalf("unexpected registered pattern for %q = %q", route, pattern)
			}
		})
	}
}

func TestDocumentedAPIEndpointsAreRegistered(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = false
	config.API.EnableConsole = true
	config.API.EnableAPIDocs = true
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()

	doc, err := os.ReadFile("../../docs/api/README.md")
	if err != nil {
		t.Fatalf("read docs/api/README.md: %v", err)
	}
	documented := documentedAPIEndpointRefs(string(doc))
	if len(documented) == 0 {
		t.Fatalf("expected documented API endpoints")
	}
	for _, ref := range documented {
		t.Run(ref.method+" "+ref.path, func(t *testing.T) {
			requestPath := documentedEndpointRequestPath(ref.path)
			req := httptest.NewRequest(ref.method, requestPath, nil)
			handler, pattern := http.DefaultServeMux.Handler(req)
			wantUnqualified := ref.path
			wantMethodQualified := ref.method + " " + ref.path
			if pattern != wantUnqualified && pattern != wantMethodQualified {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, req)
				t.Fatalf("documented endpoint %s %s resolved to pattern %q (status %d, Allow %q), want %q or %q",
					ref.method, ref.path, pattern, rec.Code, rec.Header().Get("Allow"), wantUnqualified, wantMethodQualified)
			}
		})
	}
}

type documentedEndpointRef struct {
	method string
	path   string
}

func documentedAPIEndpointRefs(markdown string) []documentedEndpointRef {
	tableEndpointRE := regexp.MustCompile("(?m)^\\s*\\|\\s*(GET/POST|GET|POST|PUT|PATCH|DELETE)\\s*\\|\\s*`(/v1/[^` ?]+)`")
	endpointRE := regexp.MustCompile("`(?:(GET/POST|GET|POST|PUT|PATCH|DELETE)\\s+)?(/v1/[^` ?]+)")
	seen := map[string]bool{}
	pathSeen := map[string]bool{}
	var refs []documentedEndpointRef
	addRef := func(method, path string) {
		path = strings.TrimSpace(path)
		if path == "" || strings.HasSuffix(path, "/*") {
			return
		}
		key := method + " " + path
		if seen[key] {
			return
		}
		seen[key] = true
		pathSeen[path] = true
		refs = append(refs, documentedEndpointRef{method: method, path: path})
	}

	// Table rows keep the method in its own cell, so parse those before the
	// inline code spans used elsewhere in the documentation.
	for _, match := range tableEndpointRE.FindAllStringSubmatch(markdown, -1) {
		for _, method := range documentedEndpointMethods(match[1]) {
			addRef(method, match[2])
		}
	}
	for _, match := range endpointRE.FindAllStringSubmatch(markdown, -1) {
		if match[1] == "" && pathSeen[strings.TrimSpace(match[2])] {
			continue
		}
		for _, method := range documentedEndpointMethods(match[1]) {
			addRef(method, match[2])
		}
	}
	return refs
}

func documentedEndpointMethods(method string) []string {
	switch method {
	case "":
		return []string{http.MethodGet}
	case "GET/POST":
		return []string{http.MethodGet, http.MethodPost}
	default:
		return []string{method}
	}
}

func documentedEndpointRequestPath(path string) string {
	return strings.NewReplacer("{id}", "123", "{name}", "example").Replace(path)
}

func TestInformationSeedPathActionsAppearAsPostInOpenAPI(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.EnableConsole = true
	config.API.EnableAPIDocs = true
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()
	spec := cmn.BuildOpenAPISpec(cmn.GetAPIRoutes(), cmn.OpenAPIOptions{Title: "test", Version: "v1"})
	for _, test := range []struct {
		path        string
		expectsBody bool
	}{
		{path: "/v1/information_seed/{id}/rerun"},
		{path: "/v1/information_seed/{id}/disable"},
		{path: "/v1/information_seed/{id}/enable", expectsBody: true},
	} {
		operations := spec.Paths[test.path]
		operation, ok := operations["post"]
		if !ok {
			t.Errorf("OpenAPI specification is missing POST %s", test.path)
			continue
		}
		if _, ok := operations["get"]; ok {
			t.Errorf("OpenAPI specification incorrectly exposes GET %s", test.path)
		}
		pathParameter := false
		for _, parameter := range operation.Parameters {
			if parameter.Name == "id" && parameter.In == "path" && parameter.Required {
				pathParameter = true
			}
		}
		if !pathParameter {
			t.Errorf("OpenAPI POST %s is missing required path parameter id", test.path)
		}
		if test.expectsBody {
			if operation.RequestBody == nil {
				t.Errorf("OpenAPI POST %s is missing its request body", test.path)
			} else if schema, ok := operation.RequestBody.Content["application/json"].Schema.(cmn.OpenAPISchema); !ok {
				t.Errorf("OpenAPI POST %s request body schema has type %T", test.path, operation.RequestBody.Content["application/json"].Schema)
			} else if _, ok := schema.Properties["queue_pending"]; !ok {
				t.Errorf("OpenAPI POST %s request body is missing queue_pending", test.path)
			}
		} else if operation.RequestBody != nil {
			t.Errorf("OpenAPI POST %s unexpectedly advertises a request body", test.path)
		}
	}
}

func TestInformationSeedPathActionRoutesDispatchPOST(t *testing.T) {
	mux := setupInformationSeedRouteTestMux(t, true)
	routesByPath := map[string][]cmn.APIRoute{}
	for _, route := range cmn.GetAPIRoutes() {
		routesByPath[route.Path] = append(routesByPath[route.Path], route)
	}

	actions := []struct {
		name string
		path string
	}{
		{name: "rerun", path: "/v1/information_seed/{id}/rerun"},
		{name: "disable", path: "/v1/information_seed/{id}/disable"},
		{name: "enable", path: "/v1/information_seed/{id}/enable"},
	}
	for _, action := range actions {
		t.Run(action.name, func(t *testing.T) {
			requestPath := strings.ReplaceAll(action.path, "{id}", "123")
			req := httptest.NewRequest(http.MethodPost, requestPath, nil)
			_, pattern := mux.Handler(req)
			wantPattern := http.MethodPost + " " + action.path
			if pattern != wantPattern {
				t.Fatalf("POST %s resolved to pattern %q, want %q", requestPath, pattern, wantPattern)
			}

			getReq := httptest.NewRequest(http.MethodGet, requestPath, nil)
			handler, _ := mux.Handler(getReq)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, getReq)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Fatalf("GET %s status = %d, want %d", requestPath, rec.Code, http.StatusMethodNotAllowed)
			}
			if allow := rec.Header().Get("Allow"); allow != http.MethodPost {
				t.Fatalf("GET %s Allow = %q, want %q", requestPath, allow, http.MethodPost)
			}

			routes := routesByPath[action.path]
			if len(routes) == 0 {
				t.Fatalf("route %s was not registered in the API registry", action.path)
			}
			for _, route := range routes {
				if methods := strings.Join(route.Methods, ","); methods != http.MethodPost {
					t.Fatalf("API registry methods for %s = %q, want %q", action.path, methods, http.MethodPost)
				}
			}
		})
	}
}

func TestInformationSeedPathActionRoutesRejectInvalidID(t *testing.T) {
	mux := setupInformationSeedRouteTestMux(t, true)
	for _, action := range []string{"rerun", "disable", "enable"} {
		t.Run(action, func(t *testing.T) {
			requestPath := "/v1/information_seed/not-a-number/" + action
			req := httptest.NewRequest(http.MethodPost, requestPath, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("POST %s status = %d, want %d: %s", requestPath, rec.Code, http.StatusBadRequest, rec.Body.String())
			}
			var response cmn.StdAPIError
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode invalid-id response: %v", err)
			}
			if response.ErrCode != http.StatusBadRequest {
				t.Fatalf("invalid-id response error code = %d, want %d", response.ErrCode, http.StatusBadRequest)
			}
		})
	}
}

func TestInformationSeedPathActionRoutesAreAbsentWithoutConsole(t *testing.T) {
	mux := setupInformationSeedRouteTestMux(t, false)
	for _, action := range []string{"rerun", "disable", "enable"} {
		t.Run(action, func(t *testing.T) {
			requestPath := "/v1/information_seed/123/" + action
			req := httptest.NewRequest(http.MethodPost, requestPath, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			if rec.Code != http.StatusNotFound {
				t.Fatalf("POST %s without console status = %d, want %d: %s", requestPath, rec.Code, http.StatusNotFound, rec.Body.String())
			}
			if _, pattern := mux.Handler(req); pattern != "" {
				t.Fatalf("console-disabled route %s resolved to pattern %q", requestPath, pattern)
			}
		})
	}
}

func setupInformationSeedRouteTestMux(t *testing.T, consoleEnabled bool) *http.ServeMux {
	t.Helper()
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	mux := http.NewServeMux()
	http.DefaultServeMux = mux
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = false
	config.API.EnableConsole = consoleEnabled
	config.API.EnableAPIDocs = false
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})
	initAPIv1()
	return mux
}

func TestSearchFunctionOpenAPIQueryParametersMatchDatabaseFunctions(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = false
	config.API.EnableConsole = false
	config.API.EnableAPIDocs = true
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()
	spec := cmn.BuildOpenAPISpec(cmn.GetAPIRoutes(), cmn.OpenAPIOptions{Title: "test", Version: "v1"})

	expected := map[string][]string{
		"/v1/search/correlated_sources":       {"domain", "limit", "offset"},
		"/v1/search/pages":                    {"q", "lang", "limit", "offset"},
		"/v1/search/webobjects_by_source":     {"source_id", "limit", "offset"},
		"/v1/search/webobjects_by_source_uid": {"source_uid", "limit", "offset"},
		"/v1/search/source_status_by_uid":     {"source_uid"},
		"/v1/search/source_uid_by_name":       {"source_name"},
		"/v1/search/source_uid_by_url":        {"source_url"},
		"/v1/search/scraped_data":             {"q", "limit", "offset"},
		"/v1/search/scraped_data_field":       {"field_name", "field_value", "limit", "offset"},
		"/v1/search/artifacts":                {"q", "limit", "offset"},
		"/v1/search/artifacts_field":          {"field_name", "field_value", "limit", "offset"},
		"/v1/search/artifacts_fields":         {"filters", "limit", "offset"},
		"/v1/search/artifacts_attribute":      {"field_name", "field_value", "limit", "offset"},
		"/v1/search/objects_attribute":        {"field_name", "field_value", "limit", "offset"},
		"/v1/search/objects_attributes":       {"filters", "limit", "offset"},
	}
	for path, want := range expected {
		operation, ok := spec.Paths[path]["get"]
		if !ok {
			t.Fatalf("OpenAPI specification is missing GET %s", path)
		}
		got := make([]string, 0, len(operation.Parameters))
		for _, param := range operation.Parameters {
			got = append(got, param.Name)
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("GET %s parameters = %v, want %v", path, got, want)
		}
	}
}

func TestSourceWebObjectRoutesOpenAPIExposePageURL(t *testing.T) {
	oldMux := http.DefaultServeMux
	oldLimiter := limiter
	oldConfig := config
	http.DefaultServeMux = http.NewServeMux()
	limiter = rate.NewLimiter(rate.Inf, 0)
	config = cfg.Config{}
	config.API.DisableDefault = false
	config.API.EnableConsole = false
	config.API.EnableAPIDocs = true
	config.API.Plugins.Enabled = false
	t.Cleanup(func() {
		http.DefaultServeMux = oldMux
		limiter = oldLimiter
		config = oldConfig
	})

	initAPIv1()
	spec := cmn.BuildOpenAPISpec(cmn.GetAPIRoutes(), cmn.OpenAPIOptions{Title: "test", Version: "v1"})
	for _, path := range []string{"/v1/search/webobjects_by_source", "/v1/search/webobjects_by_source_uid"} {
		operation, ok := spec.Paths[path]["get"]
		if !ok {
			t.Fatalf("OpenAPI specification is missing GET %s", path)
		}
		schema := operation.Responses["200"].Content["application/json"].Schema
		if schema == nil {
			t.Fatalf("OpenAPI response schema is missing for GET %s", path)
		}
		encoded, err := json.Marshal(schema)
		if err != nil {
			t.Fatalf("marshal OpenAPI response schema for %s: %v", path, err)
		}
		for _, field := range []string{`"page_url"`, `"has_more"`, `"next_offset"`} {
			if !strings.Contains(string(encoded), field) {
				t.Fatalf("OpenAPI response schema for %s is missing %s: %s", path, field, encoded)
			}
		}
	}
}
