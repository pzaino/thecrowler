// Copyright 2023 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package common

import (
	"net/http"
	"net/url"
	"path"
	"strings"
)

// SensitivePathMiddleware rejects sensitive dotfiles, secret-bearing paths and
// path traversal/encoded variants at the HTTP dispatch boundary. It must wrap
// the final mux (and every route-level middleware chain) so plugins,
// authentication, CORS and rate limiting never process a protected request.
func SensitivePathMiddleware(next http.Handler) http.Handler {
	return SensitivePathMiddlewareAllow(next, nil)
}

// SensitivePathMiddlewareAllow rejects sensitive paths unless allow returns
// true for the request. It is used by the API dispatcher so explicitly
// configured, enabled and allowlisted API plugin routes may serve intentional
// synthetic sensitive-looking paths while every other sensitive request still
// returns 404 before authentication, CORS, rate limiting or plugins run.
func SensitivePathMiddlewareAllow(next http.Handler, allow func(*http.Request) bool) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if IsSensitiveRequest(r) && (allow == nil || !allow(r)) {
			http.NotFound(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// IsSensitiveRequest reports whether the request targets a protected path,
// including repeatedly encoded, slash/backslash-normalized and dot-segment
// variants. Matching is case-insensitive.
func IsSensitiveRequest(r *http.Request) bool {
	if r == nil || r.URL == nil {
		return true
	}
	candidates := []string{r.URL.Path}
	if r.URL.RawPath != "" {
		candidates = append(candidates, r.URL.RawPath)
	}
	if r.RequestURI != "" {
		rawURI := r.RequestURI
		if idx := strings.IndexAny(rawURI, "?#"); idx >= 0 {
			rawURI = rawURI[:idx]
		}
		candidates = append(candidates, rawURI)
	}
	for _, candidate := range candidates {
		if isSensitivePathCandidate(candidate) {
			return true
		}
	}
	return false
}

func isSensitivePathCandidate(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	if strings.ContainsRune(raw, '\x00') {
		return true
	}
	decoded := raw
	for i := 0; i < 4; i++ {
		next, err := url.PathUnescape(decoded)
		if err != nil {
			return true
		}
		if next == decoded {
			break
		}
		decoded = next
	}
	decoded = strings.ReplaceAll(decoded, "\\", "/")
	if strings.ContainsRune(decoded, '\x00') {
		return true
	}

	// Check raw/segments before Clean so traversal attempts are rejected too.
	rawSegments := strings.Split(decoded, "/")
	for _, segment := range rawSegments {
		if segment == ".." {
			return true
		}
	}
	cleaned := path.Clean("/" + decoded)
	lower := strings.ToLower(cleaned)
	switch lower {
	case "/.env", "/v1/.env", "/v1/api/.env", "/v1/event/.env",
		"/.git", "/.git/config", "/.svn", "/.hg":
		return true
	}

	for _, segment := range strings.Split(lower, "/") {
		if segment == "" || segment == "." {
			continue
		}
		if strings.HasPrefix(segment, ".") {
			return true
		}
		if sensitivePathSegment(segment) {
			return true
		}
	}
	if strings.HasPrefix(lower, "/etc/") || strings.HasPrefix(lower, "/proc/") ||
		strings.HasPrefix(lower, "/sys/") || strings.HasPrefix(lower, "/root/") ||
		strings.HasPrefix(lower, "/home/") || strings.Contains(lower, "..") {
		return true
	}
	for _, suffix := range []string{
		".env", ".env.local", ".env.production", ".pem", ".key", ".p12", ".pfx",
		".jks", ".keystore", ".sqlite", ".sqlite3", ".db", ".bak", ".swp",
	} {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	return false
}

func sensitivePathSegment(segment string) bool {
	switch segment {
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "id_rsa.pub",
		"passwd", "shadow", "gshadow", "credentials", "credential",
		"secrets", "secret", "token", "tokens", "htpasswd", "htaccess",
		"config.yaml", "config.yml", "config.json", "config.default",
		"docker-compose.yml", "docker-compose.yaml", ".env", ".envrc":
		return true
	default:
		return false
	}
}
