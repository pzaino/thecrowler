//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	search "github.com/pzaino/thecrowler/v2/pkg/search"
)

type paginationFixtureAssociation struct {
	pageURL  string
	objectID uint64
	indexID  uint64
	link     string
	hash     string
	content  string
	html     string
	details  string
	objType  string
}

func TestPostgresSourceWebObjectPagination(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	createdAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	var sourceIDs []uint64
	var indexIDs []uint64
	var objectIDs []uint64
	cleanup := func() {
		for _, indexID := range indexIDs {
			_, _ = handler.Exec(`DELETE FROM WebObjectsIndex WHERE index_id = $1`, indexID)
			_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE index_id = $1`, indexID)
			_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		}
		for _, objectID := range objectIDs {
			_, _ = handler.Exec(`DELETE FROM WebObjects WHERE object_id = $1`, objectID)
		}
		for _, sourceID := range sourceIDs {
			_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
			_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
		}
	}
	defer cleanup()

	insertSource := func(label string) (uint64, string) {
		sourceUID := fmt.Sprintf("pg-pag-%s-%s", label, suffix)
		var sourceID uint64
		if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
			VALUES ($1, $2, $3, 0) RETURNING source_id`,
			sourceUID, "pg-pagination-"+label+"-"+suffix, "https://pg-pagination-"+label+"-"+suffix+".example/seed").Scan(&sourceID); err != nil {
			t.Fatalf("insert source %s: %v", label, err)
		}
		sourceIDs = append(sourceIDs, sourceID)
		return sourceID, sourceUID
	}
	insertPage := func(sourceID uint64, pageURL string) uint64 {
		var indexID uint64
		if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
			VALUES ($1, $2, $3) RETURNING index_id`,
			pageURL, "page "+pageURL, "summary "+pageURL).Scan(&indexID); err != nil {
			t.Fatalf("insert page %s: %v", pageURL, err)
		}
		indexIDs = append(indexIDs, indexID)
		if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`,
			sourceID, indexID); err != nil {
			t.Fatalf("link page %s to source: %v", pageURL, err)
		}
		return indexID
	}
	type objectSpec struct {
		link    string
		objType string
		content string
		html    string
		details string
	}
	insertObject := func(label string, spec objectSpec) (uint64, string) {
		hash := "pg-pag-hash-" + label + "-" + suffix
		var objectID uint64
		if err := handler.QueryRow(`INSERT INTO WebObjects
			(object_hash, object_link, object_type, object_content, object_html, details, created_at)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb, $7) RETURNING object_id`,
			hash, spec.link, spec.objType, spec.content, spec.html, spec.details, createdAt).Scan(&objectID); err != nil {
			t.Fatalf("insert object %s: %v", label, err)
		}
		objectIDs = append(objectIDs, objectID)
		return objectID, hash
	}
	linkObject := func(indexID, objectID uint64) {
		if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`,
			indexID, objectID); err != nil {
			t.Fatalf("link index %d object %d: %v", indexID, objectID, err)
		}
	}

	sourceAID, sourceAUID := insertSource("a")
	sourceBID, sourceBUID := insertSource("b")

	pageURLsA := []string{
		fmt.Sprintf("https://pg-pagination-a-%s.example/page-0", suffix),
		fmt.Sprintf("https://pg-pagination-a-%s.example/page-1", suffix),
		fmt.Sprintf("https://pg-pagination-a-%s.example/page-2", suffix),
		fmt.Sprintf("https://pg-pagination-a-%s.example/page-3", suffix),
		fmt.Sprintf("https://pg-pagination-a-%s.example/page-4", suffix),
	}
	pageURLB := fmt.Sprintf("https://pg-pagination-b-%s.example/page-0", suffix)
	var pageIndexA []uint64
	for _, pageURL := range pageURLsA {
		pageIndexA = append(pageIndexA, insertPage(sourceAID, pageURL))
	}
	pageIndexB := insertPage(sourceBID, pageURLB)

	// Every fixture object shares the same created_at timestamp to force the
	// deterministic object_id/index_id tie-breakers to decide page order.
	sharedSameSourceID, sharedSameSourceHash := insertObject("shared-aa", objectSpec{
		link: "db", objType: "text/html", content: "shared same-source content",
		html: "<p>shared same-source</p>", details: `{"shared":"same-source"}`,
	})
	sharedAcrossSourcesID, sharedAcrossSourcesHash := insertObject("shared-ab", objectSpec{
		link: "db", objType: "text/html", content: "shared cross-source content",
		html: "<p>shared cross-source</p>", details: `{"shared":"cross-source"}`,
	})
	objectBExclusiveID, objectBExclusiveHash := insertObject("b-exclusive", objectSpec{
		link: "s3://bucket/b-exclusive-" + suffix, objType: "text/html", content: "b exclusive content",
		html: "<p>b exclusive</p>", details: `{"source":"b-exclusive"}`,
	})

	inserted := map[string]paginationFixtureAssociation{}
	register := func(label string, pageURL string, indexID, objectID uint64, link, hash, content, html, details, objType string) {
		inserted[label] = paginationFixtureAssociation{
			pageURL: pageURL, objectID: objectID, indexID: indexID, link: link, hash: hash,
			content: content, html: html, details: details, objType: objType,
		}
	}

	// Page A0: shared same-source object, shared cross-source object, and three
	// page-exclusive objects (multiple objects on one page).
	linkObject(pageIndexA[0], sharedSameSourceID)
	register("a0-shared-aa", pageURLsA[0], pageIndexA[0], sharedSameSourceID, "db", sharedSameSourceHash,
		"shared same-source content", "<p>shared same-source</p>", `{"shared":"same-source"}`, "text/html")
	linkObject(pageIndexA[0], sharedAcrossSourcesID)
	register("a0-shared-ab", pageURLsA[0], pageIndexA[0], sharedAcrossSourcesID, "db", sharedAcrossSourcesHash,
		"shared cross-source content", "<p>shared cross-source</p>", `{"shared":"cross-source"}`, "text/html")
	for i := 0; i < 3; i++ {
		id, hash := insertObject(fmt.Sprintf("a0-obj-%d", i), objectSpec{
			link: "db", objType: "text/html",
			content: fmt.Sprintf("a0 content %d", i),
			html:    fmt.Sprintf("<p>a0 %d</p>", i),
			details: fmt.Sprintf(`{"page":"a0","index":%d}`, i),
		})
		linkObject(pageIndexA[0], id)
		register(fmt.Sprintf("a0-obj-%d", i), pageURLsA[0], pageIndexA[0], id, "db", hash,
			fmt.Sprintf("a0 content %d", i), fmt.Sprintf("<p>a0 %d</p>", i), fmt.Sprintf(`{"page":"a0","index":%d}`, i), "text/html")
	}

	// Page A1 shares the same-source deduplicated object with A0.
	linkObject(pageIndexA[1], sharedSameSourceID)
	register("a1-shared-aa", pageURLsA[1], pageIndexA[1], sharedSameSourceID, "db", sharedSameSourceHash,
		"shared same-source content", "<p>shared same-source</p>", `{"shared":"same-source"}`, "text/html")
	for i := 0; i < 2; i++ {
		id, hash := insertObject(fmt.Sprintf("a1-obj-%d", i), objectSpec{
			link: "s3://bucket/a1-" + fmt.Sprint(i) + "-" + suffix, objType: "application/json",
			content: fmt.Sprintf("a1 content %d", i),
			html:    fmt.Sprintf("<pre>a1 %d</pre>", i),
			details: fmt.Sprintf(`{"page":"a1","index":%d}`, i),
		})
		linkObject(pageIndexA[1], id)
		link := "s3://bucket/a1-" + fmt.Sprint(i) + "-" + suffix
		register(fmt.Sprintf("a1-obj-%d", i), pageURLsA[1], pageIndexA[1], id, link, hash,
			fmt.Sprintf("a1 content %d", i), fmt.Sprintf("<pre>a1 %d</pre>", i), fmt.Sprintf(`{"page":"a1","index":%d}`, i), "application/json")
	}

	// Page A2 and A3 each reference two exclusive objects.
	for pageIndex, pageURL := range []string{pageURLsA[2], pageURLsA[3]} {
		for i := 0; i < 2; i++ {
			label := fmt.Sprintf("a%d-obj-%d", pageIndex+2, i)
			id, hash := insertObject(label, objectSpec{
				link: "db", objType: "text/html",
				content: label + " content",
				html:    "<p>" + label + "</p>",
				details: fmt.Sprintf(`{"page":"a%d","index":%d}`, pageIndex+2, i),
			})
			pagePosition := pageIndex + 2
			linkObject(pageIndexA[pagePosition], id)
			register(label, pageURL, pageIndexA[pagePosition], id, "db", hash, label+" content",
				"<p>"+label+"</p>", fmt.Sprintf(`{"page":"a%d","index":%d}`, pageIndex+2, i), "text/html")
		}
	}

	// Page A4 references three exclusive objects; source A has 15 associations.
	for i := 0; i < 3; i++ {
		label := fmt.Sprintf("a4-obj-%d", i)
		id, hash := insertObject(label, objectSpec{
			link: "db", objType: "text/html",
			content: label + " content",
			html:    "<p>" + label + "</p>",
			details: fmt.Sprintf(`{"page":"a4","index":%d}`, i),
		})
		linkObject(pageIndexA[4], id)
		register(label, pageURLsA[4], pageIndexA[4], id, "db", hash, label+" content",
			"<p>"+label+"</p>", fmt.Sprintf(`{"page":"a4","index":%d}`, i), "text/html")
	}

	// Source B shares the cross-source object and has its own exclusive object.
	linkObject(pageIndexB, sharedAcrossSourcesID)
	linkObject(pageIndexB, objectBExclusiveID)
	bExpected := []paginationFixtureAssociation{
		{pageURL: pageURLB, objectID: sharedAcrossSourcesID, indexID: pageIndexB, link: "db", hash: sharedAcrossSourcesHash,
			content: "shared cross-source content", html: "<p>shared cross-source</p>", details: `{"shared":"cross-source"}`, objType: "text/html"},
		{pageURL: pageURLB, objectID: objectBExclusiveID, indexID: pageIndexB, link: "s3://bucket/b-exclusive-" + suffix,
			hash: objectBExclusiveHash, content: "b exclusive content", html: "<p>b exclusive</p>", details: `{"source":"b-exclusive"}`, objType: "text/html"},
	}

	expectedA := make([]paginationFixtureAssociation, 0, len(inserted))
	for _, association := range inserted {
		expectedA = append(expectedA, association)
	}
	sort.Slice(expectedA, func(i, j int) bool {
		if expectedA[i].objectID != expectedA[j].objectID {
			return expectedA[i].objectID > expectedA[j].objectID
		}
		return expectedA[i].indexID > expectedA[j].indexID
	})
	if len(expectedA) != 15 {
		t.Fatalf("fixture A association count = %d, want 15", len(expectedA))
	}
	sort.Slice(bExpected, func(i, j int) bool {
		if bExpected[i].objectID != bExpected[j].objectID {
			return bExpected[i].objectID > bExpected[j].objectID
		}
		return bExpected[i].indexID > bExpected[j].indexID
	})

	checkAssociation := func(item WebObjectRow, want paginationFixtureAssociation) {
		t.Helper()
		if item.PageURL != want.pageURL || item.ObjectHash != want.hash || item.ObjectLink != want.link ||
			item.ObjectContent != want.content || item.ObjectHTML != want.html || item.ObjectType != want.objType {
			t.Fatalf("association = page %q hash %q link %q type %q content/html mismatch, want %+v",
				item.PageURL, item.ObjectHash, item.ObjectLink, item.ObjectType, want)
		}
		var gotDetails, wantDetails any
		if err := json.Unmarshal(item.Details, &gotDetails); err != nil {
			t.Fatalf("decode returned details: %v", err)
		}
		if err := json.Unmarshal([]byte(want.details), &wantDetails); err != nil {
			t.Fatalf("decode fixture details: %v", err)
		}
		if !reflect.DeepEqual(gotDetails, wantDetails) {
			t.Fatalf("details = %s, want %s", item.Details, want.details)
		}
	}

	// Default page size is 10 and the response is bounded.
	defaultPage, err := performWebObjectSearchBySourceID(ctx, int64(sourceAID), &handler)
	if err != nil {
		t.Fatalf("default page by source ID: %v", err)
	}
	if len(defaultPage.Items) != 10 || defaultPage.Queries.Limit != 10 || defaultPage.Queries.Offset != 0 ||
		!defaultPage.Queries.HasMore || defaultPage.Queries.NextOffset == nil || *defaultPage.Queries.NextOffset != 10 {
		t.Fatalf("default page = items %d queries %+v", len(defaultPage.Items), defaultPage.Queries)
	}
	for i, item := range defaultPage.Items {
		checkAssociation(item, expectedA[i])
	}
	defaultPageUID, err := performWebObjectSearchBySourceUID(ctx, sourceAUID, &handler)
	if err != nil {
		t.Fatalf("default page by source UID: %v", err)
	}
	if !reflect.DeepEqual(defaultPage.Items, defaultPageUID.Items) {
		t.Fatalf("default ID/UID pages differ\nid=%+v\nuid=%+v", defaultPage.Items, defaultPageUID.Items)
	}

	// Walk all 15 associations with limit 5: three exact pages of five, with
	// has_more/next_offset correct on each page and no duplicates or omissions.
	seen := map[string]bool{}
	for pageNumber, offset := range []int{0, 5, 10} {
		for _, selector := range []struct {
			name  string
			query func() (WebObjectResponse, error)
		}{
			{"id", func() (WebObjectResponse, error) {
				return performWebObjectSearchBySourceID(ctx, int64(sourceAID), &handler,
					search.FunctionOptions{Limit: 5, Offset: offset})
			}},
			{"uid", func() (WebObjectResponse, error) {
				return performWebObjectSearchBySourceUID(ctx, sourceAUID, &handler,
					search.FunctionOptions{Limit: 5, Offset: offset})
			}},
		} {
			response, err := selector.query()
			if err != nil {
				t.Fatalf("page %d by %s: %v", pageNumber, selector.name, err)
			}
			if len(response.Items) != 5 || response.Queries.Limit != 5 || response.Queries.Offset != offset {
				t.Fatalf("page %d by %s = items %d queries %+v", pageNumber, selector.name, len(response.Items), response.Queries)
			}
			wantMore := offset < 10
			if response.Queries.HasMore != wantMore {
				t.Fatalf("page %d by %s has_more = %t, want %t", pageNumber, selector.name, response.Queries.HasMore, wantMore)
			}
			if wantMore {
				if response.Queries.NextOffset == nil || *response.Queries.NextOffset != offset+5 {
					t.Fatalf("page %d by %s next_offset = %v, want %d", pageNumber, selector.name, response.Queries.NextOffset, offset+5)
				}
			} else if response.Queries.NextOffset != nil {
				t.Fatalf("last page by %s next_offset = %d, want absent", selector.name, *response.Queries.NextOffset)
			}
			for i, item := range response.Items {
				expected := expectedA[offset+i]
				checkAssociation(item, expected)
				if selector.name == "id" {
					key := fmt.Sprintf("%s|%s|%s", item.PageURL, item.ObjectHash, item.ObjectLink)
					if seen[key] {
						t.Fatalf("association %s duplicated while walking pages", key)
					}
					seen[key] = true
				}
			}
		}
	}
	if len(seen) != len(expectedA) {
		t.Fatalf("walked associations = %d, want %d", len(seen), len(expectedA))
	}

	// Out-of-range offset returns an empty JSON array and no continuation.
	outOfRange, err := performWebObjectSearchBySourceID(ctx, int64(sourceAID), &handler,
		search.FunctionOptions{Limit: 5, Offset: 100})
	if err != nil {
		t.Fatalf("out of range page: %v", err)
	}
	if outOfRange.Items == nil || len(outOfRange.Items) != 0 || outOfRange.Queries.HasMore || outOfRange.Queries.NextOffset != nil {
		t.Fatalf("out of range response = items %#v queries %+v", outOfRange.Items, outOfRange.Queries)
	}
	rawOutOfRange, err := json.Marshal(outOfRange)
	if err != nil {
		t.Fatalf("marshal out of range response: %v", err)
	}
	if !strings.Contains(string(rawOutOfRange), `"items":[]`) {
		t.Fatalf("empty items is not an empty JSON array: %s", rawOutOfRange)
	}

	// Source B sees only its own page associations, including the shared object
	// through its own page URL rather than source A's page.
	for _, query := range []func() (WebObjectResponse, error){
		func() (WebObjectResponse, error) {
			return performWebObjectSearchBySourceID(ctx, int64(sourceBID), &handler,
				search.FunctionOptions{Limit: 10, Offset: 0})
		},
		func() (WebObjectResponse, error) {
			return performWebObjectSearchBySourceUID(ctx, sourceBUID, &handler,
				search.FunctionOptions{Limit: 10, Offset: 0})
		},
	} {
		response, err := query()
		if err != nil {
			t.Fatalf("source B page: %v", err)
		}
		if len(response.Items) != len(bExpected) || response.Queries.HasMore {
			t.Fatalf("source B response = items %d queries %+v", len(response.Items), response.Queries)
		}
		for i, item := range response.Items {
			checkAssociation(item, bExpected[i])
			if item.SourceUID != sourceBUID {
				t.Fatalf("source B row source_uid = %q, want %q", item.SourceUID, sourceBUID)
			}
			if strings.Contains(item.PageURL, "-a-") {
				t.Fatalf("source B returned source A page URL: %+v", item)
			}
		}
	}

	// The association ordering is deterministic across repeated requests even
	// when timestamps collide.
	repeat, err := performWebObjectSearchBySourceID(ctx, int64(sourceAID), &handler,
		search.FunctionOptions{Limit: 5, Offset: 0})
	if err != nil {
		t.Fatalf("repeat page: %v", err)
	}
	if !reflect.DeepEqual(defaultPage.Items[:5], repeat.Items) {
		t.Fatalf("ordering was not deterministic:\nfirst=%+v\nrepeat=%+v", defaultPage.Items[:5], repeat.Items)
	}
}

func TestPostgresSourceWebObjectPaginationLargePayloads(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

	var sourceID uint64
	var indexID uint64
	var objectIDs []uint64
	cleanup := func() {
		_, _ = handler.Exec(`DELETE FROM WebObjectsIndex WHERE index_id = $1`, indexID)
		for _, objectID := range objectIDs {
			_, _ = handler.Exec(`DELETE FROM WebObjects WHERE object_id = $1`, objectID)
		}
		_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
	}
	defer cleanup()

	if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
		VALUES ($1, $2, $3, 0) RETURNING source_id`,
		"pg-pag-large-"+suffix, "pg-pagination-large-"+suffix,
		"https://pg-pagination-large-"+suffix+".example/seed").Scan(&sourceID); err != nil {
		t.Fatalf("insert large source: %v", err)
	}
	pageURL := fmt.Sprintf("https://pg-pagination-large-%s.example/page", suffix)
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
		VALUES ($1, $2, $3) RETURNING index_id`,
		pageURL, "large page", "large payload fixture").Scan(&indexID); err != nil {
		t.Fatalf("insert large page: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`,
		sourceID, indexID); err != nil {
		t.Fatalf("link large page: %v", err)
	}

	htmlPayload := "<!doctype html><html><body>" + strings.Repeat("<div class=\"payload\">synthetic browser DOM payload</div>", 300) + "</body></html>"
	contentPayload := strings.Repeat("synthetic extracted content ", 250)
	const objectCount = 12
	for i := 0; i < objectCount; i++ {
		networkLog := fmt.Sprintf(`{"performance":{"tcp_connection":1.5,"page_load":42.0,"log_entries":[{"message":{"method":"Network.responseReceived","params":{"requestId":"req-%d","type":"Document","response":{"url":"https://example.test/asset/%d","status":200,"statusText":"OK","headers":{"content-type":"text/html","x-payload":"%s"}}}}}]}}`,
			i, i, strings.Repeat("header-value-", 80))
		details := fmt.Sprintf(`{"links":["https://example.test/asset/%d"],"network_log":%s}`, i, networkLog)
		hash := fmt.Sprintf("pg-pag-large-%d-%s", i, suffix)
		var objectID uint64
		if err := handler.QueryRow(`INSERT INTO WebObjects
			(object_hash, object_link, object_type, object_content, object_html, details)
			VALUES ($1, 'db', 'text/html', $2, $3, $4::jsonb) RETURNING object_id`,
			hash, contentPayload, htmlPayload, details).Scan(&objectID); err != nil {
			t.Fatalf("insert large object %d: %v", i, err)
		}
		objectIDs = append(objectIDs, objectID)
		if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`,
			indexID, objectID); err != nil {
			t.Fatalf("link large object %d: %v", i, err)
		}
	}

	page, err := performWebObjectSearchBySourceID(ctx, int64(sourceID), &handler, search.FunctionOptions{Limit: 2, Offset: 0})
	if err != nil {
		t.Fatalf("bounded large page: %v", err)
	}
	if len(page.Items) != 2 || !page.Queries.HasMore || page.Queries.NextOffset == nil || *page.Queries.NextOffset != 2 {
		t.Fatalf("bounded large page = items %d queries %+v", len(page.Items), page.Queries)
	}
	for _, item := range page.Items {
		if item.ObjectHTML != htmlPayload || item.ObjectContent != contentPayload {
			t.Fatalf("large returned payload was truncated: html=%d/%d content=%d/%d",
				len(item.ObjectHTML), len(htmlPayload), len(item.ObjectContent), len(contentPayload))
		}
		if !strings.Contains(string(item.Details), "Network.responseReceived") {
			t.Fatalf("large returned network log was truncated: %s", item.Details)
		}
	}

	full, err := performWebObjectSearchBySourceID(ctx, int64(sourceID), &handler, search.FunctionOptions{Limit: 12, Offset: 0})
	if err != nil {
		t.Fatalf("full large fixture page: %v", err)
	}
	if len(full.Items) != objectCount || full.Queries.HasMore || full.Queries.NextOffset != nil {
		t.Fatalf("full large fixture = items %d queries %+v", len(full.Items), full.Queries)
	}
	boundedJSON, err := json.Marshal(page)
	if err != nil {
		t.Fatalf("marshal bounded page: %v", err)
	}
	fullJSON, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("marshal full fixture: %v", err)
	}
	if len(boundedJSON)*4 >= len(fullJSON) {
		t.Fatalf("bounded response (%d bytes) is not substantially smaller than full fixture (%d bytes)",
			len(boundedJSON), len(fullJSON))
	}

	// The default request remains bounded on this large fixture too.
	defaultPage, err := performWebObjectSearchBySourceID(ctx, int64(sourceID), &handler)
	if err != nil {
		t.Fatalf("default large page: %v", err)
	}
	if len(defaultPage.Items) != 10 || !defaultPage.Queries.HasMore || defaultPage.Queries.NextOffset == nil || *defaultPage.Queries.NextOffset != 10 {
		t.Fatalf("default large page = items %d queries %+v", len(defaultPage.Items), defaultPage.Queries)
	}
}
