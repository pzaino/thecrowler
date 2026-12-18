package crawler

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-auxiliaries/selenium/log"
)

// rawBrowserResponse404Log is a realistic Selenium performance-log entry for a
// CDP Network.responseReceived event whose HTTP status is the browser-native
// numeric `status` property.
const rawBrowserResponse404Log = `{
	"message": {
		"method": "Network.responseReceived",
		"params": {
			"requestId": "req-main-404",
			"loaderId": "loader-main",
			"timestamp": 1700000000.125,
			"type": "Document",
			"frameId": "frame-main",
			"response": {
				"url": "https://example.test/missing-page",
				"status": 404,
				"statusText": "Not Found",
				"headers": {
					"content-type": "text/html; charset=utf-8",
					"cache-control": "no-store",
					"x-trace-id": "trace-404"
				},
				"mimeType": "text/html",
				"protocol": "http/1.1",
				"remoteIPAddress": "203.0.113.10",
				"remotePort": 443,
				"responseTime": 12.5,
				"securityState": "secure",
				"securityDetails": {
					"protocol": "TLS 1.3",
					"keyExchange": "X25519",
					"cipher": "AES_128_GCM",
					"issuer": "Example CA",
					"subjectName": "example.test",
					"sanList": ["example.test", "www.example.test"],
					"validFrom": 1690000000,
					"validTo": 1720000000
				},
				"timing": {
					"requestTime": 1700000000.0,
					"sendStart": 1.5,
					"sendEnd": 2.0,
					"receiveHeadersEnd": 15.5
				},
				"blockedCookies": [{
					"blockedReasons": ["SecureOnly"],
					"cookieLine": "session=redacted; Secure",
					"cookie": {
						"name": "session",
						"value": "redacted",
						"domain": "example.test",
						"path": "/",
						"secure": true,
						"httpOnly": true
					}
				}]
			}
		}
	},
	"webview": "webview-main"
}`

func rawResponseLogWithStatus(statusFragment, responseType, url, statusText string) string {
	statusField := ""
	if statusFragment != "" {
		statusField = `,"status":` + statusFragment
	}
	return `{
		"message": {
			"method": "Network.responseReceived",
			"params": {
				"requestId": "req-1",
				"loaderId": "loader-1",
				"timestamp": 1700000000.125,
				"type": "` + responseType + `",
				"frameId": "frame-main",
				"response": {
					"url": "` + url + `"` + statusField + `,
					"statusText": "` + statusText + `",
					"headers": {
						"content-type": "application/octet-stream",
						"x-preserved": "yes"
					},
					"mimeType": "application/octet-stream",
					"protocol": "http/1.1"
				}
			}
		}
	}`
}

func performanceMessagesForRawLogs(rawLogs ...string) []log.Message {
	messages := make([]log.Message, len(rawLogs))
	base := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	for i, raw := range rawLogs {
		messages[i] = perfMessage(base.Add(time.Duration(i)*time.Second), raw)
	}
	return messages
}

func collectStatusLogs(t *testing.T, rawLogs ...string) *PageInfo {
	t.Helper()
	ctx := &ProcessContext{wd: &performanceLogDriver{entries: performanceMessagesForRawLogs(rawLogs...)}}
	pageInfo := &PageInfo{}
	collectPageLogs(ctx, pageInfo)
	return pageInfo
}

func responseMapFromJSON(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode serialized JSON: %v", err)
	}
	return decoded
}

func TestLogResponseInfoCodecReadsNativeStatusAndPreservesCompatibility(t *testing.T) {
	t.Run("raw browser response decodes metadata and canonical status", func(t *testing.T) {
		var event struct {
			Message struct {
				Method string    `json:"method"`
				Params LogParams `json:"params"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(rawBrowserResponse404Log), &event); err != nil {
			t.Fatalf("decode raw browser log: %v", err)
		}
		info := event.Message.Params.ResponseInfo
		if info.StatusCode != 404 {
			t.Fatalf("StatusCode = %d, want 404", info.StatusCode)
		}
		if event.Message.Params.RequestInfo.StatusCode != 0 {
			t.Fatalf("request StatusCode = %d, want untouched zero", event.Message.Params.RequestInfo.StatusCode)
		}
		if info.URL != "https://example.test/missing-page" || info.StatusText != "Not Found" {
			t.Fatalf("url/statusText = %q/%q", info.URL, info.StatusText)
		}
		if info.Headers["content-type"] != "text/html; charset=utf-8" ||
			info.Headers["cache-control"] != "no-store" ||
			info.Headers["x-trace-id"] != "trace-404" {
			t.Fatalf("headers not preserved: %#v", info.Headers)
		}
		if info.MimeType != "text/html" || info.Protocol != "http/1.1" ||
			info.RemoteIPAddress != "203.0.113.10" || info.RemotePort != 443 ||
			info.ResponseTime != 12.5 || info.SecurityState != "secure" {
			t.Fatalf("response metadata not preserved: %+v", info)
		}
		if info.SecurityDetails.Protocol != "TLS 1.3" ||
			info.SecurityDetails.Cipher != "AES_128_GCM" ||
			info.SecurityDetails.Issuer != "Example CA" ||
			len(info.SecurityDetails.SANList) != 2 {
			t.Fatalf("security details not preserved: %+v", info.SecurityDetails)
		}
		if info.Timing.RequestTime != 1700000000.0 || info.Timing.SendStart != 1.5 ||
			info.Timing.SendEnd != 2.0 || info.Timing.ReceiveHeadersEnd != 15.5 {
			t.Fatalf("timing not preserved: %+v", info.Timing)
		}
		if len(info.BlockedCookies) != 1 || info.BlockedCookies[0].CookieLine != "session=redacted; Secure" {
			t.Fatalf("blocked cookies not preserved: %+v", info.BlockedCookies)
		}
		if event.Message.Params.RequestID != "req-main-404" ||
			event.Message.Params.Type != "Document" ||
			event.Message.Params.FrameID != "frame-main" ||
			event.Message.Params.LoaderID != "loader-main" ||
			event.Message.Params.TimeStamp != 1700000000.125 {
			t.Fatalf("log params not preserved: %+v", event.Message.Params)
		}

		encoded, err := json.Marshal(info)
		if err != nil {
			t.Fatalf("marshal LogResponseInfo: %v", err)
		}
		decoded := responseMapFromJSON(t, encoded)
		if got := decoded["status"]; got != float64(404) {
			t.Fatalf("serialized status = %#v, want 404", got)
		}
		if got := decoded["statusCode"]; got != float64(404) {
			t.Fatalf("serialized compatibility alias statusCode = %#v, want 404", got)
		}
		if decoded["url"] != "https://example.test/missing-page" || decoded["statusText"] != "Not Found" {
			t.Fatalf("serialized metadata lost: %s", encoded)
		}
	})

	t.Run("historical statusCode input and canonical precedence", func(t *testing.T) {
		var legacy LogResponseInfo
		if err := json.Unmarshal([]byte(`{"url":"https://example.test/legacy","statusCode":201,"statusText":"Created","headers":{"x-test":"1"}}`), &legacy); err != nil {
			t.Fatalf("unmarshal historical statusCode: %v", err)
		}
		if legacy.StatusCode != 201 || legacy.URL != "https://example.test/legacy" ||
			legacy.StatusText != "Created" || legacy.Headers["x-test"] != "1" {
			t.Fatalf("historical alias did not populate canonical field: %+v", legacy)
		}

		var both LogResponseInfo
		if err := json.Unmarshal([]byte(`{"url":"https://example.test/both","status":404,"statusCode":500}`), &both); err != nil {
			t.Fatalf("unmarshal both spellings: %v", err)
		}
		if both.StatusCode != 404 {
			t.Fatalf("both spellings resolved to %d, want canonical 404", both.StatusCode)
		}
	})

	t.Run("alias always derives from the same field", func(t *testing.T) {
		info := LogResponseInfo{StatusCode: 429, URL: "https://example.test/rate-limited"}
		for _, status := range []int{429, 500, 0} {
			info.StatusCode = status
			encoded, err := json.Marshal(info)
			if err != nil {
				t.Fatalf("marshal status %d: %v", status, err)
			}
			decoded := responseMapFromJSON(t, encoded)
			if decoded["status"] != float64(status) || decoded["statusCode"] != float64(status) {
				t.Fatalf("status %d serialized as status=%#v statusCode=%#v", status, decoded["status"], decoded["statusCode"])
			}
			var roundTrip LogResponseInfo
			if err := json.Unmarshal(encoded, &roundTrip); err != nil {
				t.Fatalf("unmarshal status %d: %v", status, err)
			}
			if roundTrip.StatusCode != status {
				t.Fatalf("round-trip status = %d, want %d", roundTrip.StatusCode, status)
			}
		}
	})

	t.Run("request log keeps its existing statusCode field", func(t *testing.T) {
		encoded, err := json.Marshal(LogRequestInfo{StatusCode: 418, URL: "https://example.test/request"})
		if err != nil {
			t.Fatalf("marshal LogRequestInfo: %v", err)
		}
		decoded := responseMapFromJSON(t, encoded)
		if decoded["statusCode"] != float64(418) {
			t.Fatalf("request statusCode = %#v, want 418", decoded["statusCode"])
		}
		if _, exists := decoded["status"]; exists {
			t.Fatalf("LogRequestInfo unexpectedly gained response status field: %s", encoded)
		}
	})
}

func TestCollectPageLogsReadsBrowserNativeResponseStatuses(t *testing.T) {
	statuses := []int{200, 201, 204, 301, 302, 403, 404, 429, 500}
	for _, want := range statuses {
		t.Run(fmt.Sprintf("status_%d", want), func(t *testing.T) {
			raw := rawResponseLogWithStatus(fmt.Sprintf("%d", want), "Document", "https://example.test/status", "status text")
			pageInfo := collectStatusLogs(t, raw)
			if len(pageInfo.PerfInfo.LogEntries) != 1 {
				t.Fatalf("log entries = %d, want 1", len(pageInfo.PerfInfo.LogEntries))
			}
			entry := pageInfo.PerfInfo.LogEntries[0]
			if entry.Message.Method != "Network.responseReceived" {
				t.Fatalf("method = %q", entry.Message.Method)
			}
			if got := entry.Message.Params.ResponseInfo.StatusCode; got != want {
				t.Fatalf("StatusCode = %d, want %d", got, want)
			}
			encoded, err := json.Marshal(entry)
			if err != nil {
				t.Fatalf("marshal log entry: %v", err)
			}
			if !strings.Contains(string(encoded), fmt.Sprintf(`"status":%d`, want)) {
				t.Fatalf("serialized log entry missing canonical status: %s", encoded)
			}
			if !strings.Contains(string(encoded), fmt.Sprintf(`"statusCode":%d`, want)) {
				t.Fatalf("serialized log entry missing consistent legacy alias: %s", encoded)
			}
		})
	}

	t.Run("literal raw 404 log preserves full response", func(t *testing.T) {
		pageInfo := collectStatusLogs(t, rawBrowserResponse404Log)
		if len(pageInfo.PerfInfo.LogEntries) != 1 {
			t.Fatalf("log entries = %d, want 1", len(pageInfo.PerfInfo.LogEntries))
		}
		entry := pageInfo.PerfInfo.LogEntries[0]
		info := entry.Message.Params.ResponseInfo
		if info.StatusCode != 404 || info.URL != "https://example.test/missing-page" ||
			info.StatusText != "Not Found" || info.Headers["x-trace-id"] != "trace-404" ||
			info.SecurityDetails.Issuer != "Example CA" || info.Timing.ReceiveHeadersEnd != 15.5 {
			t.Fatalf("raw response fields not preserved: %+v", info)
		}
		if entry.Webview != "webview-main" {
			t.Fatalf("webview = %q", entry.Webview)
		}
	})
}

func TestCollectPageLogsKeepsMainAndSubresourceStatusesIndependent(t *testing.T) {
	rawLogs := []string{
		rawResponseLogWithStatus("404", "Document", "https://example.test/page", "Not Found"),
		rawResponseLogWithStatus("200", "Script", "https://example.test/app.js", "OK"),
		rawResponseLogWithStatus("403", "Stylesheet", "https://example.test/app.css", "Forbidden"),
		rawResponseLogWithStatus("500", "Image", "https://example.test/logo.png", "Internal Server Error"),
	}
	pageInfo := collectStatusLogs(t, rawLogs...)
	if len(pageInfo.PerfInfo.LogEntries) != len(rawLogs) {
		t.Fatalf("log entries = %d, want %d", len(pageInfo.PerfInfo.LogEntries), len(rawLogs))
	}
	want := []struct {
		url    string
		status int
		kind   string
	}{
		{"https://example.test/page", 404, "Document"},
		{"https://example.test/app.js", 200, "Script"},
		{"https://example.test/app.css", 403, "Stylesheet"},
		{"https://example.test/logo.png", 500, "Image"},
	}
	for i, expected := range want {
		entry := pageInfo.PerfInfo.LogEntries[i]
		info := entry.Message.Params.ResponseInfo
		if info.URL != expected.url || info.StatusCode != expected.status ||
			entry.Message.Params.Type != expected.kind {
			t.Fatalf("entry %d = url %q status %d type %q, want %+v",
				i, info.URL, info.StatusCode, entry.Message.Params.Type, expected)
		}
		if info.StatusText == "" || info.Headers["x-preserved"] != "yes" {
			t.Fatalf("entry %d lost response metadata: %+v", i, info)
		}
	}
}

func TestCollectPageLogsUnknownAndMalformedStatusesStayUnknown(t *testing.T) {
	t.Run("missing status remains unknown without losing metadata", func(t *testing.T) {
		raw := rawResponseLogWithStatus("", "Document", "https://example.test/no-status", "OK")
		pageInfo := collectStatusLogs(t, raw)
		if len(pageInfo.PerfInfo.LogEntries) != 1 {
			t.Fatalf("log entries = %d, want 1", len(pageInfo.PerfInfo.LogEntries))
		}
		info := pageInfo.PerfInfo.LogEntries[0].Message.Params.ResponseInfo
		if info.StatusCode != 0 {
			t.Fatalf("StatusCode = %d, want unknown 0", info.StatusCode)
		}
		if info.URL != "https://example.test/no-status" || info.StatusText != "OK" ||
			info.Headers["x-preserved"] != "yes" {
			t.Fatalf("metadata lost when status is missing: %+v", info)
		}
	})

	malformed := []struct {
		name     string
		fragment string
	}{
		{"string", `"404"`},
		{"non_numeric_string", `"not-a-status"`},
		{"null", `null`},
		{"object", `{"code":404}`},
		{"array", `[404]`},
		{"boolean", `true`},
		{"fraction", `404.5`},
		{"overflow", `999999999999999999999999999999999`},
	}
	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			raw := rawResponseLogWithStatus(tc.fragment, "XHR", "https://example.test/malformed", "Broken")
			pageInfo := collectStatusLogs(t, raw)
			if len(pageInfo.PerfInfo.LogEntries) != 1 {
				t.Fatalf("log entries = %d, want 1", len(pageInfo.PerfInfo.LogEntries))
			}
			info := pageInfo.PerfInfo.LogEntries[0].Message.Params.ResponseInfo
			if info.StatusCode != 0 {
				t.Fatalf("StatusCode = %d, want unknown 0 for malformed status", info.StatusCode)
			}
			if info.URL != "https://example.test/malformed" || info.StatusText != "Broken" ||
				info.Headers["x-preserved"] != "yes" {
				t.Fatalf("metadata lost for malformed status: %+v", info)
			}
			if _, err := json.Marshal(pageInfo); err != nil {
				t.Fatalf("marshal page info after malformed status: %v", err)
			}
		})
	}

	t.Run("malformed log entry does not prevent later responses", func(t *testing.T) {
		bad := `{"message":{"method":"Network.responseReceived","params":{"response":{"url":"https://example.test/bad","status":`
		good := rawResponseLogWithStatus("200", "Script", "https://example.test/good.js", "OK")
		pageInfo := collectStatusLogs(t, bad, good)
		if len(pageInfo.PerfInfo.LogEntries) != 1 {
			t.Fatalf("log entries = %d, want only the valid entry", len(pageInfo.PerfInfo.LogEntries))
		}
		info := pageInfo.PerfInfo.LogEntries[0].Message.Params.ResponseInfo
		if info.URL != "https://example.test/good.js" || info.StatusCode != 200 {
			t.Fatalf("valid entry after malformed one = %+v", info)
		}
	})
}

func TestCollectPageLogsIfEnabledHonorsCollectEventsFlag(t *testing.T) {
	driver := &performanceLogDriver{entries: performanceMessagesForRawLogs(rawBrowserResponse404Log)}
	pageInfo := &PageInfo{}
	ctx := &ProcessContext{wd: driver}
	ctx.config.Crawler.CollectPageEvents = false

	collectPageLogsIfEnabled(ctx, pageInfo)
	if len(pageInfo.PerfInfo.LogEntries) != 0 {
		t.Fatalf("collect_events=false collected %d log entries, want 0", len(pageInfo.PerfInfo.LogEntries))
	}

	ctx.config.Crawler.CollectPageEvents = true
	collectPageLogsIfEnabled(ctx, pageInfo)
	if len(pageInfo.PerfInfo.LogEntries) != 1 {
		t.Fatalf("collect_events=true collected %d log entries, want 1", len(pageInfo.PerfInfo.LogEntries))
	}
	if got := pageInfo.PerfInfo.LogEntries[0].Message.Params.ResponseInfo.StatusCode; got != 404 {
		t.Fatalf("enabled collection status = %d, want 404", got)
	}
}

type capturingJSONBArgument struct {
	value []byte
}

func (a *capturingJSONBArgument) Match(value driver.Value) bool {
	if !(jsonbSafeArgument{}).Match(value) {
		return false
	}
	switch typed := value.(type) {
	case []byte:
		a.value = append([]byte(nil), typed...)
	case string:
		a.value = []byte(typed)
	default:
		return false
	}
	return true
}

func TestWebObjectPersistencePreservesBrowserResponseStatus(t *testing.T) {
	pageInfo := collectStatusLogs(t,
		rawBrowserResponse404Log,
		rawResponseLogWithStatus("200", "Script", "https://example.test/app.js", "OK"),
	)
	if len(pageInfo.PerfInfo.LogEntries) != 2 {
		t.Fatalf("log entries = %d, want 2", len(pageInfo.PerfInfo.LogEntries))
	}
	pageInfo.URL = "https://example.test/missing-page"
	pageInfo.Title = "Missing page"
	pageInfo.BodyText = "page body for persistence"

	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}
	defer db.Close()
	mock.ExpectBegin()
	tx, err := db.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	captured := &capturingJSONBArgument{}
	mock.ExpectQuery(`(?s)INSERT INTO WebObjects`).
		WithArgs(sqlmock.AnyArg(), sqlmock.AnyArg(), sqlmock.AnyArg(), captured).
		WillReturnRows(sqlmock.NewRows([]string{"object_id"}).AddRow(42))
	mock.ExpectExec(`(?s)INSERT INTO WebObjectsIndex`).
		WithArgs(uint64(7), int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectCommit()

	objectID, details, _, err := insertOrUpdateWebObjects(tx, 7, pageInfo)
	if err != nil {
		t.Fatalf("insertOrUpdateWebObjects: %v", err)
	}
	if objectID != 42 {
		t.Fatalf("objectID = %d, want 42", objectID)
	}
	if len(captured.value) == 0 {
		t.Fatal("WebObjects details were not captured")
	}
	if string(captured.value) != string(details) {
		t.Fatalf("captured details differ from returned normalized details")
	}
	if !(jsonbSafeArgument{}).Match(details) {
		t.Fatalf("persisted details are not JSONB-safe: %s", details)
	}
	var stored struct {
		Performance PerformanceLog `json:"performance"`
	}
	if err := json.Unmarshal(details, &stored); err != nil {
		t.Fatalf("decode persisted details: %v", err)
	}
	if len(stored.Performance.LogEntries) != 2 {
		t.Fatalf("persisted log entries = %d, want 2", len(stored.Performance.LogEntries))
	}
	if got := stored.Performance.LogEntries[0].Message.Params.ResponseInfo.StatusCode; got != 404 {
		t.Fatalf("persisted main document status = %d, want 404", got)
	}
	if got := stored.Performance.LogEntries[1].Message.Params.ResponseInfo.StatusCode; got != 200 {
		t.Fatalf("persisted subresource status = %d, want 200", got)
	}

	var raw map[string]any
	if err := json.Unmarshal(details, &raw); err != nil {
		t.Fatalf("decode persisted raw details: %v", err)
	}
	performance, ok := raw["performance"].(map[string]any)
	if !ok {
		t.Fatalf("details.performance = %#v", raw["performance"])
	}
	logEntries, ok := performance["log_entries"].([]any)
	if !ok || len(logEntries) != 2 {
		t.Fatalf("details.performance.log_entries = %#v", performance["log_entries"])
	}
	mainResponse := logEntries[0].(map[string]any)["message"].(map[string]any)["params"].(map[string]any)["response"].(map[string]any)
	if mainResponse["status"] != float64(404) || mainResponse["statusCode"] != float64(404) {
		t.Fatalf("persisted canonical/alias status = %#v/%#v, want 404/404",
			mainResponse["status"], mainResponse["statusCode"])
	}
	if mainResponse["url"] != "https://example.test/missing-page" ||
		mainResponse["statusText"] != "Not Found" {
		t.Fatalf("persisted response metadata lost: %#v", mainResponse)
	}
	subresourceResponse := logEntries[1].(map[string]any)["message"].(map[string]any)["params"].(map[string]any)["response"].(map[string]any)
	if subresourceResponse["status"] != float64(200) || subresourceResponse["statusCode"] != float64(200) {
		t.Fatalf("persisted subresource canonical/alias status = %#v/%#v, want 200/200",
			subresourceResponse["status"], subresourceResponse["statusCode"])
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatalf("database expectations: %v", err)
	}
}
