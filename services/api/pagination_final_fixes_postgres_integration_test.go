//go:build integration

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	search "github.com/pzaino/thecrowler/v2/pkg/search"
)

type generalSearchFixtureRow struct {
	SourceUID string
	Title     string
	PageURL   string
	Summary   string
	DocType   string
	Lang      string
	Content   string
}

func scanGeneralSearchRows(t *testing.T, result *search.QueryResult) ([]generalSearchFixtureRow, string) {
	t.Helper()
	sqlText := result.SQL
	defer result.Rows.Close() //nolint:errcheck
	rows := []generalSearchFixtureRow{}
	for result.Rows.Next() {
		var sourceUID, title, pageURL, summary, docType, lang, content sql.NullString
		if err := result.Rows.Scan(&sourceUID, &title, &pageURL, &summary, &docType, &lang, &content); err != nil {
			t.Fatalf("scan general search row: %v", err)
		}
		rows = append(rows, generalSearchFixtureRow{
			SourceUID: sourceUID.String,
			Title:     title.String,
			PageURL:   pageURL.String,
			Summary:   summary.String,
			DocType:   docType.String,
			Lang:      lang.String,
			Content:   content.String,
		})
	}
	if err := result.Rows.Err(); err != nil {
		t.Fatalf("iterate general search rows: %v", err)
	}
	return rows, sqlText
}

func TestPostgresGeneralSearchContentOrderingAndLookAheadBoundary(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	marker := "pgfinalgeneral" + suffix
	pageURL := fmt.Sprintf("https://%s.example/page", marker)
	createdAt := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

	oldReturnContent := config.API.ReturnContent
	config.API.ReturnContent = true
	t.Cleanup(func() { config.API.ReturnContent = oldReturnContent })

	var sourceID, indexID uint64
	var objectIDs []uint64
	cleanup := func() {
		_, _ = handler.Exec(`DELETE FROM WebObjectsIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		for _, objectID := range objectIDs {
			_, _ = handler.Exec(`DELETE FROM WebObjects WHERE object_id = $1`, objectID)
		}
		_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
	}
	defer cleanup()

	if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
		VALUES ($1, $2, $3, 0) RETURNING source_id`,
		"uid-"+marker, "source-"+marker, "https://"+marker+".example/seed").Scan(&sourceID); err != nil {
		t.Fatalf("insert source: %v", err)
	}
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary, detected_type, detected_lang, created_at)
		VALUES ($1, $2, $3, 'text/html', 'en', $4) RETURNING index_id`,
		pageURL, "title "+marker, "summary "+marker, createdAt).Scan(&indexID); err != nil {
		t.Fatalf("insert search page: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`, sourceID, indexID); err != nil {
		t.Fatalf("link source page: %v", err)
	}

	const objectCount = 12
	expectedContent := map[string]bool{}
	for i := 0; i < objectCount; i++ {
		content := fmt.Sprintf("content-%02d", i)
		expectedContent[content] = true
		var objectID uint64
		if err := handler.QueryRow(`INSERT INTO WebObjects
			(object_hash, object_link, object_type, object_content, object_html, details, created_at, last_updated_at)
			VALUES ($1, 'db', 'text/html', $2, $3, $4::jsonb, $5, $5) RETURNING object_id`,
			fmt.Sprintf("hash-%s-%02d", marker, i), content, fmt.Sprintf("<p>%s</p>", content),
			fmt.Sprintf(`{"index":%d}`, i), createdAt).Scan(&objectID); err != nil {
			t.Fatalf("insert web object %d: %v", i, err)
		}
		objectIDs = append(objectIDs, objectID)
		if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`, indexID, objectID); err != nil {
			t.Fatalf("link web object %d: %v", i, err)
		}
	}

	query := func(limit, offset int) ([]generalSearchFixtureRow, string) {
		result, err := searchEngine(&handler).SearchContext(ctx, marker,
			search.PageOverride{Limit: limit, LimitSet: true, Offset: offset, OffsetSet: offset > 0})
		if err != nil {
			t.Fatalf("SearchContext(limit=%d offset=%d): %v", limit, offset, err)
		}
		return scanGeneralSearchRows(t, result)
	}

	// Ordinary Go callers are bounded to the requested limit and do not receive
	// the internal look-ahead row.
	ordinaryTen, _ := query(10, 0)
	if len(ordinaryTen) != 10 {
		t.Fatalf("ordinary limit 10 returned %d rows, want 10", len(ordinaryTen))
	}
	ordinaryOne, _ := query(1, 0)
	if len(ordinaryOne) != 1 {
		t.Fatalf("ordinary limit 1 returned %d rows, want 1", len(ordinaryOne))
	}

	larger, sqlText := query(100, 0)
	for _, fragment := range []string{
		"MIN(wo.object_id) AS order_object_id",
		"ORDER BY created_at DESC, index_id DESC, source_uid ASC, page_url ASC, order_object_id DESC",
	} {
		if !strings.Contains(sqlText, fragment) {
			t.Fatalf("general content query missing deterministic tie-breaker %q: %s", fragment, sqlText)
		}
	}
	if len(larger) != objectCount {
		t.Fatalf("larger content page returned %d rows, want %d", len(larger), objectCount)
	}
	seen := map[string]int{}
	for i, row := range larger {
		seen[row.Content]++
		if !expectedContent[row.Content] {
			t.Fatalf("unexpected content row %q", row.Content)
		}
		if want := fmt.Sprintf("content-%02d", objectCount-1-i); row.Content != want {
			t.Fatalf("content order[%d] = %q, want %q", i, row.Content, want)
		}
	}
	if len(seen) != objectCount {
		t.Fatalf("distinct content rows = %d, want %d", len(seen), objectCount)
	}
	for content, count := range seen {
		if count != 1 {
			t.Fatalf("content %q returned %d times, want once", content, count)
		}
	}

	// Page size 1 must return each expected result once in exactly the same
	// order as the larger single-page request.
	walked := make([]generalSearchFixtureRow, 0, objectCount)
	for offset := 0; offset < objectCount; offset++ {
		page, _ := query(1, offset)
		if len(page) != 1 {
			t.Fatalf("limit=1 offset=%d returned %d rows, want 1", offset, len(page))
		}
		if !reflect.DeepEqual(page[0], larger[offset]) {
			t.Fatalf("limit=1 offset=%d row = %+v, want %+v", offset, page[0], larger[offset])
		}
		walked = append(walked, page[0])
	}
	if !reflect.DeepEqual(walked, larger) {
		t.Fatalf("page traversal differs from larger page:\nwalked=%+v\nlarger=%+v", walked, larger)
	}
	repeat, _ := query(1, 0)
	if !reflect.DeepEqual(repeat, ordinaryOne) {
		t.Fatalf("repeated request changed ordering: %+v vs %+v", repeat, ordinaryOne)
	}

	// API execution requests the internal look-ahead row and still returns only
	// the selected items with accurate continuation metadata.
	apiFirst, err := performSearch(ctx, marker, &handler,
		search.PageOverride{Limit: 10, LimitSet: true})
	if err != nil {
		t.Fatalf("API general first page: %v", err)
	}
	if len(apiFirst.Items) != 10 || !apiFirst.Queries.HasMore || apiFirst.Queries.Limit != 10 ||
		apiFirst.Queries.Offset != 0 || apiFirst.Queries.NextOffset == nil || *apiFirst.Queries.NextOffset != 10 {
		t.Fatalf("API general first page = items %d queries %+v", len(apiFirst.Items), apiFirst.Queries)
	}
	for i, item := range apiFirst.Items {
		if item.Snippet != larger[i].Content {
			t.Fatalf("API general item[%d] content = %q, want %q", i, item.Snippet, larger[i].Content)
		}
	}

	apiExactTen, err := performSearch(ctx, marker, &handler,
		search.PageOverride{Limit: 10, LimitSet: true, Offset: 2, OffsetSet: true})
	if err != nil {
		t.Fatalf("API general exact ten page: %v", err)
	}
	if len(apiExactTen.Items) != 10 || apiExactTen.Queries.HasMore || apiExactTen.Queries.NextOffset != nil ||
		apiExactTen.Queries.Limit != 10 || apiExactTen.Queries.Offset != 2 {
		t.Fatalf("API general exact ten = items %d queries %+v", len(apiExactTen.Items), apiExactTen.Queries)
	}

	apiBeyond, err := performSearch(ctx, marker, &handler,
		search.PageOverride{Limit: 10, LimitSet: true, Offset: objectCount, OffsetSet: true})
	if err != nil {
		t.Fatalf("API general beyond final page: %v", err)
	}
	if apiBeyond.Items == nil || len(apiBeyond.Items) != 0 || apiBeyond.Queries.HasMore || apiBeyond.Queries.NextOffset != nil {
		t.Fatalf("API general beyond final = items %#v queries %+v", apiBeyond.Items, apiBeyond.Queries)
	}

	apiLarge, err := performSearch(ctx, marker, &handler,
		search.PageOverride{Limit: 1000, LimitSet: true})
	if err != nil {
		t.Fatalf("API general explicit 1000 limit: %v", err)
	}
	if len(apiLarge.Items) != objectCount || apiLarge.Queries.Limit != 1000 || apiLarge.Queries.HasMore || apiLarge.Queries.NextOffset != nil {
		t.Fatalf("API general explicit 1000 = items %d queries %+v", len(apiLarge.Items), apiLarge.Queries)
	}

	// Disabling content retrieval collapses the shared-page WebObjects to a
	// single result row without introducing duplicate rows.
	config.API.ReturnContent = false
	noContent, noContentSQL := query(100, 0)
	if !strings.Contains(noContentSQL, "'' AS content") {
		t.Fatalf("content-disabled query did not select suppressed content: %s", noContentSQL)
	}
	if len(noContent) != 1 {
		t.Fatalf("content-disabled query returned %d rows, want 1:", len(noContent))
	}
	apiNoContent, err := performSearch(ctx, marker, &handler,
		search.PageOverride{Limit: 10, LimitSet: true})
	if err != nil {
		t.Fatalf("API general content-disabled search: %v", err)
	}
	if len(apiNoContent.Items) != 1 || apiNoContent.Queries.HasMore {
		t.Fatalf("API content-disabled result = items %d queries %+v", len(apiNoContent.Items), apiNoContent.Queries)
	}
}

type correlatedSiteFixtureRow struct {
	SourceID  uint64
	SourceUID string
	URL       string
	CreatedAt sql.NullString
	Whois     string
	SSL       string
}

func normalizeJSONValue(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return string(raw)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return string(raw)
	}
	return string(encoded)
}

func scanCorrelatedSiteRows(t *testing.T, result *search.QueryResult) ([]correlatedSiteFixtureRow, string) {
	t.Helper()
	sqlText := result.SQL
	defer result.Rows.Close() //nolint:errcheck
	rows := []correlatedSiteFixtureRow{}
	for result.Rows.Next() {
		var row correlatedSiteFixtureRow
		var whois, ssl []byte
		if err := result.Rows.Scan(&row.SourceID, &row.SourceUID, &row.URL, &row.CreatedAt, &whois, &ssl); err != nil {
			t.Fatalf("scan correlated sites row: %v", err)
		}
		row.Whois = normalizeJSONValue(whois)
		row.SSL = normalizeJSONValue(ssl)
		rows = append(rows, row)
	}
	if err := result.Rows.Err(); err != nil {
		t.Fatalf("iterate correlated sites rows: %v", err)
	}
	return rows, sqlText
}

func TestPostgresCorrelatedSitesDeterministicPaginationAndDeduplication(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	createdAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	var sourceIDs, indexIDs, netinfoIDs, httpinfoIDs []uint64
	cleanup := func() {
		for _, indexID := range indexIDs {
			_, _ = handler.Exec(`DELETE FROM NetInfoIndex WHERE index_id = $1`, indexID)
			_, _ = handler.Exec(`DELETE FROM HTTPInfoIndex WHERE index_id = $1`, indexID)
		}
		for _, sourceID := range sourceIDs {
			_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		}
		for _, indexID := range indexIDs {
			_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		}
		for _, sourceID := range sourceIDs {
			_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
		}
		for _, id := range netinfoIDs {
			_, _ = handler.Exec(`DELETE FROM NetInfo WHERE netinfo_id = $1`, id)
		}
		for _, id := range httpinfoIDs {
			_, _ = handler.Exec(`DELETE FROM HTTPInfo WHERE httpinfo_id = $1`, id)
		}
	}
	defer cleanup()

	insertSource := func(label string) (uint64, string, uint64, string) {
		marker := "pgcorr-" + label + "-" + suffix
		var sourceID uint64
		seedURL := "https://" + marker + ".example/seed"
		if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
			VALUES ($1, $2, $3, 0) RETURNING source_id`,
			"uid-"+marker, "name-"+marker, seedURL).Scan(&sourceID); err != nil {
			t.Fatalf("insert source %s: %v", label, err)
		}
		sourceIDs = append(sourceIDs, sourceID)
		var indexID uint64
		pageURL := "https://" + marker + ".example/page"
		if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
			VALUES ($1, $2, $3) RETURNING index_id`,
			pageURL, "title "+marker, "summary "+marker).Scan(&indexID); err != nil {
			t.Fatalf("insert page %s: %v", label, err)
		}
		indexIDs = append(indexIDs, indexID)
		if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`, sourceID, indexID); err != nil {
			t.Fatalf("link page %s: %v", label, err)
		}
		return sourceID, marker, indexID, seedURL
	}

	insertNetInfo := func(label, marker, whois string, created time.Time) uint64 {
		var id uint64
		details := fmt.Sprintf(`{"domain":%q,"url":"https://netinfo-%s.example/","whois":%s}`,
			marker, label, whois)
		if err := handler.QueryRow(`INSERT INTO NetInfo (created_at, last_updated_at, details_hash, details)
			VALUES ($1, $1, $2, $3::jsonb) RETURNING netinfo_id`,
			created, "ni-"+label+"-"+suffix, details).Scan(&id); err != nil {
			t.Fatalf("insert netinfo %s: %v", label, err)
		}
		netinfoIDs = append(netinfoIDs, id)
		return id
	}
	insertNetInfoWithoutWhois := func(label, marker string, created time.Time) uint64 {
		var id uint64
		details := fmt.Sprintf(`{"domain":%q,"url":"https://netinfo-%s.example/"}`, marker, label)
		if err := handler.QueryRow(`INSERT INTO NetInfo (created_at, last_updated_at, details_hash, details)
			VALUES ($1, $1, $2, $3::jsonb) RETURNING netinfo_id`,
			created, "ni-"+label+"-"+suffix, details).Scan(&id); err != nil {
			t.Fatalf("insert netinfo without whois %s: %v", label, err)
		}
		netinfoIDs = append(netinfoIDs, id)
		return id
	}
	insertHTTPInfo := func(label, marker, ssl string) uint64 {
		var id uint64
		details := fmt.Sprintf(`{"domain":%q,"url":"https://httpinfo-%s.example/","ssl_info":%s}`,
			marker, label, ssl)
		if err := handler.QueryRow(`INSERT INTO HTTPInfo (created_at, last_updated_at, details_hash, details)
			VALUES ($1, $1, $2, $3::jsonb) RETURNING httpinfo_id`,
			createdAt, "hi-"+label+"-"+suffix, details).Scan(&id); err != nil {
			t.Fatalf("insert httpinfo %s: %v", label, err)
		}
		httpinfoIDs = append(httpinfoIDs, id)
		return id
	}
	linkNetInfo := func(indexID, netinfoID uint64) {
		if _, err := handler.Exec(`INSERT INTO NetInfoIndex (index_id, netinfo_id) VALUES ($1, $2)`, indexID, netinfoID); err != nil {
			t.Fatalf("link netinfo: %v", err)
		}
	}
	linkHTTPInfo := func(indexID, httpinfoID uint64) {
		if _, err := handler.Exec(`INSERT INTO HTTPInfoIndex (index_id, httpinfo_id) VALUES ($1, $2)`, indexID, httpinfoID); err != nil {
			t.Fatalf("link httpinfo: %v", err)
		}
	}

	// Scenario A: one NetInfo and multiple distinct SSL records.
	sourceA, markerA, pageA, urlA := insertSource("ssl")
	netA := insertNetInfo("ssl-net", markerA, `[{"registrar":"whois-a"}]`, createdAt)
	linkNetInfo(pageA, netA)
	sslIDsA := []uint64{
		insertHTTPInfo("ssl-1", markerA, `{"issuer":"ssl-a1"}`),
		insertHTTPInfo("ssl-2", markerA, `{"issuer":"ssl-a2"}`),
		insertHTTPInfo("ssl-3", markerA, `{"issuer":"ssl-a3"}`),
	}
	for _, id := range sslIDsA {
		linkHTTPInfo(pageA, id)
	}

	// Scenario B: multiple WHOIS records sharing the same timestamp, no HTTPInfo.
	sourceB, markerB, pageB, urlB := insertSource("whois")
	netIDsB := []uint64{
		insertNetInfo("whois-1", markerB, `[{"registrar":"whois-b1"}]`, createdAt),
		insertNetInfo("whois-2", markerB, `[{"registrar":"whois-b2"}]`, createdAt),
		insertNetInfo("whois-3", markerB, `[{"registrar":"whois-b3"}]`, createdAt),
	}
	for _, id := range netIDsB {
		linkNetInfo(pageB, id)
	}

	// Scenario C: distinct WHOIS and SSL combinations (2 x 2).
	sourceC, markerC, pageC, urlC := insertSource("combo")
	netC1 := insertNetInfo("combo-net-1", markerC, `[{"registrar":"whois-c1"}]`, createdAt)
	netC2 := insertNetInfo("combo-net-2", markerC, `[{"registrar":"whois-c2"}]`, createdAt)
	linkNetInfo(pageC, netC1)
	linkNetInfo(pageC, netC2)
	sslC1 := insertHTTPInfo("combo-ssl-1", markerC, `{"issuer":"ssl-c1"}`)
	sslC2 := insertHTTPInfo("combo-ssl-2", markerC, `{"issuer":"ssl-c2"}`)
	linkHTTPInfo(pageC, sslC1)
	linkHTTPInfo(pageC, sslC2)

	// Scenario D: duplicate projected combinations from linking the same
	// records to multiple pages of one source must still deduplicate to one row.
	sourceD, markerD, pageD1, urlD := insertSource("dedup")
	pageD2 := insertPageForSource(t, handler, sourceD, "https://"+markerD+".example/page-2", &indexIDs)
	netD := insertNetInfo("dedup-net", markerD, `[{"registrar":"whois-d"}]`, createdAt)
	sslD := insertHTTPInfo("dedup-ssl", markerD, `{"issuer":"ssl-d"}`)
	linkNetInfo(pageD1, netD)
	linkNetInfo(pageD2, netD)
	linkHTTPInfo(pageD1, sslD)
	linkHTTPInfo(pageD2, sslD)

	// Scenario E1: nullable WHOIS with a real NetInfo row and SSL present.
	_, markerE1, pageE1, _ := insertSource("nullable-whois")
	netE1Null := insertNetInfoWithoutWhois("null-whois", markerE1, createdAt)
	netE1Some := insertNetInfo("some-whois", markerE1, `[{"registrar":"whois-e1"}]`, createdAt)
	linkNetInfo(pageE1, netE1Null)
	linkNetInfo(pageE1, netE1Some)
	sslE1 := insertHTTPInfo("nullable-ssl", markerE1, `{"issuer":"ssl-e1"}`)
	linkHTTPInfo(pageE1, sslE1)

	// Scenario E2: HTTPInfo-only source => nullable created_at/WHOIS/NetInfo ID.
	_, markerE2, pageE2, urlE2 := insertSource("nullable-http")
	sslE2 := insertHTTPInfo("http-only-ssl", markerE2, `{"issuer":"ssl-e2"}`)
	linkHTTPInfo(pageE2, sslE2)

	query := func(marker string, limit, offset int) ([]correlatedSiteFixtureRow, string) {
		result, err := searchEngine(&handler).SearchCorrelatedSitesContext(ctx, marker,
			search.PageOverride{Limit: limit, LimitSet: true, Offset: offset, OffsetSet: offset > 0})
		if err != nil {
			t.Fatalf("SearchCorrelatedSitesContext(%s limit=%d offset=%d): %v", marker, limit, offset, err)
		}
		return scanCorrelatedSiteRows(t, result)
	}

	assertScenario := func(name, marker string, wantCount int, extra func(t *testing.T, rows []correlatedSiteFixtureRow)) {
		t.Run(name, func(t *testing.T) {
			larger, sqlText := query(marker, 100, 0)
			for _, fragment := range []string{
				"GROUP BY",
				"MIN(netinfo_id) AS order_netinfo_id",
				"MIN(httpinfo_id) AS order_httpinfo_id",
				"ORDER BY created_at DESC, source_id DESC, url ASC, order_netinfo_id DESC NULLS LAST, order_httpinfo_id DESC NULLS LAST",
			} {
				if !strings.Contains(sqlText, fragment) {
					t.Fatalf("correlated sites SQL missing tie-breaker %q: %s", fragment, sqlText)
				}
			}
			if len(larger) != wantCount {
				t.Fatalf("larger page returned %d rows, want %d: %+v", len(larger), wantCount, larger)
			}
			if extra != nil {
				extra(t, larger)
			}
			walked := make([]correlatedSiteFixtureRow, 0, wantCount)
			for offset := 0; offset < wantCount; offset++ {
				page, _ := query(marker, 1, offset)
				if len(page) != 1 {
					t.Fatalf("limit=1 offset=%d returned %d rows, want 1", offset, len(page))
				}
				if !reflect.DeepEqual(page[0], larger[offset]) {
					t.Fatalf("limit=1 offset=%d row = %+v, want %+v", offset, page[0], larger[offset])
				}
				walked = append(walked, page[0])
			}
			if !reflect.DeepEqual(walked, larger) {
				t.Fatalf("limit=1 traversal differs from larger page:\nwalked=%+v\nlarger=%+v", walked, larger)
			}
			// Larger page with a non-zero offset plus repeated requests.
			if wantCount > 1 {
				offsetPage, _ := query(marker, wantCount-1, 1)
				if !reflect.DeepEqual(offsetPage, larger[1:]) {
					t.Fatalf("offset page differs from larger suffix:\npage=%+v\nwant=%+v", offsetPage, larger[1:])
				}
			}
			repeat, _ := query(marker, 1, 0)
			if len(repeat) != 1 || !reflect.DeepEqual(repeat[0], larger[0]) {
				t.Fatalf("repeated request changed ordering: %+v vs %+v", repeat, larger[:1])
			}
			empty, _ := query(marker, 2, wantCount)
			if len(empty) != 0 {
				t.Fatalf("offset beyond final returned %d rows, want 0", len(empty))
			}
		})
	}

	assertScenario("one NetInfo multiple distinct SSL", markerA, len(sslIDsA), func(t *testing.T, rows []correlatedSiteFixtureRow) {
		got := map[string]int{}
		for _, row := range rows {
			if row.SourceID != sourceA || row.SourceUID != "uid-"+markerA || row.URL != urlA {
				t.Fatalf("unexpected source fields: %+v", row)
			}
			if !row.CreatedAt.Valid || row.Whois != `[{"registrar":"whois-a"}]` {
				t.Fatalf("unexpected WHOIS/timestamp row: %+v", row)
			}
			got[row.SSL]++
		}
		for _, expected := range []string{`{"issuer":"ssl-a1"}`, `{"issuer":"ssl-a2"}`, `{"issuer":"ssl-a3"}`} {
			if got[expected] != 1 {
				t.Fatalf("expected SSL %s once, got %d in %+v", expected, got[expected], rows)
			}
		}
		if len(got) != 3 {
			t.Fatalf("distinct SSL rows = %d, want 3", len(got))
		}
	})

	assertScenario("multiple WHOIS same timestamp", markerB, len(netIDsB), func(t *testing.T, rows []correlatedSiteFixtureRow) {
		got := map[string]int{}
		for _, row := range rows {
			if row.SourceID != sourceB || row.SourceUID != "uid-"+markerB || row.URL != urlB {
				t.Fatalf("unexpected source fields: %+v", row)
			}
			if !row.CreatedAt.Valid || row.SSL != "" {
				t.Fatalf("unexpected SSL/timestamp row: %+v", row)
			}
			got[row.Whois]++
		}
		for _, expected := range []string{`[{"registrar":"whois-b1"}]`, `[{"registrar":"whois-b2"}]`, `[{"registrar":"whois-b3"}]`} {
			if got[expected] != 1 {
				t.Fatalf("expected WHOIS %s once, got %d in %+v", expected, got[expected], rows)
			}
		}
	})

	assertScenario("distinct WHOIS and SSL combinations", markerC, 4, func(t *testing.T, rows []correlatedSiteFixtureRow) {
		got := map[string]int{}
		for _, row := range rows {
			if row.SourceID != sourceC || row.SourceUID != "uid-"+markerC || row.URL != urlC {
				t.Fatalf("unexpected source fields: %+v", row)
			}
			if !row.CreatedAt.Valid {
				t.Fatalf("expected NetInfo timestamp: %+v", row)
			}
			got[row.Whois+"|"+row.SSL]++
		}
		for _, whois := range []string{`[{"registrar":"whois-c1"}]`, `[{"registrar":"whois-c2"}]`} {
			for _, ssl := range []string{`{"issuer":"ssl-c1"}`, `{"issuer":"ssl-c2"}`} {
				if got[whois+"|"+ssl] != 1 {
					t.Fatalf("expected combination %s|%s once, got %d in %+v", whois, ssl, got[whois+"|"+ssl], rows)
				}
			}
		}
		if len(got) != 4 {
			t.Fatalf("distinct combinations = %d, want 4", len(got))
		}
	})

	assertScenario("duplicate projected combinations", markerD, 1, func(t *testing.T, rows []correlatedSiteFixtureRow) {
		row := rows[0]
		if row.SourceID != sourceD || row.SourceUID != "uid-"+markerD || row.URL != urlD ||
			row.Whois != `[{"registrar":"whois-d"}]` || row.SSL != `{"issuer":"ssl-d"}` {
			t.Fatalf("unexpected deduplicated correlated row: %+v", row)
		}
	})

	assertScenario("nullable WHOIS association", markerE1, 2, func(t *testing.T, rows []correlatedSiteFixtureRow) {
		whoisCount := 0
		for _, row := range rows {
			if !row.CreatedAt.Valid || row.SSL != `{"issuer":"ssl-e1"}` {
				t.Fatalf("unexpected nullable association row: %+v", row)
			}
			if row.Whois == "" {
				whoisCount++
			} else if row.Whois != `[{"registrar":"whois-e1"}]` {
				t.Fatalf("unexpected WHOIS value: %+v", row)
			}
		}
		if whoisCount != 1 {
			t.Fatalf("nullable WHOIS rows = %d, want 1: %+v", whoisCount, rows)
		}
	})

	assertScenario("HTTP only nullable associations", markerE2, 1, func(t *testing.T, rows []correlatedSiteFixtureRow) {
		row := rows[0]
		if row.SourceUID != "uid-"+markerE2 || row.URL != urlE2 || row.CreatedAt.Valid || row.Whois != "" ||
			row.SSL != `{"issuer":"ssl-e2"}` {
			t.Fatalf("unexpected HTTP-only correlated row: %+v", row)
		}
	})

	// API continuation look-ahead still returns one page row and accurate metadata.
	apiPage, err := performCorrelatedSitesSearch(ctx, markerA, getQuery, &handler,
		search.PageOverride{Limit: 1, LimitSet: true})
	if err != nil {
		t.Fatalf("API correlated sites first page: %v", err)
	}
	if len(apiPage.Items) != 1 || !apiPage.Queries.HasMore || apiPage.Queries.NextOffset == nil || *apiPage.Queries.NextOffset != 1 {
		t.Fatalf("API correlated sites page = items %d queries %+v", len(apiPage.Items), apiPage.Queries)
	}
}

func insertPageForSource(t *testing.T, handler cdb.Handler, sourceID uint64, pageURL string, indexIDs *[]uint64) uint64 {
	t.Helper()
	var indexID uint64
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
		VALUES ($1, $2, $3) RETURNING index_id`, pageURL, "title "+pageURL, "summary "+pageURL).Scan(&indexID); err != nil {
		t.Fatalf("insert secondary page: %v", err)
	}
	*indexIDs = append(*indexIDs, indexID)
	if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`, sourceID, indexID); err != nil {
		t.Fatalf("link secondary page: %v", err)
	}
	return indexID
}

func TestPostgresTypedSearchFunctionZeroLimitRemainsUnbounded(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	term := "pgzerolimit" + suffix
	var indexIDs []uint64
	cleanup := func() {
		for _, id := range indexIDs {
			_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, id)
		}
	}
	defer cleanup()
	for i := 0; i < 12; i++ {
		var id uint64
		pageURL := fmt.Sprintf("https://%s-%02d.example/page", term, i)
		if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
			VALUES ($1, $2, $3) RETURNING index_id`,
			pageURL, term+" title", term+" summary pagination").Scan(&id); err != nil {
			t.Fatalf("insert typed search fixture page %d: %v", i, err)
		}
		indexIDs = append(indexIDs, id)
	}
	rows, err := cdb.SearchPages(ctx, &handler, term, "english", cdb.SearchFunctionOptions{})
	if err != nil {
		t.Fatalf("SearchPages with zero limit: %v", err)
	}
	if len(rows) != 12 {
		t.Fatalf("SearchPages zero-limit result = %d rows, want all 12 matching rows", len(rows))
	}
}
