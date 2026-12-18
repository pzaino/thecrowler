package search

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

type objectPaginationTestHandler struct {
	cdb.Handler
	db        *sql.DB
	lastCtx   context.Context
	lastQuery string
	lastArgs  []interface{}
}

func (h *objectPaginationTestHandler) DBMS() string { return cdb.DBPostgresStr }

func (h *objectPaginationTestHandler) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	h.lastCtx = ctx
	h.lastQuery = query
	h.lastArgs = append([]interface{}(nil), args...)
	if h.db == nil {
		return nil, errors.New("unexpected QueryContext call")
	}
	return h.db.QueryContext(ctx, query, args...)
}

func TestNormalizeObjectPageOptions(t *testing.T) {
	tests := []struct {
		name    string
		in      FunctionOptions
		want    FunctionOptions
		wantErr bool
	}{
		{name: "zero limit uses default", in: FunctionOptions{}, want: FunctionOptions{Limit: 10, Offset: 0}},
		{name: "explicit page", in: FunctionOptions{Limit: 25, Offset: 7}, want: FunctionOptions{Limit: 25, Offset: 7}},
		{name: "accepts 101", in: FunctionOptions{Limit: 101, Offset: 3}, want: FunctionOptions{Limit: 101, Offset: 3}},
		{name: "accepts 1000", in: FunctionOptions{Limit: 1000}, want: FunctionOptions{Limit: 1000}},
		{name: "accepts 1000000", in: FunctionOptions{Limit: 1000000}, want: FunctionOptions{Limit: 1000000}},
		{name: "rejects look-ahead overflow", in: FunctionOptions{Limit: math.MaxInt}, wantErr: true},
		{name: "rejects offset plus limit overflow", in: FunctionOptions{Limit: 10, Offset: math.MaxInt - 9}, wantErr: true},
		{name: "negative limit", in: FunctionOptions{Limit: -1}, wantErr: true},
		{name: "negative offset", in: FunctionOptions{Offset: -1}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeObjectPageOptions(tc.in)
			if (err != nil) != tc.wantErr {
				t.Fatalf("NormalizeObjectPageOptions(%+v) error = %v, wantErr %v", tc.in, err, tc.wantErr)
			}
			if err == nil && got != tc.want {
				t.Fatalf("NormalizeObjectPageOptions(%+v) = %+v, want %+v", tc.in, got, tc.want)
			}
		})
	}
}

func TestSourceWebObjectPaginationExecutesBoundedParameterizedSQL(t *testing.T) {
	t.Run("source id explicit page", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)WITH source_associations AS.*LIMIT \$2 OFFSET \$3.*has_more`).
			WithArgs(int64(42), 3, 5).
			WillReturnRows(sqlmock.NewRows([]string{"has_more"}).AddRow(true))
		handler := &objectPaginationTestHandler{db: db}
		var dbHandler cdb.Handler = handler
		ctx := context.WithValue(context.Background(), struct{}{}, "request-context")
		result, err := NewSearcher(&dbHandler, cfgWithNoAPI()).SearchWebObjectsBySourceIDContext(ctx, 42, FunctionOptions{Limit: 2, Offset: 5})
		if err != nil {
			t.Fatalf("SearchWebObjectsBySourceIDContext: %v", err)
		}
		defer result.Rows.Close() //nolint:errcheck
		if result.Limit != 2 || result.Offset != 5 {
			t.Fatalf("result pagination = (%d, %d), want (2, 5)", result.Limit, result.Offset)
		}
		if len(result.Params) != 3 || result.Params[0] != int64(42) || result.Params[1] != 3 || result.Params[2] != 5 {
			t.Fatalf("query params = %#v, want [42 3 5]", result.Params)
		}
		if handler.lastCtx != ctx {
			t.Fatal("request context was not propagated to the database query")
		}
		for _, fragment := range []string{"LIMIT $2 OFFSET $3", "ORDER BY", "wo.object_id DESC", "si.index_id DESC"} {
			if !strings.Contains(result.SQL, fragment) {
				t.Fatalf("executed SQL missing %q: %s", fragment, result.SQL)
			}
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
	})

	t.Run("source uid explicit page", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)WITH source_associations AS.*LIMIT \$2 OFFSET \$3.*has_more`).
			WithArgs("source-uid", 4, 2).
			WillReturnRows(sqlmock.NewRows([]string{"has_more"}).AddRow(false))
		handler := &objectPaginationTestHandler{db: db}
		var dbHandler cdb.Handler = handler
		result, err := NewSearcher(&dbHandler, cfgWithNoAPI()).SearchWebObjectsBySourceUIDContext(context.Background(), "source-uid", FunctionOptions{Limit: 3, Offset: 2})
		if err != nil {
			t.Fatalf("SearchWebObjectsBySourceUIDContext: %v", err)
		}
		defer result.Rows.Close() //nolint:errcheck
		if result.Limit != 3 || result.Offset != 2 {
			t.Fatalf("result pagination = (%d, %d), want (3, 2)", result.Limit, result.Offset)
		}
		if len(result.Params) != 3 || result.Params[0] != "source-uid" || result.Params[1] != 4 || result.Params[2] != 2 {
			t.Fatalf("query params = %#v, want [source-uid 4 2]", result.Params)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
	})

	t.Run("omitted options use bounded default", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)WITH source_associations AS`).
			WithArgs(int64(7), 11, 0).
			WillReturnRows(sqlmock.NewRows([]string{"has_more"}).AddRow(false))
		handler := &objectPaginationTestHandler{db: db}
		var dbHandler cdb.Handler = handler
		result, err := NewSearcher(&dbHandler, cfgWithNoAPI()).SearchWebObjectsBySourceIDContext(context.Background(), 7)
		if err != nil {
			t.Fatalf("SearchWebObjectsBySourceIDContext: %v", err)
		}
		defer result.Rows.Close() //nolint:errcheck
		if result.Limit != DefaultObjectPageLimit || result.Offset != 0 {
			t.Fatalf("default pagination = (%d, %d), want (%d, 0)", result.Limit, result.Offset, DefaultObjectPageLimit)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
	})

	t.Run("invalid options fail before database", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		handler := &objectPaginationTestHandler{db: db}
		var dbHandler cdb.Handler = handler
		engine := NewSearcher(&dbHandler, cfgWithNoAPI())
		for _, opts := range []FunctionOptions{{Limit: math.MaxInt}, {Limit: -1}, {Offset: -1}} {
			if _, err := engine.SearchWebObjectsBySourceIDContext(context.Background(), 7, opts); err == nil {
				t.Fatalf("invalid options %+v were accepted", opts)
			}
		}
		if handler.lastQuery != "" {
			t.Fatalf("invalid pagination reached the database: %q", handler.lastQuery)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("unexpected database expectations: %v", err)
		}
	})

	t.Run("canceled context aborts before rows are returned", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)WITH source_associations AS`).WillReturnRows(sqlmock.NewRows([]string{"has_more"}))
		handler := &objectPaginationTestHandler{db: db}
		var dbHandler cdb.Handler = handler
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err = NewSearcher(&dbHandler, cfgWithNoAPI()).SearchWebObjectsBySourceIDContext(ctx, 7)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})
}

func TestGenericObjectQueriesRemainBoundedByDefault(t *testing.T) {
	tests := []struct {
		name string
		call func(*Searcher) (*QueryResult, error)
	}{
		{"web objects", func(s *Searcher) (*QueryResult, error) {
			return s.SearchWebObjectsContext(context.Background(), "example")
		}},
		{"netinfo", func(s *Searcher) (*QueryResult, error) {
			return s.SearchNetInfoContext(context.Background(), "example")
		}},
		{"httpinfo", func(s *Searcher) (*QueryResult, error) {
			return s.SearchHTTPInfoContext(context.Background(), "example")
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			handler := &objectPaginationTestHandler{}
			var dbHandler cdb.Handler = handler
			if _, err := tc.call(NewSearcher(&dbHandler, cfgWithNoAPI())); err == nil {
				t.Fatal("expected captured query error")
			}
			if !strings.Contains(handler.lastQuery, "LIMIT $") || !strings.Contains(handler.lastQuery, "OFFSET $") {
				t.Fatalf("object query is not bounded in SQL: %s", handler.lastQuery)
			}
			if len(handler.lastArgs) < 2 {
				t.Fatalf("object query args missing pagination: %#v", handler.lastArgs)
			}
			if got := handler.lastArgs[len(handler.lastArgs)-2]; got != DefaultObjectPageLimit+1 {
				t.Fatalf("default look-ahead limit bound = %#v, want %d", got, DefaultObjectPageLimit+1)
			}
			if got := handler.lastArgs[len(handler.lastArgs)-1]; got != 0 {
				t.Fatalf("default offset bound = %#v, want 0", got)
			}
		})
	}
}

func cfgWithNoAPI() cfg.Config { return cfg.Config{} }
