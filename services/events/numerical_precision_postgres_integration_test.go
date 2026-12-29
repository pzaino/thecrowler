//go:build integration

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

// isolatedEventsPostgresHandler routes every query made by the Events handlers
// through one PostgreSQL connection whose search_path points at a fresh
// per-test schema. This keeps destructive bulk-removal tests isolated from any
// other rows in the integration database.
type isolatedEventsPostgresHandler struct {
	cdb.Handler
	conn *sql.Conn
}

func (h *isolatedEventsPostgresHandler) BeginTx(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	return h.conn.BeginTx(ctx, opts)
}

func (h *isolatedEventsPostgresHandler) Exec(query string, args ...interface{}) (sql.Result, error) {
	return h.conn.ExecContext(context.Background(), query, args...)
}

func (h *isolatedEventsPostgresHandler) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	return h.conn.ExecContext(ctx, query, args...)
}

func (h *isolatedEventsPostgresHandler) QueryRow(query string, args ...interface{}) *sql.Row {
	return h.conn.QueryRowContext(context.Background(), query, args...)
}

func (h *isolatedEventsPostgresHandler) QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row {
	return h.conn.QueryRowContext(ctx, query, args...)
}

func (h *isolatedEventsPostgresHandler) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	return h.conn.QueryContext(ctx, query, args...)
}

func (h *isolatedEventsPostgresHandler) ExecuteQuery(query string, args ...interface{}) (*sql.Rows, error) {
	return h.conn.QueryContext(context.Background(), query, args...)
}

func openIsolatedEventsPostgres(t *testing.T) cdb.Handler {
	t.Helper()
	base := openEventRetentionPostgres(t)
	schema := fmt.Sprintf("events_test_%d", time.Now().UnixNano())
	if _, err := base.Exec(fmt.Sprintf(`CREATE SCHEMA %q`, schema)); err != nil {
		t.Fatalf("create isolated events schema: %v", err)
	}
	for _, table := range []string{"Events", "EventSchedules"} {
		if _, err := base.Exec(fmt.Sprintf(`CREATE TABLE %q.%s (LIKE public.%s INCLUDING ALL)`, schema, table, table)); err != nil {
			t.Fatalf("clone Events table %s: %v", table, err)
		}
	}
	connector, ok := base.(interface {
		Conn(context.Context) (*sql.Conn, error)
	})
	if !ok {
		t.Fatalf("PostgreSQL handler does not expose Conn: %T", base)
	}
	conn, err := connector.Conn(context.Background())
	if err != nil {
		t.Fatalf("acquire isolated events connection: %v", err)
	}
	if _, err := conn.ExecContext(context.Background(), fmt.Sprintf(`SET search_path TO %q, public`, schema)); err != nil {
		_ = conn.Close()
		t.Fatalf("set isolated search_path: %v", err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_, _ = base.Exec(fmt.Sprintf(`DROP SCHEMA IF EXISTS %q CASCADE`, schema))
	})
	return &isolatedEventsPostgresHandler{Handler: base, conn: conn}
}

func TestPostgresEventNumericalPrecisionPersistenceAndReadback(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	handler := openIsolatedEventsPostgres(t)
	oldDB := dbHandler
	dbHandler = handler
	t.Cleanup(func() { dbHandler = oldDB })
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	longFraction := "1." + strings.Repeat("0", 20000)
	longZeroFraction := "0." + strings.Repeat("0", 20000)
	canceling := "1" + strings.Repeat("0", 20000) + "e-20000"
	details := map[string]interface{}{
		"large":              json.Number("18119920003820392"),
		"negative":           json.Number("-18119920003820392"),
		"small":              json.Number("42"),
		"fraction":           json.Number("0.1"),
		"zero_huge":          json.Number("0e9999999999"),
		"zero_negative":      json.Number("0e-20000"),
		"long_fraction":      json.Number(longFraction),
		"long_zero_fraction": json.Number(longZeroFraction),
		"canceling":          json.Number(canceling),
		"nested":             map[string]interface{}{"id": json.Number("9007199254740993"), "list": []interface{}{json.Number("18119920003820392"), "1234", true, nil}},
		"explicit":           "00123",
	}
	event := cdb.Event{
		SourceID:  uint64(77),
		Type:      "pg_precision_event_" + suffix,
		Severity:  "info",
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		ExpiresAt: time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		Details:   details,
	}

	eventID, err := cdb.CreateEvent(context.Background(), &handler, event)
	if err != nil {
		t.Fatalf("CreateEvent error: %v", err)
	}
	var storedRaw string
	if err := handler.QueryRow(`SELECT details::text FROM Events WHERE event_sha256 = $1`, eventID).Scan(&storedRaw); err != nil {
		t.Fatalf("read created event details: %v", err)
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(storedRaw)
	if err != nil {
		t.Fatalf("decode stored event details: %v", err)
	}
	stored := decoded.(map[string]interface{})
	for key, want := range map[string]string{
		"large":              "18119920003820392",
		"negative":           "-18119920003820392",
		"zero_huge":          "0e9999999999",
		"zero_negative":      "0e-20000",
		"long_fraction":      longFraction,
		"long_zero_fraction": longZeroFraction,
		"canceling":          canceling,
		"explicit":           "00123",
	} {
		got, ok := stored[key].(string)
		if !ok || got != want {
			t.Fatalf("stored details[%q] = %T(len=%d), want exact string len=%d", key, stored[key], len(got), len(want))
		}
	}
	if number, ok := stored["small"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("stored small = %T(%v)", stored["small"], stored["small"])
	}
	if number, ok := stored["fraction"].(json.Number); !ok || number.String() != "0.1" {
		t.Fatalf("stored fraction = %T(%v)", stored["fraction"], stored["fraction"])
	}
	storedNested := stored["nested"].(map[string]interface{})
	if storedNested["id"] != "9007199254740993" {
		t.Fatalf("stored nested id = %#v", storedNested["id"])
	}
	nestedList := storedNested["list"].([]interface{})
	if nestedList[0] != "18119920003820392" || nestedList[1] != "1234" || nestedList[2] != true || nestedList[3] != nil {
		t.Fatalf("stored nested list = %#v", nestedList)
	}

	loaded, err := cdb.GetEventBySHA256(&handler, eventID)
	if err != nil {
		t.Fatalf("GetEventBySHA256 error: %v", err)
	}
	if loaded.Details["large"] != "18119920003820392" || loaded.Details["small"] != float64(42) ||
		loaded.Details["zero_huge"] != "0e9999999999" || loaded.Details["canceling"] != canceling {
		t.Fatalf("loaded event details = %#v", loaded.Details)
	}
	if loaded.Details["nested"].(map[string]interface{})["id"] != "9007199254740993" {
		t.Fatalf("loaded nested details = %#v", loaded.Details["nested"])
	}

	scheduledAt := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	scheduled, err := cdb.ScheduleEvent(&handler, event, scheduledAt, "")
	if err != nil {
		t.Fatalf("ScheduleEvent error: %v", err)
	}
	if scheduled.IsZero() {
		t.Fatal("ScheduleEvent returned zero time")
	}
	var schedulePayload string
	if err := handler.QueryRow(`SELECT details::text FROM EventSchedules WHERE details->>'event_type' = $1`, event.Type).Scan(&schedulePayload); err != nil {
		t.Fatalf("read scheduled event payload: %v", err)
	}
	var scheduledEvent cdb.Event
	if err := json.Unmarshal([]byte(schedulePayload), &scheduledEvent); err != nil {
		t.Fatalf("decode scheduled event payload: %v", err)
	}
	if scheduledEvent.Details["large"] != "18119920003820392" || scheduledEvent.Details["small"] != float64(42) ||
		scheduledEvent.Details["zero_huge"] != "0e9999999999" || scheduledEvent.Details["long_fraction"] != longFraction {
		t.Fatalf("scheduled event details = %#v", scheduledEvent.Details)
	}

	updatedType := "pg_precision_event_updated_" + suffix
	updateBody := fmt.Sprintf(`{
		"event_id":%q,
		"event_type":%q,
		"event_severity":"warning",
		"event_timestamp":"2026-01-02T04:04:05Z",
		"details":{
			"large":18119920003820392,
			"small":42,
			"fraction":0.1,
			"zero_huge":0e9999999999,
			"zero_negative":0e-20000,
			"long_fraction":%s,
			"canceling":%s,
			"nested":{"id":9007199254740993,"list":["18119920003820392","1234",true,null]}
		}
	}`, eventID, updatedType, longFraction, canceling)
	rec := httptest.NewRecorder()
	updateReq := httptest.NewRequest(http.MethodPost, "/v1/event/update", strings.NewReader(updateBody))
	updateReq.Header.Set("Content-Type", "application/json")
	updateEventHandler(rec, updateReq)
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", rec.Code, rec.Body.String())
	}
	var updatedRaw string
	if err := handler.QueryRow(`SELECT details::text FROM Events WHERE event_sha256 = $1`, eventID).Scan(&updatedRaw); err != nil {
		t.Fatalf("read updated event details: %v", err)
	}
	updatedDecoded, err := cmn.DecodeJSONStringUseNumber(updatedRaw)
	if err != nil {
		t.Fatal(err)
	}
	updated := updatedDecoded.(map[string]interface{})
	for key, want := range map[string]string{
		"large":         "18119920003820392",
		"zero_huge":     "0e9999999999",
		"zero_negative": "0e-20000",
		"long_fraction": longFraction,
		"canceling":     canceling,
	} {
		got, ok := updated[key].(string)
		if !ok || got != want {
			t.Fatalf("updated details[%q] = %T(len=%d), want exact string len=%d", key, updated[key], len(got), len(want))
		}
	}
	if number, ok := updated["small"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("updated small = %T(%v)", updated["small"], updated["small"])
	}
	updatedLoaded, err := cdb.GetEventBySHA256(&handler, eventID)
	if err != nil {
		t.Fatalf("GetEventBySHA256 after update: %v", err)
	}
	if updatedLoaded.Type != updatedType || updatedLoaded.Severity != "warning" ||
		updatedLoaded.Details["large"] != "18119920003820392" || updatedLoaded.Details["zero_huge"] != "0e9999999999" ||
		updatedLoaded.Details["long_fraction"] != longFraction {
		t.Fatalf("updated loaded event = %+v", updatedLoaded)
	}

	statusRec := httptest.NewRecorder()
	checkEventHandler(statusRec, httptest.NewRequest(http.MethodGet, "/v1/event/status?event_id="+eventID, nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status code = %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var statusReadback []cdb.Event
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusReadback); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if len(statusReadback) != 1 || statusReadback[0].Details["large"] != "18119920003820392" ||
		statusReadback[0].Details["small"] != float64(42) || statusReadback[0].Details["long_fraction"] != longFraction {
		t.Fatalf("status readback = %#v", statusReadback)
	}

	listRec := httptest.NewRecorder()
	listEventsHandler(listRec, httptest.NewRequest(http.MethodGet, "/v1/event/list?limit=10", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", listRec.Code, listRec.Body.String())
	}
	var listed []cdb.Event
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	if len(listed) != 1 || listed[0].ID != eventID || listed[0].Details["large"] != "18119920003820392" ||
		listed[0].Details["zero_huge"] != "0e9999999999" || listed[0].Details["canceling"] != canceling {
		t.Fatalf("list readback = %#v", listed)
	}
}

func TestPostgresReservedEventRemovalLiteralPrefixAndAuthorization(t *testing.T) {
	isolateEventsTestRateLimiters(t)
	handler := openIsolatedEventsPostgres(t)
	oldDB := dbHandler
	dbHandler = handler
	t.Cleanup(func() { dbHandler = oldDB })
	withEventsConfig(t, func(c *cfg.Config) {
		c.Events.Auth = cfg.AuthConfig{
			Enabled: true, Mode: "local", Issuer: "crowler", Audience: "events",
			HMACSecret: "events-pg-reserved-test-secret-32-bytes", TokenTTL: 60,
		}
	})

	base := time.Now().UnixNano()
	nextID := func(offset int64) string { return fmt.Sprintf("%064d", base+offset) }
	insert := func(id, eventType, timestamp string) {
		t.Helper()
		if _, err := dbHandler.Exec(`INSERT INTO Events(created_at, last_updated_at, source_id, event_sha256,
			event_type, event_severity, event_timestamp, details)
			VALUES ($1, $1, $2, $3, $4, $5, $6, $7::jsonb)`,
			timestamp, 9, id, eventType, "info", timestamp, `{}`); err != nil {
			t.Fatalf("insert %q: %v", eventType, err)
		}
	}
	countRows := func() int {
		t.Helper()
		var count int
		if err := dbHandler.QueryRow(`SELECT COUNT(*) FROM Events`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	operator := eventsTestIdentity("1", "operator", "user")
	admin := eventsTestIdentity("2", "admin", "admin")

	lookalikeID := nextID(1)
	extraOrdinaryID := nextID(2)
	dashLookalikeID := nextID(3)
	reservedCaseID := nextID(4)
	reservedHeartbeatID := nextID(5)
	insert(lookalikeID, "crowlerXheartbeat", "2026-01-01T00:00:00Z")
	insert(extraOrdinaryID, "crowler_system_info_extra", "2026-01-01T01:00:00Z")
	insert(dashLookalikeID, "crowler-heartbeat", "2026-01-01T02:00:00Z")
	insert(reservedCaseID, " Crowler_Heartbeat_extra ", "2026-01-01T03:00:00Z")
	insert(reservedHeartbeatID, "CROWLER_HEARTBEAT_1", "2026-01-01T04:00:00Z")

	// Individual removal on PostgreSQL: the LIKE-wildcard lookalike is an
	// ordinary event; the case/trim reserved type is administrator-only.
	rec := httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove",
		fmt.Sprintf(`{"event_id":%q}`, lookalikeID), "application/json", operator))
	if rec.Code != http.StatusOK {
		t.Fatalf("operator remove lookalike status = %d: %s", rec.Code, rec.Body.String())
	}
	var exists int
	if err := dbHandler.QueryRow(`SELECT COUNT(*) FROM Events WHERE event_sha256 = $1`, lookalikeID).Scan(&exists); err != nil || exists != 0 {
		t.Fatalf("lookalike row after operator removal exists=%d err=%v", exists, err)
	}
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove",
		fmt.Sprintf(`{"event_id":%q}`, reservedCaseID), "application/json", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator remove reserved case/trim status = %d, want 403", rec.Code)
	}
	rec = httptest.NewRecorder()
	removeEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove",
		fmt.Sprintf(`{"event_id":%q}`, reservedCaseID), "application/json", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin remove reserved case/trim status = %d: %s", rec.Code, rec.Body.String())
	}
	if count := countRows(); count != 3 {
		t.Fatalf("rows after individual removals = %d, want 3", count)
	}

	form := "timestamp=2026-01-02T00%3A00%3A00Z"
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before",
		form, "application/x-www-form-urlencoded", operator))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("operator PostgreSQL bulk removal with reserved row status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if count := countRows(); count != 3 {
		t.Fatalf("denied PostgreSQL bulk removal was not atomic; rows = %d, want 3", count)
	}
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before",
		form, "application/x-www-form-urlencoded", admin))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin PostgreSQL bulk removal status = %d: %s", rec.Code, rec.Body.String())
	}
	if count := countRows(); count != 0 {
		t.Fatalf("rows after admin PostgreSQL bulk removal = %d", count)
	}

	// With only ordinary lookalikes present, a non-admin bulk removal must
	// succeed: underscores are literal in the SQL predicate.
	insert(nextID(101), "crowlerXheartbeat", "2026-01-01T00:00:00Z")
	insert(nextID(102), "crowler_system_info_extra", "2026-01-01T00:00:00Z")
	insert(nextID(103), "crowler-heartbeat", "2026-01-01T00:00:00Z")
	rec = httptest.NewRecorder()
	removeEventsBeforeHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/remove_before",
		form, "application/x-www-form-urlencoded", operator))
	if rec.Code != http.StatusOK {
		t.Fatalf("operator PostgreSQL bulk removal of lookalikes status = %d: %s", rec.Code, rec.Body.String())
	}
	if count := countRows(); count != 0 {
		t.Fatalf("lookalike rows after operator PostgreSQL bulk removal = %d", count)
	}
}
