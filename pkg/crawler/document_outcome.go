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
	if ctx == nil || purpose == urlPurposeRobotsPolicy {
		return
	}
	outcome := &DocumentOutcome{
		RequestedURL: strings.TrimSpace(requestedURL),
		EffectiveURL: strings.TrimSpace(effectiveURL),
		Evidence:     "none",
	}

	logs, ok := ctx.performanceLogSnapshot()
	if ok && len(logs) > 0 {
		frameID, loaderID := "", ""
		browserType := strings.ToLower(strings.TrimSpace(ctx.effectiveBrowserType()))
		if ctx.wd != nil && (browserType == "chrome" || browserType == "chromium") {
			frameID, loaderID, _ = currentRobotsMainFrame(ctx.wd, getCDPDelay(ctx.config))
		}
		classifyDocumentOutcome(logs, outcome, frameID, loaderID)
	}
	outcome.RequestedURL = boundedOutcomeURL(outcome.RequestedURL)
	outcome.EffectiveURL = boundedOutcomeURL(outcome.EffectiveURL)
	outcome.ObservedURL = boundedOutcomeURL(outcome.ObservedURL)
	ctx.setCurrentDocumentOutcome(outcome)
}

// refreshDocumentOutcomeAfterActions re-reads telemetry after Action Rules.
// Validation is carried forward only when the effective document did not
// change; otherwise it is explicitly marked not applicable rather than being
// attributed to a different document.
func (ctx *ProcessContext) refreshDocumentOutcomeAfterActions(requestedURL, effectiveURL string) {
	if ctx == nil {
		return
	}
	previous := ctx.currentDocumentOutcomeSnapshot()
	ctx.captureCurrentDocumentOutcome(requestedURL, effectiveURL, urlPurposePage)
	current := ctx.currentDocumentOutcomeSnapshot()
	if previous == nil || current == nil {
		return
	}
	if strings.TrimSpace(previous.Validation) == "" {
		return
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

type documentLogEvent struct {
	Message struct {
		Method string `json:"method"`
		Params struct {
			FrameID       string `json:"frameId"`
			LoaderID      string `json:"loaderId"`
			RequestID     string `json:"requestId"`
			Type          string `json:"type"`
			ErrorText     string `json:"errorText"`
			BlockedReason string `json:"blockedReason"`
			Canceled      bool   `json:"canceled"`
			Request       struct {
				URL string `json:"url"`
			} `json:"request"`
			Response struct {
				RequestID        string            `json:"requestId"`
				URL              string            `json:"url"`
				Status           int               `json:"status"`
				StatusText       string            `json:"statusText"`
				MimeType         string            `json:"mimeType"`
				Headers          map[string]string `json:"headers"`
				RedirectResponse *struct {
					URL        string            `json:"url"`
					Status     int               `json:"status"`
					StatusText string            `json:"statusText"`
					MimeType   string            `json:"mimeType"`
					Headers    map[string]string `json:"headers"`
				} `json:"redirectResponse"`
			} `json:"response"`
		} `json:"params"`
	} `json:"message"`
}

func classifyDocumentOutcome(entries []log.Message, outcome *DocumentOutcome, frameID, loaderID string) {
	type candidate struct {
		url         string
		status      int
		statusText  string
		contentType string
		server      string
		frameMatch  bool
		loaderMatch bool
	}

	var exact *candidate
	var loaderOnly *candidate
	var failure string
	redirects := 0
	nestedRedirects := 0

	for _, entry := range entries {
		var event documentLogEvent
		if err := json.Unmarshal([]byte(entry.Message), &event); err != nil {
			continue
		}
		params := event.Message.Params
		if !strings.EqualFold(params.Type, "Document") {
			continue
		}
		// When a frame/loader identity is available, require the event to
		// carry the same identity. Missing identifiers make the association
		// unproven; they must not turn an iframe or a previous document into a
		// top-level response.
		frameMatch := frameID == "" || (params.FrameID != "" && params.FrameID == frameID)
		loaderMatch := loaderID == "" || (params.LoaderID != "" && params.LoaderID == loaderID)
		if !frameMatch || !loaderMatch {
			continue
		}

		switch event.Message.Method {
		case "Network.responseReceived":
			if params.RequestID != "" && params.Response.RequestID != "" && params.RequestID != params.Response.RequestID {
				continue
			}
			observedURL := strings.TrimSpace(params.Response.URL)
			if observedURL == "" {
				observedURL = strings.TrimSpace(params.Request.URL)
			}
			status := params.Response.Status
			if status <= 0 {
				continue
			}
			if status >= 300 && status < 400 {
				redirects++
			} else if params.Response.RedirectResponse != nil &&
				params.Response.RedirectResponse.Status >= 300 &&
				params.Response.RedirectResponse.Status < 400 {
				// The nested response is a fallback for a truncated log that
				// starts after the redirect event. It is counted only when no
				// explicit 3xx event was observed, so a complete chain is not
				// double counted.
				nestedRedirects++
			}
			cand := &candidate{
				url:         observedURL,
				status:      status,
				statusText:  boundedOutcomeText(params.Response.StatusText, maxOutcomeHeaderValue),
				contentType: boundedOutcomeText(params.Response.MimeType, maxOutcomeHeaderValue),
				server:      responseHeader(params.Response.Headers, "server"),
				frameMatch:  frameMatch,
				loaderMatch: loaderMatch,
			}
			if observedURL != "" && (strings.TrimSpace(outcome.EffectiveURL) == observedURL ||
				sameNavigationResource(outcome.EffectiveURL, observedURL)) {
				exact = cand
			} else if loaderMatch && !(status >= 300 && status < 400) {
				// A redirect is not the final document response. Do not use it
				// as a loader fallback when the final response was not logged.
				loaderOnly = cand
			}
		case "Network.loadingFailed":
			if failure != "" {
				continue
			}
			failure = transportFailureCategory(params.ErrorText, params.BlockedReason)
		}
	}

	if redirects == 0 {
		redirects = nestedRedirects
	}
	outcome.Redirects = redirects

	selected := exact
	if selected == nil && loaderID != "" {
		selected = loaderOnly
	}
	if selected != nil {
		outcome.ObservedURL = selected.url
		outcome.HTTPStatus = selected.status
		outcome.HTTPStatusKnown = true
		outcome.StatusText = selected.statusText
		outcome.ContentType = selected.contentType
		outcome.ServerHeader = selected.server
		if frameID == "" || loaderID == "" {
			outcome.Evidence = "performance_log_url_only"
		} else {
			outcome.Evidence = "performance_log"
		}
		return
	}
	if failure != "" {
		outcome.TransportFailure = failure
		if frameID == "" || loaderID == "" {
			outcome.Evidence = "performance_log_url_only"
		} else {
			outcome.Evidence = "performance_log"
		}
		return
	}
	outcome.Evidence = "performance_log_no_document_response"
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
	text := strings.ToLower(strings.TrimSpace(errorText))
	blocked := strings.ToLower(strings.TrimSpace(blockedReason))
	switch {
	case strings.Contains(text, "name_not_resolved"), strings.Contains(text, "name resolution"):
		return "dns"
	case strings.Contains(text, "connection_refused"), strings.Contains(text, "connection_closed"),
		strings.Contains(text, "connection_reset"), strings.Contains(text, "timed_out"):
		return "connection"
	case strings.Contains(text, "cert_"), strings.Contains(text, "ssl"):
		return "tls"
	case blocked != "", strings.Contains(text, "blocked_by_client"), strings.Contains(text, "blockedbyclient"):
		return "blocked"
	case strings.Contains(text, "aborted"), strings.Contains(text, "canceled"):
		return "canceled"
	case text != "":
		return "network"
	default:
		return "network"
	}
}
