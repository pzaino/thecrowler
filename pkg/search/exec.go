// Package search implements the search functionality for TheCrowler.
package search

import (
	"context"
	"strconv"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

// ExecParsed executes a parsed query and returns the results.
func (s *Searcher) ExecParsed(p *ParsedQuery) (*QueryResult, error) {
	return s.ExecParsedContext(context.Background(), p)
}

// ExecParsedContext executes a parsed query with the request context. Ordinary
// execution returns a cursor bounded by the parsed effective limit. When the
// query was parsed with PageOverride.LookAhead enabled, the database bind uses
// the internal limit-plus-one value so API continuation callers can determine
// whether more rows exist.
func (s *Searcher) ExecParsedContext(ctx context.Context, p *ParsedQuery) (*QueryResult, error) {
	fetchLimit := p.limit
	if p.lookAhead {
		var err error
		fetchLimit, err = IncrementPageLimit(p.limit)
		if err != nil {
			return nil, err
		}
	}
	sqlQuery := p.sqlQuery
	params := append([]any(nil), p.sqlParams...)
	if len(params) < 2 {
		return nil, invalidPagination("parsed query is missing bound pagination parameters")
	}
	// The last two parser parameters are the effective limit and offset. Use the
	// requested limit for ordinary execution; API continuation execution opted in
	// to one bounded internal look-ahead row. QueryResult always reports the
	// effective requested limit.
	params[len(params)-2] = fetchLimit

	limitIndex := len(params) - 1
	offsetIndex := len(params)

	sqlQuery += " LIMIT $" + strconv.Itoa(limitIndex) +
		" OFFSET $" + strconv.Itoa(offsetIndex) + ";"
	cmn.DebugMsg(cmn.DbgLvlDebug3, "Generated SQL query: %s; parameters: %v", sqlQuery, params)

	rows, err := (*s.DB).QueryContext(ctx, sqlQuery, params...)
	if err != nil {
		return nil, err
	}

	return &QueryResult{
		Rows:   rows,
		Limit:  p.limit,
		Offset: p.offset,
		SQL:    sqlQuery,
		Params: params,
	}, nil
}

// Execute parses a dorking query against queryBody and executes it with
// pagination. Callers that need a custom ORDER BY should use ExecuteOrdered.
func (s *Searcher) Execute(queryBody, query, parsingType string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteContext(context.Background(), queryBody, query, parsingType, requested...)
}
func (s *Searcher) ExecuteContext(ctx context.Context, queryBody, query, parsingType string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(ctx, queryBody, query, parsingType, "", requested...)
}

// ExecuteOrdered parses and executes a dorking query, appending orderBy before
// the LIMIT and OFFSET clauses. Ordinary execution returns at most the effective
// requested limit; PageOverride.LookAhead opts into one internal look-ahead row
// for API continuation detection.
func (s *Searcher) ExecuteOrdered(queryBody, query, parsingType, orderBy string, requested ...PageOverride) (*QueryResult, error) {
	return s.ExecuteOrderedContext(context.Background(), queryBody, query, parsingType, orderBy, requested...)
}
func (s *Searcher) ExecuteOrderedContext(ctx context.Context, queryBody, query, parsingType, orderBy string, requested ...PageOverride) (*QueryResult, error) {
	var page PageOverride
	if len(requested) > 0 {
		page = requested[0]
	}
	parsed, err := s.ParseAdvancedQueryWithPage(queryBody, query, parsingType, page)
	if err != nil {
		return nil, err
	}
	if orderBy != "" {
		parsed.sqlQuery += " " + orderBy
	}
	return s.ExecParsedContext(ctx, &parsed)
}
