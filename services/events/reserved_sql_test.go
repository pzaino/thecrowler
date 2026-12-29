package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestReservedEventTypeSQLPredicateMatchesGoPolicy(t *testing.T) {
	handler := setupEventsFullSQLiteDB(t)
	eventTypes := []string{
		"system_event",
		" SYSTEM_EVENT ",
		"crowler_heartbeat",
		" Crowler_Heartbeat_1 ",
		"CROWLER_HEARTBEAT_RESPONSE",
		"crowler_heartbeatX",
		"crowler_system_info",
		"new_agent",
		"New_Plugin",
		"new_ruleset",
		"db_maintenance",
		"Update_Debug_Level",
		"crowlerXheartbeat",
		"crowler-heartbeat",
		"crowler heartbeat",
		"crowler__heartbeat",
		"crowler_heartbea",
		"xcrowler_heartbeat",
		"system_event_extra",
		"crowler_system_info_extra",
		"new_agent_extra",
		"ordinary_event",
		"crowler",
	}
	for index, eventType := range eventTypes {
		id := fmt.Sprintf("%064d", index+1)
		if _, err := handler.Exec(`INSERT INTO Events(created_at, last_updated_at, source_id, event_sha256,
			event_type, event_severity, event_timestamp, details)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			"2026-01-01T00:00:00Z", "2026-01-01T00:00:00Z", 1, id, eventType, "info", "2026-01-01T00:00:00Z", `{}`); err != nil {
			t.Fatalf("insert %q: %v", eventType, err)
		}
	}

	rows, err := handler.ExecuteQuery(`SELECT event_type FROM Events WHERE ` + reservedEventTypeSQLPredicate)
	if err != nil {
		t.Fatalf("query reserved predicate: %v", err)
	}
	defer rows.Close()
	actual := map[string]bool{}
	for rows.Next() {
		var eventType string
		if err := rows.Scan(&eventType); err != nil {
			t.Fatal(err)
		}
		actual[eventType] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	expected := map[string]bool{}
	for _, eventType := range eventTypes {
		if isReservedEventType(eventType) {
			expected[eventType] = true
		}
	}
	for eventType := range expected {
		if !actual[eventType] {
			t.Errorf("SQL predicate missed reserved type %q", eventType)
		}
	}
	for eventType := range actual {
		if !expected[eventType] {
			t.Errorf("SQL predicate falsely classified %q as reserved", eventType)
		}
	}
	if actual["crowlerXheartbeat"] {
		t.Fatal("SQL predicate treated underscores as LIKE wildcards")
	}
}

func TestEventsReservedBulkRemovalUsesLiteralPrefixSemantics(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	setupEventsSQLiteDB(t)
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-literal-prefix-test-secret", TokenTTL: 60,
		}
	})
	if _, err := dbHandler.Exec(`DELETE FROM Events`); err != nil {
		t.Fatal(err)
	}
	operator := eventsTestIdentity("1", "operator", "user")
	admin := eventsTestIdentity("2", "admin", "admin")

	insert := func(id, eventType, timestamp string) {
		t.Helper()
		if _, err := dbHandler.Exec(`INSERT INTO Events(created_at, last_updated_at, source_id, event_sha256,
			event_type, event_severity, event_timestamp, details)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			timestamp, timestamp, 9, id, eventType, "info", timestamp, `{}`); err != nil {
			t.Fatalf("insert %q: %v", eventType, err)
		}
	}
	lookalikeID := fmt.Sprintf("%064d", 101)
	dashLookalikeID := fmt.Sprintf("%064d", 102)
	extraOrdinaryID := fmt.Sprintf("%064d", 103)
	reservedCaseID := fmt.Sprintf("%064d", 104)
	reservedHeartbeatID := fmt.Sprintf("%064d", 105)
	insert(lookalikeID, "crowlerXheartbeat", "2026-01-01T00:00:00Z")
	insert(dashLookalikeID, "crowler-heartbeat", "2026-01-01T01:00:00Z")
	insert(extraOrdinaryID, "crowler_system_info_extra", "2026-01-01T02:00:00Z")
	insert(reservedCaseID, " Crowler_Heartbeat_extra ", "2026-01-01T03:00:00Z")
	insert(reservedHeartbeatID, "CROWLER_HEARTBEAT_1", "2026-01-01T04:00:00Z")

	// Individual removal uses the Go predicate: the LIKE-wildcard lookalike is
	// an ordinary event and can be removed by an operator, while the case/trim
	// reserved type cannot.
	rec := httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove",
		fmt.Sprintf(`{"event_id":%q}`, lookalikeID), "application/json", operator))
	if rec.Code != http.StatusOK {
		t.Fatalf("operator remove lookalike status = %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove",
		fmt.Sprintf(`{"event_id":%q}`, reservedCaseID), "application/json", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator remove reserved case/trim status = %d, want 403", rec.Code)
	}

	form := "timestamp=2026-01-02T00%3A00%3A00Z"
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before",
		form, "application/x-www-form-urlencoded", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator bulk removal with reserved rows status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if count := eventRowCount(t); count != 4 {
		t.Fatalf("denied bulk removal was not atomic; remaining rows = %d, want 4", count)
	}

	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before",
		form, "application/x-www-form-urlencoded", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin bulk removal status = %d: %s", rec.Code, rec.Body.String())
	}
	if count := eventRowCount(t); count != 0 {
		t.Fatalf("admin bulk removal remaining rows = %d", count)
	}

	// Ordinary events whose names contain reserved words that SQL LIKE would
	// have treated as wildcard matches remain removable by non-admins.
	ordinaryID := fmt.Sprintf("%064d", 201)
	insert(ordinaryID, "crowlerXheartbeat", "2026-01-01T00:00:00Z")
	insert(fmt.Sprintf("%064d", 202), "crowler_system_info_extra", "2026-01-01T00:00:00Z")
	insert(fmt.Sprintf("%064d", 203), "crowler-heartbeat", "2026-01-01T00:00:00Z")
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before",
		form, "application/x-www-form-urlencoded", operator))
	if rec.Code != http.StatusOK {
		t.Fatalf("operator bulk removal of ordinary lookalikes status = %d: %s", rec.Code, rec.Body.String())
	}
	if count := eventRowCount(t); count != 0 {
		t.Fatalf("ordinary lookalike rows remaining = %d", count)
	}
	if strings.Contains(reservedEventTypeSQLPredicate, "LIKE") {
		t.Fatal("reserved event SQL predicate must not use LIKE wildcard matching")
	}
}
