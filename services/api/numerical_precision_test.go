package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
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

func TestAPIPluginRequestParamsPreserveUnsafeNumbersForJavaScript(t *testing.T) {
	plugin := plg.NewJSPlugin(`// name: api_numeric_precision_test
// type: engine_plugin
result = {
	id: params.jsonData.id,
	id_type: typeof params.jsonData.id,
	small: params.jsonData.small,
	small_type: typeof params.jsonData.small,
	items: params.jsonData.items,
	nested_id: params.jsonData.nested.id,
	quoted: params.jsonData.quoted,
	http_method: params.http.method
};
`)
	body := `{"id":18119920003820392,"small":42,"fraction":0.1,"items":["1234","true","null"],"nested":{"id":9007199254740993},"quoted":"18119920003820392"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/plugin/api_numeric_precision_test", strings.NewReader(body))
	rec := httptest.NewRecorder()
	var execute func(context.Context, *vdi.WebDriver, *cdb.Handler, int, map[string]interface{}) (map[string]interface{}, error) = plugin.ExecuteContext
	handleNormalAPIPluginWithExecutor(rec, req, *plugin, execute)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var response map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v: %s", err, rec.Body.String())
	}
	if response["id"] != "18119920003820392" || response["id_type"] != "string" {
		t.Fatalf("id/id_type = %#v/%#v", response["id"], response["id_type"])
	}
	if response["small"] != float64(42) || response["small_type"] != "number" {
		t.Fatalf("small/small_type = %#v/%#v", response["small"], response["small_type"])
	}
	if response["nested_id"] != "9007199254740993" || response["quoted"] != "18119920003820392" || response["http_method"] != http.MethodPost {
		t.Fatalf("response = %#v", response)
	}
	items, ok := response["items"].([]interface{})
	if !ok || len(items) != 3 || items[0] != "1234" || items[1] != "true" || items[2] != "null" {
		t.Fatalf("items = %#v", response["items"])
	}
}

func TestCollectedDataAPIResponseSerializesExtremeSafeExponentTokensCanonically(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractional := "15" + strings.Repeat("0", 16382) + "e-16383"
	over := "1" + strings.Repeat("0", 16384) + "e-16384"
	rows := sqlmock.NewRows([]string{"source_id", "source_uid", "url", "collected_at", "scraped_data"}).
		AddRow(uint64(11), "source-uid", "https://example.test/page", "2026-01-01T00:00:00Z",
			[]byte(fmt.Sprintf(`{"boundary":%s,"negative":-%s,"fractional":%s,"over":%s,"ordinary":0.1}`,
				boundary, boundary, fractional, over)))
	expectCapturedQuery(mock, `(?s)WebObjects AS sd`, rows)
	rec := httptest.NewRecorder()
	webScrapedDataHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/collected_data?q=precision", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, boundary) {
		t.Fatal("collected-data response retained extreme original spelling")
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("ordinary decode response: %v: %s", err, body)
	}
	items := response["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	details := items[0].(map[string]any)["details"].(map[string]any)
	if details["boundary"] != float64(1) || details["negative"] != float64(-1) ||
		details["fractional"] != float64(1.5) || details["ordinary"] != float64(0.1) {
		t.Fatalf("decoded details = %#v", details)
	}
	if details["over"] != over {
		t.Fatalf("over-boundary details value = %T(len=%d), want exact string", details["over"], len(over))
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestWebObjectAPIReadbackCanonicalizesExtremeSafeExponentToken(t *testing.T) {
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	installPaginationCaptureHandler(t, db, cdb.DBSQLiteStr)
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	rows := sqlmock.NewRows([]string{
		"source_uid", "object_link", "created_at", "last_updated_at", "object_type",
		"object_hash", "object_content", "object_html", "details",
	}).AddRow(
		"source-uid", "db", "2026-01-01T00:00:00Z", "2026-01-01T01:00:00Z", "application/json",
		"hash-a", "body", `<pre>body</pre>`,
		[]byte(`{"scraped_data":{"boundary":`+boundary+`,"legacy":18119920003820391}}`),
	)
	mock.ExpectQuery(`(?s)WebObjects AS wo`).WillReturnRows(rows)
	rec := httptest.NewRecorder()
	webObjectHandler(rec, httptest.NewRequest(http.MethodGet, "/v1/search/webobject?q=example.com", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, boundary) {
		t.Fatal("webobject response retained extreme original spelling")
	}
	if !strings.Contains(body, `"boundary":1`) || !strings.Contains(body, `"legacy":18119920003820391`) {
		t.Fatalf("webobject response changed expected tokens: %s", body)
	}
	var response map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("ordinary decode webobject response: %v: %s", err, body)
	}
	items := response["items"].([]any)
	details := items[0].(map[string]any)["details"].(map[string]any)
	scraped := details["scraped_data"].(map[string]any)
	if scraped["boundary"] != float64(1) {
		t.Fatalf("decoded boundary = %T(%v), want 1", scraped["boundary"], scraped["boundary"])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
