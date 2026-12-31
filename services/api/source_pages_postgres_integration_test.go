//go:build integration

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestPostgresSourcePagesHTTPAuthorizationAndResults(t *testing.T) {
	handler := openSourceOwnershipPostgresHandler(t)
	oldHandler := dbHandler
	oldGate := dbAdmission
	oldAuth := config.API.Auth
	t.Cleanup(func() {
		dbHandler = oldHandler
		dbAdmission = oldGate
		config.API.Auth = oldAuth
	})
	dbHandler = handler
	dbAdmission = newDBAdmissionGate(1)
	config.API.Auth = cfg.AuthConfig{Enabled: true, Mode: "local", Issuer: "crowler", HMACSecret: "crowler-test-hmac-secret-32-bytes-minimum", Audience: "crowler-api", TokenTTL: 60}

	ownerID := uint64(990000 + time.Now().UnixNano()%10000)
	otherID := ownerID + 1
	ownerName := fmt.Sprintf("pg-pages-owner-%d", ownerID)
	otherName := fmt.Sprintf("pg-pages-other-%d", otherID)
	if _, err := handler.Exec(`INSERT INTO Users(user_id, username, disabled, deleted_at) VALUES
		($1, $2, FALSE, NULL), ($3, $4, FALSE, NULL)
		ON CONFLICT (user_id) DO UPDATE SET username=EXCLUDED.username, disabled=FALSE, deleted_at=NULL`,
		ownerID, ownerName, otherID, otherName); err != nil {
		t.Fatalf("insert users: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO UserRoles(user_id, role_id)
		SELECT $1, role_id FROM AuthRoles WHERE name='user' ON CONFLICT DO NOTHING`, ownerID); err != nil {
		t.Fatalf("grant owner role: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO UserRoles(user_id, role_id)
		SELECT $1, role_id FROM AuthRoles WHERE name='user' ON CONFLICT DO NOTHING`, otherID); err != nil {
		t.Fatalf("grant other role: %v", err)
	}

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	sourceURL := fmt.Sprintf("https://pg-pages-%s.example/", suffix)
	pageURL := fmt.Sprintf("https://pg-pages-%s.example/page", suffix)
	var sourceID uint64
	if err := handler.QueryRow(`INSERT INTO Sources (source_uid, name, url, usr_id)
		VALUES ($1, $2, $3, $4) RETURNING source_id`,
		"pg-pages-uid-"+suffix, "pg-pages", sourceURL, ownerID).Scan(&sourceID); err != nil {
		t.Fatalf("insert source: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO SourceOwnership
		(source_id, user_id, verified_at, verified_by_user_id, verified_by, verification_method)
		VALUES ($1, $2, CURRENT_TIMESTAMP, $3, 'itest', 'admin_verification')`,
		sourceID, ownerID, ownerID); err != nil {
		t.Fatalf("insert ownership: %v", err)
	}
	var indexID uint64
	if err := handler.QueryRow(`INSERT INTO SearchIndex (page_url, title, summary)
		VALUES ($1, $2, $3) RETURNING index_id`, pageURL, "page title", "page summary").Scan(&indexID); err != nil {
		t.Fatalf("insert page: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO SourceSearchIndex (source_id, index_id) VALUES ($1, $2)`, sourceID, indexID); err != nil {
		t.Fatalf("link page: %v", err)
	}
	var objectID uint64
	details := `{"links":["https://external.example/a"],"detected_tech":{"Nginx":{"confidence":0.9}}}`
	if err := handler.QueryRow(`INSERT INTO WebObjects (object_hash, object_type, details)
		VALUES ($1, 'text/html', $2::jsonb) RETURNING object_id`,
		"pg-pages-object-"+suffix, details).Scan(&objectID); err != nil {
		t.Fatalf("insert object: %v", err)
	}
	if _, err := handler.Exec(`INSERT INTO WebObjectsIndex (index_id, object_id) VALUES ($1, $2)`, indexID, objectID); err != nil {
		t.Fatalf("link object: %v", err)
	}
	t.Cleanup(func() {
		_, _ = handler.Exec(`DELETE FROM WebObjectsIndex WHERE object_id = $1`, objectID)
		_, _ = handler.Exec(`DELETE FROM WebObjects WHERE object_id = $1`, objectID)
		_, _ = handler.Exec(`DELETE FROM SourceSearchIndex WHERE source_id = $1`, sourceID)
		_, _ = handler.Exec(`DELETE FROM SearchIndex WHERE index_id = $1`, indexID)
		_, _ = handler.Exec(`DELETE FROM SourceOwnership WHERE source_id = $1`, sourceID)
		_, _ = handler.Exec(`DELETE FROM Sources WHERE source_id = $1`, sourceID)
		_, _ = handler.Exec(`DELETE FROM UserRoles WHERE user_id IN ($1,$2)`, ownerID, otherID)
		_, _ = handler.Exec(`DELETE FROM Users WHERE user_id IN ($1,$2)`, ownerID, otherID)
	})

	call := func(identity auth.Identity) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodGet,
			"/v1/console/source/pages?source_id="+strconv.FormatUint(sourceID, 10)+"&limit=10", nil)
		request = request.WithContext(auth.ContextWithIdentity(context.Background(), identity))
		recorder := httptest.NewRecorder()
		sourcePagesHandler(recorder, request)
		return recorder
	}

	owner := call(auth.Identity{Subject: strconv.FormatUint(ownerID, 10), Username: ownerName, Issuer: "crowler", Roles: []string{"user"}})
	if owner.Code != http.StatusOK {
		t.Fatalf("owner status = %d: %s", owner.Code, owner.Body.String())
	}
	var response sourcePagesResponse
	if err := json.Unmarshal(owner.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if response.SourceID != sourceID || response.View != "source_current" || len(response.Items) != 1 {
		t.Fatalf("unexpected response: %+v", response)
	}
	if response.Items[0].PageURL != pageURL {
		t.Fatalf("page_url = %q, want %q", response.Items[0].PageURL, pageURL)
	}
	if len(response.Items[0].Links) == 0 || len(response.Items[0].Technologies) == 0 {
		t.Fatalf("links/technologies not returned: %+v", response.Items[0])
	}
	if response.Pagination.HasMore {
		t.Fatal("unexpected has_more with one row and limit 10")
	}

	other := call(auth.Identity{Subject: strconv.FormatUint(otherID, 10), Username: otherName, Issuer: "crowler", Roles: []string{"user"}})
	if other.Code != http.StatusForbidden {
		t.Fatalf("other owner status = %d, want 403: %s", other.Code, other.Body.String())
	}

	if _, err := handler.Exec(`INSERT INTO UserRoles(user_id, role_id)
		SELECT $1, role_id FROM AuthRoles WHERE name='admin' ON CONFLICT DO NOTHING`, otherID); err != nil {
		t.Fatalf("grant admin role: %v", err)
	}
	admin := call(auth.Identity{Subject: strconv.FormatUint(otherID, 10), Username: otherName, Issuer: "crowler", Roles: []string{"admin"}})
	if admin.Code != http.StatusOK {
		t.Fatalf("admin status = %d: %s", admin.Code, admin.Body.String())
	}
}
