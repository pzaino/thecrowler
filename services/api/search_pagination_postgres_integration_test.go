//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	search "github.com/pzaino/thecrowler/v2/pkg/search"
)

func TestPostgresLegacySearchSQLWrappersAndDeterministicPagination(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	marker := "pg-api-pagination-" + suffix
	createdAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	var sourceID, indexID uint64
	var netinfoIDs, httpinfoIDs, objectIDs []uint64
	cleanup := func() {
		_, _ = handler.Exec(`DELETE FROM NetInfoIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM HTTPInfoIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM WebObjectsIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		for _, id := range netinfoIDs {
			_, _ = handler.Exec(`DELETE FROM NetInfo WHERE netinfo_id = $1`, id)
		}
		for _, id := range httpinfoIDs {
			_, _ = handler.Exec(`DELETE FROM HTTPInfo WHERE httpinfo_id = $1`, id)
		}
		for _, id := range objectIDs {
			_, _ = handler.Exec(`DELETE FROM WebObjects WHERE object_id = $1`, id)
		}
		_, _ = handler.Exec(`DELETE FROM Screenshots WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
	}
	defer cleanup()

	if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
		VALUES ($1, $2, $3, 0) RETURNING source_id`,
		"pg-api-"+suffix, "pg-api-pagination-"+suffix, "https://pg-api-pagination-"+suffix+".example/seed").Scan(&sourceID); err != nil {
		t.Fatalf("insert source: %v", err)
	}
	pageURL := "https://pg-api-pagination-" + suffix + ".example/" + marker
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary, created_at)
		VALUES ($1, $2, $3, $4) RETURNING index_id`,
		pageURL, "page "+marker, "summary "+marker, createdAt).Scan(&indexID); err != nil {
		t.Fatalf("insert page: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`, sourceID, indexID); err != nil {
		t.Fatalf("link page: %v", err)
	}

	for i := 0; i < 3; i++ {
		var netinfoID uint64
		details := fmt.Sprintf(`{"url":"https://netinfo.test/%d"}`, i)
		if err := handler.QueryRow(`INSERT INTO NetInfo (created_at, last_updated_at, details_hash, details)
			VALUES ($1, $1, $2, $3::jsonb) RETURNING netinfo_id`,
			createdAt, fmt.Sprintf("pg-api-netinfo-%d-%s", i, suffix), details).Scan(&netinfoID); err != nil {
			t.Fatalf("insert netinfo %d: %v", i, err)
		}
		netinfoIDs = append(netinfoIDs, netinfoID)
		if _, err := handler.Exec(`INSERT INTO NetInfoIndex (index_id, netinfo_id) VALUES ($1, $2)`, indexID, netinfoID); err != nil {
			t.Fatalf("link netinfo %d: %v", i, err)
		}

		var httpinfoID uint64
		httpDetails := fmt.Sprintf(`{"url":"https://httpinfo.test/%d"}`, i)
		if err := handler.QueryRow(`INSERT INTO HTTPInfo (created_at, last_updated_at, details_hash, details)
			VALUES ($1, $1, $2, $3::jsonb) RETURNING httpinfo_id`,
			createdAt, fmt.Sprintf("pg-api-httpinfo-%d-%s", i, suffix), httpDetails).Scan(&httpinfoID); err != nil {
			t.Fatalf("insert httpinfo %d: %v", i, err)
		}
		httpinfoIDs = append(httpinfoIDs, httpinfoID)
		if _, err := handler.Exec(`INSERT INTO HTTPInfoIndex (index_id, httpinfo_id) VALUES ($1, $2)`, indexID, httpinfoID); err != nil {
			t.Fatalf("link httpinfo %d: %v", i, err)
		}

		if _, err := handler.Exec(`INSERT INTO Screenshots
			(index_id, created_at, last_updated_at, type, screenshot_link, height, width, byte_size, format)
			VALUES ($1, $2, $2, 'desktop', $3, 10, 20, 30, 'png')`,
			indexID, createdAt, fmt.Sprintf("https://screenshot.test/%d.png", i)); err != nil {
			t.Fatalf("insert screenshot %d: %v", i, err)
		}
	}
	var scrapedObjectID uint64
	scrapedHash := "pg-api-scraped-" + suffix
	if err := handler.QueryRow(`INSERT INTO WebObjects
		(object_hash, object_link, object_type, object_content, object_html, details, created_at, last_updated_at)
		VALUES ($1, 'db', 'application/json', 'scraped content', '<pre>scraped</pre>', $2::jsonb, $3, $3) RETURNING object_id`,
		scrapedHash, `{"scraped_data":{"probe":"scraped-value"}}`, createdAt).Scan(&scrapedObjectID); err != nil {
		t.Fatalf("insert scraped web object: %v", err)
	}
	objectIDs = append(objectIDs, scrapedObjectID)
	if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`, indexID, scrapedObjectID); err != nil {
		t.Fatalf("link scraped web object: %v", err)
	}

	// NetInfo deterministic ordering by created_at DESC, netinfo_id DESC with tie timestamps.
	netPage, err := performNetInfoSearch(ctx, marker, getQuery, &handler, search.PageOverride{Limit: 2, LimitSet: true})
	if err != nil {
		t.Fatalf("netinfo search: %v", err)
	}
	if len(netPage.Items) != 2 || netPage.Queries.Limit != 2 || netPage.Queries.Offset != 0 ||
		!netPage.Queries.HasMore || netPage.Queries.NextOffset == nil || *netPage.Queries.NextOffset != 2 {
		t.Fatalf("netinfo page = items %d queries %+v", len(netPage.Items), netPage.Queries)
	}
	if netPage.Items[0].Details.URL != "https://netinfo.test/2" || netPage.Items[1].Details.URL != "https://netinfo.test/1" {
		t.Fatalf("netinfo order = %q, %q", netPage.Items[0].Details.URL, netPage.Items[1].Details.URL)
	}
	netLast, err := performNetInfoSearch(ctx, marker, getQuery, &handler, search.PageOverride{Limit: 2, LimitSet: true, Offset: 2, OffsetSet: true})
	if err != nil {
		t.Fatalf("netinfo last page: %v", err)
	}
	if len(netLast.Items) != 1 || netLast.Queries.HasMore || netLast.Queries.NextOffset != nil || netLast.Items[0].Details.URL != "https://netinfo.test/0" {
		t.Fatalf("netinfo last page = items %+v queries %+v", netLast.Items, netLast.Queries)
	}

	httpPage, err := performHTTPInfoSearch(ctx, marker, getQuery, &handler, search.PageOverride{Limit: 2, LimitSet: true})
	if err != nil {
		t.Fatalf("httpinfo search: %v", err)
	}
	if len(httpPage.Items) != 2 || !httpPage.Queries.HasMore ||
		httpPage.Items[0].Details.URL != "https://httpinfo.test/2" || httpPage.Items[1].Details.URL != "https://httpinfo.test/1" {
		t.Fatalf("httpinfo page = items %+v queries %+v", httpPage.Items, httpPage.Queries)
	}

	shotPage, err := performScreenshotSearch(ctx, marker, getQuery, &handler, search.PageOverride{Limit: 2, LimitSet: true})
	if err != nil {
		t.Fatalf("screenshot search: %v", err)
	}
	if len(shotPage.Items) != 2 || !shotPage.HasMore || shotPage.NextOffset == nil || *shotPage.NextOffset != 2 {
		t.Fatalf("screenshot page = %+v", shotPage)
	}
	if shotPage.Items[0].Link != "https://screenshot.test/0.png" || shotPage.Items[1].Link != "https://screenshot.test/1.png" {
		t.Fatalf("screenshot order/items = %+v", shotPage.Items)
	}
	if shotPage.Link != shotPage.Items[0].Link {
		t.Fatalf("screenshot legacy alias = %q, want first item %q", shotPage.Link, shotPage.Items[0].Link)
	}

	general, err := performSearch(ctx, marker, &handler)
	if err != nil {
		t.Fatalf("general search: %v", err)
	}
	if len(general.Items) != 1 || general.Queries.Limit != 10 || general.Queries.Offset != 0 || general.Queries.HasMore {
		t.Fatalf("general search = items %d queries %+v", len(general.Items), general.Queries)
	}

	scraped, err := performScrapedDataSearch(ctx, marker, getQuery, &handler)
	if err != nil {
		t.Fatalf("scraped data search: %v", err)
	}
	if len(scraped.Items) != 1 || scraped.Queries.Limit != 10 {
		t.Fatalf("scraped data search = items %d queries %+v", len(scraped.Items), scraped.Queries)
	}
	encoded, err := json.Marshal(scraped.Items[0].Details)
	if err != nil || !strings.Contains(string(encoded), "scraped-value") {
		t.Fatalf("scraped details = %s err=%v", encoded, err)
	}
}

func TestPostgresSourceUIDAndSourceStatusPaginationQueries(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	name := "pg-pagination-name-" + suffix
	filter := "pg-pagination-status-" + suffix

	var sourceIDs []uint64
	cleanup := func() {
		for _, id := range sourceIDs {
			_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, id)
		}
	}
	defer cleanup()

	for i := 0; i < 3; i++ {
		var sourceID uint64
		url := fmt.Sprintf("https://%s.example/path/%d", filter, i)
		if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
			VALUES ($1, $2, $3, 0) RETURNING source_id`,
			fmt.Sprintf("pg-status-%d-%s", i, suffix), name, url).Scan(&sourceID); err != nil {
			t.Fatalf("insert source %d: %v", i, err)
		}
		sourceIDs = append(sourceIDs, sourceID)
	}

	byName, err := search.FindSourceUIDsByName(ctx, &handler, name, search.FunctionOptions{Limit: 2, Offset: 0})
	if err != nil {
		t.Fatalf("find source UIDs by name: %v", err)
	}
	if len(byName) != 2 || byName[0].SourceUID != fmt.Sprintf("pg-status-0-%s", suffix) || byName[1].SourceUID != fmt.Sprintf("pg-status-1-%s", suffix) {
		t.Fatalf("source UID name order/page = %+v", byName)
	}
	byNameSecond, err := search.FindSourceUIDsByName(ctx, &handler, name, search.FunctionOptions{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("find source UIDs by name second page: %v", err)
	}
	if len(byNameSecond) != 1 || byNameSecond[0].SourceUID != fmt.Sprintf("pg-status-2-%s", suffix) {
		t.Fatalf("source UID name second page = %+v", byNameSecond)
	}
	byURL, err := search.FindSourceUIDsByURL(ctx, &handler, fmt.Sprintf("https://%s.example/path/1", filter), search.FunctionOptions{Limit: 10, Offset: 0})
	if err != nil {
		t.Fatalf("find source UIDs by URL: %v", err)
	}
	if len(byURL) != 1 || byURL[0].SourceUID != fmt.Sprintf("pg-status-1-%s", suffix) {
		t.Fatalf("source UID URL result = %+v", byURL)
	}

	statusPage, err := cdb.ListSourceStatusesByURLFilterPageContext(ctx, &handler, filter, 2, 0)
	if err != nil {
		t.Fatalf("source status filter page: %v", err)
	}
	if len(statusPage.Rows) != 2 || !statusPage.HasMore || statusPage.Rows[0].SourceID != sourceIDs[0] || statusPage.Rows[1].SourceID != sourceIDs[1] {
		t.Fatalf("source status first page = %+v", statusPage)
	}
	statusLast, err := cdb.ListSourceStatusesByURLFilterPageContext(ctx, &handler, filter, 2, 2)
	if err != nil {
		t.Fatalf("source status filter last page: %v", err)
	}
	if len(statusLast.Rows) != 1 || statusLast.HasMore || statusLast.Rows[0].SourceID != sourceIDs[2] {
		t.Fatalf("source status last page = %+v", statusLast)
	}

	urlStatusPage, err := cdb.GetSourceStatusByURLPageContext(ctx, &handler, fmt.Sprintf("https://%s.example/path/1", filter), 10, 0)
	if err != nil {
		t.Fatalf("single URL status page: %v", err)
	}
	if len(urlStatusPage.Rows) != 1 || urlStatusPage.HasMore || urlStatusPage.Rows[0].SourceID != sourceIDs[1] {
		t.Fatalf("single URL status page = %+v", urlStatusPage)
	}
}
