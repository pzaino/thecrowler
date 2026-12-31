//go:build integration

package crawler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestPostgresWebObjectNumericalPrecisionPersistenceAndIndexing(t *testing.T) {
	handler, admin := openFencedRefreshPostgres(t)
	ctx := context.Background()
	unique := fmt.Sprintf("%d", time.Now().UnixNano())
	pageURL := "https://pg-precision-" + unique + ".invalid/page"

	var indexID uint64
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
		VALUES ($1, $2, $3) RETURNING index_id`,
		pageURL, "precision page "+unique, "precision summary").Scan(&indexID); err != nil {
		t.Fatalf("insert search index: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(`DELETE FROM ObjectAttributes WHERE object_type = 'webobject' AND object_id IN
			(SELECT object_id FROM WebObjectsIndex WHERE index_id = $1)`, indexID)
		_, _ = admin.Exec(`DELETE FROM WebObjectsIndex WHERE index_id = $1`, indexID)
		_, _ = admin.Exec(`DELETE FROM WebObjects WHERE object_id NOT IN (SELECT object_id FROM WebObjectsIndex)
			AND details->'scraped_data'->>'precision_marker' = $1`, unique)
		_, _ = admin.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
	})

	longFraction := "1." + strings.Repeat("0", 20000)
	longZeroFraction := "0." + strings.Repeat("0", 20000)
	canceling := "1" + strings.Repeat("0", 20000) + "e-20000"
	cancelingBoundary := "1" + strings.Repeat("0", 16383) + "e-16383"
	cancelingBoundaryOver := "1" + strings.Repeat("0", 16384) + "e-16384"
	scaleBoundary := "0." + strings.Repeat("0", 16383)
	pageInfo := &PageInfo{
		BodyText: "pg precision fixture " + unique,
		ScrapedData: []ScrapedItem{{
			"precision_marker":   unique,
			"primary":            json.Number("18119920003820391"),
			"secondary":          json.Number("9007199254740993"),
			"third":              int64(3399890918314978290),
			"ordinary":           json.Number("42"),
			"fraction":           json.Number("0.1"),
			"zero_huge":          json.Number("0e9999999999"),
			"zero_negative":      json.Number("0e-20000"),
			"long_fraction":      json.Number(longFraction),
			"long_zero_fraction": json.Number(longZeroFraction),
			"canceling":          json.Number(canceling),
			"canceling_boundary": json.Number(cancelingBoundary),
			"boundary_over":      json.Number(cancelingBoundaryOver),
			"scale_boundary":     json.Number(scaleBoundary),
			"pg_nested":          []any{json.Number("0e9999999999"), json.Number("0e-20000"), json.Number("42")},
			"nested":             []any{json.Number("9007199254740993"), map[string]any{"ok": true}, []any{}},
			"empty":              []any{},
			"none":               nil,
			"unicode":            "café",
			"invalid_utf8":       string([]byte{'a', 0xff, 'b'}),
			"nul":                "before\x00after",
			"quoted":             "18119920003820391",
			"leading":            "00123",
		}},
	}

	tx, err := handler.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin webobject tx: %v", err)
	}
	objectID, detailsJSON, _, err := insertOrUpdateWebObjects(tx, indexID, pageInfo)
	if err != nil {
		_ = tx.Rollback()
		t.Fatalf("insertOrUpdateWebObjects: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit webobject tx: %v", err)
	}

	var storedText string
	if err := handler.QueryRow(`SELECT details::text FROM WebObjects WHERE object_id = $1`, objectID).Scan(&storedText); err != nil {
		t.Fatalf("read stored details: %v", err)
	}
	for _, want := range []string{
		`"primary": "18119920003820391"`,
		`"secondary": "9007199254740993"`,
		`"third": "3399890918314978290"`,
		`"ordinary": 42`,
		`"fraction": 0.1`,
		`"zero_huge": "0e9999999999"`,
		`"zero_negative": "0e-20000"`,
		`"quoted": "18119920003820391"`,
		`"leading": "00123"`,
		`"unicode": "café"`,
	} {
		if !strings.Contains(storedText, want) {
			t.Fatalf("stored PostgreSQL JSONB missing %s", want)
		}
	}
	if len(storedText) < len(scaleBoundary) {
		t.Fatalf("stored PostgreSQL JSONB unexpectedly short: %d bytes", len(storedText))
	}
	if strings.Contains(storedText, cancelingBoundary) {
		t.Fatal("stored PostgreSQL JSONB retained extreme canceling spelling")
	}
	if strings.ContainsRune(storedText, '\x00') {
		t.Fatalf("stored PostgreSQL JSONB contains NUL: %q", storedText)
	}
	decoded, err := cmn.DecodeJSONStringUseNumber(storedText)
	if err != nil {
		t.Fatalf("decode readback: %v", err)
	}
	scraped := decoded.(map[string]interface{})["scraped_data"].(map[string]interface{})
	if scraped["primary"] != "18119920003820391" || scraped["secondary"] != "9007199254740993" ||
		scraped["third"] != "3399890918314978290" {
		t.Fatalf("readback identifiers = primary %#v secondary %#v third %#v",
			scraped["primary"], scraped["secondary"], scraped["third"])
	}
	if scraped["primary"] == scraped["secondary"] {
		t.Fatal("distinct large identifiers collapsed to the same value")
	}
	for key, want := range map[string]string{
		"zero_huge":          "0e9999999999",
		"zero_negative":      "0e-20000",
		"long_fraction":      longFraction,
		"long_zero_fraction": longZeroFraction,
		"canceling":          canceling,
		"boundary_over":      cancelingBoundaryOver,
	} {
		got, ok := scraped[key].(string)
		if !ok || got != want {
			t.Fatalf("PostgreSQL readback %s = %T(len=%d), want exact string len=%d", key, scraped[key], len(got), len(want))
		}
	}
	if number, ok := scraped["canceling_boundary"].(json.Number); !ok || number.String() != "1" {
		t.Fatalf("PostgreSQL canceling boundary readback = %T(%v), want numeric 1", scraped["canceling_boundary"], scraped["canceling_boundary"])
	}
	scaleNumber, ok := scraped["scale_boundary"].(json.Number)
	if !ok || scaleNumber.String() != scaleBoundary {
		t.Fatalf("PostgreSQL scale boundary readback = %T(len=%d), want numeric token len=%d", scraped["scale_boundary"], len(scaleNumber.String()), len(scaleBoundary))
	}
	pgNested := scraped["pg_nested"].([]interface{})
	if pgNested[0] != "0e9999999999" || pgNested[1] != "0e-20000" {
		t.Fatalf("PostgreSQL nested incompatible tokens = %#v", pgNested[:2])
	}
	if number, ok := pgNested[2].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("PostgreSQL nested ordinary number = %T(%v)", pgNested[2], pgNested[2])
	}
	if number, ok := scraped["ordinary"].(json.Number); !ok || number.String() != "42" {
		t.Fatalf("ordinary readback = %T(%v)", scraped["ordinary"], scraped["ordinary"])
	}
	if scraped["invalid_utf8"] != "ab" || scraped["nul"] != "beforeafter" {
		t.Fatalf("UTF-8/NUL cleanup regressed: %#v %#v", scraped["invalid_utf8"], scraped["nul"])
	}
	if arr, ok := scraped["empty"].([]interface{}); !ok || len(arr) != 0 {
		t.Fatalf("empty array = %#v", scraped["empty"])
	}
	if scraped["none"] != nil {
		t.Fatalf("null = %#v", scraped["none"])
	}
	nested := scraped["nested"].([]interface{})
	if nested[0] != "9007199254740993" {
		t.Fatalf("nested id = %#v", nested[0])
	}

	var links int
	if err := handler.QueryRow(`SELECT COUNT(*) FROM WebObjectsIndex WHERE index_id = $1 AND object_id = $2`, indexID, objectID).Scan(&links); err != nil {
		t.Fatalf("count WebObjectsIndex: %v", err)
	}
	if links != 1 {
		t.Fatalf("WebObjectsIndex association count = %d, want 1", links)
	}

	// Attribute indexing over the persisted PostgreSQL JSONB document.
	var currCfg cfg.Config
	currCfg.AttributesIndexing.WebObject = []cfg.AttributeDefinition{
		{Key: "primary", Path: "scraped_data.primary", IndexType: "string", Index: true},
		{Key: "secondary", Path: "scraped_data.secondary", IndexType: "string", Index: true},
		{Key: "ordinary", Path: "scraped_data.ordinary", IndexType: "integer", Index: true},
	}
	attrTx, err := handler.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin attributes tx: %v", err)
	}
	if err := indexObjectAttributes(attrTx, objectID, "webobject", detailsJSON, &currCfg, nil); err != nil {
		_ = attrTx.Rollback()
		t.Fatalf("indexObjectAttributes: %v", err)
	}
	if err := attrTx.Commit(); err != nil {
		t.Fatalf("commit attributes tx: %v", err)
	}
	rows, err := handler.ExecuteQuery(`SELECT attribute_key, attribute_value, normalized_value, value_hash
		FROM ObjectAttributes WHERE object_type = 'webobject' AND object_id = $1 ORDER BY attribute_key`, objectID)
	if err != nil {
		t.Fatalf("query ObjectAttributes: %v", err)
	}
	defer rows.Close()
	attributes := map[string][3]string{}
	for rows.Next() {
		var key, raw, normalized, hash string
		if err := rows.Scan(&key, &raw, &normalized, &hash); err != nil {
			t.Fatalf("scan attribute: %v", err)
		}
		attributes[key] = [3]string{raw, normalized, hash}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if attributes["primary"][0] != "18119920003820391" || attributes["primary"][1] != "18119920003820391" {
		t.Fatalf("primary attribute = %#v", attributes["primary"])
	}
	if attributes["secondary"][0] != "9007199254740993" || attributes["secondary"][1] != "9007199254740993" {
		t.Fatalf("secondary attribute = %#v", attributes["secondary"])
	}
	if attributes["primary"][2] == attributes["secondary"][2] {
		t.Fatal("distinct large identifiers produced the same attribute hash")
	}
	if attributes["ordinary"][0] != "42" {
		t.Fatalf("ordinary attribute = %#v", attributes["ordinary"])
	}
}
