// Package main (events) implements the CROWler Events Handler engine.
package main

// Path: services/events/helpers.go

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

// Heartbeat Coordinator: one active heartbeat at a time.
var heartbeatMu sync.Mutex
var activeHeartbeat *HeartbeatState

// createHeartbeatEvent is shared by heartbeat requests and responses. Keeping
// persistence behind this seam lets focused tests inspect the event without a database.
var createHeartbeatEvent = cdb.CreateEventWithRetries

var durationUnits = map[string]time.Duration{
	"s":       time.Second,
	"sec":     time.Second,
	"secs":    time.Second,
	"second":  time.Second,
	"seconds": time.Second,
	"m":       time.Minute,
	"min":     time.Minute,
	"mins":    time.Minute,
	"minute":  time.Minute,
	"minutes": time.Minute,
	"h":       time.Hour,
	"hr":      time.Hour,
	"hrs":     time.Hour,
	"hour":    time.Hour,
	"hours":   time.Hour,
	"d":       24 * time.Hour,
	"day":     24 * time.Hour,
	"days":    24 * time.Hour,
}

// handleErrorAndRespond encapsulates common error handling and JSON response logic.
func handleErrorAndRespond(w http.ResponseWriter, err error, results interface{}, errMsg string, errCode int, successCode int) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug3, errMsg+"%v", err)
		// escape " in the error message
		errMsg = strings.ReplaceAll(err.Error(), "\"", "\\\"")
		// Encapsulate the error message in a JSON string
		//results := "{\n  \"error\": \"" + errMsg + "\"\n}"
		results := cmn.StdAPIError{
			ErrCode: errCode,
			Err:     errMsg,
			Message: "An error occurred while processing your request.",
		}
		//http.Error(w, results, errCode)
		w.WriteHeader(errCode)
		if err := json.NewEncoder(w).Encode(results); err != nil {
			// Log the error and send a generic error message to the client
			cmn.DebugMsg(cmn.DbgLvlDebug3, "Error encoding JSON error response: %v", err)
			fallbackResponse := cmn.StdAPIError{
				ErrCode: http.StatusInternalServerError,
				Err:     "Internal Server Error",
				Message: "An error occurred while processing your request.",
			}
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(fallbackResponse)
		}
		return
	}
	w.WriteHeader(successCode) // Explicitly set the success status code
	if err := json.NewEncoder(w).Encode(results); err != nil {
		// Log the error and send a generic error message to the client
		cmn.DebugMsg(cmn.DbgLvlDebug3, "Error encoding JSON response: %v", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

// Heartbeat helpers

func startHeartbeatLoop(db *cdb.Handler, config cfg.Config) {
	interval := parseDuration(config.Events.HeartbeatInterval)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		<-ticker.C
		startHeartbeat(db, config)
	}
}

func startHeartbeat(db *cdb.Handler, config cfg.Config) {
	const heartbeatDefaultRespTimeout = 15 * time.Second
	heartbeatMu.Lock()
	if activeHeartbeat != nil {
		heartbeatMu.Unlock()
		return // still waiting for previous heartbeat
	}

	hbType := "crowler_heartbeat"
	now := time.Now()

	var eventResponseTimeout time.Duration
	if strings.TrimSpace(config.Events.HeartbeatTimeout) == "" {
		eventResponseTimeout = heartbeatDefaultRespTimeout
	} else {
		eventResponseTimeout = parseDuration(config.Events.HeartbeatTimeout)
		// Empty or invalid → 0 or negative
		if eventResponseTimeout <= 0 {
			eventResponseTimeout = heartbeatDefaultRespTimeout
		}

		// Minimum 5 seconds
		if eventResponseTimeout < time.Second*5 {
			eventResponseTimeout = heartbeatDefaultRespTimeout
		}
	}

	state := &HeartbeatState{
		SentAt:    now,
		Timeout:   eventResponseTimeout,
		Responses: make(map[cdb.FleetMember]cdb.Event),
		DoneChan:  make(chan struct{}),
	}
	activeHeartbeat = state
	heartbeatMu.Unlock()

	// Create heartbeat event
	event := cdb.Event{
		Action:        "",
		SourceID:      0,
		Type:          hbType,
		Severity:      "crowler_system_info",
		Timestamp:     now.Format(time.RFC3339),
		CreatedAt:     now.Format(time.RFC3339),
		LastUpdatedAt: now.Format(time.RFC3339),
		ExpiresAt:     now.Add(eventResponseTimeout).Format(time.RFC3339),
		Details: map[string]interface{}{
			"origin_type": "events-manager",
			"origin_name": cmn.GetMicroServiceName(),
			"origin_time": now.Format(time.RFC3339),
			"type":        "heartbeat_request",
		},
	}

	uid, err := createHeartbeatEvent(db, event)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "HEARTBEAT: failed to create event: %v", err)
		heartbeatMu.Lock()
		activeHeartbeat = nil
		heartbeatMu.Unlock()
		return
	}

	state.ParentID = uid

	// Start timeout watcher
	go heartbeatTimeoutWatcher(db, state)
}

// respondToHeartbeat persists this instance's response to an incoming
// heartbeat. Master selection deliberately belongs to the caller so any
// instance that receives a heartbeat notification can use this responder.
func respondToHeartbeat(db *cdb.Handler, heartbeat cdb.Event) (string, error) {
	if strings.ToLower(strings.TrimSpace(heartbeat.Type)) != "crowler_heartbeat" {
		return "", fmt.Errorf("cannot respond to event type %q", heartbeat.Type)
	}
	if strings.TrimSpace(heartbeat.ID) == "" {
		return "", fmt.Errorf("cannot respond to heartbeat without an event ID")
	}

	now := time.Now().Format(time.RFC3339)
	response := cdb.Event{
		Type:          "crowler_heartbeat_response",
		Severity:      "crowler_system_info",
		Timestamp:     now,
		CreatedAt:     now,
		LastUpdatedAt: now,
		Details: map[string]interface{}{
			"parent_event_id": heartbeat.ID,
			"origin_type":     "crowler-events",
			"origin_name":     cmn.GetMicroServiceName(),
			"origin_time":     now,
			"status":          "ok",
			"type":            "heartbeat_response",
		},
	}

	return createHeartbeatEvent(db, response)
}

func heartbeatTimeoutWatcher(db *cdb.Handler, state *HeartbeatState) {
	time.Sleep(state.Timeout)

	heartbeatMu.Lock()
	if activeHeartbeat != state {
		heartbeatMu.Unlock()
		return
	}

	// Detach an immutable snapshot before logging, maintenance analysis, and DB
	// persistence. Once detached, late responses cannot mutate this round.
	finalized := &HeartbeatState{ParentID: state.ParentID, SentAt: state.SentAt, Timeout: state.Timeout,
		Responses: make(map[cdb.FleetMember]cdb.Event, len(state.Responses))}
	for identity, response := range state.Responses {
		finalized.Responses[identity] = response
	}
	activeHeartbeat = nil
	heartbeatMu.Unlock()

	// Produce reports and cleanup now.
	report := finishHeartbeatState(finalized)
	if config.Events.HeartbeatLog {
		logHeartbeatReport(report)
	}
	persistFleetDBHeartbeatReport(db, finalized)

	// Delete events (parent + responses)
	// cleanupHeartbeatEvents(db, state.ParentID) // no longer needed, we have a janitor routine now

}

// Called from processEvent() BEFORE plugin/agent routing.
func maybeHandleHeartbeatResponse(event cdb.Event) bool {
	heartbeatMu.Lock()
	defer heartbeatMu.Unlock()

	if activeHeartbeat == nil {
		return false
	}

	// Only capture "crowler_heartbeat_response"
	if strings.ToLower(strings.TrimSpace(event.Type)) != "crowler_heartbeat_response" {
		return false
	}

	// Must contain correct parent_event_id
	parent, ok := event.Details["parent_event_id"].(string)
	if !ok {
		return false
	}

	if parent != activeHeartbeat.ParentID {
		return false
	}

	// The tuple is the identity. Malformed responses retain a synthetic tuple
	// for raw reporting, but normalization excludes them from the DB census.
	originType, typeOK := event.Details["origin_type"].(string)
	originName, nameOK := event.Details["origin_name"].(string)
	responder := cdb.FleetMember{OriginType: strings.ToLower(strings.TrimSpace(originType)), OriginName: strings.TrimSpace(originName)}
	if !typeOK || !nameOK || responder.OriginType == "" || responder.OriginName == "" {
		responder = cdb.FleetMember{OriginType: "unknown", OriginName: fmt.Sprintf("src-%s", event.ID)}
	}

	activeHeartbeat.Responses[responder] = event

	return true // consumed
}

func finishHeartbeatState(state *HeartbeatState) HeartbeatReport {
	res := make([]cdb.Event, 0, len(state.Responses))
	names := make([]cdb.FleetMember, 0, len(state.Responses))

	const running = "running"

	for k := range state.Responses {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool {
		if names[i].OriginType != names[j].OriginType {
			return names[i].OriginType < names[j].OriginType
		}
		return names[i].OriginName < names[j].OriginName
	})
	for _, identity := range names {
		res = append(res, state.Responses[identity])
	}

	// Update the active_fleet_nodes metric
	mActiveFleetNodes.Set(float64(len(state.Responses)))

	// Determine whether all nodes are idle
	allIdle := true

	cmn.DebugMsg(cmn.DbgLvlDebug3, "HEARTBEAT ANALYSIS: Analyzing %d responses for idleness...", len(state.Responses))

	for _, evt := range state.Responses {
		statusRaw, ok := evt.Details["pipeline_status"]
		if !ok {
			continue
		}

		arr, ok := statusRaw.([]interface{})
		if !ok {
			continue
		}

		if len(arr) == 0 {
			// empty = idle
			continue
		}

		// If any pipeline entry is active, the fleet is NOT idle
		for _, elem := range arr {
			obj, ok := elem.(map[string]any)
			if !ok {
				continue
			}

			ps, _ := obj["pipeline_status"].(string)
			ps = strings.ToLower(strings.TrimSpace(ps))

			crawling, _ := obj["crawling_status"].(string)
			crawling = strings.ToLower(strings.TrimSpace(crawling))

			netinfo, _ := obj["netinfo_status"].(string)
			netinfo = strings.ToLower(strings.TrimSpace(netinfo))

			httpinfo, _ := obj["httpinfo_status"].(string)
			httpinfo = strings.ToLower(strings.TrimSpace(httpinfo))

			cmn.DebugMsg(cmn.DbgLvlDebug4, "HEARTBEAT ANALYSIS: PipelineStatus='%s', CrawlingStatus='%s', NetInfoStatus='%s', HTTPInfoStatus='%s'", ps, crawling, netinfo, httpinfo)

			// If any subsystem is running we are not idle
			if (ps == running) || (crawling == running) || (netinfo == running) || (httpinfo == running) {
				allIdle = false
				break
			}
		}
	}

	if allIdle {
		// Check if we are the main instance of events manager
		instance := strings.ToLower(strings.TrimSpace(cmn.GetMicroServiceName()))
		if instance == config.Events.MasterEventsManager {
			// yes we are the main instance
			if canScheduleDBMaintenance() {
				cmn.DebugMsg(cmn.DbgLvlInfo, "HEARTBEAT ANALYSIS: Entire fleet appears idle, scheduling DB optimization...")

				// build an internal event to request DB maintenance
				maintenanceEvent := cdb.Event{
					Action:    sysEventDBMaintenance,
					Type:      eventTypeSystem,
					Severity:  "low",
					Timestamp: time.Now().Format(time.RFC3339),
					Details: map[string]interface{}{
						"action": sysEventDBMaintenance,
						"reason": "all_fleet_idle",
						"time":   time.Now().Format(time.RFC3339),
					},
				}

				// schedule internal event asynchronously
				go func(ev cdb.Event) {
					_, err := cdb.CreateEventWithRetries(&dbHandler, ev)
					if err != nil {
						cmn.DebugMsg(cmn.DbgLvlError, "Failed to create DB maintenance event: %v", err)
					}
				}(maintenanceEvent)
			}
		}
	}

	return HeartbeatReport{
		ParentID:   state.ParentID,
		Total:      len(res),
		Responders: names,
		Raw:        res,
	}
}

func persistFleetDBHeartbeatReport(db *cdb.Handler, state *HeartbeatState) {
	members := make([]cdb.FleetMember, 0, len(state.Responses))
	for identity := range state.Responses {
		members = append(members, identity)
	}
	allocation := cdb.AllocateFleetDBConnections(cdb.ResolveEffectiveMaxOpenConnections(config), members)
	now := time.Now().UTC()
	report := cdb.FleetDBHeartbeatReport{
		SchemaVersion: "1", ParentEventID: state.ParentID, GeneratedAt: now,
		EffectiveMaxOpen: allocation.EffectiveMaxOpen, ReservedConnections: allocation.ReservedConnections,
		UsableConnections: allocation.UsableConnections, MemberCount: allocation.MemberCount,
		AllocationCount: len(allocation.Members), Members: allocation.Members,
		Valid: allocation.Valid, Reason: allocation.Reason,
	}
	detailsBytes, _ := json.Marshal(report)
	details := make(map[string]interface{})
	_ = json.Unmarshal(detailsBytes, &details)
	event := cdb.Event{Type: "crowler_heartbeat_report", Severity: "crowler_system_info",
		Timestamp: now.Format(time.RFC3339), CreatedAt: now.Format(time.RFC3339), LastUpdatedAt: now.Format(time.RFC3339), Details: details}
	if _, err := createHeartbeatEvent(db, event); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "HEARTBEAT: failed to persist allocation report: %v", err)
	}
}

func canScheduleDBMaintenance() bool {
	// Check if we have an interval
	if strings.TrimSpace(config.Events.SysDBMaintenance) == "" {
		return false
	}

	// Get schedule time from config
	interval := parseDuration(config.Events.SysDBMaintenance)

	// Never schedule if last run was less than 1 hour ago
	if !lastDBMaintenance.IsZero() {
		if time.Since(lastDBMaintenance) < interval {
			return false
		}
	}

	// OK to schedule
	lastDBMaintenance = time.Now()
	return true
}

func logHeartbeatReport(r HeartbeatReport) {
	b, _ := json.MarshalIndent(r, "", "  ")
	cmn.DebugMsg(cmn.DbgLvlInfo, "HEARTBEAT REPORT:\n%s\n", string(b))
}

func cleanupHeartbeatEvents(db *cdb.Handler, parentID string) {
	_, err := (*db).Exec(`
		DELETE FROM Events
		WHERE event_sha256 = $1
		   OR details->>'parent_event_id' = $1
	`, parentID)

	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "HEARTBEAT cleanup error: %v", err)
	}
}

func parseDuration(s string) time.Duration {
	s = strings.TrimSpace(strings.ToLower(s))

	// First try the native Go parser ("1h30m")
	if d, err := time.ParseDuration(s); err == nil {
		return d
	}

	parts := strings.Fields(s)
	if len(parts) == 0 {
		return time.Minute
	}

	var total time.Duration

	i := 0
	for i < len(parts) {
		// Expect "<number> <unit>"
		if i+1 >= len(parts) {
			break
		}

		nStr := parts[i]
		uStr := parts[i+1]

		n, err := strconv.ParseFloat(nStr, 64)
		if err != nil {
			i++
			continue
		}

		unit, ok := durationUnits[uStr]
		if !ok {
			i++
			continue
		}

		total += time.Duration(n * float64(unit))
		i += 2
	}

	if total == 0 {
		return time.Minute
	}

	return total
}
