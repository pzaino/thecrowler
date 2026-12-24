package crawler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	browser "github.com/pzaino/thecrowler/v2/pkg/browser"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func TestBrowserNavigationErrorDocumentURLDetection(t *testing.T) {
	for _, tc := range []struct {
		name string
		url  string
		want bool
	}{
		{"chromium error document", "chrome-error://chromewebdata/", true},
		{"chromium error without slash", "chrome-error://chromewebdata", true},
		{"edge error document", "edge-error://chromewebdata/", true},
		{"firefox network error", "about:neterror?e=nssBadCert&u=https%3A%2F%2Fexample.test%2F", true},
		{"firefox certificate error", "about:certerror?e=nssBadCert", true},
		{"legitimate https page", "https://example.test/privacy-error", false},
		{"legitimate about blank", "about:blank", false},
		{"legitimate about config", "about:config", false},
		{"empty", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isBrowserNavigationErrorDocumentURL(tc.url); got != tc.want {
				t.Fatalf("isBrowserNavigationErrorDocumentURL(%q) = %v, want %v", tc.url, got, tc.want)
			}
		})
	}
}

type navigationLinkElement struct {
	selenium.WebElement
	driver *navigationValidationDriver
}

func (e *navigationLinkElement) GetAttribute(string) (string, error) {
	return "", nil
}

func (e *navigationLinkElement) Text() (string, error) {
	return "", nil
}

func (e *navigationLinkElement) Click() error {
	if e == nil || e.driver == nil {
		return nil
	}
	e.driver.clicks++
	if e.driver.clickTarget != "" {
		e.driver.setLanding(e.driver.clickTarget)
	}
	return nil
}

type navigationValidationDriver struct {
	selenium.WebDriver
	currentURL        string
	documentURL       string
	documentURLByPath map[string]string
	title             string
	html              string
	readyState        string
	logs              []log.Message
	scriptErr         error
	logErr            error
	getErr            error
	getErrTarget      string
	currentURLErr     error
	clickTarget       string
	rightClickTarget  string
	clicks            int
	getCalls          int
	executeScripts    int
	currentURLCalls   int
	logCalls          int
	cdpCalls          int
	logsPending       bool
	frameTree         interface{}
	windowHandles     []string
}

func newNavigationValidationDriver() *navigationValidationDriver {
	return &navigationValidationDriver{
		documentURLByPath: make(map[string]string),
		title:             "fixture",
		html:              `<html><head><title>fixture</title></head><body>fixture</body></html>`,
		readyState:        "complete",
		windowHandles:     []string{"window-1"},
	}
}

func (d *navigationValidationDriver) setLanding(target string) {
	d.currentURL = target
	if doc, ok := d.documentURLByPath[target]; ok {
		d.documentURL = doc
	} else if d.documentURL == "" {
		d.documentURL = target
	}
}

func (d *navigationValidationDriver) SessionID() string { return "navigation-validation" }
func (d *navigationValidationDriver) Get(target string) error {
	d.getCalls++
	if d.getErr != nil && (d.getErrTarget == "" || d.getErrTarget == target) {
		if strings.TrimSpace(target) != "" && !strings.EqualFold(strings.TrimSpace(target), "about:blank") {
			d.logsPending = true
		}
		return d.getErr
	}
	d.setLanding(target)
	if strings.TrimSpace(target) != "" && !strings.EqualFold(strings.TrimSpace(target), "about:blank") {
		d.logsPending = true
	}
	return nil
}
func (d *navigationValidationDriver) CurrentURL() (string, error) {
	d.currentURLCalls++
	if d.currentURLErr != nil {
		return "", d.currentURLErr
	}
	return d.currentURL, nil
}
func (d *navigationValidationDriver) PageSource() (string, error) { return d.html, nil }
func (d *navigationValidationDriver) Title() (string, error)      { return d.title, nil }
func (d *navigationValidationDriver) Log(log.Type) ([]log.Message, error) {
	d.logCalls++
	if d.logErr != nil {
		return nil, d.logErr
	}
	if !d.logsPending {
		return nil, nil
	}
	d.logsPending = false
	return d.logs, nil
}
func (d *navigationValidationDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	d.executeScripts++
	switch {
	case strings.Contains(script, "document.URL"):
		if d.scriptErr != nil {
			return nil, d.scriptErr
		}
		return d.documentURL, nil
	case strings.Contains(script, "document.readyState"):
		if d.readyState == "" {
			return "complete", nil
		}
		return d.readyState, nil
	case strings.Contains(script, "document.contentType"):
		return "text/html", nil
	case strings.Contains(script, "document.documentElement.lang"):
		return "en", nil
	case strings.Contains(script, "contextmenu"):
		if d.rightClickTarget != "" {
			d.setLanding(d.rightClickTarget)
		}
		return map[string]interface{}{"success": "opened"}, nil
	default:
		return nil, nil
	}
}
func (d *navigationValidationDriver) ExecuteChromeDPCommand(string, map[string]interface{}) (interface{}, error) {
	d.cdpCalls++
	if d.frameTree != nil {
		return d.frameTree, nil
	}
	return nil, errors.New("CDP unavailable")
}
func (d *navigationValidationDriver) FindElements(string, string) ([]vdi.WebElement, error) {
	return nil, nil
}
func (d *navigationValidationDriver) FindElement(string, string) (vdi.WebElement, error) {
	return &navigationLinkElement{driver: d}, nil
}
func (d *navigationValidationDriver) GetCookies() ([]selenium.Cookie, error) { return nil, nil }
func (d *navigationValidationDriver) CurrentWindowHandle() (string, error) {
	return "window-1", nil
}
func (d *navigationValidationDriver) WindowHandles() ([]string, error) {
	return append([]string(nil), d.windowHandles...), nil
}
func (d *navigationValidationDriver) SwitchWindow(string) error { return nil }
func (d *navigationValidationDriver) Close() error              { return nil }

func navigationValidationContext(
	driver *navigationValidationDriver,
	sourceURL string,
) *ProcessContext {
	ctx := &ProcessContext{
		config: cfg.Config{
			Crawler: cfg.Crawler{
				Interval:           "0",
				Delay:              "0",
				Timeout:            15,
				ResetCookiesPolicy: "never",
				BrowsingMode:       "recursive",
				MaxLinks:           10,
			},
			HTTPHeaders: cfg.HTTPConfig{FollowRedirects: true},
		},
		source:       &cdb.Source{ID: 1, URL: sourceURL, Restricted: 4},
		Status:       &Status{},
		srcCfg:       map[string]interface{}{},
		re:           &rules.RuleEngine{},
		visitedLinks: map[string]bool{},
	}
	ctx.wd = driver
	return ctx
}

func TestBrowserErrorDocumentRejectedWhenCurrentURLMatchesRequested(t *testing.T) {
	const target = "https://example.test/protected"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	driver.title = "Privacy error"
	driver.html = `<html><head><title>Privacy error</title></head><body>Your connection is not private</body></html>`
	ctx := navigationValidationContext(driver, target)

	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil {
		t.Fatal("browser-generated error document was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) {
		t.Fatalf("error type = %T (%v), want *PageFailureError", err, err)
	}
	if pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("kind = %s, want %s", pageErr.Kind, FailureBrowserErrorDocument)
	}
	outcome := pageErr.DocumentOutcome
	if outcome == nil {
		t.Fatal("failure diagnostic lost document outcome")
	}
	if !outcome.ErrorDocument {
		t.Fatalf("error_document = false: %+v", outcome)
	}
	if outcome.DocumentURL != "chrome-error://chromewebdata/" {
		t.Fatalf("document_url = %q", outcome.DocumentURL)
	}
	if outcome.HTTPStatusKnown || outcome.HTTPStatus != 0 {
		t.Fatalf("error document invented HTTP status: %+v", outcome)
	}
	if outcome.TransportFailure != "" {
		t.Fatalf("unknown error cause invented transport failure: %+v", outcome)
	}
	if !strings.Contains(err.Error(), "browser-generated error document") {
		t.Fatalf("error diagnostic = %v", err)
	}
}

func TestLegitimatePrivacyErrorTitleAccepted(t *testing.T) {
	const target = "https://example.test/legitimate-privacy-error"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[target] = target
	driver.title = "Privacy error"
	driver.html = `<html><head><title>Privacy error</title></head><body>Legitimate documentation page</body></html>`
	ctx := navigationValidationContext(driver, target)

	if _, _, err := getURLContent(target, ctx.wd, 1, ctx, "test", urlPurposePage); err != nil {
		t.Fatalf("legitimate page titled Privacy error was rejected: %v", err)
	}
	outcome := ctx.currentDocumentOutcomeSnapshot()
	if outcome == nil || outcome.ErrorDocument {
		t.Fatalf("legitimate page outcome = %+v", outcome)
	}
	if outcome.DocumentURL != target {
		t.Fatalf("document_url = %q, want %q", outcome.DocumentURL, target)
	}
}

func TestTransportFailureRejectedEvenWhenGetSucceeds(t *testing.T) {
	const target = "https://self-signed.example.test/"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[target] = target
	driver.logs = []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-cert", "loader-cert", "frame-cert", "Document", target)),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-cert", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
	}
	ctx := navigationValidationContext(driver, target)
	ctx.SelInstance.Config.Type = "chrome"

	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil {
		t.Fatal("main-document certificate transport failure was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) {
		t.Fatalf("error type = %T (%v), want *PageFailureError", err, err)
	}
	if pageErr.Kind != FailureNavigation || pageErr.Phase != "transport_failure" {
		t.Fatalf("failure = kind %s phase %q, want navigation_failure/transport_failure", pageErr.Kind, pageErr.Phase)
	}
	outcome := pageErr.DocumentOutcome
	if outcome == nil || outcome.TransportFailure != "tls" {
		t.Fatalf("outcome transport_failure = %+v, want tls", outcome)
	}
	if outcome.HTTPStatusKnown || outcome.HTTPStatus != 0 {
		t.Fatalf("certificate failure invented HTTP status: %+v", outcome)
	}
	if outcome.TransportError != "net::ERR_CERT_AUTHORITY_INVALID" {
		t.Fatalf("transport_error = %q", outcome.TransportError)
	}
}

func TestGetErrorUsesMainDocumentTransportClassification(t *testing.T) {
	const target = "https://example.test/connection-refused"
	driver := newNavigationValidationDriver()
	driver.currentURL = target
	driver.documentURL = "chrome-error://chromewebdata/"
	driver.getErr = errors.New("net::ERR_CONNECTION_REFUSED")
	driver.getErrTarget = target
	driver.logs = []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-refused", "loader-refused", "frame-refused", "Document", target)),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-refused", "Document", "net::ERR_CONNECTION_REFUSED", "", false)),
	}
	ctx := navigationValidationContext(driver, target)

	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil {
		t.Fatal("Get error was treated as success")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.DocumentOutcome == nil {
		t.Fatalf("error = %T %v, want diagnostic outcome", err, err)
	}
	if pageErr.DocumentOutcome.TransportFailure != "connection" {
		t.Fatalf("transport_failure = %q, want connection (outcome=%+v)",
			pageErr.DocumentOutcome.TransportFailure, pageErr.DocumentOutcome)
	}
	if pageErr.DocumentOutcome.HTTPStatusKnown {
		t.Fatalf("Get error invented HTTP status: %+v", pageErr.DocumentOutcome)
	}
}

func TestDisabledEventCollectionStillRejectsErrorDocument(t *testing.T) {
	const target = "https://example.test/collect-disabled"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	driver.logs = []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-disabled", "loader-disabled", "frame-disabled", "Document", target)),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-disabled", "Document", "net::ERR_CERT_DATE_INVALID", "", false)),
	}
	ctx := navigationValidationContext(driver, target)
	ctx.config.Crawler.CollectPageEvents = false
	ctx.config.Crawler.CollectHTML = false
	ctx.config.Crawler.CollectContent = false
	ctx.config.Crawler.CollectXHR = false
	ctx.config.Crawler.CollectPerfMetrics = false
	ctx.config.Crawler.CollectImages = false
	ctx.config.Crawler.CollectMetaTags = false

	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil {
		t.Fatal("error document accepted with collection settings disabled")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.DocumentOutcome == nil {
		t.Fatalf("error = %T %v, want diagnostic outcome", err, err)
	}
	if pageErr.DocumentOutcome.TransportFailure != "tls" || !pageErr.DocumentOutcome.ErrorDocument {
		t.Fatalf("outcome = %+v, want tls and error_document", pageErr.DocumentOutcome)
	}
}

func TestClickNavigationToErrorDocumentRejected(t *testing.T) {
	const parent = "https://example.test/page"
	const target = "https://example.test/bad-child"
	driver := newNavigationValidationDriver()
	driver.currentURL = parent
	driver.documentURL = parent
	driver.clickTarget = target
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, parent)

	err := clickLink(ctx, "test", LinkItem{
		PageURL:      parent,
		Link:         "/bad-child",
		ResolvedLink: target,
	})
	if err == nil {
		t.Fatal("click navigation to browser error document was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("click error = %T %v, want browser_error_document", err, err)
	}
	if pageErr.DocumentOutcome == nil || !pageErr.DocumentOutcome.ErrorDocument {
		t.Fatalf("click failure outcome = %+v", pageErr.DocumentOutcome)
	}
}

func TestRightClickNavigationToErrorDocumentRejected(t *testing.T) {
	const parent = "https://example.test/page"
	const target = "https://example.test/bad-right-click"
	driver := newNavigationValidationDriver()
	driver.currentURL = parent
	driver.documentURL = parent
	driver.rightClickTarget = target
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, parent)

	err := rightClick(ctx, "test", LinkItem{
		PageURL:      parent,
		Link:         "/bad-right-click",
		ResolvedLink: target,
	})
	if err == nil {
		t.Fatal("right-click navigation to browser error document was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("right-click error = %T %v, want browser_error_document", err, err)
	}
}

func TestActionRuleNavigationToErrorDocumentRejected(t *testing.T) {
	const start = "https://example.test/start"
	const actionTarget = "https://example.test/action-error"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[start] = start
	driver.documentURLByPath[actionTarget] = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, start)
	ctx.re = rules.NewRuleEngine("", []rules.Ruleset{{
		Name: "https://example.test/",
		RuleGroups: []rules.RuleGroup{{
			GroupName: "certificate-action",
			IsEnabled: true,
			URL:       "https://example.test/",
			ActionRules: []rules.ActionRule{{
				RuleName:   "navigate-to-error",
				ActionType: "navigate_to_url",
				Value:      actionTarget,
			}},
		}},
	}})

	_, _, err := getURLContent(start, ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil {
		t.Fatal("Action Rule navigation to browser error document was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("action-rule error = %T %v, want browser_error_document", err, err)
	}
	if driver.getCalls < 2 {
		t.Fatalf("Action Rule navigation did not execute: Get calls = %d", driver.getCalls)
	}
}

func TestRevalidateDocumentAfterActionsRejectsErrorDocument(t *testing.T) {
	const target = "https://example.test/after-actions"
	driver := newNavigationValidationDriver()
	driver.currentURL = target
	driver.documentURL = target
	ctx := navigationValidationContext(driver, target)
	if _, err := ctx.inspectCurrentDocumentOutcome(target, target, urlPurposePage); err != nil {
		t.Fatalf("initial inspect: %v", err)
	}
	driver.documentURL = "chrome-error://chromewebdata/"
	err := ctx.revalidateDocumentAfterActions(target, target, 0)
	if err == nil {
		t.Fatal("post-action revalidation accepted error document")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("post-action error = %T %v", err, err)
	}
}

func TestFailedChildDoesNotTerminateWorkerLoop(t *testing.T) {
	driver := newNavigationValidationDriver()
	driver.documentURLByPath["https://example.test/bad1"] = "chrome-error://chromewebdata/"
	driver.documentURLByPath["https://example.test/bad2"] = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, "https://example.test/")
	jobs := make(chan LinkItem, 2)
	jobs <- LinkItem{PageURL: "https://example.test/", Link: "https://example.test/bad1", ResolvedLink: "https://example.test/bad1"}
	jobs <- LinkItem{PageURL: "https://example.test/", Link: "https://example.test/bad2", ResolvedLink: "https://example.test/bad2"}
	close(jobs)

	if err := worker(ctx, 1, jobs); err != nil {
		t.Fatalf("worker terminated on child navigation failure: %v", err)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 2 {
		t.Fatalf("TotalErrors = %d, want 2", got)
	}
	if got := ctx.Status.TotalPages.Load(); got != 0 {
		t.Fatalf("failed error-document pages counted as successful: %d", got)
	}
}

func TestNavigationFailureDiagnosticsAndIndexingSafety(t *testing.T) {
	handler := openB2RSQLiteHandler(t)
	sourceURL := "https://cert-failure.example.test/"
	sourceID := seedFencedRefreshSource(t, handler, "uid-cert-failure", sourceURL, "cert-failure")
	existingPageID := seedFencedRefreshPage(t, handler, sourceURL)
	existingObjectID := seedFencedRefreshObject(t, handler, strings.Repeat("e", 64), "previously indexed valid content")
	linkFencedRefreshObject(t, handler, existingPageID, existingObjectID)

	const target = "https://cert-failure.example.test/page"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	driver.logs = []log.Message{
		documentLogMessage(t, "Network.requestWillBeSent",
			requestWillBeSentParams("req-cert-diag", "loader-cert-diag", "frame-cert-diag", "Document", target)),
		documentLogMessage(t, "Network.loadingFailed",
			loadingFailedParams("req-cert-diag", "Document", "net::ERR_CERT_AUTHORITY_INVALID", "", false)),
	}
	ctx := navigationValidationContext(driver, sourceURL)
	ctx.source.ID = sourceID
	ctx.db = &handler

	_, _, err := getURLContent(target, ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil {
		t.Fatal("certificate failure accepted")
	}

	// Previously indexed content remains intact and the error document did not
	// create a new SearchIndex or WebObjects record.
	if got := countFencedRefreshRows(t, handler, `SELECT COUNT(*) FROM SearchIndex`); got != 1 {
		t.Fatalf("SearchIndex rows = %d, want existing row only", got)
	}
	if got := countFencedRefreshRows(t, handler, `SELECT COUNT(*) FROM WebObjects`); got != 1 {
		t.Fatalf("WebObjects rows = %d, want existing object only", got)
	}
	if got := countFencedRefreshRows(t, handler,
		`SELECT COUNT(*) FROM SearchIndex WHERE page_url = ?`, target); got != 0 {
		t.Fatalf("browser error document was indexed as target page: %d", got)
	}

	var eventType, detailsJSON string
	if err := handler.QueryRow(
		`SELECT event_type, details FROM Events WHERE source_id = ? ORDER BY event_timestamp DESC LIMIT 1`,
		sourceID).Scan(&eventType, &detailsJSON); err != nil {
		t.Fatalf("read navigation failure event: %v", err)
	}
	if eventType != EventTypeNavigationFailed {
		t.Fatalf("event_type = %q, want %q", eventType, EventTypeNavigationFailed)
	}
	var details map[string]interface{}
	if err := json.Unmarshal([]byte(detailsJSON), &details); err != nil {
		t.Fatalf("decode event details: %v", err)
	}
	outcome, ok := details["document_outcome"].(map[string]interface{})
	if !ok {
		t.Fatalf("event details missing document_outcome: %s", detailsJSON)
	}
	if outcome["transport_failure"] != "tls" {
		t.Fatalf("event document_outcome.transport_failure = %#v, want tls: %s", outcome["transport_failure"], detailsJSON)
	}
	if outcome["http_status_known"] != false {
		t.Fatalf("event document_outcome.http_status_known = %#v, want false: %s", outcome["http_status_known"], detailsJSON)
	}
	if details["transport_failure"] != "tls" {
		t.Fatalf("event top-level transport_failure = %#v, want tls", details["transport_failure"])
	}
	if strings.Contains(detailsJSON, "Your connection") || strings.Contains(detailsJSON, "<html") {
		t.Fatalf("event leaked page content: %s", detailsJSON)
	}
}

func TestRobotsPolicyNavigationErrorDocumentRemainsBestEffort(t *testing.T) {
	const robotsURL = "https://example.test/robots.txt"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[robotsURL] = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, "https://example.test/")
	ctx.config.Crawler.CheckForRobots = true

	if _, _, err := getURLContent(robotsURL, ctx.wd, 1, ctx, "test", urlPurposeRobotsPolicy); err != nil {
		t.Fatalf("robots policy navigation error document became fatal: %v", err)
	}
	if ctx.robotsFetched.captured {
		t.Fatalf("unsuccessful robots navigation was treated as a successful policy document: %+v", ctx.robotsFetched)
	}
}

func TestQuarantinedSessionNavigationValidationIssuesNoCommands(t *testing.T) {
	driver := newLifecycleTestDriver()
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source: &cdb.Source{ID: 9, URL: "https://example.test/"},
		wd:     driver,
	}
	ctx.quarantineUnsettledSession("navigation outcome uncertain")
	err := ctx.validateNavigatedDocument("https://example.test/", "https://example.test/", urlPurposePage, 0)
	if !errors.Is(err, errSessionQuarantined) {
		t.Fatalf("validateNavigatedDocument error = %v, want errSessionQuarantined", err)
	}
	for _, method := range []string{"CurrentURL", "ExecuteScript", "ExecuteChromeDPCommand", "Log", "Title"} {
		if got := driver.callCount(method); got != 0 {
			t.Fatalf("quarantined validation issued %s %d times", method, got)
		}
	}
}

func TestProcessContextCertificatePolicyResolutionAndSessionTracking(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"omitted defaults secure", `{"crawling_config":{"site":"https://example.test/"}}`, false},
		{"explicit false", `{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":false}}`, false},
		{"explicit true", `{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			combined, err := cfg.CombineConfig(*cfg.NewConfig(), json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("CombineConfig: %v", err)
			}
			decoded, err := cfg.DecodeSourceConfig(json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("DecodeSourceConfig: %v", err)
			}
			ctx := &ProcessContext{config: combined, acceptInsecureCerts: decoded.CrawlingConfig.EffectiveAcceptInsecureCerts()}
			if got := ctx.AcceptInsecureCerts(); got != tc.want {
				t.Fatalf("AcceptInsecureCerts() = %v, want %v", got, tc.want)
			}
		})
	}

	ctx := &ProcessContext{}
	if ctx.AcceptInsecureCerts() {
		t.Fatal("zero ProcessContext must keep certificate enforcement enabled")
	}
	ctx.RecordSessionCertificatePolicy("session-1", true)
	policy, known := ctx.SessionCertificatePolicy("session-1")
	if !known || !policy {
		t.Fatalf("tracked session policy = (%v,%v), want (true,true)", policy, known)
	}
	if _, known := ctx.SessionCertificatePolicy("other-session"); known {
		t.Fatal("untracked session reported a known certificate policy")
	}
	ctx.RecordSessionCertificatePolicy("session-2", false)
	policy, known = ctx.SessionCertificatePolicy("session-2")
	if !known || policy {
		t.Fatalf("replacement session policy = (%v,%v), want (false,true)", policy, known)
	}
	if _, known := ctx.SessionCertificatePolicy("session-1"); known {
		t.Fatal("replaced session policy remained tracked")
	}
}

func TestLoadSourceConfigurationResolvesAcceptInsecureCerts(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
		want bool
	}{
		{"omitted", `{"crawling_config":{"site":"https://example.test/"}}`, false},
		{"explicit false", `{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":false}}`, false},
		{"explicit true", `{"crawling_config":{"site":"https://example.test/","accept_insecure_certs":true}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ensureKVStore()
			raw := json.RawMessage(tc.raw)
			ctx := &ProcessContext{
				source: &cdb.Source{ID: 1, URL: "https://example.test/", Config: &raw},
				re:     &rules.RuleEngine{},
			}
			if err := ctx.LoadSourceConfiguration(); err != nil {
				t.Fatalf("LoadSourceConfiguration: %v", err)
			}
			if got := ctx.AcceptInsecureCerts(); got != tc.want {
				t.Fatalf("AcceptInsecureCerts() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAcceptInsecureCertsDiagnosticStillRequiresActualCertificateFailure(t *testing.T) {
	ctx := &ProcessContext{acceptInsecureCerts: true}
	certOutcome := &DocumentOutcome{
		RequestedURL:     "https://example.test/",
		EffectiveURL:     "https://example.test/",
		TransportFailure: "tls",
		TransportError:   "net::ERR_CERT_AUTHORITY_INVALID",
		ErrorDocument:    true,
	}
	err := ctx.validateNavigationOutcome(certOutcome, certOutcome.RequestedURL, certOutcome.EffectiveURL, 0)
	if err == nil || !strings.Contains(err.Error(), "accept_insecure_certs is enabled") {
		t.Fatalf("certificate failure with policy enabled = %v, want clear diagnostic", err)
	}
	protocolOutcome := &DocumentOutcome{
		RequestedURL:     "https://example.test/",
		EffectiveURL:     "https://example.test/",
		TransportFailure: "tls",
		TransportError:   "net::ERR_SSL_PROTOCOL_ERROR",
		ErrorDocument:    true,
	}
	err = ctx.validateNavigationOutcome(protocolOutcome, protocolOutcome.RequestedURL, protocolOutcome.EffectiveURL, 0)
	if err == nil {
		t.Fatal("TLS protocol failure was accepted")
	}
	if strings.Contains(err.Error(), "accept_insecure_certs is enabled") {
		t.Fatalf("unrecoverable TLS protocol failure mislabeled as certificate rejection: %v", err)
	}
	altNameOutcome := &DocumentOutcome{
		RequestedURL:     "https://example.test/",
		EffectiveURL:     "https://example.test/",
		TransportFailure: "tls",
		TransportError:   "net::ERR_TLS_CERT_ALTNAME_INVALID",
		ErrorDocument:    true,
	}
	err = ctx.validateNavigationOutcome(altNameOutcome, altNameOutcome.RequestedURL, altNameOutcome.EffectiveURL, 0)
	if err == nil || !strings.Contains(err.Error(), "accept_insecure_certs is enabled") {
		t.Fatalf("hostname mismatch certificate failure = %v, want certificate-trust diagnostic", err)
	}
}

func TestInitialSourceNavigationErrorDocumentReportsFailure(t *testing.T) {
	const target = "https://example.test/initial-source"
	driver := newNavigationValidationDriver()
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, target)

	page, currentURL, html, links, err := ctx.crawlInitialURLVDI("test")
	if err == nil {
		t.Fatal("initial source navigation error document was reported as success")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("initial source error = %T %v, want browser_error_document", err, err)
	}
	if page != nil || currentURL != "" || html != "" || len(links) != 0 {
		t.Fatalf("failed initial navigation returned page data: page=%v url=%q html=%q links=%d",
			page, currentURL, html, len(links))
	}
}

func TestUncertainNavigationIssuesNoAdditionalBrowserCommands(t *testing.T) {
	driver := newLifecycleTestDriver()
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source: &cdb.Source{ID: 9, URL: "https://example.test/"},
		wd:     driver,
	}
	ctx.captureFailedNavigationOutcome(
		"https://example.test/",
		fmt.Errorf("navigation timed out: %w", browser.ErrNavigationUncertain),
		urlPurposePage,
	)
	for _, method := range []string{"CurrentURL", "ExecuteScript", "ExecuteChromeDPCommand", "Log", "Title"} {
		if got := driver.callCount(method); got != 0 {
			t.Fatalf("uncertain navigation issued %s %d times", method, got)
		}
	}
	outcome := ctx.currentDocumentOutcomeSnapshot()
	if outcome == nil || outcome.TransportFailure != "navigation_error" || outcome.Evidence != "selenium_error" {
		t.Fatalf("uncertain navigation outcome = %+v", outcome)
	}
}

func TestScreenshotRefusesBrowserGeneratedErrorDocument(t *testing.T) {
	const target = "https://example.test/screenshot-error"
	driver := newNavigationValidationDriver()
	driver.currentURL = target
	driver.documentURL = "chrome-error://chromewebdata/"
	ctx := navigationValidationContext(driver, target)
	ctx.config.Crawler.SourceScreenshot = true
	wd := vdi.WebDriver(driver)
	hook := crawlerScreenshotHook(ctx, &wd)
	err := hook(context.Background(), "error-document", 0)
	if err == nil || !strings.Contains(err.Error(), "browser-generated error document") {
		t.Fatalf("screenshot hook error = %v, want error-document refusal", err)
	}
	// The source-level screenshot path must also refuse before touching the
	// database or writing a screenshot artifact.
	ctx.TakeScreenshot(wd, target, 0)
}

func TestMissingDocumentIdentityIsNotAcceptedAsSuccess(t *testing.T) {
	driver := newNavigationValidationDriver()
	driver.currentURL = "https://example.test/no-identity"
	driver.documentURL = ""
	ctx := navigationValidationContext(driver, driver.currentURL)
	outcome, err := ctx.inspectCurrentDocumentOutcome(driver.currentURL, driver.currentURL, urlPurposePage)
	if err != nil {
		t.Fatalf("inspectCurrentDocumentOutcome: %v", err)
	}
	if outcome.HTTPStatusKnown || outcome.DocumentURL != "" || outcome.ErrorDocument || outcome.TransportFailure != "" {
		t.Fatalf("unexpected outcome for unavailable identity: %+v", outcome)
	}
	err = ctx.validateNavigationOutcome(outcome, driver.currentURL, driver.currentURL, 0)
	if err == nil {
		t.Fatal("navigation without document identity or confirmed HTTP response was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureNavigation || pageErr.Phase != "document_identity" {
		t.Fatalf("error = %T %v, want navigation_failure/document_identity", err, err)
	}
	if pageErr.DocumentOutcome == nil || pageErr.DocumentOutcome.TransportFailure != "" || pageErr.DocumentOutcome.ErrorDocument {
		t.Fatalf("missing identity invented failure evidence: %+v", pageErr.DocumentOutcome)
	}
}

func TestNonHTMLDownloadValidatesSecondNavigation(t *testing.T) {
	const target = "https://example.test/document.pdf"
	driver := newNavigationValidationDriver()
	driver.currentURL = target
	driver.documentURL = target
	driver.documentURLByPath[target] = "chrome-error://chromewebdata/"
	driver.html = "%PDF-1.4 fixture"
	ctx := navigationValidationContext(driver, target)
	pageCache := &PageInfo{}
	err := extractPageInfo(&ctx.wd, ctx, "application/pdf", pageCache)
	if err == nil {
		t.Fatal("non-HTML second navigation to browser error document was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("error = %T %v, want browser_error_document", err, err)
	}
}

func TestRobotsPolicyFailureDoesNotEmitPageNavigationEvent(t *testing.T) {
	handler := openB2RSQLiteHandler(t)
	sourceID := seedFencedRefreshSource(t, handler, "uid-robots-event", "https://robots-event.example.test/", "robots-event")
	const robotsURL = "https://robots-event.example.test/robots.txt"
	driver := newNavigationValidationDriver()
	driver.getErr = errors.New("net::ERR_CONNECTION_REFUSED")
	driver.getErrTarget = robotsURL
	ctx := navigationValidationContext(driver, "https://robots-event.example.test/")
	ctx.source.ID = sourceID
	ctx.db = &handler

	if _, _, err := getURLContent(robotsURL, ctx.wd, 1, ctx, "test", urlPurposeRobotsPolicy); err == nil {
		t.Fatal("robots policy navigation failure unexpectedly succeeded")
	}
	if got := countFencedRefreshRows(t, handler,
		`SELECT COUNT(*) FROM Events WHERE source_id = ? AND event_type = ?`,
		sourceID, EventTypeNavigationFailed); got != 0 {
		t.Fatalf("robots policy failure emitted %d page navigation_failed events", got)
	}
}

func TestGenuineHTTPErrorOutcomesAreNotTransportFailures(t *testing.T) {
	for _, status := range []int{401, 403, 404, 429, 500, 503} {
		t.Run(fmt.Sprintf("http_%d", status), func(t *testing.T) {
			outcome := &DocumentOutcome{
				RequestedURL:    "https://example.test/page",
				EffectiveURL:    "https://example.test/page",
				HTTPStatus:      status,
				HTTPStatusKnown: true,
			}
			if err := (&ProcessContext{}).validateNavigationOutcome(outcome, outcome.RequestedURL, outcome.EffectiveURL, 0); err != nil {
				t.Fatalf("genuine HTTP %d rejected as transport failure: %v", status, err)
			}
		})
	}
}

func TestFirefoxNetErrorDocumentInspectionRejects(t *testing.T) {
	const target = "https://example.test/firefox-error"
	driver := newNavigationValidationDriver()
	driver.currentURL = target
	driver.documentURL = "about:neterror?e=nssBadCert&u=https%3A%2F%2Fexample.test%2Ffirefox-error"
	ctx := navigationValidationContext(driver, target)
	err := ctx.validateNavigatedDocument(target, target, urlPurposePage, 0)
	if err == nil {
		t.Fatal("Firefox about:neterror document was accepted")
	}
	var pageErr *PageFailureError
	if !errors.As(err, &pageErr) || pageErr.Kind != FailureBrowserErrorDocument {
		t.Fatalf("error = %T %v, want browser_error_document", err, err)
	}
	if pageErr.DocumentOutcome == nil || !pageErr.DocumentOutcome.ErrorDocument {
		t.Fatalf("outcome = %+v", pageErr.DocumentOutcome)
	}
}
