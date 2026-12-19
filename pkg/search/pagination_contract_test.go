package search

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func captureObjectSearch(t *testing.T, call func(*Searcher) (*QueryResult, error)) (*objectPaginationTestHandler, error) {
	t.Helper()
	handler := &objectPaginationTestHandler{}
	var dbHandler cdb.Handler = handler
	_, err := call(NewSearcher(&dbHandler, cfg.Config{}))
	return handler, err
}

func TestGenericObjectSearchesExecuteBoundedLookAheadWithDeterministicOrdering(t *testing.T) {
	tests := []struct {
		name          string
		orderFragment string
		call          func(*Searcher) (*QueryResult, error)
	}{
		{
			name:          "general search",
			orderFragment: "ORDER BY created_at DESC, index_id DESC, source_uid ASC, page_url ASC",
			call: func(s *Searcher) (*QueryResult, error) {
				return s.SearchContext(context.Background(), "example", PageOverride{Limit: 101, LimitSet: true, Offset: 7, OffsetSet: true, LookAhead: true})
			},
		},
		{
			name:          "screenshots",
			orderFragment: "ORDER BY created_at DESC, screenshot_link ASC, last_updated_at DESC",
			call: func(s *Searcher) (*QueryResult, error) {
				return s.SearchScreenshotsContext(context.Background(), "example", PageOverride{Limit: 101, LimitSet: true, Offset: 7, OffsetSet: true, LookAhead: true})
			},
		},
		{
			name:          "web objects",
			orderFragment: "ORDER BY created_at DESC, object_id DESC, source_uid ASC, object_hash ASC",
			call: func(s *Searcher) (*QueryResult, error) {
				return s.SearchWebObjectsContext(context.Background(), "example", PageOverride{Limit: 101, LimitSet: true, Offset: 7, OffsetSet: true, LookAhead: true})
			},
		},
		{
			name:          "scraped data",
			orderFragment: "ORDER BY collected_at DESC, source_id DESC, source_uid ASC, url ASC",
			call: func(s *Searcher) (*QueryResult, error) {
				return s.SearchScrapedDataContext(context.Background(), "example", PageOverride{Limit: 101, LimitSet: true, Offset: 7, OffsetSet: true, LookAhead: true})
			},
		},
		{
			name:          "netinfo",
			orderFragment: "ORDER BY created_at DESC, netinfo_id DESC, source_uid ASC, last_updated_at DESC",
			call: func(s *Searcher) (*QueryResult, error) {
				return s.SearchNetInfoContext(context.Background(), "example", PageOverride{Limit: 101, LimitSet: true, Offset: 7, OffsetSet: true, LookAhead: true})
			},
		},
		{
			name:          "httpinfo",
			orderFragment: "ORDER BY created_at DESC, httpinfo_id DESC, source_uid ASC, last_updated_at DESC",
			call: func(s *Searcher) (*QueryResult, error) {
				return s.SearchHTTPInfoContext(context.Background(), "example", PageOverride{Limit: 101, LimitSet: true, Offset: 7, OffsetSet: true, LookAhead: true})
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := captureObjectSearch(t, tc.call)
			if err == nil || !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "unexpected QueryContext call") {
				t.Fatalf("expected captured query error, got %v", err)
			}
			if !strings.Contains(handler.lastQuery, tc.orderFragment) {
				t.Fatalf("query missing deterministic order %q: %s", tc.orderFragment, handler.lastQuery)
			}
			if got := strings.Count(handler.lastQuery, "LIMIT $"); got != 1 {
				t.Fatalf("query has %d LIMIT clauses, want 1: %s", got, handler.lastQuery)
			}
			if got := strings.Count(handler.lastQuery, "OFFSET $"); got != 1 {
				t.Fatalf("query has %d OFFSET clauses, want 1: %s", got, handler.lastQuery)
			}
			if strings.Count(handler.lastQuery, "(") != strings.Count(handler.lastQuery, ")") {
				t.Fatalf("query parentheses are unbalanced: %s", handler.lastQuery)
			}
			if len(handler.lastArgs) < 2 {
				t.Fatalf("query args missing pagination: %#v", handler.lastArgs)
			}
			if got := handler.lastArgs[len(handler.lastArgs)-2]; got != 102 {
				t.Fatalf("bound look-ahead limit = %#v, want 102", got)
			}
			if got := handler.lastArgs[len(handler.lastArgs)-1]; got != 7 {
				t.Fatalf("bound offset = %#v, want 7", got)
			}
		})
	}
}

func TestGrandfatheredLargeLimitsAreNotCapped(t *testing.T) {
	for _, limit := range []int{101, 1000, 1000000} {
		t.Run(strconv.Itoa(limit), func(t *testing.T) {
			handler, err := captureObjectSearch(t, func(s *Searcher) (*QueryResult, error) {
				return s.SearchNetInfoContext(context.Background(), "example", PageOverride{Limit: limit, LimitSet: true})
			})
			if err == nil {
				t.Fatal("expected captured query error")
			}
			if got := handler.lastArgs[len(handler.lastArgs)-2]; got != limit {
				t.Fatalf("bound ordinary limit = %#v, want %d", got, limit)
			}
		})
	}
}

func TestGenericSearchRejectsUnrepresentablePaginationBeforeDatabase(t *testing.T) {
	for _, opts := range []PageOverride{
		{Limit: math.MaxInt, LimitSet: true},
		{Offset: math.MaxInt, OffsetSet: true},
		{Limit: math.MaxInt - 5, Offset: 6, LimitSet: true, OffsetSet: true},
	} {
		handler := &objectPaginationTestHandler{}
		var dbHandler cdb.Handler = handler
		if _, err := NewSearcher(&dbHandler, cfg.Config{}).SearchWebObjectsContext(context.Background(), "example", opts); !errors.Is(err, ErrInvalidPagination) {
			t.Fatalf("SearchWebObjectsContext(%+v) error = %v, want ErrInvalidPagination", opts, err)
		}
		if handler.lastQuery != "" {
			t.Fatalf("invalid pagination reached the database: %s", handler.lastQuery)
		}
	}
}

func TestLiteralURLQueryParametersAreNotConsumedAsPagination(t *testing.T) {
	literalURL := "https://example.test/search?q=one&limit=5&offset=2"
	handler, err := captureObjectSearch(t, func(s *Searcher) (*QueryResult, error) {
		return s.SearchNetInfoContext(context.Background(), literalURL)
	})
	if err == nil {
		t.Fatal("expected captured query error")
	}
	if got := handler.lastArgs[0]; got != "%"+strings.ToLower(literalURL)+"%" {
		t.Fatalf("search parameter = %#v, want full literal URL", got)
	}
	if got := handler.lastArgs[len(handler.lastArgs)-2]; got != DefaultObjectPageLimit {
		t.Fatalf("default ordinary limit = %#v, want %d", got, DefaultObjectPageLimit)
	}
	if got := handler.lastArgs[len(handler.lastArgs)-1]; got != 0 {
		t.Fatalf("default offset = %#v, want 0", got)
	}
}

func TestExplicitPageOverridesEmbeddedModifiers(t *testing.T) {
	handler, err := captureObjectSearch(t, func(s *Searcher) (*QueryResult, error) {
		return s.SearchWebObjectsContext(context.Background(), "example &limit:25 &offset:5",
			PageOverride{Limit: 1000, LimitSet: true, Offset: 0, OffsetSet: true, LookAhead: true})
	})
	if err == nil {
		t.Fatal("expected captured query error")
	}
	if got := handler.lastArgs[len(handler.lastArgs)-2]; got != 1001 {
		t.Fatalf("bound look-ahead limit = %#v, want 1001", got)
	}
	if got := handler.lastArgs[len(handler.lastArgs)-1]; got != 0 {
		t.Fatalf("bound offset = %#v, want 0", got)
	}
}

func TestMalformedEmbeddedPaginationIsRejectedNotSearched(t *testing.T) {
	for _, query := range []string{"example &limit:abc", "example &offset=-1", "example &limit=999999999999999999999999999"} {
		handler := &objectPaginationTestHandler{}
		var dbHandler cdb.Handler = handler
		if _, err := NewSearcher(&dbHandler, cfg.Config{}).SearchWebObjectsContext(context.Background(), query); !errors.Is(err, ErrInvalidPagination) {
			t.Fatalf("SearchWebObjectsContext(%q) error = %v, want ErrInvalidPagination", query, err)
		}
		if handler.lastQuery != "" {
			t.Fatalf("invalid embedded pagination reached the database: %s", handler.lastQuery)
		}
	}
}

func TestSourceUIDLookupsUseBoundLimitOffsetAndStableOrdering(t *testing.T) {
	for _, tc := range []struct {
		name  string
		call  func(*cdb.Handler) error
		query string
	}{
		{
			name: "name",
			call: func(db *cdb.Handler) error {
				_, err := FindSourceUIDsByName(context.Background(), db, "Example", FunctionOptions{Limit: 1000, Offset: 20})
				return err
			},
			query: "LOWER(name) = LOWER($1)",
		},
		{
			name: "url",
			call: func(db *cdb.Handler) error {
				_, err := FindSourceUIDsByURL(context.Background(), db, "https://example.test", FunctionOptions{Limit: 1000, Offset: 20})
				return err
			},
			query: "LOWER(url) = LOWER($1)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := &objectPaginationTestHandler{}
			var dbHandler cdb.Handler = handler
			if err := tc.call(&dbHandler); err == nil {
				t.Fatal("expected captured query error")
			}
			if !strings.Contains(handler.lastQuery, tc.query) || !strings.Contains(handler.lastQuery, "ORDER BY source_id") || !strings.Contains(handler.lastQuery, "LIMIT $2 OFFSET $3") {
				t.Fatalf("unexpected source UID query: %s", handler.lastQuery)
			}
			if len(handler.lastArgs) != 3 || handler.lastArgs[1] != 1000 || handler.lastArgs[2] != 20 {
				t.Fatalf("source UID query args = %#v, want [value, 1000, 20]", handler.lastArgs)
			}
		})
	}
}

func TestOrdinaryGoSearchRespectsRequestedLimitWithoutLookAhead(t *testing.T) {
	tests := []struct {
		name      string
		options   []PageOverride
		wantLimit int
	}{
		{name: "default ten", wantLimit: DefaultObjectPageLimit},
		{name: "explicit one", options: []PageOverride{{Limit: 1, LimitSet: true}}, wantLimit: 1},
		{name: "explicit ten", options: []PageOverride{{Limit: 10, LimitSet: true}}, wantLimit: 10},
		{name: "large limit", options: []PageOverride{{Limit: 1000, LimitSet: true}}, wantLimit: 1000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := captureObjectSearch(t, func(s *Searcher) (*QueryResult, error) {
				return s.SearchWebObjectsContext(context.Background(), "example", tc.options...)
			})
			if err == nil {
				t.Fatal("expected captured query error")
			}
			if got := handler.lastArgs[len(handler.lastArgs)-2]; got != tc.wantLimit {
				t.Fatalf("ordinary bound limit = %#v, want %d", got, tc.wantLimit)
			}
			if got := handler.lastArgs[len(handler.lastArgs)-1]; got != 0 {
				t.Fatalf("ordinary bound offset = %#v, want 0", got)
			}
		})
	}
}

func TestOptInLookAheadFetchesOneInternalRow(t *testing.T) {
	handler, err := captureObjectSearch(t, func(s *Searcher) (*QueryResult, error) {
		return s.SearchWebObjectsContext(context.Background(), "example",
			PageOverride{Limit: 10, LimitSet: true, LookAhead: true})
	})
	if err == nil {
		t.Fatal("expected captured query error")
	}
	if got := handler.lastArgs[len(handler.lastArgs)-2]; got != 11 {
		t.Fatalf("look-ahead bound limit = %#v, want 11", got)
	}
}

func TestCorrelatedSitesOrdinaryExecutionRespectsLimitAndLookAheadOptIn(t *testing.T) {
	for _, tc := range []struct {
		name      string
		lookAhead bool
		wantLimit int
	}{
		{name: "ordinary", wantLimit: 2},
		{name: "look-ahead", lookAhead: true, wantLimit: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, err := captureObjectSearch(t, func(s *Searcher) (*QueryResult, error) {
				return s.SearchCorrelatedSitesContext(context.Background(), "example.com",
					PageOverride{Limit: 2, LimitSet: true, LookAhead: tc.lookAhead})
			})
			if err == nil {
				t.Fatal("expected captured query error")
			}
			if got := handler.lastArgs[1]; got != tc.wantLimit {
				t.Fatalf("correlated sites bound limit = %#v, want %d", got, tc.wantLimit)
			}
		})
	}
}
