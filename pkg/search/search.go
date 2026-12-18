// Package search implements the search functionality for TheCrowler.
package search

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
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

// QueryResult contains raw DB results.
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

// Search performs the standard SearchIndex search.
func (s *Searcher) Search(query string) (*QueryResult, error) {
	return s.SearchContext(context.Background(), query)
}
func (s *Searcher) SearchContext(ctx context.Context, query string) (*QueryResult, error) {
	body := sqlSearchIndexBodyNoContent
	if s.Config.API.ReturnContent {
		body = sqlSearchIndexBody
	}
	return s.ExecuteContext(ctx, body, query, "")
}

// SearchScreenshots searches screenshot metadata.
func (s *Searcher) SearchScreenshots(query string) (*QueryResult, error) {
	return s.SearchScreenshotsContext(context.Background(), query)
}
func (s *Searcher) SearchScreenshotsContext(ctx context.Context, query string) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlScreenshotBody, query, "", "ORDER BY s.created_at DESC")
}

// SearchWebObjects searches stored web objects.
func (s *Searcher) SearchWebObjects(query string) (*QueryResult, error) {
	return s.SearchWebObjectsContext(context.Background(), query)
}
func (s *Searcher) SearchWebObjectsContext(ctx context.Context, query string) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlWebObjectsBody, query, "", "ORDER BY wo.created_at DESC")
}

// SearchWebObjectsBySourceID returns one bounded page of stored web objects
// associated with a source. Source IDs are int64 values because the database
// column is BIGINT. Optional FunctionOptions select the page; omitted
// options use the object-query default limit and offset zero.
func (s *Searcher) SearchWebObjectsBySourceID(sourceID int64, requested ...FunctionOptions) (*QueryResult, error) {
	return s.SearchWebObjectsBySourceIDContext(context.Background(), sourceID, requested...)
}
func (s *Searcher) SearchWebObjectsBySourceIDContext(ctx context.Context, sourceID int64, requested ...FunctionOptions) (*QueryResult, error) {
	opts, err := requestedObjectPageOptions(requested)
	if err != nil {
		return nil, err
	}
	params := []any{sourceID, opts.Limit + 1, opts.Offset}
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
// default limit and offset zero.
func (s *Searcher) SearchWebObjectsBySourceUID(sourceUID string, requested ...FunctionOptions) (*QueryResult, error) {
	return s.SearchWebObjectsBySourceUIDContext(context.Background(), sourceUID, requested...)
}
func (s *Searcher) SearchWebObjectsBySourceUIDContext(ctx context.Context, sourceUID string, requested ...FunctionOptions) (*QueryResult, error) {
	opts, err := requestedObjectPageOptions(requested)
	if err != nil {
		return nil, err
	}
	params := []any{sourceUID, opts.Limit + 1, opts.Offset}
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

// SearchScrapedData searches scraped-data JSON documents.
func (s *Searcher) SearchScrapedData(query string) (*QueryResult, error) {
	return s.SearchScrapedDataContext(context.Background(), query)
}
func (s *Searcher) SearchScrapedDataContext(ctx context.Context, query string) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlScrapedDataBody+" (", query, "", ") ORDER BY sd.last_updated_at DESC")
}

// SearchCorrelatedSites searches correlated sites for a domain.
func (s *Searcher) SearchCorrelatedSites(query string) (*QueryResult, error) {
	return s.SearchCorrelatedSitesContext(context.Background(), query)
}
func (s *Searcher) SearchCorrelatedSitesContext(ctx context.Context, query string) (*QueryResult, error) {
	domain, limit, offset, err := parseSelfContainedSearchInput(query)
	if err != nil {
		return nil, err
	}

	sqlQuery := sqlCorrelatedSitesBody + " ORDER BY created_at DESC LIMIT $2 OFFSET $3;"
	params := []any{domain, limit, offset}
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
	limit := 10
	offset := 0
	tokensData := tokenize(input)
	terms := make([]string, 0, len(tokensData))

	for i := 0; i < len(tokensData); i++ {
		value := strings.TrimSpace(tokensData[i].tValue)
		if value == "" {
			continue
		}

		var parsed int
		if value, parsed = extractControlModifier(value, "limit", limit); parsed != limit || strings.TrimSpace(value) != strings.TrimSpace(tokensData[i].tValue) {
			limit = parsed
		}
		if value, parsed = extractControlModifier(value, "offset", offset); parsed != offset || strings.TrimSpace(value) != strings.TrimSpace(tokensData[i].tValue) {
			offset = parsed
		}
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		switch value {
		case "&limit:", "&limit=", "&offset:", "&offset=":
			if i+1 >= len(tokensData) {
				continue
			}
			nextValue := strings.TrimSpace(tokensData[i+1].tValue)
			if nextValue == "" {
				continue
			}
			if n, err := strconv.Atoi(nextValue); err == nil {
				if strings.HasPrefix(value, "&limit") {
					limit = n
				} else {
					offset = n
				}
				i++
			}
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

// SearchNetInfo searches collected network information.
func (s *Searcher) SearchNetInfo(query string) (*QueryResult, error) {
	return s.SearchNetInfoContext(context.Background(), query)
}
func (s *Searcher) SearchNetInfoContext(ctx context.Context, query string) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlNetInfoBody, query, "", "ORDER BY ni.created_at DESC")
}

// SearchHTTPInfo searches collected HTTP information.
func (s *Searcher) SearchHTTPInfo(query string) (*QueryResult, error) {
	return s.SearchHTTPInfoContext(context.Background(), query)
}
func (s *Searcher) SearchHTTPInfoContext(ctx context.Context, query string) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, sqlHTTPInfoBody, query, "", "ORDER BY hi.created_at DESC")
}
