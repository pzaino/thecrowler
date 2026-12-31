//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

// TestPostgresPerformAddSourceReturnsPersistedUID proves that a console
// resubmission of an existing named source reports the UID actually stored in
// PostgreSQL, not a UID derived from the console's empty name.
func TestPostgresPerformAddSourceReturnsPersistedUID(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	oldHandler := dbHandler
	oldAuth := config.API.Auth
	t.Cleanup(func() {
		dbHandler = oldHandler
		config.API.Auth = oldAuth
	})
	dbHandler = handler
	config.API.Auth = cfg.AuthConfig{Enabled: true, Mode: "local", Issuer: "crowler", HMACSecret: "crowler-test-hmac-secret-32-bytes-minimum", Audience: "crowler-api", TokenTTL: 60}

	ownerID := uint64(770000 + time.Now().UnixNano()%10000)
	ownerName := fmt.Sprintf("pg-uid-owner-%d", ownerID)
	if _, err := handler.Exec(`INSERT INTO Users(user_id, username, disabled, deleted_at) VALUES
		($1, $2, FALSE, NULL)
		ON CONFLICT (user_id) DO UPDATE SET username=EXCLUDED.username, disabled=FALSE, deleted_at=NULL`,
		ownerID, ownerName); err != nil {
		t.Fatalf("insert owner: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO UserRoles(user_id, role_id)
		SELECT $1, role_id FROM AuthRoles WHERE name='user' ON CONFLICT DO NOTHING`, ownerID); err != nil {
		t.Fatalf("grant owner role: %v", err)
	}

	sourceURL := fmt.Sprintf("https://itest-uid-%d.example/", time.Now().UnixNano())
	ctx := auth.ContextWithIdentity(context.Background(),
		sourceOwnershipIdentity(ownerID, ownerName, "user"))
	existing := &cdb.Source{URL: sourceURL, Name: "Persisted PostgreSQL Name", Restricted: 1}
	existingID, _, err := cdb.UpsertAuthenticatedSourceContext(
		ctx, &handler, existing, cfg.SourceConfig{}, ownerID, ownerName, false,
	)
	if err != nil {
		t.Fatalf("create existing source: %v", err)
	}
	persistedUID := existing.UID
	inputDerivedUID := cdb.CalculateSourceUID("", cdb.NormalizeSourceURL(sourceURL))
	if persistedUID == "" || persistedUID == inputDerivedUID {
		t.Fatalf("fixture did not persist a distinct UID: persisted=%q input=%q", persistedUID, inputDerivedUID)
	}

	body, err := json.Marshal(addSourceRequest{URL: sourceURL, Restricted: 1})
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	response, err := performAddSourceContext(ctx, string(body), postQuery, &handler)
	if err != nil {
		t.Fatalf("performAddSourceContext: %v", err)
	}
	if response.SourceID != existingID || response.SourceUID != persistedUID {
		t.Fatalf("response identity = (%d,%q), want (%d,%q)",
			response.SourceID, response.SourceUID, existingID, persistedUID)
	}
	var storedName, storedUID string
	if err := handler.QueryRow(`SELECT name, source_uid FROM Sources WHERE source_id=$1`, existingID).
		Scan(&storedName, &storedUID); err != nil {
		t.Fatalf("read stored source: %v", err)
	}
	if storedName != "Persisted PostgreSQL Name" || storedUID != persistedUID {
		t.Fatalf("stored identity changed: name=%q uid=%q", storedName, storedUID)
	}

	if _, err := handler.Exec(`UPDATE Sources SET status='processing' WHERE source_id=$1`, existingID); err != nil {
		t.Fatalf("mark processing: %v", err)
	}
	response, err = performAddSourceContext(ctx, string(body), postQuery, &handler)
	if err != nil {
		t.Fatalf("performAddSourceContext processing: %v", err)
	}
	if response.SourceID != existingID || response.SourceUID != persistedUID {
		t.Fatalf("processing response identity = (%d,%q), want (%d,%q)",
			response.SourceID, response.SourceUID, existingID, persistedUID)
	}
	t.Cleanup(func() {
		_, _ = handler.Exec(`DELETE FROM SourceOwnership WHERE source_id=$1`, existingID)
		_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id=$1`, existingID)
	})
}
