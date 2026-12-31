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

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	search "github.com/pzaino/thecrowler/v2/pkg/search"
)

const noQueryProvided = "no query provided"

func searchEngine(db *cdb.Handler) *search.Searcher {
	return search.NewSearcher(db, config)
}

// decodeStoredJSONInto normalizes stored PostgreSQL JSONB before decoding it
// into a typed API response structure. Unsafe numerical identifiers become
// exact strings so arbitrary map fields never round through float64 while
// typed scalar fields keep their established representations.
func decodeStoredJSONInto(raw []byte, dst any) error {
	normalized, err := cmn.NormalizeJSONDocument(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(normalized, dst)
}

// requestSearchQuery retains the historical helper contract for legacy
// callers. New search paths use requestSearchQueryWithPage so pagination is
// passed as structured options rather than appended to the search value.
func requestSearchQuery(raw string, qType int, target interface{}, value func() string, pagination func() (int, int)) (string, error) {
	if qType == getQuery {
		return raw, nil
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(raw)), target); err != nil {
		return "", err
	}
	query := strings.TrimSpace(value())
	if query == "" {
		return "", errors.New(noQueryProvided)
	}
	if pagination != nil {
		limit, offset := pagination()
		if limit < 0 || offset < 0 {
			return "", errors.New("limit and offset must be non-negative")
		}
		if limit > 0 {
			query += "&limit:" + strconv.Itoa(limit)
		}
		if offset > 0 {
			query += "&offset:" + strconv.Itoa(offset)
		}
	}
	return query, nil
}

func requestSearchQueryWithPage(raw string, qType int, target interface{}, value func() string, requestedPage search.PageOverride) (string, search.PageOverride, error) {
	if qType == getQuery {
		return raw, requestedPage, nil
	}
	body := strings.TrimSpace(raw)
	if err := json.Unmarshal([]byte(body), target); err != nil {
		return "", search.PageOverride{}, newSearchRequestBadRequest("invalid JSON request body: %v", err)
	}
	page, err := parsePaginationJSONFields([]byte(body))
	if err != nil {
		return "", search.PageOverride{}, err
	}
	query := strings.TrimSpace(value())
	if query == "" {
		return "", search.PageOverride{}, newSearchRequestBadRequest(noQueryProvided)
	}
	return query, page, nil
}

func requestedPageOverride(requested []search.PageOverride) search.PageOverride {
	if len(requested) > 0 {
		return requested[0]
	}
	return search.PageOverride{}
}

// apiLookAheadPage opts the API search boundary into fetching one internal
// limit-plus-one row for continuation metadata. Ordinary Go users of
// pkg/search leave LookAhead false and receive at most their requested rows.
func apiLookAheadPage(page search.PageOverride) search.PageOverride {
	page.LookAhead = true
	return page
}

func trimPageSlice[T any](items []T, limit int) ([]T, bool) {
	if limit > 0 && len(items) > limit {
		return items[:limit], true
	}
	return items, false
}

func pageNextOffset(offset, count int, hasMore bool) (*int, error) {
	if !hasMore {
		return nil, nil
	}
	next, err := search.NextPageOffset(offset, count)
	if err != nil {
		return nil, err
	}
	return &next, nil
}

func parseGeneralSearchRequest(raw string, requested search.PageOverride) (string, search.PageOverride, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "{") {
		// Preserve the historical raw dorking-expression POST body.
		return raw, requested, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &fields); err != nil {
		return "", search.PageOverride{}, newSearchRequestBadRequest("invalid JSON request body: %v", err)
	}
	if fields == nil {
		return "", search.PageOverride{}, newSearchRequestBadRequest("invalid JSON request body: expected object")
	}
	page, err := parsePaginationJSONFields([]byte(trimmed))
	if err != nil {
		return "", search.PageOverride{}, err
	}
	rawQuery, ok := fields["q"]
	if !ok {
		return "", search.PageOverride{}, newSearchRequestBadRequest("query parameter 'q' is required")
	}
	var query string
	if err := json.Unmarshal(rawQuery, &query); err != nil {
		return "", search.PageOverride{}, newSearchRequestBadRequest("invalid q value: must be a string")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return "", search.PageOverride{}, newSearchRequestBadRequest("query parameter 'q' is required")
	}
	return query, page, nil
}

func performSearch(ctx context.Context, query string, db *cdb.Handler, requested ...search.PageOverride) (SearchResult, error) {
	searchQuery, page, err := parseGeneralSearchRequest(query, requestedPageOverride(requested))
	if err != nil {
		return SearchResult{}, err
	}
	result, err := searchEngine(db).SearchContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return SearchResult{}, err
	}
	defer result.Rows.Close() //nolint:errcheck

	response := SearchResult{Items: []SearchResultItem{}}
	for result.Rows.Next() {
		var sourceUID, title, link, summary, docType, lang, snippet sql.NullString
		if err := result.Rows.Scan(&sourceUID, &title, &link, &summary, &docType, &lang, &snippet); err != nil {
			return SearchResult{}, err
		}
		item := SearchResultItem{
			SourceUID: sourceUID.String,
			Title:     title.String,
			Link:      link.String,
			Summary:   summary.String,
			DocType:   docType.String,
			Lang:      lang.String,
			Snippet:   snippet.String,
		}
		response.Items = append(response.Items, item)
	}
	if err := result.Rows.Err(); err != nil {
		return SearchResult{}, err
	}
	response.Items, result.HasMore = trimPageSlice(response.Items, result.Limit)
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return SearchResult{}, err
	}
	response.Queries.NextOffset = nextOffset
	return response, nil
}

func performScreenshotSearch(ctx context.Context, query string, qType int, db *cdb.Handler, requested ...search.PageOverride) (ScreenshotResponse, error) {
	var req ScreenshotRequest
	searchQuery, page, err := requestSearchQueryWithPage(query, qType, &req, func() string { return req.URL }, requestedPageOverride(requested))
	if err != nil {
		return ScreenshotResponse{}, err
	}
	result, err := searchEngine(db).SearchScreenshotsContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return ScreenshotResponse{}, err
	}
	defer result.Rows.Close() //nolint:errcheck

	response := ScreenshotResponse{Items: []ScreenshotRow{}}
	for result.Rows.Next() {
		var row ScreenshotRow
		if err := result.Rows.Scan(&row.SourceUID, &row.Link, &row.CreatedAt, &row.LastUpdatedAt, &row.Type, &row.Format, &row.Width, &row.Height, &row.ByteSize); err != nil {
			return ScreenshotResponse{}, err
		}
		response.Items = append(response.Items, row)
	}
	if err := result.Rows.Err(); err != nil {
		return ScreenshotResponse{}, err
	}
	response.Items, result.HasMore = trimPageSlice(response.Items, result.Limit)
	response.Limit, response.Offset = result.Limit, result.Offset
	response.Count = len(response.Items)
	response.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return ScreenshotResponse{}, err
	}
	response.NextOffset = nextOffset
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	response.Queries.NextOffset = nextOffset
	if len(response.Items) > 0 {
		legacy := response.Items[0]
		response.SourceUID = legacy.SourceUID
		response.Link = legacy.Link
		response.CreatedAt = legacy.CreatedAt
		response.LastUpdatedAt = legacy.LastUpdatedAt
		response.Type = legacy.Type
		response.Format = legacy.Format
		response.Width = legacy.Width
		response.Height = legacy.Height
		response.ByteSize = legacy.ByteSize
	}
	return response, nil
}

func performWebObjectSearch(ctx context.Context, query string, qType int, db *cdb.Handler, requested ...search.PageOverride) (WebObjectResponse, error) {
	var req WebObjectRequest
	searchQuery, page, err := requestSearchQueryWithPage(query, qType, &req, func() string { return req.URL }, requestedPageOverride(requested))
	if err != nil {
		return WebObjectResponse{}, err
	}
	result, err := searchEngine(db).SearchWebObjectsContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return WebObjectResponse{}, err
	}
	return readWebObjects(result)
}

func performWebObjectSearchBySourceID(ctx context.Context, sourceID int64, db *cdb.Handler, requested ...search.FunctionOptions) (WebObjectResponse, error) {
	var raw search.FunctionOptions
	if len(requested) > 0 {
		raw = requested[0]
	}
	opts, err := search.NormalizeObjectPageOptions(raw)
	if err != nil {
		return WebObjectResponse{}, err
	}
	result, err := searchEngine(db).SearchWebObjectsBySourceIDContext(ctx, sourceID, opts)
	if err != nil {
		return WebObjectResponse{}, err
	}
	return readSourceWebObjects(result)
}

func performWebObjectSearchBySourceUID(ctx context.Context, sourceUID string, db *cdb.Handler, requested ...search.FunctionOptions) (WebObjectResponse, error) {
	var raw search.FunctionOptions
	if len(requested) > 0 {
		raw = requested[0]
	}
	opts, err := search.NormalizeObjectPageOptions(raw)
	if err != nil {
		return WebObjectResponse{}, err
	}
	result, err := searchEngine(db).SearchWebObjectsBySourceUIDContext(ctx, sourceUID, opts)
	if err != nil {
		return WebObjectResponse{}, err
	}
	return readSourceWebObjects(result)
}

// readWebObjects scans the generic /v1/search/webobject projection, which
// does not select a page URL. Source-specific endpoints use
// readSourceWebObjects with their page URL and has_more projection.
func readWebObjects(result *search.QueryResult) (WebObjectResponse, error) {
	return readWebObjectRows(result, func(row *WebObjectRow, details *[]byte) (bool, error) {
		return false, result.Rows.Scan(
			&row.SourceUID,
			&row.ObjectLink,
			&row.CreatedAt,
			&row.LastUpdatedAt,
			&row.ObjectType,
			&row.ObjectHash,
			&row.ObjectContent,
			&row.ObjectHTML,
			details,
		)
	})
}

func readSourceWebObjects(result *search.QueryResult) (WebObjectResponse, error) {
	response, err := readWebObjectRows(result, func(row *WebObjectRow, details *[]byte) (bool, error) {
		var hasMore bool
		err := result.Rows.Scan(
			&row.SourceUID,
			&row.PageURL,
			&row.ObjectLink,
			&row.CreatedAt,
			&row.LastUpdatedAt,
			&row.ObjectType,
			&row.ObjectHash,
			&row.ObjectContent,
			&row.ObjectHTML,
			details,
			&hasMore,
		)
		return hasMore, err
	})
	if err != nil {
		return WebObjectResponse{}, err
	}
	if response.Items == nil {
		response.Items = []WebObjectRow{}
	}
	return response, nil
}

func readWebObjectRows(result *search.QueryResult, scan func(*WebObjectRow, *[]byte) (bool, error)) (WebObjectResponse, error) {
	defer result.Rows.Close() //nolint:errcheck
	response := WebObjectResponse{Items: []WebObjectRow{}}
	rowHasMore := false
	for result.Rows.Next() {
		var row WebObjectRow
		var details []byte
		hasMore, err := scan(&row, &details)
		if err != nil {
			return WebObjectResponse{}, err
		}
		if hasMore {
			rowHasMore = true
		}
		if !json.Valid(details) {
			return WebObjectResponse{}, fmt.Errorf("invalid WebObjects.details JSON for %q", row.ObjectLink)
		}
		canonical, err := cmn.CanonicalizeJSONDocumentForEncoding(details)
		if err != nil {
			return WebObjectResponse{}, fmt.Errorf("canonicalizing WebObjects.details JSON for %q: %w", row.ObjectLink, err)
		}
		row.Details = append(json.RawMessage(nil), canonical...)
		response.Items = append(response.Items, row)
	}
	if err := result.Rows.Err(); err != nil {
		return WebObjectResponse{}, err
	}
	var trimmedMore bool
	response.Items, trimmedMore = trimPageSlice(response.Items, result.Limit)
	result.HasMore = result.HasMore || rowHasMore || trimmedMore
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return WebObjectResponse{}, err
	}
	response.Queries.NextOffset = nextOffset
	return response, nil
}

func performScrapedDataSearch(ctx context.Context, query string, qType int, db *cdb.Handler, requested ...search.PageOverride) (ScrapedDataResponse, error) {
	var req ScrapedDataRequest
	searchQuery, page, err := requestSearchQueryWithPage(query, qType, &req, func() string { return req.URL }, requestedPageOverride(requested))
	if err != nil {
		return ScrapedDataResponse{}, err
	}
	result, err := searchEngine(db).SearchScrapedDataContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return ScrapedDataResponse{}, err
	}
	defer result.Rows.Close() //nolint:errcheck
	response := ScrapedDataResponse{Items: []ScrapedDataRow{}}
	for result.Rows.Next() {
		var row ScrapedDataRow
		var sourceID sql.NullInt64
		var sourceUID, pageURL, collectedAt sql.NullString
		var details []byte
		if err := result.Rows.Scan(&sourceID, &sourceUID, &pageURL, &collectedAt, &details); err != nil {
			return ScrapedDataResponse{}, err
		}
		row.SourceID = uint64(sourceID.Int64)
		row.SourceUID = sourceUID.String
		row.URL = pageURL.String
		row.CollectedAt = collectedAt.String
		if len(details) > 0 {
			decoded, decodeErr := cmn.DecodeJSONUseNumber(details)
			if decodeErr != nil {
				return ScrapedDataResponse{}, decodeErr
			}
			object, ok := decoded.(map[string]interface{})
			if !ok {
				return ScrapedDataResponse{}, fmt.Errorf("collected-data details is not a JSON object")
			}
			if prepared, ok := cmn.PrepareJSONValueForEncoding(object).(map[string]interface{}); ok {
				object = prepared
			}
			row.Details = object
		}
		response.Items = append(response.Items, row)
	}
	if err := result.Rows.Err(); err != nil {
		return ScrapedDataResponse{}, err
	}
	response.Items, result.HasMore = trimPageSlice(response.Items, result.Limit)
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return ScrapedDataResponse{}, err
	}
	response.Queries.NextOffset = nextOffset
	return response, nil
}

func performCorrelatedSitesSearch(ctx context.Context, query string, qType int, db *cdb.Handler, requested ...search.PageOverride) (CorrelatedSitesResponse, error) {
	var req CorrelatedSitesRequest
	searchQuery, page, err := requestSearchQueryWithPage(query, qType, &req, func() string { return req.URL }, requestedPageOverride(requested))
	if err != nil {
		return CorrelatedSitesResponse{}, err
	}
	result, err := searchEngine(db).SearchCorrelatedSitesContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return CorrelatedSitesResponse{}, err
	}
	defer result.Rows.Close() //nolint:errcheck
	response := CorrelatedSitesResponse{Items: []CorrelatedSitesRow{}}
	for result.Rows.Next() {
		var row CorrelatedSitesRow
		var createdAt sql.NullString
		var whois, ssl []byte
		if err := result.Rows.Scan(&row.SourceID, &row.SourceUID, &row.URL, &createdAt, &whois, &ssl); err != nil {
			return CorrelatedSitesResponse{}, err
		}
		if whois != nil {
			if err := decodeStoredJSONInto(whois, &row.WHOIS); err != nil {
				return CorrelatedSitesResponse{}, err
			}
		}
		if ssl != nil {
			if err := decodeStoredJSONInto(ssl, &row.SSLInfo); err != nil {
				return CorrelatedSitesResponse{}, err
			}
		}
		response.Items = append(response.Items, row)
	}
	if err := result.Rows.Err(); err != nil {
		return CorrelatedSitesResponse{}, err
	}
	response.Items, result.HasMore = trimPageSlice(response.Items, result.Limit)
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return CorrelatedSitesResponse{}, err
	}
	response.Queries.NextOffset = nextOffset
	return response, nil
}

func performNetInfoSearch(ctx context.Context, query string, qType int, db *cdb.Handler, requested ...search.PageOverride) (NetInfoResponse, error) {
	var req titleSearchRequest
	searchQuery, page, err := requestSearchQueryWithPage(query, qType, &req, func() string { return req.Title }, requestedPageOverride(requested))
	if err != nil {
		return NetInfoResponse{}, err
	}
	result, err := searchEngine(db).SearchNetInfoContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return NetInfoResponse{}, err
	}
	defer result.Rows.Close() //nolint:errcheck
	response := NetInfoResponse{Items: []NetInfoRow{}}
	for result.Rows.Next() {
		var row NetInfoRow
		var details []byte
		if err := result.Rows.Scan(&row.SourceUID, &row.CreatedAt, &row.LastUpdatedAt, &details); err != nil {
			return NetInfoResponse{}, err
		}
		if details != nil {
			if err := decodeStoredJSONInto(details, &row.Details); err != nil {
				return NetInfoResponse{}, err
			}
		}
		response.Items = append(response.Items, row)
	}
	if err := result.Rows.Err(); err != nil {
		return NetInfoResponse{}, err
	}
	response.Items, result.HasMore = trimPageSlice(response.Items, result.Limit)
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return NetInfoResponse{}, err
	}
	response.Queries.NextOffset = nextOffset
	return response, nil
}

func performHTTPInfoSearch(ctx context.Context, query string, qType int, db *cdb.Handler, requested ...search.PageOverride) (HTTPInfoResponse, error) {
	var req titleSearchRequest
	searchQuery, page, err := requestSearchQueryWithPage(query, qType, &req, func() string { return req.Title }, requestedPageOverride(requested))
	if err != nil {
		return HTTPInfoResponse{}, err
	}
	result, err := searchEngine(db).SearchHTTPInfoContext(ctx, searchQuery, apiLookAheadPage(page))
	if err != nil {
		return HTTPInfoResponse{}, err
	}
	defer result.Rows.Close() //nolint:errcheck
	response := HTTPInfoResponse{Items: []HTTPInfoRow{}}
	for result.Rows.Next() {
		var row HTTPInfoRow
		var details []byte
		if err := result.Rows.Scan(&row.SourceUID, &row.CreatedAt, &row.LastUpdatedAt, &details); err != nil {
			return HTTPInfoResponse{}, err
		}
		if details != nil {
			if err := decodeStoredJSONInto(details, &row.Details); err != nil {
				return HTTPInfoResponse{}, err
			}
		}
		response.Items = append(response.Items, row)
	}
	if err := result.Rows.Err(); err != nil {
		return HTTPInfoResponse{}, err
	}
	response.Items, result.HasMore = trimPageSlice(response.Items, result.Limit)
	response.Queries.Limit, response.Queries.Offset = result.Limit, result.Offset
	response.Queries.HasMore = result.HasMore
	nextOffset, err := pageNextOffset(result.Offset, len(response.Items), result.HasMore)
	if err != nil {
		return HTTPInfoResponse{}, err
	}
	response.Queries.NextOffset = nextOffset
	return response, nil
}
