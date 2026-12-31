package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
)

const (
	maxEventAPIBodyBytes  = 1 << 20
	defaultEventListLimit = 100
	maxEventListLimit     = 1000
)

type eventListQuery struct {
	Limit  int `json:"limit" yaml:"limit" desc:"Maximum number of events to return (default 100, maximum 1000)."`
	Offset int `json:"offset" yaml:"offset" desc:"Number of matching events to skip (default 0)."`
}

var errEventBodyTooLarge = errors.New("request body too large")

func isEventBodyTooLarge(err error) bool {
	if err == nil {
		return false
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "request body too large") || strings.Contains(msg, "http: request body too large")
}

func decodeEventJSONBody(w http.ResponseWriter, r *http.Request, dst interface{}) error {
	if r == nil || r.Body == nil {
		return errors.New("request body is empty")
	}
	// Read the bounded body up front so an oversized trailing payload is
	// always classified as 413, even when a decoder would stop early on
	// syntax before consuming the full stream.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEventAPIBodyBytes))
	if err != nil {
		if isEventBodyTooLarge(err) {
			return errEventBodyTooLarge
		}
		return err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra interface{}
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("request body must contain one JSON object")
		}
		return err
	}
	return nil
}

func eventBodyErrorStatus(err error) int {
	if errors.Is(err, errEventBodyTooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

func isReservedEventType(eventType string) bool {
	t := strings.ToLower(strings.TrimSpace(eventType))
	if strings.HasPrefix(t, "crowler_heartbeat") {
		return true
	}
	switch t {
	case "system_event", "crowler_system_info", "new_agent", "new_plugin", "new_ruleset",
		"db_maintenance", "update_debug_level", "crowler_heartbeat":
		return true
	default:
		return false
	}
}

func isReservedEventAction(action string) bool {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "db_maintenance", "update_debug_level", "system_event":
		return true
	default:
		return false
	}
}

// reservedEventTypeSQLPredicate mirrors isReservedEventType for transactional
// bulk-event authorization checks. The values are fixed literals, not user
// input. LOWER/TRIM normalize legacy stored event types, and SUBSTR performs a
// literal prefix comparison so SQL LIKE does not treat underscores in
// "crowler_heartbeat" as wildcards (which would match ordinary types such as
// "crowlerXheartbeat" that the Go predicate does not reserve).
const reservedEventTypeSQLPredicate = `(SUBSTR(LOWER(TRIM(event_type)), 1, LENGTH('crowler_heartbeat')) = 'crowler_heartbeat' OR LOWER(TRIM(event_type)) IN ('system_event','crowler_system_info','new_agent','new_plugin','new_ruleset','db_maintenance','update_debug_level'))`

// requireEventScopeRequest enforces the Events operator scope at handler
// boundaries as defense in depth alongside route middleware. Auth-disabled
// deployments keep their trusted-network behavior.
func requireEventScopeRequest(w http.ResponseWriter, r *http.Request, scopes ...string) bool {
	if !auth.Enabled(config.Events.Auth) {
		return true
	}
	id, ok := auth.FromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	for _, got := range id.Scopes {
		for _, need := range scopes {
			if eventScopeMatches(strings.TrimSpace(got), need) {
				return true
			}
		}
	}
	http.Error(w, "forbidden", http.StatusForbidden)
	return false
}

func canWriteReservedControlEvents(r *http.Request) bool {
	if r == nil || !auth.Enabled(config.Events.Auth) {
		return false
	}
	id, ok := auth.FromContext(r.Context())
	if !ok {
		return false
	}
	for _, role := range id.Roles {
		switch strings.ToLower(strings.TrimSpace(role)) {
		case "admin", "superadmin":
			return true
		}
	}
	return false
}

func authorizeEventControlWrite(r *http.Request, eventType, action string) bool {
	if !isReservedEventType(eventType) && !isReservedEventAction(action) {
		return true
	}
	return canWriteReservedControlEvents(r)
}

func eventSelectForUpdateSuffix(dbms string) string {
	if strings.EqualFold(strings.TrimSpace(dbms), "postgres") || strings.EqualFold(strings.TrimSpace(dbms), "mysql") {
		return " FOR UPDATE"
	}
	return ""
}

func eventRequestParameter(r *http.Request, key string) string {
	value, _ := eventRequestParameterChecked(r, key)
	return value
}

// eventRequestParameterChecked reads an identifier from the query string or
// bounded POST body and restores the body for the subsequent JSON decode.
// Oversized bodies are reported explicitly so callers return HTTP 413 rather
// than misreporting a missing parameter.
func eventRequestParameterChecked(r *http.Request, key string) (string, error) {
	if r == nil || r.URL == nil {
		return "", nil
	}
	queryValue := strings.TrimSpace(r.URL.Query().Get(key))
	if r.Body == nil {
		return queryValue, nil
	}
	// Always bound and restore any request body, even when the identifier is
	// supplied in the query string, so oversized mutation bodies consistently
	// produce HTTP 413 on every event endpoint.
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxEventAPIBodyBytes+1))
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if err != nil {
		if isEventBodyTooLarge(err) {
			return "", errEventBodyTooLarge
		}
		return "", err
	}
	if len(raw) > maxEventAPIBodyBytes {
		return "", errEventBodyTooLarge
	}
	if queryValue != "" {
		return queryValue, nil
	}
	if len(raw) == 0 {
		return "", nil
	}
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.Contains(contentType, "application/x-www-form-urlencoded") {
		if values, err := url.ParseQuery(string(raw)); err == nil {
			return strings.TrimSpace(values.Get(key)), nil
		}
		return "", nil
	}
	if strings.Contains(contentType, "application/json") {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err == nil {
			if rawValue, ok := payload[key]; ok {
				var value string
				if err := json.Unmarshal(rawValue, &value); err == nil {
					return strings.TrimSpace(value), nil
				}
			}
		}
	}
	return "", nil
}
func parseEventListPagination(r *http.Request) (int, int, error) {
	limit := defaultEventListLimit
	offset := 0
	if values := r.URL.Query(); values.Has("limit") {
		raw := strings.TrimSpace(values.Get("limit"))
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			return 0, 0, errors.New("invalid limit")
		}
		if parsed > maxEventListLimit {
			parsed = maxEventListLimit
		}
		limit = parsed
	}
	if values := r.URL.Query(); values.Has("offset") {
		raw := strings.TrimSpace(values.Get("offset"))
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			return 0, 0, errors.New("invalid offset")
		}
		offset = parsed
	}
	return limit, offset, nil
}
