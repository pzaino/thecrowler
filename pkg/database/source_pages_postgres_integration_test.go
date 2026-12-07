//go:build integration

package database

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// TestPostgresSourcePagesBySource verifies the source-wide page contract on a
// real PostgreSQL schema: actual SearchIndex.page_url, distinct pages, source
// scoping, deterministic ordering and bounded extracted links/technologies.
func TestPostgresSourcePagesBySource(t *testing.T) {
	db, sqlDB := openPostgresIntegrationTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	uidA := "itest-pages-a-" + suffix
	uidB := "itest-pages-b-" + suffix
	urlA1 := fmt.Sprintf("https://itest-pages-a-%s.example/one", suffix)
	urlA2 := fmt.Sprintf("https://itest-pages-a-%s.example/two", suffix)
	urlB1 := fmt.Sprintf("https://itest-pages-b-%s.example/one", suffix)

	var sourceAID, sourceBID uint64
	if err := sqlDB.QueryRowContext(ctx,
		`INSERT INTO Sources (source_uid, name, url) VALUES ($1, $2, $3) RETURNING source_id`,
		uidA, "itest-pages-a", urlA1).Scan(&sourceAID); err != nil {
		t.Fatalf("insert source A: %v", err)
	}
	if err := sqlDB.QueryRowContext(ctx,
		`INSERT INTO Sources (source_uid, name, url) VALUES ($1, $2, $3) RETURNING source_id`,
		uidB, "itest-pages-b", urlB1).Scan(&sourceBID); err != nil {
		t.Fatalf("insert source B: %v", err)
	}
	allURLs := []string{urlA1, urlA2, urlB1}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM SourceSearchIndex WHERE source_id IN ($1, $2)`, sourceAID, sourceBID)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM SearchIndex WHERE page_url = ANY($1)`, allURLs)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM Sources WHERE source_id IN ($1, $2)`, sourceAID, sourceBID)
	})

	insertPage := func(url string, sourceID uint64) uint64 {
		var indexID uint64
		if err := sqlDB.QueryRowContext(ctx,
			`INSERT INTO SearchIndex (page_url, title, summary, detected_type, detected_lang)
			 VALUES ($1, $2, $3, 'text/html', 'en') RETURNING index_id`,
			url, "page "+url, "summary "+url).Scan(&indexID); err != nil {
			t.Fatalf("insert page %s: %v", url, err)
		}
		if _, err := sqlDB.ExecContext(ctx,
			`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`,
			sourceID, indexID); err != nil {
			t.Fatalf("link page %s: %v", url, err)
		}
		return indexID
	}
	indexA1 := insertPage(urlA1, sourceAID)
	_ = insertPage(urlA2, sourceAID)
	_ = insertPage(urlB1, sourceBID)

	var objectID uint64
	details := `{"links":["` + urlA1 + `/child","https://external.example/x"],"detected_tech":{"Nginx":{"confidence":0.9}}}`
	if err := sqlDB.QueryRowContext(ctx,
		`INSERT INTO WebObjects (object_hash, object_type, details) VALUES ($1, 'text/html', $2::jsonb) RETURNING object_id`,
		"itest-object-"+suffix, details).Scan(&objectID); err != nil {
		t.Fatalf("insert web object: %v", err)
	}
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`, indexA1, objectID); err != nil {
		t.Fatalf("link web object: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM WebObjectsIndex WHERE object_id = $1`, objectID)
		_, _ = sqlDB.ExecContext(cleanupCtx, `DELETE FROM WebObjects WHERE object_id = $1`, objectID)
	})

	rows, err := SearchPagesBySource(ctx, db, sourceAID, 10, 0)
	if err != nil {
		t.Fatalf("source pages: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("source A pages = %d, want 2: %+v", len(rows), rows)
	}
	if rows[0].PageURL != urlA1 || rows[1].PageURL != urlA2 {
		t.Fatalf("source A page order = [%s, %s], want [%s, %s]", rows[0].PageURL, rows[1].PageURL, urlA1, urlA2)
	}
	if rows[0].SourceUID != uidA || rows[0].SourceID != sourceAID {
		t.Fatalf("source identity = %d/%s, want %d/%s", rows[0].SourceID, rows[0].SourceUID, sourceAID, uidA)
	}
	var links []string
	if err := json.Unmarshal(rows[0].Links, &links); err != nil {
		t.Fatalf("decode links: %v (%s)", err, rows[0].Links)
	}
	if len(links) != 2 || links[0] != "https://external.example/x" || links[1] != urlA1+"/child" {
		t.Fatalf("links = %#v", links)
	}
	var technologies []map[string]any
	if err := json.Unmarshal(rows[0].Technologies, &technologies); err != nil {
		t.Fatalf("decode technologies: %v (%s)", err, rows[0].Technologies)
	}
	if len(technologies) != 1 || technologies[0]["Nginx"] == nil {
		t.Fatalf("technologies = %#v", technologies)
	}
	if string(rows[1].Links) != "[]" || string(rows[1].Technologies) != "[]" {
		t.Fatalf("page without object details must expose empty arrays: links=%s tech=%s", rows[1].Links, rows[1].Technologies)
	}

	other, err := SearchPagesBySource(ctx, db, sourceBID, 10, 0)
	if err != nil {
		t.Fatalf("source B pages: %v", err)
	}
	if len(other) != 1 || other[0].PageURL != urlB1 {
		t.Fatalf("source B pages = %+v", other)
	}
	page, err := SearchPagesBySource(ctx, db, sourceAID, 1, 1)
	if err != nil {
		t.Fatalf("paginated source pages: %v", err)
	}
	if len(page) != 1 || page[0].PageURL != urlA2 {
		t.Fatalf("offset page = %+v, want %s", page, urlA2)
	}
}
