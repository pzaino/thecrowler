package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

type capturedPaginationQuery struct {
	Query string
	Args  []any
	Ctx   context.Context
}

type paginationCaptureHandler struct {
	cdb.Handler
	db      *sql.DB
	dbms    string
	queries []capturedPaginationQuery
}

func (h *paginationCaptureHandler) DBMS() string { return h.dbms }

func (h *paginationCaptureHandler) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	h.queries = append(h.queries, capturedPaginationQuery{
		Query: query,
		Args:  append([]any(nil), args...),
		Ctx:   ctx,
	})
	return h.db.QueryContext(ctx, query, args...)
}

func installPaginationCaptureHandler(t *testing.T, db *sql.DB, dbms string) *paginationCaptureHandler {
	t.Helper()
	oldHandler := dbHandler
	oldGate := dbAdmission
	handler := &paginationCaptureHandler{db: db, dbms: dbms}
	dbHandler = handler
	dbAdmission = newDBAdmissionGate(1)
	t.Cleanup(func() {
		dbHandler = oldHandler
		dbAdmission = oldGate
	})
	return handler
}

func expectCapturedQuery(mock sqlmock.Sqlmock, pattern string, rows *sqlmock.Rows) {
	mock.ExpectQuery(pattern).WillReturnRows(rows)
}

func genericWebObjectRows(count int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{
		"source_uid", "object_link", "created_at", "last_updated_at", "object_type",
		"object_hash", "object_content", "object_html", "details",
	})
	for i := 0; i < count; i++ {
		rows.AddRow(
			"source-uid",
			"db",
			"2026-12-18T00:00:00Z",
			"2026-12-18T01:00:00Z",
			"text/html",
			"hash-"+string(rune('a'+i)),
			"body",
			"<p>body</p>",
			[]byte(`{"index":1}`),
		)
	}
	return rows
}

func netInfoRows(count int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"source_uid", "created_at", "last_updated_at", "details"})
	for i := 0; i < count; i++ {
		rows.AddRow("source-uid", "2026-12-18T00:00:00Z", "2026-12-18T01:00:00Z", []byte(`{"ip":"192.0.2.1"}`))
	}
	return rows
}

func httpInfoRows(count int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{"source_uid", "created_at", "last_updated_at", "details"})
	for i := 0; i < count; i++ {
		rows.AddRow("source-uid", "2026-12-18T00:00:00Z", "2026-12-18T01:00:00Z", []byte(`{"status_code":200}`))
	}
	return rows
}

func screenshotRows(count int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{
		"source_uid", "screenshot_link", "created_at", "last_updated_at", "type",
		"format", "width", "height", "byte_size",
	})
	for i := 0; i < count; i++ {
		rows.AddRow(
			"source-uid",
			"https://example.test/shot-"+string(rune('a'+i))+".png",
			"2026-12-18T00:00:00Z",
			"2026-12-18T01:00:00Z",
			"desktop",
			"png",
			1024+i,
			768+i,
			1000+i,
		)
	}
	return rows
}

func generalRows(count int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{
		"source_uid", "title", "page_url", "summary", "detected_type", "detected_lang", "content",
	})
	for i := 0; i < count; i++ {
		rows.AddRow("source-uid", "title", "https://example.test", "summary", "text/html", "en", "content")
	}
	return rows
}

func TestGenericWebObjectPaginationContract(t *testing.T) {
	oldReturn404 := config.API.Return404
	config.API.Return404 = false
	t.Cleanup(func() { config.API.Return404 = oldReturn404 })

	t.Run("default page returns [] page_url omission and continuation", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
		expectCapturedQuery(mock, `(?s)WebObjects AS wo`, genericWebObjectRows(11))
		rec := httptest.NewRecorder()
		webObjectHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/webobject?q=example.com", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response WebObjectResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if len(response.Items) != 10 || response.Queries.Limit != 10 || response.Queries.Offset != 0 ||
			!response.Queries.HasMore || response.Queries.NextOffset == nil || *response.Queries.NextOffset != 10 {
			t.Fatalf("response = items %d queries %+v", len(response.Items), response.Queries)
		}
		if len(response.Queries.Request) != 1 || response.Queries.Request[0].Count != 10 ||
			response.Queries.Request[0].TotalResults != 10 || response.Queries.Request[0].StartIndex != 0 {
			t.Fatalf("request metadata = %+v", response.Queries.Request)
		}
		if strings.Contains(rec.Body.String(), `"page_url"`) {
			t.Fatalf("generic webobject response exposed empty page_url: %s", rec.Body.String())
		}
		if !strings.Contains(response.URL.Template, "/v1/search/webobject?q={q}&limit={limit}&offset={offset}") {
			t.Fatalf("template = %q", response.URL.Template)
		}
		if len(handler.queries) != 1 {
			t.Fatalf("queries = %d, want 1", len(handler.queries))
		}
		captured := handler.queries[0]
		if got := captured.Args[len(captured.Args)-2]; got != 11 {
			t.Fatalf("look-ahead limit arg = %#v, want 11", got)
		}
		if got := captured.Args[len(captured.Args)-1]; got != 0 {
			t.Fatalf("offset arg = %#v, want 0", got)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("explicit large limits are honoured without arbitrary cap", func(t *testing.T) {
		for _, limit := range []int{101, 1000, 1000000} {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
			expectCapturedQuery(mock, `(?s)WebObjects AS wo`, genericWebObjectRows(1))
			path := "/v1/search/webobject?q=example.com&offset=20&limit=" + intToStringForPagination(limit)
			rec := httptest.NewRecorder()
			webObjectHandler(rec, httptest.NewRequest(http.MethodGet, path, nil))
			var response WebObjectResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
			if rec.Code != http.StatusOK || len(response.Items) != 1 || response.Queries.Limit != limit ||
				response.Queries.Offset != 20 || response.Queries.HasMore || response.Queries.NextOffset != nil {
				_ = db.Close()
				t.Fatalf("limit %d response status=%d items=%d queries=%+v", limit, rec.Code, len(response.Items), response.Queries)
			}
			captured := handler.queries[0]
			if captured.Args[len(captured.Args)-2] != limit+1 || captured.Args[len(captured.Args)-1] != 20 {
				_ = db.Close()
				t.Fatalf("limit %d query args = %#v", limit, captured.Args)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
			_ = db.Close()
		}
	})

	t.Run("GET and POST invalid pagination return 400 before database", func(t *testing.T) {
		cases := []struct {
			name   string
			method string
			path   string
			body   string
			call   http.HandlerFunc
		}{
			{name: "negative GET limit", method: http.MethodGet, path: "/v1/search/webobject?q=example.com&limit=-1", call: webObjectHandler},
			{name: "negative GET offset", method: http.MethodGet, path: "/v1/search/webobject?q=example.com&offset=-1", call: webObjectHandler},
			{name: "malformed GET limit", method: http.MethodGet, path: "/v1/search/webobject?q=example.com&limit=nope", call: webObjectHandler},
			{name: "overflow GET limit", method: http.MethodGet, path: "/v1/search/webobject?q=example.com&limit=999999999999999999999999999", call: webObjectHandler},
			{name: "unrepresentable GET limit", method: http.MethodGet, path: "/v1/search/webobject?q=example.com&limit=9223372036854775807", call: webObjectHandler},
			{name: "unrepresentable GET offset", method: http.MethodGet, path: "/v1/search/webobject?q=example.com&offset=9223372036854775807", call: webObjectHandler},
			{name: "negative POST limit", method: http.MethodPost, path: "/v1/search/webobject", body: `{"url":"example.com","limit":-1}`, call: webObjectHandler},
			{name: "negative POST offset", method: http.MethodPost, path: "/v1/search/webobject", body: `{"url":"example.com","offset":-1}`, call: webObjectHandler},
			{name: "string POST limit", method: http.MethodPost, path: "/v1/search/webobject", body: `{"url":"example.com","limit":"five"}`, call: webObjectHandler},
			{name: "null POST limit", method: http.MethodPost, path: "/v1/search/webobject", body: `{"url":"example.com","limit":null}`, call: webObjectHandler},
			{name: "overflow POST limit", method: http.MethodPost, path: "/v1/search/webobject", body: `{"url":"example.com","limit":999999999999999999999999999}`, call: webObjectHandler},
			{name: "netinfo POST invalid", method: http.MethodPost, path: "/v1/search/netinfo", body: `{"title":"example.com","limit":-1}`, call: netInfoHandler},
			{name: "httpinfo POST invalid", method: http.MethodPost, path: "/v1/search/httpinfo", body: `{"title":"example.com","offset":"bad"}`, call: httpInfoHandler},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
				var body *strings.Reader
				if tc.body != "" {
					body = strings.NewReader(tc.body)
				} else {
					body = strings.NewReader("")
				}
				req := httptest.NewRequest(tc.method, tc.path, body)
				if tc.method == http.MethodPost {
					req.Header.Set("Content-Type", "application/json")
				}
				rec := httptest.NewRecorder()
				tc.call(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400, body=%s", rec.Code, rec.Body.String())
				}
				if len(handler.queries) != 0 {
					t.Fatalf("invalid request reached database: %#v", handler.queries)
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("literal URL query parameters and explicit precedence", func(t *testing.T) {
		literal := "https://example.test/search?a=1&limit=5&offset=2"
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
		expectCapturedQuery(mock, `(?s)NetInfo ni`, netInfoRows(1))
		path := "/v1/search/netinfo?q=" + url.QueryEscape(literal)
		rec := httptest.NewRecorder()
		netInfoHandler(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		if len(handler.queries) != 1 {
			t.Fatalf("queries = %d, want 1", len(handler.queries))
		}
		args := handler.queries[0].Args
		if got := args[0]; got != "%"+strings.ToLower(literal)+"%" {
			t.Fatalf("literal URL search parameter = %#v", got)
		}
		if got := args[len(args)-2]; got != 11 {
			t.Fatalf("default look-ahead arg = %#v, want 11", got)
		}
		_ = mock.ExpectationsWereMet()

		db2, mock2, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db2.Close()
		handler2 := installPaginationCaptureHandler(t, db2, cdb.DBSQLiteStr)
		expectCapturedQuery(mock2, `(?s)WebObjects AS wo`, genericWebObjectRows(1))
		path = "/v1/search/webobject?q=" + url.QueryEscape("example &limit:25 &offset:5") + "&limit=101&offset=0"
		rec = httptest.NewRecorder()
		webObjectHandler(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		args = handler2.queries[0].Args
		if args[len(args)-2] != 102 || args[len(args)-1] != 0 {
			t.Fatalf("explicit pagination did not override embedded modifiers: %#v", args)
		}
		_ = mock2.ExpectationsWereMet()
	})
}

func TestLegacyPOSTStructuredPaginationAndGeneralJSONBody(t *testing.T) {
	oldReturn404 := config.API.Return404
	config.API.Return404 = false
	t.Cleanup(func() { config.API.Return404 = oldReturn404 })

	t.Run("netinfo POST propagates title limit and offset", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
		expectCapturedQuery(mock, `(?s)NetInfo ni`, netInfoRows(1))
		req := httptest.NewRequest(http.MethodPost, "/v1/search/netinfo", strings.NewReader(`{"title":"example.com","limit":5,"offset":20}`))
		rec := httptest.NewRecorder()
		netInfoHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response NetInfoResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Queries.Limit != 5 || response.Queries.Offset != 20 || len(response.Items) != 1 {
			t.Fatalf("netinfo response queries=%+v items=%d", response.Queries, len(response.Items))
		}
		args := handler.queries[0].Args
		if got := args[0]; got != "%example.com%" {
			t.Fatalf("title selector arg = %#v", got)
		}
		if args[len(args)-2] != 6 || args[len(args)-1] != 20 {
			t.Fatalf("pagination args = %#v, want look-ahead 6 offset 20", args)
		}
		if !strings.Contains(handler.queries[0].Query, "LIMIT $") {
			t.Fatalf("SQL pagination missing: %s", handler.queries[0].Query)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("webobject POST default and explicit structured page", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
		expectCapturedQuery(mock, `(?s)WebObjects AS wo`, genericWebObjectRows(2))
		req := httptest.NewRequest(http.MethodPost, "/v1/search/webobject", strings.NewReader(`{"url":"example.com"}`))
		rec := httptest.NewRecorder()
		webObjectHandler(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response WebObjectResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Queries.Limit != 10 || response.Queries.Offset != 0 || len(response.Items) != 2 {
			t.Fatalf("default POST response queries=%+v items=%d", response.Queries, len(response.Items))
		}
		args := handler.queries[0].Args
		if args[len(args)-2] != 11 || args[len(args)-1] != 0 {
			t.Fatalf("default POST pagination args = %#v", args)
		}
	})

	t.Run("general GET and JSON POST metadata", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			req     *http.Request
			offset  int
			limit   int
			hasMore bool
			next    int
		}{
			{
				name:    "GET default",
				req:     httptest.NewRequest(http.MethodGet, "/v1/search/general?q=example", nil),
				offset:  0,
				limit:   10,
				hasMore: true,
				next:    10,
			},
			{
				name:    "JSON POST explicit",
				req:     httptest.NewRequest(http.MethodPost, "/v1/search/general", strings.NewReader(`{"q":"example","limit":2,"offset":1}`)),
				offset:  1,
				limit:   2,
				hasMore: false,
				next:    0,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
				rowCount := 2
				if tc.hasMore {
					rowCount = 11
				} else {
					// Explicit limit 2 requests 3 look-ahead rows; only 2
					// matching rows exist, exercising exact-page handling.
					rowCount = 2
				}
				expectCapturedQuery(mock, `(?s)SearchIndex si`, generalRows(rowCount))
				rec := httptest.NewRecorder()
				searchHandler(rec, tc.req)
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
				}
				var response SearchResult
				if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				wantItems := rowCount
				if tc.hasMore {
					wantItems = tc.limit
				}
				if len(response.Items) != wantItems || response.Queries.Limit != tc.limit ||
					response.Queries.Offset != tc.offset || response.Queries.HasMore != tc.hasMore {
					t.Fatalf("response items=%d queries=%+v", len(response.Items), response.Queries)
				}
				if tc.hasMore {
					if response.Queries.NextOffset == nil || *response.Queries.NextOffset != tc.next {
						t.Fatalf("next_offset = %v, want %d", response.Queries.NextOffset, tc.next)
					}
				} else if response.Queries.NextOffset != nil {
					t.Fatalf("next_offset = %d, want nil", *response.Queries.NextOffset)
				}
				if len(handler.queries) != 1 {
					t.Fatalf("queries = %d, want 1", len(handler.queries))
				}
				args := handler.queries[0].Args
				if args[len(args)-2] != tc.limit+1 || args[len(args)-1] != tc.offset {
					t.Fatalf("bound pagination = %#v", args)
				}
				if tc.req.Method == http.MethodGet {
					if !strings.Contains(response.URL.Template, "/v1/search/general?q={q}&limit={limit}&offset={offset}") {
						t.Fatalf("GET template = %q", response.URL.Template)
					}
				} else if !strings.HasPrefix(response.URL.Template, "POST http(s)://") || !strings.Contains(response.URL.Template, "/v1/search/general") {
					t.Fatalf("POST template = %q", response.URL.Template)
				}
				_ = mock.ExpectationsWereMet()
			})
		}
	})
}

func TestScreenshotSearchReturnsEverySelectedRowAndLegacyFields(t *testing.T) {
	oldReturn404 := config.API.Return404
	config.API.Return404 = false
	t.Cleanup(func() { config.API.Return404 = oldReturn404 })

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
	// Request limit 2: SQL fetches 3 rows for continuation; all selected rows
	// must be retained (none overwritten).
	expectCapturedQuery(mock, `(?s)Screenshots AS s`, screenshotRows(3))
	req := httptest.NewRequest(http.MethodPost, "/v1/search/screenshot", strings.NewReader(`{"url":"example.com","limit":3,"offset":1}`))
	rec := httptest.NewRecorder()
	scrImgSrchHandler(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response ScreenshotResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 3 || response.Limit != 3 || response.Offset != 1 || response.Count != 3 || response.HasMore {
		t.Fatalf("screenshot response=%+v", response)
	}
	if response.Items[0].Link == response.Items[1].Link || response.Items[1].Link == response.Items[2].Link {
		t.Fatalf("screenshot rows were overwritten: %+v", response.Items)
	}
	if response.SourceUID != response.Items[0].SourceUID || response.Link != response.Items[0].Link {
		t.Fatalf("legacy top-level fields do not mirror first item: response=%+v", response)
	}
	if len(response.Queries.Request) != 1 || response.Queries.Request[0].Count != 3 || response.Queries.Limit != 3 || response.Queries.Offset != 1 {
		t.Fatalf("queries metadata = %+v", response.Queries)
	}
	args := handler.queries[0].Args
	if args[len(args)-2] != 4 || args[len(args)-1] != 1 {
		t.Fatalf("screenshot bound args = %#v, want look-ahead 4 offset 1", args)
	}
	if !strings.HasPrefix(response.URL.Template, "POST http(s)://") || !strings.Contains(response.URL.Template, "/v1/search/screenshot") {
		t.Fatalf("POST template = %q", response.URL.Template)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	// Empty screenshot result is a valid empty array and IsEmpty is true.
	db2, mock2, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	installPaginationCaptureHandler(t, db2, cdb.DBSQLiteStr)
	expectCapturedQuery(mock2, `(?s)Screenshots AS s`, screenshotRows(0))
	rec = httptest.NewRecorder()
	scrImgSrchHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/screenshot?q=missing", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("empty screenshot status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var raw map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	items, ok := raw["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("empty screenshot items = %#v", raw["items"])
	}
}

func TestTypedSearchFunctionPaginationDefaultsLookAheadAndMetadata(t *testing.T) {
	t.Run("pages default is ten with look-ahead and continuation", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBPostgresStr)
		rows := sqlmock.NewRows([]string{"index_id", "source_uid", "page_url", "title", "snippet", "created_at", "last_updated_at", "rank"})
		for i := 0; i < 11; i++ {
			rows.AddRow(int64(i+1), "uid", "https://example.test/page", "title", "snippet", nil, nil, 0.5)
		}
		expectCapturedQuery(mock, `(?s)SELECT \* FROM search_pages\(\$1, \$2\)`, rows)
		rec := httptest.NewRecorder()
		searchPagesFunctionHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/pages?q=forecast", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response SearchFunctionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Queries.Limit != 10 || response.Queries.Offset != 0 || !response.Queries.HasMore ||
			response.Queries.NextOffset == nil || *response.Queries.NextOffset != 10 {
			t.Fatalf("pagination metadata = %+v", response.Queries)
		}
		if len(response.Queries.Request) != 1 || response.Queries.Request[0].Count != 10 || response.Queries.Request[0].TotalResults != 10 {
			t.Fatalf("request metadata = %+v", response.Queries.Request)
		}
		if len(handler.queries) != 1 {
			t.Fatalf("queries = %d, want 1", len(handler.queries))
		}
		captured := handler.queries[0]
		if !strings.Contains(captured.Query, "ORDER BY rank DESC, index_id DESC, source_uid ASC, page_url ASC LIMIT $3") {
			t.Fatalf("typed query ordering/pagination missing: %s", captured.Query)
		}
		if len(captured.Args) != 3 || captured.Args[0] != "forecast" || captured.Args[1] != "english" || captured.Args[2] != 11 {
			t.Fatalf("typed query args = %#v, want look-ahead 11 for offset 0", captured.Args)
		}
		if response.URL.Template != "GET http(s)://"+config.API.Host+":"+intToStringForPagination(config.API.Port)+"/v1/search/pages?q={q}&lang={lang}&limit={limit}&offset={offset}" {
			t.Fatalf("typed URL template = %q", response.URL.Template)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("artifacts large limit and POST body", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBPostgresStr)
		rows := sqlmock.NewRows([]string{
			"source_type", "artifact_id", "source_uid", "page_url", "json_field", "json_val",
			"created_at", "last_updated_at", "rank",
		}).AddRow("webobject", int64(1), "uid", "https://example.test", "server", "nginx", nil, nil, 0.9)
		expectCapturedQuery(mock, `(?s)SELECT \* FROM search_artifacts\(\$1\)`, rows)
		rec := httptest.NewRecorder()
		searchArtifactsFunctionHandler(rec, httptest.NewRequest(http.MethodPost, "/v1/search/artifacts",
			strings.NewReader(`{"q":"nginx","limit":1000,"offset":20}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response SearchFunctionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Queries.Limit != 1000 || response.Queries.Offset != 20 || response.Queries.HasMore || response.Queries.NextOffset != nil {
			t.Fatalf("artifacts metadata = %+v", response.Queries)
		}
		captured := handler.queries[0]
		if len(captured.Args) != 3 || captured.Args[1] != 1001 || captured.Args[2] != 20 {
			t.Fatalf("artifacts args = %#v, want look-ahead 1001 offset 20", captured.Args)
		}
		if !strings.Contains(captured.Query, "ORDER BY rank DESC, source_type ASC, artifact_id DESC") {
			t.Fatalf("artifacts ordering missing: %s", captured.Query)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("exact full page does not falsely report continuation", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		installPaginationCaptureHandler(t, db, cdb.DBPostgresStr)
		rows := sqlmock.NewRows([]string{"source_id", "source_uid", "url"})
		for i := 0; i < 2; i++ {
			rows.AddRow(int64(i+1), "uid", "https://example.test")
		}
		expectCapturedQuery(mock, `(?s)SELECT \* FROM find_correlated_sources_by_domain\(\$1\)`, rows)
		rec := httptest.NewRecorder()
		searchCorrelatedSourcesByDomainHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/correlated_sources?domain=example.test&limit=2", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response SearchFunctionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Queries.HasMore || response.Queries.NextOffset != nil || response.Queries.Limit != 2 {
			t.Fatalf("exact page metadata = %+v", response.Queries)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("source UID lookups paginate and return metadata", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		handler := installPaginationCaptureHandler(t, db, cdb.DBPostgresStr)
		rows := sqlmock.NewRows([]string{"source_uid", "name", "url"})
		for i := 0; i < 11; i++ {
			rows.AddRow("uid", "Example", "https://example.test")
		}
		expectCapturedQuery(mock, `(?s)FROM Sources`, rows)
		rec := httptest.NewRecorder()
		searchSourceUIDByNameHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/source_uid_by_name?source_name=Example", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
		}
		var response SearchFunctionResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.Queries.Limit != 10 || !response.Queries.HasMore || response.Queries.NextOffset == nil || *response.Queries.NextOffset != 10 {
			t.Fatalf("source UID lookup metadata = %+v", response.Queries)
		}
		captured := handler.queries[0]
		if !strings.Contains(captured.Query, "ORDER BY source_id") || !strings.Contains(captured.Query, "LIMIT $2 OFFSET $3") {
			t.Fatalf("source UID query = %s", captured.Query)
		}
		if len(captured.Args) != 3 || captured.Args[0] != "Example" || captured.Args[1] != 11 || captured.Args[2] != 0 {
			t.Fatalf("source UID args = %#v, want [Example 11 0]", captured.Args)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("singular source status rejects explicit pagination", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			method string
			path   string
			body   string
		}{
			{name: "GET limit", method: http.MethodGet, path: "/v1/search/source_status_by_uid?source_uid=uid&limit=10"},
			{name: "GET offset", method: http.MethodGet, path: "/v1/search/source_status_by_uid?source_uid=uid&offset=0"},
			{name: "POST limit", method: http.MethodPost, path: "/v1/search/source_status_by_uid", body: `{"source_uid":"uid","limit":1}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				handler := installPaginationCaptureHandler(t, db, cdb.DBPostgresStr)
				req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
				rec := httptest.NewRecorder()
				searchSourceStatusByUIDHandler(rec, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("status = %d, want 400, body=%s", rec.Code, rec.Body.String())
				}
				if len(handler.queries) != 0 {
					t.Fatalf("singular lookup reached database: %#v", handler.queries)
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}

func sourceStatusMockRows(count int) *sqlmock.Rows {
	rows := sqlmock.NewRows([]string{
		"source_id", "source_uid", "url", "status", "priority", "sub_priority", "engine",
		"created_at", "last_updated_at", "last_crawled_at", "last_error", "last_error_at",
		"restricted", "disabled", "flags", "config",
	})
	for i := 0; i < count; i++ {
		rows.AddRow(
			int64(i+1), "uid-"+intToStringForPagination(i+1), "https://example.test/source-"+intToStringForPagination(i+1),
			"new", "normal", int64(0), "engine", "2026-01-01", "2026-01-02", "2026-01-03", "", "",
			int64(0), false, int64(0), []byte(`{}`),
		)
	}
	return rows
}

func emptyEmailStatusRows() *sqlmock.Rows {
	return sqlmock.NewRows([]string{
		"source_id", "mailbox_count", "active_mailbox_count", "last_reconciled_at",
		"listener_healthy_at", "has_token_cursor", "has_history_cursor", "has_uid_cursor",
		"checkpointed_mailboxes", "processed_count", "failed_count",
	})
}

func TestSourceStatusPaginationSeparatesLiteralFilterAndEnrichesOnlyPage(t *testing.T) {
	filter := "https://example.test/search?limit=10&offset=20"
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)

	expectCapturedQuery(mock, `(?s)WHERE url LIKE \?`, sourceStatusMockRows(3))
	expectCapturedQuery(mock, `(?s)WHERE mailbox\.source_id IN`, emptyEmailStatusRows())

	path := "/v1/source/statuses/filter?q=" + url.QueryEscape(filter) + "&limit=2&offset=1"
	rec := httptest.NewRecorder()
	filteredURLstatusHandler(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 2 || response.Limit != 2 || response.Offset != 1 || response.Count != 2 ||
		!response.HasMore || response.NextOffset == nil || *response.NextOffset != 3 {
		t.Fatalf("source status metadata = %+v", response)
	}
	if len(handler.queries) != 2 {
		t.Fatalf("queries = %d, want 2 (page + enrichment)", len(handler.queries))
	}
	pageQuery := handler.queries[0]
	if !strings.Contains(pageQuery.Query, "ORDER BY source_id ASC") ||
		!strings.Contains(pageQuery.Query, "LIMIT ?") || !strings.Contains(pageQuery.Query, "OFFSET ?") {
		t.Fatalf("source status page query = %s", pageQuery.Query)
	}
	if len(pageQuery.Args) != 3 {
		t.Fatalf("page args = %#v, want 3", pageQuery.Args)
	}
	wantFilterArg := "%" + cmn.NormalizeURL(filter) + "%"
	if pageQuery.Args[0] != wantFilterArg {
		t.Fatalf("literal URL filter arg = %#v, want %#v", pageQuery.Args[0], wantFilterArg)
	}
	if strings.Contains(pageQuery.Query, "limit=10&offset=20") || strings.Contains(pageQuery.Query, "&offset:") {
		t.Fatalf("pagination was appended to literal SQL filter: %s", pageQuery.Query)
	}
	if pageQuery.Args[1] != 3 || pageQuery.Args[2] != 1 {
		t.Fatalf("source status page pagination args = %#v, want look-ahead 3 offset 1", pageQuery.Args)
	}
	enrichQuery := handler.queries[1]
	if len(enrichQuery.Args) != 2 || enrichQuery.Args[0] != uint64(1) || enrichQuery.Args[1] != uint64(2) {
		t.Fatalf("email enrichment args = %#v, want only selected page source IDs 1 and 2", enrichQuery.Args)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestSourceStatusesCollectionDefaultAndLargeLimitValidation(t *testing.T) {
	t.Run("default and explicit large page", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			path       string
			rowCount   int
			wantLimit  int
			wantOffset int
			wantItems  int
			wantMore   bool
			wantArg    any
		}{
			{name: "default", path: "/v1/source/statuses", rowCount: 2, wantLimit: 10, wantOffset: 0, wantItems: 2, wantMore: false, wantArg: 11},
			{name: "large limit", path: "/v1/source/statuses?limit=101&offset=5", rowCount: 1, wantLimit: 101, wantOffset: 5, wantItems: 1, wantMore: false, wantArg: 102},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db, mock, err := sqlmock.New()
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
				expectCapturedQuery(mock, `(?s)ORDER BY source_id ASC`, sourceStatusMockRows(tc.rowCount))
				expectCapturedQuery(mock, `(?s)WHERE mailbox\.source_id IN`, emptyEmailStatusRows())
				rec := httptest.NewRecorder()
				allURLstatusHandler(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
				}
				var response StatusResponse
				if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
					t.Fatal(err)
				}
				if response.Limit != tc.wantLimit || response.Offset != tc.wantOffset || len(response.Items) != tc.wantItems ||
					response.HasMore != tc.wantMore || response.Count != tc.wantItems {
					t.Fatalf("status response = %+v", response)
				}
				captured := handler.queries[0]
				if captured.Args[0] != tc.wantArg {
					t.Fatalf("status query limit arg = %#v, want %#v", captured.Args[0], tc.wantArg)
				}
				if tc.wantOffset > 0 && captured.Args[1] != tc.wantOffset {
					t.Fatalf("status query offset arg = %#v, want %d", captured.Args[1], tc.wantOffset)
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	})

	t.Run("invalid pagination returns 400 before database", func(t *testing.T) {
		for _, path := range []string{
			"/v1/source/statuses?limit=-1",
			"/v1/source/statuses?offset=-1",
			"/v1/source/statuses?limit=abc",
			"/v1/source/statuses?limit=999999999999999999999999999",
			"/v1/source/statuses/filter?q=example&limit=9223372036854775807",
		} {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
			rec := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, path, nil)
			if strings.Contains(path, "/filter") {
				filteredURLstatusHandler(rec, request)
			} else {
				allURLstatusHandler(rec, request)
			}
			_ = db.Close()
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("%s status = %d, want 400, body=%s", path, rec.Code, rec.Body.String())
			}
			if len(handler.queries) != 0 {
				t.Fatalf("%s reached database: %#v", path, handler.queries)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func intToStringForPagination(value int) string { return strconv.Itoa(value) }

func TestAllTypedCollectionEndpointsReturnPagedEmptyCollectionsAndTemplates(t *testing.T) {
	tests := []struct {
		name          string
		path          string
		handler       http.HandlerFunc
		queryPattern  string
		templatePath  string
		selectorParts []string
	}{
		{
			name: "correlated sources", path: "/v1/search/correlated_sources?domain=example.test",
			handler: searchCorrelatedSourcesByDomainHandler, queryPattern: `(?s)SELECT \* FROM find_correlated_sources_by_domain\(\$1\)`,
			templatePath: "/v1/search/correlated_sources", selectorParts: []string{"domain={domain}"},
		},
		{
			name: "pages", path: "/v1/search/pages?q=forecast",
			handler: searchPagesFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_pages\(\$1, \$2\)`,
			templatePath: "/v1/search/pages", selectorParts: []string{"q={q}", "lang={lang}"},
		},
		{
			name: "scraped data", path: "/v1/search/scraped_data?q=example",
			handler: searchScrapedDataFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_scraped_data\(\$1\)`,
			templatePath: "/v1/search/scraped_data", selectorParts: []string{"q={q}"},
		},
		{
			name: "scraped data field", path: "/v1/search/scraped_data_field?field_name=server&field_value=nginx",
			handler: searchScrapedDataFieldFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_scraped_data_field\(\$1, \$2\)`,
			templatePath: "/v1/search/scraped_data_field", selectorParts: []string{"field_name={field_name}", "field_value={field_value}"},
		},
		{
			name: "artifacts", path: "/v1/search/artifacts?q=nginx",
			handler: searchArtifactsFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_artifacts\(\$1\)`,
			templatePath: "/v1/search/artifacts", selectorParts: []string{"q={q}"},
		},
		{
			name: "artifacts field", path: "/v1/search/artifacts_field?field_name=server&field_value=nginx",
			handler: searchArtifactsFieldFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_artifacts_field\(\$1, \$2\)`,
			templatePath: "/v1/search/artifacts_field", selectorParts: []string{"field_name={field_name}", "field_value={field_value}"},
		},
		{
			name: "artifacts fields", path: "/v1/search/artifacts_fields?filters=" + url.QueryEscape(`{"server":"nginx"}`),
			handler: searchArtifactsFieldsFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_artifacts_fields\(\$1::jsonb\)`,
			templatePath: "/v1/search/artifacts_fields", selectorParts: []string{"filters={filters}"},
		},
		{
			name: "artifacts attribute", path: "/v1/search/artifacts_attribute?field_name=server&field_value=nginx",
			handler: searchArtifactsByAttributeFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_artifacts_by_attribute\(\$1, \$2\)`,
			templatePath: "/v1/search/artifacts_attribute", selectorParts: []string{"field_name={field_name}", "field_value={field_value}"},
		},
		{
			name: "objects attribute", path: "/v1/search/objects_attribute?field_name=server&field_value=nginx",
			handler: searchObjectsByAttributeFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_objects_by_attribute\(\$1, \$2\)`,
			templatePath: "/v1/search/objects_attribute", selectorParts: []string{"field_name={field_name}", "field_value={field_value}"},
		},
		{
			name: "objects attributes", path: "/v1/search/objects_attributes?filters=" + url.QueryEscape(`{"server":"nginx"}`),
			handler: searchObjectsByAttributesFunctionHandler, queryPattern: `(?s)SELECT \* FROM search_objects_by_attributes\(\$1::jsonb\)`,
			templatePath: "/v1/search/objects_attributes", selectorParts: []string{"filters={filters}"},
		},
		{
			name: "source uid by name", path: "/v1/search/source_uid_by_name?source_name=Example",
			handler: searchSourceUIDByNameHandler, queryPattern: `(?s)FROM Sources`,
			templatePath: "/v1/search/source_uid_by_name", selectorParts: []string{"source_name={source_name}"},
		},
		{
			name: "source uid by url", path: "/v1/search/source_uid_by_url?source_url=https%3A%2F%2Fexample.test",
			handler: searchSourceUIDByURLHandler, queryPattern: `(?s)FROM Sources`,
			templatePath: "/v1/search/source_uid_by_url", selectorParts: []string{"source_url={source_url}"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			handler := installPaginationCaptureHandler(t, db, cdb.DBPostgresStr)
			expectCapturedQuery(mock, tc.queryPattern, sqlmock.NewRows([]string{"empty"}))
			rec := httptest.NewRecorder()
			tc.handler(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
			}
			var raw map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			items, ok := raw["items"].([]any)
			if !ok || len(items) != 0 {
				t.Fatalf("items = %#v, want empty JSON array", raw["items"])
			}
			var response SearchFunctionResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Queries.Limit != 10 || response.Queries.Offset != 0 || response.Queries.HasMore || response.Queries.NextOffset != nil {
				t.Fatalf("pagination metadata = %+v", response.Queries)
			}
			if len(response.Queries.Request) != 1 || response.Queries.Request[0].Count != 0 || response.Queries.Request[0].TotalResults != 0 {
				t.Fatalf("request metadata = %+v", response.Queries.Request)
			}
			wantTemplate := tc.templatePath + "?" + strings.Join(append(tc.selectorParts, "limit={limit}", "offset={offset}"), "&")
			if !strings.Contains(response.URL.Template, wantTemplate) {
				t.Fatalf("template = %q, want substring %q", response.URL.Template, wantTemplate)
			}
			if len(handler.queries) != 1 {
				t.Fatalf("queries = %d, want 1", len(handler.queries))
			}
			captured := handler.queries[0]
			lookAheadArgIndex := len(captured.Args) - 1
			if tc.name == "source uid by name" || tc.name == "source uid by url" {
				lookAheadArgIndex = 1
			}
			if lookAheadArgIndex < 0 || lookAheadArgIndex >= len(captured.Args) || captured.Args[lookAheadArgIndex] != 11 {
				t.Fatalf("look-ahead limit missing from args: %#v", captured.Args)
			}
			if strings.Count(captured.Query, "LIMIT $") != 1 {
				t.Fatalf("typed query must have one bound LIMIT: %s", captured.Query)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLegacyCollectionEndpointsReturnEmptyArraysAndActualTemplates(t *testing.T) {
	oldReturn404 := config.API.Return404
	config.API.Return404 = false
	t.Cleanup(func() { config.API.Return404 = oldReturn404 })

	tests := []struct {
		name         string
		path         string
		handler      http.HandlerFunc
		queryPattern string
		pathTemplate string
	}{
		{name: "general", path: "/v1/search/general?q=empty", handler: searchHandler, queryPattern: `(?s)SearchIndex si`, pathTemplate: "/v1/search/general?q={q}&limit={limit}&offset={offset}"},
		{name: "netinfo", path: "/v1/search/netinfo?q=empty", handler: netInfoHandler, queryPattern: `(?s)NetInfo ni`, pathTemplate: "/v1/search/netinfo?q={q}&limit={limit}&offset={offset}"},
		{name: "httpinfo", path: "/v1/search/httpinfo?q=empty", handler: httpInfoHandler, queryPattern: `(?s)HTTPInfo hi`, pathTemplate: "/v1/search/httpinfo?q={q}&limit={limit}&offset={offset}"},
		{name: "screenshot", path: "/v1/search/screenshot?q=empty", handler: scrImgSrchHandler, queryPattern: `(?s)Screenshots AS s`, pathTemplate: "/v1/search/screenshot?q={q}&limit={limit}&offset={offset}"},
		{name: "webobject", path: "/v1/search/webobject?q=empty", handler: webObjectHandler, queryPattern: `(?s)WebObjects AS wo`, pathTemplate: "/v1/search/webobject?q={q}&limit={limit}&offset={offset}"},
		{name: "correlated sites", path: "/v1/search/correlated_sites?q=empty", handler: webCorrelatedSitesHandler, queryPattern: `(?s)find_correlated_sources_by_domain`, pathTemplate: "/v1/search/correlated_sites?q={q}&limit={limit}&offset={offset}"},
		{name: "collected data", path: "/v1/search/collected_data?q=empty", handler: webScrapedDataHandler, queryPattern: `(?s)WebObjects AS sd`, pathTemplate: "/v1/search/collected_data?q={q}&limit={limit}&offset={offset}"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
			expectCapturedQuery(mock, tc.queryPattern, sqlmock.NewRows([]string{"empty"}))
			rec := httptest.NewRecorder()
			tc.handler(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
			}
			var raw map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			items, ok := raw["items"].([]any)
			if !ok || len(items) != 0 {
				t.Fatalf("items = %#v, want empty JSON array", raw["items"])
			}
			queries := raw["queries"].(map[string]any)
			if queries["limit"] != float64(10) || queries["offset"] != float64(0) || queries["has_more"] != false {
				t.Fatalf("queries = %#v", queries)
			}
			if _, exists := queries["next_offset"]; exists {
				t.Fatalf("empty final page unexpectedly exposed next_offset: %#v", queries)
			}
			urlMap := raw["url"].(map[string]any)
			if !strings.Contains(urlMap["template"].(string), tc.pathTemplate) {
				t.Fatalf("template = %q, want %q", urlMap["template"], tc.pathTemplate)
			}
			captured := handler.queries[0]
			if strings.Count(captured.Query, "LIMIT $") != 1 {
				t.Fatalf("legacy query must have one bound LIMIT: %s", captured.Query)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSingleSourceStatusHandlerUsesLiteralFilterAndPagination(t *testing.T) {
	filter := "https://example.test/search?limit=10&offset=20"
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	handler := installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
	expectCapturedQuery(mock, `(?s)WHERE url LIKE \?`, sourceStatusMockRows(2))
	expectCapturedQuery(mock, `(?s)WHERE mailbox\.source_id IN`, emptyEmailStatusRows())

	path := "/v1/source/status?q=" + url.QueryEscape(filter) + "&limit=1&offset=0"
	rec := httptest.NewRecorder()
	singleURLstatusHandler(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var response StatusResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Items) != 1 || response.Limit != 1 || response.Offset != 0 || response.Count != 1 ||
		!response.HasMore || response.NextOffset == nil || *response.NextOffset != 1 {
		t.Fatalf("single status metadata = %+v", response)
	}
	pageQuery := handler.queries[0]
	wantFilterArg := "%" + cmn.NormalizeURL(filter) + "%"
	if len(pageQuery.Args) != 3 || pageQuery.Args[0] != wantFilterArg || pageQuery.Args[1] != 2 || pageQuery.Args[2] != 0 {
		t.Fatalf("single status page args = %#v, want [%q 2 0]", pageQuery.Args, wantFilterArg)
	}
	if !strings.Contains(pageQuery.Query, "LIMIT ?") || !strings.Contains(pageQuery.Query, "OFFSET ?") {
		t.Fatalf("single status SQL pagination missing: %s", pageQuery.Query)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
