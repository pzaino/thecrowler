package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

const securityTestSecret = "auth-security-test-secret-32-bytes-minimum"

func securityTestAuthConfig() cfg.AuthConfig {
	return cfg.AuthConfig{
		Enabled: true, Mode: "local", Issuer: "crowler", Audience: "crowler-api",
		HMACSecret: securityTestSecret, TokenTTL: 3600, Local: cfg.LocalAuthConfig{Enabled: true},
	}
}

func securityTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, statement := range []string{
		`CREATE TABLE Users (user_id INTEGER PRIMARY KEY, username TEXT NOT NULL UNIQUE, password_hash TEXT, disabled BOOLEAN NOT NULL DEFAULT FALSE, deleted_at TIMESTAMP)`,
		`CREATE TABLE AuthRoles (role_id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, description TEXT)`,
		`CREATE TABLE AuthScopes (scope_id INTEGER PRIMARY KEY, name TEXT NOT NULL UNIQUE, description TEXT)`,
		`CREATE TABLE UserRoles (user_id INTEGER NOT NULL, role_id INTEGER NOT NULL, PRIMARY KEY (user_id, role_id))`,
		`CREATE TABLE UserScopes (user_id INTEGER NOT NULL, scope_id INTEGER NOT NULL, PRIMARY KEY (user_id, scope_id))`,
		`CREATE TABLE RoleScopes (role_id INTEGER NOT NULL, scope_id INTEGER NOT NULL, PRIMARY KEY (role_id, scope_id))`,
		`CREATE TABLE AuthRevokedTokens (token_id TEXT PRIMARY KEY, expires_at TIMESTAMP NOT NULL)`,
		`INSERT INTO Users(user_id, username, disabled, deleted_at) VALUES (7, 'alice', FALSE, NULL)`,
		`INSERT INTO AuthRoles(role_id, name) VALUES (1, 'admin')`,
		`INSERT INTO AuthScopes(scope_id, name) VALUES (1, 'events:*')`,
		`INSERT INTO UserRoles(user_id, role_id) VALUES (7, 1)`,
		`INSERT INTO UserScopes(user_id, scope_id) VALUES (7, 1)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("fixture: %v\n%s", err, statement)
		}
	}
	return db
}

func signedRawToken(t *testing.T, secret string, header, claims map[string]interface{}) string {
	t.Helper()
	h, err := json.Marshal(header)
	if err != nil {
		t.Fatal(err)
	}
	c, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	h64 := base64.RawURLEncoding.EncodeToString(h)
	c64 := base64.RawURLEncoding.EncodeToString(c)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(h64 + "." + c64))
	return h64 + "." + c64 + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func validRawClaims() map[string]interface{} {
	now := time.Now().Unix()
	return map[string]interface{}{
		"sub": "7", "username": "alice", "iss": "crowler", "aud": "crowler-api",
		"jti": "security-test", "exp": now + 300, "iat": now,
	}
}

func TestValidateTokenSecurityChecks(t *testing.T) {
	db := securityTestDB(t)
	c := securityTestAuthConfig()

	if _, err := ValidateToken(context.Background(), db, c, signedRawToken(t, securityTestSecret,
		map[string]interface{}{"alg": "HS256", "typ": "JWT"}, validRawClaims())); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}

	// Array audiences are accepted when one entry matches.
	claims := validRawClaims()
	claims["aud"] = []string{"other", "crowler-api"}
	if _, err := ValidateToken(context.Background(), db, c, signedRawToken(t, securityTestSecret,
		map[string]interface{}{"alg": "HS256", "typ": "JWT"}, claims)); err != nil {
		t.Fatalf("array audience rejected: %v", err)
	}

	invalidHeaders := []map[string]interface{}{
		{"alg": "none", "typ": "JWT"},
		{"alg": "RS256", "typ": "JWT"},
		{"alg": "HS256", "typ": "JWE"},
	}
	for _, header := range invalidHeaders {
		if _, err := ValidateToken(context.Background(), db, c, signedRawToken(t, securityTestSecret, header, validRawClaims())); err == nil {
			t.Fatalf("header %v accepted", header)
		}
	}

	claimMutations := map[string]func(map[string]interface{}){
		"missing sub":       func(m map[string]interface{}) { delete(m, "sub") },
		"missing iss":       func(m map[string]interface{}) { delete(m, "iss") },
		"missing jti":       func(m map[string]interface{}) { delete(m, "jti") },
		"missing exp":       func(m map[string]interface{}) { delete(m, "exp") },
		"missing iat":       func(m map[string]interface{}) { delete(m, "iat") },
		"missing aud":       func(m map[string]interface{}) { delete(m, "aud") },
		"wrong issuer":      func(m map[string]interface{}) { m["iss"] = "other" },
		"wrong audience":    func(m map[string]interface{}) { m["aud"] = "other" },
		"expired":           func(m map[string]interface{}) { m["exp"] = time.Now().Unix() - 1 },
		"exp equals iat":    func(m map[string]interface{}) { m["exp"] = m["iat"] },
		"future iat":        func(m map[string]interface{}) { m["iat"] = time.Now().Add(time.Hour).Unix() },
		"unknown signature": func(m map[string]interface{}) { m["jti"] = "x" },
	}
	for name, mutate := range claimMutations {
		t.Run(name, func(t *testing.T) {
			claims := validRawClaims()
			mutate(claims)
			secret := securityTestSecret
			if name == "unknown signature" {
				secret = "different-secret-different-secret-different"
			}
			if _, err := ValidateToken(context.Background(), db, c, signedRawToken(t, secret,
				map[string]interface{}{"alg": "HS256", "typ": "JWT"}, claims)); err == nil {
				t.Fatal("invalid token accepted")
			}
		})
	}

	// Revocation is fail-closed and uses the shared database.
	revoked := signedRawToken(t, securityTestSecret, map[string]interface{}{"alg": "HS256", "typ": "JWT"}, validRawClaims())
	if _, err := db.Exec(`INSERT INTO AuthRevokedTokens(token_id, expires_at) VALUES ('security-test', ?)`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateToken(context.Background(), db, c, revoked); err == nil {
		t.Fatal("revoked token accepted")
	}
	if _, err := ValidateToken(context.Background(), nil, c, revoked); err == nil {
		t.Fatal("nil revocation store accepted token")
	}
	var nilDB *sql.DB
	if _, err := ValidateToken(context.Background(), nilDB, c, revoked); err == nil {
		t.Fatal("typed nil revocation store accepted token")
	}

	// Missing revocation storage must also fail closed.
	db2 := securityTestDB(t)
	other := signedRawToken(t, securityTestSecret, map[string]interface{}{"alg": "HS256", "typ": "JWT"}, func() map[string]interface{} {
		m := validRawClaims()
		m["jti"] = "no-revocation-table"
		return m
	}())
	if _, err := db2.Exec(`DROP TABLE AuthRevokedTokens`); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateToken(context.Background(), db2, c, other); err == nil {
		t.Fatal("token accepted without revocation table")
	}
}

func TestAuthMiddlewareReloadsCurrentGrantsAndDisabledState(t *testing.T) {
	db := securityTestDB(t)
	c := securityTestAuthConfig()
	tok, err := IssueToken(c, Identity{Subject: "7", Username: "alice", Roles: []string{"admin"}, Scopes: []string{"events:*"}}, "middleware-test")
	if err != nil {
		t.Fatal(err)
	}
	h := Middleware(c, db)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, ok := FromContext(r.Context())
		if !ok {
			t.Error("identity missing from context")
		}
		if len(id.Roles) != 0 || len(id.Scopes) != 0 {
			t.Errorf("stale token grants were not replaced: %+v", id)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	// Remove grants after issuing the token.
	if _, err := db.Exec(`DELETE FROM UserRoles; DELETE FROM UserScopes`); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("active user without grants status = %d, want 204: %s", rec.Code, rec.Body.String())
	}

	// Disabling the account invalidates the token immediately.
	if _, err := db.Exec(`UPDATE Users SET disabled=TRUE WHERE user_id=7`); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user status = %d, want 401", rec.Code)
	}

	// Deliberately disabled authentication remains pass-through.
	disabled := Middleware(cfg.AuthConfig{Enabled: false}, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	rec = httptest.NewRecorder()
	disabled.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("auth-disabled middleware status = %d", rec.Code)
	}
}

func TestIssueTokenRejectsInvalidConfig(t *testing.T) {
	bad := securityTestAuthConfig()
	bad.HMACSecret = "short"
	if _, err := IssueToken(bad, Identity{Subject: "7"}, "x"); err == nil {
		t.Fatal("invalid auth config issued token")
	}
}

func TestAuthMiddlewareOnlyAllowsQueryTokenForWebSockets(t *testing.T) {
	db := securityTestDB(t)
	c := securityTestAuthConfig()
	tok, err := IssueToken(c, Identity{Subject: "7", Username: "alice", Roles: []string{"admin"}, Scopes: []string{"events:*"}}, "query-token-test")
	if err != nil {
		t.Fatal(err)
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := Middleware(c, db)(next)

	rest := httptest.NewRequest(http.MethodGet, "/v1/event/list?access_token="+tok, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, rest)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("REST query token status = %d, want 401", rec.Code)
	}
	ws := httptest.NewRequest(http.MethodGet, "/v1/event/ws?access_token="+tok, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, ws)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("WebSocket query token status = %d, want 204", rec.Code)
	}
}
