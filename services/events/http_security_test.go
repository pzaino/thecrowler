package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"

	_ "github.com/mattn/go-sqlite3"
)

func withEventsConfig(t *testing.T, mutate func(*cfg.Config)) {
	t.Helper()
	configMutex.Lock()
	old := config
	config = old
	if mutate != nil {
		mutate(&config)
	}
	configMutex.Unlock()
	t.Cleanup(func() {
		configMutex.Lock()
		config = old
		configMutex.Unlock()
	})
}

func TestEventsRouteSensitivePathsReturn404BeforeAuthAndRate(t *testing.T) {
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-sensitive-test-secret-32-bytes", TokenTTL: 60,
		}
	})
	paths := []string{
		"/.env", "/v1/.env", "/v1/api/.env", "/v1/event/.env",
		"/v1/event/%2eenv", "/v1/%252eenv", "/v1/event/..%2f.env",
	}
	methods := []string{http.MethodGet, http.MethodPost, http.MethodDelete, http.MethodOptions}
	for _, path := range paths {
		for _, method := range methods {
			called := false
			h := withRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}), []string{http.MethodGet, http.MethodPost, http.MethodDelete})
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("%s %s status = %d, want 404", method, path, rec.Code)
			}
			if called {
				t.Fatalf("%s %s reached handler", method, path)
			}
		}
	}
	// Auth middleware is still active on ordinary paths.
	called := false
	h := withRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}), []string{http.MethodGet})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/event/list", nil))
	if rec.Code != http.StatusUnauthorized || called {
		t.Fatalf("ordinary protected path status=%d called=%v, want 401/false", rec.Code, called)
	}
}

func TestEventsRouteMethodGuardsAndAllowHeader(t *testing.T) {
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{} })
	h := withRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), []string{http.MethodGet, http.MethodPost})
	for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/v1/event/remove", nil))
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s status = %d, want 405", method, rec.Code)
		}
		if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) || !strings.Contains(allow, http.MethodPost) {
			t.Fatalf("Allow header = %q", allow)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(method, "/v1/event/remove", nil))
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s allowed method status = %d, want 204", method, rec.Code)
		}
	}

	// CORS preflight is answered before method/auth/rate middleware.
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-cors-test-secret-32-bytes", TokenTTL: 60,
		}
		c.Events.CORS = cfg.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://console.example"}}
	})
	preflight := httptest.NewRequest(http.MethodOptions, "/v1/event/remove", nil)
	preflight.Header.Set("Origin", "https://console.example")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, preflight)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("CORS preflight status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://console.example" {
		t.Fatalf("CORS preflight origin header = %q", got)
	}
}

func TestEventsReservedControlPlaneAuthorization(t *testing.T) {
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-control-test-secret-32-bytes", TokenTTL: 60,
		}
	})
	reservedTypes := []string{"system_event", "crowler_heartbeat", "crowler_heartbeat_response", "new_agent", "new_plugin", "new_ruleset", "db_maintenance", "update_debug_level"}
	reservedActions := []string{"db_maintenance", "update_debug_level"}
	userReq := httptest.NewRequest(http.MethodPost, "/v1/event/create", nil)
	userReq = userReq.WithContext(auth.ContextWithIdentity(context.Background(), auth.Identity{Subject: "1", Roles: []string{"user"}}))
	adminReq := httptest.NewRequest(http.MethodPost, "/v1/event/create", nil)
	adminReq = adminReq.WithContext(auth.ContextWithIdentity(context.Background(), auth.Identity{Subject: "2", Roles: []string{"admin"}}))
	noAuthReq := httptest.NewRequest(http.MethodPost, "/v1/event/create", nil)
	for _, eventType := range reservedTypes {
		if authorizeEventControlWrite(userReq, eventType, "") {
			t.Fatalf("non-admin wrote reserved type %q", eventType)
		}
		if !authorizeEventControlWrite(adminReq, eventType, "") {
			t.Fatalf("admin was denied reserved type %q", eventType)
		}
		if authorizeEventControlWrite(noAuthReq, eventType, "") {
			t.Fatalf("unauthenticated caller wrote reserved type %q", eventType)
		}
	}
	for _, action := range reservedActions {
		if authorizeEventControlWrite(userReq, "ordinary_event", action) {
			t.Fatalf("non-admin wrote reserved action %q", action)
		}
		if !authorizeEventControlWrite(adminReq, "ordinary_event", action) {
			t.Fatalf("admin denied reserved action %q", action)
		}
	}
	if !authorizeEventControlWrite(userReq, "ordinary_event", "") {
		t.Fatal("ordinary event rejected")
	}

	// With auth deliberately disabled, reserved control writes remain closed.
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	if authorizeEventControlWrite(adminReq, "system_event", "") {
		t.Fatal("reserved control write allowed while auth disabled")
	}
	if !authorizeEventControlWrite(adminReq, "ordinary_event", "") {
		t.Fatal("ordinary event rejected while auth disabled")
	}
}

func TestEventsScopeAuthorization(t *testing.T) {
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-scope-test-secret-32-bytes", TokenTTL: 60,
		}
	})
	makeHandler := func(scopes ...string) http.Handler {
		next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
		return requireEventScopes(next, scopes...)
	}
	reqWithScopes := func(scopes ...string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		return req.WithContext(auth.ContextWithIdentity(context.Background(), auth.Identity{Subject: "1", Scopes: scopes}))
	}
	cases := []struct {
		name   string
		scopes []string
		need   string
		want   int
	}{
		{"wildcard allows events", []string{"events:*"}, "events:*", http.StatusNoContent},
		{"wildcard allows agent run", []string{"events:*"}, "events:*", http.StatusNoContent},
		{"agent scope allows agent run", []string{"events:agent:run"}, "events:agent:run", http.StatusNoContent},
		{"unrelated scope denied", []string{"api:read"}, "events:*", http.StatusForbidden},
		{"missing identity denied", nil, "events:*", http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			if tc.scopes == nil {
				makeHandler(tc.need).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
			} else {
				makeHandler(tc.need).ServeHTTP(rec, reqWithScopes(tc.scopes...))
			}
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
		})
	}
	// Auth-disabled deployments preserve current behavior.
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	rec := httptest.NewRecorder()
	makeHandler("events:*").ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("auth-disabled scope status = %d", rec.Code)
	}
}

func TestEventsPaginationAndBodyLimits(t *testing.T) {
	valid := []struct {
		raw        string
		wantLimit  int
		wantOffset int
	}{
		{"", 100, 0},
		{"?limit=25", 25, 0},
		{"?limit=5000&offset=7", 1000, 7},
		{"?offset=0", 100, 0},
	}
	for _, tc := range valid {
		limit, offset, err := parseEventListPagination(httptest.NewRequest(http.MethodGet, "/v1/event/list"+tc.raw, nil))
		if err != nil || limit != tc.wantLimit || offset != tc.wantOffset {
			t.Fatalf("%q => (%d,%d,%v), want (%d,%d)", tc.raw, limit, offset, err, tc.wantLimit, tc.wantOffset)
		}
	}
	for _, raw := range []string{"?limit=0", "?limit=-1", "?limit=abc", "?offset=-1", "?offset=abc"} {
		if _, _, err := parseEventListPagination(httptest.NewRequest(http.MethodGet, "/v1/event/list"+raw, nil)); err == nil {
			t.Fatalf("%q accepted", raw)
		}
	}

	var body map[string]interface{}
	big := `{"event_type":"` + strings.Repeat("x", maxEventAPIBodyBytes+10) + `"}`
	if err := decodeEventJSONBody(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big)), &body); err != errEventBodyTooLarge {
		t.Fatalf("oversize body error = %v, want errEventBodyTooLarge", err)
	}
	if err := decodeEventJSONBody(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"event_type":"ok"} trailing`)), &body); err == nil {
		t.Fatal("trailing body accepted")
	}
}

func TestEventsRateLimiterRetentionIsBounded(t *testing.T) {
	limitersMutex.Lock()
	oldLimiters, oldSeen, oldRL, oldBL := clientLimiters, clientLimiterSeen, lmtRL, lmtBL
	clientLimiters = make(map[string]*rate.Limiter)
	clientLimiterSeen = make(map[string]time.Time)
	lmtRL, lmtBL = 1000, 1000
	limitersMutex.Unlock()
	t.Cleanup(func() {
		limitersMutex.Lock()
		clientLimiters, clientLimiterSeen, lmtRL, lmtBL = oldLimiters, oldSeen, oldRL, oldBL
		limitersMutex.Unlock()
	})
	for i := 0; i < maxTrackedClientLimiters+200; i++ {
		_ = getLimiter(fmt.Sprintf("10.0.%d.%d", i/256, i%256))
	}
	limitersMutex.Lock()
	count := len(clientLimiters)
	seenCount := len(clientLimiterSeen)
	pruneClientLimitersLocked(time.Now().Add(2 * clientLimiterIdleTTL))
	afterPrune := len(clientLimiters)
	limitersMutex.Unlock()
	if count > maxTrackedClientLimiters || seenCount > maxTrackedClientLimiters {
		t.Fatalf("limiter map grew past bound: %d / %d", count, seenCount)
	}
	if afterPrune != 0 {
		t.Fatalf("idle limiter prune left %d entries", afterPrune)
	}
}

func TestEventsErrorResponseRedactsInternalDetails(t *testing.T) {
	rec := httptest.NewRecorder()
	secret := "postgres://user:super-secret@db/internal"
	handleErrorAndRespond(rec, fmt.Errorf("query failed: %s", secret), nil, "Failed to query", http.StatusInternalServerError, http.StatusOK)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "super-secret") || strings.Contains(rec.Body.String(), "postgres://") {
		t.Fatalf("error response leaked internal detail: %s", rec.Body.String())
	}
	var payload map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("response is not JSON: %v", err)
	}
}

func setupEventsSQLiteDB(t *testing.T) {
	t.Helper()
	oldDB := dbHandler
	path := filepath.Join(t.TempDir(), "events-http-test.db")
	configDB := cfg.Config{Database: cfg.Database{Type: cdb.DBSQLiteStr, DBName: path, TransactionTimeout: 30}}
	handler, err := cdb.NewHandler(configDB)
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}
	if err := handler.Connect(configDB); err != nil {
		t.Fatalf("connect: %v", err)
	}
	dbHandler = handler
	t.Cleanup(func() {
		dbHandler = oldDB
		_ = handler.Close()
	})
	for _, statement := range []string{
		`CREATE TABLE Events (
			created_at TEXT, last_updated_at TEXT, source_id INTEGER,
			event_sha256 TEXT PRIMARY KEY, event_type TEXT, event_severity TEXT,
			event_timestamp TEXT, details TEXT)`,
	} {
		if _, err := handler.Exec(statement); err != nil {
			t.Fatalf("schema: %v", err)
		}
	}
	for i, ts := range []string{"2026-01-01T00:00:00Z", "2026-01-02T00:00:00Z", "2026-01-03T00:00:00Z"} {
		if _, err := handler.Exec(`INSERT INTO Events(created_at,last_updated_at,source_id,event_sha256,event_type,event_severity,event_timestamp,details) VALUES(?,?,?,?,?,?,?,?)`,
			ts, ts, i+1, fmt.Sprintf("%064d", i+1), "ordinary_event", "info", ts, `{"i":`+fmt.Sprint(i+1)+`}`); err != nil {
			t.Fatalf("insert event: %v", err)
		}
	}
}

func TestEventsListPaginationAndRemoveMutations(t *testing.T) {
	setupEventsSQLiteDB(t)
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{} })

	rec := httptest.NewRecorder()
	listEventsHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/event/list?limit=2&offset=1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", rec.Code, rec.Body.String())
	}
	var listed []cdb.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list: %v: %s", err, rec.Body.String())
	}
	if len(listed) != 2 {
		t.Fatalf("list len = %d, want 2", len(listed))
	}
	if listed[0].ID != fmt.Sprintf("%064d", 2) || listed[1].ID != fmt.Sprintf("%064d", 1) {
		t.Fatalf("list order/pagination = %+v", listed)
	}

	// GET mutation is deprecated but still works and sets headers.
	rec = httptest.NewRecorder()
	removeEventHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/event/remove?event_id="+fmt.Sprintf("%064d", 1), nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Deprecation") != "true" || rec.Header().Get("Warning") == "" {
		t.Fatalf("remove GET status=%d headers=%v body=%s", rec.Code, rec.Header(), rec.Body.String())
	}
	// POST JSON body mutation works and does not carry deprecated headers.
	rec = httptest.NewRecorder()
	postReq := httptest.NewRequest(http.MethodPost, "/v1/event/remove", strings.NewReader(`{"event_id":"`+fmt.Sprintf("%064d", 2)+`"}`))
	postReq.Header.Set("Content-Type", "application/json")
	removeEventHandler(rec, postReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Deprecation") != "" {
		t.Fatal("POST remove carried Deprecation header")
	}
	// Missing event returns 404.
	rec = httptest.NewRecorder()
	removeEventHandler(rec, httptest.NewRequest(http.MethodPost, "/v1/event/remove?event_id=missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing remove status = %d, want 404", rec.Code)
	}

	// remove_before POST accepts form-encoded timestamp.
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/event/remove_before", strings.NewReader("timestamp=2026-01-04T00%3A00%3A00Z"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	removeEventsBeforeHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove_before POST status=%d body=%s", rec.Code, rec.Body.String())
	}
	var remaining int
	if err := dbHandler.QueryRow(`SELECT COUNT(*) FROM Events`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("remaining events = %d, want 0", remaining)
	}
}

func TestDynamicLoopbackEventsHTTPAssessment(t *testing.T) {
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{Enabled: false}
		c.Events.CORS = cfg.CORSConfig{Enabled: true, AllowedOrigins: []string{"https://console.example"}}
	})
	handler := withRoute(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), []string{http.MethodGet, http.MethodPost})
	server := httptest.NewServer(handler)
	defer server.Close()
	client := &http.Client{Timeout: 5 * time.Second}

	for _, path := range []string{"/.env", "/v1/.env", "/v1/api/.env", "/v1/event/.env", "/v1/event/%2eenv"} {
		resp, err := client.Get(server.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("dynamic event sensitive path %s status = %d, want 404", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest(http.MethodDelete, server.URL+"/v1/event/remove", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed || !strings.Contains(resp.Header.Get("Allow"), http.MethodGet) {
		t.Fatalf("dynamic event method status=%d allow=%q", resp.StatusCode, resp.Header.Get("Allow"))
	}
	preflight, _ := http.NewRequest(http.MethodOptions, server.URL+"/v1/event/remove", nil)
	preflight.Header.Set("Origin", "https://console.example")
	resp, err = client.Do(preflight)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("dynamic event preflight status = %d, want 204", resp.StatusCode)
	}
}
