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
	"strings"
	"time"

	"github.com/go-auxiliaries/selenium/log"

	cmn "github.com/pzaino/thecrowler/pkg/common"
	"github.com/pzaino/thecrowler/pkg/vdi"
)

// This file owns the source-local Robots Exclusion Protocol policy table and
// its acquisition lifecycle. Each policy is written once, before page workers
// start, and is immutable afterwards, so workers only need a read lock. The
// table is never shared between sources and is never persisted: a new crawl
// starts with no policy and acquires one again through its leased VDI.

const robotsMaxPolicyAge = 24 * time.Hour

var (
	// errRobotsDisallowed marks a target that the acquired policy denies.
	// Callers log it separately from transient navigation failures.
	errRobotsDisallowed = errors.New("target disallowed by robots.txt policy")
	// errRobotsDestinationUnresolved marks a link whose actual browser
	// destination could not be established when robots checking is enabled.
	errRobotsDestinationUnresolved = errors.New("robots.txt policy target could not be resolved")
	// errRobotsNoResponse marks a policy navigation that produced no usable
	// main-document status/body. It is treated as an unreachable policy.
	errRobotsNoResponse = errors.New("robots.txt response metadata is missing")
	// errRobotsAcquisitionAborted marks cancellation or session loss during
	// policy acquisition. It must stop the crawl, not become allow-all.
	errRobotsAcquisitionAborted = errors.New("robots.txt acquisition aborted")
)

type robotsPolicyState uint8

const (
	// robotsPolicyKnown means the origin was successfully evaluated, even if
	// the resulting rule set is empty.
	robotsPolicyKnown robotsPolicyState = iota
	// robotsPolicyUnreachable means the origin's policy could not be
	// retrieved or interpreted. RFC 9309 treats an undefined policy as a
	// complete disallow.
	robotsPolicyUnreachable
)

// robotsPolicy is the immutable outcome for one origin.
type robotsPolicy struct {
	origin    string
	state     robotsPolicyState
	rules     []robotsRule
	fetchedAt time.Time
}

// robotsFetchOutcome is the observable result of one policy navigation.
type robotsFetchOutcome struct {
	captured  bool
	status    int
	body      []byte
	finalURL  string
	redirects int
}

// robotsDecision reasons are stable machine-readable labels used in logs.
const (
	robotsReasonAllowed         = "robots_allowed"
	robotsReasonDisallowed      = "robots_disallowed"
	robotsReasonUnknownOrigin   = "robots_policy_unknown_origin"
	robotsReasonUnreachable     = "robots_policy_unreachable"
	robotsReasonExpired         = "robots_policy_expired"
	robotsReasonNotApplicable   = "robots_not_applicable"
	robotsReasonInvalidTarget   = "robots_invalid_target"
	robotsReasonCheckingOff     = "robots_checking_disabled"
	robotsReasonOriginNotParsed = "robots_origin_unparseable"
)

// urlLoadPurpose tells the shared navigation path whether it is loading a
// normal page or the policy document. The policy resource reuses the normal
// browser preparation, retry loop, delay and response collection while
// suppressing page-only processing.
type urlLoadPurpose uint8

const (
	urlPurposePage urlLoadPurpose = iota
	urlPurposeRobotsPolicy
)

func (ctx *ProcessContext) robotsCheckingEnabled() bool {
	return ctx != nil && ctx.config.Crawler.CheckForRobots
}

// robotsScopeApplies reports whether this crawl is an HTTP(S) browser-backed
// source. The feature is deliberately scoped to that family: FTP, email,
// network-only and other sources keep their existing behaviour even when the
// global opt-in is enabled.
func (ctx *ProcessContext) robotsScopeApplies() bool {
	if ctx == nil || ctx.source == nil {
		return false
	}
	raw := strings.TrimSpace(ctx.source.URL)
	if len(raw) >= 7 && strings.EqualFold(raw[:7], "http://") {
		return true
	}
	if len(raw) >= 8 && strings.EqualFold(raw[:8], "https://") {
		return true
	}
	return false
}

// robotsDecision performs a read-only local policy evaluation. It performs no
// browser, network, database or locking work beyond the policy table read.
func (ctx *ProcessContext) robotsDecision(rawURL string) (bool, string) {
	if !ctx.robotsCheckingEnabled() {
		return true, robotsReasonCheckingOff
	}
	if !ctx.robotsScopeApplies() {
		return true, robotsReasonNotApplicable
	}

	target := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(target)
	if err != nil {
		return false, robotsReasonInvalidTarget
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
	case "":
		// A destination that cannot be established is refused conservatively
		// while robots checking is enabled.
		return false, robotsReasonInvalidTarget
	default:
		// FTP, mail, network-only and other source families are outside the
		// HTTP(S) scope of this feature and keep their existing behaviour.
		return true, robotsReasonNotApplicable
	}

	origin, _, ok := robotsOriginForURL(parsed)
	if !ok {
		return false, robotsReasonOriginNotParsed
	}

	policy, found := ctx.robotsPolicyForOrigin(origin)
	if !found {
		return false, robotsReasonUnknownOrigin
	}
	if policy.state != robotsPolicyKnown {
		return false, robotsReasonUnreachable
	}
	if time.Since(policy.fetchedAt) > robotsMaxPolicyAge {
		return false, robotsReasonExpired
	}

	requestTarget := robotsRequestTarget(parsed)
	if policy.allowsRequestTarget(requestTarget) {
		return true, robotsReasonAllowed
	}
	return false, robotsReasonDisallowed
}

// allowsRequestTarget applies the compiled rules with RFC 9309 precedence: the
// most specific matching rule wins and an Allow rule wins an equivalent tie.
// No match means allowed. /robots.txt is implicitly allowed by REP; that does
// not bypass the operator's independent network controls.
func (policy *robotsPolicy) allowsRequestTarget(requestTarget string) bool {
	if policy == nil || policy.state != robotsPolicyKnown {
		return false
	}

	path := requestTarget
	if separator := strings.IndexByte(path, '?'); separator >= 0 {
		path = path[:separator]
	}
	if path == "/robots.txt" {
		return true
	}

	bestSpecificity := -1
	allowed := true
	for _, rule := range policy.rules {
		if !rule.matches(requestTarget) {
			continue
		}
		switch {
		case rule.specificity > bestSpecificity:
			bestSpecificity = rule.specificity
			allowed = rule.allow
		case rule.specificity == bestSpecificity && rule.allow && !allowed:
			allowed = true
		}
	}
	return allowed
}

func (ctx *ProcessContext) robotsPolicyForOrigin(origin string) (*robotsPolicy, bool) {
	if ctx == nil {
		return nil, false
	}
	ctx.robotsMu.RLock()
	defer ctx.robotsMu.RUnlock()
	policy, found := ctx.robotsPolicies[origin]
	return policy, found
}

func (ctx *ProcessContext) setRobotsPolicy(policy *robotsPolicy) {
	if ctx == nil || policy == nil {
		return
	}
	ctx.robotsMu.Lock()
	defer ctx.robotsMu.Unlock()
	if ctx.robotsPolicies == nil {
		ctx.robotsPolicies = make(map[string]*robotsPolicy)
	}
	ctx.robotsPolicies[policy.origin] = policy
}

// ensureRobotsPolicy acquires and installs the seed origin's policy before the
// first target navigation. It reuses the already leased VDI and the shared
// navigation path, and it is idempotent for the crawl (including empty and
// unreachable outcomes).
func (ctx *ProcessContext) ensureRobotsPolicy(wid string) error {
	if !ctx.robotsCheckingEnabled() || ctx.source == nil {
		return nil
	}

	parsed, err := url.Parse(strings.TrimSpace(ctx.source.URL))
	if err != nil {
		return nil
	}
	origin, robotsURL, ok := robotsOriginForURL(parsed)
	if !ok {
		// FTP, mail, network-only and invalid origins keep their existing
		// behaviour; robots policy is an HTTP(S) feature.
		return nil
	}
	if _, exists := ctx.robotsPolicyForOrigin(origin); exists {
		return nil
	}

	outcome, fetchErr := ctx.fetchRobotsOutcome(wid, robotsURL)
	if fetchErr != nil {
		if ctx.crawlAborted() || errors.Is(fetchErr, errCrawlFenced) ||
			errors.Is(fetchErr, context.Canceled) || errors.Is(fetchErr, context.DeadlineExceeded) ||
			errors.Is(fetchErr, errRobotsAcquisitionAborted) {
			return fetchErr
		}
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Robots] %s: robots.txt acquisition failed for %s: %v; denying this origin for the crawl",
			wid, origin, fetchErr)
		ctx.setRobotsPolicy(&robotsPolicy{
			origin:    origin,
			state:     robotsPolicyUnreachable,
			fetchedAt: time.Now(),
		})
		return nil
	}

	policy := buildRobotsPolicy(origin, outcome)
	ctx.setRobotsPolicy(policy)
	cmn.DebugMsg(cmn.DbgLvlDebug2,
		"[DEBUG-Robots] %s: installed robots policy for %s (state=%d rules=%d)",
		wid, origin, policy.state, len(policy.rules))
	return nil
}

// fetchRobotsOutcome performs exactly one logical policy navigation through
// the shared getURLContent lifecycle. The test seam is nil in production.
func (ctx *ProcessContext) fetchRobotsOutcome(wid, robotsURL string) (robotsFetchOutcome, error) {
	if ctx.robotsFetch != nil {
		return ctx.robotsFetch(ctx, wid, robotsURL)
	}
	if ctx.wd == nil {
		return robotsFetchOutcome{}, errRobotsNoResponse
	}

	ctx.robotsFetched = robotsFetchOutcome{}
	defer func() {
		ctx.robotsFetched = robotsFetchOutcome{}
		// Policy-navigation events must not leak into the first target page's
		// XHR, cookie or performance collection.
		ctx.clearPerformanceLogs()
	}()

	if _, _, err := getURLContent(robotsURL, ctx.wd, 1, ctx, wid, urlPurposeRobotsPolicy); err != nil {
		return robotsFetchOutcome{}, err
	}
	if ctx.VDIReturned {
		return robotsFetchOutcome{}, errRobotsAcquisitionAborted
	}
	return ctx.robotsFetched, nil
}

// buildRobotsPolicy maps one acquisition outcome to the documented result
// semantics. Only an evaluated origin can allow by default.
func buildRobotsPolicy(origin string, outcome robotsFetchOutcome) *robotsPolicy {
	policy := &robotsPolicy{origin: origin, fetchedAt: time.Now()}

	if !outcome.captured || outcome.redirects > robotsMaxRedirects {
		policy.state = robotsPolicyUnreachable
		return policy
	}

	switch {
	case outcome.status >= 200 && outcome.status <= 299:
		rules, err := parseRobotsDocument(outcome.body, robotsProductToken)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Robots] robots.txt for %s could not be applied: %v; denying this origin for the crawl",
				origin, err)
			policy.state = robotsPolicyUnreachable
			return policy
		}
		policy.state = robotsPolicyKnown
		policy.rules = rules
		return policy
	case outcome.status == 429:
		// Conservative product choice: a rate-limited policy is not evidence
		// that the origin permits traversal. The normal crawl retry/timing
		// policy applies; no separate retry scheduler is introduced.
		policy.state = robotsPolicyUnreachable
		return policy
	case outcome.status >= 400 && outcome.status <= 499:
		// RFC 9309 section 2.3.1.3: an unavailable file permits access.
		policy.state = robotsPolicyKnown
		return policy
	default:
		// 5xx, unexpected 3xx, 1xx and any other status are undefined and
		// therefore deny for this crawl.
		policy.state = robotsPolicyUnreachable
		return policy
	}
}

// captureRobotsPolicyDocument collects the main-document status and body of
// the policy navigation from the same CDP network events used elsewhere. It
// never issues a second request and never trusts an unrelated document.
func (ctx *ProcessContext) captureRobotsPolicyDocument(requestedURL string) {
	outcome := robotsFetchOutcome{}

	// Make sure the events produced by this navigation are available. The
	// shared navigation path cleared the buffer before navigating.
	if err := ingestPerformanceLogs(ctx); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] reading browser network events: %v", err)
		ctx.robotsFetched = outcome
		return
	}
	logs, ok := ctx.performanceLogSnapshot()
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] no browser network events for %s", requestedURL)
		ctx.robotsFetched = outcome
		return
	}

	response, ok := extractRobotsNavigationResponse(logs, requestedURL)
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] no main-document response for %s", requestedURL)
		ctx.robotsFetched = outcome
		return
	}

	outcome.captured = true
	outcome.status = response.status
	outcome.finalURL = response.finalURL
	outcome.redirects = response.redirects

	if outcome.status >= 200 && outcome.status <= 299 && outcome.status != 204 && outcome.status != 205 {
		body, isBase64, bodyErr := fetchRobotsResponseBody(ctx.wd, getCDPDelay(ctx.config), response.requestID)
		if bodyErr != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] reading robots.txt body: %v", bodyErr)
			outcome.captured = false
			ctx.robotsFetched = outcome
			return
		}
		decoded, decodeErr := decodeRobotsBody(body, isBase64)
		if decodeErr != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] decoding robots.txt body: %v", decodeErr)
			outcome.captured = false
			ctx.robotsFetched = outcome
			return
		}
		if len(decoded) > robotsMaxDocumentBytes {
			decoded = truncateRobotsDocument(decoded, robotsMaxDocumentBytes)
			if len(decoded) == 0 {
				// An oversized single line cannot be interpreted as a
				// complete directive; do not turn it into allow-all.
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-Robots] robots.txt for %s has no complete line within the parse limit", requestedURL)
				outcome.captured = false
				ctx.robotsFetched = outcome
				return
			}
		}
		outcome.body = decoded
	}

	ctx.robotsFetched = outcome
}

// fetchRobotsResponseBody retrieves the body for the already completed policy
// request. It retries only the local CDP body read; it never navigates again.
func fetchRobotsResponseBody(wd vdi.WebDriver, cdpDelay int, requestID string) (string, bool, error) {
	if strings.TrimSpace(requestID) == "" {
		return "", false, errRobotsNoResponse
	}
	if wd == nil {
		return "", false, errRobotsNoResponse
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		body, isBase64, err := vdi.GetResponseBody(wd, cdpDelay, requestID)
		if err == nil {
			return body, isBase64, nil
		}
		lastErr = err
		time.Sleep(100 * time.Millisecond)
	}
	if lastErr == nil {
		lastErr = errRobotsNoResponse
	}
	return "", false, lastErr
}

func decodeRobotsBody(body string, isBase64 bool) ([]byte, error) {
	if !isBase64 {
		return []byte(body), nil
	}
	decoded, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, err
	}
	return decoded, nil
}

// robotsNavigationResponse is the selected main-document response of one
// policy navigation.
type robotsNavigationResponse struct {
	requestID string
	status    int
	finalURL  string
	redirects int
}

// extractRobotsNavigationResponse selects the latest main-document response
// for the latest navigation whose request URL is the policy resource. Redirect
// hops reuse the request ID; taking the last response keeps the final document
// and ignores iframes, background requests and earlier retry attempts.
func extractRobotsNavigationResponse(entries []log.Message, requestedURL string) (robotsNavigationResponse, bool) {
	type navigationState struct {
		status int
		url    string
	}
	requestIDs := make(map[string]bool)
	var latestRequestID string
	redirects := make(map[string]int)
	responses := make(map[string]navigationState)

	for _, entry := range entries {
		var wrapper struct {
			Message struct {
				Method string `json:"method"`
				Params struct {
					RequestID string `json:"requestId"`
					Type      string `json:"type"`
					Request   struct {
						URL string `json:"url"`
					} `json:"request"`
					Response struct {
						URL    string  `json:"url"`
						Status float64 `json:"status"`
					} `json:"response"`
					RedirectResponse json.RawMessage `json:"redirectResponse"`
				} `json:"params"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(entry.Message), &wrapper); err != nil {
			continue
		}
		params := wrapper.Message.Params
		switch wrapper.Message.Method {
		case "Network.requestWillBeSent":
			if sameRobotsNavigationURL(params.Request.URL, requestedURL) {
				requestIDs[params.RequestID] = true
				latestRequestID = params.RequestID
				continue
			}
			if requestIDs[params.RequestID] && len(params.RedirectResponse) > 0 {
				redirects[params.RequestID]++
			}
		case "Network.responseReceived":
			if !requestIDs[params.RequestID] {
				continue
			}
			if params.Type != "" && !strings.EqualFold(params.Type, "Document") {
				continue
			}
			if params.Response.Status <= 0 {
				continue
			}
			responses[params.RequestID] = navigationState{
				status: int(params.Response.Status),
				url:    params.Response.URL,
			}
		}
	}

	if latestRequestID == "" {
		return robotsNavigationResponse{}, false
	}
	state, ok := responses[latestRequestID]
	if !ok {
		return robotsNavigationResponse{}, false
	}
	return robotsNavigationResponse{
		requestID: latestRequestID,
		status:    state.status,
		finalURL:  state.url,
		redirects: redirects[latestRequestID],
	}, true
}

// robotsOriginForURL returns the normalized origin key and the lowercase root
// /robots.txt URL. Userinfo, path, query and fragment are deliberately
// discarded. Only HTTP(S) origins are supported.
func robotsOriginForURL(parsed *url.URL) (origin string, robotsURL string, ok bool) {
	if parsed == nil {
		return "", "", false
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", "", false
	}
	port := parsed.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	authority := host
	if port != "" {
		authority += ":" + port
	}
	origin = scheme + "://" + authority
	return origin, origin + "/robots.txt", true
}

// robotsRequestTarget builds the canonical comparison target from the URL
// path and query. The fragment is never part of an HTTP request target.
func robotsRequestTarget(parsed *url.URL) string {
	if parsed == nil {
		return ""
	}
	path := parsed.EscapedPath()
	if path == "" {
		path = "/"
	}
	target := path
	if parsed.RawQuery != "" {
		target += "?" + parsed.RawQuery
	}
	return canonicalizeRobotsOctets(target)
}

func sameRobotsNavigationURL(left, right string) bool {
	leftCanonical, leftOK := canonicalNavigatedURL(left)
	rightCanonical, rightOK := canonicalNavigatedURL(right)
	if !leftOK || !rightOK {
		return strings.TrimSpace(left) == strings.TrimSpace(right)
	}
	return leftCanonical == rightCanonical
}

func canonicalNavigatedURL(rawURL string) (string, bool) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed == nil {
		return "", false
	}
	origin, _, ok := robotsOriginForURL(parsed)
	if !ok {
		return "", false
	}
	return origin + robotsRequestTarget(parsed), true
}

// guardRobotsDestination is the small pre-navigation check for link paths that
// resolve their destination in the browser (human and right-click modes).
func (ctx *ProcessContext) guardRobotsDestination(destination string) error {
	if !ctx.robotsCheckingEnabled() {
		return nil
	}
	destination = strings.TrimSpace(destination)
	if destination == "" {
		return fmt.Errorf("%w: empty destination", errRobotsDestinationUnresolved)
	}
	if allowed, reason := ctx.robotsDecision(destination); !allowed {
		return fmt.Errorf("%w: %s (%s)", errRobotsDisallowed, destination, reason)
	}
	return nil
}

// resolveLinkElementDestination returns the browser-resolved href of an
// already located link element. The DOM property is authoritative (it applies
// relative resolution and <base>); the attribute is only a fallback.
func resolveLinkElementDestination(element vdi.WebElement, currentURL string) (string, error) {
	if element == nil {
		return "", errors.New("link element is nil")
	}
	if href, err := element.GetProperty("href"); err == nil {
		if resolved := strings.TrimSpace(href); resolved != "" {
			return resolved, nil
		}
	}
	href, err := element.GetAttribute("href")
	if err != nil {
		return "", err
	}
	href = strings.TrimSpace(href)
	if href == "" {
		return "", errors.New("link element has no href")
	}
	return resolveRobotsDestinationURL(currentURL, href)
}

// resolveRightClickDestination resolves the destination used by the
// right-click helper without navigating. It mirrors the selector used by that
// helper so the checked URL is the one the browser will open.
func resolveRightClickDestination(wd vdi.WebDriver, rawHref string) (string, error) {
	if wd == nil {
		return "", errors.New("WebDriver is nil")
	}
	script := `
		(function(href) {
			var link = document.querySelector('a[href="' + href + '"]');
			return link ? link.href : null;
		})(arguments[0]);
	`
	value, err := wd.ExecuteScript(script, []interface{}{rawHref})
	if err != nil {
		return "", err
	}
	resolved, ok := value.(string)
	if !ok || strings.TrimSpace(resolved) == "" {
		return "", errors.New("link destination is not available")
	}
	return resolved, nil
}

func resolveRobotsDestinationURL(baseURL, href string) (string, error) {
	parsedHref, err := url.Parse(href)
	if err != nil {
		return "", err
	}
	if parsedHref.IsAbs() {
		return parsedHref.String(), nil
	}
	parsedBase, err := url.Parse(baseURL)
	if err != nil {
		return "", err
	}
	return parsedBase.ResolveReference(parsedHref).String(), nil
}
