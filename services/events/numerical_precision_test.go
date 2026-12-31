package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func setupEventsFullSQLiteDB(t *testing.T) cdb.Handler {
	t.Helper()
	oldDB := dbHandler
	path := filepath.Join(t.TempDir(), "events-full-test.db")
	databaseConfig := cfg.Config{Database: cfg.Database{Type: cdb.DBSQLiteStr, DBName: path, TransactionTimeout: 30}}
	handler, err := cdb.NewHandler(databaseConfig)
	if err != nil {
		t.Fatalf("new handler: %v", err)
	}
	if err := handler.Connect(databaseConfig); err != nil {
		t.Fatalf("connect: %v", err)
	}
	dbHandler = handler
	t.Cleanup(func() {
		dbHandler = oldDB
		_ = handler.Close()
	})
	setup, err := os.ReadFile("../../pkg/database/sqlite-setup.sqlite3")
	if err != nil {
		t.Fatalf("read SQLite setup: %v", err)
	}
	if _, err := handler.Exec(string(setup)); err != nil {
		t.Fatalf("apply SQLite setup: %v", err)
	}
	return handler
}

func TestEventDetailsDecodingPreservesNumericalPrecision(t *testing.T) {
	longFraction := "1." + strings.Repeat("0", 20000)
	longZeroFraction := "0." + strings.Repeat("0", 20000)
	canceling := "1" + strings.Repeat("0", 20000) + "e-20000"
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractionalBoundary := "15" + strings.Repeat("0", 16382) + "e-16383"
	overBoundary := "1" + strings.Repeat("0", 16384) + "e-16384"
	body := fmt.Sprintf(`{
		"event_type":"ordinary_event",
		"event_severity":"info",
		"source_id":123,
		"event_timestamp":"2026-01-02T03:04:05Z",
		"event_expires_at":"2026-01-02T03:09:05Z",
		"details":{
			"large":18119920003820392,
			"negative":-18119920003820392,
			"small":42,
			"fraction":0.1,
			"zero_huge":0e9999999999,
			"zero_negative":0e-20000,
			"long_fraction":%s,
			"long_zero_fraction":%s,
			"canceling":%s,
			"boundary":%s,
			"negative_boundary":-%s,
			"fractional_boundary":%s,
			"boundary_over":%s,
			"nested":{"id":9007199254740993,"list":[18119920003820392,"1234",true,null]},
			"explicit":"00123"
		}
	}`, longFraction, longZeroFraction, canceling, boundary, boundary, fractionalBoundary, overBoundary)
	var event cdb.Event
	err := decodeEventJSONBody(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/v1/event/create", strings.NewReader(body)), &event)
	if err != nil {
		t.Fatalf("decodeEventJSONBody error: %v", err)
	}
	if event.Type != "ordinary_event" || event.Severity != "info" || event.SourceID != 123 ||
		event.Timestamp != "2026-01-02T03:04:05Z" || event.ExpiresAt != "2026-01-02T03:09:05Z" {
		t.Fatalf("typed event envelope changed: %+v", event)
	}
	details := event.Details
	for key, want := range map[string]string{
		"large":              "18119920003820392",
		"negative":           "-18119920003820392",
		"zero_huge":          "0e9999999999",
		"zero_negative":      "0e-20000",
		"long_fraction":      longFraction,
		"long_zero_fraction": longZeroFraction,
		"canceling":          canceling,
		"boundary_over":      overBoundary,
		"explicit":           "00123",
	} {
		got, ok := details[key].(string)
		if !ok || got != want {
			t.Fatalf("details[%q] = %T len=%d, want exact string len=%d", key, details[key], len(want), len(want))
		}
	}
	if details["small"] != float64(42) || details["fraction"] != float64(0.1) ||
		details["boundary"] != float64(1) || details["negative_boundary"] != float64(-1) ||
		details["fractional_boundary"] != float64(1.5) {
		t.Fatalf("safe numbers changed: small=%T(%v) fraction=%T(%v) boundary=%T(%v) negative=%T(%v) fractional=%T(%v)",
			details["small"], details["small"], details["fraction"], details["fraction"],
			details["boundary"], details["boundary"], details["negative_boundary"], details["negative_boundary"],
			details["fractional_boundary"], details["fractional_boundary"])
	}
	encodedEvent, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal decoded event: %v", err)
	}
	var decodedEvent map[string]any
	if err := json.Unmarshal(encodedEvent, &decodedEvent); err != nil {
		t.Fatalf("ordinary decode marshaled event: %v", err)
	}
	encodedDetails := decodedEvent["details"].(map[string]any)
	if encodedDetails["boundary"] != float64(1) || encodedDetails["negative_boundary"] != float64(-1) ||
		encodedDetails["fractional_boundary"] != float64(1.5) || encodedDetails["boundary_over"] != overBoundary {
		t.Fatalf("ordinary decoded event details = %#v", encodedDetails)
	}
	nested := details["nested"].(map[string]interface{})
	if nested["id"] != "9007199254740993" {
		t.Fatalf("nested id = %T(%v)", nested["id"], nested["id"])
	}
	list := nested["list"].([]interface{})
	if list[0] != "18119920003820392" || list[1] != "1234" || list[2] != true || list[3] != nil {
		t.Fatalf("nested array = %#v", list)
	}
}

func TestEventPrecisionAcrossCreateScheduleUpdateAndReadback(t *testing.T) {
	handler := setupEventsFullSQLiteDB(t)
	withEventsConfig(t, func(c *cfg.Config) { c.Events.Auth = cfg.AuthConfig{Enabled: false} })
	longFraction := "1." + strings.Repeat("0", 20000)
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractionalBoundary := "15" + strings.Repeat("0", 16382) + "e-16383"
	overBoundary := "1" + strings.Repeat("0", 16384) + "e-16384"
	details := map[string]interface{}{
		"large":               cmn.ConvertJSONToMap([]byte(`{"value":18119920003820392}`))["value"],
		"negative":            "-18119920003820392",
		"small":               float64(42),
		"fraction":            float64(0.1),
		"zero_huge":           "0e9999999999",
		"long_fraction":       longFraction,
		"boundary":            json.Number(boundary),
		"fractional_boundary": json.Number(fractionalBoundary),
		"boundary_over":       json.Number(overBoundary),
		"nested":              map[string]interface{}{"id": "9007199254740993", "list": []interface{}{"18119920003820392", "1234", true, nil}},
		"explicit_text":       "00123",
	}
	if details["large"] != "18119920003820392" {
		t.Fatalf("test fixture large value = %#v", details["large"])
	}
	event := cdb.Event{
		SourceID:  77,
		Type:      "ordinary_event",
		Severity:  "info",
		Timestamp: "2026-01-02T03:04:05Z",
		Details:   details,
	}
	ctx := context.Background()
	eventID, err := cdb.CreateEvent(ctx, &handler, event)
	if err != nil {
		t.Fatalf("CreateEvent error: %v", err)
	}
	var rawDetails string
	if err := handler.QueryRow(`SELECT details FROM Events WHERE event_sha256 = ?`, eventID).Scan(&rawDetails); err != nil {
		t.Fatalf("read created event details: %v", err)
	}
	if !json.Valid([]byte(rawDetails)) {
		t.Fatalf("stored event details is not valid JSON: %s", rawDetails)
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(rawDetails)
	if err != nil {
		t.Fatalf("decode stored event details: %v", err)
	}
	stored := decoded.(map[string]interface{})
	if stored["large"] != "18119920003820392" || stored["negative"] != "-18119920003820392" ||
		stored["zero_huge"] != "0e9999999999" || stored["long_fraction"] != longFraction ||
		stored["boundary_over"] != overBoundary {
		t.Fatalf("stored event details lost precision: %#v", stored)
	}
	if stored["small"] != json.Number("42") || stored["fraction"] != json.Number("0.1") ||
		stored["boundary"] != json.Number("1") || stored["fractional_boundary"] != json.Number("1.5") {
		t.Fatalf("stored ordinary numbers = %#v %#v %#v %#v", stored["small"], stored["fraction"], stored["boundary"], stored["fractional_boundary"])
	}
	if strings.Contains(rawDetails, boundary) || strings.Contains(rawDetails, fractionalBoundary) {
		t.Fatal("stored event details retained extreme original spelling")
	}

	loaded, err := cdb.GetEventBySHA256(&handler, eventID)
	if err != nil {
		t.Fatalf("GetEventBySHA256 error: %v", err)
	}
	if loaded.Details["large"] != "18119920003820392" || loaded.Details["small"] != float64(42) ||
		loaded.Details["zero_huge"] != "0e9999999999" || loaded.Details["long_fraction"] != longFraction ||
		loaded.Details["boundary"] != float64(1) || loaded.Details["fractional_boundary"] != float64(1.5) ||
		loaded.Details["boundary_over"] != overBoundary {
		t.Fatalf("loaded event details = %#v", loaded.Details)
	}
	if loaded.Details["nested"].(map[string]interface{})["id"] != "9007199254740993" {
		t.Fatalf("loaded nested details = %#v", loaded.Details["nested"])
	}

	// Scheduling persists the normalized event envelope for the scheduler.
	scheduledAt := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)
	scheduled, err := cdb.ScheduleEvent(&handler, event, scheduledAt, "")
	if err != nil {
		t.Fatalf("ScheduleEvent error: %v", err)
	}
	if scheduled.IsZero() {
		t.Fatal("ScheduleEvent returned zero time")
	}
	var schedulePayload string
	if err := handler.QueryRow(`SELECT details FROM EventSchedules WHERE event_id = ?`, cdb.GenerateEventUID(event)).Scan(&schedulePayload); err != nil {
		t.Fatalf("read scheduled event payload: %v", err)
	}
	var scheduledEvent cdb.Event
	if err := json.Unmarshal([]byte(schedulePayload), &scheduledEvent); err != nil {
		t.Fatalf("decode scheduled event payload: %v", err)
	}
	if scheduledEvent.Details["large"] != "18119920003820392" || scheduledEvent.Details["small"] != float64(42) ||
		scheduledEvent.Details["zero_huge"] != "0e9999999999" || scheduledEvent.Details["long_fraction"] != longFraction ||
		scheduledEvent.Details["boundary"] != float64(1) || scheduledEvent.Details["fractional_boundary"] != float64(1.5) ||
		scheduledEvent.Details["boundary_over"] != overBoundary {
		t.Fatalf("scheduled event details = %#v", scheduledEvent.Details)
	}
	if strings.Contains(schedulePayload, boundary) || strings.Contains(schedulePayload, fractionalBoundary) {
		t.Fatal("scheduled event payload retained extreme original spelling")
	}

	// Update through the HTTP handler and query through status/list readback.
	updateBody := fmt.Sprintf(`{
		"event_id":%q,
		"event_type":"ordinary_event",
		"event_severity":"warning",
		"event_timestamp":"2026-01-02T04:04:05Z",
		"details":{
			"large":18119920003820392,
			"small":42,
			"zero_huge":0e9999999999,
			"long_fraction":%s,
			"boundary":%s,
			"fractional_boundary":%s,
			"boundary_over":%s,
			"nested":{"id":9007199254740993,"list":["18119920003820392","1234",true,null]}
		}
	}`, eventID, longFraction, boundary, fractionalBoundary, overBoundary)
	rec := httptest.NewRecorder()
	updateEventHandler(rec, eventsAuthorizedRequest(http.MethodPost, "/v1/event/update", updateBody, "application/json", eventsTestIdentity("1", "operator")))
	if rec.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", rec.Code, rec.Body.String())
	}
	var updatedRaw string
	if err := handler.QueryRow(`SELECT details FROM Events WHERE event_sha256 = ?`, eventID).Scan(&updatedRaw); err != nil {
		t.Fatalf("read updated details: %v", err)
	}
	updated, err := cmn.DecodeJSONStringUseNumber(updatedRaw)
	if err != nil {
		t.Fatal(err)
	}
	updatedObject := updated.(map[string]interface{})
	if updatedObject["large"] != "18119920003820392" || updatedObject["zero_huge"] != "0e9999999999" ||
		updatedObject["long_fraction"] != longFraction || updatedObject["small"] != json.Number("42") ||
		updatedObject["boundary"] != json.Number("1") || updatedObject["fractional_boundary"] != json.Number("1.5") ||
		updatedObject["boundary_over"] != overBoundary {
		t.Fatalf("updated stored details = %#v", updatedObject)
	}

	statusRec := httptest.NewRecorder()
	checkEventHandler(statusRec, httptest.NewRequest(http.MethodGet, "/v1/event/status?event_id="+eventID, nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status code = %d: %s", statusRec.Code, statusRec.Body.String())
	}
	var readback []cdb.Event
	if err := json.Unmarshal(statusRec.Body.Bytes(), &readback); err != nil {
		t.Fatalf("decode status response: %v", err)
	}
	if len(readback) != 1 {
		t.Fatalf("status response count = %d", len(readback))
	}
	readDetails := readback[0].Details
	if readDetails["large"] != "18119920003820392" || readDetails["small"] != float64(42) ||
		readDetails["zero_huge"] != "0e9999999999" || readDetails["long_fraction"] != longFraction ||
		readDetails["boundary"] != float64(1) || readDetails["fractional_boundary"] != float64(1.5) ||
		readDetails["boundary_over"] != overBoundary {
		t.Fatalf("status readback details = %#v", readDetails)
	}
	if strings.Contains(statusRec.Body.String(), boundary) || strings.Contains(statusRec.Body.String(), fractionalBoundary) {
		t.Fatal("status response retained extreme original spelling")
	}
	listRec := httptest.NewRecorder()
	listEventsHandler(listRec, httptest.NewRequest(http.MethodGet, "/v1/event/list?limit=10", nil))
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status = %d: %s", listRec.Code, listRec.Body.String())
	}
	if !strings.Contains(listRec.Body.String(), `"large":"18119920003820392"`) ||
		!strings.Contains(listRec.Body.String(), `"small":42`) ||
		!strings.Contains(listRec.Body.String(), `"zero_huge":"0e9999999999"`) ||
		!strings.Contains(listRec.Body.String(), `"boundary":1`) ||
		!strings.Contains(listRec.Body.String(), `"fractional_boundary":1.5`) {
		t.Fatalf("list response lost precision: %s", listRec.Body.String())
	}
	if strings.Contains(listRec.Body.String(), boundary) || strings.Contains(listRec.Body.String(), fractionalBoundary) {
		t.Fatal("list response retained extreme original spelling")
	}
}
