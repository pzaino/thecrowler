package main

import (
	"context"
	"encoding/json"
	"testing"

	auth "github.com/pzaino/thecrowler/pkg/auth"
	cfg "github.com/pzaino/thecrowler/pkg/config"
	cdb "github.com/pzaino/thecrowler/pkg/database"
)

func TestPerformAddSourceReturnsStructuredIdentity(t *testing.T) {
	oldAuth := config.API.Auth
	config.API.Auth = cfg.AuthConfig{Enabled: false}
	t.Cleanup(func() { config.API.Auth = oldAuth })

	handler, cleanup := setupSourceAPITestDB(t)
	t.Cleanup(cleanup)
	sourceURL := "https://example.test/structured-add"

	body, err := json.Marshal(addSourceRequest{URL: sourceURL, Restricted: 1})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	response, err := performAddSourceContext(context.Background(), string(body), postQuery, &handler)
	if err != nil {
		t.Fatalf("performAddSourceContext: %v", err)
	}
	if response.SourceID == 0 {
		t.Fatal("source_id was not returned")
	}
	wantUID := cdb.CalculateSourceUID("", cdb.NormalizeSourceURL(sourceURL))
	if response.SourceUID != wantUID {
		t.Fatalf("source_uid = %q, want %q", response.SourceUID, wantUID)
	}
	if response.Message == "" {
		t.Fatal("legacy message was removed")
	}

	db := handler.(*sourceAPITestHandler).db
	var storedID uint64
	var storedUID, storedURL string
	if err := db.QueryRow(`SELECT source_id, source_uid, url FROM Sources WHERE source_id = ?`, response.SourceID).
		Scan(&storedID, &storedUID, &storedURL); err != nil {
		t.Fatalf("read stored source: %v", err)
	}
	if storedID != response.SourceID || storedUID != response.SourceUID || storedURL != sourceURL {
		t.Fatalf("stored identity = (%d,%q,%q), response = (%d,%q)",
			storedID, storedUID, storedURL, response.SourceID, response.SourceUID)
	}
}

func TestAddSourceResponseLegacyClientShape(t *testing.T) {
	raw, err := json.Marshal(AddSourceResponse{Message: "Website inserted successfully with ID: 7", SourceID: 7, SourceUID: "abc"})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var legacy struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatalf("legacy decode: %v", err)
	}
	if legacy.Message != "Website inserted successfully with ID: 7" {
		t.Fatalf("legacy message = %q", legacy.Message)
	}
	zero, err := json.Marshal(AddSourceResponse{Message: "failed"})
	if err != nil {
		t.Fatalf("marshal zero: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(zero, &fields); err != nil {
		t.Fatalf("decode zero: %v", err)
	}
	if _, ok := fields["source_id"]; ok {
		t.Fatal("zero source_id must be omitted on error responses")
	}
	if _, ok := fields["source_uid"]; ok {
		t.Fatal("empty source_uid must be omitted on error responses")
	}
}

func TestPerformAddSourceAuthenticatedStructuredIdentity(t *testing.T) {
	handler := setupSourceOwnershipTest(t)
	sourceURL := "https://example.test/authenticated-add"
	body, err := json.Marshal(addSourceRequest{URL: sourceURL, Restricted: 1})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	ctx := auth.ContextWithIdentity(context.Background(),
		sourceOwnershipIdentity(7, "owner-1", "user"))
	response, err := performAddSourceContext(ctx, string(body), postQuery, &handler)
	if err != nil {
		t.Fatalf("performAddSourceContext: %v", err)
	}
	if response.SourceID == 0 || response.SourceUID == "" {
		t.Fatalf("structured identity missing: %+v", response)
	}
	wantUID := cdb.CalculateSourceUID("", cdb.NormalizeSourceURL(sourceURL))
	if response.SourceUID != wantUID {
		t.Fatalf("source_uid = %q, want %q", response.SourceUID, wantUID)
	}
	db := handler.(*sourceAPITestHandler).db
	var owner uint64
	if err := db.QueryRow(`SELECT usr_id FROM Sources WHERE source_id = ?`, response.SourceID).Scan(&owner); err != nil {
		t.Fatalf("read source owner: %v", err)
	}
	if owner != 7 {
		t.Fatalf("owner = %d, want authenticated principal 7", owner)
	}
}
