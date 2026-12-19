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
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	"github.com/pzaino/thecrowler/v2/pkg/browser"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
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

	t.Run("unreachable policy is ignored", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(&robotsPolicy{origin: "https://example.test", state: robotsPolicyUnreachable, fetchedAt: time.Now()})
		allowed, reason := ctx.robotsDecision("https://example.test/page")
		if !allowed || reason != robotsReasonUnreachable {
			t.Fatalf("allowed=%v reason=%q, want ignored unreachable policy", allowed, reason)
		}
	})

	t.Run("invalid internal policy state is refused", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.setRobotsPolicy(&robotsPolicy{origin: "https://example.test", state: robotsPolicyState(99), fetchedAt: time.Now()})
		allowed, reason := ctx.robotsDecision("https://example.test/page")
		if allowed || reason != robotsReasonInvalidPolicyState {
			t.Fatalf("allowed=%v reason=%q, want invalid-state refusal", allowed, reason)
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
			name:      "205 reset content",
			outcome:   robotsFetchOutcome{captured: true, status: 205},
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
			name:      "401 unavailable",
			outcome:   robotsFetchOutcome{captured: true, status: 401},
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
			name:      "500 ignored",
			outcome:   robotsFetchOutcome{captured: true, status: 500},
			wantState: robotsPolicyUnreachable,
		},
		{
			name:      "503 ignored",
			outcome:   robotsFetchOutcome{captured: true, status: 503},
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
			if tc.wantState == robotsPolicyUnreachable {
				if !policy.allowsRequestTarget("/anything") {
					t.Error("an unavailable policy must apply no request-target restrictions")
				}
				ctx := newRobotsTestContext(true, "https://example.test/seed")
				ctx.setRobotsPolicy(policy)
				if allowed, reason := ctx.robotsDecision("https://example.test/anything"); !allowed || reason != robotsReasonUnreachable {
					t.Errorf("unavailable policy must be ignored at admission: allowed=%v reason=%q", allowed, reason)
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

func robotsRequestEvent(t *testing.T, requestID, frameID, loaderID, resourceType, rawURL string, redirect bool) log.Message {
	t.Helper()
	params := map[string]interface{}{
		"requestId": requestID,
		"frameId":   frameID,
		"loaderId":  loaderID,
		"type":      resourceType,
		"request":   map[string]interface{}{"url": rawURL},
	}
	if redirect {
		params["redirectResponse"] = map[string]interface{}{"status": float64(302)}
	}
	return robotsLogEntry(t, "Network.requestWillBeSent", params)
}

func robotsResponseEvent(t *testing.T, requestID, frameID, loaderID, resourceType, rawURL string, status float64) log.Message {
	t.Helper()
	params := map[string]interface{}{
		"requestId": requestID,
		"frameId":   frameID,
		"loaderId":  loaderID,
		"type":      resourceType,
		"response":  map[string]interface{}{"url": rawURL, "status": status},
	}
	return robotsLogEntry(t, "Network.responseReceived", params)
}

func TestExtractRobotsNavigationResponse(t *testing.T) {
	const policyURL = "https://example.test/robots.txt"
	const mainFrame = "FRAME-MAIN"
	const mainLoader = "LOADER-MAIN"

	t.Run("main document survives later XHR", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 200),
			robotsRequestEvent(t, "2", mainFrame, mainLoader, "XHR", policyURL, false),
			robotsResponseEvent(t, "2", mainFrame, mainLoader, "XHR", policyURL, 500),
		}
		response, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader)
		if !ok || response.status != 200 || response.requestID != "1" {
			t.Fatalf("response = %+v ok=%v", response, ok)
		}
	})

	t.Run("iframe document cannot replace main document", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 200),
			robotsRequestEvent(t, "2", "FRAME-CHILD", "LOADER-CHILD", "Document", policyURL, false),
			robotsResponseEvent(t, "2", "FRAME-CHILD", "LOADER-CHILD", "Document", policyURL, 404),
		}
		response, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader)
		if !ok || response.status != 200 || response.requestID != "1" {
			t.Fatalf("iframe replaced main document: %+v ok=%v", response, ok)
		}
	})

	t.Run("stale previous attempt is ignored", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "old", mainFrame, "LOADER-OLD", "Document", policyURL, false),
			robotsResponseEvent(t, "old", mainFrame, "LOADER-OLD", "Document", policyURL, 200),
			robotsRequestEvent(t, "new", mainFrame, mainLoader, "Document", policyURL, false),
		}
		if _, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader); ok {
			t.Fatal("a stale successful response must not be reused")
		}
	})

	t.Run("redirect chain", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 301),
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", "https://cdn.example.test/policy.txt", true),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", "https://cdn.example.test/policy.txt", 200),
		}
		response, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader)
		if !ok || response.status != 200 || response.finalURL != "https://cdn.example.test/policy.txt" || response.redirects != 1 {
			t.Fatalf("response = %+v ok=%v", response, ok)
		}
	})

	t.Run("redirect back to original URL is counted", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", "https://example.test/hop", true),
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, true),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 200),
		}
		response, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader)
		if !ok || response.redirects != 2 {
			t.Fatalf("redirects = %d, want 2: %+v ok=%v", response.redirects, response, ok)
		}
	})

	t.Run("five and six observed redirects", func(t *testing.T) {
		build := func(hops int) []log.Message {
			entries := []log.Message{robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false)}
			for hop := 0; hop < hops; hop++ {
				entries = append(entries, robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL+"?hop="+strconv.Itoa(hop), true))
			}
			entries = append(entries, robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 200))
			return entries
		}
		for _, tc := range []struct {
			hops       int
			wantIgnore bool
		}{{5, false}, {6, true}} {
			response, ok := extractRobotsNavigationResponse(build(tc.hops), policyURL, mainFrame, mainLoader)
			if !ok || response.redirects != tc.hops {
				t.Fatalf("%d hops: response=%+v ok=%v", tc.hops, response, ok)
			}
			policy := buildRobotsPolicy("https://example.test", robotsFetchOutcome{
				captured: true, status: 200, redirects: response.redirects,
				body: []byte("User-agent: *\nDisallow: /private\n"),
			})
			ignored := policy.state == robotsPolicyUnreachable
			if ignored != tc.wantIgnore {
				t.Fatalf("%d hops: ignored=%v, want %v", tc.hops, ignored, tc.wantIgnore)
			}
		}
	})

	t.Run("redirect without final document", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", "https://cdn.example.test/policy.txt", true),
		}
		if _, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader); ok {
			t.Fatal("a chain without a final document response must not be accepted")
		}
	})

	t.Run("non-document response and malformed event", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			{Message: "not json"},
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "XHR", policyURL, 200),
		}
		if _, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader); ok {
			t.Fatal("a non-document response must not be accepted")
		}
	})

	t.Run("missing status and missing request id", func(t *testing.T) {
		missingStatus := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 0),
		}
		if _, ok := extractRobotsNavigationResponse(missingStatus, policyURL, mainFrame, mainLoader); ok {
			t.Fatal("a response without a status must not be accepted")
		}
		missingID := []log.Message{
			robotsRequestEvent(t, "", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "", mainFrame, mainLoader, "Document", policyURL, 200),
		}
		if _, ok := extractRobotsNavigationResponse(missingID, policyURL, mainFrame, mainLoader); ok {
			t.Fatal("a request without an identifier must not be accepted")
		}
	})

	t.Run("later script navigation in a new loader is ignored", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 200),
			robotsRequestEvent(t, "3", mainFrame, "LOADER-META", "Document", policyURL, false),
			robotsResponseEvent(t, "3", mainFrame, "LOADER-META", "Document", policyURL, 500),
		}
		response, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, mainLoader)
		if !ok || response.status != 200 {
			t.Fatalf("later navigation replaced policy response: %+v ok=%v", response, ok)
		}
	})

	t.Run("confirmed 404 differs from missing metadata", func(t *testing.T) {
		notFound := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, mainLoader, "Document", policyURL, 404),
		}
		response, ok := extractRobotsNavigationResponse(notFound, policyURL, mainFrame, mainLoader)
		if !ok || response.status != 404 {
			t.Fatalf("404 response = %+v ok=%v", response, ok)
		}
		policy := buildRobotsPolicy("https://example.test", robotsFetchOutcome{captured: true, status: response.status})
		if policy.state != robotsPolicyKnown {
			t.Fatal("a confirmed 404 must be a known empty policy")
		}
	})

	if _, ok := extractRobotsNavigationResponse(nil, policyURL, mainFrame, mainLoader); ok {
		t.Fatal("no events must not produce a response")
	}
	if _, ok := extractRobotsNavigationResponse(nil, policyURL, "", mainLoader); ok {
		t.Fatal("a missing frame identity must not produce a response")
	}

	t.Run("204 fallback requires a confirmed empty main-frame response", func(t *testing.T) {
		entries := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", policyURL, 204),
		}
		if _, ok := extractRobotsNavigationResponse(entries, policyURL, mainFrame, "LOADER-CURRENT"); ok {
			t.Fatal("strict correlation must reject a non-committed 204")
		}
		response, ok := extractRobotsEmptyResponseWithoutLoader(entries, policyURL, mainFrame)
		if !ok || response.status != 204 {
			t.Fatalf("204 fallback = %+v ok=%v", response, ok)
		}
		policy := buildRobotsPolicy("https://example.test", robotsFetchOutcome{captured: true, status: response.status})
		if policy.state != robotsPolicyKnown {
			t.Fatal("confirmed 204 must be a known empty policy")
		}

		// A response that could carry rules must not use the loader-less
		// fallback.
		nonEmpty := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", policyURL, false),
			robotsResponseEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", policyURL, 200),
		}
		if _, ok := extractRobotsEmptyResponseWithoutLoader(nonEmpty, policyURL, mainFrame); ok {
			t.Fatal("a 200 response must not use the 204 fallback")
		}

		iframe := []log.Message{
			robotsRequestEvent(t, "1", "FRAME-CHILD", "LOADER-CHILD", "Document", policyURL, false),
			robotsResponseEvent(t, "1", "FRAME-CHILD", "LOADER-CHILD", "Document", policyURL, 204),
		}
		if _, ok := extractRobotsEmptyResponseWithoutLoader(iframe, policyURL, mainFrame); ok {
			t.Fatal("an iframe 204 must not be used")
		}

		redirected := []log.Message{
			robotsRequestEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", policyURL, false),
			robotsRequestEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", "https://example.test/hop", true),
			robotsResponseEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", "https://example.test/hop", 302),
			robotsResponseEvent(t, "1", mainFrame, "LOADER-POLICY", "Document", policyURL, 204),
		}
		response, ok = extractRobotsEmptyResponseWithoutLoader(redirected, policyURL, mainFrame)
		if !ok || response.status != 204 || response.redirects != 1 {
			t.Fatalf("redirected 204 fallback = %+v ok=%v", response, ok)
		}
	})
	if !sameRobotsNavigationURL("https://EXAMPLE.test:443/robots.txt", "https://example.test/robots.txt") {
		t.Fatal("equivalent navigated URLs must compare equal")
	}
}

// frameTreeDriver fakes the narrow CDP surface used by currentRobotsMainFrame.
type frameTreeDriver struct {
	selenium.WebDriver
	result interface{}
	err    error
}

func (d *frameTreeDriver) ExecuteChromeDPCommand(string, map[string]interface{}) (interface{}, error) {
	return d.result, d.err
}

func TestCurrentRobotsMainFrame(t *testing.T) {
	driver := &frameTreeDriver{result: map[string]interface{}{
		"frameTree": map[string]interface{}{"frame": map[string]interface{}{"id": "frame-1", "loaderId": "loader-1"}},
	}}
	frameID, loaderID, err := currentRobotsMainFrame(driver, 0)
	if err != nil || frameID != "frame-1" || loaderID != "loader-1" {
		t.Fatalf("frame=%q loader=%q err=%v", frameID, loaderID, err)
	}

	if _, _, err := currentRobotsMainFrame(nil, 0); err == nil {
		t.Fatal("nil WebDriver must report an acquisition error")
	}
	if _, _, err := currentRobotsMainFrame(&frameTreeDriver{err: errors.New("cdp failure")}, 0); err == nil {
		t.Fatal("CDP failure must report an acquisition error")
	}
	if _, _, err := currentRobotsMainFrame(&frameTreeDriver{result: map[string]interface{}{}}, 0); err == nil {
		t.Fatal("missing frame tree must report an acquisition error")
	}
	if _, _, err := currentRobotsMainFrame(&frameTreeDriver{result: map[string]interface{}{
		"frameTree": map[string]interface{}{"frame": map[string]interface{}{"id": "frame-1"}},
	}}, 0); err == nil {
		t.Fatal("missing loader identity must report an acquisition error")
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

	t.Run("fetch error is ignored, cached and does not fail the crawl", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		calls := 0
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			calls++
			return robotsFetchOutcome{}, errors.New("simulated network failure")
		}
		for attempt := 0; attempt < 2; attempt++ {
			if err := ctx.ensureRobotsPolicy("test"); err != nil {
				t.Fatalf("ensure attempt %d must keep the crawl running: %v", attempt, err)
			}
		}
		if calls != 1 {
			t.Fatalf("fetch calls = %d, want 1 cached failure", calls)
		}
		policy, found := ctx.robotsPolicyForOrigin("https://example.test")
		if !found || policy.state != robotsPolicyUnreachable {
			t.Fatalf("cached policy = %+v found=%v, want diagnostic unreachable state", policy, found)
		}
		if allowed, reason := ctx.robotsDecision("https://example.test/anything"); !allowed || reason != robotsReasonUnreachable {
			t.Fatalf("ignored policy decision allowed=%v reason=%q", allowed, reason)
		}
		if ctx.Status.TotalErrors.Load() != 0 || ctx.Status.LastError != "" {
			t.Fatalf("ignored policy outcome recorded a source error: errors=%d last=%q",
				ctx.Status.TotalErrors.Load(), ctx.Status.LastError)
		}

		// A subsequent source collection has a fresh ProcessContext and can
		// acquire a usable policy again.
		next := newRobotsTestContext(true, seed)
		next.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{
				captured: true, status: 200,
				body: []byte("User-agent: *\nDisallow: /private\n"),
			}, nil
		}
		if err := next.ensureRobotsPolicy("next"); err != nil {
			t.Fatalf("next crawl ensure: %v", err)
		}
		if allowed, _ := next.robotsDecision("https://example.test/private"); allowed {
			t.Fatal("next crawl must acquire and enforce a fresh policy")
		}
	})

	t.Run("policy timeout is ignored while crawl remains active", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		crawlCtx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		ctx.crawlCtx = crawlCtx
		ctx.crawlCancel = cancel
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{}, fmt.Errorf("robots.txt request timeout: %w", context.DeadlineExceeded)
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("policy-local timeout must not fail crawl: %v", err)
		}
		policy, found := ctx.robotsPolicyForOrigin("https://example.test")
		if !found || policy.state != robotsPolicyUnreachable {
			t.Fatalf("policy = %+v found=%v, want cached ignored policy", policy, found)
		}
		if allowed, reason := ctx.robotsDecision("https://example.test/page"); !allowed || reason != robotsReasonUnreachable {
			t.Fatalf("timeout policy decision allowed=%v reason=%q", allowed, reason)
		}
	})

	t.Run("overall crawl deadline and abort still propagate", func(t *testing.T) {
		deadlineCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		t.Cleanup(cancel)
		ctx := newRobotsTestContext(true, seed)
		ctx.crawlCtx = deadlineCtx
		ctx.crawlCancel = cancel
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{}, context.DeadlineExceeded
		}
		if err := ctx.ensureRobotsPolicy("test"); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("overall deadline err = %v, want context.DeadlineExceeded", err)
		}
		if _, found := ctx.robotsPolicyForOrigin("https://example.test"); found {
			t.Fatal("lifecycle deadline must not cache a policy")
		}

		aborted := newRobotsTestContext(true, seed)
		abortCtx, abortCancel := context.WithCancel(context.Background())
		t.Cleanup(abortCancel)
		aborted.crawlCtx = abortCtx
		aborted.crawlCancel = abortCancel
		aborted.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			aborted.abortCrawl("timeout")
			return robotsFetchOutcome{}, errors.New("request interrupted by crawl abort")
		}
		if err := aborted.ensureRobotsPolicy("test"); err == nil {
			t.Fatal("an aborted crawl must propagate the acquisition error")
		}
		if _, found := aborted.robotsPolicyForOrigin("https://example.test"); found {
			t.Fatal("aborted crawl must not cache a policy")
		}
	})

	t.Run("missing browser metadata is ignored", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("missing metadata must not fail crawl: %v", err)
		}
		policy, found := ctx.robotsPolicyForOrigin("https://example.test")
		if !found || policy.state != robotsPolicyUnreachable {
			t.Fatalf("policy = %+v found=%v, want ignored unreachable outcome", policy, found)
		}
		if allowed, _ := ctx.robotsDecision("https://example.test/page"); !allowed {
			t.Fatal("missing browser metadata policy must be ignored at admission")
		}
	})

	t.Run("unusable oversized policy is ignored", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{
				captured: true, status: 200,
				body: []byte(strings.Repeat("x", robotsMaxDocumentBytes+10)),
			}, nil
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("unusable policy must not fail crawl: %v", err)
		}
		policy, found := ctx.robotsPolicyForOrigin("https://example.test")
		if !found || policy.state != robotsPolicyUnreachable {
			t.Fatalf("policy = %+v found=%v, want ignored unreachable outcome", policy, found)
		}
		if allowed, _ := ctx.robotsDecision("https://example.test/page"); !allowed {
			t.Fatal("unusable oversized policy must be ignored at admission")
		}
	})

	t.Run("returned VDI propagates without caching", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		ctx.VDIReturned = true
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{captured: true, status: 200}, nil
		}
		if err := ctx.ensureRobotsPolicy("test"); !errors.Is(err, errRobotsAcquisitionAborted) {
			t.Fatalf("returned VDI err = %v, want %v", err, errRobotsAcquisitionAborted)
		}
		if _, found := ctx.robotsPolicyForOrigin("https://example.test"); found {
			t.Fatal("returned VDI must not cache a policy")
		}
	})

	t.Run("quarantined session and uncertain navigation propagate", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			inject func(*ProcessContext) error
		}{
			{
				name: "uncertain navigation",
				inject: func(*ProcessContext) error {
					return fmt.Errorf("navigation outcome uncertain: %w", browser.ErrNavigationUncertain)
				},
			},
			{
				name: "quarantined session result",
				inject: func(ctx *ProcessContext) error {
					ctx.quarantineSession("session lost")
					return errors.New("simulated terminal browser failure")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ctx := newRobotsTestContext(true, seed)
				ctx.robotsFetch = func(ctx *ProcessContext, _ string, _ string) (robotsFetchOutcome, error) {
					return robotsFetchOutcome{}, tc.inject(ctx)
				}
				if err := ctx.ensureRobotsPolicy("test"); err == nil {
					t.Fatal("terminal session failure must propagate")
				}
				if _, found := ctx.robotsPolicyForOrigin("https://example.test"); found {
					t.Fatal("terminal session failure must not cache a policy")
				}
			})
		}
	})

	t.Run("ignored policy remains origin-scoped", func(t *testing.T) {
		ctx := newRobotsTestContext(true, seed)
		other := testRobotsPolicy(t, "User-agent: *\nDisallow: /private\n")
		other.origin = "https://other.example.test"
		ctx.setRobotsPolicy(other)
		ctx.robotsFetch = func(*ProcessContext, string, string) (robotsFetchOutcome, error) {
			return robotsFetchOutcome{}, errors.New("simulated network failure")
		}
		if err := ctx.ensureRobotsPolicy("test"); err != nil {
			t.Fatalf("ensure: %v", err)
		}
		if allowed, _ := ctx.robotsDecision("https://example.test/anything"); !allowed {
			t.Fatal("ignored policy must permit its own origin")
		}
		if allowed, _ := ctx.robotsDecision("https://other.example.test/private"); allowed {
			t.Fatal("ignored policy for one origin must not overwrite another origin's valid policy")
		}
		if allowed, reason := ctx.robotsDecision("https://unknown.example.test/anything"); allowed || reason != robotsReasonUnknownOrigin {
			t.Fatalf("unknown origin allowed=%v reason=%q, want refusal", allowed, reason)
		}
	})

	t.Run("cancellation, fence loss and aborted acquisition propagate", func(t *testing.T) {
		for _, injected := range []error{context.Canceled, errCrawlFenced, errCrawlTimeout, errRobotsAcquisitionAborted, errSessionQuarantined} {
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
		t.Fatal("a nil WebDriver must report an acquisition error")
	}
	if _, _, err := fetchRobotsResponseBody(nil, 0, ""); err == nil {
		t.Fatal("a missing request ID must report an acquisition error")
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

func TestRobotsEffectiveBrowserTarget(t *testing.T) {
	cases := []struct {
		name   string
		policy string
		target string
		want   bool
	}{
		{"plain allow", "User-agent: *\nDisallow: /private\n", "https://example.test/public", true},
		{"plain deny", "User-agent: *\nDisallow: /private\n", "https://example.test/private", false},
		{"literal dot segment", "User-agent: *\nDisallow: /private\n", "https://example.test/public/../private", false},
		{"encoded dot segment", "User-agent: *\nDisallow: /private\n", "https://example.test/public/%2e%2e/private", false},
		{"mixed encoded dot segment upper", "User-agent: *\nDisallow: /private\n", "https://example.test/public/.%2E/private", false},
		{"mixed encoded dot segment lower", "User-agent: *\nDisallow: /private\n", "https://example.test/public/%2e./private", false},
		{"dot segment returns to public", "User-agent: *\nDisallow: /private\n", "https://example.test/private/../public", true},
		{"single dot path", "User-agent: *\nDisallow: /a/b$\n", "https://example.test/a/./b", false},
		{"encoded single dot path", "User-agent: *\nDisallow: /a/b$\n", "https://example.test/a/%2e/b", false},
		{"repeated slash preserved", "User-agent: *\nDisallow: /a/b$\n", "https://example.test/a//b", true},
		{"escaped slash preserved", "User-agent: *\nDisallow: /a/b$\n", "https://example.test/a%2Fb", true},
		{"path case is distinct", "User-agent: *\nDisallow: /Case$\n", "https://example.test/Case", false},
		{"path case other spelling", "User-agent: *\nDisallow: /Case$\n", "https://example.test/case", true},
		{"directory trailing slash", "User-agent: *\nDisallow: /dir/$\n", "https://example.test/dir/", false},
		{"directory without trailing slash", "User-agent: *\nDisallow: /dir/$\n", "https://example.test/dir", true},
		{"query is not a path", "User-agent: *\nDisallow: /private\n", "https://example.test/a?next=/public/../private", true},
		{"literal backslash is a separator", "User-agent: *\nDisallow: /a/b$\n", `https://example.test/a\b`, false},
		{"encoded backslash is literal", "User-agent: *\nDisallow: /a/b$\n", "https://example.test/a%5Cb", true},
		{"dot after repeated slash", "User-agent: *\nDisallow: //b$\n", "https://example.test/a/..//b", false},
		{"three encoded dots are literal", "User-agent: *\nDisallow: /a/.../b$\n", "https://example.test/a/%2e%2e%2e/b", false},
		{"encoded slash blocks dot-segment collapse", "User-agent: *\nDisallow: /a/..%2Fb$\n", "https://example.test/a/..%2fb", false},
		{"encoded space", "User-agent: *\nDisallow: /space%20here$\n", "https://example.test/space%20here", false},
		{"malformed escape is refused", "User-agent: *\nDisallow: /private\n", "https://example.test/a%zz", false},
		{"control byte is refused", "User-agent: *\nDisallow: /private\n", "https://example.test/a\x01b", false},
		{"literal plus in query", "User-agent: *\nDisallow: /search?q=a+b$\n", "https://example.test/search?q=a+b", false},
		{"encoded plus in query", "User-agent: *\nDisallow: /search?q=a%2Bb$\n", "https://example.test/search?q=a%2Bb", false},
		{"literal plus does not match encoded plus", "User-agent: *\nDisallow: /search?q=a+b$\n", "https://example.test/search?q=a%2Bb", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newRobotsTestContext(true, "https://example.test/seed")
			ctx.setRobotsPolicy(testRobotsPolicy(t, tc.policy))
			allowed, reason := ctx.robotsDecision(tc.target)
			if allowed != tc.want {
				t.Fatalf("%s: allowed=%v (%s), want %v", tc.target, allowed, reason, tc.want)
			}
		})
	}
}

func TestRobotsHTTPClientTargetRepresentation(t *testing.T) {
	ctx := newRobotsTestContext(true, "https://example.test/seed")
	ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /private\n"))

	// net/http preserves dot segments in the request target; the browser
	// resolves them before requesting. The decision must follow each
	// representation rather than assuming they are identical.
	if allowed, reason := ctx.robotsDecisionFor("https://example.test/public/../private", robotsHTTPClientRequest); !allowed {
		t.Fatalf("HTTP client raw target should be allowed under /private: %s", reason)
	}
	if allowed, reason := ctx.robotsDecisionFor("https://example.test/private", robotsHTTPClientRequest); allowed {
		t.Fatalf("HTTP client denied target was allowed: %s", reason)
	}
	if allowed, reason := ctx.robotsDecision("https://example.test/public/../private"); allowed {
		t.Fatalf("browser target must resolve dot segments before evaluation: %s", reason)
	}
}

func TestRobotsExplicitEmptyQuerySeparator(t *testing.T) {
	ctx := newRobotsTestContext(true, "https://example.test/seed")
	ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /page?$\n"))

	cases := map[string]bool{
		"https://example.test/page?":     false,
		"https://example.test/page":      true,
		"https://example.test/page?x=1":  true,
		"https://example.test/page?#top": false,
	}
	for target, want := range cases {
		if allowed, reason := ctx.robotsDecision(target); allowed != want {
			t.Errorf("%s: allowed=%v (%s), want %v", target, allowed, reason, want)
		}
		// The HTTP metadata client must preserve the same request-target
		// distinction, even though it keeps dot segments raw.
		if allowed, reason := ctx.robotsDecisionFor(target, robotsHTTPClientRequest); allowed != want {
			t.Errorf("HTTP %s: allowed=%v (%s), want %v", target, allowed, reason, want)
		}
	}

	exactPath := newRobotsTestContext(true, "https://example.test/seed")
	exactPath.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /page$\n"))
	if allowed, _ := exactPath.robotsDecision("https://example.test/page"); allowed {
		t.Error("/page must be denied by /page$")
	}
	if allowed, _ := exactPath.robotsDecision("https://example.test/page?"); !allowed {
		t.Error("/page? must not match /page$")
	}
	if allowed, _ := exactPath.robotsDecision("https://example.test/page#fragment"); allowed {
		t.Error("the fragment must not change the /page target")
	}
}

func TestCompileRobotsRuleSpecificityIncludesSyntax(t *testing.T) {
	cases := map[string]int{
		"/private":    8,
		"/private$":   9,
		"/private*":   9,
		"/a/*b":       5,
		"/a/b":        4,
		"/literal%2A": 11,
		"/literal*":   9,
		"/a%62":       3,
		"/ab":         3,
		"/same$":      6,
	}
	for pattern, want := range cases {
		rule, ok := compileRobotsRule(pattern, true)
		if !ok {
			t.Fatalf("compileRobotsRule(%q) failed", pattern)
		}
		if rule.specificity != want {
			t.Errorf("specificity(%q) = %d, want %d", pattern, rule.specificity, want)
		}
	}
}

type bodyFetchDriver struct {
	selenium.WebDriver
	calls int
}

func (d *bodyFetchDriver) ExecuteChromeDPCommand(command string, _ map[string]interface{}) (interface{}, error) {
	d.calls++
	return nil, errors.New("CDP body unavailable")
}

func TestFetchRobotsResponseBodyRetriesLocally(t *testing.T) {
	driver := &bodyFetchDriver{}
	if _, _, err := fetchRobotsResponseBody(driver, 0, "request-1"); err == nil {
		t.Fatal("a failed body read must be an acquisition failure")
	}
	if driver.calls != 3 {
		t.Fatalf("body read attempts = %d, want 3", driver.calls)
	}
}

func TestRobotsBrowserQuerySerialization(t *testing.T) {
	cases := []struct {
		name   string
		policy string
		target string
		want   bool
	}{
		{"literal apostrophe", "User-agent: *\nDisallow: /search?q=%27$\n", "https://example.test/search?q='", false},
		{"encoded apostrophe", "User-agent: *\nDisallow: /search?q=%27$\n", "https://example.test/search?q=%27", false},
		{"double encoded apostrophe", "User-agent: *\nDisallow: /search?q=%27$\n", "https://example.test/search?q=%2527", true},
		{"plain query", "User-agent: *\nDisallow: /search?q=%27$\n", "https://example.test/search?q=plain", true},
		{"literal quote", "User-agent: *\nDisallow: /search?q=%22$\n", "https://example.test/search?q=\"", false},
		{"literal less-than", "User-agent: *\nDisallow: /search?q=%3C$\n", "https://example.test/search?q=<", false},
		{"literal greater-than", "User-agent: *\nDisallow: /search?q=%3E$\n", "https://example.test/search?q=>", false},
		{"literal space", "User-agent: *\nDisallow: /search?q=a%20b$\n", "https://example.test/search?q=a b", false},
		{"literal non-ascii", "User-agent: *\nDisallow: /search?q=%C3%A9$\n", "https://example.test/search?q=é", false},
		{"encoded non-ascii lowercase", "User-agent: *\nDisallow: /search?q=%C3%A9$\n", "https://example.test/search?q=%c3%a9", false},
		{"literal plus", "User-agent: *\nDisallow: /search?q=a%2Bb$\n", "https://example.test/search?q=a+b", true},
		{"encoded plus", "User-agent: *\nDisallow: /search?q=a%2Bb$\n", "https://example.test/search?q=a%2Bb", false},
		{"apostrophe with repeated key", "User-agent: *\nDisallow: /search?q=%27&q=1$\n", "https://example.test/search?q='&q=1", false},
		{"apostrophe with fragment", "User-agent: *\nDisallow: /search?q=%27$\n", "https://example.test/search?q='#fragment", false},
		{"encoded hash", "User-agent: *\nDisallow: /search?q=%23$\n", "https://example.test/search?q=%23", false},
		{"fragment only", "User-agent: *\nDisallow: /search?q=%23$\n", "https://example.test/search?q=#fragment", true},
		{"explicit empty query", "User-agent: *\nDisallow: /page?$\n", "https://example.test/page?", false},
		{"no query", "User-agent: *\nDisallow: /page?$\n", "https://example.test/page", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := newRobotsTestContext(true, "https://example.test/seed")
			ctx.setRobotsPolicy(testRobotsPolicy(t, tc.policy))
			if allowed, reason := ctx.robotsDecision(tc.target); allowed != tc.want {
				t.Fatalf("browser %s: allowed=%v (%s), want %v", tc.target, allowed, reason, tc.want)
			}
		})
	}

	// The browser conversion must not alter the path or normalize dot
	// segments in the query.
	ctx := newRobotsTestContext(true, "https://example.test/seed")
	ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /private\n"))
	if allowed, reason := ctx.robotsDecision("https://example.test/public/../private?q=/a/../b"); allowed {
		t.Fatalf("browser path was not resolved independently of the query: %s", reason)
	}
	queryPath := "https://example.test/a/../b?q=/x/../y"
	if target := robotsRequestTargetFor(mustURLForTest(t, queryPath), robotsBrowserRequest); !strings.Contains(target, "?q=/x/../y") {
		t.Fatalf("query dot segments were normalized: %q", target)
	}

	disabled := newRobotsTestContext(false, "https://example.test/seed")
	if allowed, _ := disabled.robotsDecision("https://example.test/search?q='"); !allowed {
		t.Fatal("disabled mode must not apply query serialization policy")
	}

	// CDP navigation correlation uses the same browser serialization.
	if !sameRobotsNavigationURL("https://example.test/p?q='", "https://example.test/p?q=%27") {
		t.Fatal("browser query serialization was not used for navigation correlation")
	}
	if sameRobotsNavigationURL("https://example.test/p?q=%2527", "https://example.test/p?q=%27") {
		t.Fatal("double-encoded query was equated with an encoded apostrophe")
	}
}

func TestRobotsHTTPQuerySerializationRemainsRaw(t *testing.T) {
	ctx := newRobotsTestContext(true, "https://example.test/seed")
	ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /search?q=%27$\n"))

	// net/http preserves a literal apostrophe in the request target; only the
	// encoded spelling matches the encoded REP pattern.
	if allowed, reason := ctx.robotsDecisionFor("https://example.test/search?q='", robotsHTTPClientRequest); !allowed {
		t.Fatalf("HTTP literal apostrophe should be allowed: %s", reason)
	}
	if allowed, reason := ctx.robotsDecisionFor("https://example.test/search?q=%27", robotsHTTPClientRequest); allowed {
		t.Fatalf("HTTP encoded apostrophe should be denied: %s", reason)
	}
	if allowed, reason := ctx.robotsDecisionFor("https://example.test/search?q=%2527", robotsHTTPClientRequest); !allowed {
		t.Fatalf("HTTP double-encoded apostrophe should be allowed: %s", reason)
	}
}

func mustURLForTest(t *testing.T, raw string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", raw, err)
	}
	return parsed
}
