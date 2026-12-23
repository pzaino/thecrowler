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

	"github.com/pzaino/thecrowler/v2/pkg/browser"
	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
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
	// retrieved or interpreted. It is retained as a diagnostic state rather
	// than pretending the document was known; admission ignores the
	// unavailable policy (best-effort) instead of denying the crawl target.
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
	robotsReasonAllowed            = "robots_allowed"
	robotsReasonDisallowed         = "robots_disallowed"
	robotsReasonUnknownOrigin      = "robots_policy_unknown_origin"
	robotsReasonUnreachable        = "robots_policy_unreachable"
	robotsReasonExpired            = "robots_policy_expired"
	robotsReasonNotApplicable      = "robots_not_applicable"
	robotsReasonInvalidTarget      = "robots_invalid_target"
	robotsReasonCheckingOff        = "robots_checking_disabled"
	robotsReasonOriginNotParsed    = "robots_origin_unparseable"
	robotsReasonInvalidPolicyState = "robots_policy_invalid_state"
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

// robotsRequestRepresentation distinguishes the two clients that consult the
// local policy. A browser resolves dot segments and treats literal backslashes
// as separators for special URLs before it sends a request. The Go HTTP
// metadata client serializes the parsed URL through net/http and does not
// perform that browser path resolution. The policy must evaluate the target
// each client will actually request.
type robotsRequestRepresentation uint8

const (
	robotsBrowserRequest robotsRequestRepresentation = iota
	robotsHTTPClientRequest
)

// robotsDecision performs a read-only browser-representation evaluation. It
// performs no browser, network, database or locking work beyond the policy
// table read.
func (ctx *ProcessContext) robotsDecision(rawURL string) (bool, string) {
	return ctx.robotsDecisionFor(rawURL, robotsBrowserRequest)
}

// robotsDecisionFor performs a read-only local policy evaluation for a known
// request representation.
func (ctx *ProcessContext) robotsDecisionFor(rawURL string, representation robotsRequestRepresentation) (bool, string) {
	if !ctx.robotsCheckingEnabled() {
		return true, robotsReasonCheckingOff
	}
	if !ctx.robotsScopeApplies() {
		return true, robotsReasonNotApplicable
	}

	target := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(target)
	if err != nil || parsed == nil {
		return false, robotsReasonInvalidTarget
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Opaque != "" || hasRobotsControlByte(target) {
			return false, robotsReasonInvalidTarget
		}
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
	if policy == nil {
		return false, robotsReasonInvalidPolicyState
	}
	switch policy.state {
	case robotsPolicyKnown:
		// A successfully acquired policy remains authoritative, including
		// its existing expiration and rule precedence behaviour.
	case robotsPolicyUnreachable:
		// Acquisition or parsing failed. The cached unavailable policy is
		// deliberately ignored; collection continues under normal crawl
		// restrictions. The reason stays diagnostic rather than claiming a
		// known allow-all document.
		return true, robotsReasonUnreachable
	default:
		// Never make an unknown internal state permissive.
		return false, robotsReasonInvalidPolicyState
	}
	if time.Since(policy.fetchedAt) > robotsMaxPolicyAge {
		return false, robotsReasonExpired
	}

	requestTarget := robotsRequestTargetFor(parsed, representation)
	if policy.allowsRequestTarget(requestTarget) {
		return true, robotsReasonAllowed
	}
	return false, robotsReasonDisallowed
}

func hasRobotsControlByte(value string) bool {
	for index := 0; index < len(value); index++ {
		if value[index] < 0x20 || value[index] == 0x7F {
			return true
		}
	}
	return false
}

// allowsRequestTarget applies the compiled rules with RFC 9309 precedence: the
// most specific matching rule wins and an Allow rule wins an equivalent tie.
// No match means allowed. /robots.txt is implicitly allowed by REP; that does
// not bypass the operator's independent network controls. An unavailable
// policy is ignored and applies no restrictions; an invalid state refuses.
func (policy *robotsPolicy) allowsRequestTarget(requestTarget string) bool {
	if policy == nil {
		return false
	}
	switch policy.state {
	case robotsPolicyKnown:
		// Evaluate the compiled rule set below.
	case robotsPolicyUnreachable:
		// The unavailable policy is deliberately ignored; no robots.txt
		// restrictions are applied for this origin.
		return true
	default:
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
// navigation path. It is idempotent for the crawl, including empty and ignored
// outcomes, so a failed acquisition is not retried for every target page.
// Ordinary acquisition and parsing failures are cached as an ignored policy;
// only genuine crawl lifecycle failures are returned.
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
		if ctx.robotsAcquisitionMustAbort(fetchErr) {
			return fetchErr
		}
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Robots] %s: robots.txt unavailable for %s: %v; ignoring policy and continuing collection",
			wid, origin, fetchErr)
		ctx.setRobotsPolicy(&robotsPolicy{
			origin:    origin,
			state:     robotsPolicyUnreachable,
			fetchedAt: time.Now(),
		})
		return nil
	}

	// A completed navigation can still coincide with crawl cancellation,
	// quarantine or a returned VDI. Those lifecycle signals must not be
	// cached as an ordinary ignored policy.
	if err := ctx.checkCrawlFence(); err != nil {
		return err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return err
	}
	if ctx.VDIReturned {
		return errRobotsAcquisitionAborted
	}

	policy := buildRobotsPolicy(origin, outcome)
	ctx.setRobotsPolicy(policy)
	cmn.DebugMsg(cmn.DbgLvlDebug2,
		"[DEBUG-Robots] %s: installed robots policy for %s (state=%d rules=%d)",
		wid, origin, policy.state, len(policy.rules))
	return nil
}

// robotsAcquisitionMustAbort distinguishes actual crawl lifecycle failures
// from an ordinary optional robots.txt acquisition failure. A policy-local
// timeout (including context.DeadlineExceeded from the request itself) is
// ignored while the crawl context is still active; the overall crawl context
// cancellation or deadline is a lifecycle failure. Session quarantine and
// uncertain navigation preserve the existing termination/recovery path.
func (ctx *ProcessContext) robotsAcquisitionMustAbort(fetchErr error) bool {
	if fetchErr == nil {
		return false
	}
	if errors.Is(fetchErr, errCrawlFenced) ||
		errors.Is(fetchErr, errCrawlTimeout) ||
		errors.Is(fetchErr, errSessionQuarantined) ||
		errors.Is(fetchErr, browser.ErrNavigationUncertain) ||
		errors.Is(fetchErr, context.Canceled) ||
		errors.Is(fetchErr, errRobotsAcquisitionAborted) {
		return true
	}
	if ctx == nil {
		return false
	}
	return ctx.crawlAborted() || ctx.VDIReturned ||
		ctx.sessionIsQuarantined() || ctx.sessionHasUnsettledRemoteOperation()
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
		// XHR, cookie or performance collection. Clear local state first; only
		// drain WebDriver logs while the session is still safe to command.
		ctx.clearPerformanceLogs()
		if ctx.wd != nil && !ctx.sessionIsQuarantined() &&
			!ctx.sessionHasUnsettledRemoteOperation() && !ctx.crawlAborted() &&
			ctx.requireSessionCommand() == nil {
			_, _ = ctx.wd.Log(log.Performance)
		}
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
// semantics. Valid 2xx documents produce known rules; confirmed 4xx
// unavailable responses produce a known empty policy. Missing metadata,
// redirect-limit failures, 429, 5xx, other unusable responses and fatal parse
// errors remain diagnostic unreachable outcomes whose policy is ignored at
// admission so collection continues.
func buildRobotsPolicy(origin string, outcome robotsFetchOutcome) *robotsPolicy {
	policy := &robotsPolicy{origin: origin, fetchedAt: time.Now()}

	if !outcome.captured {
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Robots] robots.txt for %s could not be captured; ignoring policy and continuing collection",
			origin)
		policy.state = robotsPolicyUnreachable
		return policy
	}
	if outcome.redirects > robotsMaxRedirects {
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Robots] robots.txt for %s exceeded the redirect limit (%d); ignoring policy and continuing collection",
			origin, outcome.redirects)
		policy.state = robotsPolicyUnreachable
		return policy
	}

	switch {
	case outcome.status >= 200 && outcome.status <= 299:
		rules, err := parseRobotsDocument(outcome.body, robotsProductToken)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Robots] robots.txt could not be parsed for %s: %v; ignoring policy and continuing collection",
				origin, err)
			policy.state = robotsPolicyUnreachable
			return policy
		}
		policy.state = robotsPolicyKnown
		policy.rules = rules
		return policy
	case outcome.status == 429:
		// This is only a policy-acquisition outcome. Ignoring the policy does
		// not disable the normal target request rate-limit, retry or backoff
		// behaviour, and no separate retry scheduler is introduced.
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Robots] robots.txt for %s returned HTTP 429; ignoring policy and continuing collection",
			origin)
		policy.state = robotsPolicyUnreachable
		return policy
	case outcome.status >= 400 && outcome.status <= 499:
		// RFC 9309 section 2.3.1.3: an unavailable file permits access.
		policy.state = robotsPolicyKnown
		return policy
	default:
		// 5xx, unexpected 3xx, 1xx and any other status are unavailable
		// policy documents. The diagnostic state records the failure; target
		// admission ignores it and collection continues.
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Robots] robots.txt for %s returned unusable HTTP status %d; ignoring policy and continuing collection",
			origin, outcome.status)
		policy.state = robotsPolicyUnreachable
		return policy
	}
}

// captureRobotsPolicyDocument collects the main-document status and body of
// the policy navigation from the same CDP network events used elsewhere. It
// never issues a second request and never trusts an unrelated document.
func (ctx *ProcessContext) captureRobotsPolicyDocument(requestedURL string) {
	outcome := robotsFetchOutcome{}

	// Correlate the response with the current top-level frame and document
	// loader. A URL or Document type alone is ambiguous: subframes are also
	// documents, and script/meta navigations create new loaders. The existing
	// CDP command bridge supplies this identity without issuing an HTTP
	// request or changing the navigation.
	frameID, loaderID, frameErr := currentRobotsMainFrame(ctx.wd, getCDPDelay(ctx.config))
	if frameErr != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] reading the main frame identity: %v", frameErr)
		ctx.robotsFetched = outcome
		return
	}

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

	response, ok := extractRobotsNavigationResponse(logs, requestedURL, frameID, loaderID)
	if !ok {
		// A 204/205 response does not commit a new document, so the current
		// loader can differ from the policy request loader. Accept only a
		// confirmed empty 2xx response on the main frame; never fall back to a
		// loader-less match for a response that could carry rules.
		response, ok = extractRobotsEmptyResponseWithoutLoader(logs, requestedURL, frameID)
	}
	if !ok {
		cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Robots] no correlated main-document response for %s", requestedURL)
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
				// complete directive; record unavailable rather than a
				// successfully parsed known empty policy.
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

// currentRobotsMainFrame returns the top-level frame and current document
// loader through the existing CDP bridge. The loader identifies the navigation
// attempt, while the frame excludes documents loaded by subframes.
func currentRobotsMainFrame(wd vdi.WebDriver, cdpDelay int) (frameID, loaderID string, err error) {
	if wd == nil {
		return "", "", errRobotsNoResponse
	}
	raw, err := vdi.ExecuteCDPCommand(wd, cdpDelay, "Page.getFrameTree", nil)
	if err != nil {
		return "", "", err
	}
	payload, ok := raw.(map[string]interface{})
	if !ok {
		return "", "", errors.New("frame tree payload is not an object")
	}
	tree, ok := payload["frameTree"].(map[string]interface{})
	if !ok {
		return "", "", errors.New("frame tree is missing")
	}
	frame, ok := tree["frame"].(map[string]interface{})
	if !ok {
		return "", "", errors.New("main frame is missing")
	}
	frameID, _ = frame["id"].(string)
	loaderID, _ = frame["loaderId"].(string)
	if strings.TrimSpace(frameID) == "" || strings.TrimSpace(loaderID) == "" {
		return "", "", errors.New("main frame identity is incomplete")
	}
	return frameID, loaderID, nil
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

// extractRobotsNavigationResponse selects the main-document response for the
// navigation attempt identified by frameID and loaderID. Redirect hops reuse
// the request ID and the loader, so the final response and every hop are
// correlated without accepting an iframe, XHR, stale attempt or later
// script/meta navigation.
func extractRobotsNavigationResponse(entries []log.Message, requestedURL, frameID, loaderID string) (robotsNavigationResponse, bool) {
	if strings.TrimSpace(frameID) == "" || strings.TrimSpace(loaderID) == "" {
		return robotsNavigationResponse{}, false
	}

	chainRequestID := ""
	chainFound := false
	redirects := 0
	status := 0
	finalURL := ""

	for _, entry := range entries {
		var wrapper struct {
			Message struct {
				Method string `json:"method"`
				Params struct {
					RequestID string `json:"requestId"`
					FrameID   string `json:"frameId"`
					LoaderID  string `json:"loaderId"`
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
		if params.FrameID != frameID || params.LoaderID != loaderID {
			continue
		}

		switch wrapper.Message.Method {
		case "Network.requestWillBeSent":
			if params.Type != "" && !strings.EqualFold(params.Type, "Document") {
				continue
			}
			if !chainFound {
				if !sameRobotsNavigationURL(params.Request.URL, requestedURL) {
					continue
				}
				if strings.TrimSpace(params.RequestID) == "" {
					return robotsNavigationResponse{}, false
				}
				chainFound = true
				chainRequestID = params.RequestID
				continue
			}
			if params.RequestID != chainRequestID {
				continue
			}
			if len(params.RedirectResponse) > 0 {
				redirects++
			}
		case "Network.responseReceived":
			if !chainFound || params.RequestID != chainRequestID {
				continue
			}
			if params.Type != "" && !strings.EqualFold(params.Type, "Document") {
				continue
			}
			if params.Response.Status <= 0 {
				continue
			}
			status = int(params.Response.Status)
			finalURL = params.Response.URL
		}
	}

	if !chainFound || status <= 0 {
		return robotsNavigationResponse{}, false
	}
	return robotsNavigationResponse{
		requestID: chainRequestID,
		status:    status,
		finalURL:  finalURL,
		redirects: redirects,
	}, true
}

// extractRobotsEmptyResponseWithoutLoader is the narrow fallback for 204/205
// policy responses, which do not commit a document and therefore leave the
// top-level frame at its previous loader. It accepts only a main-frame
// Document response with an empty successful status, after clearing the log
// buffer for the current attempt elsewhere.
func extractRobotsEmptyResponseWithoutLoader(entries []log.Message, requestedURL, frameID string) (robotsNavigationResponse, bool) {
	if strings.TrimSpace(frameID) == "" {
		return robotsNavigationResponse{}, false
	}

	chainRequestID := ""
	chainFound := false
	redirects := 0
	status := 0
	finalURL := ""

	for _, entry := range entries {
		var wrapper struct {
			Message struct {
				Method string `json:"method"`
				Params struct {
					RequestID string `json:"requestId"`
					FrameID   string `json:"frameId"`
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
		if params.FrameID != frameID {
			continue
		}
		switch wrapper.Message.Method {
		case "Network.requestWillBeSent":
			if params.Type != "" && !strings.EqualFold(params.Type, "Document") {
				continue
			}
			if !chainFound {
				if !sameRobotsNavigationURL(params.Request.URL, requestedURL) {
					continue
				}
				if strings.TrimSpace(params.RequestID) == "" {
					return robotsNavigationResponse{}, false
				}
				chainFound = true
				chainRequestID = params.RequestID
				continue
			}
			if params.RequestID != chainRequestID {
				continue
			}
			if len(params.RedirectResponse) > 0 {
				redirects++
			}
		case "Network.responseReceived":
			if !chainFound || params.RequestID != chainRequestID {
				continue
			}
			if params.Type != "" && !strings.EqualFold(params.Type, "Document") {
				continue
			}
			status = int(params.Response.Status)
			finalURL = params.Response.URL
		}
	}

	if !chainFound || (status != 204 && status != 205) {
		return robotsNavigationResponse{}, false
	}
	return robotsNavigationResponse{
		requestID: chainRequestID,
		status:    status,
		finalURL:  finalURL,
		redirects: redirects,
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

// robotsRequestTarget builds the canonical browser comparison target from the
// URL path and query. The fragment is never part of an HTTP request target.
func robotsRequestTarget(parsed *url.URL) string {
	return robotsRequestTargetFor(parsed, robotsBrowserRequest)
}

// robotsRequestTargetFor builds the canonical comparison target for the
// selected request representation. The query is preserved verbatim, including
// the explicit empty-query separator (ForceQuery).
func robotsRequestTargetFor(parsed *url.URL, representation robotsRequestRepresentation) string {
	if parsed == nil {
		return ""
	}

	var path string
	if representation == robotsBrowserRequest {
		path = resolveBrowserRequestPath(parsed)
	} else {
		path = parsed.EscapedPath()
	}
	if path == "" {
		path = "/"
	}

	target := path
	query := parsed.RawQuery
	if representation == robotsBrowserRequest {
		query = serializeBrowserQuery(query)
	}
	if query != "" || parsed.ForceQuery {
		target += "?" + query
	}
	return canonicalizeRobotsOctets(target)
}

// serializeBrowserQuery applies the WHATWG special-query percent-encode set to
// a URL query for the browser representation. Go preserves literal apostrophes,
// quotes, angle brackets, hash marks and non-ASCII bytes in RawQuery, while an
// HTTP(S) browser serializes them as percent escapes. Existing valid escapes
// are kept byte-for-byte so %27 and %2527 remain distinct. The common REP
// comparison encoding runs after this helper.
func serializeBrowserQuery(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	const upperHex = "0123456789ABCDEF"
	var builder strings.Builder
	builder.Grow(len(rawQuery))
	for index := 0; index < len(rawQuery); index++ {
		current := rawQuery[index]
		if current == '%' && index+2 < len(rawQuery) {
			_, highOK := robotsHexValue(rawQuery[index+1])
			_, lowOK := robotsHexValue(rawQuery[index+2])
			if highOK && lowOK {
				builder.WriteString(rawQuery[index : index+3])
				index += 2
				continue
			}
		}
		if browserQueryOctetNeedsEncoding(current) {
			builder.WriteByte('%')
			builder.WriteByte(upperHex[current>>4])
			builder.WriteByte(upperHex[current&0x0F])
			continue
		}
		builder.WriteByte(current)
	}
	return builder.String()
}

func browserQueryOctetNeedsEncoding(value byte) bool {
	// WHATWG special-query percent-encode set: C0 controls, space, double
	// quote, hash, less-than, greater-than, bytes above ASCII ~, and the
	// apostrophe added for special URLs.
	return value <= 0x20 || value == '"' || value == '#' || value == '<' ||
		value == '>' || value == '\'' || value >= 0x7F
}

// resolveBrowserRequestPath returns the path a Chromium-family browser
// serializes for an HTTP(S) URL. Literal backslashes are path separators for
// special URLs, and single/double dot segments (including percent-encoded
// forms) are resolved before the request. Other escapes, path case, repeated
// separators, escaped separators and terminal slashes are preserved.
func resolveBrowserRequestPath(parsed *url.URL) string {
	if parsed == nil {
		return ""
	}
	rawPath := parsed.RawPath
	if rawPath == "" {
		rawPath = parsed.EscapedPath()
	} else if unescaped, err := url.PathUnescape(rawPath); err != nil || unescaped != parsed.Path {
		rawPath = parsed.EscapedPath()
	}
	return resolveBrowserRawPath(rawPath)
}

func resolveBrowserRawPath(rawPath string) string {
	rawPath = strings.ReplaceAll(rawPath, `\`, "/")
	if rawPath == "" {
		return "/"
	}
	if !strings.HasPrefix(rawPath, "/") {
		rawPath = "/" + rawPath
	}

	segments := strings.Split(rawPath, "/")
	resolved := make([]string, 0, len(segments))
	for index, segment := range segments {
		last := index == len(segments)-1
		switch robotsDotSegmentKind(segment) {
		case 1:
			if last {
				resolved = append(resolved, "")
			}
		case 2:
			if len(resolved) > 1 {
				resolved = resolved[:len(resolved)-1]
			} else if len(resolved) == 1 && resolved[0] != "" {
				resolved = resolved[:0]
			}
			if last {
				resolved = append(resolved, "")
			}
		default:
			resolved = append(resolved, segment)
		}
	}

	result := strings.Join(resolved, "/")
	if result == "" {
		return "/"
	}
	if !strings.HasPrefix(result, "/") {
		result = "/" + result
	}
	return result
}

// robotsDotSegmentKind classifies a raw path segment as a browser single-dot
// segment (1), double-dot segment (2) or ordinary segment (0). Only %2E is
// decoded for classification; encoded separators are not, so "..%2F" remains
// an ordinary segment as it does in the browser.
func robotsDotSegmentKind(segment string) int {
	if segment == "" {
		return 0
	}
	dots := 0
	for index := 0; index < len(segment); {
		switch {
		case segment[index] == '.':
			dots++
			index++
		case segment[index] == '%' && index+2 < len(segment) &&
			segment[index+1] == '2' && (segment[index+2] == 'e' || segment[index+2] == 'E'):
			dots++
			index += 3
		default:
			return 0
		}
	}
	switch dots {
	case 1:
		return 1
	case 2:
		return 2
	default:
		return 0
	}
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
		(function(selector) {
			var link = document.querySelector(selector);
			return link ? link.href : null;
		})(arguments[0]);
	`
	value, err := wd.ExecuteScript(script, []interface{}{linkHrefCSSSelector(rawHref)})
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
