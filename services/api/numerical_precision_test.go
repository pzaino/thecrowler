package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func TestCollectedDataAPIResponsePreservesNumericalPrecision(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
	rows := sqlmock.NewRows([]string{"source_id", "source_uid", "url", "collected_at", "scraped_data"}).
		AddRow(uint64(11), "source-uid", "https://example.test/page", "2026-01-01T00:00:00Z", []byte(`{
			"primary": 18119920003820391,
			"secondary": 9007199254740993,
			"small": 42,
			"fraction": 0.1,
			"nested": [18119920003820391, {"ok": true}],
			"empty": [],
			"none": null
		}`))
	expectCapturedQuery(mock, `(?s)WebObjects AS sd`, rows)
	rec := httptest.NewRecorder()
	webScrapedDataHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/collected_data?q=precision", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		`"primary":"18119920003820391"`,
		`"secondary":"9007199254740993"`,
		`"small":42`,
		`"fraction":0.1`,
		`"nested":["18119920003820391",{"ok":true}]`,
		`"empty":[]`,
		`"none":null`,
		`"limit":10`,
		`"offset":0`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("collected-data response missing %s: %s", want, body)
		}
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(body)
	if err != nil {
		t.Fatal(err)
	}
	response := decoded.(map[string]interface{})
	items := response["items"].([]interface{})
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	details := items[0].(map[string]interface{})["details"].(map[string]interface{})
	if details["primary"] != "18119920003820391" || details["secondary"] != "9007199254740993" {
		t.Fatalf("details = %#v", details)
	}
	if number, ok := details["small"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("small = %T(%v)", details["small"], details["small"])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWebObjectAPIReadbackDoesNotRoundStoredDetailsAgain(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
	rows := sqlmock.NewRows([]string{
		"source_uid", "object_link", "created_at", "last_updated_at", "object_type",
		"object_hash", "object_content", "object_html", "details",
	}).AddRow(
		"source-uid", "db", "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", "application/json",
		"hash-a", "body", `<pre>body</pre>`,
		[]byte(`{"scraped_data":{"id":18119920003820391,"small":42}}`),
	)
	mock.ExpectQuery(`(?s)WebObjects AS wo`).WillReturnRows(rows)
	rec := httptest.NewRecorder()
	webObjectHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/webobject?q=example.com", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, `"id":18119920003820391`) {
		t.Fatalf("stored numeric token was rounded on readback: %s", body)
	}
	if strings.Contains(body, `"id":18119920003820392`) {
		t.Fatalf("stored numeric token was silently changed: %s", body)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
