package crawler

import (
	"encoding/json"
	"regexp"
	"testing"

	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func TestIsExternalLinkLevel1HostBoundary(t *testing.T) {
	for _, tc := range []struct {
		name      string
		source    string
		candidate string
		level     uint
		want      bool
	}{
		{"same host child", "http://example.test", "http://example.test/about", 1, false},
		{"host lookalike", "http://example.test", "http://example.test.other.test/page", 1, true},
		{"userinfo authority", "http://example.test", "http://example.test@other.test/page", 1, true},
		{"unrelated host", "http://example.test", "http://other.test/page", 1, true},
		{"subdomain", "http://example.test/", "http://www.example.test/page", 1, true},
		{"trailing DNS dot", "http://example.test", "http://example.test./page", 1, false},
		{"same host different port keeps prefix behaviour", "http://example.test", "http://example.test:8080/page", 1, false},
		{"slash source rejects port suffix", "http://example.test/", "http://example.test:8080/page", 1, true},
		{"host case keeps prefix behaviour", "http://example.test", "http://EXAMPLE.test/page", 1, true},
		{"sibling prefix remains legacy", "http://example.test/shop", "http://example.test/shopping", 1, false},
		{"subtree remains in scope", "http://example.test/shop", "http://example.test/shop/item", 1, false},
		{"dot segment remains admitted", "http://example.test/shop/", "http://example.test/shop/../outside", 1, false},
		{"level 0 is unchanged", "http://example.test/", "http://example.test.other.test/page", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isExternalLink(tc.source, tc.candidate, tc.level); got != tc.want {
				t.Fatalf("isExternalLink(%q, %q, %d) = %v, want %v", tc.source, tc.candidate, tc.level, got, tc.want)
			}
		})
	}
}

func TestFinalURLAllowed(t *testing.T) {
	hostPattern := `(?i)^https?://example\.test(?::[0-9]+)?(?:[/?#]|$)`
	blocked := map[string]*regexp.Regexp{"blocked": regexp.MustCompile(`/blocked`)}
	ctx := func(enabled bool, restricted uint, patterns []string, unwanted map[string]*regexp.Regexp) *ProcessContext {
		crawling := map[string]interface{}{}
		if enabled {
			crawling["enforce_final_url_scope"] = true
		}
		return &ProcessContext{
			srcCfg:               map[string]interface{}{"crawling_config": crawling},
			enforceFinalURLScope: enabled,
			source:               &cdb.Source{URL: "http://example.test/", Restricted: restricted},
			userURLPatterns:      patterns,
			compiledUURLs:        unwanted,
		}
	}

	for _, tc := range []struct {
		name      string
		ctx       *ProcessContext
		requested string
		final     string
		want      bool
	}{
		{"disabled allows out of scope", ctx(false, 1, nil, nil), "http://example.test/start", "http://other.test/final", true},
		{"level 1 same host", ctx(true, 1, nil, nil), "http://example.test/start", "http://example.test/about", true},
		{"level 1 host lookalike", ctx(true, 1, nil, nil), "http://example.test/start", "http://example.test.other.test/page", false},
		{"level 1 userinfo authority", ctx(true, 1, nil, nil), "http://example.test/start", "http://example.test@other.test/page", false},
		{"level 1 unrelated host", ctx(true, 1, nil, nil), "http://example.test/start", "http://other.test/final", false},
		{"level 1 out-of-scope requested equals final", ctx(true, 1, nil, nil), "http://other.test/final", "http://other.test/final", false},
		{"level 1 same resource spelling", ctx(true, 1, nil, nil), "http://example.test", "http://example.test/", true},
		{"level 1 host case normalization", ctx(true, 1, nil, nil), "http://example.test/about", "http://EXAMPLE.test/about", true},
		{"level 1 non http final", ctx(true, 1, nil, nil), "http://example.test/start", "file:///etc/passwd", false},
		{"level 0 same resource spelling", ctx(true, 0, nil, nil), "http://example.test", "http://example.test/", true},
		{"level 0 child", ctx(true, 0, nil, nil), "http://example.test/", "http://example.test/about", false},
		{"level 0 out-of-scope requested equals final", ctx(true, 0, nil, nil), "http://example.test/about", "http://example.test/about", false},
		{"level 0 other host", ctx(true, 0, nil, nil), "http://example.test/", "http://other.test/final", false},
		{"level 4 pattern same host", ctx(true, 4, []string{hostPattern}, nil), "http://example.test/start", "http://example.test/about", true},
		{"level 4 pattern port", ctx(true, 4, []string{hostPattern}, nil), "http://example.test/start", "http://example.test:8080/about", true},
		{"level 4 pattern lookalike", ctx(true, 4, []string{hostPattern}, nil), "http://example.test/start", "http://example.test.other.test/page", false},
		{"level 4 pattern other host", ctx(true, 4, []string{hostPattern}, nil), "http://example.test/start", "http://other.test/final", false},
		{"level 4 pattern out-of-scope requested equals final", ctx(true, 4, []string{hostPattern}, nil), "http://other.test/final", "http://other.test/final", false},
		{"unwanted final", ctx(true, 4, nil, blocked), "http://example.test/start", "http://example.test/blocked", false},
		{"positive pattern no match", ctx(true, 4, []string{hostPattern}, nil), "http://example.test/start", "http://example.test.evil/page", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.ctx.finalURLAllowed(tc.requested, tc.final); got != tc.want {
				t.Fatalf("finalURLAllowed(%q, %q) = %v, want %v", tc.requested, tc.final, got, tc.want)
			}
		})
	}

	shopCtx := ctx(true, 1, nil, nil)
	shopCtx.source.URL = "http://example.test/shop/"
	if shopCtx.finalURLAllowed("http://example.test/shop/redir", "http://example.test/outside") {
		t.Fatal("a level-1 final URL outside the source subtree must be refused")
	}

	if !(*ProcessContext)(nil).finalURLAllowed("http://example.test/", "http://other.test/") {
		t.Fatal("nil context must keep the historical allow behaviour")
	}
	if ctx(true, 1, nil, nil).finalURLAllowed("http://example.test/", "") {
		t.Fatal("empty final URL must be refused when enforcement is enabled")
	}
}

// TestFinalURLScopeEnforcedFromSourceConfig pins the decoded source-document
// shape used by CrawlWebsite and LoadSourceConfiguration. A malformed value is
// never treated as enabled; the strict typed decoder rejects it before the
// browser path.
func TestFinalURLScopeEnforcedFromSourceConfig(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"omitted", `{"crawling_config":{"site":"https://example.test/"}}`, false},
		{"true", `{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":true}}`, true},
		{"false", `{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":false}}`, false},
		{"string", `{"crawling_config":{"site":"https://example.test/","enforce_final_url_scope":"true"}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(tc.raw)
			ctx := &ProcessContext{
				source: &cdb.Source{Config: &raw},
				Status: &Status{},
			}
			// loadRuleParameters may fail without a KVStore after the source
			// flags have been read; the opt-in is what this test asserts.
			_ = ctx.LoadSourceConfiguration()
			if got := ctx.finalURLScopeEnforced(); got != tc.want {
				t.Fatalf("finalURLScopeEnforced() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUserURLPatternsNegativeAndFailClosed(t *testing.T) {
	t.Run("first matching negative excludes and later positive admits", func(t *testing.T) {
		ctx := &ProcessContext{}
		ctx.setUserURLPatterns([]string{`!^https://example\.test/private`, `^https://example\.test/`})
		if !ctx.userURLPatternsSkip("https://example.test/private/x") {
			t.Fatal("negative pattern match must skip the URL")
		}
		if ctx.userURLPatternsSkip("https://example.test/public/x") {
			t.Fatal("later positive pattern match must admit the URL")
		}
	})

	t.Run("invalid pattern fails closed", func(t *testing.T) {
		ctx := &ProcessContext{}
		ctx.setUserURLPatterns([]string{`!bad[`, `^https://example\.test/`})
		if !ctx.userURLPatternsSkip("https://example.test/public/x") {
			t.Fatal("invalid pattern list must fail closed and skip URLs")
		}
		if userURLPatternsSkip([]string{`bad[`}, "https://example.test/public/x") != true {
			t.Fatal("package helper must fail closed for invalid patterns")
		}
	})

	t.Run("setUserURLPatterns invalidates the compiled cache", func(t *testing.T) {
		ctx := &ProcessContext{}
		ctx.setUserURLPatterns([]string{`^https://example\.test/`})
		if ctx.userURLPatternsSkip("https://example.test/public/x") {
			t.Fatal("valid positive pattern should admit the URL")
		}
		ctx.setUserURLPatterns([]string{`invalid[`})
		if !ctx.userURLPatternsSkip("https://example.test/public/x") {
			t.Fatal("replaced invalid pattern must fail closed")
		}
		ctx.setUserURLPatterns(nil)
		if ctx.userURLPatternsSkip("https://example.test/public/x") {
			t.Fatal("empty pattern list must not skip")
		}
	})

	t.Run("source configuration boundary populates patterns", func(t *testing.T) {
		raw := json.RawMessage(`{"execution_plan":[{"conditions":{"url_patterns":["!private","^https://example\\.test/"]}}]}`)
		ctx := &ProcessContext{
			source: &cdb.Source{Config: &raw},
			Status: &Status{},
		}
		_ = ctx.LoadSourceConfiguration()
		if !ctx.userURLPatternsSkip("https://example.test/private/x") {
			t.Fatal("loaded negative pattern must skip matching URL")
		}
		if ctx.userURLPatternsSkip("https://example.test/public/x") {
			t.Fatal("loaded positive pattern must admit matching URL")
		}
	})
}
