package crawler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium/log"
)

func documentLogMessage(t *testing.T, method string, params map[string]interface{}) log.Message {
	t.Helper()
	payload := map[string]interface{}{
		"message": map[string]interface{}{
			"method": method,
			"params": params,
		},
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal log message: %v", err)
	}
	return log.Message{Message: string(encoded)}
}

func responseParams(frameID, loaderID, url string, status int, mime string, headers map[string]string) map[string]interface{} {
	return map[string]interface{}{
		"frameId":  frameID,
		"loaderId": loaderID,
		"type":     "Document",
		"response": map[string]interface{}{
			"url":        url,
			"status":     status,
			"statusText": statusTextForTest(status),
			"mimeType":   mime,
			"headers":    headers,
		},
	}
}

func requestWillBeSentParams(requestID, loaderID, frameID, resourceType, url string) map[string]interface{} {
	return map[string]interface{}{
		"requestId": requestID,
		"loaderId":  loaderID,
		"frameId":   frameID,
		"type":      resourceType,
		"request": map[string]interface{}{
			"url": url,
		},
	}
}

func loadingFailedParams(requestID, resourceType, errorText, blockedReason string, canceled bool) map[string]interface{} {
	return map[string]interface{}{
		"requestId":     requestID,
		"type":          resourceType,
		"errorText":     errorText,
		"blockedReason": blockedReason,
		"canceled":      canceled,
	}
}

func statusTextForTest(status int) string {
	switch status {
	case 200:
		return "OK"
	case 302:
		return "Found"
	case 403:
		return "Forbidden"
	default:
		return ""
	}
}

func TestClassifyDocumentOutcomeKnownHTTPStatus(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/blocked"}
	entries := []log.Message{
		documentLogMessage(t, "Network.responseReceived", responseParams("frame-1", "loader-1", "https://example.test/blocked", 403, "text/html", map[string]string{"Server": "edge"})),
		// Secondary resource with a different type must not replace the document.
		documentLogMessage(t, "Network.responseReceived", map[string]interface{}{
			"frameId": "frame-1", "loaderId": "loader-1", "type": "Image",
			"response": map[string]interface{}{"url": "https://example.test/logo.png", "status": 404},
		}),
		// Iframe document must not replace the top-level document.
		documentLogMessage(t, "Network.responseReceived", responseParams("frame-2", "loader-2", "https://frame.test/", 500, "text/html", nil)),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if !outcome.HTTPStatusKnown || outcome.HTTPStatus != 403 {
		t.Fatalf("status = %d known=%v, want 403 known", outcome.HTTPStatus, outcome.HTTPStatusKnown)
	}
	if outcome.ServerHeader != "edge" || outcome.ContentType != "text/html" {
		t.Fatalf("metadata = %+v", outcome)
	}
	if outcome.Evidence != "performance_log" {
		t.Fatalf("evidence = %q", outcome.Evidence)
	}
}

func TestClassifyDocumentOutcomeRedirectChain(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/target"}
	entries := []log.Message{
		documentLogMessage(t, "Network.responseReceived", responseParams("frame-1", "loader-1", "https://example.test/go", 302, "text/html", nil)),
		documentLogMessage(t, "Network.responseReceived", responseParams("frame-1", "loader-1", "https://example.test/target", 200, "text/html", nil)),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if !outcome.HTTPStatusKnown || outcome.HTTPStatus != 200 {
		t.Fatalf("status = %+v", outcome)
	}
	if outcome.Redirects != 1 {
		t.Fatalf("redirects = %d, want 1", outcome.Redirects)
	}
	if outcome.ObservedURL != "https://example.test/target" {
		t.Fatalf("observed URL = %q", outcome.ObservedURL)
	}
}

func TestClassifyDocumentOutcomeTransportFailure(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/unreachable"}
	entries := []log.Message{
		// Realistic CDP: requestWillBeSent carries the frame/loader identity;
		// loadingFailed carries only requestId (and type/error fields).
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-main-1", "loader-1", "frame-1", "Document", "https://example.test/unreachable")),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-main-1", "Document", "net::ERR_NAME_NOT_RESOLVED", "", false)),
		// A failed image subresource must never replace the main-document
		// failure or be classified as the main document.
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-img-1", "loader-1", "frame-1", "Image", "https://example.test/logo.png")),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-img-1", "Image", "net::ERR_ABORTED", "", false)),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if outcome.HTTPStatusKnown {
		t.Fatalf("transport failure was marked as HTTP success: %+v", outcome)
	}
	if outcome.TransportFailure != "dns" {
		t.Fatalf("transport category = %q, want dns", outcome.TransportFailure)
	}
	if outcome.TransportError != "net::ERR_NAME_NOT_RESOLVED" {
		t.Fatalf("transport error = %q", outcome.TransportError)
	}
	if outcome.Evidence != "performance_log" {
		t.Fatalf("evidence = %q, want performance_log", outcome.Evidence)
	}
}

// TestClassifyDocumentOutcomeCorrelatesLoadingFailedByRequestID reproduces
// the reported classifier defect: loadingFailed has no frameId/loaderId and
// its requestId differs from the loaderId. It must still be correlated through
// the preceding requestWillBeSent event.
func TestClassifyDocumentOutcomeCorrelatesLoadingFailedByRequestID(t *testing.T) {
	outcome := &DocumentOutcome{
		RequestedURL: "https://example.test/certificate-error",
		EffectiveURL: "https://example.test/certificate-error",
	}
	entries := []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("request-42", "loader-17", "frame-main", "Document", "https://example.test/certificate-error")),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("request-42", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
	}
	classifyDocumentOutcome(entries, outcome, "frame-main", "loader-17")
	if outcome.HTTPStatusKnown || outcome.HTTPStatus != 0 {
		t.Fatalf("certificate failure invented an HTTP status: %+v", outcome)
	}
	if outcome.TransportFailure != "tls" {
		t.Fatalf("transport_failure = %q, want tls", outcome.TransportFailure)
	}
	if outcome.TransportError != "net::ERR_CERT_AUTHORITY_INVALID" {
		t.Fatalf("transport_error = %q", outcome.TransportError)
	}
	if outcome.Evidence != "performance_log" {
		t.Fatalf("evidence = %q, want performance_log", outcome.Evidence)
	}
}

func TestClassifyDocumentOutcomeTransportFailureCategories(t *testing.T) {
	for _, tc := range []struct {
		name     string
		error    string
		blocked  string
		canceled bool
		want     string
	}{
		{"cert authority", "net::ERR_CERT_AUTHORITY_INVALID", "", false, "tls"},
		{"cert date", "net::ERR_CERT_DATE_INVALID", "", false, "tls"},
		{"cert common name", "net::ERR_CERT_COMMON_NAME_INVALID", "", false, "tls"},
		{"ssl protocol", "net::ERR_SSL_PROTOCOL_ERROR", "", false, "tls"},
		{"tls alt name", "net::ERR_TLS_CERT_ALTNAME_INVALID", "", false, "tls"},
		{"dns", "net::ERR_NAME_NOT_RESOLVED", "", false, "dns"},
		{"connection refused", "net::ERR_CONNECTION_REFUSED", "", false, "connection"},
		{"connection reset", "net::ERR_CONNECTION_RESET", "", false, "connection"},
		{"connection failed", "net::ERR_CONNECTION_FAILED", "", false, "connection"},
		{"proxy connection failed", "net::ERR_PROXY_CONNECTION_FAILED", "", false, "connection"},
		{"tunnel connection failed", "net::ERR_TUNNEL_CONNECTION_FAILED", "", false, "connection"},
		{"connection timeout", "net::ERR_CONNECTION_TIMED_OUT", "", false, "connection"},
		{"blocked", "", "inspector", false, "blocked"},
		{"blocked by client", "net::ERR_BLOCKED_BY_CLIENT", "", false, "blocked"},
		{"aborted", "net::ERR_ABORTED", "", false, "canceled"},
		{"canceled flag", "", "", true, "canceled"},
		{"other network", "net::ERR_FAILED", "", false, "network"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outcome := &DocumentOutcome{
				RequestedURL: "https://example.test/page",
				EffectiveURL: "https://example.test/page",
			}
			entries := []log.Message{
				documentLogMessage(t, "Network.requestWillBeSent",
					requestWillBeSentParams("req-cat", "loader-cat", "frame-cat", "Document", "https://example.test/page")),
				documentLogMessage(t, "Network.loadingFailed",
					loadingFailedParams("req-cat", "Document", tc.error, tc.blocked, tc.canceled)),
			}
			classifyDocumentOutcome(entries, outcome, "frame-cat", "loader-cat")
			if outcome.TransportFailure != tc.want {
				t.Fatalf("transport_failure = %q, want %q (outcome=%+v)", outcome.TransportFailure, tc.want, outcome)
			}
			if outcome.HTTPStatusKnown {
				t.Fatalf("transport failure set HTTP status known: %+v", outcome)
			}
		})
	}
}

func TestClassifyDocumentOutcomeIgnoresFailedSubresourcesAndIframes(t *testing.T) {
	t.Run("failed subresources do not hide genuine HTTP response", func(t *testing.T) {
		outcome := &DocumentOutcome{EffectiveURL: "https://example.test/page"}
		entries := []log.Message{
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-doc", "loader-1", "frame-1", "Document", "https://example.test/page")),
			documentLogMessage(t, "Network.responseReceived",
				responseParams("frame-1", "loader-1", "https://example.test/page", 503, "text/html", map[string]string{"Server": "edge"})),
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-css", "loader-1", "frame-1", "Stylesheet", "https://example.test/app.css")),
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("req-css", "Stylesheet", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-xhr", "loader-1", "frame-1", "XHR", "https://example.test/api")),
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("req-xhr", "XHR", "net::ERR_FAILED", "", false)),
		}
		classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
		if !outcome.HTTPStatusKnown || outcome.HTTPStatus != 503 {
			t.Fatalf("genuine HTTP 503 response was not preserved: %+v", outcome)
		}
		if outcome.TransportFailure != "" {
			t.Fatalf("subresource failure classified as main-document failure: %+v", outcome)
		}
	})

	t.Run("failed iframe document is not main document", func(t *testing.T) {
		outcome := &DocumentOutcome{EffectiveURL: "https://example.test/page"}
		entries := []log.Message{
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-main", "loader-1", "frame-1", "Document", "https://example.test/page")),
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-frame", "loader-frame", "frame-2", "Document", "https://frame.test/")),
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("req-frame", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
		}
		classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
		if outcome.TransportFailure != "" || outcome.HTTPStatusKnown {
			t.Fatalf("iframe failure was attributed to the main document: %+v", outcome)
		}
		if outcome.Evidence != "performance_log_no_document_response" {
			t.Fatalf("evidence = %q", outcome.Evidence)
		}
	})

	t.Run("stale loader failure is ignored", func(t *testing.T) {
		outcome := &DocumentOutcome{EffectiveURL: "https://example.test/page"}
		entries := []log.Message{
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-old", "loader-old", "frame-1", "Document", "https://example.test/page")),
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("req-old", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-current", "loader-1", "frame-1", "Document", "https://example.test/page")),
		}
		classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
		if outcome.TransportFailure != "" {
			t.Fatalf("stale loader failure was attributed to current navigation: %+v", outcome)
		}
	})

	t.Run("incomplete correlation is not guessed", func(t *testing.T) {
		outcome := &DocumentOutcome{
			RequestedURL: "https://example.test/page",
			EffectiveURL: "https://example.test/page",
		}
		entries := []log.Message{
			// loadingFailed with no matching requestWillBeSent: incomplete
			// telemetry must not be guessed as a main-document failure.
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("missing-request", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
			// loadingFailed with no requestId at all is unproven as well.
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("", "Document", "net::ERR_NAME_NOT_RESOLVED", "", false)),
		}
		classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
		if outcome.TransportFailure != "" {
			t.Fatalf("incomplete correlation invented a transport failure: %+v", outcome)
		}
		if outcome.Evidence != "performance_log_no_document_response" {
			t.Fatalf("evidence = %q", outcome.Evidence)
		}
	})

	t.Run("request event missing frame identity is unproven", func(t *testing.T) {
		outcome := &DocumentOutcome{EffectiveURL: "https://example.test/page"}
		entries := []log.Message{
			documentLogMessage(t, "Network.requestWillBeSent",
				requestWillBeSentParams("req-no-frame", "loader-1", "", "Document", "https://example.test/page")),
			documentLogMessage(t, "Network.loadingFailed",
				loadingFailedParams("req-no-frame", "Document", "net::ERR_NAME_NOT_RESOLVED", "", false)),
		}
		classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
		if outcome.TransportFailure != "" {
			t.Fatalf("unproven request was classified as main document: %+v", outcome)
		}
	})
}

func TestClassifyDocumentOutcomeRedirectFollowedByCertificateFailure(t *testing.T) {
	outcome := &DocumentOutcome{
		RequestedURL: "http://example.test/start",
		EffectiveURL: "https://example.test/start",
	}
	first := requestWillBeSentParams("req-chain", "loader-chain", "frame-chain", "Document", "http://example.test/start")
	second := requestWillBeSentParams("req-chain", "loader-chain", "frame-chain", "Document", "https://example.test/start")
	second["redirectResponse"] = map[string]interface{}{
		"url":    "http://example.test/start",
		"status": 302,
	}
	entries := []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent", first),
		documentLogMessage(t, "Network.requestWillBeSent", second),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-chain", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
	}
	classifyDocumentOutcome(entries, outcome, "frame-chain", "loader-chain")
	if outcome.TransportFailure != "tls" {
		t.Fatalf("redirect-then-certificate failure = %+v, want tls", outcome)
	}
	if outcome.HTTPStatusKnown {
		t.Fatalf("redirect certificate failure invented HTTP status: %+v", outcome)
	}
	if outcome.Redirects != 1 {
		t.Fatalf("redirects = %d, want 1", outcome.Redirects)
	}
}

func TestClassifyDocumentOutcomeCorrelatesErrorDocumentLoaderReplacement(t *testing.T) {
	const target = "https://example.test/protected"
	outcome := &DocumentOutcome{RequestedURL: target, EffectiveURL: target}
	request := documentLogMessage(t, "Network.requestWillBeSent",
		requestWillBeSentParams("request-nav", "loader-nav", "frame-main", "Document", target))
	failure := documentLogMessage(t, "Network.loadingFailed",
		loadingFailedParams("request-nav", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false))
	frameNavigated := documentLogMessage(t, "Page.frameNavigated", map[string]interface{}{
		"frame": map[string]interface{}{
			"id":             "frame-main",
			"loaderId":       "loader-error",
			"url":            "chrome-error://chromewebdata/",
			"unreachableUrl": target,
		},
	})
	// The failed navigation's request loader differs from the committed
	// chrome-error document loader reported by Page.getFrameTree.
	classifyDocumentOutcome([]log.Message{request, failure, frameNavigated}, outcome, "frame-main", "loader-error")
	if outcome.TransportFailure != "tls" || outcome.TransportError != "net::ERR_CERT_AUTHORITY_INVALID" {
		t.Fatalf("failed navigation outcome = %+v, want tls certificate failure", outcome)
	}
	if outcome.HTTPStatusKnown {
		t.Fatalf("failed navigation invented HTTP status: %+v", outcome)
	}
}

func TestClassifyDocumentOutcomeErrorDocumentWithoutPageEvents(t *testing.T) {
	const target = "https://example.test/protected"
	outcome := &DocumentOutcome{RequestedURL: target, EffectiveURL: target, ErrorDocument: true}
	request := documentLogMessage(t, "Network.requestWillBeSent",
		requestWillBeSentParams("request-nav", "loader-nav", "frame-main", "Document", target))
	failure := documentLogMessage(t, "Network.loadingFailed",
		loadingFailedParams("request-nav", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false))
	// CollectXHR/page events may be disabled; the live document.URL evidence
	// still proves that the loader replacement belongs to this error document.
	classifyDocumentOutcome([]log.Message{request, failure}, outcome, "frame-main", "loader-error")
	if outcome.TransportFailure != "tls" || outcome.TransportError != "net::ERR_CERT_AUTHORITY_INVALID" {
		t.Fatalf("outcome = %+v, want tls without Page.frameNavigated", outcome)
	}
}

func TestClassifyDocumentOutcomePreservesObservedSecurityState(t *testing.T) {
	outcome := &DocumentOutcome{
		RequestedURL: "https://self-signed.example.test/",
		EffectiveURL: "https://self-signed.example.test/",
	}
	params := responseParams("frame-1", "loader-1", "https://self-signed.example.test/", 200, "text/html", nil)
	params["response"].(map[string]interface{})["securityState"] = "insecure"
	entries := []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-sec", "loader-1", "frame-1", "Document", "https://self-signed.example.test/")),
		documentLogMessage(t, "Network.responseReceived", params),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if !outcome.HTTPStatusKnown || outcome.HTTPStatus != 200 {
		t.Fatalf("accepted insecure-certificate document status = %+v", outcome)
	}
	if outcome.TransportFailure != "" {
		t.Fatalf("successful navigation with acceptInsecureCerts set transport_failure: %+v", outcome)
	}
	if outcome.SecurityState != "insecure" {
		t.Fatalf("observed security_state = %q, want insecure", outcome.SecurityState)
	}
}

func TestClassifyDocumentOutcomeUnknownIsNot200(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/no-logs"}
	classifyDocumentOutcome(nil, outcome, "", "")
	if outcome.HTTPStatusKnown || outcome.HTTPStatus != 0 {
		t.Fatalf("unknown status = %+v", outcome)
	}
	if outcome.Evidence != "performance_log_no_document_response" {
		t.Fatalf("evidence = %q", outcome.Evidence)
	}
}

func TestTransportFailureCategoryBounded(t *testing.T) {
	tests := []struct {
		errorText string
		blocked   string
		want      string
	}{
		{"net::ERR_NAME_NOT_RESOLVED", "", "dns"},
		{"net::ERR_CONNECTION_REFUSED", "", "connection"},
		{"net::ERR_CERT_DATE_INVALID", "", "tls"},
		{"net::ERR_ABORTED", "", "canceled"},
		{"", "inspector", "blocked"},
		{"net::ERR_FAILED", "", "network"},
	}
	for _, tt := range tests {
		if got := transportFailureCategory(tt.errorText, tt.blocked); got != tt.want {
			t.Errorf("category(%q,%q) = %q, want %q", tt.errorText, tt.blocked, got, tt.want)
		}
	}
}

func TestBoundedOutcomeURLRedactsSensitiveQuery(t *testing.T) {
	got := boundedOutcomeURL("https://example.test/page?token=abc&visible=yes&session_id=xyz")
	if strings.Contains(got, "abc") || strings.Contains(got, "xyz") {
		t.Fatalf("sensitive query value survived: %s", got)
	}
	if !strings.Contains(got, "visible=yes") {
		t.Fatalf("non-sensitive query value was removed: %s", got)
	}
	if !strings.Contains(got, "REDACTED") {
		t.Fatalf("redaction marker missing: %s", got)
	}
}

func TestClassifyDocumentOutcomeUsesRedirectResponse(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/target"}
	params := responseParams("frame-1", "loader-1", "https://example.test/target", 200, "text/html", nil)
	params["response"].(map[string]interface{})["redirectResponse"] = map[string]interface{}{
		"url":    "https://example.test/go",
		"status": 302,
	}
	entries := []log.Message{documentLogMessage(t, "Network.responseReceived", params)}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if !outcome.HTTPStatusKnown || outcome.HTTPStatus != 200 {
		t.Fatalf("status = %+v", outcome)
	}
	if outcome.Redirects != 1 {
		t.Fatalf("redirects = %d, want 1", outcome.Redirects)
	}
}

func TestClassifyDocumentOutcomeRejectsMissingFrameIdentity(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/page"}
	params := responseParams("", "", "https://example.test/page", 200, "text/html", nil)
	entries := []log.Message{documentLogMessage(t, "Network.responseReceived", params)}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if outcome.HTTPStatusKnown {
		t.Fatalf("missing frame identity was attached to top-level document: %+v", outcome)
	}
	if outcome.Evidence != "performance_log_no_document_response" {
		t.Fatalf("evidence = %q", outcome.Evidence)
	}
}

func TestClassifyDocumentOutcomeURLOnlyEvidence(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/page"}
	params := responseParams("", "", "https://example.test/page", 200, "text/html", nil)
	entries := []log.Message{documentLogMessage(t, "Network.responseReceived", params)}
	classifyDocumentOutcome(entries, outcome, "", "")
	if !outcome.HTTPStatusKnown || outcome.HTTPStatus != 200 {
		t.Fatalf("URL-only outcome = %+v", outcome)
	}
	if outcome.Evidence != "performance_log_url_only" {
		t.Fatalf("evidence = %q", outcome.Evidence)
	}
}

func TestDocumentValidationDiagnosticsDistinguishOutcomes(t *testing.T) {
	ctx := &ProcessContext{}
	ctx.setCurrentDocumentOutcome(&DocumentOutcome{})
	ctx.setCurrentDocumentValidation(ValidationStatus{Valid: true})
	if got := ctx.currentDocumentOutcomeSnapshot().Validation; got != "not_configured" {
		t.Fatalf("not configured = %q", got)
	}
	ctx.setCurrentDocumentOutcome(&DocumentOutcome{})
	ctx.setCurrentDocumentValidation(ValidationStatus{Valid: true, Configured: true})
	if got := ctx.currentDocumentOutcomeSnapshot().Validation; got != "passed" {
		t.Fatalf("passed = %q", got)
	}
	ctx.setCurrentDocumentOutcome(&DocumentOutcome{})
	ctx.setCurrentDocumentValidation(ValidationStatus{Valid: true, Configured: true, Reason: "validation evaluation error; fail-open"})
	if got := ctx.currentDocumentOutcomeSnapshot().Validation; got != "fail_open" {
		t.Fatalf("fail-open = %q", got)
	}
	ctx.setCurrentDocumentOutcome(&DocumentOutcome{})
	ctx.setCurrentDocumentValidation(ValidationStatus{Valid: true, Configured: true, Action: VALogOnly})
	if got := ctx.currentDocumentOutcomeSnapshot().Validation; got != "log_only" {
		t.Fatalf("log-only = %q", got)
	}
	for action, want := range map[ValidationAction]string{
		VASkip:  "failed_skip",
		VAFail:  "failed_fail",
		VARetry: "failed_retry",
		VANone:  "failed",
	} {
		ctx.setCurrentDocumentOutcome(&DocumentOutcome{})
		ctx.setCurrentDocumentValidation(ValidationStatus{Valid: false, Configured: true, Action: action})
		if got := ctx.currentDocumentOutcomeSnapshot().Validation; got != want {
			t.Fatalf("validation action %q = %q, want %q", action, got, want)
		}
	}
}

func TestRefreshDocumentOutcomeDoesNotCarryStatusToActionDestination(t *testing.T) {
	ctx := &ProcessContext{wd: &validationFlowDriver{}}
	ctx.setCurrentDocumentOutcome(&DocumentOutcome{
		RequestedURL:     "https://example.test/start",
		EffectiveURL:     "https://example.test/start",
		HTTPStatus:       200,
		HTTPStatusKnown:  true,
		Validation:       "passed",
		ValidationReason: "",
	})
	ctx.refreshDocumentOutcomeAfterActions("https://example.test/start", "https://example.test/action-target")
	got := ctx.currentDocumentOutcomeSnapshot()
	if got == nil {
		t.Fatal("outcome missing after refresh")
	}
	if got.HTTPStatusKnown {
		t.Fatalf("previous status leaked to action destination: %+v", got)
	}
	if got.Validation != "not_applicable_after_actions" {
		t.Fatalf("validation = %q, want not_applicable_after_actions", got.Validation)
	}
}

func TestBoundedOutcomeURLRemovesUserInfoWithoutQuery(t *testing.T) {
	got := boundedOutcomeURL("https://user:pass@example.test/page")
	if strings.Contains(got, "user") || strings.Contains(got, "pass") || strings.Contains(got, "@") {
		t.Fatalf("userinfo survived outcome redaction: %q", got)
	}
	if got != "https://example.test/page" {
		t.Fatalf("unexpected redacted URL: %q", got)
	}
}

func TestClassifyDocumentOutcomeDoesNotDoubleCountRedirectChain(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/target"}
	redirect := responseParams("frame-1", "loader-1", "https://example.test/go", 302, "text/html", nil)
	redirect["response"].(map[string]interface{})["requestId"] = "req-1"
	final := responseParams("frame-1", "loader-1", "https://example.test/target", 200, "text/html", nil)
	final["response"].(map[string]interface{})["requestId"] = "req-1"
	final["response"].(map[string]interface{})["redirectResponse"] = map[string]interface{}{
		"url": "https://example.test/go", "status": 302,
	}
	entries := []log.Message{
		documentLogMessage(t, "Network.responseReceived", redirect),
		documentLogMessage(t, "Network.responseReceived", final),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if outcome.Redirects != 1 {
		t.Fatalf("redirects = %d, want 1", outcome.Redirects)
	}
}

func TestClassifyDocumentOutcomeDoesNotReportRedirectAsFinalDocument(t *testing.T) {
	outcome := &DocumentOutcome{EffectiveURL: "https://example.test/target"}
	entries := []log.Message{
		documentLogMessage(t, "Network.responseReceived", responseParams("frame-1", "loader-1", "https://example.test/go", 302, "text/html", nil)),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if outcome.HTTPStatusKnown {
		t.Fatalf("redirect was reported as the final document status: %+v", outcome)
	}
	if outcome.Redirects != 1 {
		t.Fatalf("redirects = %d, want 1", outcome.Redirects)
	}
	if outcome.Evidence != "performance_log_no_document_response" {
		t.Fatalf("evidence = %q", outcome.Evidence)
	}
}
