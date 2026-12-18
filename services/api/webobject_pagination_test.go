package main

import (
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

type webObjectSearchEnvelope struct {
	Kind string `json:"kind"`
	URL  struct {
		Type     string `json:"type"`
		Template string `json:"template"`
	} `json:"url"`
	Queries struct {
		Request []struct {
			TotalResults int `json:"totalResults"`
			Count        int `json:"count"`
			StartIndex   int `json:"startIndex"`
		} `json:"request"`
		Limit      int  `json:"limit"`
		Offset     int  `json:"offset"`
		HasMore    bool `json:"has_more"`
		NextOffset *int `json:"next_offset"`
	} `json:"queries"`
	Items []WebObjectRow `json:"items"`
}

func paginatedSourceWebObjectRows(count int, hasMore bool) *sqlmock.Rows {
	rows := sqlmock.NewRows(sourceWebObjectColumns)
	for i := 0; i < count; i++ {
		rows.AddRow(
			"source-uid-7",
			fmt.Sprintf("https://example.test/page-%d", i),
			"db",
			"2026-12-18T00:00:00Z",
			"2026-12-18T01:00:00Z",
			"text/html",
			fmt.Sprintf("hash-%d", i),
			fmt.Sprintf("body-%d", i),
			fmt.Sprintf("<p>body-%d</p>", i),
			[]byte(fmt.Sprintf(`{"index":%d}`, i)),
			hasMore,
		)
	}
	return rows
}

func installWebObjectPaginationTestHandler(t *testing.T, db *sql.DB) {
	t.Helper()
	oldHandler := dbHandler
	oldGate := dbAdmission
	dbHandler = &sourceAPITestHandler{db: db}
	dbAdmission = newDBAdmissionGate(1)
	t.Cleanup(func() {
		dbHandler = oldHandler
		dbAdmission = oldGate
	})
}

type objectPaginationEndpoint struct {
	name     string
	path     string
	selector string
	handler  http.HandlerFunc
	arg      any
}

func objectPaginationEndpoints(arg any) []objectPaginationEndpoint {
	return []objectPaginationEndpoint{
		{
			name:     "source id",
			path:     "/v1/search/webobjects_by_source",
			selector: "source_id=7",
			handler:  searchWebObjectsBySourceIDHandler,
			arg:      arg,
		},
		{
			name:     "source uid",
			path:     "/v1/search/webobjects_by_source_uid",
			selector: "source_uid=source-uid-7",
			handler:  searchWebObjectsBySourceUIDHandler,
			arg:      arg,
		},
	}
}

func TestWebObjectPaginationRequestValidation(t *testing.T) {
	for _, endpoint := range objectPaginationEndpoints(nil) {
		t.Run(endpoint.name, func(t *testing.T) {
			cases := []struct {
				name string
				path string
			}{
				{name: "missing selector", path: endpoint.path},
				{name: "blank selector", path: endpoint.path + "?source_id=&source_uid="},
				{name: "negative limit", path: endpoint.path + "?" + endpoint.selector + "&limit=-1"},
				{name: "negative offset", path: endpoint.path + "?" + endpoint.selector + "&offset=-1"},
				{name: "nonnumeric limit", path: endpoint.path + "?" + endpoint.selector + "&limit=abc"},
				{name: "nonnumeric offset", path: endpoint.path + "?" + endpoint.selector + "&offset=abc"},
				{name: "excessive limit", path: endpoint.path + "?" + endpoint.selector + "&limit=101"},
				{name: "overflow limit", path: endpoint.path + "?" + endpoint.selector + "&limit=999999999999999999999999999"},
				{name: "overflow offset", path: endpoint.path + "?" + endpoint.selector + "&offset=999999999999999999999999999"},
			}
			if endpoint.name == "source id" {
				cases = append(cases,
					struct{ name, path string }{"invalid source id", endpoint.path + "?source_id=abc"},
					struct{ name, path string }{"zero source id", endpoint.path + "?source_id=0"},
					struct{ name, path string }{"negative source id", endpoint.path + "?source_id=-1"},
					struct{ name, path string }{"overflow source id", endpoint.path + "?source_id=9223372036854775808"},
				)
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					db, mock, err := sqlmock.New()
					if err != nil {
						t.Fatalf("sqlmock: %v", err)
					}
					defer db.Close()
					installWebObjectPaginationTestHandler(t, db)
					request := httptest.NewRequest(http.MethodGet, tc.path, nil)
					recorder := httptest.NewRecorder()
					endpoint.handler(recorder, request)
					if recorder.Code != http.StatusBadRequest {
						t.Fatalf("status = %d, want 400, body=%s", recorder.Code, recorder.Body.String())
					}
					if err := mock.ExpectationsWereMet(); err != nil {
						t.Fatalf("database expectations: %v", err)
					}
				})
			}
		})
	}

	t.Run("POST excessive and negative validation", func(t *testing.T) {
		for _, body := range []string{
			`{"source_id":7,"limit":101}`,
			`{"source_id":7,"offset":-1}`,
			`{"source_id":7,"limit":"bad"}`,
			`{"source_id":7,"limit":999999999999999999999999999}`,
		} {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatalf("sqlmock: %v", err)
			}
			installWebObjectPaginationTestHandler(t, db)
			request := httptest.NewRequest(http.MethodPost, "/v1/search/webobjects_by_source", strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			searchWebObjectsBySourceIDHandler(recorder, request)
			_ = db.Close()
			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("body %s: status = %d, want 400: %s", body, recorder.Code, recorder.Body.String())
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("body %s: database expectations: %v", body, err)
			}
		}
	})
}

func decodeWebObjectSearchEnvelope(t *testing.T, recorder *httptest.ResponseRecorder) (webObjectSearchEnvelope, map[string]any) {
	t.Helper()
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
	}
	var envelope webObjectSearchEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode response: %v; body=%s", err, recorder.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw response: %v", err)
	}
	return envelope, raw
}

func assertEmptyJSONItems(t *testing.T, raw map[string]any) {
	t.Helper()
	items, ok := raw["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("items = %#v, want empty JSON array", raw["items"])
	}
}

func TestWebObjectPaginationResponseMetadataAndArguments(t *testing.T) {
	tests := []struct {
		name           string
		path           string
		handler        http.HandlerFunc
		expectArgs     []driver.Value
		rows           func() *sqlmock.Rows
		wantLimit      int
		wantOffset     int
		wantHasMore    bool
		wantNextOffset *int
		wantItems      int
		wantTemplate   string
		checkEmptyJSON bool
	}{
		{
			name:         "omitted limit and offset use bounded defaults",
			path:         "/v1/search/webobjects_by_source?source_id=7",
			handler:      searchWebObjectsBySourceIDHandler,
			expectArgs:   []driver.Value{int64(7), 11, 0},
			rows:         func() *sqlmock.Rows { return paginatedSourceWebObjectRows(2, false) },
			wantLimit:    10,
			wantOffset:   0,
			wantHasMore:  false,
			wantItems:    2,
			wantTemplate: "source_id={source_id}",
		},
		{
			name:         "explicit limit zero uses bounded default",
			path:         "/v1/search/webobjects_by_source?source_id=7&limit=0&offset=0",
			handler:      searchWebObjectsBySourceIDHandler,
			expectArgs:   []driver.Value{int64(7), 11, 0},
			rows:         func() *sqlmock.Rows { return paginatedSourceWebObjectRows(1, false) },
			wantLimit:    10,
			wantOffset:   0,
			wantHasMore:  false,
			wantItems:    1,
			wantTemplate: "source_id={source_id}",
		},
		{
			name:           "first page with lookahead has next offset",
			path:           "/v1/search/webobjects_by_source?source_id=7&limit=2&offset=0",
			handler:        searchWebObjectsBySourceIDHandler,
			expectArgs:     []driver.Value{int64(7), 3, 0},
			rows:           func() *sqlmock.Rows { return paginatedSourceWebObjectRows(2, true) },
			wantLimit:      2,
			wantOffset:     0,
			wantHasMore:    true,
			wantNextOffset: intPtrForTest(2),
			wantItems:      2,
			wantTemplate:   "source_id={source_id}&limit={limit}&offset={offset}",
		},
		{
			name:         "subsequent last page clears next offset",
			path:         "/v1/search/webobjects_by_source?source_id=7&limit=2&offset=2",
			handler:      searchWebObjectsBySourceIDHandler,
			expectArgs:   []driver.Value{int64(7), 3, 2},
			rows:         func() *sqlmock.Rows { return paginatedSourceWebObjectRows(1, false) },
			wantLimit:    2,
			wantOffset:   2,
			wantHasMore:  false,
			wantItems:    1,
			wantTemplate: "source_id={source_id}&limit={limit}&offset={offset}",
		},
		{
			name:           "source uid explicit page",
			path:           "/v1/search/webobjects_by_source_uid?source_uid=source-uid-7&limit=3&offset=4",
			handler:        searchWebObjectsBySourceUIDHandler,
			expectArgs:     []driver.Value{"source-uid-7", 4, 4},
			rows:           func() *sqlmock.Rows { return paginatedSourceWebObjectRows(3, true) },
			wantLimit:      3,
			wantOffset:     4,
			wantHasMore:    true,
			wantNextOffset: intPtrForTest(7),
			wantItems:      3,
			wantTemplate:   "source_uid={source_uid}&limit={limit}&offset={offset}",
		},
		{
			name:         "maximum limit is accepted",
			path:         "/v1/search/webobjects_by_source?source_id=7&limit=100&offset=5",
			handler:      searchWebObjectsBySourceIDHandler,
			expectArgs:   []driver.Value{int64(7), 101, 5},
			rows:         func() *sqlmock.Rows { return paginatedSourceWebObjectRows(1, false) },
			wantLimit:    100,
			wantOffset:   5,
			wantHasMore:  false,
			wantItems:    1,
			wantTemplate: "source_id={source_id}",
		},
		{
			name:         "maximum BIGINT source id is accepted",
			path:         "/v1/search/webobjects_by_source?source_id=9223372036854775807",
			handler:      searchWebObjectsBySourceIDHandler,
			expectArgs:   []driver.Value{int64(math.MaxInt64), 11, 0},
			rows:         func() *sqlmock.Rows { return paginatedSourceWebObjectRows(1, false) },
			wantLimit:    10,
			wantOffset:   0,
			wantHasMore:  false,
			wantItems:    1,
			wantTemplate: "source_id={source_id}",
		},
		{
			name:           "out of range offset returns empty JSON array",
			path:           "/v1/search/webobjects_by_source?source_id=7&limit=2&offset=100",
			handler:        searchWebObjectsBySourceIDHandler,
			expectArgs:     []driver.Value{int64(7), 3, 100},
			rows:           func() *sqlmock.Rows { return sqlmock.NewRows(sourceWebObjectColumns) },
			wantLimit:      2,
			wantOffset:     100,
			wantHasMore:    false,
			wantItems:      0,
			wantTemplate:   "source_id={source_id}",
			checkEmptyJSON: true,
		},
		{
			name:         "exact page boundary last page",
			path:         "/v1/search/webobjects_by_source_uid?source_uid=source-uid-7&limit=2&offset=2",
			handler:      searchWebObjectsBySourceUIDHandler,
			expectArgs:   []driver.Value{"source-uid-7", 3, 2},
			rows:         func() *sqlmock.Rows { return paginatedSourceWebObjectRows(2, false) },
			wantLimit:    2,
			wantOffset:   2,
			wantHasMore:  false,
			wantItems:    2,
			wantTemplate: "source_uid={source_uid}",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatalf("sqlmock: %v", err)
			}
			defer db.Close()
			installWebObjectPaginationTestHandler(t, db)
			mock.ExpectQuery(`(?s)WITH source_associations AS.*LIMIT \$2 OFFSET \$3`).
				WithArgs(tc.expectArgs...).
				WillReturnRows(tc.rows())

			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			recorder := httptest.NewRecorder()
			tc.handler(recorder, request)
			envelope, raw := decodeWebObjectSearchEnvelope(t, recorder)
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("database expectations: %v", err)
			}
			if envelope.Queries.Limit != tc.wantLimit || envelope.Queries.Offset != tc.wantOffset {
				t.Fatalf("effective pagination = limit %d offset %d, want %d/%d",
					envelope.Queries.Limit, envelope.Queries.Offset, tc.wantLimit, tc.wantOffset)
			}
			if envelope.Queries.HasMore != tc.wantHasMore {
				t.Fatalf("has_more = %t, want %t", envelope.Queries.HasMore, tc.wantHasMore)
			}
			if tc.wantNextOffset == nil {
				if envelope.Queries.NextOffset != nil {
					t.Fatalf("next_offset = %d, want absent", *envelope.Queries.NextOffset)
				}
			} else if envelope.Queries.NextOffset == nil || *envelope.Queries.NextOffset != *tc.wantNextOffset {
				t.Fatalf("next_offset = %v, want %d", envelope.Queries.NextOffset, *tc.wantNextOffset)
			}
			rawQueries := raw["queries"].(map[string]any)
			if rawQueries["has_more"] != tc.wantHasMore {
				t.Fatalf("raw has_more = %#v, want %t", rawQueries["has_more"], tc.wantHasMore)
			}
			if tc.wantNextOffset == nil {
				if _, exists := rawQueries["next_offset"]; exists {
					t.Fatalf("raw next_offset unexpectedly present: %#v", rawQueries["next_offset"])
				}
			} else if got, ok := rawQueries["next_offset"].(float64); !ok || int(got) != *tc.wantNextOffset {
				t.Fatalf("raw next_offset = %#v, want %d", rawQueries["next_offset"], *tc.wantNextOffset)
			}
			if len(envelope.Items) != tc.wantItems {
				t.Fatalf("items = %d, want %d", len(envelope.Items), tc.wantItems)
			}
			if len(envelope.Queries.Request) != 1 {
				t.Fatalf("queries.request = %d, want 1", len(envelope.Queries.Request))
			}
			reqMeta := envelope.Queries.Request[0]
			if reqMeta.Count != tc.wantItems || reqMeta.TotalResults != tc.wantItems || reqMeta.StartIndex != tc.wantOffset {
				t.Fatalf("request metadata = %+v, want count/totalResults %d and startIndex %d",
					reqMeta, tc.wantItems, tc.wantOffset)
			}
			if !strings.Contains(envelope.URL.Template, tc.wantTemplate) || strings.Contains(envelope.URL.Template, "q={q}") {
				t.Fatalf("URL template = %q, want selector template %q", envelope.URL.Template, tc.wantTemplate)
			}
			if tc.checkEmptyJSON {
				assertEmptyJSONItems(t, raw)
			}
			for _, item := range envelope.Items {
				if item.PageURL == "" || item.ObjectLink == "" || item.ObjectHash == "" ||
					item.ObjectContent == "" || item.ObjectHTML == "" || len(item.Details) == 0 {
					t.Fatalf("item payload was truncated or lost: %+v", item)
				}
			}
		})
	}
}

func TestWebObjectPaginationPreservesPostMethod(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	installWebObjectPaginationTestHandler(t, db)
	mock.ExpectQuery(`(?s)WITH source_associations AS`).
		WithArgs(int64(7), 3, 1).
		WillReturnRows(paginatedSourceWebObjectRows(2, true))

	request := httptest.NewRequest(http.MethodPost, "/v1/search/webobjects_by_source",
		strings.NewReader(`{"source_id":7,"limit":2,"offset":1}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	searchWebObjectsBySourceIDHandler(recorder, request)
	envelope, _ := decodeWebObjectSearchEnvelope(t, recorder)
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("database expectations: %v", err)
	}
	if envelope.Queries.Limit != 2 || envelope.Queries.Offset != 1 || !envelope.Queries.HasMore ||
		envelope.Queries.NextOffset == nil || *envelope.Queries.NextOffset != 3 {
		t.Fatalf("POST pagination metadata = %+v", envelope.Queries)
	}
	if strings.Contains(envelope.URL.Template, "q={q}") || !strings.Contains(envelope.URL.Template, "v1/search/webobjects_by_source") {
		t.Fatalf("POST URL template = %q", envelope.URL.Template)
	}
}

func intPtrForTest(value int) *int { return &value }
