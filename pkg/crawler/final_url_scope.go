package crawler

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// errFinalURLOutOfScope marks a final document that the browser reached but
// that the source's own scope policy does not admit. It is a policy refusal,
// not a transport or indexing failure.
var errFinalURLOutOfScope = errors.New("final URL is outside the source scope")

// finalURLScopeEnforced reports whether this source opted into the final-URL
// acceptance check. The setting is source-only and defaults to false so the
// historical redirect behaviour is preserved for existing deployments. It is
// decoded from the source document into an unexported ProcessContext field, so
// the process-wide Config contract and its string representation are unchanged.
func (ctx *ProcessContext) finalURLScopeEnforced() bool {
	return ctx != nil && ctx.enforceFinalURLScope
}

// finalURLAllowed applies the source's scope policy to the document the browser
// actually reached. It deliberately does not reuse skipURL: skipURL also
// rejects the source URL itself and depends on the worker's visited/duplicate
// state, neither of which is appropriate for a final-document acceptance check.
//
// requested is the URL the crawler asked the browser to load. A browser may
// normalize equivalent spellings (scheme/host case, default port, origin-root
// path, fragment) without changing the resource; those are accepted even when
// the source spelling differs. Everything else must still satisfy the source's
// restricted level, unwanted_urls and url_patterns.
func (ctx *ProcessContext) finalURLAllowed(requested, final string) bool {
	if ctx == nil || !ctx.finalURLScopeEnforced() {
		return true
	}
	if ctx.source == nil {
		return false
	}

	final = strings.TrimSpace(final)
	if final == "" {
		return false
	}
	if _, err := parseNavigationResource(final); err != nil {
		return false
	}

	// The source resource itself is always in scope, including a
	// standards-equivalent spelling (default port, origin-root slash, fragment).
	if sameNavigationResource(ctx.source.URL, final) {
		return true
	}

	// Level 0 is the source URL only. A child, a sibling or another host is not
	// in scope even when the browser stayed on the requested URL.
	if ctx.source.Restricted == 0 {
		return false
	}

	if ctx.finalURLMatchesPolicy(final) {
		return true
	}

	// A browser may normalize the requested URL without changing the resource
	// (host case, default port, fragment). Accept that only when the requested
	// URL itself was in scope, so an out-of-scope alternative or click cannot
	// launder itself through equivalence.
	if sameNavigationResource(requested, final) && ctx.finalURLMatchesPolicy(requested) {
		return true
	}
	return false
}

// finalURLMatchesPolicy applies the source's restriction, unwanted_urls and
// user URL patterns to one absolute or raw URL. It is the final-document
// equivalent of the worker's local admission checks, without the worker's
// source-equality/visited side effects.
func (ctx *ProcessContext) finalURLMatchesPolicy(rawURL string) bool {
	if ctx == nil || ctx.source == nil {
		return false
	}
	if ctx.source.Restricted != 4 && isExternalLink(ctx.source.URL, rawURL, ctx.source.Restricted) {
		return false
	}
	if unwantedURLMatched(ctx.compiledUURLs, rawURL) {
		return false
	}
	if userURLPatternsSkip(ctx.userURLPatterns, rawURL) {
		return false
	}
	return true
}

// sameNavigationResource reports whether two absolute URLs identify the same
// HTTP resource under the redirect-policy equivalence rules. Relative or
// non-HTTP values are not equivalent.
func sameNavigationResource(a, b string) bool {
	left, leftErr := parseNavigationResource(a)
	right, rightErr := parseNavigationResource(b)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return left == right
}

// unwantedURLMatched applies the already-compiled unwanted_urls patterns.
func unwantedURLMatched(compiled map[string]*regexp.Regexp, rawURL string) bool {
	for _, pattern := range compiled {
		if pattern.MatchString(rawURL) {
			return true
		}
	}
	return false
}

// userURLPatternsSkip applies the existing user URL-pattern contract: the first
// matching pattern decides; a negative (`!`) pattern skips, a positive pattern
// admits, and no match skips. An empty list does not skip.
func userURLPatternsSkip(patterns []string, rawURL string) bool {
	if len(patterns) == 0 {
		return false
	}
	for _, pattern := range patterns {
		re := regexp.MustCompile(pattern)
		if re.MatchString(rawURL) {
			return isNegativePattern(pattern)
		}
	}
	return true
}

// finalURLScopeError builds the policy refusal returned by browser paths.
func finalURLScopeError(requested, final string) error {
	return fmt.Errorf("%w: requested %s landed on %s", errFinalURLOutOfScope, requested, final)
}
