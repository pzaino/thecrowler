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
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	browser "github.com/pzaino/thecrowler/v2/pkg/browser"
	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

const documentURLProbeScript = "return document.URL;"

// isBrowserNavigationErrorDocumentURL identifies browser-generated error
// documents that are not target website content. Detection is based on the
// browser's internal document URL scheme/type, never on page title, language,
// document size, HTML structure or HTTP status absence.
func isBrowserNavigationErrorDocumentURL(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "chrome-error://") || strings.HasPrefix(lower, "edge-error://") {
		return true
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return strings.HasPrefix(lower, "about:neterror") || strings.HasPrefix(lower, "about:certerror")
	}
	switch strings.ToLower(parsed.Scheme) {
	case "chrome-error", "edge-error":
		return true
	case "about":
		opaque := strings.ToLower(strings.TrimSpace(parsed.Opaque))
		if opaque == "" {
			opaque = strings.ToLower(strings.TrimSpace(parsed.Path))
		}
		if i := strings.IndexAny(opaque, "?#"); i >= 0 {
			opaque = opaque[:i]
		}
		// Firefox uses about:neterror for network/TLS navigation errors and
		// about:certerror for certificate error pages.
		return opaque == "neterror" || opaque == "certerror"
	default:
		return false
	}
}

// probeCurrentDocumentURL reads the document's actual URL through a single
// short script execution. It is deliberately separate from CurrentURL():
// Chromium can report the requested URL from CurrentURL() while the committed
// document is a chrome-error://chromewebdata/ internal error page.
func (ctx *ProcessContext) probeCurrentDocumentURL() (string, error) {
	if ctx == nil || ctx.wd == nil || ctx.VDIReturned {
		return "", nil
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return "", err
	}
	value, err := ctx.wd.ExecuteScript(documentURLProbeScript, nil)
	if err != nil {
		return "", err
	}
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed), nil
	case []byte:
		return strings.TrimSpace(string(typed)), nil
	default:
		return "", nil
	}
}

func navigationProbeIsFatal(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, errCrawlFenced) ||
		errors.Is(err, errSessionQuarantined) ||
		isWebDriverSessionUnavailable(err)
}

type navigationOutcomeFailure struct {
	TransportFailure string
	TransportError   string
	ErrorDocument    bool
	DocumentURL      string
	UnknownDocument  bool
}

func (e *navigationOutcomeFailure) Error() string {
	if e == nil {
		return ""
	}
	if e.TransportFailure != "" {
		if e.TransportError != "" {
			return fmt.Sprintf("navigation transport failure (%s): %s", e.TransportFailure, e.TransportError)
		}
		return fmt.Sprintf("navigation transport failure (%s)", e.TransportFailure)
	}
	if e.ErrorDocument {
		if e.DocumentURL != "" {
			return fmt.Sprintf("browser-generated error document detected (underlying cause unknown): %s", e.DocumentURL)
		}
		return "browser-generated error document detected (underlying cause unknown)"
	}
	if e.UnknownDocument {
		return "document identity unavailable; navigation cannot be accepted without a confirmed HTTP response"
	}
	return "navigation document rejected"
}

func navigationOutcomeFailureFor(outcome *DocumentOutcome, effectiveURL string) *navigationOutcomeFailure {
	if outcome == nil {
		if isBrowserNavigationErrorDocumentURL(effectiveURL) {
			return &navigationOutcomeFailure{
				ErrorDocument: true,
				DocumentURL:   boundedOutcomeURL(effectiveURL),
			}
		}
		return &navigationOutcomeFailure{UnknownDocument: true}
	}
	if outcome.TransportFailure != "" {
		return &navigationOutcomeFailure{
			TransportFailure: outcome.TransportFailure,
			TransportError:   outcome.TransportError,
			ErrorDocument:    outcome.ErrorDocument,
			DocumentURL:      outcome.DocumentURL,
		}
	}
	if outcome.ErrorDocument || isBrowserNavigationErrorDocumentURL(effectiveURL) {
		documentURL := outcome.DocumentURL
		if strings.TrimSpace(documentURL) == "" && isBrowserNavigationErrorDocumentURL(effectiveURL) {
			documentURL = boundedOutcomeURL(effectiveURL)
		}
		return &navigationOutcomeFailure{
			ErrorDocument: true,
			DocumentURL:   documentURL,
		}
	}
	if !outcome.HTTPStatusKnown && strings.TrimSpace(outcome.DocumentURL) == "" {
		// Missing document identity and missing main-document telemetry must
		// not be accepted as a successful target retrieval.
		return &navigationOutcomeFailure{UnknownDocument: true}
	}
	return nil
}

func isCertificateTrustFailureText(errorText string) bool {
	text := strings.ToLower(strings.TrimSpace(errorText))
	if text == "" {
		return false
	}
	if strings.Contains(text, "cert_") || strings.Contains(text, "certificate") ||
		strings.Contains(text, "altname") {
		return true
	}
	return false
}

// validateNavigationOutcome refuses a navigation whose final document is a
// browser-generated error document or whose main document confirmed a
// transport failure. Genuine HTTP error responses (4xx/5xx) are not transport
// failures and remain subject to normal collection/validation policies.
func (ctx *ProcessContext) validateNavigationOutcome(
	outcome *DocumentOutcome,
	requestedURL, effectiveURL string,
	retries int,
) error {
	failure := navigationOutcomeFailureFor(outcome, effectiveURL)
	if failure == nil {
		return nil
	}
	kind := FailureNavigation
	phase := "document_validation"
	if failure.TransportFailure != "" {
		phase = "transport_failure"
	} else if failure.ErrorDocument {
		kind = FailureBrowserErrorDocument
	} else if failure.UnknownDocument {
		phase = "document_identity"
	}
	var cause error = failure
	if failure.TransportFailure == "tls" &&
		ctx != nil && ctx.AcceptInsecureCerts() &&
		isCertificateTrustFailureText(failure.TransportError) {
		cause = fmt.Errorf(
			"accept_insecure_certs is enabled for this source but the browser still rejected the certificate: %w",
			failure)
	}
	return ctx.pageFailure(kind, phase, requestedURL, effectiveURL, retries, "", cause)
}

func navigationFailureKindReportsEvent(kind NavigationFailureKind) bool {
	switch kind {
	case FailureNavigation, FailureNavigationUncertain, FailureBrowserSetup, FailureBrowserErrorDocument:
		return true
	default:
		return false
	}
}

func documentOutcomeDiagnosticMap(outcome *DocumentOutcome) map[string]interface{} {
	if outcome == nil {
		return nil
	}
	encoded, err := json.Marshal(outcome)
	if err != nil {
		return nil
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		return nil
	}
	return decoded
}

const (
	// navigationFailureEventRetention keeps failed-navigation diagnostics
	// available to asynchronous consumers after the crawl has finished while
	// still letting the Events janitor clean them up.
	navigationFailureEventRetention = 24 * time.Hour
)

// emitNavigationFailureEvent records one bounded source-associated diagnostic
// for a failed navigation, including failures that never produced a web object.
// It never stores page HTML, page text, credentials, cookies or raw headers.
func (ctx *ProcessContext) emitNavigationFailureEvent(diag *PageFailureError) {
	if ctx == nil || ctx.source == nil || ctx.db == nil || *ctx.db == nil || diag == nil {
		return
	}
	if ctx.suppressNavigationFailureEvents.Load() > 0 {
		return
	}
	details := map[string]interface{}{
		"kind":          string(diag.Kind),
		"phase":         boundedOutcomeText(diag.Phase, maxOutcomeHeaderValue),
		"requested_url": boundedOutcomeURL(diag.RequestedURL),
		"final_url":     boundedOutcomeURL(diag.FinalURL),
	}
	if diag.Retries > 0 {
		details["retries"] = diag.Retries
	}
	if diag.RuleID != "" {
		details["rule_id"] = boundedOutcomeText(diag.RuleID, maxOutcomeHeaderValue)
	}
	if diag.AttemptID != "" {
		details["attempt_id"] = boundedOutcomeText(diag.AttemptID, maxOutcomeHeaderValue)
	}
	if diag.VDIName != "" {
		details["vdi"] = boundedOutcomeText(diag.VDIName, maxOutcomeHeaderValue)
	}
	if diag.DocumentOutcome != nil {
		if outcomeMap := documentOutcomeDiagnosticMap(diag.DocumentOutcome); outcomeMap != nil {
			details["document_outcome"] = outcomeMap
		}
		if diag.DocumentOutcome.TransportFailure != "" {
			details["transport_failure"] = diag.DocumentOutcome.TransportFailure
		}
		if diag.DocumentOutcome.ErrorDocument {
			details["error_document"] = true
		}
	}
	event := cdb.Event{
		Action:    "new",
		SourceID:  ctx.source.ID,
		Type:      EventTypeNavigationFailed,
		Severity:  cdb.EventSeverityError,
		ExpiresAt: time.Now().Add(navigationFailureEventRetention).Format(time.RFC3339),
		Details:   details,
	}
	if _, err := cdb.CreateEventWithRetries(ctx.db, event); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "recording navigation failure diagnostic: %v", err)
	}
}

// captureFailedNavigationOutcome records the outcome of a WebDriver Get that
// returned an error. When the session is still safe to command, browser
// telemetry is classified so a connection/DNS/TLS failure is reported with its
// documented category; uncertain or unavailable sessions receive no additional
// browser command.
func (ctx *ProcessContext) captureFailedNavigationOutcome(requestedURL string, navErr error, purpose urlLoadPurpose) {
	if ctx == nil {
		return
	}
	if purpose == urlPurposeRobotsPolicy ||
		errors.Is(navErr, browser.ErrNavigationUncertain) ||
		isWebDriverSessionUnavailable(navErr) {
		ctx.captureNavigationFailureOutcome(requestedURL, "navigation_error")
		return
	}
	outcome, inspectErr := ctx.inspectCurrentDocumentOutcome(requestedURL, "", purpose)
	if inspectErr != nil || outcome == nil {
		ctx.captureNavigationFailureOutcome(requestedURL, "navigation_error")
		return
	}
	if outcome.TransportFailure == "" && !outcome.ErrorDocument {
		// Preserve the historical generic category when the browser exposes
		// neither a transport failure nor an error document.
		outcome.TransportFailure = "navigation_error"
		outcome.Evidence = "selenium_error"
		ctx.setCurrentDocumentOutcome(outcome)
	}
}

// validateNavigatedDocument inspects the live document URL, captures the
// bounded outcome and rejects browser error documents or confirmed main-
// document transport failures. It is the single core acceptance check used by
// direct navigations, click/right-click navigations and alternative links.
func (ctx *ProcessContext) validateNavigatedDocument(
	requestedURL, effectiveURL string,
	purpose urlLoadPurpose,
	retries int,
) error {
	outcome, inspectErr := ctx.inspectCurrentDocumentOutcome(requestedURL, effectiveURL, purpose)
	if inspectErr != nil {
		if errors.Is(inspectErr, errCrawlFenced) || errors.Is(inspectErr, errSessionQuarantined) {
			return inspectErr
		}
		return ctx.pageFailure(FailureNavigation, "document_validation", requestedURL, effectiveURL, retries, "", inspectErr)
	}
	return ctx.validateNavigationOutcome(outcome, requestedURL, effectiveURL, retries)
}

// revalidateDocumentAfterActions refreshes the outcome after Action Rules (or
// another browser-executed operation that may navigate) and applies the same
// acceptance check before collection or indexing.
func (ctx *ProcessContext) revalidateDocumentAfterActions(
	requestedURL, effectiveURL string,
	retries int,
) error {
	if err := ctx.refreshDocumentOutcomeAfterActions(requestedURL, effectiveURL); err != nil {
		if errors.Is(err, errCrawlFenced) || errors.Is(err, errSessionQuarantined) {
			return err
		}
		return ctx.pageFailure(FailureNavigation, "document_validation_after_actions", requestedURL, effectiveURL, retries, "", err)
	}
	return ctx.validateNavigationOutcome(
		ctx.currentDocumentOutcomeSnapshot(), requestedURL, effectiveURL, retries,
	)
}

// AcceptInsecureCerts implements the VDI package's optional per-source
// certificate policy provider. The value is resolved only from the source
// configuration merged into this ProcessContext; it defaults to false.
func (ctx *ProcessContext) AcceptInsecureCerts() bool {
	if ctx == nil {
		return false
	}
	return ctx.acceptInsecureCerts
}

// SessionCertificatePolicy implements vdi.SessionCertificatePolicyTracker.
func (ctx *ProcessContext) SessionCertificatePolicy(sessionID string) (bool, bool) {
	if ctx == nil {
		return false, false
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return false, false
	}
	ctx.sessionCertificateMu.Lock()
	defer ctx.sessionCertificateMu.Unlock()
	if ctx.sessionCertificateID != sessionID {
		return false, false
	}
	return ctx.sessionCertificateAcceptInsecure, true
}

// RecordSessionCertificatePolicy implements vdi.SessionCertificatePolicyTracker.
func (ctx *ProcessContext) RecordSessionCertificatePolicy(sessionID string, acceptInsecure bool) {
	if ctx == nil {
		return
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	ctx.sessionCertificateMu.Lock()
	ctx.sessionCertificateID = sessionID
	ctx.sessionCertificateAcceptInsecure = acceptInsecure
	ctx.sessionCertificateMu.Unlock()
}
