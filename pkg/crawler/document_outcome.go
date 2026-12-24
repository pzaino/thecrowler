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
	"encoding/json"
	"net/url"
	"strings"

	"github.com/go-auxiliaries/selenium/log"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

const maxOutcomeHeaderValue = 128

// beginPageNavigationEvidence starts a new navigation boundary. The local
// buffer is cleared; the ingestion seen-set is retained so a driver returning
// cumulative logs cannot resegment an earlier page into this navigation.
func (ctx *ProcessContext) beginPageNavigationEvidence() {
	if ctx == nil {
		return
	}
	// Drain pending events into the ingestion seen-set before clearing the
	// local page buffer. This prevents setup/warm-up traffic from being
	// attributed to the next target document even on drivers that return
	// cumulative logs. Failure is non-fatal; the next snapshot reports it.
	_ = ingestPerformanceLogs(ctx)
	ctx.clearPerformanceLogs()
	ctx.setCurrentDocumentOutcome(nil)
}

func (ctx *ProcessContext) setCurrentDocumentOutcome(outcome *DocumentOutcome) {
	if ctx == nil {
		return
	}
	ctx.currentDocumentMu.Lock()
	ctx.currentDocument = cloneDocumentOutcome(outcome)
	ctx.currentDocumentMu.Unlock()
}

func (ctx *ProcessContext) currentDocumentOutcomeSnapshot() *DocumentOutcome {
	if ctx == nil {
		return nil
	}
	ctx.currentDocumentMu.Lock()
	defer ctx.currentDocumentMu.Unlock()
	return cloneDocumentOutcome(ctx.currentDocument)
}

func cloneDocumentOutcome(outcome *DocumentOutcome) *DocumentOutcome {
	if outcome == nil {
		return nil
	}
	copy := *outcome
	return &copy
}

func (ctx *ProcessContext) setCurrentDocumentValidation(status ValidationStatus) {
	if ctx == nil {
		return
	}
	ctx.currentDocumentMu.Lock()
	defer ctx.currentDocumentMu.Unlock()
	if ctx.currentDocument == nil {
		return
	}
	switch {
	case !status.Configured:
		ctx.currentDocument.Validation = "not_configured"
	case status.Valid && status.Action == VALogOnly:
		ctx.currentDocument.Validation = "log_only"
	case status.Valid && strings.Contains(strings.ToLower(status.Reason), "fail-open"):
		ctx.currentDocument.Validation = "fail_open"
	case status.Valid:
		ctx.currentDocument.Validation = "passed"
	case status.Action == VASkip:
		ctx.currentDocument.Validation = "failed_skip"
	case status.Action == VAFail:
		ctx.currentDocument.Validation = "failed_fail"
	case status.Action == VARetry:
		ctx.currentDocument.Validation = "failed_retry"
	default:
		ctx.currentDocument.Validation = "failed"
	}
	ctx.currentDocument.ValidationReason = boundedOutcomeText(status.Reason, maxOutcomeHeaderValue)
}

// captureCurrentDocumentOutcome records the bounded top-level document outcome
// for the current navigation. It never treats missing telemetry as HTTP 200.
func (ctx *ProcessContext) captureCurrentDocumentOutcome(requestedURL, effectiveURL string, purpose urlLoadPurpose) {
	_, _ = ctx.inspectCurrentDocumentOutcome(requestedURL, effectiveURL, purpose)
}

// inspectCurrentDocumentOutcome probes the live document URL (when the
// browser supports it) and captures the bounded outcome for this navigation.
// It performs no browser operation when the crawl fence is lost or the session
// is quarantined/unsettled.
func (ctx *ProcessContext) inspectCurrentDocumentOutcome(
	requestedURL, effectiveURL string,
	purpose urlLoadPurpose,
) (*DocumentOutcome, error) {
	if ctx == nil {
		return nil, nil
	}
	if err := ctx.checkCrawlFence(); err != nil {
		return nil, err
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return nil, err
	}
	documentURL := ""
	if purpose != urlPurposeRobotsPolicy {
		probed, err := ctx.probeCurrentDocumentURL()
		if err != nil {
			if navigationProbeIsFatal(err) {
				return nil, err
			}
			cmn.DebugMsg(cmn.DbgLvlWarn, "reading document.URL after navigation: %v", err)
		} else {
			documentURL = probed
		}
	}
	outcome := ctx.buildCurrentDocumentOutcome(requestedURL, effectiveURL, documentURL, purpose)
	ctx.setCurrentDocumentOutcome(outcome)
	return cloneDocumentOutcome(outcome), nil
}

func (ctx *ProcessContext) buildCurrentDocumentOutcome(
	requestedURL, effectiveURL, documentURL string,
	purpose urlLoadPurpose,
) *DocumentOutcome {
	outcome := &DocumentOutcome{
		RequestedURL: strings.TrimSpace(requestedURL),
		EffectiveURL: strings.TrimSpace(effectiveURL),
		Evidence:     "none",
	}
	if strings.TrimSpace(documentURL) != "" {
		outcome.DocumentURL = boundedOutcomeURL(documentURL)
	}
	if isBrowserNavigationErrorDocumentURL(documentURL) || isBrowserNavigationErrorDocumentURL(effectiveURL) {
		outcome.ErrorDocument = true
		if outcome.DocumentURL == "" && isBrowserNavigationErrorDocumentURL(effectiveURL) {
			outcome.DocumentURL = boundedOutcomeURL(effectiveURL)
		}
	}
	if purpose != urlPurposeRobotsPolicy {
		logs, ok := ctx.performanceLogSnapshot()
		if ok && len(logs) > 0 {
			frameID, loaderID := "", ""
			browserType := strings.ToLower(strings.TrimSpace(ctx.effectiveBrowserType()))
			if ctx.wd != nil && (browserType == "chrome" || browserType == "chromium") &&
				ctx.requireSessionCommand() == nil {
				frameID, loaderID, _ = currentRobotsMainFrame(ctx.wd, getCDPDelay(ctx.config))
			}
			classifyDocumentOutcome(logs, outcome, frameID, loaderID)
		}
	}
	if outcome.ErrorDocument && outcome.Evidence == "none" {
		outcome.Evidence = "document_url"
	}
	outcome.RequestedURL = boundedOutcomeURL(outcome.RequestedURL)
	outcome.EffectiveURL = boundedOutcomeURL(outcome.EffectiveURL)
	outcome.ObservedURL = boundedOutcomeURL(outcome.ObservedURL)
	outcome.DocumentURL = boundedOutcomeURL(outcome.DocumentURL)
	outcome.SecurityState = boundedOutcomeText(outcome.SecurityState, 64)
	outcome.TransportError = boundedOutcomeText(outcome.TransportError, maxOutcomeHeaderValue)
	return outcome
}

// refreshDocumentOutcomeAfterActions re-reads telemetry after Action Rules.
// Validation is carried forward only when the effective document did not
// change; otherwise it is explicitly marked not applicable rather than being
// attributed to a different document.
func (ctx *ProcessContext) refreshDocumentOutcomeAfterActions(requestedURL, effectiveURL string) error {
	if ctx == nil {
		return nil
	}
	previous := ctx.currentDocumentOutcomeSnapshot()
	current, err := ctx.inspectCurrentDocumentOutcome(requestedURL, effectiveURL, urlPurposePage)
	if err != nil {
		return err
	}
	if previous == nil || current == nil {
		return nil
	}
	if strings.TrimSpace(previous.Validation) == "" {
		return nil
	}
	sameDocument := previous.EffectiveURL != "" &&
		(current.EffectiveURL == previous.EffectiveURL ||
			sameNavigationResource(previous.EffectiveURL, current.EffectiveURL))
	if sameDocument {
		current.Validation = previous.Validation
		current.ValidationReason = previous.ValidationReason
	} else {
		current.Validation = "not_applicable_after_actions"
		current.ValidationReason = "document changed after action rules"
	}
	ctx.setCurrentDocumentOutcome(current)
	return nil
}

func (ctx *ProcessContext) captureNavigationFailureOutcome(requestedURL, category string) {
	if ctx == nil {
		return
	}
	ctx.setCurrentDocumentOutcome(&DocumentOutcome{
		RequestedURL:     boundedOutcomeURL(requestedURL),
		TransportFailure: boundedOutcomeText(category, maxOutcomeHeaderValue),
		Evidence:         "selenium_error",
	})
}

type documentRedirectResponse struct {
	URL        string            `json:"url"`
	Status     int               `json:"status"`
	StatusText string            `json:"statusText"`
	MimeType   string            `json:"mimeType"`
	Headers    map[string]string `json:"headers"`
}

type documentLogEvent struct {
	Message struct {
		Method string `json:"method"`
		Params struct {
			FrameID          string                    `json:"frameId"`
			LoaderID         string                    `json:"loaderId"`
			RequestID        string                    `json:"requestId"`
			Type             string                    `json:"type"`
			ErrorText        string                    `json:"errorText"`
			BlockedReason    string                    `json:"blockedReason"`
			Canceled         bool                      `json:"canceled"`
			Timestamp        float64                   `json:"timestamp"`
			RedirectResponse *documentRedirectResponse `json:"redirectResponse"`
			Request          struct {
				URL string `json:"url"`
			} `json:"request"`
			Frame struct {
				ID             string `json:"id"`
				LoaderID       string `json:"loaderId"`
				URL            string `json:"url"`
				UnreachableURL string `json:"unreachableUrl"`
			} `json:"frame"`
			Response struct {
				RequestID        string                    `json:"requestId"`
				URL              string                    `json:"url"`
				Status           int                       `json:"status"`
				StatusText       string                    `json:"statusText"`
				MimeType         string                    `json:"mimeType"`
				Headers          map[string]string         `json:"headers"`
				SecurityState    string                    `json:"securityState"`
				RedirectResponse *documentRedirectResponse `json:"redirectResponse"`
			} `json:"response"`
		} `json:"params"`
	} `json:"message"`
}

type trackedDocumentRequest struct {
	requestID    string
	frameID      string
	loaderID     string
	resourceType string
	urls         []string
	redirects    int
	ambiguous    bool
}

func (t *trackedDocumentRequest) mergeFrameIdentity(frameID, loaderID string) {
	if t == nil {
		return
	}
	frameID = strings.TrimSpace(frameID)
	if frameID != "" {
		if t.frameID != "" && t.frameID != frameID {
			t.ambiguous = true
		} else if t.frameID == "" {
			t.frameID = frameID
		}
	}
	loaderID = strings.TrimSpace(loaderID)
	if loaderID != "" {
		if t.loaderID != "" && t.loaderID != loaderID {
			t.ambiguous = true
		} else if t.loaderID == "" {
			t.loaderID = loaderID
		}
	}
}

func (t *trackedDocumentRequest) mergeResourceType(resourceType string) {
	if t == nil {
		return
	}
	resourceType = strings.TrimSpace(resourceType)
	if resourceType == "" {
		return
	}
	if t.resourceType != "" && !strings.EqualFold(t.resourceType, resourceType) {
		t.ambiguous = true
		return
	}
	if t.resourceType == "" {
		t.resourceType = resourceType
	}
}

func (t *trackedDocumentRequest) addURL(rawURL string) {
	if t == nil {
		return
	}
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return
	}
	for _, existing := range t.urls {
		if existing == rawURL {
			return
		}
	}
	t.urls = append(t.urls, rawURL)
}

type parsedResponseEvent struct {
	requestID      string
	respRequestID  string
	frameID        string
	loaderID       string
	resourceType   string
	observedURL    string
	status         int
	statusText     string
	contentType    string
	server         string
	securityState  string
	nestedRedirect int
}

type parsedFailureEvent struct {
	requestID     string
	frameID       string
	loaderID      string
	resourceType  string
	errorText     string
	blockedReason string
	canceled      bool
}

type parsedFrameNavigated struct {
	frameID        string
	loaderID       string
	url            string
	unreachableURL string
}

func classifyDocumentOutcome(entries []log.Message, outcome *DocumentOutcome, frameID, loaderID string) {
	if outcome == nil {
		return
	}
	frameID = strings.TrimSpace(frameID)
	loaderID = strings.TrimSpace(loaderID)

	requests := make(map[string]*trackedDocumentRequest)
	responses := make([]parsedResponseEvent, 0)
	failures := make([]parsedFailureEvent, 0)
	frameNavigations := make([]parsedFrameNavigated, 0)

	for _, entry := range entries {
		var event documentLogEvent
		if err := json.Unmarshal([]byte(entry.Message), &event); err != nil {
			continue
		}
		method := event.Message.Method
		params := event.Message.Params

		switch method {
		case "Network.requestWillBeSent":
			requestID := strings.TrimSpace(params.RequestID)
			if requestID == "" {
				continue
			}
			trace := requests[requestID]
			if trace == nil {
				trace = &trackedDocumentRequest{requestID: requestID}
				requests[requestID] = trace
			}
			trace.mergeFrameIdentity(params.FrameID, params.LoaderID)
			trace.mergeResourceType(params.Type)
			trace.addURL(params.Request.URL)
			if params.RedirectResponse != nil &&
				params.RedirectResponse.Status >= 300 &&
				params.RedirectResponse.Status < 400 {
				trace.redirects++
			}
		case "Network.responseReceived":
			requestID := strings.TrimSpace(params.RequestID)
			respRequestID := strings.TrimSpace(params.Response.RequestID)
			if requestID != "" && respRequestID != "" && requestID != respRequestID {
				continue
			}
			effectiveRequestID := requestID
			if effectiveRequestID == "" {
				effectiveRequestID = respRequestID
			}
			if effectiveRequestID != "" {
				trace := requests[effectiveRequestID]
				if trace == nil {
					trace = &trackedDocumentRequest{requestID: effectiveRequestID}
					requests[effectiveRequestID] = trace
				}
				trace.mergeFrameIdentity(params.FrameID, params.LoaderID)
				trace.mergeResourceType(params.Type)
				trace.addURL(params.Response.URL)
			}
			observedURL := strings.TrimSpace(params.Response.URL)
			if observedURL == "" {
				observedURL = strings.TrimSpace(params.Request.URL)
			}
			nestedRedirect := 0
			if params.Response.RedirectResponse != nil &&
				params.Response.RedirectResponse.Status >= 300 &&
				params.Response.RedirectResponse.Status < 400 {
				nestedRedirect = 1
			}
			responses = append(responses, parsedResponseEvent{
				requestID:      effectiveRequestID,
				respRequestID:  respRequestID,
				frameID:        strings.TrimSpace(params.FrameID),
				loaderID:       strings.TrimSpace(params.LoaderID),
				resourceType:   strings.TrimSpace(params.Type),
				observedURL:    observedURL,
				status:         params.Response.Status,
				statusText:     boundedOutcomeText(params.Response.StatusText, maxOutcomeHeaderValue),
				contentType:    boundedOutcomeText(params.Response.MimeType, maxOutcomeHeaderValue),
				server:         responseHeader(params.Response.Headers, "server"),
				securityState:  boundedOutcomeText(params.Response.SecurityState, 64),
				nestedRedirect: nestedRedirect,
			})
		case "Network.loadingFailed":
			failures = append(failures, parsedFailureEvent{
				requestID:     strings.TrimSpace(params.RequestID),
				frameID:       strings.TrimSpace(params.FrameID),
				loaderID:      strings.TrimSpace(params.LoaderID),
				resourceType:  strings.TrimSpace(params.Type),
				errorText:     params.ErrorText,
				blockedReason: params.BlockedReason,
				canceled:      params.Canceled,
			})
		case "Page.frameNavigated":
			frameNavigations = append(frameNavigations, parsedFrameNavigated{
				frameID:        strings.TrimSpace(params.Frame.ID),
				loaderID:       strings.TrimSpace(params.Frame.LoaderID),
				url:            strings.TrimSpace(params.Frame.URL),
				unreachableURL: strings.TrimSpace(params.Frame.UnreachableURL),
			})
		}
	}

	explicitResponseRedirects := 0
	nestedResponseRedirects := 0
	var exact *parsedResponseEvent
	var loaderOnly *parsedResponseEvent

	for i := range responses {
		response := &responses[i]
		if !strings.EqualFold(response.resourceType, "Document") {
			continue
		}
		frameMatch := frameID == "" || (response.frameID != "" && response.frameID == frameID)
		loaderMatch := loaderID == "" || (response.loaderID != "" && response.loaderID == loaderID)
		if !frameMatch || !loaderMatch {
			continue
		}
		if trace := requests[response.requestID]; trace != nil && traceContradictsMain(trace, frameID, loaderID) {
			continue
		}
		if response.requestID != "" && response.respRequestID != "" &&
			response.requestID != response.respRequestID {
			continue
		}
		if response.status <= 0 {
			continue
		}
		if response.status >= 300 && response.status < 400 {
			explicitResponseRedirects++
			continue
		}
		if response.nestedRedirect > 0 {
			nestedResponseRedirects++
		}
		cand := *response
		if cand.observedURL != "" && (strings.TrimSpace(outcome.EffectiveURL) == cand.observedURL ||
			sameNavigationResource(outcome.EffectiveURL, cand.observedURL)) {
			exact = &cand
		} else if loaderMatch && !(cand.status >= 300 && cand.status < 400) {
			// A redirect is not the final document response. Do not use it
			// as a loader fallback when the final response was not logged.
			loaderOnly = &cand
		}
	}

	requestRedirects := 0
	for _, trace := range requests {
		if !traceMatchesMainDocument(trace, frameID, loaderID, "Document", outcome, frameNavigations) {
			continue
		}
		if trace.redirects > requestRedirects {
			requestRedirects = trace.redirects
		}
	}

	redirects := explicitResponseRedirects
	if requestRedirects > redirects {
		redirects = requestRedirects
	}
	if redirects == 0 {
		redirects = nestedResponseRedirects
	}
	outcome.Redirects = redirects

	selected := exact
	if selected == nil && loaderID != "" {
		selected = loaderOnly
	}
	if selected != nil {
		outcome.ObservedURL = selected.observedURL
		outcome.HTTPStatus = selected.status
		outcome.HTTPStatusKnown = true
		outcome.StatusText = selected.statusText
		outcome.ContentType = selected.contentType
		outcome.ServerHeader = selected.server
		outcome.SecurityState = selected.securityState
		if frameID == "" || loaderID == "" {
			outcome.Evidence = "performance_log_url_only"
		} else {
			outcome.Evidence = "performance_log"
		}
		return
	}

	var selectedFailure *parsedFailureEvent
	for i := range failures {
		failure := &failures[i]
		if failure.resourceType != "" && !strings.EqualFold(failure.resourceType, "Document") {
			continue
		}
		if trace := requests[failure.requestID]; trace != nil {
			if traceMatchesMainDocument(trace, frameID, loaderID, failure.resourceType, outcome, frameNavigations) {
				selectedFailure = failure
				break
			}
			continue
		}
		// A loadingFailed event has no frame or loader identity in CDP.
		// Without a correlated request event we cannot prove it belongs to
		// the top-level document. Only accept explicit top-level identities
		// if a driver extension supplied them, and never infer from a bare
		// errorText.
		if failure.requestID == "" {
			continue
		}
		if failure.resourceType == "" || !strings.EqualFold(failure.resourceType, "Document") {
			continue
		}
		if failure.frameID == "" && failure.loaderID == "" {
			continue
		}
		frameMatch := frameID == "" || failure.frameID == frameID
		loaderMatch := loaderID == "" || failure.loaderID == loaderID
		if frameMatch && loaderMatch {
			selectedFailure = failure
			break
		}
	}

	if selectedFailure != nil {
		outcome.TransportFailure = transportFailureCategoryWithFlags(
			selectedFailure.errorText,
			selectedFailure.blockedReason,
			selectedFailure.canceled,
		)
		outcome.TransportError = boundedOutcomeText(selectedFailure.errorText, maxOutcomeHeaderValue)
		if frameID == "" || loaderID == "" {
			outcome.Evidence = "performance_log_url_only"
		} else {
			outcome.Evidence = "performance_log"
		}
		return
	}
	outcome.Evidence = "performance_log_no_document_response"
}

func traceContradictsMain(trace *trackedDocumentRequest, frameID, loaderID string) bool {
	if trace == nil {
		return false
	}
	if trace.ambiguous {
		return true
	}
	if trace.resourceType != "" && !strings.EqualFold(trace.resourceType, "Document") {
		return true
	}
	if frameID != "" && trace.frameID != "" && trace.frameID != frameID {
		return true
	}
	if loaderID != "" && trace.loaderID != "" && trace.loaderID != loaderID {
		return true
	}
	return false
}

func traceMatchesMainDocument(
	trace *trackedDocumentRequest,
	frameID, loaderID, eventType string,
	outcome *DocumentOutcome,
	frameNavigations []parsedFrameNavigated,
) bool {
	if trace == nil || trace.ambiguous {
		return false
	}
	effectiveType := trace.resourceType
	if effectiveType == "" {
		effectiveType = eventType
	}
	if effectiveType == "" || !strings.EqualFold(effectiveType, "Document") {
		return false
	}
	if frameID != "" {
		if trace.frameID == "" || trace.frameID != frameID {
			return false
		}
	}
	if loaderID != "" && trace.loaderID == loaderID {
		return true
	}
	if frameID == "" && loaderID != "" && trace.frameID != "" {
		return false
	}
	if !traceMatchesNavigationURLs(trace, outcome) {
		return false
	}
	if loaderID != "" && trace.loaderID != "" {
		// A failed navigation commits a browser-generated error document with
		// a new loaderId. Accept the loader mismatch when the live document
		// URL confirms a browser error document, or when a committed
		// error-document frame navigation proves it belongs to this request.
		// A stale request from an earlier page is still rejected otherwise.
		if outcome != nil && outcome.ErrorDocument {
			return true
		}
		return traceLoaderMismatchProvenByErrorDocument(
			trace, frameID, loaderID, outcome, frameNavigations)
	}
	return true
}

func traceLoaderMismatchProvenByErrorDocument(
	trace *trackedDocumentRequest,
	frameID, loaderID string,
	outcome *DocumentOutcome,
	frameNavigations []parsedFrameNavigated,
) bool {
	if frameID == "" || loaderID == "" {
		return false
	}
	for _, navigation := range frameNavigations {
		if navigation.frameID != frameID || navigation.loaderID != loaderID {
			continue
		}
		if !isBrowserNavigationErrorDocumentURL(navigation.url) {
			continue
		}
		if navigation.unreachableURL != "" &&
			traceMatchesURLList(trace, []string{navigation.unreachableURL}) {
			return true
		}
		if traceMatchesNavigationURLs(trace, outcome) {
			return true
		}
	}
	return false
}

func traceMatchesURLList(trace *trackedDocumentRequest, targets []string) bool {
	if trace == nil {
		return false
	}
	for _, candidate := range trace.urls {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		for _, target := range targets {
			target = strings.TrimSpace(target)
			if target == "" {
				continue
			}
			if candidate == target || sameNavigationResource(candidate, target) {
				return true
			}
		}
	}
	return false
}

func traceMatchesNavigationURLs(trace *trackedDocumentRequest, outcome *DocumentOutcome) bool {
	if trace == nil || outcome == nil {
		return false
	}
	targets := []string{
		strings.TrimSpace(outcome.RequestedURL),
		strings.TrimSpace(outcome.EffectiveURL),
	}
	for _, candidate := range trace.urls {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		for _, target := range targets {
			if target == "" {
				continue
			}
			if candidate == target {
				return true
			}
			if sameNavigationResource(candidate, target) {
				return true
			}
		}
	}
	return false
}

func responseHeader(headers map[string]string, name string) string {
	for key, value := range headers {
		if strings.EqualFold(strings.TrimSpace(key), name) {
			return boundedOutcomeText(value, maxOutcomeHeaderValue)
		}
	}
	return ""
}

func boundedOutcomeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err == nil && parsed != nil {
		changed := false
		if parsed.User != nil {
			parsed.User = nil
			changed = true
		}
		if parsed.RawQuery != "" {
			query := parsed.Query()
			for key := range query {
				lower := strings.ToLower(key)
				if strings.Contains(lower, "token") || strings.Contains(lower, "secret") ||
					strings.Contains(lower, "password") || strings.Contains(lower, "api_key") ||
					strings.Contains(lower, "apikey") || strings.Contains(lower, "auth") ||
					strings.Contains(lower, "session") || strings.Contains(lower, "code") {
					query.Set(key, "REDACTED")
					changed = true
				}
			}
			if changed {
				parsed.RawQuery = query.Encode()
			}
		}
		if changed {
			raw = parsed.String()
		}
	}
	if len(raw) > 2048 {
		raw = raw[:2048] + "...[truncated]"
	}
	return raw
}

func boundedOutcomeText(value string, limit int) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, value)
	if limit > 0 && len(value) > limit {
		value = value[:limit]
	}
	return value
}

func transportFailureCategory(errorText, blockedReason string) string {
	return transportFailureCategoryWithFlags(errorText, blockedReason, false)
}

func transportFailureCategoryWithFlags(errorText, blockedReason string, canceled bool) string {
	text := strings.ToLower(strings.TrimSpace(errorText))
	blocked := strings.ToLower(strings.TrimSpace(blockedReason))
	switch {
	case strings.Contains(text, "name_not_resolved"), strings.Contains(text, "name resolution"):
		return "dns"
	case strings.Contains(text, "connection_refused"), strings.Contains(text, "connection_closed"),
		strings.Contains(text, "connection_reset"), strings.Contains(text, "connection_failed"),
		strings.Contains(text, "proxy_connection"), strings.Contains(text, "tunnel_connection"),
		strings.Contains(text, "timed_out"):
		return "connection"
	case strings.Contains(text, "cert_"), strings.Contains(text, "certificate"),
		strings.Contains(text, "ssl"), strings.Contains(text, "tls_"):
		return "tls"
	case blocked != "", strings.Contains(text, "blocked_by_client"), strings.Contains(text, "blockedbyclient"):
		return "blocked"
	case canceled, strings.Contains(text, "aborted"), strings.Contains(text, "canceled"):
		return "canceled"
	case text != "":
		return "network"
	default:
		return "network"
	}
}
