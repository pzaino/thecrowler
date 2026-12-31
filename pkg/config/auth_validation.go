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

package config

import (
	"fmt"
	"strings"
)

const minAuthHMACSecretBytes = 32

// ValidateAuthConfig validates the shared API/Events bearer-token
// configuration. Deliberately disabled authentication is preserved. When
// authentication is enabled, weak/placeholder signing secrets, unsupported
// modes, missing issuer/audience and non-positive token TTL are rejected before
// the service starts. Error messages never include secret material.
func ValidateAuthConfig(a AuthConfig) error {
	if !a.Enabled || strings.EqualFold(strings.TrimSpace(a.Mode), "disabled") {
		return nil
	}
	mode := strings.ToLower(strings.TrimSpace(a.Mode))
	switch mode {
	case "local", "hybrid", "oidc":
	default:
		return fmt.Errorf("auth.mode must be one of local, hybrid, oidc or disabled")
	}
	secret := a.HMACSecret
	if strings.TrimSpace(secret) == "" {
		return fmt.Errorf("auth.hmac_secret is required when authentication is enabled")
	}
	if len([]byte(secret)) < minAuthHMACSecretBytes {
		return fmt.Errorf("auth.hmac_secret must be at least %d bytes when authentication is enabled", minAuthHMACSecretBytes)
	}
	lowerSecret := strings.ToLower(strings.TrimSpace(secret))
	if strings.Contains(lowerSecret, "${") || strings.Contains(lowerSecret, "$(") {
		return fmt.Errorf("auth.hmac_secret must not be an unresolved environment placeholder")
	}
	unique := map[rune]struct{}{}
	for _, r := range lowerSecret {
		unique[r] = struct{}{}
	}
	if len(unique) < 8 {
		return fmt.Errorf("auth.hmac_secret has insufficient entropy")
	}
	for _, weak := range []string{"change-me", "changeme", "placeholder", "replace-me", "your-secret"} {
		if strings.Contains(lowerSecret, weak) {
			return fmt.Errorf("auth.hmac_secret uses an insecure placeholder value")
		}
	}
	switch lowerSecret {
	case "secret", "password", "crowler", "hmac-secret", "development", "default", "test-secret":
		return fmt.Errorf("auth.hmac_secret uses an insecure placeholder value")
	}
	if strings.TrimSpace(a.Issuer) == "" {
		return fmt.Errorf("auth.issuer is required when authentication is enabled")
	}
	if strings.TrimSpace(a.Audience) == "" {
		return fmt.Errorf("auth.audience is required when authentication is enabled")
	}
	if a.TokenTTL <= 0 {
		return fmt.Errorf("auth.token_ttl must be positive when authentication is enabled")
	}
	if a.External.Enabled {
		if strings.TrimSpace(a.External.Issuer) == "" {
			return fmt.Errorf("auth.external.issuer is required when external authentication is enabled")
		}
		if strings.TrimSpace(a.External.JWKSURL) == "" {
			return fmt.Errorf("auth.external.jwks_url is required when external authentication is enabled")
		}
		if strings.TrimSpace(a.External.Audience) == "" {
			return fmt.Errorf("auth.external.audience is required when external authentication is enabled")
		}
	}
	return nil
}
