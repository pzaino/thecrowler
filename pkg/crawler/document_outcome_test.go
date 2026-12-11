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
		documentLogMessage(t, "Network.loadingFailed", map[string]interface{}{
			"frameId": "frame-1", "loaderId": "loader-1", "type": "Document",
			"errorText": "net::ERR_NAME_NOT_RESOLVED",
		}),
		documentLogMessage(t, "Network.loadingFailed", map[string]interface{}{
			"frameId": "frame-1", "loaderId": "loader-1", "type": "Image",
			"errorText": "net::ERR_ABORTED",
		}),
	}
	classifyDocumentOutcome(entries, outcome, "frame-1", "loader-1")
	if outcome.HTTPStatusKnown {
		t.Fatalf("transport failure was marked as HTTP success: %+v", outcome)
	}
	if outcome.TransportFailure != "dns" {
		t.Fatalf("transport category = %q, want dns", outcome.TransportFailure)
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
