package crawler

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func TestNormalizeJSONPreservesPrecisionAndRepairsValues(t *testing.T) {
	input := map[string]any{
		"safe":         json.Number("42"),
		"decimal":      json.Number("0.1"),
		"unsafe":       json.Number("18119920003820391"),
		"native_safe":  int64(42),
		"native_big":   int64(9007199254740993),
		"nested":       []any{json.Number("3399890918314978290"), map[string]any{"ok": true}, []any{}},
		"empty":        []any{},
		"null_value":   nil,
		"bool_value":   true,
		"leading_zero": "00123",
		"unicode":      "café\x00tail",
		"invalid_utf8": string([]byte{'a', 0xff, 'b'}),
		"raw":          json.RawMessage(`{"inner":18119920003820391}`),
	}
	normalized, err := normalizeJSON(input)
	require.NoError(t, err)
	require.True(t, json.Valid(normalized))
	text := string(normalized)
	for _, want := range []string{
		`"safe":42`,
		`"decimal":0.1`,
		`"unsafe":"18119920003820391"`,
		`"native_safe":42`,
		`"native_big":"9007199254740993"`,
		`"3399890918314978290"`,
		`"empty":[]`,
		`"null_value":null`,
		`"bool_value":true`,
		`"leading_zero":"00123"`,
		`"inner":"18119920003820391"`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("normalized JSON missing %s: %s", want, text)
		}
	}
	if strings.Contains(text, "café") == false || strings.ContainsRune(text, '\x00') {
		t.Fatalf("unicode/NUL cleanup regressed: %s", text)
	}
	assert.NotContains(t, text, "invalid_utf8\":\"a\ufffdb")
}

func TestDecodeJSONDocumentRepairsAndPreservesLargeIdentifiers(t *testing.T) {
	decoded, ok := decodeJSONDocument(`{
		"id": 18119920003820391,
		"small": 42,
		"big": 9007199254740993e0,
		"nested": {"ids": [9007199254740992, 9007199254740993], "text": "café"},
		"empty": [],
		"none": null,
		"flag": true,
	}`)
	require.True(t, ok)
	object := decoded.(map[string]any)
	if object["id"] != "18119920003820391" {
		t.Fatalf("id = %T(%v)", object["id"], object["id"])
	}
	if object["small"].(json.Number).String() != "42" {
		t.Fatalf("small = %#v", object["small"])
	}
	if object["big"] != "9007199254740993e0" {
		t.Fatalf("big = %T(%v)", object["big"], object["big"])
	}
	nested := object["nested"].(map[string]any)
	ids := nested["ids"].([]any)
	if ids[0].(json.Number).String() != "9007199254740992" || ids[1] != "9007199254740993" {
		t.Fatalf("nested ids = %#v", ids)
	}
	if nested["text"] != "café" {
		t.Fatalf("unicode text changed: %#v", nested["text"])
	}
	if arr, ok := object["empty"].([]any); !ok || len(arr) != 0 {
		t.Fatalf("empty array changed: %#v", object["empty"])
	}
	if object["none"] != nil || object["flag"] != true {
		t.Fatalf("null/bool changed: %#v %#v", object["none"], object["flag"])
	}
}

func TestDecodeBodyContentPreservesXHRPrecisionAndDoesNotLoseLargeScalar(t *testing.T) {
	driver := vdi.WebDriver(&pageSourceDriver{html: ""})
	body := `{"wrapper":"{\"id\":18119920003820391,\"small\":42}","big":1e400,"tiny":1e-400,"ordinary":12.5,"unicode":"café"}`
	decoded, detected := decodeBodyContent(driver, body, false, "https://example.test/api/xhr")
	if detected != JSONType {
		t.Fatalf("detected type = %q, want %q", detected, JSONType)
	}
	object, ok := decoded.(map[string]any)
	require.True(t, ok)
	if object["big"] != "1e400" || object["tiny"] != "1e-400" {
		t.Fatalf("overflow/underflow tokens = %#v %#v", object["big"], object["tiny"])
	}
	if number, ok := object["ordinary"].(json.Number); !ok || number.String() != "12.5" {
		t.Fatalf("ordinary = %T(%v)", object["ordinary"], object["ordinary"])
	}
	if object["unicode"] != "café" {
		t.Fatalf("unicode = %#v", object["unicode"])
	}
	wrapper, ok := object["wrapper"].(map[string]any)
	require.True(t, ok)
	if wrapper["id"] != "18119920003820391" {
		t.Fatalf("nested wrapper id = %T(%v)", wrapper["id"], wrapper["id"])
	}
	if number, ok := wrapper["small"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("nested wrapper small = %T(%v)", wrapper["small"], wrapper["small"])
	}

	scalar, detected := decodeBodyContent(driver, `1e400`, false, "https://example.test/api/scalar")
	if detected != JSONType || scalar != "1e400" {
		t.Fatalf("large scalar decode = %T(%v) type=%q", scalar, scalar, detected)
	}
}

type capturingArgument struct {
	raw []byte
}

func (a *capturingArgument) Match(value driver.Value) bool {
	switch typed := value.(type) {
	case []byte:
		a.raw = append([]byte(nil), typed...)
		return true
	case string:
		a.raw = []byte(typed)
		return true
	default:
		return false
	}
}

func TestInsertOrUpdateWebObjectsPreservesDistinctLargeIdentifiers(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()

	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)

	detailsArg := &capturingArgument{}
	mock.ExpectQuery(`(?s)INSERT INTO WebObjects`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), detailsArg).
		WillReturnRows(sqlmock.NewRows([]string{"object_id"}).AddRow(77))
	mock.ExpectExec(`(?s)INSERT INTO WebObjectsIndex`).
		WithArgs(uint64(9), int64(77)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	pageInfo := &PageInfo{
		BodyText: "page with large identifiers",
		ScrapedData: []ScrapedItem{{
			"xhr": []any{map[string]any{
				"response_body": map[string]any{
					"first":    json.Number("18119920003820391"),
					"second":   json.Number("9007199254740993"),
					"third":    int64(3399890918314978290),
					"ordinary": json.Number("42"),
					"empty":    []any{},
					"none":     nil,
				},
			}},
		}},
	}
	objectID, details, _, err := insertOrUpdateWebObjects(tx, 9, pageInfo)
	require.NoError(t, err)
	require.Equal(t, int64(77), objectID)
	text := string(details)
	for _, want := range []string{
		`"first":"18119920003820391"`,
		`"second":"9007199254740993"`,
		`"third":"3399890918314978290"`,
		`"ordinary":42`,
		`"empty":[]`,
		`"none":null`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("stored details missing %s: %s", want, text)
		}
	}
	require.NotEmpty(t, detailsArg.raw)
	require.Contains(t, string(detailsArg.raw), `"first":"18119920003820391"`)
	require.Contains(t, string(detailsArg.raw), `"second":"9007199254740993"`)
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestInsertOrUpdateWebObjectsAcceptsOversizedNumericalScalarXHRBody(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	defer db.Close()
	mock.ExpectBegin()
	tx, err := db.Begin()
	require.NoError(t, err)
	detailsArg := &capturingArgument{}
	mock.ExpectQuery(`(?s)INSERT INTO WebObjects`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), detailsArg).
		WillReturnRows(sqlmock.NewRows([]string{"object_id"}).AddRow(88))
	mock.ExpectExec(`(?s)INSERT INTO WebObjectsIndex`).
		WithArgs(uint64(12), int64(88)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	driver := vdi.WebDriver(&pageSourceDriver{html: ""})
	decoded, contentType := decodeBodyContent(driver, `1e400`, false, "https://example.test/xhr")
	require.Equal(t, JSONType, contentType)
	require.Equal(t, "1e400", decoded)
	pageInfo := &PageInfo{
		BodyText: "page with oversized scalar XHR response",
		ScrapedData: []ScrapedItem{{"xhr": []any{map[string]any{
			"response_body": decoded,
		}}}},
	}
	objectID, details, _, err := insertOrUpdateWebObjects(tx, 12, pageInfo)
	require.NoError(t, err)
	require.Equal(t, int64(88), objectID)
	require.Contains(t, string(details), `"response_body":"1e400"`)
	require.NoError(t, tx.Commit())
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestIndexObjectAttributesPreservesLargeIdentifiers(t *testing.T) {
	handler := openB2RSQLiteHandler(t)
	tx, err := handler.BeginTx(context.Background(), nil)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	config := &cfg.Config{}
	config.AttributesIndexing.WebObject = []cfg.AttributeDefinition{
		{Key: "primary", Path: "scraped_data.primary", IndexType: "string", Index: true},
		{Key: "secondary", Path: "scraped_data.secondary", IndexType: "string", Index: true},
		{Key: "small", Path: "scraped_data.small", IndexType: "integer", Index: true},
	}
	detailsJSON := []byte(`{"scraped_data":{"primary":18119920003820391,"secondary":9007199254740993,"small":42}}`)
	require.NoError(t, indexObjectAttributes(tx, 501, "webobject", detailsJSON, config, nil))
	require.NoError(t, tx.Commit())

	rows, err := handler.ExecuteQuery(`SELECT attribute_key, attribute_value, normalized_value FROM ObjectAttributes WHERE object_id = ? ORDER BY attribute_key`, 501)
	require.NoError(t, err)
	defer rows.Close()
	got := map[string][2]string{}
	for rows.Next() {
		var key, raw, normalized string
		require.NoError(t, rows.Scan(&key, &raw, &normalized))
		got[key] = [2]string{raw, normalized}
	}
	require.NoError(t, rows.Err())
	require.Equal(t, "18119920003820391", got["primary"][0])
	require.Equal(t, "18119920003820391", got["primary"][1])
	require.Equal(t, "9007199254740993", got["secondary"][0])
	require.Equal(t, "9007199254740993", got["secondary"][1])
	require.Equal(t, "42", got["small"][0])
	require.NotEqual(t, got["primary"], got["secondary"])
}

func TestToStringPreservesLargeNumericValues(t *testing.T) {
	cases := map[string]string{
		"json number": ToString(json.Number("18119920003820391")),
		"int64":       ToString(int64(9007199254740993)),
		"uint64":      ToString(uint64(3399890918314978290)),
		"int32":       ToString(int32(-42)),
	}
	if cases["json number"] != "18119920003820391" || cases["int64"] != "9007199254740993" ||
		cases["uint64"] != "3399890918314978290" || cases["int32"] != "-42" {
		t.Fatalf("ToString = %#v", cases)
	}
}

func TestNormalizeJSONHandlesReflectedStructsAndPointers(t *testing.T) {
	type nestedHolder struct {
		ID     int64                  `json:"id"`
		Small  int                    `json:"small"`
		Nested []any                  `json:"nested"`
		Extra  map[string]interface{} `json:"extra"`
	}
	input := &nestedHolder{
		ID:     9007199254740993,
		Small:  42,
		Nested: []any{json.Number("18119920003820391"), map[string]any{"ok": true}},
		Extra:  map[string]interface{}{"number": int64(3399890918314978290), "text": "café"},
	}
	normalized, err := normalizeJSON(input)
	require.NoError(t, err)
	require.True(t, json.Valid(normalized))
	text := string(normalized)
	for _, want := range []string{`"id":"9007199254740993"`, `"small":42`, `"18119920003820391"`, `"number":"3399890918314978290"`, `"text":"café"`} {
		if !strings.Contains(text, want) {
			t.Fatalf("normalized reflected value missing %s: %s", want, text)
		}
	}
}

func TestNormalizeJSONSerializesExtremeSafeExponentTokensCanonically(t *testing.T) {
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractional := "15" + strings.Repeat("0", 16382) + "e-16383"
	over := "1" + strings.Repeat("0", 16384) + "e-16384"
	compatibleFraction := "1." + strings.Repeat("0", 16383)
	zeroBoundary := "0." + strings.Repeat("0", 16383)
	input := map[string]any{
		"boundary":            json.Number(boundary),
		"negative":            json.Number("-" + boundary),
		"fractional":          json.Number(fractional),
		"over":                json.Number(over),
		"compatible_fraction": json.Number(compatibleFraction),
		"zero_boundary":       json.Number(zeroBoundary),
		"ordinary":            json.Number("0.1"),
	}
	normalized, err := normalizeJSON(input)
	require.NoError(t, err)
	require.True(t, json.Valid(normalized))
	text := string(normalized)
	require.NotContains(t, text, boundary)
	require.Contains(t, text, compatibleFraction)
	require.Contains(t, text, zeroBoundary)

	var decoded map[string]any
	require.NoError(t, json.Unmarshal(normalized, &decoded))
	assert.Equal(t, float64(1), decoded["boundary"])
	assert.Equal(t, float64(-1), decoded["negative"])
	assert.Equal(t, 1.5, decoded["fractional"])
	assert.Equal(t, 0.1, decoded["ordinary"])
	assert.Equal(t, over, decoded["over"])

	decodedWithNumbers, err := cmn.DecodeJSONStringUseNumber(text)
	require.NoError(t, err)
	object := decodedWithNumbers.(map[string]any)
	if number, ok := object["compatible_fraction"].(json.Number); !ok || number.String() != compatibleFraction {
		t.Fatalf("compatible fraction spelling changed: %T", object["compatible_fraction"])
	}
	if number, ok := object["zero_boundary"].(json.Number); !ok || number.String() != zeroBoundary {
		t.Fatalf("zero boundary spelling changed: %T", object["zero_boundary"])
	}
	if number, ok := object["boundary"].(json.Number); !ok || number.String() != "1" {
		t.Fatalf("boundary wire token = %T(%v), want json.Number(1)", object["boundary"], object["boundary"])
	}

	repeated, err := normalizeJSON(object)
	require.NoError(t, err)
	assert.Equal(t, text, string(repeated))
}

func TestDecodeBodyContentCanonicalizesExtremeSafeExponentToken(t *testing.T) {
	boundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	fractional := "15" + strings.Repeat("0", 16382) + "e-16383"
	driver := vdi.WebDriver(&pageSourceDriver{html: ""})
	body := `{"boundary":` + boundary + `,"negative":-` + boundary + `,"fractional":` + fractional + `,"ordinary":42}`
	decoded, detected := decodeBodyContent(driver, body, false, "https://example.test/api/xhr")
	require.Equal(t, JSONType, detected)
	object, ok := decoded.(map[string]any)
	require.True(t, ok)
	for key, want := range map[string]string{
		"boundary":   "1",
		"negative":   "-1",
		"fractional": "1.5",
		"ordinary":   "42",
	} {
		number, ok := object[key].(json.Number)
		require.True(t, ok, "%s type = %T", key, object[key])
		require.Equal(t, want, number.String(), "%s token", key)
	}
	normalized, err := normalizeJSON(decoded)
	require.NoError(t, err)
	require.NotContains(t, string(normalized), boundary)
	var ordinary map[string]any
	require.NoError(t, json.Unmarshal(normalized, &ordinary))
	assert.Equal(t, float64(1), ordinary["boundary"])
	assert.Equal(t, float64(-1), ordinary["negative"])
	assert.Equal(t, 1.5, ordinary["fractional"])
	assert.Equal(t, float64(42), ordinary["ordinary"])
}
