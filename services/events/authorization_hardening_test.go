package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func isolateEventsTestRateLimiters(t *testing.T) {
	t.Helper()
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
}

func eventsTestIdentity(subject, username string, roles ...string) auth.Identity {
	return auth.Identity{
		Subject:  subject,
		Username: username,
		Issuer:   "crowler",
		Roles:    roles,
		Scopes:   []string{"events:*"},
	}
}

func eventsAuthorizedRequest(method, path, body, contentType string, identity auth.Identity) *http.Request {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req.WithContext(auth.ContextWithIdentity(context.Background(), identity))
}

func insertReservedTestEvent(t *testing.T, id, eventType, timestamp string) {
	t.Helper()
	if _, err := dbHandler.Exec(`INSERT INTO Events(created_at,last_updated_at,source_id,event_sha256,event_type,event_severity,event_timestamp,details)
		VALUES(?,?,?,?,?,?,?,?)`, timestamp, timestamp, 9, id, eventType, "info", timestamp, `{}`); err != nil {
		t.Fatalf("insert reserved event: %v", err)
	}
}

func eventRowState(t *testing.T, id string) (string, bool) {
	t.Helper()
	var eventType string
	err := dbHandler.QueryRow(`SELECT event_type FROM Events WHERE event_sha256 = ?`, id).Scan(&eventType)
	if err != nil {
		return "", false
	}
	return eventType, true
}

func eventRowCount(t *testing.T) int {
	t.Helper()
	var count int
	if err := dbHandler.QueryRow(`SELECT COUNT(*) FROM Events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func updateEventBody(eventID, eventType string) string {
	return fmt.Sprintf(`{"event_id":%q,"event_type":%q,"event_severity":"info","event_timestamp":"2026-01-01T12:00:00Z","details":{}}`, eventID, eventType)
}

func TestEventsReservedEventUpdateAndDeleteAuthorization(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	setupEventsSQLiteDB(t)
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-reserved-test-secret-32-bytes", TokenTTL: 60,
		}
	})
	reservedID := strings.Repeat("a", 64)
	heartbeatID := strings.Repeat("b", 64)
	insertReservedTestEvent(t, reservedID, "system_event", "2026-01-01T12:00:00Z")
	insertReservedTestEvent(t, heartbeatID, "crowler_heartbeat_1", "2026-01-01T13:00:00Z")
	ordinaryID := fmt.Sprintf("%064d", 2)
	ordinaryDeleteID := fmt.Sprintf("%064d", 3)

	operator := eventsTestIdentity("1", "operator", "user")
	admin := eventsTestIdentity("2", "admin", "admin")

	// Non-admin cannot modify an existing reserved event even by submitting an
	// ordinary replacement type.
	rec := httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateEventBody(reservedID, "ordinary_event"), "application/json", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin reserved update status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if eventType, ok := eventRowState(t, reservedID); !ok || eventType != "system_event" {
		t.Fatalf("reserved event changed after denied update: %q exists=%v", eventType, ok)
	}

	// Non-admin also cannot promote an ordinary event into a reserved type.
	rec = httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateEventBody(ordinaryID, "system_event"), "application/json", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin promotion status = %d, want 403", rec.Code)
	}
	if eventType, ok := eventRowState(t, ordinaryID); !ok || eventType != "ordinary_event" {
		t.Fatalf("ordinary event changed after denied promotion: %q exists=%v", eventType, ok)
	}

	// Ordinary mutation remains allowed for the events:* operator.
	rec = httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateEventBody(ordinaryID, "ordinary_event_updated"), "application/json", operator))
	if rec.Code != http.StatusOK {
		t.Fatalf("ordinary update status = %d: %s", rec.Code, rec.Body.String())
	}
	if eventType, _ := eventRowState(t, ordinaryID); eventType != "ordinary_event_updated" {
		t.Fatalf("ordinary event type = %q", eventType)
	}

	// Administrators may update reserved events and promote ordinary events.
	rec = httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateEventBody(reservedID, "db_maintenance"), "application/json", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin reserved update status = %d: %s", rec.Code, rec.Body.String())
	}
	if eventType, _ := eventRowState(t, reservedID); eventType != "db_maintenance" {
		t.Fatalf("admin reserved update type = %q", eventType)
	}
	rec = httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateEventBody(ordinaryID, "system_event"), "application/json", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin promotion status = %d: %s", rec.Code, rec.Body.String())
	}

	// Non-admin cannot delete an existing reserved event.
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove", fmt.Sprintf(`{"event_id":%q}`, heartbeatID), "application/json", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin reserved remove status = %d, want 403", rec.Code)
	}
	if _, ok := eventRowState(t, heartbeatID); !ok {
		t.Fatal("reserved heartbeat event was deleted by non-admin")
	}
	// Admin can delete reserved; operator can delete ordinary.
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove", fmt.Sprintf(`{"event_id":%q}`, heartbeatID), "application/json", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin reserved remove status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove", fmt.Sprintf(`{"event_id":%q}`, ordinaryDeleteID), "application/json", operator))
	if rec.Code != http.StatusOK {
		t.Fatalf("operator ordinary remove status = %d: %s", rec.Code, rec.Body.String())
	}

	// With authentication disabled reserved mutations stay closed.
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	rec = httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateEventBody(reservedID, "ordinary_event"), "application/json", admin))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("auth-disabled reserved update status = %d, want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove", fmt.Sprintf(`{"event_id":%q}`, reservedID), "application/json", admin))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("auth-disabled reserved remove status = %d, want 403", rec.Code)
	}
	if _, ok := eventRowState(t, reservedID); !ok {
		t.Fatal("auth-disabled reserved event was deleted")
	}
}

func TestEventsReservedEventBulkRemovalAuthorization(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	setupEventsSQLiteDB(t)
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-bulk-reserved-test-secret", TokenTTL: 60,
		}
	})
	reservedID := strings.Repeat("c", 64)
	insertReservedTestEvent(t, reservedID, "new_plugin", "2026-01-01T12:00:00Z")
	operator := eventsTestIdentity("1", "operator", "user")
	admin := eventsTestIdentity("2", "admin", "admin")

	form := "timestamp=2026-01-04T00%3A00%3A00Z"
	rec := httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before", form, "application/x-www-form-urlencoded", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin bulk reserved removal status = %d, want 403", rec.Code)
	}
	if count := eventRowCount(t); count != 4 {
		t.Fatalf("denied bulk removal was not atomic; remaining rows = %d, want 4", count)
	}

	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before", form, "application/x-www-form-urlencoded", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin bulk removal status = %d: %s", rec.Code, rec.Body.String())
	}
	if count := eventRowCount(t); count != 0 {
		t.Fatalf("admin bulk removal remaining rows = %d", count)
	}

	// Auth-disabled bulk removal also refuses when reserved events would be
	// affected, but still removes ordinary events when none are reserved.
	setupEventsSQLiteDB(t)
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	insertReservedTestEvent(t, strings.Repeat("d", 64), "system_event", "2026-01-01T12:00:00Z")
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before", form, "application/x-www-form-urlencoded", admin))
	if rec.Code != http.StatusForbidden || eventRowCount(t) != 4 {
		t.Fatalf("auth-disabled bulk reserved status=%d rows=%d", rec.Code, eventRowCount(t))
	}
	if _, err := dbHandler.Exec(`DELETE FROM Events WHERE event_type = 'system_event'`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before", form, "application/x-www-form-urlencoded", admin))
	if rec.Code != http.StatusOK || eventRowCount(t) != 0 {
		t.Fatalf("auth-disabled ordinary bulk removal status=%d rows=%d", rec.Code, eventRowCount(t))
	}
}

func TestEventsOversizedBodiesIncludingTrailingContentReturn413(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	valid := `{"event_type":"ordinary_event"}`
	oversizedTrailing := valid + strings.Repeat(" ", maxEventAPIBodyBytes+32)
	oversizedGarbage := valid + " garbage" + strings.Repeat("x", maxEventAPIBodyBytes+32)
	oversizedFirst := `{"event_type":"` + strings.Repeat("x", maxEventAPIBodyBytes+16) + `"}`

	for name, body := range map[string]string{
		"oversized object":              oversizedFirst,
		"oversized trailing whitespace": oversizedTrailing,
		"oversized trailing garbage":    oversizedGarbage,
	} {
		t.Run(name, func(t *testing.T) {
			var dst map[string]interface{}
			err := decodeEventJSONBody(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), &dst)
			if err != errEventBodyTooLarge {
				t.Fatalf("error = %v, want errEventBodyTooLarge", err)
			}
			if status := eventBodyErrorStatus(err); status != http.StatusRequestEntityTooLarge {
				t.Fatalf("status = %d, want 413", status)
			}
		})
	}
	// Small trailing content remains a 400-style validation error.
	var dst map[string]interface{}
	if err := decodeEventJSONBody(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", strings.NewReader(valid+" trailing")), &dst); err == nil || err == errEventBodyTooLarge {
		t.Fatalf("small trailing content error = %v, want validation error", err)
	}

	// Handler-level checks preserve 413 for create and update.
	rec := httptest.NewRecorder()
	createEventHandler(rec, httptest.NewRequest(http.MethodPost, "/v1/event/create", strings.NewReader(oversizedTrailing)))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("create oversized trailing status = %d, want 413: %s", rec.Code, rec.Body.String())
	}
	updateRec := httptest.NewRecorder()
	updateReq := httptest.NewRequest(http.MethodPost, "/v1/event/update?event_id=probe", strings.NewReader(oversizedTrailing))
	updateReq.Header.Set("Content-Type", "application/json")
	updateEventHandler(updateRec, updateReq)
	if updateRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("update oversized trailing status = %d, want 413: %s", updateRec.Code, updateRec.Body.String())
	}
	removeRec := httptest.NewRecorder()
	removeReq := httptest.NewRequest(http.MethodPost, "/v1/event/remove?event_id=probe", strings.NewReader(oversizedTrailing))
	removeReq.Header.Set("Content-Type", "application/json")
	removeEventHandler(removeRec, removeReq)
	if removeRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("remove oversized trailing status = %d, want 413: %s", removeRec.Code, removeRec.Body.String())
	}
	beforeRec := httptest.NewRecorder()
	beforeReq := httptest.NewRequest(http.MethodPost, "/v1/event/remove_before?timestamp=2026-01-04T00%3A00%3A00Z", strings.NewReader(oversizedTrailing))
	beforeReq.Header.Set("Content-Type", "application/json")
	removeEventsBeforeHandler(beforeRec, beforeReq)
	if beforeRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("remove_before oversized trailing status = %d, want 413: %s", beforeRec.Code, beforeRec.Body.String())
	}
}

func TestEventsHealthAndReadinessRejectDescendants(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	health := withRoute(http.HandlerFunc(healthCheckHandler), []string{http.MethodGet})
	ready := withRoute(http.HandlerFunc(readyCheckHandler), []string{http.MethodGet})
	mux := http.NewServeMux()
	mux.Handle("/v1/health", health)
	mux.Handle("/v1/health/", health)
	mux.Handle("/v1/ready", ready)
	mux.Handle("/v1/ready/", ready)

	for _, path := range []string{"/v1/health", "/v1/health/", "/v1/ready", "/v1/ready/"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200: %s", path, rec.Code, rec.Body.String())
		}
	}
	for _, path := range []string{"/v1/health/child", "/v1/health/a/b", "/v1/ready/child", "/v1/ready/a/b"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404: %s", path, rec.Code, rec.Body.String())
		}
	}
}
