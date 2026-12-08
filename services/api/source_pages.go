package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	agentpkg "github.com/pzaino/thecrowler/v2/pkg/agent"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

const (
	sourcePagesDefaultLimit = 100
	sourcePagesMaxLimit     = 500
)

type sourcePagesQuery struct {
	SourceID int64 `json:"source_id,omitempty" yaml:"source_id,omitempty" desc:"Positive BIGINT source identifier."`
	Limit    int   `json:"limit,omitempty" yaml:"limit,omitempty" desc:"Maximum page rows to return. Defaults to 100; maximum 500."`
	Offset   int   `json:"offset,omitempty" yaml:"offset,omitempty" desc:"Non-negative row offset."`
}

type apiSourcePageResult struct {
	IndexID       uint64          `json:"index_id"`
	SourceID      uint64          `json:"source_id"`
	SourceUID     string          `json:"source_uid"`
	PageURL       string          `json:"page_url"`
	Title         *string         `json:"title"`
	DetectedType  *string         `json:"detected_type"`
	DetectedLang  *string         `json:"detected_lang"`
	CreatedAt     time.Time       `json:"created_at"`
	LastUpdatedAt *time.Time      `json:"last_updated_at"`
	Links         json.RawMessage `json:"links"`
	Technologies  json.RawMessage `json:"technologies"`
}

type sourcePagesPagination struct {
	Limit   int  `json:"limit"`
	Offset  int  `json:"offset"`
	Count   int  `json:"count"`
	HasMore bool `json:"has_more"`
}

type sourcePagesResponse struct {
	SourceID   uint64                `json:"source_id"`
	SourceUID  string                `json:"source_uid"`
	View       string                `json:"view"`
	Items      []apiSourcePageResult `json:"items"`
	Pagination sourcePagesPagination `json:"pagination"`
}

func parseSourcePagesSourceID(raw string) (uint64, error) {
	value, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || value <= 0 {
		return 0, errors.New("source_id must be a positive BIGINT")
	}
	return uint64(value), nil
}

func parseSourcePagesLimit(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return sourcePagesDefaultLimit, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 || value > sourcePagesMaxLimit {
		return 0, errors.New("limit must be between 1 and 500")
	}
	return value, nil
}

func parseSourcePagesOffset(raw string) (int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, errors.New("offset must be non-negative")
	}
	return value, nil
}

func sourcePagesAuthorizationError(err error) int {
	switch {
	case errors.Is(err, agentpkg.ErrCrawlSourceOwnershipMissing),
		errors.Is(err, agentpkg.ErrCrawlSourceForbidden):
		return http.StatusForbidden
	case errors.Is(err, agentpkg.ErrCrawlSourceAuthorizationUnavailable):
		return http.StatusServiceUnavailable
	default:
		return http.StatusServiceUnavailable
	}
}

func sourcePagesHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		handleErrorAndRespond(w, errors.New("method not allowed"), nil,
			"Invalid source pages request", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !acquireDBAdmission(w, false) {
		return
	}
	defer dbAdmission.Release()

	query := r.URL.Query()
	sourceID, err := parseSourcePagesSourceID(query.Get("source_id"))
	if err != nil {
		handleErrorAndRespond(w, err, nil,
			"Invalid source pages request", http.StatusBadRequest, http.StatusOK)
		return
	}
	limit, err := parseSourcePagesLimit(query.Get("limit"))
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid source pages request", http.StatusBadRequest, http.StatusOK)
		return
	}
	offset, err := parseSourcePagesOffset(query.Get("offset"))
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid source pages request", http.StatusBadRequest, http.StatusOK)
		return
	}

	identity, authenticated, err := resolveSourceMutationIdentity(r.Context(), dbHandler)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Source pages request is not authorized",
			sourceMutationErrorCode(err), http.StatusOK)
		return
	}
	if authenticated {
		principal, principalErr := agentpkg.CrawlPrincipalFromAuthIdentity(identity)
		if principalErr != nil {
			handleErrorAndRespond(w, agentpkg.ErrCrawlSourceAuthorizationUnavailable, nil,
				"Source pages request is not authorized", http.StatusForbidden, http.StatusOK)
			return
		}
		authorizer := agentpkg.DatabaseCrawlSourceAuthorizer{
			Lookup:     agentpkg.DatabaseSourceOwnerLookup{DB: &dbHandler},
			AllowAdmin: true,
		}
		if authErr := authorizer.AuthorizeCrawlSource(r.Context(), principal, sourceID); authErr != nil {
			handleErrorAndRespond(w, authErr, nil, "Source pages request is not authorized",
				sourcePagesAuthorizationError(authErr), http.StatusOK)
			return
		}
	}

	// Resolve the source only after authorization so an authenticated caller
	// cannot distinguish an existing-but-unauthorized source from a missing one.
	source, err := cdb.GetSourceByIDContext(r.Context(), &dbHandler, sourceID)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, sql.ErrNoRows) {
			code = http.StatusNotFound
		}
		handleErrorAndRespond(w, err, nil, "Source pages lookup failed", code, http.StatusOK)
		return
	}

	rows, err := cdb.SearchPagesBySource(r.Context(), &dbHandler, sourceID, limit+1, offset)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Source pages query failed", http.StatusInternalServerError, http.StatusOK)
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	items := make([]apiSourcePageResult, 0, len(rows))
	for _, row := range rows {
		links := json.RawMessage(row.Links)
		if len(links) == 0 {
			links = json.RawMessage("[]")
		}
		technologies := json.RawMessage(row.Technologies)
		if len(technologies) == 0 {
			technologies = json.RawMessage("[]")
		}
		items = append(items, apiSourcePageResult{
			IndexID:       row.IndexID,
			SourceID:      row.SourceID,
			SourceUID:     row.SourceUID,
			PageURL:       row.PageURL,
			Title:         nullStringPtr(row.Title),
			DetectedType:  nullStringPtr(row.DetectedType),
			DetectedLang:  nullStringPtr(row.DetectedLang),
			CreatedAt:     row.CreatedAt,
			LastUpdatedAt: nullTimePtr(row.LastUpdatedAt),
			Links:         links,
			Technologies:  technologies,
		})
	}

	handleErrorAndRespond(w, nil, sourcePagesResponse{
		SourceID:  sourceID,
		SourceUID: source.UID,
		View:      "source_current",
		Items:     items,
		Pagination: sourcePagesPagination{
			Limit:   limit,
			Offset:  offset,
			Count:   len(items),
			HasMore: hasMore,
		},
	}, "", http.StatusInternalServerError, http.StatusOK)
}
