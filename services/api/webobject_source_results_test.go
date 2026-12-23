package main

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

var sourceWebObjectColumns = []string{
	"source_uid",
	"page_url",
	"object_link",
	"created_at",
	"last_updated_at",
	"object_type",
	"object_hash",
	"object_content",
	"object_html",
	"details",
	"has_more",
}

func newSourceWebObjectRows() *sqlmock.Rows {
	return sqlmock.NewRows(sourceWebObjectColumns).
		AddRow(
			"source-uid-7",
			"https://example.test/about",
			"db",
			"2026-12-18T00:00:01Z",
			"2026-12-18T01:00:01Z",
			"text/html",
			"hash-shared",
			"shared body",
			"<p>shared</p>",
			[]byte(`{"links":["https://example.test/about"],"shared":true}`),
			false,
		).
		AddRow(
			"source-uid-7",
			"https://example.test/contact",
			"db",
			"2026-12-18T00:00:02Z",
			"2026-12-18T01:00:02Z",
			"text/html",
			"hash-shared",
			"shared body",
			"<p>shared</p>",
			[]byte(`{"links":["https://example.test/contact"],"shared":true}`),
			false,
		).
		AddRow(
			"source-uid-7",
			"https://example.test/about",
			"s3://bucket/object-two",
			"2026-12-18T00:00:03Z",
			"2026-12-18T01:00:03Z",
			"application/json",
			"hash-two",
			`{"ok":true}`,
			"<pre>{}</pre>",
			[]byte(`{"links":[],"kind":"secondary"}`),
			false,
		)
}

func assertSourceWebObjectAssociations(t *testing.T, response WebObjectResponse) {
	t.Helper()
	if len(response.Items) != 3 {
		t.Fatalf("items = %d, want 3 page/object associations: %#v", len(response.Items), response.Items)
	}
	wantPageURLs := []string{
		"https://example.test/about",
		"https://example.test/contact",
		"https://example.test/about",
	}
	wantLinks := []string{"db", "db", "s3://bucket/object-two"}
	wantHashes := []string{"hash-shared", "hash-shared", "hash-two"}
	for i := range response.Items {
		item := response.Items[i]
		if item.SourceUID != "source-uid-7" {
			t.Fatalf("item %d source_uid = %q", i, item.SourceUID)
		}
		if item.PageURL != wantPageURLs[i] {
			t.Fatalf("item %d page_url = %q, want %q", i, item.PageURL, wantPageURLs[i])
		}
		if item.ObjectLink != wantLinks[i] {
			t.Fatalf("item %d link = %q, want %q", i, item.ObjectLink, wantLinks[i])
		}
		if item.ObjectHash != wantHashes[i] {
			t.Fatalf("item %d hash = %q, want %q", i, item.ObjectHash, wantHashes[i])
		}
		if item.CreatedAt == "" || item.LastUpdatedAt == "" || item.ObjectType == "" ||
			item.ObjectContent == "" || item.ObjectHTML == "" || len(item.Details) == 0 {
			t.Fatalf("item %d lost existing fields: %+v", i, item)
		}
	}
	if response.Items[0].ObjectHash != response.Items[1].ObjectHash ||
		response.Items[0].ObjectContent != response.Items[1].ObjectContent {
		t.Fatalf("shared object payload was not preserved across page associations: %+v", response.Items[:2])
	}
	if response.Items[0].PageURL == response.Items[1].PageURL {
		t.Fatalf("shared deduplicated object lost distinct page URLs: %+v", response.Items[:2])
	}
	if response.Items[2].PageURL != "https://example.test/about" || response.Items[2].ObjectLink != "s3://bucket/object-two" {
		t.Fatalf("second object association = %+v", response.Items[2])
	}
	var detail map[string]any
	if err := json.Unmarshal(response.Items[0].Details, &detail); err != nil || detail["shared"] != true {
		t.Fatalf("details payload = %s, err=%v", response.Items[0].Details, err)
	}
}

func TestSourceWebObjectSearchReturnsPageURLAndAssociations(t *testing.T) {
	results := make(map[string][]WebObjectRow)

	t.Run("source id", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)SELECT DISTINCT.*si\.page_url.*WebObjects AS wo`).
			WithArgs(int64(7), 11, 0).
			WillReturnRows(newSourceWebObjectRows())
		handler := cdb.Handler(&sourceAPITestHandler{db: db})
		response, err := performWebObjectSearchBySourceID(context.Background(), 7, &handler)
		if err != nil {
			t.Fatalf("performWebObjectSearchBySourceID: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
		assertSourceWebObjectAssociations(t, response)
		results["source_id"] = response.Items
	})

	t.Run("source uid", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)SELECT DISTINCT.*si\.page_url.*WebObjects AS wo`).
			WithArgs("source-uid-7", 11, 0).
			WillReturnRows(newSourceWebObjectRows())
		handler := cdb.Handler(&sourceAPITestHandler{db: db})
		response, err := performWebObjectSearchBySourceUID(context.Background(), "source-uid-7", &handler)
		if err != nil {
			t.Fatalf("performWebObjectSearchBySourceUID: %v", err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
		assertSourceWebObjectAssociations(t, response)
		results["source_uid"] = response.Items
	})

	if !reflect.DeepEqual(results["source_id"], results["source_uid"]) {
		t.Fatalf("source id and source uid results differ:\nid=%+v\nuid=%+v", results["source_id"], results["source_uid"])
	}
}

func TestGenericWebObjectSearchStillReadsNineColumnProjection(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	rows := sqlmock.NewRows([]string{
		"source_uid",
		"object_link",
		"created_at",
		"last_updated_at",
		"object_type",
		"object_hash",
		"object_content",
		"object_html",
		"details",
	}).AddRow(
		"source-uid-9",
		"db",
		"2026-12-18T00:00:01Z",
		"2026-12-18T01:00:01Z",
		"text/html",
		"hash-nine",
		"generic body",
		"<p>generic</p>",
		[]byte(`{"generic":true}`),
	)
	mock.ExpectQuery(`(?s)WebObjects AS wo`).WillReturnRows(rows)

	handler := cdb.Handler(&sourceAPITestHandler{db: db})
	response, err := performWebObjectSearch(context.Background(), `{"url":"example.test"}`, postQuery, &handler)
	if err != nil {
		t.Fatalf("performWebObjectSearch: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("database expectations: %v", err)
	}
	if len(response.Items) != 1 {
		t.Fatalf("generic items = %d, want 1", len(response.Items))
	}
	item := response.Items[0]
	if item.SourceUID != "source-uid-9" || item.ObjectLink != "db" || item.ObjectHash != "hash-nine" ||
		item.ObjectContent != "generic body" || item.ObjectHTML != "<p>generic</p>" ||
		string(item.Details) != `{"generic":true}` {
		t.Fatalf("generic item lost fields: %+v", item)
	}
	if item.PageURL != "" {
		t.Fatalf("generic nine-column projection unexpectedly populated page_url %q", item.PageURL)
	}
}

func TestSourceWebObjectSearchSupportsBIGINTSourceIDAndEmptyResults(t *testing.T) {
	t.Run("BIGINT source id with empty result", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)WebObjects AS wo`).
			WithArgs(int64(math.MaxInt64), 11, 0).
			WillReturnRows(sqlmock.NewRows(sourceWebObjectColumns))
		handler := cdb.Handler(&sourceAPITestHandler{db: db})
		response, err := performWebObjectSearchBySourceID(context.Background(), math.MaxInt64, &handler)
		if err != nil {
			t.Fatalf("performWebObjectSearchBySourceID: %v", err)
		}
		if len(response.Items) != 0 {
			t.Fatalf("items = %d, want empty result", len(response.Items))
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
	})

	t.Run("empty source uid result", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		if err != nil {
			t.Fatalf("sqlmock: %v", err)
		}
		defer db.Close()
		mock.ExpectQuery(`(?s)WebObjects AS wo`).
			WithArgs("missing-source-uid", 11, 0).
			WillReturnRows(sqlmock.NewRows(sourceWebObjectColumns))
		handler := cdb.Handler(&sourceAPITestHandler{db: db})
		response, err := performWebObjectSearchBySourceUID(context.Background(), "missing-source-uid", &handler)
		if err != nil {
			t.Fatalf("performWebObjectSearchBySourceUID: %v", err)
		}
		if len(response.Items) != 0 {
			t.Fatalf("items = %d, want empty result", len(response.Items))
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatalf("database expectations: %v", err)
		}
	})
}

func TestSourceWebObjectHTTPHandlersExposePageURL(t *testing.T) {
	oldHandler := dbHandler
	oldGate := dbAdmission
	t.Cleanup(func() {
		dbHandler = oldHandler
		dbAdmission = oldGate
	})

	for _, tc := range []struct {
		name     string
		path     string
		handler  http.HandlerFunc
		queryArg any
	}{
		{
			name:     "source id endpoint",
			path:     "/v1/search/webobjects_by_source?source_id=7",
			handler:  searchWebObjectsBySourceIDHandler,
			queryArg: int64(7),
		},
		{
			name:     "source uid endpoint",
			path:     "/v1/search/webobjects_by_source_uid?source_uid=source-uid-7",
			handler:  searchWebObjectsBySourceUIDHandler,
			queryArg: "source-uid-7",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatalf("sqlmock: %v", err)
			}
			defer db.Close()
			mock.ExpectQuery(`(?s)WebObjects AS wo`).
				WithArgs(tc.queryArg, 11, 0).
				WillReturnRows(newSourceWebObjectRows())
			dbHandler = &sourceAPITestHandler{db: db}
			dbAdmission = newDBAdmissionGate(1)

			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			recorder := httptest.NewRecorder()
			tc.handler(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d, body=%s", recorder.Code, recorder.Body.String())
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatalf("database expectations: %v", err)
			}
			var decoded struct {
				Items []WebObjectRow `json:"items"`
			}
			if err := json.Unmarshal(recorder.Body.Bytes(), &decoded); err != nil {
				t.Fatalf("decode handler response: %v", err)
			}
			if len(decoded.Items) != 3 {
				t.Fatalf("items = %d, want 3: %s", len(decoded.Items), recorder.Body.String())
			}
			if decoded.Items[0].PageURL != "https://example.test/about" ||
				decoded.Items[0].ObjectLink != "db" {
				t.Fatalf("first item = %+v", decoded.Items[0])
			}
			if !strings.Contains(recorder.Body.String(), `"page_url":"https://example.test/about"`) ||
				!strings.Contains(recorder.Body.String(), `"link":"db"`) {
				t.Fatalf("response JSON missing page_url/link: %s", recorder.Body.String())
			}
		})
	}
}

func TestGeneratedOpenAPIIncludesWebObjectPageURL(t *testing.T) {
	spec := cmn.BuildOpenAPISpec([]cmn.APIRoute{{
		Path:          "/v1/search/webobject",
		Methods:       []string{"GET"},
		Description:   "Web object search endpoint",
		SuccessStatus: 200,
		QueryType:     cmn.StdAPIQuery{},
		ResponseType:  WebObjectResponse{},
	}}, cmn.OpenAPIOptions{Title: "test", Version: "v1"})
	operation, ok := spec.Paths["/v1/search/webobject"]["get"]
	if !ok {
		t.Fatal("missing generic webobject route in OpenAPI spec")
	}
	schema := operation.Responses["200"].Content["application/json"].Schema
	if schema == nil {
		t.Fatal("OpenAPI webobject response schema is missing")
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		t.Fatalf("marshal response schema: %v", err)
	}
	if !strings.Contains(string(encoded), `"page_url"`) {
		t.Fatalf("OpenAPI WebObjectRow schema missing page_url: %s", encoded)
	}
}
