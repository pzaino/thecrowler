//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"
)

type webObjectAssociation struct {
	sourceUID string
	pageURL   string
	link      string
	hash      string
	content   string
	html      string
	details   string
	objType   string
	createdAt string
	updatedAt string
}

func jsonValuesEqual(t *testing.T, left, right string) bool {
	t.Helper()
	var leftValue, rightValue any
	if err := json.Unmarshal([]byte(left), &leftValue); err != nil {
		t.Fatalf("decode JSON %q: %v", left, err)
	}
	if err := json.Unmarshal([]byte(right), &rightValue); err != nil {
		t.Fatalf("decode JSON %q: %v", right, err)
	}
	return reflect.DeepEqual(leftValue, rightValue)
}

func associationsByKey(t *testing.T, response WebObjectResponse) map[string]webObjectAssociation {
	t.Helper()
	out := make(map[string]webObjectAssociation, len(response.Items))
	for _, item := range response.Items {
		key := item.PageURL + "\x00" + item.ObjectHash + "\x00" + item.ObjectLink
		if _, exists := out[key]; exists {
			t.Fatalf("duplicate association returned: page_url=%q hash=%q link=%q", item.PageURL, item.ObjectHash, item.ObjectLink)
		}
		out[key] = webObjectAssociation{
			sourceUID: item.SourceUID,
			pageURL:   item.PageURL,
			link:      item.ObjectLink,
			hash:      item.ObjectHash,
			content:   item.ObjectContent,
			html:      item.ObjectHTML,
			details:   string(item.Details),
			objType:   item.ObjectType,
			createdAt: item.CreatedAt,
			updatedAt: item.LastUpdatedAt,
		}
	}
	return out
}

func TestPostgresWebObjectsBySourceExposePageURLAssociations(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	ctx := context.Background()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())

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

	insertSource := func(label, seedURL string) (uint64, string) {
		sourceUID := fmt.Sprintf("pg-webobj-%s-%s", label, suffix)
		var sourceID uint64
		if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
			VALUES ($1, $2, $3, 0) RETURNING source_id`,
			sourceUID, "pg-webobj-"+label+"-"+suffix, seedURL).Scan(&sourceID); err != nil {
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
	type objectFixture struct {
		hash    string
		link    string
		objType string
		content string
		html    string
		details string
	}
	insertObject := func(f objectFixture) uint64 {
		var objectID uint64
		if err := handler.QueryRow(`INSERT INTO WebObjects
			(object_hash, object_link, object_type, object_content, object_html, details)
			VALUES ($1, $2, $3, $4, $5, $6::jsonb) RETURNING object_id`,
			f.hash, f.link, f.objType, f.content, f.html, f.details).Scan(&objectID); err != nil {
			t.Fatalf("insert object %s: %v", f.hash, err)
		}
		objectIDs = append(objectIDs, objectID)
		return objectID
	}
	linkObject := func(indexID, objectID uint64) {
		if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`,
			indexID, objectID); err != nil {
			t.Fatalf("link index %d object %d: %v", indexID, objectID, err)
		}
	}

	sourceAID, sourceAUID := insertSource("a", fmt.Sprintf("https://pg-webobj-seed-a-%s.example/", suffix))
	sourceBID, sourceBUID := insertSource("b", fmt.Sprintf("https://pg-webobj-seed-b-%s.example/", suffix))
	sourceCID, sourceCUID := insertSource("c", fmt.Sprintf("https://pg-webobj-seed-c-%s.example/", suffix))

	pageA1URL := fmt.Sprintf("https://pg-webobj-a-%s.example/about", suffix)
	pageA2URL := fmt.Sprintf("https://pg-webobj-a-%s.example/contact", suffix)
	pageB1URL := fmt.Sprintf("https://pg-webobj-b-%s.example/other", suffix)
	pageC1URL := fmt.Sprintf("https://pg-webobj-c-%s.example/only", suffix)
	pageA1 := insertPage(sourceAID, pageA1URL)
	pageA2 := insertPage(sourceAID, pageA2URL)
	pageB1 := insertPage(sourceBID, pageB1URL)
	pageC1 := insertPage(sourceCID, pageC1URL)

	shared := objectFixture{
		hash: "pg-webobj-shared-" + suffix, link: "db", objType: "text/html",
		content: "shared content", html: "<p>shared</p>", details: `{"shared":true}`,
	}
	objShared := insertObject(shared)
	objA1 := insertObject(objectFixture{
		hash: "pg-webobj-a1-" + suffix, link: "s3://bucket/a1-" + suffix, objType: "application/json",
		content: `{"page":"a1"}`, html: "<pre>a1</pre>", details: `{"page":"a1"}`,
	})
	objA2 := insertObject(objectFixture{
		hash: "pg-webobj-a2-" + suffix, link: "db", objType: "text/html",
		content: "a2 content", html: "<p>a2</p>", details: `{"page":"a2"}`,
	})
	objB := insertObject(objectFixture{
		hash: "pg-webobj-b1-" + suffix, link: "https://objects.example/b/" + suffix, objType: "text/html",
		content: "b content", html: "<p>b</p>", details: `{"page":"b1"}`,
	})
	objC := insertObject(objectFixture{
		hash: "pg-webobj-c1-" + suffix, link: "db", objType: "text/plain",
		content: "c content", html: "<p>c</p>", details: `{"page":"c1"}`,
	})

	// Page A1 references the shared deduplicated object and a second object.
	linkObject(pageA1, objShared)
	linkObject(pageA1, objA1)
	// Page A2 shares the same object as A1 and has its own second object.
	linkObject(pageA2, objShared)
	linkObject(pageA2, objA2)
	// Source B shares the deduplicated object with A but also has an exclusive object.
	linkObject(pageB1, objShared)
	linkObject(pageB1, objB)
	// Source C has exactly one indexed page with one object.
	linkObject(pageC1, objC)

	assertSource := func(label string, sourceID uint64, sourceUID, otherSourceUID string, want map[string]webObjectAssociation) WebObjectResponse {
		t.Helper()
		byID, err := performWebObjectSearchBySourceID(ctx, int64(sourceID), &handler)
		if err != nil {
			t.Fatalf("source %s by ID: %v", label, err)
		}
		byUID, err := performWebObjectSearchBySourceUID(ctx, sourceUID, &handler)
		if err != nil {
			t.Fatalf("source %s by UID: %v", label, err)
		}
		idMap := associationsByKey(t, byID)
		uidMap := associationsByKey(t, byUID)
		if len(idMap) != len(want) {
			t.Fatalf("source %s by ID returned %d associations, want %d: %#v", label, len(idMap), len(want), byID.Items)
		}
		if len(uidMap) != len(want) {
			t.Fatalf("source %s by UID returned %d associations, want %d: %#v", label, len(uidMap), len(want), byUID.Items)
		}
		for key, wantAssociation := range want {
			idAssociation, ok := idMap[key]
			if !ok {
				t.Fatalf("source %s by ID missing association %q: %#v", label, key, byID.Items)
			}
			uidAssociation, ok := uidMap[key]
			if !ok {
				t.Fatalf("source %s by UID missing association %q: %#v", label, key, byUID.Items)
			}
			if idAssociation.sourceUID != uidAssociation.sourceUID ||
				idAssociation.pageURL != uidAssociation.pageURL ||
				idAssociation.link != uidAssociation.link ||
				idAssociation.hash != uidAssociation.hash ||
				idAssociation.content != uidAssociation.content ||
				idAssociation.html != uidAssociation.html ||
				idAssociation.objType != uidAssociation.objType ||
				idAssociation.createdAt != uidAssociation.createdAt ||
				idAssociation.updatedAt != uidAssociation.updatedAt ||
				!jsonValuesEqual(t, idAssociation.details, uidAssociation.details) {
				t.Fatalf("source %s ID/UID association mismatch for %q: %+v != %+v", label, key, idAssociation, uidAssociation)
			}
			if idAssociation.sourceUID != sourceUID || idAssociation.sourceUID == otherSourceUID {
				t.Fatalf("source %s association source attribution = %q, want %q", label, idAssociation.sourceUID, sourceUID)
			}
			if idAssociation.pageURL != wantAssociation.pageURL ||
				idAssociation.link != wantAssociation.link ||
				idAssociation.hash != wantAssociation.hash ||
				idAssociation.content != wantAssociation.content ||
				idAssociation.html != wantAssociation.html ||
				idAssociation.objType != wantAssociation.objType ||
				!jsonValuesEqual(t, idAssociation.details, wantAssociation.details) {
				t.Fatalf("source %s association %q = %+v, want %+v", label, key, idAssociation, wantAssociation)
			}
			if idAssociation.createdAt == "" || idAssociation.updatedAt == "" {
				t.Fatalf("source %s association %q lost timestamps: %+v", label, key, idAssociation)
			}
		}
		return byID
	}

	aResponse := assertSource("a", sourceAID, sourceAUID, sourceBUID, map[string]webObjectAssociation{
		pageA1URL + "\x00" + shared.hash + "\x00db": {
			pageURL: pageA1URL, link: "db", hash: shared.hash, content: shared.content, html: shared.html,
			objType: shared.objType, details: shared.details,
		},
		pageA1URL + "\x00" + "pg-webobj-a1-" + suffix + "\x00s3://bucket/a1-" + suffix: {
			pageURL: pageA1URL, link: "s3://bucket/a1-" + suffix, hash: "pg-webobj-a1-" + suffix,
			content: `{"page":"a1"}`, html: "<pre>a1</pre>", objType: "application/json", details: `{"page":"a1"}`,
		},
		pageA2URL + "\x00" + shared.hash + "\x00db": {
			pageURL: pageA2URL, link: "db", hash: shared.hash, content: shared.content, html: shared.html,
			objType: shared.objType, details: shared.details,
		},
		pageA2URL + "\x00" + "pg-webobj-a2-" + suffix + "\x00db": {
			pageURL: pageA2URL, link: "db", hash: "pg-webobj-a2-" + suffix,
			content: "a2 content", html: "<p>a2</p>", objType: "text/html", details: `{"page":"a2"}`,
		},
	})
	// The source seed URL must never be used as an indexed page URL.
	for _, item := range aResponse.Items {
		if item.PageURL == fmt.Sprintf("https://pg-webobj-seed-a-%s.example/", suffix) {
			t.Fatalf("result used the source seed URL as page_url: %+v", item)
		}
		if item.ObjectHash == "pg-webobj-b1-"+suffix {
			t.Fatalf("source A returned source B exclusive object: %+v", item)
		}
	}

	bResponse := assertSource("b", sourceBID, sourceBUID, sourceAUID, map[string]webObjectAssociation{
		pageB1URL + "\x00" + shared.hash + "\x00db": {
			pageURL: pageB1URL, link: "db", hash: shared.hash, content: shared.content, html: shared.html,
			objType: shared.objType, details: shared.details,
		},
		pageB1URL + "\x00" + "pg-webobj-b1-" + suffix + "\x00https://objects.example/b/" + suffix: {
			pageURL: pageB1URL, link: "https://objects.example/b/" + suffix, hash: "pg-webobj-b1-" + suffix,
			content: "b content", html: "<p>b</p>", objType: "text/html", details: `{"page":"b1"}`,
		},
	})
	for _, item := range bResponse.Items {
		if item.PageURL == pageA1URL || item.PageURL == pageA2URL {
			t.Fatalf("source B returned source A page URL: %+v", item)
		}
	}

	assertSource("c", sourceCID, sourceCUID, sourceAUID, map[string]webObjectAssociation{
		pageC1URL + "\x00" + "pg-webobj-c1-" + suffix + "\x00db": {
			pageURL: pageC1URL, link: "db", hash: "pg-webobj-c1-" + suffix,
			content: "c content", html: "<p>c</p>", objType: "text/plain", details: `{"page":"c1"}`,
		},
	})

	// BIGINT source ID support and valid empty results.
	emptyByMaxBigint, err := performWebObjectSearchBySourceID(ctx, math.MaxInt64, &handler)
	if err != nil {
		t.Fatalf("max BIGINT source ID query: %v", err)
	}
	if len(emptyByMaxBigint.Items) != 0 {
		t.Fatalf("max BIGINT source ID returned unexpected items: %+v", emptyByMaxBigint.Items)
	}
	emptyByUID, err := performWebObjectSearchBySourceUID(ctx, "missing-"+suffix, &handler)
	if err != nil {
		t.Fatalf("missing source UID query: %v", err)
	}
	if len(emptyByUID.Items) != 0 {
		t.Fatalf("missing source UID returned unexpected items: %+v", emptyByUID.Items)
	}

	// The existing generic web-object search path still scans its 9-column
	// projection and returns existing fields.
	result, err := searchEngine(&handler).SearchWebObjectsContext(ctx, fmt.Sprintf("pg-webobj-a-%s", suffix))
	if err != nil {
		t.Fatalf("generic SearchWebObjectsContext: %v", err)
	}
	generic, err := readWebObjects(result)
	if err != nil {
		t.Fatalf("generic readWebObjects: %v", err)
	}
	if len(generic.Items) == 0 {
		t.Fatal("generic web-object search returned no items for fixture objects")
	}
	foundFixture := false
	for _, item := range generic.Items {
		if item.ObjectHash == shared.hash && item.ObjectLink == "db" {
			foundFixture = true
			break
		}
	}
	if !foundFixture {
		t.Fatalf("generic web-object search did not return shared fixture object: %+v", generic.Items)
	}
	genericDetails, err := json.Marshal(generic.Items[0].Details)
	if err != nil || !json.Valid(genericDetails) {
		t.Fatalf("generic web-object details are not valid JSON: %s, err=%v", genericDetails, err)
	}
}
