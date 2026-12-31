package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

type ctxKey struct{}
type Identity struct {
	Subject, Username, Issuer, TokenID string
	Roles, Scopes                      []string
	ExpiresAt                          time.Time
}
type Claims struct {
	Sub, Username, Iss, Aud, JTI string
	Roles, Scopes                []string
	Exp, Iat                     int64
	audiences                    []string
}

func (c *Claims) UnmarshalJSON(data []byte) error {
	var raw struct {
		Sub      string          `json:"sub"`
		Username string          `json:"username"`
		Iss      string          `json:"iss"`
		Aud      json.RawMessage `json:"aud"`
		JTI      string          `json:"jti"`
		Roles    []string        `json:"roles"`
		Scopes   []string        `json:"scopes"`
		Exp      int64           `json:"exp"`
		Iat      int64           `json:"iat"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	c.Sub = raw.Sub
	c.Username = raw.Username
	c.Iss = raw.Iss
	c.JTI = raw.JTI
	c.Roles = raw.Roles
	c.Scopes = raw.Scopes
	c.Exp = raw.Exp
	c.Iat = raw.Iat
	c.Aud = ""
	c.audiences = nil
	if len(raw.Aud) > 0 && string(raw.Aud) != "null" {
		var single string
		if err := json.Unmarshal(raw.Aud, &single); err == nil {
			c.Aud = single
			c.audiences = []string{single}
		} else {
			var list []string
			if err := json.Unmarshal(raw.Aud, &list); err != nil {
				return err
			}
			c.audiences = list
			if len(list) > 0 {
				c.Aud = list[0]
			}
		}
	}
	return nil
}

func (c Claims) audienceMatches(expected string) bool {
	if strings.TrimSpace(expected) == "" {
		return false
	}
	if len(c.audiences) > 0 {
		for _, aud := range c.audiences {
			if aud == expected {
				return true
			}
		}
		return false
	}
	return c.Aud == expected
}

type Store interface {
	QueryRow(query string, args ...interface{}) *sql.Row
	Exec(query string, args ...interface{}) (sql.Result, error)
}

type queryStore interface {
	QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error)
}
type queryRowStore interface {
	QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row
}

var ErrUnauthorized = errors.New("unauthorized")

// nilStore reports whether db is nil, including a typed nil pointer wrapped in
// the Store interface. Authentication storage failures must fail closed.
func nilStore(db Store) bool {
	if db == nil {
		return true
	}
	v := reflect.ValueOf(db)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Map, reflect.Slice, reflect.Func:
		return v.IsNil()
	default:
		return false
	}
}

func ContextWithIdentity(ctx context.Context, id Identity) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}
func FromContext(ctx context.Context) (Identity, bool) {
	v, ok := ctx.Value(ctxKey{}).(Identity)
	return v, ok
}
func Enabled(c cfg.AuthConfig) bool {
	return c.Enabled && strings.ToLower(strings.TrimSpace(c.Mode)) != "disabled"
}

// ValidateConfig validates shared bearer-token signing configuration.
func ValidateConfig(c cfg.AuthConfig) error {
	return cfg.ValidateAuthConfig(c)
}

func Login(ctx context.Context, db Store, c cfg.AuthConfig, username, password string) (string, error) {
	if !Enabled(c) || !c.Local.Enabled || nilStore(db) {
		return "", ErrUnauthorized
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var id, hash string
	var disabled bool
	qs, ok := db.(queryRowStore)
	if !ok || qs == nil {
		return "", ErrUnauthorized
	}
	err := qs.QueryRowContext(ctx, `SELECT CAST(user_id AS TEXT), password_hash, disabled FROM Users WHERE username = $1 AND deleted_at IS NULL`, username).Scan(&id, &hash, &disabled)
	if err != nil || disabled || !VerifyPassword(password, hash) {
		return "", ErrUnauthorized
	}
	roles, scopes, err := loadGrantsStrict(ctx, db, id)
	if err != nil {
		return "", ErrUnauthorized
	}
	return IssueToken(c, Identity{Subject: id, Username: username, Issuer: "crowler", Roles: roles, Scopes: scopes}, "")
}

// ResolveActiveIdentity turns an authenticated token identity into the
// current authoritative local user identity. It rejects non-numeric external
// subjects, deleted users, disabled users and missing user rows. Roles and
// scopes are reloaded from the database so revoked grants take effect without
// waiting for token expiry. Any store/grant failure fails closed.
func ResolveActiveIdentity(ctx context.Context, db Store, identity Identity) (Identity, error) {
	if nilStore(db) {
		return Identity{}, ErrUnauthorized
	}
	userID, err := strconv.ParseUint(strings.TrimSpace(identity.Subject), 10, 64)
	if err != nil || userID == 0 {
		return Identity{}, ErrUnauthorized
	}
	qs, ok := db.(queryRowStore)
	if !ok || qs == nil {
		return Identity{}, ErrUnauthorized
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var username string
	var disabled bool
	var deletedAt sql.NullTime
	if err := qs.QueryRowContext(ctx,
		`SELECT username, disabled, deleted_at FROM Users WHERE user_id = $1`,
		userID).Scan(&username, &disabled, &deletedAt); err != nil {
		return Identity{}, ErrUnauthorized
	}
	if disabled || deletedAt.Valid {
		return Identity{}, ErrUnauthorized
	}
	subject := strconv.FormatUint(userID, 10)
	roles, scopes, err := loadGrantsStrict(ctx, db, subject)
	if err != nil {
		return Identity{}, ErrUnauthorized
	}
	issuer := strings.TrimSpace(identity.Issuer)
	if issuer == "" {
		issuer = "crowler"
	}
	return Identity{
		Subject: subject, Username: username, Issuer: issuer, TokenID: identity.TokenID,
		Roles: roles, Scopes: scopes, ExpiresAt: identity.ExpiresAt,
	}, nil
}

func loadGrantsStrict(ctx context.Context, db Store, userID string) ([]string, []string, error) {
	if nilStore(db) {
		return nil, nil, ErrUnauthorized
	}
	roles, err := strictLoadRoles(ctx, db, userID)
	if err != nil {
		return nil, nil, err
	}
	scopes, err := strictLoadScopes(ctx, db, userID)
	if err != nil {
		return nil, nil, err
	}
	return roles, scopes, nil
}

func LoadGrants(ctx context.Context, db Store, userID string) ([]string, []string) {
	roles, scopes, err := loadGrantsStrict(ctx, db, userID)
	if err != nil {
		return []string{}, []string{}
	}
	return roles, scopes
}

func IssueToken(c cfg.AuthConfig, id Identity, jti string) (string, error) {
	if err := cfg.ValidateAuthConfig(c); err != nil {
		return "", fmt.Errorf("invalid authentication configuration")
	}
	if jti == "" {
		generated, err := randomID()
		if err != nil {
			return "", errors.New("generating token id failed")
		}
		jti = generated
	}
	ttl := time.Duration(c.TokenTTL) * time.Second
	if ttl <= 0 {
		return "", ErrUnauthorized
	}
	now := time.Now()
	cl := Claims{
		Sub: id.Subject, Username: id.Username, Iss: strings.TrimSpace(c.Issuer),
		Aud: strings.TrimSpace(c.Audience), JTI: jti, Roles: id.Roles, Scopes: id.Scopes,
		Iat: now.Unix(), Exp: now.Add(ttl).Unix(),
	}
	b, err := json.Marshal(cl)
	if err != nil {
		return "", errors.New("encoding token failed")
	}
	h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	p := base64.RawURLEncoding.EncodeToString(b)
	sig, err := signToken(h+"."+p, c.HMACSecret)
	if err != nil {
		return "", err
	}
	return h + "." + p + "." + sig, nil
}

func ValidateToken(ctx context.Context, db Store, c cfg.AuthConfig, token string) (Identity, error) {
	if !Enabled(c) {
		return Identity{}, ErrUnauthorized
	}
	if err := cfg.ValidateAuthConfig(c); err != nil {
		return Identity{}, ErrUnauthorized
	}
	token = strings.TrimSpace(token)
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return Identity{}, ErrUnauthorized
	}
	expectedSig, err := signToken(parts[0]+"."+parts[1], c.HMACSecret)
	if err != nil || !hmac.Equal([]byte(expectedSig), []byte(parts[2])) {
		return Identity{}, ErrUnauthorized
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Identity{}, ErrUnauthorized
	}
	var header struct {
		Alg string `json:"alg"`
		Typ string `json:"typ"`
	}
	if json.Unmarshal(headerBytes, &header) != nil {
		return Identity{}, ErrUnauthorized
	}
	if header.Alg != "HS256" {
		return Identity{}, ErrUnauthorized
	}
	if header.Typ != "" && !strings.EqualFold(header.Typ, "JWT") {
		return Identity{}, ErrUnauthorized
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Identity{}, ErrUnauthorized
	}
	var cl Claims
	if json.Unmarshal(payload, &cl) != nil {
		return Identity{}, ErrUnauthorized
	}
	now := time.Now().Unix()
	if strings.TrimSpace(cl.Sub) == "" || strings.TrimSpace(cl.Iss) == "" ||
		strings.TrimSpace(cl.JTI) == "" || cl.Exp <= 0 || cl.Iat <= 0 {
		return Identity{}, ErrUnauthorized
	}
	if cl.Iss != strings.TrimSpace(c.Issuer) {
		return Identity{}, ErrUnauthorized
	}
	if !cl.audienceMatches(strings.TrimSpace(c.Audience)) {
		return Identity{}, ErrUnauthorized
	}
	if now >= cl.Exp || cl.Iat > now+300 || cl.Exp <= cl.Iat {
		return Identity{}, ErrUnauthorized
	}

	// Revocation must be checked against the shared store. Missing or
	// unavailable revocation storage fails closed.
	if nilStore(db) {
		return Identity{}, ErrUnauthorized
	}
	qs, ok := db.(queryRowStore)
	if !ok || qs == nil {
		return Identity{}, ErrUnauthorized
	}
	if ctx == nil {
		ctx = context.Background()
	}
	queryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var revoked bool
	if err := qs.QueryRowContext(queryCtx,
		`SELECT EXISTS(SELECT 1 FROM AuthRevokedTokens WHERE token_id = $1 AND expires_at > CURRENT_TIMESTAMP)`,
		cl.JTI).Scan(&revoked); err != nil {
		return Identity{}, ErrUnauthorized
	}
	if revoked {
		return Identity{}, ErrUnauthorized
	}
	return Identity{Subject: cl.Sub, Username: cl.Username, Issuer: cl.Iss, TokenID: cl.JTI, Roles: cl.Roles, Scopes: cl.Scopes, ExpiresAt: time.Unix(cl.Exp, 0)}, nil
}
func Middleware(c cfg.AuthConfig, db Store, scopes ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !Enabled(c) {
				next.ServeHTTP(w, r)
				return
			}
			tok := bearer(r)
			if tok == "" && isWebSocketAuthPath(r) {
				tok = r.URL.Query().Get("access_token")
			}
			id, err := ValidateToken(r.Context(), db, c, tok)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			resolved, err := ResolveActiveIdentity(r.Context(), db, id)
			if err != nil {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			if !hasScopes(resolved.Scopes, scopes) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r.WithContext(ContextWithIdentity(r.Context(), resolved)))
		})
	}
}
func isWebSocketAuthPath(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return false
	}
	switch r.URL.Path {
	case "/v1/ws", "/v1/event/ws":
		return true
	default:
		return false
	}
}

func bearer(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
func hasScopes(got, need []string) bool {
	if len(need) == 0 {
		return true
	}
	m := map[string]bool{}
	for _, s := range got {
		m[s] = true
	}
	if m["*"] {
		return true
	}
	for _, needScope := range need {
		if m[needScope] {
			continue
		}
		matched := false
		for gotScope := range m {
			if strings.HasSuffix(gotScope, "*") {
				prefix := strings.TrimSuffix(gotScope, "*")
				if strings.HasPrefix(needScope, prefix) {
					matched = true
					break
				}
			}
		}
		if !matched {
			return false
		}
	}
	return true
}
func signToken(s, secret string) (string, error) {
	if strings.TrimSpace(secret) == "" {
		return "", ErrUnauthorized
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(s))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}
func randomID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func HashPassword(pw string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	sum := argon2.IDKey([]byte(pw), salt, 1, 64*1024, 4, 32)
	return fmt.Sprintf("argon2id$%s$%s", base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(sum)), nil
}
func VerifyPassword(pw, hash string) bool {
	p := strings.Split(hash, "$")
	if len(p) != 3 || p[0] != "argon2id" {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(p[1])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(p[2])
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(pw), salt, 1, 64*1024, 4, 32)
	return hmac.Equal(got, want)
}
