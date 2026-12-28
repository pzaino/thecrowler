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

// Package main (API) implements the API server for the Crowler search engine.
package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	infoseeddiag "github.com/pzaino/thecrowler/v2/pkg/infoseed"
	search "github.com/pzaino/thecrowler/v2/pkg/search"
)

var errInvalidSourceConfig = errors.New("invalid source configuration")

// errInvalidSourceRequest marks malformed update payloads that the client can
// fix (for example an explicitly supplied empty url); the HTTP layer maps it
// to a 4xx response instead of a 500.
var errInvalidSourceRequest = errors.New("invalid source request")

func isSourceConfigValidationError(err error) bool {
	return errors.Is(err, errInvalidSourceConfig)
}

func isSourceRequestValidationError(err error) bool {
	return errors.Is(err, errInvalidSourceRequest)
}

const (
	errFailedToInitializeDBHandler = "Failed to initialize database handler"
	errFailedToConnectToDB         = "Error connecting to the database"
	errFailedToStartTransaction    = "Failed to start transaction"
	errFailedToCommitTransaction   = "Failed to commit transaction"

	infoAllSourcesStatus    = "All Sources status"
	infoAllInformationSeeds = "All Information Seeds"
	//infoSourceStatus     = "Source status"
	infoSourceRemoved = "Source and related data removed successfully"
)

func performAddInformationSeed(query string, qType int, db *cdb.Handler) (InformationSeedResponse, error) {
	return performAddInformationSeedContext(context.Background(), query, qType, db)
}

func performAddInformationSeedContext(ctx context.Context, query string, qType int, db *cdb.Handler) (InformationSeedResponse, error) {
	return performAddInformationSeedForAccessContext(ctx, query, qType, db, sourceMutationAccess{})
}

func performAddInformationSeedForAccessContext(ctx context.Context, query string, qType int, db *cdb.Handler, access sourceMutationAccess) (InformationSeedResponse, error) {
	var params informationSeedAddRequest
	if qType == getQuery {
		params.InformationSeed = strings.TrimSpace(query)
	} else {
		if err := rejectInformationSeedRequestCredentials([]byte(query)); err != nil {
			return InformationSeedResponse{Message: "Provider credentials are not accepted in information seed requests"}, err
		}
		if err := json.Unmarshal([]byte(query), &params); err != nil {
			return InformationSeedResponse{Message: "Invalid information seed request"}, fmt.Errorf("invalid JSON: %w", err)
		}
	}

	configRaw, err := marshalInformationSeedRequestConfig(params.Config)
	if err != nil {
		return InformationSeedResponse{Message: "Invalid information seed config"}, err
	}
	if err := validateInformationSeedConfig(configRaw); err != nil {
		return InformationSeedResponse{Message: "Invalid information seed config"}, err
	}

	params.InformationSeed = strings.TrimSpace(params.InformationSeed)
	if params.InformationSeed == "" {
		return InformationSeedResponse{Message: "Information seed text is required"}, fmt.Errorf("information_seed is required")
	}
	if params.UsrID == 0 && params.UserID != 0 {
		params.UsrID = params.UserID
	}
	if access.Authenticated {
		if !access.Admin && params.UsrID != 0 && params.UsrID != access.UserID {
			return InformationSeedResponse{Message: "Information seed owner is not authorized"}, errInformationSeedForbidden
		}
		params.UsrID = access.UserID
	}
	if params.Status == "" {
		params.Status = "new"
	}

	id, err := cdb.CreateInformationSeedAndNotify(ctx, db, &cdb.InformationSeed{
		CategoryID:      params.CategoryID,
		UsrID:           params.UsrID,
		InformationSeed: params.InformationSeed,
		Status:          params.Status,
		Priority:        params.Priority,
		Engine:          params.Engine,
		Disabled:        params.Disabled,
		Config:          configRaw,
	})
	if err != nil {
		return InformationSeedResponse{Message: "Failed to add information seed"}, err
	}

	row, err := informationSeedRowByIDContext(ctx, db, id)
	if err != nil {
		return InformationSeedResponse{Message: "Failed to load added information seed"}, err
	}
	resp := InformationSeedResponse{Message: "Information seed added successfully", Item: row}
	if apiWSHub != nil {
		apiWSHub.Broadcast("information_seed.added", resp)
	}
	return resp, nil
}

func marshalInformationSeedRequestConfig(config *json.RawMessage) (*json.RawMessage, error) {
	return config, nil
}

func validateInformationSeedConfig(rawConfig *json.RawMessage) error {
	if rawConfig == nil {
		return nil
	}
	if len(*rawConfig) == 0 || !json.Valid(*rawConfig) {
		return fmt.Errorf("information seed config must be valid JSON")
	}
	var object map[string]interface{}
	if err := json.Unmarshal(*rawConfig, &object); err != nil {
		return fmt.Errorf("information seed config must be a JSON object: %w", err)
	}
	if object == nil {
		return fmt.Errorf("information seed config must be a JSON object")
	}
	var runConfig infoseeddiag.SeedRunConfig
	if err := json.Unmarshal(*rawConfig, &runConfig); err != nil {
		return fmt.Errorf("information seed config does not match runner schema: %w", err)
	}
	allowed := map[string]struct{}{}
	for _, provider := range configProviderAllowList() {
		allowed[strings.ToLower(strings.TrimSpace(provider))] = struct{}{}
	}
	configuredProviders := config.InformationSeed.Providers
	for _, provider := range runConfig.Providers {
		name := strings.ToLower(strings.TrimSpace(provider))
		if name == "" {
			return fmt.Errorf("information seed config providers must not contain empty names")
		}
		if len(allowed) > 0 {
			if _, ok := allowed[name]; !ok {
				return fmt.Errorf("information seed provider %q is not in the configured provider allow-list", name)
			}
		}
		if len(configuredProviders) > 0 {
			if _, ok := configuredProviders[name]; !ok {
				return fmt.Errorf("information seed provider %q is not configured", name)
			}
		}
	}
	return nil
}

func configProviderAllowList() []string {
	if len(config.InformationSeed.ProviderAllowList) > 0 {
		return config.InformationSeed.ProviderAllowList
	}
	providers := make([]string, 0, len(config.InformationSeed.Providers))
	for name := range config.InformationSeed.Providers {
		providers = append(providers, name)
	}
	return providers
}

func rejectInformationSeedRequestCredentials(raw []byte) error {
	var decoded interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil
	}
	if key, ok := containsCredentialKey(decoded); ok {
		return fmt.Errorf("provider credential field %q must be configured globally, not in request bodies", key)
	}
	return nil
}

func containsCredentialKey(value interface{}) (string, bool) {
	switch typed := value.(type) {
	case map[string]interface{}:
		for key, nested := range typed {
			if isInformationSeedCredentialKey(key) {
				return key, true
			}
			if nestedKey, ok := containsCredentialKey(nested); ok {
				return nestedKey, true
			}
		}
	case []interface{}:
		for _, nested := range typed {
			if nestedKey, ok := containsCredentialKey(nested); ok {
				return nestedKey, true
			}
		}
	}
	return "", false
}

func isInformationSeedCredentialKey(key string) bool {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "api_key", "api_id", "api_secret", "api_token", "token", "secret", "username", "password", "bearer_token", "access_token", "refresh_token", "client_secret":
		return true
	default:
		return false
	}
}

func performGetInformationSeedStatus(id uint64, db *cdb.Handler) (InformationSeedResponse, error) {
	return performGetInformationSeedStatusContext(context.Background(), id, db)
}

func performGetInformationSeedStatusContext(ctx context.Context, id uint64, db *cdb.Handler) (InformationSeedResponse, error) {
	row, err := informationSeedRowByIDContext(ctx, db, id)
	if err != nil {
		return InformationSeedResponse{Message: "Failed to get information seed status"}, err
	}
	return InformationSeedResponse{Message: "Information seed status", Item: row}, nil
}

func performListInformationSeeds(values url.Values, db *cdb.Handler) (InformationSeedListResponse, error) {
	return performListInformationSeedsContext(context.Background(), values, db)
}

func performListInformationSeedsContext(ctx context.Context, values url.Values, db *cdb.Handler) (InformationSeedListResponse, error) {
	filter, err := informationSeedFilterFromValues(values)
	if err != nil {
		return InformationSeedListResponse{Message: "Invalid information seed filters"}, err
	}
	seeds, err := cdb.ListInformationSeedsWithStatsContext(ctx, db, filter)
	if err != nil {
		return InformationSeedListResponse{Message: "Failed to list information seeds"}, err
	}

	items := make([]InformationSeedRow, 0, len(seeds))
	for _, seed := range seeds {
		items = append(items, informationSeedRowFromDB(seed.InformationSeed, seed.DiscoveredSourceCount))
	}

	return InformationSeedListResponse{Message: infoAllInformationSeeds, Items: items, Limit: filter.Limit, Offset: filter.Offset}, nil
}

func performListInformationSeedSources(seedID uint64, values url.Values, db *cdb.Handler) (InformationSeedLinkedSourceListResponse, error) {
	return performListInformationSeedSourcesContext(context.Background(), seedID, values, db)
}
func performListInformationSeedSourcesContext(ctx context.Context, seedID uint64, values url.Values, db *cdb.Handler) (InformationSeedLinkedSourceListResponse, error) {
	if _, err := cdb.GetInformationSeedByIDContext(ctx, db, seedID); err != nil {
		return InformationSeedLinkedSourceListResponse{Message: "Information seed not found", InformationSeedID: seedID}, err
	}
	pagination, err := informationSeedPaginationFromValues(values)
	if err != nil {
		return InformationSeedLinkedSourceListResponse{Message: "Invalid linked source filters", InformationSeedID: seedID}, err
	}
	linked, err := cdb.ListSourcesForInformationSeedContext(ctx, db, seedID, cdb.InformationSeedLinkedSourceFilter{Limit: pagination.Limit, Offset: pagination.Offset})
	if err != nil {
		return InformationSeedLinkedSourceListResponse{Message: "Failed to list linked information seed sources", InformationSeedID: seedID}, err
	}
	items := make([]InformationSeedLinkedSourceRow, 0, len(linked))
	for _, source := range linked {
		items = append(items, informationSeedLinkedSourceRowFromDB(source))
	}
	return InformationSeedLinkedSourceListResponse{Message: "Information seed linked sources", InformationSeedID: seedID, Items: items, Limit: pagination.Limit, Offset: pagination.Offset}, nil
}

func performListInformationSeedCandidateDecisions(seedID uint64, values url.Values, db *cdb.Handler) (InformationSeedCandidateListResponse, error) {
	return performListInformationSeedCandidateDecisionsContext(context.Background(), seedID, values, db)
}
func performListInformationSeedCandidateDecisionsContext(ctx context.Context, seedID uint64, values url.Values, db *cdb.Handler) (InformationSeedCandidateListResponse, error) {
	if _, err := cdb.GetInformationSeedByIDContext(ctx, db, seedID); err != nil {
		return InformationSeedCandidateListResponse{Message: "Information seed not found", InformationSeedID: seedID}, err
	}
	pagination, err := informationSeedPaginationFromValues(values)
	if err != nil {
		return InformationSeedCandidateListResponse{Message: "Invalid candidate decision filters", InformationSeedID: seedID}, err
	}
	candidates, err := cdb.ListInformationSeedCandidateDecisionsContext(ctx, db, seedID, cdb.InformationSeedCandidateFilter{Limit: pagination.Limit, Offset: pagination.Offset})
	if err != nil {
		return InformationSeedCandidateListResponse{Message: "Failed to list information seed candidate decisions", InformationSeedID: seedID}, err
	}
	items := make([]InformationSeedCandidateRow, 0, len(candidates))
	for _, candidate := range candidates {
		items = append(items, informationSeedCandidateRowFromDB(candidate))
	}
	return InformationSeedCandidateListResponse{Message: "Information seed candidate decisions", InformationSeedID: seedID, Items: items, Limit: pagination.Limit, Offset: pagination.Offset}, nil
}

func performGetInformationSeedDiagnostics(seedID uint64, db *cdb.Handler) (InformationSeedDiagnosticsResponse, error) {
	return performGetInformationSeedDiagnosticsContext(context.Background(), seedID, db)
}
func performGetInformationSeedDiagnosticsContext(ctx context.Context, seedID uint64, db *cdb.Handler) (InformationSeedDiagnosticsResponse, error) {
	if _, err := cdb.GetInformationSeedByIDContext(ctx, db, seedID); err != nil {
		return InformationSeedDiagnosticsResponse{Message: "Information seed not found", InformationSeedID: seedID, ProviderRequests: map[string]int{}, RejectionStages: map[string]map[string]int{}}, err
	}
	events, err := cdb.ListInformationSeedEventsContext(ctx, db, seedID, cdb.InformationSeedEventFilter{Limit: 25})
	if err != nil {
		return InformationSeedDiagnosticsResponse{Message: "Failed to load information seed diagnostics", InformationSeedID: seedID, ProviderRequests: map[string]int{}, RejectionStages: map[string]map[string]int{}}, err
	}
	resp := InformationSeedDiagnosticsResponse{
		Message:           "Information seed diagnostics",
		InformationSeedID: seedID,
		ProviderRequests:  map[string]int{},
		RejectionStages:   map[string]map[string]int{},
		ProviderFailures:  []map[string]interface{}{},
		PluginFailures:    []map[string]interface{}{},
		ErrorSummaries:    []string{},
	}
	for _, event := range events {
		details := redactedInformationSeedDetails(event.Details)
		if resp.LatestEventTimestamp == "" {
			resp.LatestEventTimestamp = event.Timestamp
		}
		if resp.RunID == "" {
			resp.RunID, _ = details["run_id"].(string)
		}
		if resp.RunAttempt == 0 {
			resp.RunAttempt = intFromDiagnostic(details["run_attempt"])
		}
		mergeProviderRequests(resp.ProviderRequests, details["provider_metrics"])
		if len(resp.RejectionStages) == 0 {
			resp.RejectionStages = diagnosticNestedIntMap(details["candidate_rejection_stages"])
		}
		resp.ProviderFailures = append(resp.ProviderFailures, diagnosticMapSlice(details["provider_failures"])...)
		resp.PluginFailures = append(resp.PluginFailures, diagnosticMapSlice(details["plugin_failures"])...)
		resp.ErrorSummaries = append(resp.ErrorSummaries, diagnosticStringSlice(details["error_summaries"])...)
	}
	return resp, nil
}

func redactedInformationSeedDetails(details map[string]interface{}) map[string]interface{} {
	redacted, ok := infoseeddiag.RedactDiagnosticValue(details).(map[string]interface{})
	if !ok || redacted == nil {
		return map[string]interface{}{}
	}
	return redacted
}

func mergeProviderRequests(dst map[string]int, raw interface{}) {
	metrics := diagnosticNestedIntMap(raw)
	for provider, providerMetrics := range metrics {
		if requests := providerMetrics["requests"]; requests > dst[provider] {
			dst[provider] = requests
		}
	}
}

func diagnosticNestedIntMap(raw interface{}) map[string]map[string]int {
	result := map[string]map[string]int{}
	outer, ok := raw.(map[string]interface{})
	if !ok {
		return result
	}
	for key, value := range outer {
		inner := map[string]int{}
		switch typed := value.(type) {
		case map[string]interface{}:
			for innerKey, innerValue := range typed {
				inner[innerKey] = intFromDiagnostic(innerValue)
			}
		case map[string]int:
			for innerKey, innerValue := range typed {
				inner[innerKey] = innerValue
			}
		}
		if len(inner) > 0 {
			result[key] = inner
		}
	}
	return result
}

func diagnosticMapSlice(raw interface{}) []map[string]interface{} {
	items := []map[string]interface{}{}
	slice, ok := raw.([]interface{})
	if !ok {
		return items
	}
	for _, item := range slice {
		if mapped, ok := item.(map[string]interface{}); ok {
			items = append(items, redactedInformationSeedDetails(mapped))
		}
	}
	return items
}

func diagnosticStringSlice(raw interface{}) []string {
	items := []string{}
	slice, ok := raw.([]interface{})
	if !ok {
		return items
	}
	for _, item := range slice {
		if value, ok := item.(string); ok {
			items = append(items, infoseeddiag.RedactDiagnosticString(value))
		}
	}
	return items
}

func intFromDiagnostic(raw interface{}) int {
	switch typed := raw.(type) {
	case int:
		return typed
	case int64:
		return int(typed)
	case float64:
		return int(typed)
	case json.Number:
		value, _ := typed.Int64()
		return int(value)
	default:
		return 0
	}
}

func performRetryInformationSeed(query string, db *cdb.Handler) (InformationSeedResponse, error) {
	return performRetryInformationSeedContext(context.Background(), query, db)
}
func performRetryInformationSeedContext(ctx context.Context, query string, db *cdb.Handler) (InformationSeedResponse, error) {
	return performRetryInformationSeedForAccessContext(ctx, query, db, sourceMutationAccess{})
}

func performRetryInformationSeedForAccessContext(ctx context.Context, query string, db *cdb.Handler, access sourceMutationAccess) (InformationSeedResponse, error) {
	id, err := parseInformationSeedIDFromJSON(query)
	if err != nil {
		return InformationSeedResponse{Message: "Invalid information seed retry request"}, err
	}
	if _, err := loadAuthorizedInformationSeedContext(ctx, db, id, access); err != nil {
		return InformationSeedResponse{Message: "Information seed retry is not authorized"}, err
	}
	return performRerunInformationSeedByIDContext(ctx, id, db)
}

func performRerunInformationSeedByID(id uint64, db *cdb.Handler) (InformationSeedResponse, error) {
	return performRerunInformationSeedByIDContext(context.Background(), id, db)
}
func performRerunInformationSeedByIDContext(ctx context.Context, id uint64, db *cdb.Handler) (InformationSeedResponse, error) {
	if err := cdb.RerunInformationSeedContext(ctx, db, id); err != nil {
		return InformationSeedResponse{Message: "Failed to rerun information seed"}, err
	}
	row, err := informationSeedRowByIDContext(ctx, db, id)
	if err != nil {
		return InformationSeedResponse{Message: "Failed to load rerun information seed"}, err
	}
	return InformationSeedResponse{Message: "Information seed queued for rerun", Item: row}, nil
}

func performDisableInformationSeed(query string, db *cdb.Handler) (InformationSeedResponse, error) {
	return performDisableInformationSeedContext(context.Background(), query, db)
}
func performDisableInformationSeedContext(ctx context.Context, query string, db *cdb.Handler) (InformationSeedResponse, error) {
	return performDisableInformationSeedForAccessContext(ctx, query, db, sourceMutationAccess{})
}

func performDisableInformationSeedForAccessContext(ctx context.Context, query string, db *cdb.Handler, access sourceMutationAccess) (InformationSeedResponse, error) {
	id, err := parseInformationSeedIDFromJSON(query)
	if err != nil {
		return InformationSeedResponse{Message: "Invalid information seed disable request"}, err
	}
	if _, err := loadAuthorizedInformationSeedContext(ctx, db, id, access); err != nil {
		return InformationSeedResponse{Message: "Information seed disable is not authorized"}, err
	}
	return performDisableInformationSeedByIDContext(ctx, id, db)
}

func performDisableInformationSeedByID(id uint64, db *cdb.Handler) (InformationSeedResponse, error) {
	return performDisableInformationSeedByIDContext(context.Background(), id, db)
}
func performDisableInformationSeedByIDContext(ctx context.Context, id uint64, db *cdb.Handler) (InformationSeedResponse, error) {
	if err := cdb.DisableInformationSeedContext(ctx, db, id); err != nil {
		return InformationSeedResponse{Message: "Failed to disable information seed"}, err
	}
	row, err := informationSeedRowByIDContext(ctx, db, id)
	if err != nil {
		return InformationSeedResponse{Message: "Failed to load disabled information seed"}, err
	}
	return InformationSeedResponse{Message: "Information seed disabled", Item: row}, nil
}

func performEnableInformationSeedByID(id uint64, query string, db *cdb.Handler) (InformationSeedResponse, error) {
	return performEnableInformationSeedByIDContext(context.Background(), id, query, db)
}
func performEnableInformationSeedByIDContext(ctx context.Context, id uint64, query string, db *cdb.Handler) (InformationSeedResponse, error) {
	queuePending, err := parseInformationSeedEnableQueuePending(query)
	if err != nil {
		return InformationSeedResponse{Message: "Invalid information seed enable request"}, err
	}
	if err := cdb.EnableInformationSeedContext(ctx, db, id, queuePending); err != nil {
		return InformationSeedResponse{Message: "Failed to enable information seed"}, err
	}
	row, err := informationSeedRowByIDContext(ctx, db, id)
	if err != nil {
		return InformationSeedResponse{Message: "Failed to load enabled information seed"}, err
	}
	return InformationSeedResponse{Message: "Information seed enabled", Item: row}, nil
}

func performListInformationSeedEvents(seedID uint64, values url.Values, db *cdb.Handler) (InformationSeedEventListResponse, error) {
	return performListInformationSeedEventsContext(context.Background(), seedID, values, db)
}
func performListInformationSeedEventsContext(ctx context.Context, seedID uint64, values url.Values, db *cdb.Handler) (InformationSeedEventListResponse, error) {
	if _, err := cdb.GetInformationSeedByIDContext(ctx, db, seedID); err != nil {
		return InformationSeedEventListResponse{Message: "Information seed not found", InformationSeedID: seedID}, err
	}
	pagination, err := informationSeedPaginationFromValues(values)
	if err != nil {
		return InformationSeedEventListResponse{Message: "Invalid information seed event filters", InformationSeedID: seedID}, err
	}
	events, err := cdb.ListInformationSeedEventsContext(ctx, db, seedID, cdb.InformationSeedEventFilter{Limit: pagination.Limit, Offset: pagination.Offset})
	if err != nil {
		return InformationSeedEventListResponse{Message: "Failed to list information seed events", InformationSeedID: seedID}, err
	}
	items := make([]InformationSeedEventRow, 0, len(events))
	for _, event := range events {
		items = append(items, informationSeedEventRowFromDB(event))
	}
	return InformationSeedEventListResponse{Message: "Information seed discovery events", InformationSeedID: seedID, Items: items, Limit: pagination.Limit, Offset: pagination.Offset}, nil
}

type informationSeedPagination struct {
	Limit  int
	Offset int
}

func informationSeedFilterFromValues(values url.Values) (cdb.InformationSeedFilter, error) {
	pagination, err := informationSeedPaginationFromValues(values)
	if err != nil {
		return cdb.InformationSeedFilter{}, err
	}
	filter := cdb.InformationSeedFilter{Limit: pagination.Limit, Offset: pagination.Offset}
	filter.Status = strings.TrimSpace(values.Get("status"))
	filter.Priority = strings.TrimSpace(values.Get("priority"))
	if values.Has("disabled") {
		disabled, err := strconv.ParseBool(values.Get("disabled"))
		if err != nil {
			return cdb.InformationSeedFilter{}, fmt.Errorf("disabled must be a boolean")
		}
		filter.Disabled = &disabled
	}
	if values.Has("category") || values.Has("category_id") {
		value := values.Get("category_id")
		if value == "" {
			value = values.Get("category")
		}
		id, err := parseNonNegativeUint(value, "category")
		if err != nil {
			return cdb.InformationSeedFilter{}, err
		}
		filter.CategoryID = &id
	}
	if values.Has("user") || values.Has("user_id") || values.Has("usr_id") {
		value := values.Get("usr_id")
		if value == "" {
			value = values.Get("user_id")
		}
		if value == "" {
			value = values.Get("user")
		}
		id, err := parseNonNegativeUint(value, "user")
		if err != nil {
			return cdb.InformationSeedFilter{}, err
		}
		filter.UsrID = &id
	}
	return filter, nil
}

func informationSeedPaginationFromValues(values url.Values) (informationSeedPagination, error) {
	const defaultLimit = 100
	const maxLimit = 500
	limit := defaultLimit
	if values.Has("limit") {
		parsed, err := strconv.Atoi(values.Get("limit"))
		if err != nil || parsed < 0 {
			return informationSeedPagination{}, fmt.Errorf("limit must be a non-negative integer")
		}
		if parsed > maxLimit {
			return informationSeedPagination{}, fmt.Errorf("limit must be less than or equal to %d", maxLimit)
		}
		limit = parsed
	}
	offset := 0
	if values.Has("offset") {
		parsed, err := strconv.Atoi(values.Get("offset"))
		if err != nil || parsed < 0 {
			return informationSeedPagination{}, fmt.Errorf("offset must be a non-negative integer")
		}
		offset = parsed
	}
	return informationSeedPagination{Limit: limit, Offset: offset}, nil
}

func parseNonNegativeUint(value, name string) (uint64, error) {
	parsed, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return parsed, nil
}

func parseInformationSeedIDFromJSON(query string) (uint64, error) {
	var req informationSeedIDRequest
	if err := json.Unmarshal([]byte(query), &req); err != nil {
		return 0, fmt.Errorf("invalid JSON: %w", err)
	}
	if req.InformationSeedID == 0 {
		return 0, fmt.Errorf("information_seed_id is required")
	}
	return req.InformationSeedID, nil
}

func parseInformationSeedEnableQueuePending(query string) (bool, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return false, nil
	}
	var req informationSeedEnableRequest
	if err := json.Unmarshal([]byte(query), &req); err != nil {
		return false, fmt.Errorf("invalid JSON: %w", err)
	}
	return req.Pending || req.QueuePending, nil
}

func informationSeedRowByID(db *cdb.Handler, id uint64) (InformationSeedRow, error) {
	return informationSeedRowByIDContext(context.Background(), db, id)
}

func informationSeedRowByIDContext(ctx context.Context, db *cdb.Handler, id uint64) (InformationSeedRow, error) {
	seeds, err := cdb.ListInformationSeedsWithStatsContext(ctx, db, cdb.InformationSeedFilter{ID: id, Limit: 1})
	if err != nil {
		return InformationSeedRow{}, err
	}
	if len(seeds) == 0 {
		return InformationSeedRow{}, fmt.Errorf("no information seed found with ID %d", id)
	}
	return informationSeedRowFromDB(seeds[0].InformationSeed, seeds[0].DiscoveredSourceCount), nil
}

func informationSeedRowFromDB(seed cdb.InformationSeed, discoveredSourceCount uint64) InformationSeedRow {
	lastError := infoseeddiag.RedactDiagnosticString(nullStringString(seed.LastError))
	return InformationSeedRow{
		ID:                    seed.ID,
		CreatedAt:             nullTimeString(seed.CreatedAt),
		LastUpdatedAt:         nullTimeString(seed.LastUpdatedAt),
		CategoryID:            seed.CategoryID,
		UsrID:                 seed.UsrID,
		InformationSeed:       seed.InformationSeed,
		Status:                seed.Status,
		Priority:              seed.Priority,
		Engine:                seed.Engine,
		LastProcessedAt:       nullTimeString(seed.LastProcessedAt),
		HasError:              lastError != "" || seed.LastErrorAt.Valid,
		LastError:             lastError,
		LastErrorAt:           nullTimeString(seed.LastErrorAt),
		Disabled:              seed.Disabled,
		Attempts:              seed.Attempts,
		Config:                redactRawMessage(seed.Config),
		DiscoveredSourceCount: discoveredSourceCount,
	}
}

func informationSeedLinkedSourceRowFromDB(linked cdb.InformationSeedLinkedSource) InformationSeedLinkedSourceRow {
	return InformationSeedLinkedSourceRow{
		SourceID:                   linked.Source.ID,
		Priority:                   linked.Source.Priority,
		SubPriority:                linked.Source.SubPriority,
		CategoryID:                 linked.Source.CategoryID,
		Name:                       linked.Source.Name,
		UsrID:                      linked.Source.UsrID,
		URL:                        linked.Source.URL,
		Restricted:                 linked.Source.Restricted,
		Flags:                      linked.Source.Flags,
		Config:                     redactRawMessage(linked.Source.Config),
		Disabled:                   linked.Source.Disabled,
		SourceInformationSeedIndex: sourceInformationSeedIndexRowFromDB(linked.Index),
	}
}

func sourceInformationSeedIndexRowFromDB(index cdb.SourceInformationSeedIndex) SourceInformationSeedIndexRow {
	var rank *int
	if index.DiscoveryRank.Valid {
		value := int(index.DiscoveryRank.Int64)
		rank = &value
	}
	var score *float64
	if index.CandidateScore.Valid {
		value := index.CandidateScore.Float64
		score = &value
	}
	var metadata *json.RawMessage
	if index.DiscoveryMetadata.Valid {
		raw := json.RawMessage(index.DiscoveryMetadata.String)
		metadata = &raw
	}
	return SourceInformationSeedIndexRow{
		ID:                index.ID,
		SourceID:          index.SourceID,
		InformationSeedID: index.InformationSeedID,
		DiscoveryProvider: nullStringString(index.DiscoveryProvider),
		DiscoveryQuery:    nullStringString(index.DiscoveryQuery),
		DiscoveryRank:     rank,
		CandidateScore:    score,
		CandidateReason:   nullStringString(index.CandidateReason),
		DiscoveryMetadata: redactRawMessage(metadata),
		CreatedAt:         nullTimeString(index.CreatedAt),
		LastUpdatedAt:     nullTimeString(index.LastUpdatedAt),
	}
}

func informationSeedEventRowFromDB(event cdb.Event) InformationSeedEventRow {
	return InformationSeedEventRow{
		ID:        event.ID,
		SourceID:  event.SourceID,
		Type:      event.Type,
		Severity:  event.Severity,
		Timestamp: event.Timestamp,
		Details:   redactedInformationSeedDetails(event.Details),
	}
}

func informationSeedCandidateRowFromDB(candidate cdb.InformationSeedCandidate) InformationSeedCandidateRow {
	return InformationSeedCandidateRow{
		ID:                candidate.ID,
		InformationSeedID: candidate.InformationSeedID,
		NormalizedURL:     candidate.NormalizedURL,
		Host:              candidate.Host,
		Provider:          candidate.Provider,
		Query:             candidate.Query,
		Rank:              candidate.Rank,
		Score:             candidate.Score,
		DecisionStatus:    candidate.DecisionStatus,
		RejectionReason:   candidate.RejectionReason,
		Metadata:          redactRawMessage(candidate.Metadata),
		RunAttempt:        candidate.RunAttempt,
		CreatedAt:         nullTimeString(candidate.CreatedAt),
		LastUpdatedAt:     nullTimeString(candidate.LastUpdatedAt),
	}
}

func redactRawMessage(raw *json.RawMessage) *json.RawMessage {
	if raw == nil || len(*raw) == 0 {
		return raw
	}
	var decoded interface{}
	if err := json.Unmarshal(*raw, &decoded); err != nil {
		return raw
	}
	redacted := infoseeddiag.RedactDiagnosticValue(decoded)
	encoded, err := json.Marshal(redacted)
	if err != nil {
		return raw
	}
	msg := json.RawMessage(encoded)
	return &msg
}

func nullTimeString(value sql.NullTime) string {
	if !value.Valid {
		return ""
	}
	return value.Time.UTC().Format(time.RFC3339Nano)
}

func nullStringString(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return value.String
}

func performAddSource(query string, qType int, db *cdb.Handler) (AddSourceResponse, error) {
	return performAddSourceContext(context.Background(), query, qType, db)
}

func performAddSourceContext(ctx context.Context, query string, qType int, db *cdb.Handler) (AddSourceResponse, error) {
	var params addSourceRequest

	if qType == getQuery {
		// Simple GET-style request, only URL provided
		params.URL = cdb.NormalizeSourceURL(query)

		// Apply defaults
		params.Status = "pending"
		params.Restricted = 2
		params.Disabled = false
		params.Flags = 0
		params.CategoryID = 0
		params.UsrID = 0
		params.Config = cfg.SourceConfig{} // empty/default
	} else {
		// extract AddSource parameters from JSON
		if err := extractAddSourceParams(query, &params); err != nil {
			return AddSourceResponse{Message: "Invalid source request"}, err
		}

		params.URL = cdb.NormalizeSourceURL(params.URL)
		if params.URL == "" {
			return AddSourceResponse{Message: "Invalid URL"}, fmt.Errorf("invalid URL")
		}
	}

	identity, authenticated, err := resolveSourceMutationIdentity(ctx, *db)
	if err != nil {
		return AddSourceResponse{Message: "Source mutation is not authorized"}, err
	}

	// Validate & reformat config (same as your logic)
	if !params.Config.IsEmpty() {
		if err := validateAndReformatConfig(&params.Config); err != nil {
			return AddSourceResponse{Message: "Invalid config"}, err
		}
	}

	// Convert request into cdb.Source struct
	dbSource := cdb.Source{
		URL:         params.URL,              // from addSourceRequest.URL
		Name:        "",                      // console does not specify Name
		Priority:    params.Priority,         // Source Priority (string)
		SubPriority: params.SubPriority,      // Source SubPriority (int)
		CategoryID:  params.CategoryID,       // Source category ID (uint64)
		UsrID:       params.UsrID,            // Source user ID (uint64)
		Restricted:  uint(params.Restricted), // nolint:gosec // This is a controlled value // Restriction level (int --> uint)
		Disabled:    params.Disabled,         // bool (0 by default)
		Flags:       uint(params.Flags),      // nolint:gosec // This is a controlled value // Source flags (int --> uint)
		// Status is intentionally NOT set from console
	}

	var sourceID uint64
	var sourceUID string
	if authenticated {
		access, err := sourceMutationAccessFromIdentity(identity)
		if err != nil {
			return AddSourceResponse{Message: "Source mutation is not authorized"}, err
		}
		// The authenticated path performs the insert-or-authorize decision and
		// the source mutation in a single transaction. A caller-supplied usr_id
		// is never used here. The returned UID is read from the committed row.
		sourceID, sourceUID, _, err = cdb.UpsertAuthenticatedSourceWithIdentityContext(
			ctx, db, &dbSource, params.Config, access.UserID, access.Username, access.Admin,
		)
		if err != nil {
			return AddSourceResponse{Message: "Failed to add the source"}, sourceMutationError(err)
		}
	} else {
		// Legacy unauthenticated deployments retain the historical behavior,
		// including a request-supplied usr_id. Such ownership has no verified
		// provenance and is not eligible for agent scheduling. The UID comes
		// from the persisted row, not from the request-derived input.
		sourceID, sourceUID, err = cdb.CreateSourceWithIdentityContext(ctx, db, &dbSource, params.Config)
		if err != nil {
			return AddSourceResponse{Message: "Failed to add the source"}, err
		}
	}

	if sourceID == 0 || sourceUID == "" {
		return AddSourceResponse{Message: "Failed to add the source"}, fmt.Errorf("source insert returned no persisted identity")
	}
	msg := fmt.Sprintf("Website inserted successfully with ID: %d", sourceID)
	resp := AddSourceResponse{
		Message:   msg,
		SourceID:  sourceID,
		SourceUID: sourceUID,
	}
	if apiWSHub != nil {
		apiWSHub.Broadcast("source.added", map[string]any{
			"source_id":  sourceID,
			"source_uid": sourceUID,
			"message":    msg,
		})
	}
	return resp, nil
}

// extractAddSourceParams decodes the POST body into params.
//
// A decode failure is returned to the caller instead of being logged and
// ignored: silently continuing would create a source with a different (usually
// empty) configuration than the operator submitted. The error is classified as
// an invalid source configuration so the HTTP layer answers 400.
func extractAddSourceParams(query string, params *addSourceRequest) error {
	params.Restricted = -1

	// Unmarshal query into params
	if err := json.Unmarshal([]byte(query), params); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "unmarshalling the query: %v", err)
		return fmt.Errorf("%w: %v", errInvalidSourceConfig, err)
	}

	// Check for missing parameters
	if params.Status == "" {
		params.Status = "pending"
	}
	if params.Restricted < 0 || params.Restricted > 4 {
		params.Restricted = 0
	}

	if !params.Config.IsEmpty() {
		// Validate and potentially reformat the existing Config JSON
		// First, marshal the params.Config struct to JSON
		configJSON, err := json.Marshal(params.Config)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "marshalling the Config field: %v", err)
		}

		// Unmarshal the JSON into a map to check for invalid JSON
		var jsonRaw map[string]interface{}
		if err := json.Unmarshal([]byte(configJSON), &jsonRaw); err != nil {
			// Handle invalid JSON
			cmn.DebugMsg(cmn.DbgLvlError, "Config field contains invalid JSON: %v", err)
		}

		// Re-marshal to ensure the JSON is in a standardized format (optional)
		configJSONChecked, err := json.Marshal(jsonRaw)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "re-marshalling the Config field: %v", err)
		}
		if err := json.Unmarshal(configJSONChecked, &params.Config); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "unmarshalling the Config field: %v", err)
			return fmt.Errorf("%w: %v", errInvalidSourceConfig, err)
		}
	}
	return nil
}

/*
func getDefaultConfig() cfg.SourceConfig {
	defaultConfig := map[string]string{}
	defaultConfigJSON, _ := json.Marshal(defaultConfig)
	var config cfg.SourceConfig
	_ = json.Unmarshal(defaultConfigJSON, &config)
	return config
}
*/

func validateAndReformatConfig(sourceConfig *cfg.SourceConfig) error {
	configJSON, err := json.Marshal(sourceConfig)
	if err != nil {
		return fmt.Errorf("%w: failed to marshal config to JSON: %v", errInvalidSourceConfig, err)
	}

	var jsonRaw map[string]interface{}
	if err := json.Unmarshal([]byte(configJSON), &jsonRaw); err != nil {
		return fmt.Errorf("%w: config field contains invalid JSON: %v", errInvalidSourceConfig, err)
	}

	configJSONChecked, err := json.Marshal(jsonRaw)
	if err != nil {
		return fmt.Errorf("%w: failed to marshal Config field: %v", errInvalidSourceConfig, err)
	}

	if err := json.Unmarshal(configJSONChecked, sourceConfig); err != nil {
		return fmt.Errorf("%w: failed to unmarshal validated JSON back to Config struct: %v", errInvalidSourceConfig, err)
	}

	if err := sourceConfig.ValidateEmailSource(); err != nil {
		return fmt.Errorf("%w: %v", errInvalidSourceConfig, err)
	}
	if err := cfg.ValidateSourceProtocolOptions(*sourceConfig); err != nil {
		return fmt.Errorf("%w: %v", errInvalidSourceConfig, err)
	}
	if err := config.ValidateSourceStickyAuthorization(*sourceConfig); err != nil {
		return fmt.Errorf("%w: %v", errInvalidSourceConfig, err)
	}
	if err := config.ValidateSourceVDIIdentityOverrides(*sourceConfig); err != nil {
		return fmt.Errorf("%w: %v", errInvalidSourceConfig, err)
	}

	return nil
}

func performRemoveSource(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performRemoveSourceContext(context.Background(), query, qType, db)
}

func performRemoveSourceContext(ctx context.Context, query string, qType int, db *cdb.Handler) (consoleResponse ConsoleResponse, retErr error) {
	var results ConsoleResponse
	var sourceURL string // Assuming the source URL is passed. Adjust as necessary based on input.

	if qType == getQuery {
		// Direct extraction from query if it's a simple GET request
		sourceURL = query
	} else {
		// POST accepts a JSON object with url and/or source_id (matching the
		// source-filter shape used by vacuum). A source_id is resolved to its
		// URL within the same request before ownership authorization/deletion.
		var request sourceTargetRequest
		if err := json.Unmarshal([]byte(query), &request); err != nil {
			return ConsoleResponse{Message: "Invalid remove request"}, fmt.Errorf("%w: invalid JSON: %v", errInvalidSourceRequest, err)
		}
		sourceURL = strings.TrimSpace(request.URL)
		if sourceURL == "" {
			sourceURL = strings.TrimSpace(request.Q)
		}
		if sourceURL == "" && request.SourceID != 0 {
			if request.SourceID < 0 {
				return ConsoleResponse{Message: "Invalid remove request"}, fmt.Errorf("%w: source_id must be positive", errInvalidSourceRequest)
			}
			var resolved string
			if err := (*db).QueryRowContext(ctx, `SELECT url FROM Sources WHERE source_id = $1`, request.SourceID).Scan(&resolved); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ConsoleResponse{Message: "Source not found"}, errSourceNotFound
				}
				return ConsoleResponse{Message: "Failed to resolve source ID"}, errSourceAuthorizationUnavailable
			}
			sourceURL = resolved
		}
		if sourceURL == "" {
			return ConsoleResponse{Message: "Invalid remove request"}, fmt.Errorf("%w: url or source_id is required", errInvalidSourceRequest)
		}
	}

	sourceURL = cdb.NormalizeSourceURL(sourceURL)
	identity, authenticated, err := resolveSourceMutationIdentity(ctx, *db)
	if err != nil {
		return ConsoleResponse{Message: "Source mutation is not authorized"}, err
	}
	var access sourceMutationAccess
	if authenticated {
		access, err = sourceMutationAccessFromIdentity(identity)
		if err != nil {
			return ConsoleResponse{Message: "Source mutation is not authorized"}, err
		}
	}

	// Start a transaction bounded by database.transaction_timeout; the HTTP
	// request context (when present) cancels it even sooner.
	txCtx, cancelTx := cdb.TransactionContext(ctx, &config)
	defer cancelTx()
	tx, err := (*db).BeginTx(txCtx, nil)
	if err != nil {
		return ConsoleResponse{Message: errFailedToStartTransaction}, cdb.NormalizeTransactionError(txCtx, err)
	}
	txStarted := time.Now()
	defer func() {
		// Best-effort rollback (no-op after commit); also covers panics.
		_ = tx.Rollback()
		retErr = cdb.NormalizeTransactionError(txCtx, retErr)
		cdb.LogTransactionOutcome("removeSource", txStarted, retErr)
	}()

	if authenticated {
		if _, err := authorizeSourceMutationByURLTx(txCtx, tx, *db, sourceURL, access); err != nil {
			return ConsoleResponse{Message: "Source mutation is not authorized"}, err
		}
	}

	// Proceed with deleting the source using the obtained source_id
	results, err = removeSourceContext(txCtx, tx, sourceURL)
	if err != nil {
		return ConsoleResponse{Message: "Failed to remove source and related data"}, err
	}

	// If everything went well, commit the transaction
	err = tx.Commit()
	if err != nil {
		return ConsoleResponse{Message: errFailedToCommitTransaction}, err
	}

	results.Message = infoSourceRemoved
	return results, nil
}

func removeSource(tx *sql.Tx, sourceURL string) (ConsoleResponse, error) {
	return removeSourceContext(context.Background(), tx, sourceURL)
}

func removeSourceContext(ctx context.Context, tx *sql.Tx, sourceURL string) (ConsoleResponse, error) {
	var results ConsoleResponse
	results.Message = "Failed to remove the source"

	// First, get the source_id for the given URL to ensure it exists and to use in cascading deletes if necessary
	var sourceID uint64
	err := tx.QueryRowContext(ctx, "SELECT source_id FROM Sources WHERE url = $1", sourceURL).Scan(&sourceID)
	if err != nil {
		return results, err
	}

	// Proceed with deleting the source using the obtained source_id
	_, err = tx.ExecContext(ctx, "DELETE FROM Sources WHERE source_id = $1", sourceID)
	if err != nil {
		err2 := tx.Rollback() // Rollback in case of error
		if err2 != nil {
			return ConsoleResponse{Message: "Failed to delete source"}, err2
		}
		return ConsoleResponse{Message: "Failed to delete source and related data"}, err
	}
	_, err = tx.ExecContext(ctx, "SELECT cleanup_orphaned_httpinfo();")
	if err != nil {
		err2 := tx.Rollback() // Rollback in case of error
		if err2 != nil {
			return ConsoleResponse{Message: "Failed to cleanup orphaned httpinfo"}, err2
		}
		return ConsoleResponse{Message: "Failed to cleanup orphaned httpinfo"}, err
	}
	_, err = tx.ExecContext(ctx, "SELECT cleanup_orphaned_netinfo();")
	if err != nil {
		err2 := tx.Rollback() // Rollback in case of error
		if err2 != nil {
			return ConsoleResponse{Message: "Failed to cleanup orphaned netinfo"}, err2
		}
		return ConsoleResponse{Message: "Failed to cleanup orphaned netinfo"}, err
	}

	results.Message = infoSourceRemoved
	return results, nil
}

// SourcesStatusResponse represents the full JSON response:
//
//	{
//	  "message": "All Sources status",
//	  "items": [...]
//	}
//
// SourcesStatusResponse represents the console source-status collection envelope.
type SourcesStatusResponse struct {
	Message    string         `json:"message"`
	Items      []SourceStatus `json:"items"`
	Limit      int            `json:"limit"`
	Offset     int            `json:"offset"`
	Count      int            `json:"count"`
	HasMore    bool           `json:"has_more"`
	NextOffset *int           `json:"next_offset,omitempty"`
}

// SourceStatus represents one item in the "items" array.
type SourceStatus struct {
	SourceID      int                  `json:"source_id"`
	SourceUID     string               `json:"source_uid"`
	URL           DBString             `json:"url"`
	Status        DBString             `json:"status"`
	Priority      DBString             `json:"priority"`
	Engine        DBString             `json:"engine"`
	CreatedAt     DBString             `json:"created_at"`
	LastUpdatedAt DBString             `json:"last_updated_at"`
	LastCrawledAt DBString             `json:"last_crawled_at"`
	LastError     DBString             `json:"last_error"`
	LastErrorAt   DBString             `json:"last_error_at"`
	Restricted    int                  `json:"restricted"`
	Disabled      bool                 `json:"disabled"`
	Flags         int                  `json:"flags"`
	Config        SourceConfigResponse `json:"config"`
	EmailStatus   *SourceEmailStatus   `json:"email_status,omitempty"`
}

// DBString matches the JSON shape produced by sql.NullString-like values:
//
//	{
//	  "String": "...",
//	  "Valid": true
//	}
type DBString struct {
	String string `json:"String"`
	Valid  bool   `json:"Valid"`
}

func performGetURLStatus(query string, qType int, db *cdb.Handler) (StatusResponse, error) {
	return performGetURLStatusContext(context.Background(), query, qType, db)
}

func performGetURLStatusContext(ctx context.Context, query string, qType int, db *cdb.Handler) (StatusResponse, error) {
	var sourceURL string // Assuming the source URL is passed. Adjust as necessary based on input.

	if qType == getQuery {
		// Direct extraction from query if it's a simple GET request
		sourceURL = query
	} else {
		// Handle extraction from a JSON document or other POST data
		// Assuming you have a method or logic to extract the URL from the POST body
		return StatusResponse{Message: "Invalid request"}, nil
	}

	results, err := getURLStatusContext(ctx, db, sourceURL)
	if err != nil {
		return StatusResponse{Message: "Failed to get the status"}, err
	}

	return results, nil
}

func getURLStatus(db *cdb.Handler, sourceURL string) (StatusResponse, error) {
	return getURLStatusContext(context.Background(), db, sourceURL)
}

func getURLStatusContext(ctx context.Context, db *cdb.Handler, sourceURL string) (StatusResponse, error) {
	var results StatusResponse
	results.Message = "Failed to get the status"

	statuses, err := cdb.GetSourceStatusByURLContext(ctx, db, sourceURL)
	if err != nil {
		return results, err
	}

	results.Message = infoAllSourcesStatus
	results.Items = sourceStatusRowsFromDB(statuses)
	return results, nil
}

func performGetFilteredURLStatus(query string, qType int, db *cdb.Handler) (StatusResponse, error) {
	return performGetFilteredURLStatusContext(context.Background(), query, qType, db)
}

func performGetFilteredURLStatusContext(ctx context.Context, query string, qType int, db *cdb.Handler) (StatusResponse, error) {
	if qType != getQuery {
		return StatusResponse{Message: "Invalid request"}, nil
	}

	results, err := getFilteredURLStatusContext(ctx, db, query)
	if err != nil {
		return StatusResponse{Message: "Failed to get filtered statuses"}, err
	}

	return results, nil
}

func getFilteredURLStatus(db *cdb.Handler, urlFilter string) (StatusResponse, error) {
	return getFilteredURLStatusContext(context.Background(), db, urlFilter)
}

func getFilteredURLStatusContext(ctx context.Context, db *cdb.Handler, urlFilter string) (StatusResponse, error) {
	var results StatusResponse
	results.Message = "Failed to get filtered statuses"

	statuses, err := cdb.ListSourceStatusesByURLFilterContext(ctx, db, urlFilter)
	if err != nil {
		return results, err
	}

	results.Message = infoAllSourcesStatus
	results.Items = sourceStatusRowsFromDB(statuses)
	return results, nil
}

func performGetAllURLStatus(_ int, db *cdb.Handler) (StatusResponse, error) {
	return performGetAllURLStatusContext(context.Background(), 0, db)
}

func performGetAllURLStatusContext(ctx context.Context, _ int, db *cdb.Handler) (StatusResponse, error) {
	// using _ instead of qType because for now we don't need it
	results, err := getAllURLStatusContext(ctx, db)
	if err != nil {
		return StatusResponse{Message: "Failed to get all statuses"}, err
	}

	return results, nil
}

func getAllURLStatus(db *cdb.Handler) (StatusResponse, error) {
	return getAllURLStatusContext(context.Background(), db)
}

func getAllURLStatusContext(ctx context.Context, db *cdb.Handler) (StatusResponse, error) {
	var results StatusResponse
	results.Message = "Failed to get all statuses"

	statuses, err := cdb.ListSourceStatusesContext(ctx, db)
	if err != nil {
		return results, err
	}

	results.Message = infoAllSourcesStatus
	results.Items = sourceStatusRowsFromDB(statuses)
	return results, nil
}

func performGetURLStatusPageContext(ctx context.Context, query string, qType int, db *cdb.Handler, opts search.FunctionOptions) (StatusResponse, error) {
	if qType != getQuery {
		return StatusResponse{Message: "Invalid request", Items: []StatusResponseRow{}}, nil
	}
	normalized, err := search.NormalizeObjectPageOptions(opts)
	if err != nil {
		return StatusResponse{Message: "Failed to get the status"}, err
	}
	page, err := cdb.GetSourceStatusByURLPageContext(ctx, db, query, normalized.Limit, normalized.Offset)
	if err != nil {
		return StatusResponse{Message: "Failed to get the status"}, err
	}
	return statusResponseFromPage(page, normalized, "Failed to get the status")
}

func performGetFilteredURLStatusPageContext(ctx context.Context, query string, qType int, db *cdb.Handler, opts search.FunctionOptions) (StatusResponse, error) {
	if qType != getQuery {
		return StatusResponse{Message: "Invalid request", Items: []StatusResponseRow{}}, nil
	}
	normalized, err := search.NormalizeObjectPageOptions(opts)
	if err != nil {
		return StatusResponse{Message: "Failed to get filtered statuses"}, err
	}
	page, err := cdb.ListSourceStatusesByURLFilterPageContext(ctx, db, query, normalized.Limit, normalized.Offset)
	if err != nil {
		return StatusResponse{Message: "Failed to get filtered statuses"}, err
	}
	return statusResponseFromPage(page, normalized, "Failed to get filtered statuses")
}

func performGetAllURLStatusPageContext(ctx context.Context, opts search.FunctionOptions, db *cdb.Handler) (StatusResponse, error) {
	normalized, err := search.NormalizeObjectPageOptions(opts)
	if err != nil {
		return StatusResponse{Message: "Failed to get all statuses"}, err
	}
	page, err := cdb.ListSourceStatusesPageContext(ctx, db, normalized.Limit, normalized.Offset)
	if err != nil {
		return StatusResponse{Message: "Failed to get all statuses"}, err
	}
	return statusResponseFromPage(page, normalized, "Failed to get all statuses")
}

func statusResponseFromPage(page cdb.SourceStatusPage, opts search.FunctionOptions, initialMessage string) (StatusResponse, error) {
	items := sourceStatusRowsFromDB(page.Rows)
	nextOffset, err := pageNextOffset(opts.Offset, len(items), page.HasMore)
	if err != nil {
		return StatusResponse{Message: initialMessage, Items: []StatusResponseRow{}}, err
	}
	return StatusResponse{
		Message:    infoAllSourcesStatus,
		Items:      items,
		Limit:      opts.Limit,
		Offset:     opts.Offset,
		Count:      len(items),
		HasMore:    page.HasMore,
		NextOffset: nextOffset,
	}, nil
}

func sourceStatusRowsFromDB(rows []cdb.SourceStatusRow) []StatusResponseRow {
	statuses := make([]StatusResponseRow, 0, len(rows))
	for _, row := range rows {
		statuses = append(statuses, StatusResponseRow{
			SourceID:      row.SourceID,
			SourceUID:     row.SourceUID,
			URL:           row.URL,
			Status:        row.Status,
			Priority:      row.Priority,
			SubPriority:   row.SubPriority,
			Engine:        row.Engine,
			CreatedAt:     row.CreatedAt,
			LastUpdatedAt: row.LastUpdatedAt,
			LastCrawledAt: row.LastCrawledAt,
			LastError:     row.LastError,
			LastErrorAt:   row.LastErrorAt,
			Restricted:    row.Restricted,
			Disabled:      row.Disabled,
			Flags:         row.Flags,
			Config:        SourceConfigResponse(row.Config),
			EmailStatus:   sourceEmailStatusFromDB(row.EmailStatus),
		})
	}
	return statuses
}

func sourceEmailStatusFromDB(status *cdb.SourceEmailStatusRow) *SourceEmailStatus {
	if status == nil {
		return nil
	}

	response := &SourceEmailStatus{
		ListenerStatus: status.ListenerStatus,
		CursorSummary: SourceEmailCursorSummary{
			MailboxCount:          status.MailboxCount,
			CheckpointedMailboxes: status.CheckpointedMailboxes,
			HasTokenCursor:        status.HasTokenCursor,
			HasHistoryCursor:      status.HasHistoryCursor,
			HasUIDCursor:          status.HasUIDCursor,
		},
		ProcessedCount:    status.ProcessedCount,
		FailedCount:       status.FailedCount,
		LastErrorCategory: status.LastErrorCategory,
	}
	if status.LastSynchronizedAt.Valid {
		response.LastSynchronizedAt = status.LastSynchronizedAt.String
	}
	return response
}

func performUpdateSource(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performUpdateSourceContext(context.Background(), query, qType, db)
}

func performUpdateSourceContext(ctx context.Context, query string, qType int, db *cdb.Handler) (consoleResponse ConsoleResponse, retErr error) {
	var sqlParams updateSourceRequest
	var sourceConfig *string
	var sourceDetails *string

	if qType == getQuery {
		// Parse the query as a GET request (direct parameters)
		normalizedURL := cdb.NormalizeSourceURL(query)
		if normalizedURL != "" {
			sqlParams.URL = &normalizedURL
		}
	} else {
		// Parse the query as a POST request (JSON payload)
		err := json.Unmarshal([]byte(query), &sqlParams)
		if err != nil {
			return ConsoleResponse{Message: "Invalid update request"}, fmt.Errorf("invalid JSON: %w", err)
		}
	}

	// Sources.url is NOT NULL UNIQUE, so an explicitly supplied URL must never
	// be empty: reject it instead of replacing a valid stored URL with "".
	if sqlParams.URL != nil && strings.TrimSpace(*sqlParams.URL) == "" {
		return ConsoleResponse{Message: "Invalid URL"}, fmt.Errorf("%w: url must not be empty", errInvalidSourceRequest)
	}

	var requestedConfig *cfg.SourceConfig
	if sqlParams.Config != nil {
		validated := cfg.SourceConfig(*sqlParams.Config)
		if err := validateAndReformatConfig(&validated); err != nil {
			return ConsoleResponse{Message: "Invalid config"}, err
		}
		requestedConfig = &validated
	}

	identity, authenticated, err := resolveSourceMutationIdentity(ctx, *db)
	if err != nil {
		return ConsoleResponse{Message: "Source mutation is not authorized"}, err
	}

	// Legacy unauthenticated callers keep the historical URL-to-ID resolution.
	// Authenticated callers resolve and lock by URL inside the transaction so a
	// concurrent URL change cannot redirect the update.
	if !authenticated && sqlParams.SourceID == 0 && sqlParams.URL != nil {
		sourceID, resolveErr := cdb.GetSourceIDContext(ctx, cdb.SourceFilter{URL: *sqlParams.URL}, db)
		if resolveErr != nil {
			return ConsoleResponse{Message: "Failed to resolve Source ID"}, resolveErr
		}
		sqlParams.SourceID = int64(sourceID) //nolint:gosec // This is a controlled value
	}
	if sqlParams.SourceID == 0 && sqlParams.URL == nil {
		return ConsoleResponse{Message: "Source ID or URL must be provided"}, fmt.Errorf("missing Source ID or URL")
	}

	var access sourceMutationAccess
	if authenticated {
		access, err = sourceMutationAccessFromIdentity(identity)
		if err != nil {
			return ConsoleResponse{Message: "Source mutation is not authorized"}, err
		}
	}

	txCtx, cancelTx := cdb.TransactionContextForHandler(ctx, db)
	defer cancelTx()
	tx, err := (*db).BeginTx(txCtx, nil)
	if err != nil {
		return ConsoleResponse{Message: errFailedToStartTransaction}, cdb.NormalizeTransactionError(txCtx, err)
	}
	txStarted := time.Now()
	defer func() {
		_ = tx.Rollback()
		retErr = cdb.NormalizeTransactionError(txCtx, retErr)
		cdb.LogTransactionOutcome("updateSource", txStarted, retErr)
	}()

	if authenticated {
		var owner cdb.SourceOwner
		if sqlParams.SourceID != 0 {
			owner, err = authorizeSourceMutationTx(txCtx, tx, *db, uint64(sqlParams.SourceID), access)
		} else {
			owner, err = authorizeSourceMutationByURLTx(txCtx, tx, *db, *sqlParams.URL, access)
		}
		if err != nil {
			return ConsoleResponse{Message: "Source mutation is not authorized"}, err
		}
		sqlParams.SourceID = int64(owner.SourceID) //nolint:gosec // This is a controlled value
	} else if sqlParams.SourceID == 0 {
		if err := tx.QueryRowContext(txCtx, `SELECT source_id FROM Sources WHERE url = $1`, cdb.NormalizeSourceURL(*sqlParams.URL)).Scan(&sqlParams.SourceID); err != nil {
			return ConsoleResponse{Message: "Failed to resolve Source ID"}, err
		}
	}

	// Retrieve existing data for the source inside the same transaction that
	// will perform the mutation.
	var existingData cdb.UpdateSourceRequest
	selectQuery := `
        SELECT url, sub_priority, status, restricted, disabled, flags, config, details
        FROM Sources
        WHERE source_id = $1
    `
	if err := tx.QueryRowContext(txCtx, selectQuery, sqlParams.SourceID).Scan(
		&existingData.URL,
		&existingData.SubPriority,
		&existingData.Status,
		&existingData.Restricted,
		&existingData.Disabled,
		&existingData.Flags,
		&sourceConfig,
		&sourceDetails,
	); err != nil {
		return ConsoleResponse{Message: "Failed to retrieve source data"}, fmt.Errorf("error querying existing source data: %w", err)
	}
	// extract free JSON form Details:
	if sourceDetails != nil {
		existingData.Details = json.RawMessage(*sourceDetails)
	} else {
		existingData.Details = json.RawMessage("{}")
	}

	// Merge: start from the stored row and overwrite only the fields that are
	// explicitly present in the request. An omitted url keeps the stored value
	// byte-for-byte, so case-sensitive URL paths are never rewritten by an
	// unrelated partial update. An explicitly supplied url is canonicalized
	// with NormalizeSourceURL, the same function used when storing sources, so
	// host, path, query and fragment case are preserved and the stored value
	// keeps matching URL-based lookups.
	mergedURL := existingData.URL
	if sqlParams.URL != nil {
		mergedURL = cdb.NormalizeSourceURL(*sqlParams.URL)
	}

	mergedData := cdb.UpdateSourceRequest{
		SourceID:    sqlParams.SourceID,
		URL:         mergedURL,
		SubPriority: existingData.SubPriority,
		Status:      existingData.Status,
		Restricted:  existingData.Restricted,
		Disabled:    existingData.Disabled,
		Flags:       existingData.Flags,
		Details:     existingData.Details,
	}
	if sqlParams.SubPriority != nil {
		mergedData.SubPriority = *sqlParams.SubPriority
	}
	if sqlParams.Status != nil {
		mergedData.Status = *sqlParams.Status
	}
	if sqlParams.Restricted != nil {
		mergedData.Restricted = *sqlParams.Restricted
	}
	if sqlParams.Disabled != nil {
		mergedData.Disabled = *sqlParams.Disabled
	}
	if sqlParams.Flags != nil {
		mergedData.Flags = *sqlParams.Flags
	}
	if sqlParams.Details != nil {
		mergedData.Details = sqlParams.Details
	}

	// Config: replace the stored configuration only when the request supplies
	// one; otherwise pass the stored bytes through unchanged so an unrelated
	// update never reserializes or replaces the stored configuration.
	var configParam []byte
	if requestedConfig != nil {
		configParam, err = json.Marshal(*requestedConfig)
		if err != nil {
			return ConsoleResponse{Message: "Invalid config"}, fmt.Errorf("%w: failed to marshal config for update: %v", errInvalidSourceConfig, err)
		}
	} else if sourceConfig != nil {
		configParam = []byte(*sourceConfig)
	}

	// Perform the update. Ownership is deliberately excluded from the SET list.
	updateQuery := `
        UPDATE Sources
        SET url = $1,
            sub_priority = $2,
            status = $3,
            restricted = $4,
            disabled = $5,
            flags = $6,
            config = $7::jsonb,
            details = $8::jsonb
        WHERE source_id = $9
    `
	if (*db).DBMS() == cdb.DBSQLiteStr {
		updateQuery = strings.ReplaceAll(updateQuery, "::jsonb", "")
	}
	if _, err := tx.ExecContext(txCtx, updateQuery,
		mergedData.URL,
		mergedData.SubPriority,
		mergedData.Status,
		mergedData.Restricted,
		mergedData.Disabled,
		mergedData.Flags,
		configParam,
		mergedData.Details,
		mergedData.SourceID,
	); err != nil {
		return ConsoleResponse{Message: "Failed to update source"}, err
	}
	if err := tx.Commit(); err != nil {
		return ConsoleResponse{Message: errFailedToCommitTransaction}, cdb.NormalizeTransactionError(txCtx, err)
	}

	return ConsoleResponse{Message: "Source updated successfully"}, nil
}

func performVacuumSource(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performVacuumSourceContext(context.Background(), query, qType, db)
}

func performVacuumSourceContext(ctx context.Context, query string, qType int, db *cdb.Handler) (consoleResponse ConsoleResponse, retErr error) {
	var filter cdb.SourceFilter

	if qType == getQuery {
		// Parse the query as a GET request (direct parameters)
		filter.URL = cdb.NormalizeSourceURL(query)
	} else {
		// Parse the query as a POST request (JSON payload)
		var request sourceTargetRequest
		err := json.Unmarshal([]byte(query), &request)
		if err != nil {
			return ConsoleResponse{Message: "Invalid vacuum request"}, fmt.Errorf("%w: invalid JSON: %v", errInvalidSourceRequest, err)
		}
		filter.URL = request.URL
		if strings.TrimSpace(filter.URL) == "" {
			filter.URL = request.Q
		}
		filter.SourceID = request.SourceID
	}

	identity, authenticated, err := resolveSourceMutationIdentity(ctx, *db)
	if err != nil {
		return ConsoleResponse{Message: "Source mutation is not authorized"}, err
	}
	var access sourceMutationAccess
	if authenticated {
		access, err = sourceMutationAccessFromIdentity(identity)
		if err != nil {
			return ConsoleResponse{Message: "Source mutation is not authorized"}, err
		}
	}
	// Legacy unauthenticated callers keep the historical resolution. The
	// authenticated path resolves and locks by URL inside the transaction.
	if !authenticated && filter.SourceID == 0 && filter.URL != "" {
		sourceID, err := cdb.GetSourceIDContext(ctx, filter, db)
		if err != nil {
			return ConsoleResponse{Message: "Failed to resolve Source ID"}, err
		}
		filter.SourceID = int64(sourceID) //nolint:gosec // This is a controlled value
	}
	if filter.SourceID == 0 && filter.URL == "" {
		return ConsoleResponse{Message: "Source ID or URL must be provided"}, fmt.Errorf("%w: missing Source ID or URL", errInvalidSourceRequest)
	}

	// Start a transaction bounded by database.transaction_timeout; the HTTP
	// request context (when present) cancels it even sooner.
	txCtx, cancelTx := cdb.TransactionContext(ctx, &config)
	defer cancelTx()
	tx, err := (*db).BeginTx(txCtx, nil)
	if err != nil {
		return ConsoleResponse{Message: "Failed to start transaction"}, cdb.NormalizeTransactionError(txCtx, err)
	}
	txStarted := time.Now()
	defer func() {
		// Best-effort rollback (no-op after commit); also covers panics.
		_ = tx.Rollback()
		retErr = cdb.NormalizeTransactionError(txCtx, retErr)
		cdb.LogTransactionOutcome("vacuumSource", txStarted, retErr)
	}()

	if authenticated {
		var owner cdb.SourceOwner
		if filter.SourceID != 0 {
			owner, err = authorizeSourceMutationTx(txCtx, tx, *db, uint64(filter.SourceID), access)
		} else {
			owner, err = authorizeSourceMutationByURLTx(txCtx, tx, *db, filter.URL, access)
		}
		if err != nil {
			return ConsoleResponse{Message: "Source mutation is not authorized"}, err
		}
		filter.SourceID = int64(owner.SourceID) //nolint:gosec // This is a controlled value
	} else if filter.SourceID == 0 {
		if err := tx.QueryRowContext(txCtx, `SELECT source_id FROM Sources WHERE url = $1`, cdb.NormalizeSourceURL(filter.URL)).Scan(&filter.SourceID); err != nil {
			return ConsoleResponse{Message: "Failed to resolve Source ID"}, err
		}
	}

	// Deleting indexed data
	queries := []string{
		"DELETE FROM KeywordIndex WHERE index_id IN (SELECT index_id FROM SourceSearchIndex WHERE source_id = $1)",
		"DELETE FROM MetaTagsIndex WHERE index_id IN (SELECT index_id FROM SourceSearchIndex WHERE source_id = $1)",
		"DELETE FROM WebObjectsIndex WHERE index_id IN (SELECT index_id FROM SourceSearchIndex WHERE source_id = $1)",
		"DELETE FROM NetInfoIndex WHERE index_id IN (SELECT index_id FROM SourceSearchIndex WHERE source_id = $1)",
		"DELETE FROM HTTPInfoIndex WHERE index_id IN (SELECT index_id FROM SourceSearchIndex WHERE source_id = $1)",
		"DELETE FROM SourceSearchIndex WHERE source_id = $1",
	}

	for _, query := range queries {
		_, err = tx.ExecContext(txCtx, query, filter.SourceID)
		if err != nil {
			err2 := tx.Rollback() // Rollback if any query fails
			if err2 != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Failed to rollback transaction: %v", err2)
			}
			return ConsoleResponse{Message: "Failed to vacuum source data"}, err
		}
	}

	err = tx.Commit()
	if err != nil {
		return ConsoleResponse{Message: "Failed to commit transaction"}, err
	}

	return ConsoleResponse{Message: "Source vacuumed successfully"}, nil
}

func performAddOwner(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performAddOwnerContext(context.Background(), query, qType, db)
}

func performAddOwnerContext(ctx context.Context, query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	var owner cdb.OwnerRequest // Define a struct for owner if not already present

	if qType == getQuery {
		// Create a JSON document with the owner name
		jDoc := fmt.Sprintf(`{"name": "%s"}`, strings.ReplaceAll(strings.TrimSpace(query), "\"", ""))
		err := json.Unmarshal([]byte(jDoc), &owner.Details)
		if err != nil {
			return ConsoleResponse{Message: "Invalid owner name"}, fmt.Errorf("failed to parse owner name: %w", err)
		}
	} else {
		// Parse POST request JSON
		err := json.Unmarshal([]byte(query), &owner)
		if err != nil {
			return ConsoleResponse{Message: "Invalid owner data"}, fmt.Errorf("failed to parse owner data: %w", err)
		}
	}

	// Insert owner into the database
	queryStr := `
		INSERT INTO Owners (parent_id, details)
		VALUES ($1, $2)
		RETURNING owner_id
	`
	var ownerID int64
	err := (*db).QueryRowContext(ctx, queryStr, owner.Details).Scan(&ownerID)
	if err != nil {
		return ConsoleResponse{Message: "Failed to add owner"}, fmt.Errorf("error adding owner: %w", err)
	}

	return ConsoleResponse{Message: fmt.Sprintf("Owner added successfully with ID %d", ownerID)}, nil
}

func performAddCategory(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performAddCategoryContext(context.Background(), query, qType, db)
}

func performAddCategoryContext(ctx context.Context, query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	var category cdb.CategoryRequest // Define a struct for category if not already present

	if qType == getQuery {
		// For GET requests, assume `query` is a simple name
		category.Name = strings.TrimSpace(query)
		if category.Name == "" {
			return ConsoleResponse{Message: "Invalid category name"}, fmt.Errorf("category name is required")
		}
	} else {
		// Parse POST request JSON
		err := json.Unmarshal([]byte(query), &category)
		if err != nil {
			return ConsoleResponse{Message: "Invalid category data"}, fmt.Errorf("failed to parse category data: %w", err)
		}
	}

	// Insert category into the database
	queryStr := `
		INSERT INTO Categories (name, parent_id, description)
		VALUES ($1, $2, $3)
		RETURNING category_id
	`
	var categoryID int64
	err := (*db).QueryRowContext(ctx, queryStr, category.Name, category.ParentID, category.Description).Scan(&categoryID)
	if err != nil {
		return ConsoleResponse{Message: "Failed to add category"}, fmt.Errorf("error adding category: %w", err)
	}

	return ConsoleResponse{Message: fmt.Sprintf("Category added successfully with ID %d", categoryID)}, nil
}

func performUpdateOwner(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performUpdateOwnerContext(context.Background(), query, qType, db)
}

func performUpdateOwnerContext(ctx context.Context, query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	var owner cdb.OwnerRequest

	if qType == getQuery {
		// Parse the query as a GET request (direct parameters)
		jDoc := fmt.Sprintf(`{"details": %s}`, strings.ReplaceAll(strings.TrimSpace(query), "\"", ""))
		err := json.Unmarshal([]byte(jDoc), &owner)
		if err != nil {
			return ConsoleResponse{Message: "Invalid owner data"}, fmt.Errorf("failed to parse owner data: %w", err)
		}
	} else {
		// Parse the query as a POST request (JSON payload)
		err := json.Unmarshal([]byte(query), &owner)
		if err != nil {
			return ConsoleResponse{Message: "Invalid owner data"}, fmt.Errorf("failed to parse owner data: %w", err)
		}
	}

	if owner.OwnerID == 0 {
		return ConsoleResponse{Message: "Owner ID must be provided"}, fmt.Errorf("missing Owner ID")
	}

	// Update owner in the database
	queryStr := `
		UPDATE Owners
		SET parent_id = COALESCE($1, parent_id),
		    details = COALESCE($2, details::jsonb)
		WHERE owner_id = $3
	`
	_, err := (*db).ExecContext(ctx, queryStr, owner.DetailsHash, owner.Details, owner.OwnerID)
	if err != nil {
		return ConsoleResponse{Message: "Failed to update owner"}, fmt.Errorf("error updating owner: %w", err)
	}

	return ConsoleResponse{Message: "Owner updated successfully"}, nil
}

func performRemoveOwner(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performRemoveOwnerContext(context.Background(), query, qType, db)
}

func performRemoveOwnerContext(ctx context.Context, query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	var ownerID int64

	if qType == getQuery {
		// Parse the query as a GET request
		id, err := strconv.ParseInt(query, 10, 64)
		if err != nil {
			return ConsoleResponse{Message: "Invalid owner ID"}, fmt.Errorf("failed to parse owner ID: %w", err)
		}
		ownerID = id
	} else {
		// Parse the query as a POST request (JSON payload)
		var req map[string]int64
		err := json.Unmarshal([]byte(query), &req)
		if err != nil || req["owner_id"] == 0 {
			return ConsoleResponse{Message: "Invalid owner ID"}, fmt.Errorf("missing or invalid owner ID")
		}
		ownerID = req["owner_id"]
	}

	// Remove owner from the database
	queryStr := `DELETE FROM Owners WHERE owner_id = $1`
	_, err := (*db).ExecContext(ctx, queryStr, ownerID)
	if err != nil {
		return ConsoleResponse{Message: "Failed to remove owner"}, fmt.Errorf("error removing owner: %w", err)
	}

	return ConsoleResponse{Message: "Owner removed successfully"}, nil
}

func performUpdateCategory(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performUpdateCategoryContext(context.Background(), query, qType, db)
}

func performUpdateCategoryContext(ctx context.Context, query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	var category cdb.CategoryRequest

	if qType == getQuery {
		// Parse the query as a GET request (direct parameters)
		category.Name = strings.TrimSpace(query)
		if category.Name == "" {
			return ConsoleResponse{Message: "Invalid category name"}, fmt.Errorf("category name is required")
		}
	} else {
		// Parse the query as a POST request (JSON payload)
		err := json.Unmarshal([]byte(query), &category)
		if err != nil {
			return ConsoleResponse{Message: "Invalid category data"}, fmt.Errorf("failed to parse category data: %w", err)
		}
	}

	if category.CategoryID == 0 {
		return ConsoleResponse{Message: "Category ID must be provided"}, fmt.Errorf("missing Category ID")
	}

	// Update category in the database
	queryStr := `
		UPDATE Categories
		SET name = COALESCE($1, name),
		    parent_id = COALESCE($2, parent_id),
		    description = COALESCE($3, description)
		WHERE category_id = $4
	`
	_, err := (*db).ExecContext(ctx, queryStr, category.Name, category.ParentID, category.Description, category.CategoryID)
	if err != nil {
		return ConsoleResponse{Message: "Failed to update category"}, fmt.Errorf("error updating category: %w", err)
	}

	return ConsoleResponse{Message: "Category updated successfully"}, nil
}

func performRemoveCategory(query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	return performRemoveCategoryContext(context.Background(), query, qType, db)
}

func performRemoveCategoryContext(ctx context.Context, query string, qType int, db *cdb.Handler) (ConsoleResponse, error) {
	var categoryID int64

	if qType == getQuery {
		// Parse the query as a GET request
		id, err := strconv.ParseInt(query, 10, 64)
		if err != nil {
			return ConsoleResponse{Message: "Invalid category ID"}, fmt.Errorf("failed to parse category ID: %w", err)
		}
		categoryID = id
	} else {
		// Parse the query as a POST request (JSON payload)
		var req map[string]int64
		err := json.Unmarshal([]byte(query), &req)
		if err != nil || req["category_id"] == 0 {
			return ConsoleResponse{Message: "Invalid category ID"}, fmt.Errorf("missing or invalid category ID")
		}
		categoryID = req["category_id"]
	}

	// Remove category from the database
	queryStr := `DELETE FROM Categories WHERE category_id = $1`
	_, err := (*db).ExecContext(ctx, queryStr, categoryID)
	if err != nil {
		return ConsoleResponse{Message: "Failed to remove category"}, fmt.Errorf("error removing category: %w", err)
	}

	return ConsoleResponse{Message: "Category removed successfully"}, nil
}

func performUpdateInformationSeed(query string, _ int, db *cdb.Handler) (InformationSeedResponse, error) {
	return performUpdateInformationSeedContext(context.Background(), query, 0, db)
}
func performUpdateInformationSeedContext(ctx context.Context, query string, _ int, db *cdb.Handler) (InformationSeedResponse, error) {
	return performUpdateInformationSeedForAccessContext(ctx, query, db, sourceMutationAccess{})
}

func performUpdateInformationSeedForAccessContext(ctx context.Context, query string, db *cdb.Handler, access sourceMutationAccess) (InformationSeedResponse, error) {
	if err := rejectInformationSeedRequestCredentials([]byte(query)); err != nil {
		return InformationSeedResponse{Message: "Provider credentials are not accepted in information seed requests"}, err
	}
	var req informationSeedUpdateRequest
	if err := json.Unmarshal([]byte(query), &req); err != nil {
		return InformationSeedResponse{Message: "Invalid information seed update request"}, fmt.Errorf("invalid JSON: %w", err)
	}
	if req.InformationSeedID == 0 {
		return InformationSeedResponse{Message: "Information seed ID is required"}, fmt.Errorf("information_seed_id is required")
	}
	seeds, err := cdb.ListInformationSeedsWithStatsContext(ctx, db, cdb.InformationSeedFilter{ID: req.InformationSeedID, Limit: 1})
	if err != nil {
		return InformationSeedResponse{Message: "Failed to load information seed"}, err
	}
	if len(seeds) == 0 {
		return InformationSeedResponse{Message: "Information seed not found"}, errInformationSeedNotFound
	}
	existing := &seeds[0].InformationSeed
	if err := authorizeInformationSeedAccess(*existing, access); err != nil {
		return InformationSeedResponse{Message: "Information seed update is not authorized"}, err
	}
	if access.Authenticated && !access.Admin {
		if (req.UsrID != nil && *req.UsrID != access.UserID) ||
			(req.UserID != nil && *req.UserID != access.UserID) {
			return InformationSeedResponse{Message: "Information seed ownership cannot be changed"}, errInformationSeedForbidden
		}
	}
	if req.CategoryID != nil {
		existing.CategoryID = *req.CategoryID
	}
	if req.UsrID != nil {
		existing.UsrID = *req.UsrID
	}
	if req.UserID != nil {
		existing.UsrID = *req.UserID
	}
	if req.InformationSeed != nil {
		existing.InformationSeed = strings.TrimSpace(*req.InformationSeed)
	}
	if req.Status != nil {
		existing.Status = strings.TrimSpace(*req.Status)
	}
	if req.Priority != nil {
		existing.Priority = strings.TrimSpace(*req.Priority)
	}
	if req.Engine != nil {
		existing.Engine = strings.TrimSpace(*req.Engine)
	}
	if req.Disabled != nil {
		existing.Disabled = *req.Disabled
	}
	if req.Config != nil {
		raw, err := marshalInformationSeedRequestConfig(req.Config)
		if err != nil {
			return InformationSeedResponse{Message: "Invalid information seed config"}, err
		}
		if err := validateInformationSeedConfig(raw); err != nil {
			return InformationSeedResponse{Message: "Invalid information seed config"}, err
		}
		existing.Config = raw
	}
	if err := cdb.UpdateInformationSeedContext(ctx, db, existing); err != nil {
		return InformationSeedResponse{Message: "Failed to update information seed"}, err
	}
	row, err := informationSeedRowByIDContext(ctx, db, req.InformationSeedID)
	if err != nil {
		return InformationSeedResponse{Message: "Failed to load updated information seed"}, err
	}
	resp := InformationSeedResponse{Message: "Information seed updated successfully", Item: row}
	if apiWSHub != nil {
		apiWSHub.Broadcast("information_seed.updated", resp)
	}
	return resp, nil
}

func performRemoveInformationSeed(query string, _ int, db *cdb.Handler) (ConsoleResponse, error) {
	return performRemoveInformationSeedContext(context.Background(), query, 0, db)
}
func performRemoveInformationSeedContext(ctx context.Context, query string, _ int, db *cdb.Handler) (ConsoleResponse, error) {
	return performRemoveInformationSeedForAccessContext(ctx, query, db, sourceMutationAccess{})
}

func performRemoveInformationSeedForAccessContext(ctx context.Context, query string, db *cdb.Handler, access sourceMutationAccess) (ConsoleResponse, error) {
	id, err := parseInformationSeedIDFromJSON(query)
	if err != nil {
		return ConsoleResponse{Message: "Invalid information seed remove request"}, err
	}
	if _, err := loadAuthorizedInformationSeedContext(ctx, db, id, access); err != nil {
		return ConsoleResponse{Message: "Information seed removal is not authorized"}, err
	}
	if err := cdb.RemoveInformationSeedContext(ctx, db, id); err != nil {
		return ConsoleResponse{Message: "Failed to remove information seed"}, err
	}
	return ConsoleResponse{Message: "Information seed removed successfully"}, nil
}

func performListInformationSeedConfigProviders() InformationSeedConfigProvidersResponse {
	providers := make([]string, 0, len(config.InformationSeed.Providers))
	for name := range config.InformationSeed.Providers {
		providers = append(providers, name)
	}
	sort.Strings(providers)
	return InformationSeedConfigProvidersResponse{Message: "Configured information seed providers", Providers: providers}
}

func performGetInformationSeedConfigProvider(name string) (InformationSeedConfigProviderResponse, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if name == "" {
		return InformationSeedConfigProviderResponse{Message: "Information seed provider name is required"}, fmt.Errorf("information seed provider name is required")
	}
	provider, ok := config.InformationSeed.Providers[name]
	if !ok {
		return InformationSeedConfigProviderResponse{Message: "Information seed provider not found", Name: name}, fmt.Errorf("information seed provider %q not found", name)
	}
	return InformationSeedConfigProviderResponse{Message: "Configured information seed provider", Name: name, Provider: redactInformationSeedProviderConfig(provider)}, nil
}

func redactInformationSeedProviderConfig(provider cfg.InformationSeedProviderConfig) cfg.InformationSeedProviderConfig {
	provider.APIKey = redactConfigSecret(provider.APIKey)
	provider.APIID = redactConfigSecret(provider.APIID)
	provider.APISecret = redactConfigSecret(provider.APISecret)
	provider.APIToken = redactConfigSecret(provider.APIToken)
	provider.Token = redactConfigSecret(provider.Token)
	provider.Secret = redactConfigSecret(provider.Secret)
	provider.Username = redactConfigSecret(provider.Username)
	provider.Password = redactConfigSecret(provider.Password)
	provider.Parameters = redactConfigStringMap(provider.Parameters)
	provider.Headers = redactConfigStringMap(provider.Headers)
	return provider
}

func redactConfigStringMap(values map[string]string) map[string]string {
	if values == nil {
		return nil
	}
	redacted := make(map[string]string, len(values))
	for key, value := range values {
		if isInformationSeedCredentialKey(key) {
			redacted[key] = redactConfigSecret(value)
			continue
		}
		redacted[key] = value
	}
	return redacted
}

func redactConfigSecret(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	return "[REDACTED]"
}

func performListVDIConfig() VDIConfigListResponse {
	vdis := make([]string, 0, len(config.Selenium))
	for _, selenium := range config.Selenium {
		if strings.TrimSpace(selenium.Name) != "" {
			vdis = append(vdis, selenium.Name)
		}
	}
	sort.Strings(vdis)
	return VDIConfigListResponse{Message: "Configured VDIs", VDIs: vdis}
}

func performGetVDIConfig(name string) (VDIConfigResponse, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return VDIConfigResponse{Message: "VDI name is required"}, fmt.Errorf("vdi name is required")
	}
	for _, selenium := range config.Selenium {
		if strings.EqualFold(strings.TrimSpace(selenium.Name), name) {
			return VDIConfigResponse{Message: "Configured VDI", Name: selenium.Name, VDI: newSeleniumJSON(selenium)}, nil
		}
	}
	return VDIConfigResponse{Message: "VDI not found", Name: name}, fmt.Errorf("vdi %q not found", name)
}

func newSeleniumJSON(selenium cfg.Selenium) seleniumJSON {
	return seleniumJSON{
		Name:        selenium.Name,
		Location:    selenium.Location,
		Path:        selenium.Path,
		DriverPath:  selenium.DriverPath,
		Type:        selenium.Type,
		ServiceType: selenium.ServiceType,
		Port:        selenium.Port,
		Host:        selenium.Host,
		Headless:    selenium.Headless,
		UseService:  selenium.UseService,
		SSLMode:     selenium.SSLMode,
		ProxyURL:    selenium.ProxyURL,
		DownloadDir: selenium.DownloadDir,
		Language:    selenium.Language,
		SysMng:      selenium.SysMng,
	}
}
