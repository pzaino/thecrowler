//go:build integration

package database

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// TestPostgresSourcePagesMalformedDetails proves that historical or malformed
// WebObject details cannot make the source page endpoint fail, and that only
// supported collection shapes are exposed.
func TestPostgresSourcePagesMalformedDetails(t *testing.T) {
	db, sqlDB := openPostgresIntegrationTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	sourceUID := "itest-malformed-" + suffix
	sourceURL := "https://itest-malformed-" + suffix + ".example/"
	var sourceID uint64
	if err := sqlDB.QueryRowContext(ctx,
		`INSERT INTO Sources (source_uid, name, url) VALUES ($1, $2, $3) RETURNING source_id`,
		sourceUID, "itest-malformed", sourceURL).Scan(&sourceID); err != nil {
		t.Fatalf("insert source: %v", err)
	}

	type fixture struct {
		url     string
		details string
	}
	fixtures := []fixture{
		{sourceURL + "nulls", `{"links": null, "detected_tech": null}`},
		{sourceURL + "scalars", `{"links": "not-an-array", "detected_tech": "not-an-object"}`},
		{sourceURL + "objects", `{"links": {"a": 1}, "detected_tech": {"Nginx": {"confidence": 0.9}}}`},
		{sourceURL + "mixed", `{"links": [null, 42, {"a": 1}, "https://ok.example/a", "https://ok.example/a"], "detected_tech": {}}`},
		{sourceURL + "arrays", `{"links": [], "detected_tech": [{"name": "historical"}]}`},
	}

	indexIDs := make(map[string]uint64, len(fixtures))
	objectIDs := make([]uint64, 0, len(fixtures))
	for i, item := range fixtures {
		var indexID uint64
		if err := sqlDB.QueryRowContext(ctx,
			`INSERT INTO SearchIndex (page_url, title, summary) VALUES ($1, $2, $3) RETURNING index_id`,
			item.url, "malformed", "malformed").Scan(&indexID); err != nil {
			t.Fatalf("insert page %s: %v", item.url, err)
		}
		indexIDs[item.url] = indexID
		if _, err := sqlDB.ExecContext(ctx,
			`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`,
			sourceID, indexID); err != nil {
			t.Fatalf("link page %s: %v", item.url, err)
		}
		var objectID uint64
		if err := sqlDB.QueryRowContext(ctx,
			`INSERT INTO WebObjects (object_hash, object_type, details)
			 VALUES ($1, 'text/html', $2::jsonb) RETURNING object_id`,
			fmt.Sprintf("itest-malformed-%s-%d", suffix, i), item.details).Scan(&objectID); err != nil {
			t.Fatalf("insert object %d: %v", i, err)
		}
		objectIDs = append(objectIDs, objectID)
		if _, err := sqlDB.ExecContext(ctx,
			`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`,
			indexID, objectID); err != nil {
			t.Fatalf("link object %d: %v", i, err)
		}
	}
	allURLs := make([]string, 0, len(fixtures))
	for _, item := range fixtures {
		allURLs = append(allURLs, item.url)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM WebObjectsIndex WHERE object_id = ANY($1)`, objectIDs)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM WebObjects WHERE object_id = ANY($1)`, objectIDs)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM SearchIndex WHERE page_url = ANY($1)`, allURLs)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM Sources WHERE source_id = $1`, sourceID)
	})

	rows, err := SearchPagesBySource(ctx, db, sourceID, 10, 0)
	if err != nil {
		t.Fatalf("source pages with malformed details: %v", err)
	}
	if len(rows) != len(fixtures) {
		t.Fatalf("pages = %d, want %d", len(rows), len(fixtures))
	}
	byURL := make(map[string]SourcePageResult, len(rows))
	for _, row := range rows {
		byURL[row.PageURL] = row
	}

	assertCollections := func(url string, wantLinks []string, wantTechCount int) {
		t.Helper()
		row, ok := byURL[url]
		if !ok {
			t.Fatalf("missing page %s", url)
		}
		var links []string
		if err := json.Unmarshal(row.Links, &links); err != nil {
			t.Fatalf("%s links decode: %v (%s)", url, err, row.Links)
		}
		var tech []json.RawMessage
		if err := json.Unmarshal(row.Technologies, &tech); err != nil {
			t.Fatalf("%s technologies decode: %v (%s)", url, err, row.Technologies)
		}
		if fmt.Sprint(links) != fmt.Sprint(wantLinks) || len(tech) != wantTechCount {
			t.Fatalf("%s collections = links:%v tech-count:%d, want links:%v tech-count:%d",
				url, links, len(tech), wantLinks, wantTechCount)
		}
	}

	assertCollections(sourceURL+"nulls", nil, 0)
	assertCollections(sourceURL+"scalars", nil, 0)
	assertCollections(sourceURL+"objects", nil, 1)
	assertCollections(sourceURL+"mixed", []string{"https://ok.example/a"}, 0)
	// A historical array-shaped detection value is still exposed as a valid
	// JSON collection; the current writer emits an object.
	assertCollections(sourceURL+"arrays", nil, 1)
}
