package config

import (
	"strings"
	"testing"
)

const validTestSecret = "0123456789abcdef0123456789abcdef0123456789abcdef"

func validTestAuth() AuthConfig {
	return AuthConfig{
		Enabled: true, Mode: "local", Issuer: "crowler", Audience: "crowler-api",
		HMACSecret: validTestSecret, TokenTTL: 3600, Local: LocalAuthConfig{Enabled: true},
	}
}

func TestValidateAuthConfig(t *testing.T) {
	if err := ValidateAuthConfig(validTestAuth()); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := ValidateAuthConfig(AuthConfig{}); err != nil {
		t.Fatalf("disabled auth must remain allowed: %v", err)
	}
	if err := ValidateAuthConfig(AuthConfig{Enabled: true, Mode: "disabled"}); err != nil {
		t.Fatalf("explicit disabled mode must remain allowed: %v", err)
	}

	cases := map[string]func(*AuthConfig){
		"missing secret":        func(c *AuthConfig) { c.HMACSecret = "" },
		"short secret":          func(c *AuthConfig) { c.HMACSecret = "short" },
		"placeholder secret":    func(c *AuthConfig) { c.HMACSecret = "change-me-change-me-change-me-change-me" },
		"test secret":           func(c *AuthConfig) { c.HMACSecret = "test-secret" },
		"missing issuer":        func(c *AuthConfig) { c.Issuer = "  " },
		"missing audience":      func(c *AuthConfig) { c.Audience = "" },
		"zero ttl":              func(c *AuthConfig) { c.TokenTTL = 0 },
		"bad mode":              func(c *AuthConfig) { c.Mode = "magic" },
		"external missing jwks": func(c *AuthConfig) { c.External.Enabled = true },
		"external missing issuer": func(c *AuthConfig) {
			c.External = ExternalAuthConfig{Enabled: true, JWKSURL: "https://issuer/.well-known/jwks.json", Audience: "api"}
		},
		"external missing audience": func(c *AuthConfig) {
			c.External = ExternalAuthConfig{Enabled: true, Issuer: "https://issuer/", JWKSURL: "https://issuer/.well-known/jwks.json"}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validTestAuth()
			mutate(&cfg)
			if err := ValidateAuthConfig(cfg); err == nil {
				t.Fatal("invalid auth config was accepted")
			}
		})
	}
}

func TestConfigValidateRejectsWeakAPIAuth(t *testing.T) {
	cfg := Config{}
	cfg.API.Auth = validTestAuth()
	cfg.API.Auth.HMACSecret = "too-short"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "api.auth") {
		t.Fatalf("Validate() = %v, want api.auth error", err)
	}
	cfg = Config{}
	cfg.Events.Auth = validTestAuth()
	cfg.Events.Auth.Audience = ""
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "events.auth") {
		t.Fatalf("Validate() = %v, want events.auth error", err)
	}
}
