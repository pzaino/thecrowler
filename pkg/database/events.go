// Copyright 2023 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package database is responsible for handling the database setup, configuration and abstraction.
package database

// Path: pkg/database/events.go

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

const (
	// EventSeverityInfo represents an informational event.
	EventSeverityInfo = "info"
	// EventSeverityWarning represents a warning event.
	EventSeverityWarning = "warning"
	// EventSeverityError represents an error event.
	EventSeverityError = "error"

	notificationQueueSize = 122880

	silenceCatchUpLookback = 60 * time.Second
	silenceCatchUpTimeout  = 3 * time.Second
	silenceCatchUpMaxRows  = 256
)

// EventNotification is used to enqueue notifications about new events to be processed by the event bus subscribers.
type EventNotification struct {
	Payload    string
	ReceivedAt time.Time
}

// GenerateEventUID generates a unique identifier for the event.
func GenerateEventUID(e Event) string {
	// convert e.SourceID into a string
	sID := strconv.FormatUint(e.SourceID, 10)

	// Convert event's Details field from map[string]interface{} to a string
	details := cmn.ConvertMapToString(e.Details)

	// Concatenate all the event's fields and return the SHA256 hash
	eStr := sID + e.Type + e.Severity + e.Timestamp + details

	return cmn.GenerateSHA256(eStr)
}

// InitializeScheduler initializes the centralized scheduler during application startup.
func InitializeScheduler(db *Handler, cfg cfg.Config) {
	//eventsSchedulerInitialize = false
	go StartScheduler(db, cfg)
	//eventsSchedulerInitialize = true
	cmn.DebugMsg(cmn.DbgLvlInfo, "Event scheduler started")
}

// CreateEvent creates a new event in the database.
// It receives in input an Event struct and returns the Event UID and an error if the operation fails.
func CreateEvent(ctx context.Context, db *Handler, e Event) (string, error) {
	// Fill timestamp if missing
	if e.Timestamp == "" {
		e.Timestamp = time.Now().Format(time.RFC3339)
	}

	// Generate deterministic SHA256 UID
	uid := GenerateEventUID(e)
	e.ID = uid

	// Check if the event has expiration:
	if strings.TrimSpace(e.ExpiresAt) == "" {
		// Add standard 5 minutes expiration
		expTime := time.Now().Add(5 * time.Minute)
		e.ExpiresAt = expTime.Format(time.RFC3339)
	}

	// Start a transaction
	tx, err := (*db).BeginTx(ctx, &sql.TxOptions{
		Isolation: sql.LevelReadCommitted,
	})
	if err != nil {
		return "", err
	}

	// Always rollback unless commit succeeds
	defer func() { _ = tx.Rollback() }()

	var ExpiresAt sql.NullTime
	if strings.TrimSpace(e.ExpiresAt) != "" {
		parsedTime, err := time.Parse(time.RFC3339, e.ExpiresAt)
		if err == nil {
			ExpiresAt = sql.NullTime{Time: parsedTime, Valid: true}
		} else {
			cmn.DebugMsg(cmn.DbgLvlWarn, "CreateEvent: invalid ExpiresAt format '%s', ignoring: %v", e.ExpiresAt, err)
		}
	}

	// Exec inside the transaction
	_, err = tx.ExecContext(ctx, `
        INSERT INTO Events (event_sha256, source_id, event_type, event_severity, event_timestamp, expires_at, details)
        VALUES ($1, $2, $3, $4, $5, $6, $7)
    `,
		e.ID,
		e.SourceID,
		e.Type,
		e.Severity,
		e.Timestamp,
		ExpiresAt,
		cmn.ConvertMapToString(e.Details),
	)

	if err != nil {
		return "", err
	}

	// Commit
	if err := tx.Commit(); err != nil {
		return "", err
	}

	return uid, nil
}

// CreateEventWithRetries attempts to create a new event in the database with retries.
func CreateEventWithRetries(db *Handler, event Event) (string, error) {
	const maxRetries = 10
	const baseDelay = 50 * time.Millisecond

	var err error
	var i int
	for i = 0; i < maxRetries; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		eID, err := CreateEvent(ctx, db, event)
		cancel()
		if err == nil {
			return eID, nil // success!
		}

		cmn.DebugMsg(cmn.DbgLvlWarn, "CreateEvent failed (attempt %d/%d): %v", i+1, maxRetries, err)

		// classify non-retryable errors
		if pgErr, ok := err.(*pgconn.PgError); ok {
			switch pgErr.Code {
			case "23505": // duplicate key
				return "", err
			case "22P02", "23514": // bad input, constraint fail
				return "", err
			}
		}

		time.Sleep(time.Duration(i+1) * baseDelay) // linear backoff (or switch to exponential if needed)
	}

	// Final failure
	cmn.DebugMsg(cmn.DbgLvlError, "Failed to create event on the DB after retries: %d %v", i, err)
	return "", fmt.Errorf("failed to create event after %d retries: %v", maxRetries, err)
}

// Sets an event as processed by updating its expires_at to a short time in the future, effectively marking it as expired and preventing it from being processed again.
func SetEventAsProcessed(ctx context.Context, db *Handler, eventUID string) error {
	result, err := (*db).ExecContext(ctx, `
		UPDATE Events
		SET
			expires_at = NOW() + INTERVAL '1 minute',
			last_updated_at = NOW()
		WHERE event_sha256 = $1;
	`, eventUID)

	if err != nil {
		return err
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rowsAffected == 0 {
		return errors.New("no event found with the given UID")
	}

	return nil
}

/*
// ScheduleEvent schedules a new event in the database. Like CreateEvent, it receives an Event struct, but it also needs a scheduling time and returns the Event UID and an error if the operation fails.
func ScheduleEvent(db *Handler, e Event, scheduleTime string) (time.Time, error) {
	// Parse the schedule time
	schedTime, err := time.Parse(time.RFC3339, scheduleTime)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error parsing schedule time:", err)
		return time.Now(), err
	}

	// Ensure the schedule time is not in the past
	now := time.Now()
	if schedTime.Before(now) {
		return schedTime, fmt.Errorf("Schedule time is in the past")
	}

	// Schedule the event creation
	go func(event Event, scheduleTime time.Time) {
		// Calculate the delay
		delay := time.Until(scheduleTime)
		timer := time.NewTimer(delay)

		<-timer.C // Wait for the timer to fire

		// Insert the event into the database
		_, err = CreateEvent(db, event)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Error creating scheduled event:", err)
			return
		}

		cmn.DebugMsg(cmn.DbgLvlDebug, "Scheduled event successfully created:", event.ID)
	}(e, schedTime)

	return schedTime, nil
}
*/

// ScheduleEvent schedules a new event using the centralized scheduler.
func ScheduleEvent(db *Handler, e Event, scheduleTime string, recurrence string) (time.Time, error) {
	// Parse the schedule time
	schedTime, err := time.Parse(time.RFC3339, scheduleTime)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error parsing schedule time: %v", err)
		return time.Now(), err
	}

	// Ensure the schedule time is not in the past
	if schedTime.Before(time.Now()) {
		return schedTime, fmt.Errorf("schedule time is in the past")
	}

	// Apply the shared numerical compatibility policy to arbitrary details
	// before the scheduled payload is persisted as JSON.
	normalizedDetails, err := cmn.NormalizeJSONValue(e.Details)
	if err != nil {
		return schedTime, fmt.Errorf("normalizing event details for scheduler: %w", err)
	}
	if detailsMap, ok := normalizedDetails.(map[string]interface{}); ok {
		prepared, _ := cmn.PrepareJSONValueForEncoding(detailsMap).(map[string]interface{})
		if prepared != nil {
			e.Details = prepared
		} else {
			e.Details = detailsMap
		}
	}

	// Generate a unique identifier for the event
	e.ID = GenerateEventUID(e)

	eventJSON, err := json.Marshal(e)
	if err != nil {
		return schedTime, fmt.Errorf("failed to marshal event for scheduler: %w", err)
	}

	// Insert the scheduled event into the EventSchedules table
	// NOTE: We re-use the event-id for the schedule ID to reduce over-scheduling for the same event
	_, err = (*db).Exec(`
        INSERT INTO EventSchedules (
			schedule_id,
			event_sched_uid,
			event_id,
			next_run,
			recurrence_interval,
			active,
			details
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (event_id) DO UPDATE
		SET
			next_run = EXCLUDED.next_run,
			recurrence_interval = EXCLUDED.recurrence_interval,
			active = EXCLUDED.active,
			details = EXCLUDED.details,
			last_updated_at = CURRENT_TIMESTAMP;`,
		e.ID,       // schedule_id (intentional reuse)
		e.ID,       // event_sched_uid (intentional reuse, for now)
		e.ID,       // event_id
		schedTime,  // next_run
		recurrence, // recurrence_interval
		true,       // active
		eventJSON,  // details
	)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error scheduling event in DB: %v", err)
		return schedTime, err
	}

	_, err = (*db).Exec(
		"SELECT pg_notify('eventscheduler', $1)",
		e.ID,
	)
	if err != nil {
		cmn.DebugMsg(
			cmn.DbgLvlError,
			"Failed to notify scheduler for event %s: %v",
			e.ID,
			err,
		)
	}

	cmn.DebugMsg(cmn.DbgLvlInfo, "Scheduled event %s at %s with recurrence %s", e.ID, schedTime, recurrence)
	return schedTime, nil
}

// RemoveEvent removes an event from the database.
// It receives in input an Event UID and returns an error if the operation fails.
func RemoveEvent(db *Handler, eventUID string) error {
	// Execute the query
	_, err := (*db).Exec(`DELETE FROM Events WHERE event_sha256 = $1`, eventUID)
	if err != nil {
		return err
	}

	return nil
}

// RemoveEventsBeforeTime removes all events that occurred before a specific time from the database.
// It receives in input a time and returns an error if the operation fails.
func RemoveEventsBeforeTime(db *Handler, time string) error {
	// Execute the query
	_, err := (*db).Exec(`DELETE FROM Events WHERE event_timestamp < $1`, time)
	if err != nil {
		return err
	}

	return nil
}

// GetEvent retrieves an event from the database.
// It receives in input an Event UID and returns the Event struct and an error if the operation fails.
func GetEvent(db *Handler, eventUID string) (Event, error) {
	var e Event

	// Execute the query
	row := (*db).QueryRow(`SELECT * FROM Events WHERE event_sha256 = $1`, eventUID)
	err := row.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
	if err != nil {
		return e, err
	}

	return e, nil
}

// GetEvents retrieves all the events from the database.
// It returns a slice of Event structs and an error if the operation fails.
func GetEvents(db *Handler) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events`)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySource retrieves all the events related to a specific source from the database.
// It receives in input a Source ID and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySource(db *Handler, sourceID uint64) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE source_id = $1`, sourceID)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsByType retrieves all the events of a specific type from the database.
// It receives in input an event type and returns a slice of Event structs and an error if the operation fails.
func GetEventsByType(db *Handler, eventType string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE event_type = $1`, eventType)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySeverity retrieves all the events of a specific severity from the database.
// It receives in input an event severity and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySeverity(db *Handler, eventSeverity string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE event_severity = $1`, eventSeverity)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsByTime retrieves all the events that occurred in a specific time frame from the database.
// It receives in input a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsByTime(db *Handler, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE event_timestamp BETWEEN $1 AND $2`, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySeverityAndTime retrieves all the events of a specific severity that occurred in a specific time frame from the database.
// It receives in input an event severity, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySeverityAndTime(db *Handler, eventSeverity, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE event_severity = $1 AND event_timestamp BETWEEN $2 AND $3`, eventSeverity, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsByTypeAndTime retrieves all the events of a specific type that occurred in a specific time frame from the database.
// It receives in input an event type, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsByTypeAndTime(db *Handler, eventType, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE event_type = $1 AND event_timestamp BETWEEN $2 AND $3`, eventType, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsByTypeSeverityAndTime retrieves all the events of a specific type and severity that occurred in a specific time frame from the database.
// It receives in input an event type, severity, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsByTypeSeverityAndTime(db *Handler, eventType, eventSeverity, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE event_type = $1 AND event_severity = $2 AND event_timestamp BETWEEN $3 AND $4`, eventType, eventSeverity, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySourceAndTime retrieves all the events related to a specific source that occurred in a specific time frame from the database.
// It receives in input a Source ID, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySourceAndTime(db *Handler, sourceID uint64, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE source_id = $1 AND event_timestamp BETWEEN $2 AND $3`, sourceID, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySourceSeverityAndTime retrieves all the events related to a specific source and severity that occurred in a specific time frame from the database.
// It receives in input a Source ID, an event severity, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySourceSeverityAndTime(db *Handler, sourceID uint64, eventSeverity, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE source_id = $1 AND event_severity = $2 AND event_timestamp BETWEEN $3 AND $4`, sourceID, eventSeverity, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySourceTypeAndTime retrieves all the events related to a specific source and type that occurred in a specific time frame from the database.
// It receives in input a Source ID, an event type, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySourceTypeAndTime(db *Handler, sourceID uint64, eventType, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE source_id = $1 AND event_type = $2 AND event_timestamp BETWEEN $3 AND $4`, sourceID, eventType, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// GetEventsBySourceTypeSeverityAndTime retrieves all the events related to a specific source, type and severity that occurred in a specific time frame from the database.
// It receives in input a Source ID, an event type, severity, a start and end time and returns a slice of Event structs and an error if the operation fails.
func GetEventsBySourceTypeSeverityAndTime(db *Handler, sourceID uint64, eventType, eventSeverity, startTime, endTime string) ([]Event, error) {
	var events []Event

	// Execute the query
	rows, err := (*db).ExecuteQuery(`SELECT * FROM Events WHERE source_id = $1 AND event_type = $2 AND event_severity = $3 AND event_timestamp BETWEEN $4 AND $5`, sourceID, eventType, eventSeverity, startTime, endTime)
	if err != nil {
		return events, err
	}
	defer rows.Close() //nolint:errcheck // We can't check the error here

	// Iterate over the rows
	for rows.Next() {
		var e Event
		err = rows.Scan(&e.ID, &e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &e.Details)
		if err != nil {
			return events, err
		}

		events = append(events, e)
	}

	return events, nil
}

// StartEventBus ensures the global EventBus exists and returns it together
// with a stop function for the ingestion pipeline.
// It does NOT start ingestion eagerly.
func StartEventBus() (*EventBus, func()) {
	globalEventBusOnce.Do(func() {
		GlobalEventBus = NewEventBus()
	})

	stopFn := func() {
		stopGlobalEventIngestion()
	}

	return GlobalEventBus, stopFn
}

// ListenForEvents listens for new events in the database and calls the handleNotification function when a new event is received.
func ListenForEvents(db *Handler, handleNotification func(string), notifyTimeout time.Duration) {
	stopSig := make(chan os.Signal, 1)
	signal.Notify(stopSig, os.Interrupt, syscall.SIGTERM)

	stop := make(chan struct{})

	go func() {
		<-stopSig
		close(stop)
	}()

	eventsNotificationQueue := make(chan EventNotification, notificationQueueSize)

	// Determine worker count
	workers := runtime.GOMAXPROCS(0) * 2
	if workers < 2 {
		workers = 2
	}
	if workers > 16 {
		workers = 16
	}

	cmn.DebugMsg(
		cmn.DbgLvlInfo,
		"Starting event listener with %d workers and queue size %d",
		workers, notificationQueueSize,
	)

	// Start workers first
	startEventWorkers(db, eventsNotificationQueue, workers, handleNotification)

	listenerDone := make(chan struct{})

	go func() {
		listenForEventsLoop(db, stop, eventsNotificationQueue, notifyTimeout)
		close(listenerDone)
	}()

	// Block until stop is closed
	<-stop

	// Wait for listener loop to finish
	<-listenerDone

	// Stop accepting new messages
	close(eventsNotificationQueue)

	cmn.DebugMsg(cmn.DbgLvlInfo, "Event listener shutting down")
}

func startEventWorkers(
	db *Handler,
	queue <-chan EventNotification,
	workers int,
	handleNotification func(string),
) {
	for i := 0; i < workers; i++ {
		go func(workerID int) {
			for msg := range queue {
				processEventNotification(workerID, db, msg, handleNotification)
			}
		}(i)
	}
}

// listenForEventsLoop is the internal loop that handles listening for events and processing notifications.
func listenForEventsLoop(db *Handler,
	stop <-chan struct{},
	queue chan<- EventNotification,
	notifyTimeout time.Duration,
) {
	listener := (*db).NewListener()
	if listener == nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to create a new listener")
		return
	}

	defer func() {
		cmn.DebugMsg(cmn.DbgLvlInfo, "Closing listener...")
		err := listener.Close()
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to close the listener: %v", err)
		}
	}()

	err := listener.Connect(cfg.Config{}, 10, 90, func(_ ListenerEventType, err error) {
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Listener error: %v", err)
		}
	})
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to connect to the database listener: %v", err)
		return
	}

	err = listener.Listen("new_event")
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to listen on 'new_event': %v", err)
		return
	}

	const silenceThreshold = 30 * time.Second
	if notifyTimeout < 30*time.Second {
		notifyTimeout = silenceThreshold
	}
	var lastNotifyAt atomic.Int64
	lastNotifyAt.Store(time.Now().UnixNano())
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				last := time.Unix(0, lastNotifyAt.Load())
				if time.Since(last) > notifyTimeout {
					runSilenceCatchUp(db, queue, &lastNotifyAt, stop)
				}
			case <-stop:
				return
			}
		}
	}()

	for {
		select {
		case n, ok := <-listener.Notify():
			if !ok {
				cmn.DebugMsg(cmn.DbgLvlInfo, "Notification channel closed")
				return
			}
			if n == nil {
				continue
			}
			lastNotifyAt.Store(time.Now().UnixNano())
			notification := EventNotification{
				Payload:    n.Extra(),
				ReceivedAt: time.Now(),
			}

			select {
			case queue <- notification:
				// Queued successfully.

			case <-stop:
				cmn.DebugMsg(
					cmn.DbgLvlInfo,
					"Stopping event listener while waiting for notification queue capacity",
				)
				return
			}
		case <-stop:
			cmn.DebugMsg(cmn.DbgLvlInfo, "Shutting down the events handler...")
			err = listener.UnlistenAll()
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Failed to unlisten: %v", err)
			}
			return
		}
	}
}

func runSilenceCatchUp(
	db *Handler,
	queue chan<- EventNotification,
	lastNotifyAt *atomic.Int64,
	stop <-chan struct{},
) {
	ctx, cancel := context.WithTimeout(context.Background(), silenceCatchUpTimeout)
	defer cancel()

	// Pull the same metadata you send via pg_notify
	rows, err := (*db).QueryContext(ctx, `
		SELECT
			event_sha256,
			event_type,
			source_id,
			event_timestamp
		FROM Events
		WHERE
			created_at > now() - $1::interval
			AND (expires_at IS NULL OR expires_at > now())
			AND deleted_at IS NULL
		ORDER BY created_at ASC
		LIMIT $2
	`,
		fmt.Sprintf("%f seconds", silenceCatchUpLookback.Seconds()),
		silenceCatchUpMaxRows,
	)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Silence catch-up query failed: %v", err)
		return
	}
	defer rows.Close() //nolint:errcheck

	type metaPayload struct {
		EventSHA256    string `json:"event_sha256"`
		EventType      string `json:"event_type"`
		SourceID       uint64 `json:"source_id"`
		EventTimestamp string `json:"event_timestamp"`
	}

	enqueued := 0
	dropped := 0

	for rows.Next() {
		var (
			m  metaPayload
			ts time.Time
		)

		// event_timestamp is TIMESTAMPTZ in your schema
		if err := rows.Scan(&m.EventSHA256, &m.EventType, &m.SourceID, &ts); err != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Silence catch-up scan error: %v", err)
			continue
		}

		// Keep the exact same string format you use elsewhere (RFC3339 is fine)
		m.EventTimestamp = ts.Format(time.RFC3339Nano)

		b, err := json.Marshal(m)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Silence catch-up marshal error: %v", err)
			continue
		}

		select {
		case queue <- EventNotification{
			Payload:    string(b),
			ReceivedAt: time.Now(),
		}:
			enqueued++

		case <-stop:
			return
		}
	}

	if err := rows.Err(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Silence catch-up rows error: %v", err)
	}

	if (enqueued > 0) || (dropped > 0) {
		cmn.DebugMsg(
			cmn.DbgLvlDebug4,
			"Silence catch-up executed: enqueued=%d",
			enqueued,
		)
		lastNotifyAt.Store(time.Now().UnixNano())
	}
}

func processEventNotification(
	WID int, // Worker ID, for logging purposes
	db *Handler,
	msg EventNotification,
	handleNotification func(string),
) {
	// Step 0: Sanity check
	payload := strings.TrimSpace(msg.Payload)
	if payload == "" {
		cmn.DebugMsg(cmn.DbgLvlError, "Events Notification Processing worker `%d` received empty event notification payload", WID)
		return
	}

	// Step 1: Decode metadata
	var meta struct {
		EventSHA256    string `json:"event_sha256"`
		EventType      string `json:"event_type"`
		SourceID       uint64 `json:"source_id"`
		EventTimestamp string `json:"event_timestamp"`
	}

	if err := json.Unmarshal([]byte(payload), &meta); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError,
			"Events Notification Processing worker `%d` failed to decode event metadata payload '%s': %v",
			WID, payload, err)
		return
	}

	if meta.EventSHA256 == "" {
		cmn.DebugMsg(cmn.DbgLvlError,
			"Events Notification Processing worker `%d` missing event_sha256: %s", WID,
			payload)
		return
	}

	// Step 2: Retry parameters
	// TODO: make these configurable
	total := 45 * time.Second
	delay := 150 * time.Millisecond
	maxRetries := int(total / delay)

	// Step 3: Fetch full event from DB
	event, err := fetchEventWithRetry(db, meta.EventSHA256, maxRetries, delay)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			et := strings.ToLower(strings.TrimSpace(meta.EventType))
			if strings.HasPrefix(et, "crowler_") ||
				strings.HasPrefix(et, "system_") {
				cmn.DebugMsg(
					cmn.DbgLvlError,
					"Events Notification Processing worker `%d` system event '%s' of type '%s' removed before fetch",
					WID, meta.EventSHA256, et,
				)
			} else {
				cmn.DebugMsg(
					cmn.DbgLvlDebug3,
					"Events Notification Processing worker `%d` event '%s' of type '%s' already processed or removed",
					WID, meta.EventSHA256, et,
				)
			}
		} else {
			cmn.DebugMsg(
				cmn.DbgLvlError,
				"Events Notification Processing worker `%d` failed to fetch event '%s' of type '%s': %v",
				WID, meta.EventSHA256, meta.EventType, err,
			)
		}
		return
	}

	// Step 4: if we have an events bus publish the event ont he bus:
	if GlobalEventBus != nil {
		GlobalEventBus.Publish(event)
	}

	// Step 5: Call handleNotification function on the client (if any)
	if handleNotification != nil {
		fullJSON, err := json.Marshal(event)
		if err != nil {
			cmn.DebugMsg(
				cmn.DbgLvlError,
				"Events Notification Processing worker `%d` failed to marshal full event '%s': %v",
				WID, meta.EventSHA256, err,
			)
			return
		}

		handleNotification(string(fullJSON))
	}
}

// GetEventBySHA256 retrieves an event from the database by its SHA256 hash.
func GetEventBySHA256(db *Handler, id string) (Event, error) {
	var (
		e       Event
		details []byte
	)

	err := (*db).QueryRow(`
        SELECT source_id, event_type, event_severity, event_timestamp, details
        FROM events
        WHERE event_sha256 = $1
    `, id).Scan(&e.SourceID, &e.Type, &e.Severity, &e.Timestamp, &details)

	if err != nil {
		return e, err
	}

	// Decode JSON details using the shared numerical compatibility policy.
	if len(details) > 0 {
		decoded, err := decodeEventDetailsJSON(details)
		if err != nil {
			return e, err
		}
		e.Details = decoded
	} else {
		e.Details = make(map[string]any)
	}

	e.ID = id
	return e, nil
}

func fetchEventWithRetry(db *Handler, id string, attempts int, delay time.Duration) (Event, error) {
	var evt Event
	var err error
	if attempts <= 0 {
		attempts = 5
	}

	for i := 0; i < attempts; i++ {
		evt, err = GetEventBySHA256(db, id)
		if err == nil {
			return evt, nil
		}

		if errors.Is(err, sql.ErrNoRows) {
			time.Sleep(delay)
			continue
		}

		return evt, err
	}
	return evt, err
}
