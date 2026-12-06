package database

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSearchPagesBySourceValidation(t *testing.T) {
	if _, err := SearchPagesBySource(context.Background(), nil, 1, 10, 0); err == nil || !strings.Contains(err.Error(), "database handler is nil") {
		t.Fatalf("nil handler: %v", err)
	}
	sqliteDB := Handler(&searchFunctionTestHandler{dbms: DBSQLiteStr})
	if _, err := SearchPagesBySource(context.Background(), &sqliteDB, 1, 10, 0); err == nil || !strings.Contains(err.Error(), "unsupported database type") {
		t.Fatalf("sqlite: %v", err)
	}
	fake := &searchFunctionTestHandler{dbms: "PostgreSQL", queryErr: errors.New("stop after capture")}
	db := Handler(fake)
	for _, tc := range []struct {
		name   string
		source uint64
		limit  int
		offset int
	}{
		{"zero source", 0, 10, 0},
		{"zero limit", 1, 0, 0},
		{"oversize limit", 1, 502, 0},
		{"negative offset", 1, 10, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := SearchPagesBySource(context.Background(), &db, tc.source, tc.limit, tc.offset); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
}

func TestSearchPagesBySourceQueryShape(t *testing.T) {
	fake := &searchFunctionTestHandler{dbms: "PostgreSQL", queryErr: errors.New("stop after capture")}
	db := Handler(fake)
	_, err := SearchPagesBySource(context.Background(), &db, 42, 101, 5)
	if err == nil || !strings.Contains(err.Error(), "stop after capture") {
		t.Fatalf("expected captured query error, got %v", err)
	}
	for _, want := range []string{
		"FROM SearchIndex si",
		"JOIN SourceSearchIndex ssi",
		"JOIN Sources s",
		"WHERE ssi.source_id = $1",
		"ORDER BY si.index_id ASC",
		"LIMIT $2 OFFSET $3",
		"wo.details->'links'",
		"wo.details->'detected_tech'",
	} {
		if !strings.Contains(fake.lastQuery, want) {
			t.Fatalf("query is missing %q: %s", want, fake.lastQuery)
		}
	}
	if len(fake.lastArgs) != 3 || fake.lastArgs[0] != uint64(42) || fake.lastArgs[1] != 101 || fake.lastArgs[2] != 5 {
		t.Fatalf("unexpected args: %#v", fake.lastArgs)
	}
}
