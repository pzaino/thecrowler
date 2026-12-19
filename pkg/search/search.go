// Package search implements the search functionality for TheCrowler.
package search

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

// Searcher is the search engine kernel.
// It generates SQL from dorking queries and returns raw DB rows.
type Searcher struct {
	DB     *cdb.Handler
	Config cfg.Config
}

// QueryResult contains raw DB results. For ordinary search execution the Rows
// cursor yields at most Limit records. API continuation execution may opt into
// one additional internal look-ahead row via PageOverride.LookAhead.
type QueryResult struct {
	Rows    *sql.Rows
	Limit   int
	Offset  int
	HasMore bool
	SQL     string
	Params  []any
}

// NewSearcher creates a new search engine kernel.
func NewSearcher(db *cdb.Handler, cfg cfg.Config) *Searcher {
	return &Searcher{
		DB:     db,
		Config: cfg,
	}
}

// Search performs the standard SearchIndex search. Ordinary execution returns
// at most the requested limit; PageOverride.LookAhead opts into an internal
// look-ahead row for continuation detection.
func (s *Searcher) Search(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	body := sqlSearchIndexBodyNoContent
	if s.Config.API.ReturnContent {
		body = sqlSearchIndexBody
	}
	return s.ExecuteOrderedContext(ctx, body, query, "", "GROUP BY 1, 2, 3, 4, 5, 6, 7 ) AS search_rows ORDER BY created_at DESC, index_id DESC, source_uid ASC, page_url ASC, order_object_id DESC", requested...)
}

// SearchScreenshots searches screenshot metadata. Ordinary execution returns
// at most the requested limit; PageOverride.LookAhead opts into an internal
// look-ahead row for continuation detection.
func (s *Searcher) SearchScreenshots(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchScreenshotsContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchScreenshotsContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlScreenshotBody, query, "", ") AS screenshot_rows ORDER BY created_at DESC, screenshot_link ASC, last_updated_at DESC, source_uid ASC, type ASC, format ASC, width DESC, height DESC, byte_size DESC", requested...)
}

// SearchWebObjects searches stored web objects. Ordinary execution returns at
// most the requested limit; PageOverride.LookAhead opts into an internal
// look-ahead row for continuation detection.
func (s *Searcher) SearchWebObjects(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchWebObjectsContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchWebObjectsContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlWebObjectsBody, query, "", "GROUP BY 1, 2, 3, 4, 5, 6, 7, 8, 9 ) AS webobject_rows ORDER BY created_at DESC, object_id DESC, source_uid ASC, object_hash ASC", requested...)
}

// SearchWebObjectsBySourceID returns one bounded page of stored web objects
// associated with a source. Source IDs are int64 values because the database
// column is BIGINT. Optional FunctionOptions select the page; omitted
// options use the object-query default limit and offset zero. The SQL uses a
// lightweight look-ahead association internally to compute has_more, but the
// returned cursor contains only the requested page rows.
func (s *Searcher) SearchWebObjectsBySourceID(sourceID int64, requested ...FunctionOptions) (*QueryResult, error) {
	return s.SearchWebObjectsBySourceIDContext(context.Background(), sourceID, requested...)
}
func (s *Searcher) SearchWebObjectsBySourceIDContext(ctx context.Context, sourceID int64, requested ...FunctionOptions) (*QueryResult, error) {
	opts, err := requestedObjectPageOptions(requested)
	if err != nil {
		return nil, err
	}
	fetchLimit, err := IncrementPageLimit(opts.Limit)
	if err != nil {
		return nil, err
	}
	params := []any{sourceID, fetchLimit, opts.Offset}
	rows, err := (*s.DB).QueryContext(ctx, sqlWebObjectsBySourceID, params...)
	if err != nil {
		return nil, err
	}
	return &QueryResult{
		Rows:   rows,
		Limit:  opts.Limit,
		Offset: opts.Offset,
		SQL:    sqlWebObjectsBySourceID,
		Params: params,
	}, nil
}

// SearchWebObjectsBySourceUID returns one bounded page of stored web objects
// associated with the stable public identifier of a source. Optional
// FunctionOptions select the page; omitted options use the object-query
// default limit and offset zero. The SQL uses a lightweight look-ahead
// association internally to compute has_more, but the returned cursor contains
// only the requested page rows.
func (s *Searcher) SearchWebObjectsBySourceUID(sourceUID string, requested ...FunctionOptions) (*QueryResult, error) {
	return s.SearchWebObjectsBySourceUIDContext(context.Background(), sourceUID, requested...)
}
func (s *Searcher) SearchWebObjectsBySourceUIDContext(ctx context.Context, sourceUID string, requested ...FunctionOptions) (*QueryResult, error) {
	opts, err := requestedObjectPageOptions(requested)
	if err != nil {
		return nil, err
	}
	fetchLimit, err := IncrementPageLimit(opts.Limit)
	if err != nil {
		return nil, err
	}
	params := []any{sourceUID, fetchLimit, opts.Offset}
	rows, err := (*s.DB).QueryContext(ctx, sqlWebObjectsBySourceUID, params...)
	if err != nil {
		return nil, err
	}
	return &QueryResult{
		Rows:   rows,
		Limit:  opts.Limit,
		Offset: opts.Offset,
		SQL:    sqlWebObjectsBySourceUID,
		Params: params,
	}, nil
}

// SearchScrapedData searches scraped-data JSON documents. Ordinary execution
// returns at most the requested limit; PageOverride.LookAhead opts into an
// internal look-ahead row for continuation detection.
func (s *Searcher) SearchScrapedData(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchScrapedDataContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchScrapedDataContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlScrapedDataBody, query, "", "GROUP BY 1, 2, 3, 4, 5 ) AS scraped_rows ORDER BY collected_at DESC, source_id DESC, source_uid ASC, url ASC, order_object_id DESC", requested...)
}

// SearchCorrelatedSites searches correlated sites for a domain. Ordinary
// execution returns at most the requested limit; PageOverride.LookAhead opts
// into an internal look-ahead row for continuation detection.
func (s *Searcher) SearchCorrelatedSites(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchCorrelatedSitesContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchCorrelatedSitesContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	domain, rawLimit, rawOffset, err := parseSelfContainedSearchInput(query)
	if err != nil {
		return nil, err
	}
	var page PageOverride
	if len(requested) > 0 {
		page = requested[0]
	}
	limit, offset, err := ApplyPageOverride(rawLimit, rawOffset, page)
	if err != nil {
		return nil, err
	}
	fetchLimit := limit
	if page.LookAhead {
		fetchLimit, err = IncrementPageLimit(limit)
		if err != nil {
			return nil, err
		}
	}

	sqlQuery := sqlCorrelatedSitesBody + " ORDER BY created_at DESC, source_id DESC, url ASC, order_netinfo_id DESC NULLS LAST, order_httpinfo_id DESC NULLS LAST LIMIT $2 OFFSET $3;"
	params := []any{domain, fetchLimit, offset}
	rows, err := (*s.DB).QueryContext(ctx, sqlQuery, params...)
	if err != nil {
		return nil, err
	}
	return &QueryResult{
		Rows:   rows,
		Limit:  limit,
		Offset: offset,
		SQL:    sqlQuery,
		Params: params,
	}, nil
}

func parseSelfContainedSearchInput(input string) (string, int, int, error) {
	limit := DefaultObjectPageLimit
	offset := 0
	tokensData := tokenize(input)
	terms := make([]string, 0, len(tokensData))

	for i := 0; i < len(tokensData); i++ {
		value := strings.TrimSpace(tokensData[i].tValue)
		if value == "" {
			continue
		}

		var err error
		value, limit, err = extractControlModifier(value, "limit", limit)
		if err != nil {
			return "", 0, 0, err
		}
		value, offset, err = extractControlModifier(value, "offset", offset)
		if err != nil {
			return "", 0, 0, err
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		switch value {
		case "&limit:", "&limit=", "&offset:", "&offset=":
			if i+1 >= len(tokensData) {
				return "", 0, 0, invalidPagination("%s modifier requires an integer value", strings.TrimPrefix(value, "&"))
			}
			if strings.HasPrefix(value, "&limit") {
				parsed, err := parseControlModifierValue("limit", tokensData[i+1].tValue)
				if err != nil {
					return "", 0, 0, err
				}
				limit = parsed
			} else {
				parsed, err := parseControlModifierValue("offset", tokensData[i+1].tValue)
				if err != nil {
					return "", 0, 0, err
				}
				offset = parsed
			}
			i++
			continue
		}
		terms = append(terms, value)
	}

	domain := strings.TrimSpace(strings.Join(terms, " "))
	if domain == "" {
		return "", 0, 0, errors.New("no valid query provided")
	}
	return domain, limit, offset, nil
}

// SearchNetInfo searches collected network information. Ordinary execution
// returns at most the requested limit; PageOverride.LookAhead opts into an
// internal look-ahead row for continuation detection.
func (s *Searcher) SearchNetInfo(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchNetInfoContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchNetInfoContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlNetInfoBody, query, "", "GROUP BY 1, 2, 3, 4 ) AS netinfo_rows ORDER BY created_at DESC, netinfo_id DESC, source_uid ASC, last_updated_at DESC", requested...)
}

// SearchHTTPInfo searches collected HTTP information. Ordinary execution
// returns at most the requested limit; PageOverride.LookAhead opts into an
// internal look-ahead row for continuation detection.
func (s *Searcher) SearchHTTPInfo(query string, requested ...PageOverride) (*QueryResult, error) {
	return s.SearchHTTPInfoContext(context.Background(), query, requested...)
}
func (s *Searcher) SearchHTTPInfoContext(ctx context.Context, query string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlHTTPInfoBody, query, "", "GROUP BY 1, 2, 3, 4 ) AS httpinfo_rows ORDER BY created_at DESC, httpinfo_id DESC, source_uid ASC, last_updated_at DESC", requested...)
}
