package main

import (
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

func decodeEventJSONBody(w http.ResponseWriter, r *http.Request, dst interface{}) error {
	if r == nil || r.Body == nil {
		return errors.New("request body is empty")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxEventAPIBodyBytes)
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) || strings.Contains(strings.ToLower(err.Error()), "request body too large") {
			return errEventBodyTooLarge
		}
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

func authorizeEventControlWrite(r *http.Request, eventType, action string) bool {
	if !isReservedEventType(eventType) && !isReservedEventAction(action) {
		return true
	}
	if !auth.Enabled(config.Events.Auth) {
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

func eventRequestParameter(r *http.Request, key string) string {
	if value := strings.TrimSpace(r.URL.Query().Get(key)); value != "" {
		return value
	}
	if r.Method != http.MethodPost || r.Body == nil {
		return ""
	}
	contentType := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxEventAPIBodyBytes+1))
	_ = r.Body.Close()
	r.Body = io.NopCloser(strings.NewReader(string(raw)))
	if err != nil || len(raw) > maxEventAPIBodyBytes {
		return ""
	}
	if strings.Contains(contentType, "application/x-www-form-urlencoded") {
		if values, err := url.ParseQuery(string(raw)); err == nil {
			return strings.TrimSpace(values.Get(key))
		}
		return ""
	}
	if strings.Contains(contentType, "application/json") {
		var payload map[string]interface{}
		if err := json.Unmarshal(raw, &payload); err == nil {
			if value, ok := payload[key].(string); ok {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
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
