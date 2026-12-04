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

package crawler

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/pkg/config"
	cdb "github.com/pzaino/thecrowler/pkg/database"
)

func newRobotsTestContext(enabled bool, sourceURL string) *ProcessContext {
	return &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{CheckForRobots: enabled}},
		source: &cdb.Source{URL: sourceURL},
		Status: &Status{},
		srcCfg: map[string]interface{}{},
	}
}

func TestRobotsOriginNormalization(t *testing.T) {
	cases := []struct {
		raw        string
		wantOrigin string
		wantOK     bool
	}{
		{"https://Example.COM/path?q=1#frag", "https://example.com", true},
		{"https://example.com:443/", "https://example.com", true},
		{"http://example.com:80/", "http://example.com", true},
		{"http://example.com:443/", "http://example.com:443", true},
		{"https://example.com:8443/", "https://example.com:8443", true},
		{"https://sub.example.com/", "https://sub.example.com", true},
		{"https://example.com./", "https://example.com.", true},
		{"https://user:pass@example.com/seed", "https://example.com", true},
		{"http://[2001:db8::10]:8080/seed", "http://[2001:db8::10]:8080", true},
		{"https://[2001:db8::10]/seed", "https://[2001:db8::10]", true},
		{"ftp://example.com/seed", "", false},
		{"maildir:///var/mail/archive", "", false},
		{"https:///missing-host", "", false},
	}
	for _, tc := range cases {
		parsed, err := url.Parse(tc.raw)
		if err != nil {
			t.Fatalf("parse %q: %v", tc.raw, err)
		}
		origin, robotsURL, ok := robotsOriginForURL(parsed)
		if ok != tc.wantOK {
			t.Errorf("%s: ok = %v, want %v", tc.raw, ok, tc.wantOK)
			continue
		}
		if !ok {
			continue
		}
		if origin != tc.wantOrigin {
			t.Errorf("%s: origin = %q, want %q", tc.raw, origin, tc.wantOrigin)
		}
		if robotsURL != tc.wantOrigin+"/robots.txt" {
			t.Errorf("%s: robots URL = %q", tc.raw, robotsURL)
		}
	}
}

func TestRobotsDecisionResultSemantics(t *testing.T) {
	seed := "https://example.test/seed"

	t.Run("disabled", func(t *testing.T) {
		ctx := newRobotsTestContext(false, seed)
		allowed, reason := ctx.robotsDecision("https://unknown.test/")
		if !allowed || reason != robotsReasonCheckingOff {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("unknown origin", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		allowed, reason := ctx.robotsDecision("https://unknown.test/page")
		if allowed || reason != robotsReasonUnknownOrigin {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("known empty", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(&robotsPolicy{origin: "https://example.test", state: robotsPolicyKnown, fetchedAt: time.Now()})
		allowed, reason := ctx.robotsDecision("https://example.test/page")
		if !allowed || reason != robotsReasonAllowed {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("disallowed and allowed by rule", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /private\nAllow: /private/public\n"))
		if allowed, reason := ctx.robotsDecision("https://example.test/private/x"); allowed || reason != robotsReasonDisallowed {
			t.Fatalf("private: allowed=%v reason=%q", allowed, reason)
		}
		if allowed, _ := ctx.robotsDecision("https://example.test/private/public/x"); !allowed {
			t.Fatal("allow exception must apply")
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(&robotsPolicy{origin: "https://example.test", state: robotsPolicyUnreachable, fetchedAt: time.Now()})
		allowed, reason := ctx.robotsDecision("https://example.test/page")
		if allowed || reason != robotsReasonUnreachable {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("expired", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(&robotsPolicy{
			origin: "https://example.test", state: robotsPolicyKnown,
			fetchedAt: time.Now().Add(-25 * time.Hour),
		})
		allowed, reason := ctx.robotsDecision("https://example.test/page")
		if allowed || reason != robotsReasonExpired {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("non-http kept unchanged", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		for _, target := range []string{"ftp://example.test/file", "mailto:user@example.test"} {
			allowed, reason := ctx.robotsDecision(target)
			if !allowed || reason != robotsReasonNotApplicable {
				t.Fatalf("%s: allowed=%v reason=%q", target, allowed, reason)
			}
		}
	})

	t.Run("unresolvable target refused", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		allowed, reason := ctx.robotsDecision("/relative")
		if allowed || reason != robotsReasonInvalidTarget {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("robots.txt implicitly allowed", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /\n"))
		if allowed, _ := ctx.robotsDecision("https://example.test/robots.txt"); !allowed {
			t.Fatal("/robots.txt must be implicitly allowed")
		}
		if allowed, _ := ctx.robotsDecision("https://example.test/robots.txt.bak"); allowed {
			t.Fatal("only the /robots.txt URI is implicitly allowed")
		}
	})

	t.Run("distinct port is another origin", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(&robotsPolicy{origin: "https://example.test", state: robotsPolicyKnown, fetchedAt: time.Now()})
		if allowed, reason := ctx.robotsDecision("https://example.test:8443/page"); allowed || reason != robotsReasonUnknownOrigin {
			t.Fatalf("allowed=%v reason=%q", allowed, reason)
		}
	})
}

func TestRobotsPolicyConcurrentReads(t *testing.T) {
	ctx := newRobotsTestContext(true, "https://example.test/seed")
	ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /private\n"))

	var wg sync.WaitGroup
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for iteration := 0; iteration < 250; iteration++ {
				if allowed, _ := ctx.robotsDecision("https://example.test/private/x"); allowed {
					t.Error("concurrent decision returned allow for a disallowed target")
					return
				}
				if allowed, _ := ctx.robotsDecision("https://example.test/public"); !allowed {
					t.Error("concurrent decision returned deny for an allowed target")
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestBuildRobotsPolicyOutcomes(t *testing.T) {
	origin := "https://example.test"
	cases := []struct {
		name      string
		outcome   robotsFetchOutcome
		wantState robotsPolicyState
		wantAllow string
		wantDeny  string
	}{
		{
			name:      "2xx with rules",
			outcome:   robotsFetchOutcome{captured: true, status: 200, body: []byte("User-agent: *\nDisallow: /private\n")},
			wantState: robotsPolicyKnown,
			wantAllow: "/public",
			wantDeny:  "/private",
		},
		{
			name:      "2xx empty",
			outcome:   robotsFetchOutcome{captured: true, status: 200},
			wantState: robotsPolicyKnown,
			wantAllow: "/anything",
		},
		{
			name:      "204 no content",
			outcome:   robotsFetchOutcome{captured: true, status: 204},
			wantState: robotsPolicyKnown,
			wantAllow: "/anything",
		},
		{
			name:      "2xx partially malformed",
			outcome:   robotsFetchOutcome{captured: true, status: 200, body: []byte("User-agent: *\nbroken line\nDisallow: /valid\n")},
			wantState: robotsPolicyKnown,
			wantAllow: "/public",
			wantDeny:  "/valid",
		},
		{
			name:      "404 unavailable",
			outcome:   robotsFetchOutcome{captured: true, status: 404},
			wantState: robotsPolicyKnown,
			wantAllow: "/anything",
		},
		{
			name:      "410 unavailable",
			outcome:   robotsFetchOutcome{captured: true, status: 410},
			wantState: robotsPolicyKnown,
			wantAllow: "/anything",
		},
		{
			name:      "403 unavailable",
			outcome:   robotsFetchOutcome{captured: true, status: 403},
			wantState: robotsPolicyKnown,
			wantAllow: "/anything",
		},
		{
			name:      "429 deferred",
			outcome:   robotsFetchOutcome{captured: true, status: 429},
			wantState: robotsPolicyUnreachable,
		},
		{
			name:      "500 unreachable",
			outcome:   robotsFetchOutcome{captured: true, status: 500},
			wantState: robotsPolicyUnreachable,
		},
		{
			name:      "unfollowed redirect",
			outcome:   robotsFetchOutcome{captured: true, status: 302},
			wantState: robotsPolicyUnreachable,
		},
		{
			name:      "missing capture",
			outcome:   robotsFetchOutcome{status: 200},
			wantState: robotsPolicyUnreachable,
		},
		{
			name:      "too many redirects",
			outcome:   robotsFetchOutcome{captured: true, status: 200, redirects: robotsMaxRedirects + 1, body: []byte("User-agent: *\nDisallow: /\n")},
			wantState: robotsPolicyUnreachable,
		},
		{
			name: "oversized single line",
			outcome: robotsFetchOutcome{
				captured: true, status: 200,
				body: []byte(strings.Repeat("x", robotsMaxDocumentBytes+10)),
			},
			wantState: robotsPolicyUnreachable,
		},
		{
			name: "rule limit",
			outcome: robotsFetchOutcome{
				captured: true, status: 200,
				body: []byte("User-agent: *\n" + strings.Repeat("Disallow: /x\n", robotsMaxRules+1)),
			},
			wantState: robotsPolicyUnreachable,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := buildRobotsPolicy(origin, tc.outcome)
			if policy.state != tc.wantState {
				t.Fatalf("state = %v, want %v", policy.state, tc.wantState)
			}
			if tc.wantAllow != "" {
				parsed, _ := url.Parse(tc.wantAllow)
				if !policy.allowsRequestTarget(robotsRequestTarget(parsed)) {
					t.Errorf("%s should be allowed", tc.wantAllow)
				}
			}
			if tc.wantDeny != "" {
				parsed, _ := url.Parse(tc.wantDeny)
				if policy.allowsRequestTarget(robotsRequestTarget(parsed)) {
					t.Errorf("%s should be denied", tc.wantDeny)
				}
			}
		})
	}
}

func robotsLogEntry(t *testing.T, method string, params map[string]interface{}) log.Message {
	t.Helper()
	payload := map[string]interface{}{
		"message": map[string]interface{}{
			"method": method,
			"params": params,
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal log entry: %v", err)
	}
	return log.Message{Message: string(encoded)}
}

func TestExtractRobotsNavigationResponse(t *testing.T) {
	const policyURL = "https://example.test/robots.txt"
	entries := []log.Message{
		robotsLogEntry(t, "Network.requestWillBeSent", map[string]interface{}{
			"requestId": "1",
			"request":   map[string]interface{}{"url": policyURL},
		}),
		robotsLogEntry(t, "Network.requestWillBeSent", map[string]interface{}{
			"requestId": "2",
			"request":   map[string]interface{}{"url": "https://example.test/frame.html"},
		}),
		robotsLogEntry(t, "Network.responseReceived", map[string]interface{}{
			"requestId": "2",
			"type":      "Document",
			"response":  map[string]interface{}{"url": "https://example.test/frame.html", "status": float64(200)},
		}),
		robotsLogEntry(t, "Network.responseReceived", map[string]interface{}{
			"requestId": "1",
			"type":      "Document",
			"response":  map[string]interface{}{"url": policyURL, "status": float64(301)},
		}),
		robotsLogEntry(t, "Network.requestWillBeSent", map[string]interface{}{
			"requestId":        "1",
			"request":          map[string]interface{}{"url": "https://cdn.example.test/policy.txt"},
			"redirectResponse": map[string]interface{}{"status": float64(301)},
		}),
		robotsLogEntry(t, "Network.responseReceived", map[string]interface{}{
			"requestId": "1",
			"type":      "Document",
			"response":  map[string]interface{}{"url": "https://cdn.example.test/policy.txt", "status": float64(200)},
		}),
		robotsLogEntry(t, "Network.responseReceived", map[string]interface{}{
			"requestId": "3",
			"type":      "XHR",
			"response":  map[string]interface{}{"url": policyURL, "status": float64(500)},
		}),
	}

	response, ok := extractRobotsNavigationResponse(entries, policyURL)
	if !ok {
		t.Fatal("expected a main-document response")
	}
	if response.status != 200 || response.finalURL != "https://cdn.example.test/policy.txt" {
		t.Fatalf("response = %+v", response)
	}
	if response.requestID != "1" || response.redirects != 1 {
		t.Fatalf("request id/redirects = %q/%d", response.requestID, response.redirects)
	}

	// The latest navigation attempt wins; an older successful response must
	// not be reused after a retry.
	latest := append(entries,
		robotsLogEntry(t, "Network.requestWillBeSent", map[string]interface{}{
			"requestId": "4",
			"request":   map[string]interface{}{"url": policyURL},
		}),
		robotsLogEntry(t, "Network.responseReceived", map[string]interface{}{
			"requestId": "4",
			"type":      "Document",
			"response":  map[string]interface{}{"url": policyURL, "status": float64(404)},
		}),
	)
	response, ok = extractRobotsNavigationResponse(latest, policyURL)
	if !ok || response.status != 404 || response.requestID != "4" {
		t.Fatalf("latest response = %+v ok=%v", response, ok)
	}

	// Missing status is not a confirmed 404.
	missingStatus := []log.Message{
		robotsLogEntry(t, "Network.requestWillBeSent", map[string]interface{}{
			"requestId": "5",
			"request":   map[string]interface{}{"url": policyURL},
		}),
		robotsLogEntry(t, "Network.responseReceived", map[string]interface{}{
			"requestId": "5",
			"type":      "Document",
			"response":  map[string]interface{}{"url": policyURL},
		}),
	}
	if _, ok := extractRobotsNavigationResponse(missingStatus, policyURL); ok {
		t.Fatal("a response without a status must not be accepted")
	}

	if _, ok := extractRobotsNavigationResponse(nil, policyURL); ok {
		t.Fatal("no events must not produce a response")
	}
	if _, ok := extractRobotsNavigationResponse(entries, "https://example.test/other.txt"); ok {
		t.Fatal("an unrelated navigation must not be selected")
	}
	if !sameRobotsNavigationURL("https://EXAMPLE.test:443/robots.txt", "https://example.test/robots.txt") {
		t.Fatal("equivalent navigated URLs must compare equal")
	}
}

func TestRobotsFetchOutcomeLifecycleWithSeam(t *testing.T) {
	seed := "https://example.test/seed"

	t.Run("disabled does not fetch", func(t *testing.T) {
		ctx := newRobotsTestContext(false, seed)
		calls := 0
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			calls++
			return robotsFetchOutcome{captured: true, status: 200}, nil
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("ensureRobotsPolicy: %v", err)
		}
		if calls != 0 {
			t.Fatalf("fetch calls = %d, want 0", calls)
		}
		if _, found := ctx.robotsPolicyForOrigin("https://example.test"); found {
			t.Fatal("disabled mode must not create policy state")
		}
	})

	t.Run("non-http does not fetch", func(t *testing.T) {
		ctx := newRobotsTestContext(true, "ftp://example.test/file")
		calls := 0
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			calls++
			return robotsFetchOutcome{}, nil
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("ensureRobotsPolicy: %v", err)
		}
		if calls != 0 {
			t.Fatalf("fetch calls = %d, want 0", calls)
		}
	})

	t.Run("fetched once and cached", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		calls := 0
		ctx.robotsFetch = func(_ *ProcessContext, _ string, robotsURL string) (robotsFetchOutcome, error) {
			calls++
			if robotsURL != "https://example.test/robots.txt" {
				t.Fatalf("robots URL = %q", robotsURL)
			}
			return robotsFetchOutcome{
				captured: true, status: 200,
				body: []byte("User-agent: *\nDisallow: /private\n"),
			}, nil
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("first ensure: %v", err)
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("second ensure: %v", err)
		}
		if calls != 1 {
			t.Fatalf("fetch calls = %d, want 1", calls)
		}
		if allowed, _ := ctx.robotsDecision("https://example.test/private"); allowed {
			t.Fatal("installed rules were not applied")
		}
	})

	t.Run("confirmed 404 is a known empty policy", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{captured: true, status: 404}, nil
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		if allowed, reason := ctx.robotsDecision("https://example.test/anything"); !allowed {
			t.Fatalf("404 must allow the origin, got %s", reason)
		}
	})

	t.Run("fetch error denies the origin but does not fail the crawl", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{}, errors.New("simulated network failure")
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("ensure must keep the crawl running: %v", err)
		}
		if allowed, reason := ctx.robotsDecision("https://example.test/anything"); allowed {
			t.Fatalf("an unreachable policy must deny, got %s", reason)
		}
	})

	t.Run("cancellation and fence loss propagate", func(t *testing.T) {
		for _, injected := range []error{context.Canceled, errCrawlFenced, errRobotsAcquisitionAborted} {
			ctx := newRobotsTestContext(true, seed)
			ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
				return robotsFetchOutcome{}, injected
			}
			if err := ctx.ensureRobotsPolicy("test"); !errors.Is(err, injected) {
				t.Fatalf("injected %v returned %v", injected, err)
			}
			if _, found := ctx.robotsPolicyForOrigin("https://example.test"); found {
				t.Fatal("an aborted acquisition must not install a policy")
			}
		}
	})
}

func TestDecodeRobotsBody(t *testing.T) {
	document := "User-agent: *\nDisallow: /private\n"
	decoded, err := decodeRobotsBody(base64.StdEncoding.EncodeToString([]byte(document)), true)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(decoded) != document {
		t.Fatalf("decoded = %q", decoded)
	}
	decoded, err = decodeRobotsBody(document, false)
	if err != nil || string(decoded) != document {
		t.Fatalf("plain body = %q, %v", decoded, err)
	}
	if _, err := decodeRobotsBody("not base64!", true); err == nil {
		t.Fatal("invalid base64 must be an error")
	}
	if _, _, err := fetchRobotsResponseBody(nil, 0, "request-1"); err == nil {
		t.Fatal("a nil WebDriver must fail closed")
	}
	if _, _, err := fetchRobotsResponseBody(nil, 0, ""); err == nil {
		t.Fatal("a missing request ID must fail closed")
	}
}

func TestRobotsSourceInitialOverrideDrivesEffectiveConfig(t *testing.T) {
	base := cfg.Config{Crawler: cfg.Crawler{CheckForRobots: false}}
	source := cfg.SourceConfig{CrawlingConfig: cfg.CrawlingConfig{CheckForRobots: boolPtrForTest(true)}}
	merged := cfg.CombineConfigs(base, source)
	if !merged.Crawler.CheckForRobots {
		t.Fatal("source override must enable the effective value")
	}
	if base.Crawler.CheckForRobots {
		t.Fatal("process-global configuration must not be mutated")
	}
}

func boolPtrForTest(value bool) *bool { return &value }
