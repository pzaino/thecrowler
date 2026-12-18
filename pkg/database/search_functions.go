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

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"
)

// SearchFunctionOptions controls pagination applied by the Go wrappers around
// PostgreSQL search functions. The database functions themselves do not accept
// pagination arguments, so non-zero Limit and Offset values are appended outside
// the function call. A zero Limit means "no LIMIT" for internal callers.
//
// SourceUID optionally restricts results to one source. Every search function
// output carries a source_uid column, so the filter is applied in the same
// outer query before ORDER BY/LIMIT/OFFSET. An empty SourceUID leaves the
// source filter absent.
type SearchFunctionOptions struct {
	Limit     int
	Offset    int
	SourceUID string
}

// searchFunctionOrderBy defines trusted, endpoint-specific deterministic outer
// ordering for each PostgreSQL search function. The first expression preserves
// the function's relevance/primary ordering; the remaining identifiers break
// ties so offset pagination is stable across repeated requests.
var searchFunctionOrderBy = map[string]string{
	"find_correlated_sources_by_domain": "source_id ASC, source_uid ASC, url ASC",
	"search_pages":                      "rank DESC, index_id DESC, source_uid ASC, page_url ASC",
	"search_scraped_data":               "rank DESC, index_id DESC, source_uid ASC, page_url ASC, json_field ASC, json_val ASC, created_at DESC, last_updated_at DESC",
	"search_scraped_data_field":         "rank DESC, index_id DESC, source_uid ASC, page_url ASC, json_field ASC, json_val ASC, created_at DESC, last_updated_at DESC",
	"search_artifacts":                  "rank DESC, source_type ASC, artifact_id DESC, source_uid ASC, page_url ASC, json_field ASC, json_val ASC, created_at DESC, last_updated_at DESC",
	"search_artifacts_field":            "rank DESC, source_type ASC, artifact_id DESC, source_uid ASC, page_url ASC, json_field ASC, json_val ASC, created_at DESC, last_updated_at DESC",
	"search_artifacts_fields":           "rank DESC, source_type ASC, artifact_id DESC, source_uid ASC, page_url ASC, created_at DESC, last_updated_at DESC",
	"search_artifacts_by_attribute":     "rank DESC, attribute_key ASC, source_type ASC, artifact_id DESC, source_uid ASC, page_url ASC, attribute_value ASC, attribute_type ASC, created_at DESC, last_updated_at DESC",
	"search_objects_by_attribute":       "rank DESC, source_type ASC, object_id DESC, source_uid ASC, page_url ASC, created_at DESC, last_updated_at DESC",
	"search_objects_by_attributes":      "rank DESC, source_type ASC, object_id DESC, source_uid ASC, page_url ASC, created_at DESC, last_updated_at DESC",
}

// CorrelatedSourceSearchResult represents one row returned by
// find_correlated_sources_by_domain(domain TEXT).
type CorrelatedSourceSearchResult struct {
	SourceID  uint64
	SourceUID string
	URL       string
}

// PageSearchResult represents one row returned by search_pages(q TEXT, lang TEXT).
type PageSearchResult struct {
	IndexID       uint64
	SourceUID     string
	PageURL       string
	Title         sql.NullString
	Snippet       sql.NullString
	CreatedAt     sql.NullTime
	LastUpdatedAt sql.NullTime
	Rank          float64
}

// ScrapedDataSearchResult represents one row returned by search_scraped_data and
// search_scraped_data_field.
type ScrapedDataSearchResult struct {
	IndexID       uint64
	SourceUID     string
	PageURL       sql.NullString
	JSONField     sql.NullString
	JSONValue     sql.NullString
	CreatedAt     sql.NullTime
	LastUpdatedAt sql.NullTime
	Rank          float64
}

// ArtifactSearchResult represents one row returned by search_artifacts and
// search_artifacts_field.
type ArtifactSearchResult struct {
	SourceType    string
	ArtifactID    uint64
	SourceUID     string
	PageURL       sql.NullString
	JSONField     sql.NullString
	JSONValue     sql.NullString
	CreatedAt     sql.NullTime
	LastUpdatedAt sql.NullTime
	Rank          float64
}

// ArtifactFieldsSearchResult represents one row returned by
// search_artifacts_fields(filters JSONB).
type ArtifactFieldsSearchResult struct {
	SourceType    string
	ArtifactID    uint64
	SourceUID     string
	PageURL       sql.NullString
	CreatedAt     sql.NullTime
	LastUpdatedAt sql.NullTime
	MatchedFields json.RawMessage
	Rank          float64
}

// ArtifactAttributeSearchResult represents one row returned by
// search_artifacts_by_attribute(field_name TEXT, field_value TEXT).
type ArtifactAttributeSearchResult struct {
	SourceType     string
	ArtifactID     uint64
	SourceUID      string
	PageURL        sql.NullString
	AttributeKey   sql.NullString
	AttributeValue sql.NullString
	AttributeType  sql.NullString
	CreatedAt      sql.NullTime
	LastUpdatedAt  sql.NullTime
	Rank           float64
}

// ObjectAttributeSearchResult represents one row returned by
// search_objects_by_attribute(field_name TEXT, field_value TEXT).
type ObjectAttributeSearchResult struct {
	SourceType    string
	ObjectID      uint64
	SourceUID     string
	PageURL       sql.NullString
	Details       json.RawMessage
	Attributes    json.RawMessage
	CreatedAt     sql.NullTime
	LastUpdatedAt sql.NullTime
	Rank          float64
}

// ObjectAttributesSearchResult represents one row returned by
// search_objects_by_attributes(filters JSONB).
type ObjectAttributesSearchResult struct {
	SourceType    string
	ObjectID      uint64
	SourceUID     string
	PageURL       sql.NullString
	Details       json.RawMessage
	Attributes    json.RawMessage
	CreatedAt     sql.NullTime
	LastUpdatedAt sql.NullTime
	MatchedFields json.RawMessage
	Rank          float64
}

// FindCorrelatedSourcesByDomain calls the PostgreSQL stored function
// find_correlated_sources_by_domain(domain TEXT). SQLite and MySQL do not ship
// equivalent stored functions in the current schema, so this wrapper returns an
// explicit unsupported-DBMS error for those paths.
func FindCorrelatedSourcesByDomain(ctx context.Context, db *Handler, domain string, opts SearchFunctionOptions) ([]CorrelatedSourceSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "find_correlated_sources_by_domain", []string{"$1"}, []interface{}{domain}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck // best-effort close after scanning

	var results []CorrelatedSourceSearchResult
	for rows.Next() {
		var row CorrelatedSourceSearchResult
		if err := rows.Scan(&row.SourceID, &row.SourceUID, &row.URL); err != nil {
			return nil, fmt.Errorf("scan correlated source search result: %w", err)
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate correlated source search results: %w", err)
	}
	return results, nil
}

// SearchPages calls search_pages(q TEXT, lang TEXT).
func SearchPages(ctx context.Context, db *Handler, q, lang string, opts SearchFunctionOptions) ([]PageSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_pages", []string{"$1", "$2"}, []interface{}{q, lang}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var results []PageSearchResult
	for rows.Next() {
		var row PageSearchResult
		if err := rows.Scan(&row.IndexID, &row.SourceUID, &row.PageURL, &row.Title, &row.Snippet, &row.CreatedAt, &row.LastUpdatedAt, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan page search result: %w", err)
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate page search results: %w", err)
	}
	return results, nil
}

// SourcePageResult is one bounded page-oriented row for a source. It is a
// source-wide current view, not an immutable per-attempt snapshot. Links and
// technologies are derived from the page-associated WebObjects details when
// present; an absent collection is an empty JSON array, not an error.
type SourcePageResult struct {
	IndexID       uint64
	SourceID      uint64
	SourceUID     string
	PageURL       string
	Title         sql.NullString
	DetectedType  sql.NullString
	DetectedLang  sql.NullString
	CreatedAt     time.Time
	LastUpdatedAt sql.NullTime
	Links         json.RawMessage
	Technologies  json.RawMessage
}

// SearchPagesBySource returns a deterministic, bounded page view for one
// source. It uses the existing SearchIndex, SourceSearchIndex, Sources,
// WebObjectsIndex and WebObjects tables; no new schema is required. The caller
// must authorize the source before calling this function.
func SearchPagesBySource(ctx context.Context, db *Handler, sourceID uint64, limit, offset int) ([]SourcePageResult, error) {
	if db == nil || *db == nil {
		return nil, fmt.Errorf("database handler is nil")
	}
	if normalizeInformationSeedDBMS((*db).DBMS()) != DBPostgresStr {
		return nil, fmt.Errorf("unsupported database type for source page search: %s", (*db).DBMS())
	}
	if sourceID == 0 {
		return nil, fmt.Errorf("source ID is required")
	}
	if limit <= 0 || limit > 501 {
		return nil, fmt.Errorf("limit must be between 1 and 501")
	}
	if offset < 0 {
		return nil, fmt.Errorf("offset must be non-negative")
	}
	rows, err := (*db).QueryContext(ctx, `
		SELECT
			si.index_id,
			s.source_id,
			COALESCE(s.source_uid, '')::text,
			si.page_url::text,
			si.title::text,
			si.detected_type::text,
			si.detected_lang::text,
			si.created_at,
			si.last_updated_at,
			COALESCE(links.value, '[]'::jsonb),
			COALESCE(tech.value, '[]'::jsonb)
		FROM SearchIndex si
		JOIN SourceSearchIndex ssi ON ssi.index_id = si.index_id
		JOIN Sources s ON s.source_id = ssi.source_id
		LEFT JOIN LATERAL (
			SELECT jsonb_agg(link_value ORDER BY link_value) AS value
			FROM (
				SELECT DISTINCT link_element #>> '{}' AS link_value
				FROM WebObjectsIndex woi
				JOIN WebObjects wo ON wo.object_id = woi.object_id
				CROSS JOIN LATERAL jsonb_array_elements(
					CASE
						WHEN jsonb_typeof(wo.details->'links') = 'array'
						THEN wo.details->'links'
						ELSE '[]'::jsonb
					END
				) AS link_element
				WHERE woi.index_id = si.index_id
				  AND jsonb_typeof(link_element) = 'string'
				ORDER BY link_value
				LIMIT 500
			) bounded_links
		) links ON true
		LEFT JOIN LATERAL (
			SELECT jsonb_agg(value ORDER BY value) AS value
			FROM (
				SELECT DISTINCT wo.details->'detected_tech' AS value
				FROM WebObjectsIndex woi
				JOIN WebObjects wo ON wo.object_id = woi.object_id
				WHERE woi.index_id = si.index_id
				  AND wo.details ? 'detected_tech'
				  AND jsonb_typeof(wo.details->'detected_tech') IN ('object', 'array')
				  AND wo.details->'detected_tech' <> '{}'::jsonb
				ORDER BY value
				LIMIT 128
			) bounded_technologies
		) tech ON true
		WHERE ssi.source_id = $1
		ORDER BY si.index_id ASC
		LIMIT $2 OFFSET $3`, sourceID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("source page search: %w", err)
	}
	defer rows.Close() //nolint:errcheck

	results := []SourcePageResult{}
	for rows.Next() {
		var row SourcePageResult
		if err := rows.Scan(
			&row.IndexID,
			&row.SourceID,
			&row.SourceUID,
			&row.PageURL,
			&row.Title,
			&row.DetectedType,
			&row.DetectedLang,
			&row.CreatedAt,
			&row.LastUpdatedAt,
			&row.Links,
			&row.Technologies,
		); err != nil {
			return nil, fmt.Errorf("scan source page result: %w", err)
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate source page results: %w", err)
	}
	return results, nil
}

// SearchScrapedData calls search_scraped_data(q TEXT).
func SearchScrapedData(ctx context.Context, db *Handler, q string, opts SearchFunctionOptions) ([]ScrapedDataSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_scraped_data", []string{"$1"}, []interface{}{q}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	return scanScrapedDataSearchResults(rows)
}

// SearchScrapedDataField calls search_scraped_data_field(field_name TEXT, field_value TEXT).
func SearchScrapedDataField(ctx context.Context, db *Handler, fieldName, fieldValue string, opts SearchFunctionOptions) ([]ScrapedDataSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_scraped_data_field", []string{"$1", "$2"}, []interface{}{fieldName, fieldValue}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	return scanScrapedDataSearchResults(rows)
}

// SearchArtifacts calls search_artifacts(q TEXT).
func SearchArtifacts(ctx context.Context, db *Handler, q string, opts SearchFunctionOptions) ([]ArtifactSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_artifacts", []string{"$1"}, []interface{}{q}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	return scanArtifactSearchResults(rows)
}

// SearchArtifactsField calls search_artifacts_field(field_name TEXT, field_value TEXT).
func SearchArtifactsField(ctx context.Context, db *Handler, fieldName, fieldValue string, opts SearchFunctionOptions) ([]ArtifactSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_artifacts_field", []string{"$1", "$2"}, []interface{}{fieldName, fieldValue}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck
	return scanArtifactSearchResults(rows)
}

// SearchArtifactsFields calls search_artifacts_fields(filters JSONB).
func SearchArtifactsFields(ctx context.Context, db *Handler, filters map[string]string, opts SearchFunctionOptions) ([]ArtifactFieldsSearchResult, error) {
	filterJSON, err := marshalSearchFilters(filters)
	if err != nil {
		return nil, err
	}
	rows, err := queryPostgresSearchFunction(ctx, db, "search_artifacts_fields", []string{"$1::jsonb"}, []interface{}{filterJSON}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var results []ArtifactFieldsSearchResult
	for rows.Next() {
		var row ArtifactFieldsSearchResult
		var matchedFields []byte
		if err := rows.Scan(&row.SourceType, &row.ArtifactID, &row.SourceUID, &row.PageURL, &row.CreatedAt, &row.LastUpdatedAt, &matchedFields, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan artifact fields search result: %w", err)
		}
		row.MatchedFields = json.RawMessage(matchedFields)
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artifact fields search results: %w", err)
	}
	return results, nil
}

// SearchArtifactsByAttribute calls search_artifacts_by_attribute(field_name TEXT, field_value TEXT).
func SearchArtifactsByAttribute(ctx context.Context, db *Handler, fieldName, fieldValue string, opts SearchFunctionOptions) ([]ArtifactAttributeSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_artifacts_by_attribute", []string{"$1", "$2"}, []interface{}{fieldName, fieldValue}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var results []ArtifactAttributeSearchResult
	for rows.Next() {
		var row ArtifactAttributeSearchResult
		if err := rows.Scan(&row.SourceType, &row.ArtifactID, &row.SourceUID, &row.PageURL, &row.AttributeKey, &row.AttributeValue, &row.AttributeType, &row.CreatedAt, &row.LastUpdatedAt, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan artifact attribute search result: %w", err)
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artifact attribute search results: %w", err)
	}
	return results, nil
}

// SearchObjectsByAttribute calls search_objects_by_attribute(field_name TEXT, field_value TEXT).
func SearchObjectsByAttribute(ctx context.Context, db *Handler, fieldName, fieldValue string, opts SearchFunctionOptions) ([]ObjectAttributeSearchResult, error) {
	rows, err := queryPostgresSearchFunction(ctx, db, "search_objects_by_attribute", []string{"$1", "$2"}, []interface{}{fieldName, fieldValue}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var results []ObjectAttributeSearchResult
	for rows.Next() {
		var row ObjectAttributeSearchResult
		var details, attributes sql.NullString
		if err := rows.Scan(&row.SourceType, &row.ObjectID, &row.SourceUID, &row.PageURL, &details, &attributes, &row.CreatedAt, &row.LastUpdatedAt, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan object attribute search result: %w", err)
		}
		row.Details = rawMessageFromNullString(details)
		row.Attributes = rawMessageFromNullString(attributes)
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate object attribute search results: %w", err)
	}
	return results, nil
}

// SearchObjectsByAttributes calls search_objects_by_attributes(filters JSONB).
func SearchObjectsByAttributes(ctx context.Context, db *Handler, filters map[string]string, opts SearchFunctionOptions) ([]ObjectAttributesSearchResult, error) {
	filterJSON, err := marshalSearchFilters(filters)
	if err != nil {
		return nil, err
	}
	rows, err := queryPostgresSearchFunction(ctx, db, "search_objects_by_attributes", []string{"$1::jsonb"}, []interface{}{filterJSON}, opts)
	if err != nil {
		return nil, err
	}
	defer rows.Close() //nolint:errcheck

	var results []ObjectAttributesSearchResult
	for rows.Next() {
		var row ObjectAttributesSearchResult
		var details, attributes, matchedFields sql.NullString
		if err := rows.Scan(&row.SourceType, &row.ObjectID, &row.SourceUID, &row.PageURL, &details, &attributes, &row.CreatedAt, &row.LastUpdatedAt, &matchedFields, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan object attributes search result: %w", err)
		}
		row.Details = rawMessageFromNullString(details)
		row.Attributes = rawMessageFromNullString(attributes)
		row.MatchedFields = rawMessageFromNullString(matchedFields)
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate object attributes search results: %w", err)
	}
	return results, nil
}

func queryPostgresSearchFunction(ctx context.Context, db *Handler, functionName string, functionArgs []string, args []interface{}, opts SearchFunctionOptions) (*sql.Rows, error) {
	if db == nil || *db == nil {
		return nil, fmt.Errorf("database handler is nil")
	}
	if normalizeInformationSeedDBMS((*db).DBMS()) != DBPostgresStr {
		return nil, fmt.Errorf("unsupported database type for PostgreSQL search function %s: %s", functionName, (*db).DBMS())
	}
	if opts.Limit < 0 || opts.Offset < 0 {
		return nil, fmt.Errorf("limit and offset must be non-negative")
	}
	orderBy, ok := searchFunctionOrderBy[functionName]
	if !ok {
		return nil, fmt.Errorf("missing deterministic ordering for PostgreSQL search function %s", functionName)
	}

	query := fmt.Sprintf("SELECT * FROM %s(%s)", functionName, joinFunctionArgs(functionArgs))
	if opts.SourceUID != "" {
		args = append(args, opts.SourceUID)
		query += fmt.Sprintf(" WHERE source_uid = $%d", len(args))
	}
	query += " ORDER BY " + orderBy
	if opts.Limit > 0 {
		args = append(args, opts.Limit)
		query += fmt.Sprintf(" LIMIT $%d", len(args))
	}
	if opts.Offset > 0 {
		args = append(args, opts.Offset)
		query += fmt.Sprintf(" OFFSET $%d", len(args))
	}

	rows, err := (*db).QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("execute PostgreSQL search function %s: %w", functionName, err)
	}
	return rows, nil
}

func joinFunctionArgs(args []string) string {
	if len(args) == 0 {
		return ""
	}
	joined := args[0]
	for _, arg := range args[1:] {
		joined += ", " + arg
	}
	return joined
}

func marshalSearchFilters(filters map[string]string) (string, error) {
	if len(filters) == 0 {
		return "", fmt.Errorf("at least one search filter must be provided")
	}
	filterJSON, err := json.Marshal(filters)
	if err != nil {
		return "", fmt.Errorf("marshal search filters: %w", err)
	}
	return string(filterJSON), nil
}

func scanScrapedDataSearchResults(rows *sql.Rows) ([]ScrapedDataSearchResult, error) {
	var results []ScrapedDataSearchResult
	for rows.Next() {
		var row ScrapedDataSearchResult
		if err := rows.Scan(&row.IndexID, &row.SourceUID, &row.PageURL, &row.JSONField, &row.JSONValue, &row.CreatedAt, &row.LastUpdatedAt, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan scraped data search result: %w", err)
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scraped data search results: %w", err)
	}
	return results, nil
}

func scanArtifactSearchResults(rows *sql.Rows) ([]ArtifactSearchResult, error) {
	var results []ArtifactSearchResult
	for rows.Next() {
		var row ArtifactSearchResult
		if err := rows.Scan(&row.SourceType, &row.ArtifactID, &row.SourceUID, &row.PageURL, &row.JSONField, &row.JSONValue, &row.CreatedAt, &row.LastUpdatedAt, &row.Rank); err != nil {
			return nil, fmt.Errorf("scan artifact search result: %w", err)
		}
		results = append(results, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artifact search results: %w", err)
	}
	return results, nil
}

func rawMessageFromNullString(value sql.NullString) json.RawMessage {
	if !value.Valid {
		return nil
	}
	return json.RawMessage(value.String)
}
