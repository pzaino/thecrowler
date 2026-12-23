//go:build integration

package crawler

// Opt-in real-Selenium verification for the robots.txt lifecycle.
//
// The default suite proves the parser, policy table, admission, accounting and
// synthetic CDP event decoding deterministically. This test exercises the same
// production path against a real browser and local HTTP fixtures:
//
//	THECROWLER_E2E_WEBDRIVER=1 \
//	THECROWLER_E2E_WEBDRIVER_URL=http://127.0.0.1:4444/wd/hub \
//	THECROWLER_E2E_FIXTURE_HOST=<address reachable from Selenium> \
//	go test -tags=integration ./pkg/crawler -run '^TestRobotsTxtBrowserFixture$' -count=1 -v
//
// THECROWLER_E2E_FIXTURE_HOST defaults to 127.0.0.1 for a local Selenium
// process. When Selenium runs in a container, set it to an address of the test
// host reachable from that container (for example the Docker bridge gateway).
// The test uses local fixtures only: no public site, credential or account.
// A skipped run is not a release pass.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
)

type robotsFixtureMode string

const (
	robotsFixtureRules       robotsFixtureMode = "rules"
	robotsFixtureNotFound    robotsFixtureMode = "not-found"
	robotsFixtureUnavailable robotsFixtureMode = "unavailable"
	robotsFixtureRedirect    robotsFixtureMode = "redirect"
	robotsFixtureNoContent   robotsFixtureMode = "no-content"
	robotsFixtureLongChain   robotsFixtureMode = "long-chain"
	robotsFixtureCorrupted   robotsFixtureMode = "corrupted"
	robotsFixtureRateLimited robotsFixtureMode = "rate-limited"
	robotsFixtureProhibiting robotsFixtureMode = "prohibiting"
)

type robotsFixtureServer struct {
	mode robotsFixtureMode
	base string
	mu   sync.Mutex
	seen []string
	hits map[string]int
}

func fixtureHost(t *testing.T) string {
	t.Helper()
	host := strings.TrimSpace(os.Getenv("THECROWLER_E2E_FIXTURE_HOST"))
	if host == "" {
		host = "127.0.0.1"
	}
	return host
}

func newRobotsFixtureServer(t *testing.T, mode robotsFixtureMode) *robotsFixtureServer {
	t.Helper()
	fixture := &robotsFixtureServer{
		mode: mode,
		hits: make(map[string]int),
	}
	handler := http.HandlerFunc(fixture.handle)
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen fixture: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = srv.Close()
	})
	fixture.base = fmt.Sprintf("http://%s:%d", fixtureHost(t), ln.Addr().(*net.TCPAddr).Port)
	return fixture
}

func (f *robotsFixtureServer) record(requestURI string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, requestURI)
	f.hits[requestURI]++
}

func (f *robotsFixtureServer) count(requestURI string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[requestURI]
}

func (f *robotsFixtureServer) sequence() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func (f *robotsFixtureServer) indexOf(requestURI string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	for index, value := range f.seen {
		if value == requestURI {
			return index
		}
	}
	return -1
}

func (f *robotsFixtureServer) handle(w http.ResponseWriter, r *http.Request) {
	f.record(r.RequestURI)
	w.Header().Set("Cache-Control", "no-store")
	switch r.URL.Path {
	case "/robots.txt":
		switch f.mode {
		case robotsFixtureNotFound:
			http.NotFound(w, r)
		case robotsFixtureUnavailable:
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case robotsFixtureRedirect:
			http.Redirect(w, r, "/policy.txt", http.StatusFound)
		case robotsFixtureNoContent:
			w.WriteHeader(http.StatusNoContent)
		case robotsFixtureLongChain:
			http.Redirect(w, r, "/robots-hop/1", http.StatusFound)
		case robotsFixtureCorrupted:
			// No line terminator within the supported parse limit: the
			// incomplete oversized line cannot be interpreted safely.
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte(strings.Repeat("x", robotsMaxDocumentBytes+1024)))
		case robotsFixtureRateLimited:
			http.Error(w, "rate limited", http.StatusTooManyRequests)
		case robotsFixtureProhibiting:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("User-agent: *\nDisallow: /seed\n"))
		default:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("User-agent: *\nDisallow: /private\nAllow: /private/allowed\nDisallow: /a/b$\nDisallow: /blocked\nDisallow: /search?q=%27$\nDisallow: /search?q=%22$\n"))
		}
	case "/policy.txt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /blocked\n"))
	case "/robots-hop/1":
		http.Redirect(w, r, "/robots-hop/2", http.StatusFound)
	case "/robots-hop/2":
		http.Redirect(w, r, "/robots-hop/3", http.StatusFound)
	case "/robots-hop/3":
		http.Redirect(w, r, "/robots-hop/4", http.StatusFound)
	case "/robots-hop/4":
		http.Redirect(w, r, "/robots-hop/5", http.StatusFound)
	case "/robots-hop/5":
		http.Redirect(w, r, "/robots-hop/6", http.StatusFound)
	case "/robots-hop/6":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /private\n"))
	case "/redirect-to-private":
		http.Redirect(w, r, "/private/x", http.StatusFound)
	case "/seed":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, `<html><head><title>robots fixture</title></head><body><a href="%s/public">public</a><a href="%s/private/x">private</a><a href="%s/private/allowed">allowed</a><a href="%s/a//b">double</a></body></html>`,
			f.base, f.base, f.base, f.base)
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body>fixture page</body></html>"))
	}
}

func robotsIntegrationContext(t *testing.T, sourceURL string, driver selenium.WebDriver, enabled bool) *ProcessContext {
	t.Helper()
	ctx := &ProcessContext{
		config: cfg.Config{
			Crawler: cfg.Crawler{
				CheckForRobots:     enabled,
				Interval:           "1",
				Delay:              "0",
				Timeout:            15,
				MaxRetries:         1,
				ResetCookiesPolicy: "never",
				CollectXHR:         false,
				BrowsingMode:       "recursive",
			},
			HTTPHeaders: cfg.HTTPConfig{FollowRedirects: true},
		},
		source:       &cdb.Source{ID: 1, URL: sourceURL, Restricted: 4},
		Status:       &Status{},
		srcCfg:       map[string]interface{}{},
		re:           &ruleset.RuleEngine{},
		visitedLinks: map[string]bool{},
	}
	ctx.wd = driver
	return ctx
}

func logSeleniumGridVersions(t *testing.T, endpoint string) {
	t.Helper()
	statusURL := strings.TrimSuffix(strings.TrimSpace(endpoint), "/wd/hub") + "/status"
	resp, err := http.Get(statusURL) //nolint:gosec // local operator-provided Selenium endpoint
	if err != nil {
		t.Logf("Selenium Grid status unavailable: %v", err)
		return
	}
	defer resp.Body.Close()
	var payload struct {
		Value struct {
			Nodes []struct {
				Version string `json:"version"`
				Slots   []struct {
					Stereotype struct {
						BrowserName    string `json:"browserName"`
						BrowserVersion string `json:"browserVersion"`
					} `json:"stereotype"`
				} `json:"slots"`
			} `json:"nodes"`
		} `json:"value"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Logf("Selenium Grid status decode failed: %v", err)
		return
	}
	for _, node := range payload.Value.Nodes {
		for _, slot := range node.Slots {
			t.Logf("selenium=%s browser=%s %s", node.Version, slot.Stereotype.BrowserName, slot.Stereotype.BrowserVersion)
		}
	}
}

func assertSeedLogIsolation(t *testing.T, ctx *ProcessContext, seedURL, policyURL string) {
	t.Helper()
	if err := ingestPerformanceLogs(ctx); err != nil {
		t.Fatalf("ingest seed performance logs: %v", err)
	}
	logs, ok := ctx.performanceLogSnapshot()
	if !ok || len(logs) == 0 {
		t.Fatal("seed performance log buffer is empty or unavailable; cannot verify event isolation")
	}

	seedRequestID := ""
	seedResponseID := ""
	policyRequest := false
	policyResponse := false
	for _, entry := range logs {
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
						URL string `json:"url"`
					} `json:"response"`
				} `json:"params"`
			} `json:"message"`
		}
		if err := json.Unmarshal([]byte(entry.Message), &wrapper); err != nil {
			continue
		}
		if !strings.EqualFold(wrapper.Message.Params.Type, "Document") {
			continue
		}
		switch wrapper.Message.Method {
		case "Network.requestWillBeSent":
			if wrapper.Message.Params.Request.URL == seedURL {
				seedRequestID = wrapper.Message.Params.RequestID
			}
			if wrapper.Message.Params.Request.URL == policyURL {
				policyRequest = true
			}
		case "Network.responseReceived":
			if wrapper.Message.Params.Response.URL == seedURL {
				seedResponseID = wrapper.Message.Params.RequestID
			}
			if wrapper.Message.Params.Response.URL == policyURL {
				policyResponse = true
			}
		}
	}
	if seedRequestID == "" || seedResponseID == "" {
		t.Fatalf("seed main-document performance events are missing: request=%q response=%q", seedRequestID, seedResponseID)
	}
	if seedRequestID != seedResponseID {
		t.Fatalf("seed request/response correlation mismatch: request=%q response=%q", seedRequestID, seedResponseID)
	}
	if policyRequest || policyResponse {
		t.Fatalf("policy navigation leaked into the seed log buffer: request=%v response=%v", policyRequest, policyResponse)
	}
}

func assertKnownRobotsPolicy(t *testing.T, ctx *ProcessContext, origin string) {
	t.Helper()
	policy, found := ctx.robotsPolicyForOrigin(origin)
	if !found {
		t.Fatalf("robots policy for %s was not installed", origin)
	}
	if policy.state != robotsPolicyKnown {
		t.Fatalf("robots policy for %s state=%d, want known; performance-log/CDP acquisition may be unavailable", origin, policy.state)
	}
}

func TestRobotsTxtBrowserFixture(t *testing.T) {
	if strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER")) != "1" {
		t.Skip("set THECROWLER_E2E_WEBDRIVER=1 and provide a reachable Selenium endpoint")
	}
	endpoint := strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER_URL"))
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4444/wd/hub"
	}
	browser := strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER_BROWSER"))
	if browser == "" {
		browser = "chrome"
	}
	logSeleniumGridVersions(t, endpoint)

	caps := selenium.Capabilities{"browserName": browser}
	// The production VDI enables performance logging through normal WebDriver
	// capabilities. The policy response correlation depends on these events.
	caps.AddLogging(log.Capabilities{"performance": "ALL", "browser": "ALL"})
	driver, err := selenium.NewRemote(caps, endpoint)
	if err != nil {
		t.Fatalf("create Selenium session at %s: %v", endpoint, err)
	}
	defer func() {
		_ = driver.Quit()
	}()
	if strings.TrimSpace(driver.SessionID()) == "" {
		t.Fatal("Selenium session is empty; check the Grid's available slots and stale sessions")
	}
	if err := driver.Get("about:blank"); err != nil {
		t.Fatalf("Selenium session is not usable: %v", err)
	}
	if capabilities, capErr := driver.Capabilities(); capErr != nil {
		t.Logf("driver capabilities unavailable: %v", capErr)
	} else {
		t.Logf("browser=%v version=%v", capabilities["browserName"], capabilities["browserVersion"])
	}

	plain := newRobotsFixtureServer(t, robotsFixtureRules)
	redirected := newRobotsFixtureServer(t, robotsFixtureRedirect)
	notFound := newRobotsFixtureServer(t, robotsFixtureNotFound)
	unavailable := newRobotsFixtureServer(t, robotsFixtureUnavailable)
	noContent := newRobotsFixtureServer(t, robotsFixtureNoContent)
	longChain := newRobotsFixtureServer(t, robotsFixtureLongChain)
	unknown := newRobotsFixtureServer(t, robotsFixtureRules)

	// 1. Actual initial-page acquisition: robots before seed, seed collected,
	// and the policy document is not counted as an ordinary page.
	ctx := robotsIntegrationContext(t, plain.base+"/seed", driver, true)
	page, currentURL, html, initialLinks, err := ctx.crawlInitialURLVDI("e2e")
	if err != nil {
		t.Fatalf("crawlInitialURLVDI: %v", err)
	}
	if page == nil || currentURL != plain.base+"/seed" || !strings.Contains(html, "fixture") {
		t.Fatalf("seed page not collected: pageNil=%v current=%q htmlLen=%d", page == nil, currentURL, len(html))
	}
	if plain.count("/robots.txt") != 1 {
		t.Fatalf("robots.txt requests = %d, want 1", plain.count("/robots.txt"))
	}
	if plain.count("/seed") != 1 {
		t.Fatalf("seed requests = %d, want 1", plain.count("/seed"))
	}
	robotsIndex := plain.indexOf("/robots.txt")
	seedIndex := plain.indexOf("/seed")
	if robotsIndex < 0 || seedIndex < 0 || robotsIndex > seedIndex {
		t.Fatalf("robots must precede seed: sequence=%v", plain.sequence())
	}
	if ctx.Status.TotalPages.Load() != 0 {
		t.Fatalf("policy acquisition incremented TotalPages: %d", ctx.Status.TotalPages.Load())
	}
	discoveredDenied := false
	for _, link := range initialLinks {
		if link.Link == plain.base+"/private/x" {
			discoveredDenied = true
			break
		}
	}
	if !discoveredDenied {
		t.Fatalf("denied child was not retained as discovered link data: %+v", initialLinks)
	}
	assertKnownRobotsPolicy(t, ctx, plain.base)
	if allowed, reason := ctx.robotsDecision(plain.base + "/private/x"); allowed {
		t.Fatalf("/private must be denied, got %s", reason)
	}
	if allowed, reason := ctx.robotsDecision(plain.base + "/private/allowed"); !allowed {
		t.Fatalf("/private/allowed must be admitted, got %s", reason)
	}

	// The policy must not leak into the seed page's log collection. Assert
	// immediately, before any further navigation or log-clearing operation.
	if ctx.config.Crawler.CollectXHR {
		t.Fatal("fixture unexpectedly enabled XHR collection")
	}
	assertSeedLogIsolation(t, ctx, plain.base+"/seed", plain.base+"/robots.txt")

	// 2. Execute the actual worker entry point for a denied discovered link.
	// Admission refuses the job before any navigation or indexing.
	var deniedLink LinkItem
	for _, link := range initialLinks {
		if link.Link == plain.base+"/private/x" {
			deniedLink = link
			break
		}
	}
	if deniedLink.Link == "" {
		t.Fatalf("denied link was not available for the worker: %+v", initialLinks)
	}
	beforeSkipped := ctx.Status.TotalSkipped.Load()
	jobs := make(chan LinkItem, 1)
	jobs <- deniedLink
	close(jobs)
	if err := worker(ctx, 1, jobs); err != nil {
		t.Fatalf("worker: %v", err)
	}
	if got := ctx.Status.TotalSkipped.Load(); got != beforeSkipped+1 {
		t.Fatalf("TotalSkipped = %d, want %d", got, beforeSkipped+1)
	}
	if ctx.Status.TotalPages.Load() != 0 {
		t.Fatalf("denied worker target incremented TotalPages: %d", ctx.Status.TotalPages.Load())
	}
	if ctx.Status.TotalErrors.Load() != 0 {
		t.Fatalf("denied worker target incremented TotalErrors: %d", ctx.Status.TotalErrors.Load())
	}
	if plain.count("/private/x") != 0 {
		t.Fatalf("denied worker target requests = %d, want 0", plain.count("/private/x"))
	}
	if ctx.visitedLinks[cmn.NormalizeURL(plain.base+"/private/x")] {
		t.Fatal("denied worker target was marked visited as a successful page")
	}

	// 3. Admission and actual navigation of the Allow exception.
	if skipURL(ctx, "e2e", plain.base+"/private/allowed") {
		t.Fatal("admission skipped the Allow exception")
	}
	beforeAllowed := plain.count("/private/allowed")
	beforeDenied := plain.count("/private/x")
	beforeRobots := plain.count("/robots.txt")
	if _, _, err := getURLContent(plain.base+"/private/allowed", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("Allow exception navigation: %v", err)
	}
	if plain.count("/private/allowed") != beforeAllowed+1 {
		t.Fatalf("Allow exception requests = %d, want %d", plain.count("/private/allowed"), beforeAllowed+1)
	}
	if plain.count("/private/x") != beforeDenied {
		t.Fatalf("denied sibling was requested during exception navigation: %d -> %d", beforeDenied, plain.count("/private/x"))
	}
	if plain.count("/robots.txt") != beforeRobots {
		t.Fatalf("policy was fetched again for the exception: %d -> %d", beforeRobots, plain.count("/robots.txt"))
	}
	if !skipURL(ctx, "e2e", plain.base+"/private/x") {
		t.Fatal("admission did not skip the denied sibling")
	}
	if _, _, err := getURLContent(plain.base+"/private/x", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("denied child navigation err = %v", err)
	}
	if plain.count("/private/x") != 0 {
		t.Fatalf("denied child requests = %d, want 0", plain.count("/private/x"))
	}
	if skipURL(ctx, "e2e", plain.base+"/public") {
		t.Fatal("admission skipped an allowed child")
	}
	if _, _, err := getURLContent(plain.base+"/public", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("allowed child navigation: %v", err)
	}
	if plain.count("/public") != 1 {
		t.Fatalf("allowed child requests = %d, want 1", plain.count("/public"))
	}

	// 4. Browser query serialization: apostrophes, quotes and other special
	// query bytes must be evaluated as the browser serializes them.
	if !skipURL(ctx, "e2e", plain.base+"/search?q='") {
		t.Fatal("literal apostrophe query was admitted")
	}
	if _, _, err := getURLContent(plain.base+"/search?q='", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("literal apostrophe navigation err = %v", err)
	}
	if plain.count("/search?q=%27") != 0 {
		t.Fatalf("literal apostrophe reached the wire as %%27: %d", plain.count("/search?q=%27"))
	}
	if !skipURL(ctx, "e2e", plain.base+"/search?q=%27") {
		t.Fatal("encoded apostrophe query was admitted")
	}
	if _, _, err := getURLContent(plain.base+"/search?q=%27", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("encoded apostrophe navigation err = %v", err)
	}
	if plain.count("/search?q=%27") != 0 {
		t.Fatalf("encoded apostrophe reached the wire: %d", plain.count("/search?q=%27"))
	}
	if skipURL(ctx, "e2e", plain.base+"/search?q=%2527") {
		t.Fatal("double-encoded query was incorrectly denied")
	}
	if _, _, err := getURLContent(plain.base+"/search?q=%2527", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("double-encoded query navigation: %v", err)
	}
	if plain.count("/search?q=%2527") != 1 {
		t.Fatalf("double-encoded query requests = %d, want 1", plain.count("/search?q=%2527"))
	}
	if plain.count("/search?q=%252527") != 0 {
		t.Fatalf("double-encoded query was re-encoded: %d", plain.count("/search?q=%252527"))
	}
	if skipURL(ctx, "e2e", plain.base+"/search?q=plain") {
		t.Fatal("ordinary query was incorrectly denied")
	}
	if _, _, err := getURLContent(plain.base+"/search?q=plain", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("ordinary query navigation: %v", err)
	}
	if plain.count("/search?q=plain") != 1 {
		t.Fatalf("ordinary query requests = %d, want 1", plain.count("/search?q=plain"))
	}
	if !skipURL(ctx, "e2e", plain.base+"/search?q=\"") {
		t.Fatal("literal quote query was admitted")
	}
	if _, _, err := getURLContent(plain.base+"/search?q=\"", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("literal quote navigation err = %v", err)
	}
	if plain.count("/search?q=%22") != 0 {
		t.Fatalf("literal quote reached the wire: %d", plain.count("/search?q=%22"))
	}

	// 3. Dot-segment effective destination: no request to the denied path,
	// with a positive control that proves the session and fixture are working.
	if !skipURL(ctx, "e2e", plain.base+"/public/../private") {
		t.Fatal("admission did not resolve dot segments")
	}
	if _, _, err := getURLContent(plain.base+"/public/../private", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("dot-segment navigation err = %v", err)
	}
	if plain.count("/private") != 0 {
		t.Fatalf("normalized denied path requests = %d, want 0", plain.count("/private"))
	}
	if plain.count("/public") == 0 {
		t.Fatal("positive control request was missing")
	}

	// Repeated slashes are preserved by the browser. The terminal-anchor rule
	// /a/b$ must not deny /a//b, and /a/b must be denied.
	if skipURL(ctx, "e2e", plain.base+"/a//b") {
		t.Fatal("repeated-slash target was incorrectly denied")
	}
	if _, _, err := getURLContent(plain.base+"/a//b", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("repeated-slash navigation: %v", err)
	}
	if plain.count("/a//b") != 1 || plain.count("/a/b") != 0 {
		t.Fatalf("request URIs a//b=%d a/b=%d, want 1/0", plain.count("/a//b"), plain.count("/a/b"))
	}
	if !skipURL(ctx, "e2e", plain.base+"/a/b") {
		t.Fatal("terminal-anchor target was not denied")
	}
	if _, _, err := getURLContent(plain.base+"/a/b", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("terminal-anchor navigation err = %v", err)
	}
	if plain.count("/a/b") != 0 {
		t.Fatalf("terminal-anchor target requested: %d", plain.count("/a/b"))
	}
	// A literal backslash is a path separator for the browser; an encoded
	// backslash is a literal octet and must not be collapsed into one.
	if !skipURL(ctx, "e2e", plain.base+`/a\b`) {
		t.Fatal("literal backslash target was not resolved to the denied path")
	}
	if _, _, err := getURLContent(plain.base+`/a\b`, ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("literal backslash navigation err = %v", err)
	}
	if skipURL(ctx, "e2e", plain.base+"/a%5Cb") {
		t.Fatal("encoded backslash was incorrectly treated as a separator")
	}
	if _, _, err := getURLContent(plain.base+"/a%5Cb", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("encoded backslash navigation: %v", err)
	}
	if plain.count("/a%5Cb") != 1 {
		t.Fatalf("encoded backslash requests = %d, want 1", plain.count("/a%5Cb"))
	}

	// 4. An ordinary page redirect to a denied final document is refused
	// before Action Rules/collection. The redirect request itself may already
	// have occurred; do not assert zero requests for it.
	if _, _, err := getURLContent(plain.base+"/redirect-to-private", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("redirect-to-denied final document err = %v", err)
	}
	if plain.count("/redirect-to-private") != 1 || plain.count("/private/x") != 1 {
		t.Fatalf("redirect requests: source=%d denied=%d, want 1/1",
			plain.count("/redirect-to-private"), plain.count("/private/x"))
	}

	// 5. A denied initial target is evaluated before its navigation and does
	// not become a successful page.
	deniedInitial := newRobotsFixtureServer(t, robotsFixtureRules)
	deniedCtx := robotsIntegrationContext(t, deniedInitial.base+"/private/x", driver, true)
	if _, _, _, _, err := deniedCtx.crawlInitialURLVDI("e2e"); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("denied initial source err = %v", err)
	}
	if deniedInitial.count("/robots.txt") != 1 || deniedInitial.count("/private/x") != 0 {
		t.Fatalf("denied initial requests: robots=%d source=%d, want 1/0",
			deniedInitial.count("/robots.txt"), deniedInitial.count("/private/x"))
	}
	if deniedCtx.Status.TotalPages.Load() != 0 {
		t.Fatalf("denied initial source incremented TotalPages: %d", deniedCtx.Status.TotalPages.Load())
	}

	// 6. Unknown origin remains unknown and is never prefetched.
	unknownCtx := robotsIntegrationContext(t, unknown.base+"/seed", driver, true)
	if !skipURL(unknownCtx, "e2e", unknown.base+"/ok") {
		t.Fatal("unknown origin was admitted")
	}
	if _, _, err := getURLContent(unknown.base+"/ok", unknownCtx.wd, 1, unknownCtx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("unknown-origin navigation err = %v", err)
	}
	if unknown.count("/ok") != 0 || unknown.count("/robots.txt") != 0 {
		t.Fatalf("unknown-origin requests: ok=%d robots=%d, want 0/0", unknown.count("/ok"), unknown.count("/robots.txt"))
	}

	// 7. Same-origin warm-up is not requested before the policy exists and is
	// requested only after the acquired policy permits it.
	warmup := newRobotsFixtureServer(t, robotsFixtureRules)
	warmupCtx := robotsIntegrationContext(t, warmup.base+"/seed", driver, true)
	warmupCtx.config.Crawler.ForceSFSSameOrigin = true
	warmupCtx.srcCfg["crawling_config"] = map[string]interface{}{"site": warmup.base + "/seed"}
	if err := setupBrowser(driver, warmupCtx); err != nil {
		t.Fatalf("setupBrowser before policy: %v", err)
	}
	if warmup.count("/seed") != 0 {
		t.Fatalf("warm-up requested the target before policy: %d", warmup.count("/seed"))
	}
	if err := warmupCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("warmup ensureRobotsPolicy: %v", err)
	}
	if err := setupBrowser(driver, warmupCtx); err != nil {
		t.Fatalf("setupBrowser after policy: %v", err)
	}
	if warmup.count("/seed") == 0 {
		t.Fatal("permitted warm-up did not run")
	}

	// 8. Confirmed 404 is a known empty policy and permits the target.
	notFoundCtx := robotsIntegrationContext(t, notFound.base+"/seed", driver, true)
	if err := notFoundCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("404 ensureRobotsPolicy: %v", err)
	}
	assertKnownRobotsPolicy(t, notFoundCtx, notFound.base)
	if _, _, err := getURLContent(notFound.base+"/ok", notFoundCtx.wd, 1, notFoundCtx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("404 policy target navigation: %v", err)
	}
	if notFound.count("/ok") != 1 {
		t.Fatalf("404-policy target requests = %d, want 1", notFound.count("/ok"))
	}

	// 9. 503 leaves the policy unavailable in the diagnostic state and is
	// ignored at admission; the target is collected normally.
	unavailableCtx := robotsIntegrationContext(t, unavailable.base+"/seed", driver, true)
	if err := unavailableCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("503 ensureRobotsPolicy: %v", err)
	}
	if policy, found := unavailableCtx.robotsPolicyForOrigin(unavailable.base); !found || policy.state != robotsPolicyUnreachable {
		t.Fatalf("503 policy state = %+v found=%v, want unreachable diagnostic state", policy, found)
	}
	if skipURL(unavailableCtx, "e2e", unavailable.base+"/ok") {
		t.Fatal("unavailable robots policy must not block the target")
	}
	if _, _, err := getURLContent(unavailable.base+"/ok", unavailableCtx.wd, 1, unavailableCtx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("503-policy target navigation: %v", err)
	}
	if unavailable.count("/ok") != 1 {
		t.Fatalf("503-policy target requests = %d, want 1", unavailable.count("/ok"))
	}

	// 10. A confirmed 204 has no committed document but is a known empty
	// policy; the narrow frame-only fallback must install that known outcome.
	noContentCtx := robotsIntegrationContext(t, noContent.base+"/seed", driver, true)
	if err := noContentCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("204 ensureRobotsPolicy: %v", err)
	}
	assertKnownRobotsPolicy(t, noContentCtx, noContent.base)
	if _, _, err := getURLContent(noContent.base+"/ok", noContentCtx.wd, 1, noContentCtx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("204 policy target navigation: %v", err)
	}
	if noContent.count("/ok") != 1 {
		t.Fatalf("204-policy target requests = %d, want 1", noContent.count("/ok"))
	}

	// 11. Policy-file redirect: follow it on the leased session, bind the rules
	// to the original origin, and apply them there.
	redirectCtx := robotsIntegrationContext(t, redirected.base+"/seed", driver, true)
	if err := redirectCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("redirect ensureRobotsPolicy: %v", err)
	}
	assertKnownRobotsPolicy(t, redirectCtx, redirected.base)
	if redirected.count("/robots.txt") != 1 || redirected.count("/policy.txt") != 1 {
		t.Fatalf("policy redirect requests: robots=%d policy=%d, want 1/1",
			redirected.count("/robots.txt"), redirected.count("/policy.txt"))
	}
	if !skipURL(redirectCtx, "e2e", redirected.base+"/blocked") {
		t.Fatal("redirected policy rule not applied to the original origin")
	}
	if _, _, err := getURLContent(redirected.base+"/ok", redirectCtx.wd, 1, redirectCtx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("redirected policy allowed target: %v", err)
	}
	if redirected.count("/ok") != 1 {
		t.Fatalf("redirected-policy allowed target requests = %d, want 1", redirected.count("/ok"))
	}
	if redirected.count("/blocked") != 0 {
		t.Fatalf("redirected-policy denied target requests = %d, want 0", redirected.count("/blocked"))
	}

	// 12. More than five observed hops cannot produce a usable policy; the
	// unavailable policy is ignored and the target remains collectable.
	chainCtx := robotsIntegrationContext(t, longChain.base+"/seed", driver, true)
	if err := chainCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("long-chain ensureRobotsPolicy: %v", err)
	}
	if policy, found := chainCtx.robotsPolicyForOrigin(longChain.base); !found || policy.state != robotsPolicyUnreachable {
		t.Fatalf("long-chain policy state = %+v found=%v, want unreachable diagnostic state", policy, found)
	}
	if skipURL(chainCtx, "e2e", longChain.base+"/ok") {
		t.Fatal("long-chain unavailable policy must not block the target")
	}
	if _, _, err := getURLContent(longChain.base+"/ok", chainCtx.wd, 1, chainCtx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("long-chain-policy target navigation: %v", err)
	}
	if longChain.count("/ok") != 1 {
		t.Fatalf("long-chain target requests = %d, want 1", longChain.count("/ok"))
	}

	// 13. Every unavailable/empty policy fixture must complete a full initial
	// source collection, cache the policy outcome, and keep policy metadata
	// isolated from the collected page. 404/204 are known empty policies; 503,
	// 429 and corrupted/oversized documents are diagnostic ignored policies.
	ignoredModes := []struct {
		name      string
		mode      robotsFixtureMode
		wantState robotsPolicyState
	}{
		{name: "missing-404", mode: robotsFixtureNotFound, wantState: robotsPolicyKnown},
		{name: "unavailable-503", mode: robotsFixtureUnavailable, wantState: robotsPolicyUnreachable},
		{name: "empty-204", mode: robotsFixtureNoContent, wantState: robotsPolicyKnown},
		{name: "corrupted-oversized", mode: robotsFixtureCorrupted, wantState: robotsPolicyUnreachable},
		{name: "rate-limited-429", mode: robotsFixtureRateLimited, wantState: robotsPolicyUnreachable},
	}
	for _, tc := range ignoredModes {
		fixture := newRobotsFixtureServer(t, tc.mode)
		ctx := robotsIntegrationContext(t, fixture.base+"/seed", driver, true)
		page, currentURL, html, _, err := ctx.crawlInitialURLVDI("e2e-" + tc.name)
		if err != nil {
			t.Fatalf("%s crawlInitialURLVDI: %v", tc.name, err)
		}
		if page == nil || currentURL != fixture.base+"/seed" || !strings.Contains(html, "fixture") {
			t.Fatalf("%s seed page not collected: pageNil=%v current=%q htmlLen=%d", tc.name, page == nil, currentURL, len(html))
		}
		if fixture.count("/robots.txt") != 1 || fixture.count("/seed") != 1 {
			t.Fatalf("%s requests: robots=%d seed=%d, want 1/1",
				tc.name, fixture.count("/robots.txt"), fixture.count("/seed"))
		}
		if fixture.indexOf("/robots.txt") > fixture.indexOf("/seed") {
			t.Fatalf("%s robots must precede seed: %v", tc.name, fixture.sequence())
		}
		policy, found := ctx.robotsPolicyForOrigin(fixture.base)
		if !found || policy.state != tc.wantState {
			t.Fatalf("%s policy = %+v found=%v, want state %v", tc.name, policy, found, tc.wantState)
		}
		if ctx.Status.TotalErrors.Load() != 0 || ctx.Status.LastError != "" {
			t.Fatalf("%s policy outcome was recorded as a collection error: errors=%d last=%q",
				tc.name, ctx.Status.TotalErrors.Load(), ctx.Status.LastError)
		}
		if ctx.Status.TotalPages.Load() != 0 {
			t.Fatalf("%s direct policy/seed navigation incremented TotalPages: %d", tc.name, ctx.Status.TotalPages.Load())
		}
		assertSeedLogIsolation(t, ctx, fixture.base+"/seed", fixture.base+"/robots.txt")

		// The failed/empty policy outcome is cached for this collection.
		if skipURL(ctx, "e2e-"+tc.name, fixture.base+"/second") {
			t.Fatalf("%s cached policy blocked a second target", tc.name)
		}
		if _, _, err := getURLContent(fixture.base+"/second", ctx.wd, 1, ctx, "e2e-"+tc.name, urlPurposePage); err != nil {
			t.Fatalf("%s second target navigation: %v", tc.name, err)
		}
		if fixture.count("/second") != 1 || fixture.count("/robots.txt") != 1 {
			t.Fatalf("%s cached requests: second=%d robots=%d, want 1/1",
				tc.name, fixture.count("/second"), fixture.count("/robots.txt"))
		}
		if ctx.Status.TotalErrors.Load() != 0 || ctx.Status.LastError != "" {
			t.Fatalf("%s collection errors after second target: errors=%d last=%q",
				tc.name, ctx.Status.TotalErrors.Load(), ctx.Status.LastError)
		}
	}

	// 14. A valid prohibiting policy remains enforced: robots is requested,
	// the denied initial seed is not requested, and it is not collected.
	prohibiting := newRobotsFixtureServer(t, robotsFixtureProhibiting)
	prohibitingCtx := robotsIntegrationContext(t, prohibiting.base+"/seed", driver, true)
	if _, _, _, _, err := prohibitingCtx.crawlInitialURLVDI("e2e-prohibiting"); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("prohibiting policy err = %v, want errRobotsDisallowed", err)
	}
	if prohibiting.count("/robots.txt") != 1 || prohibiting.count("/seed") != 0 {
		t.Fatalf("prohibiting policy requests: robots=%d seed=%d, want 1/0",
			prohibiting.count("/robots.txt"), prohibiting.count("/seed"))
	}
	if prohibitingCtx.Status.TotalPages.Load() != 0 {
		t.Fatalf("prohibiting policy collected a page: %d", prohibitingCtx.Status.TotalPages.Load())
	}

	// 15. Disabled mode performs no policy prefetch and keeps ordinary
	// navigation working.
	disabled := robotsIntegrationContext(t, plain.base+"/seed", driver, false)
	disabledRobotsBefore := plain.count("/robots.txt")
	if err := disabled.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("disabled ensureRobotsPolicy: %v", err)
	}
	if plain.count("/robots.txt") != disabledRobotsBefore {
		t.Fatalf("disabled mode requested robots.txt: %d -> %d", disabledRobotsBefore, plain.count("/robots.txt"))
	}
	beforePrivate := plain.count("/private/x")
	if _, _, err := getURLContent(plain.base+"/private/x", disabled.wd, 1, disabled, "e2e", urlPurposePage); err != nil {
		t.Fatalf("disabled navigation: %v", err)
	}
	if plain.count("/private/x") != beforePrivate+1 {
		t.Fatalf("disabled navigation did not request the target: %d -> %d", beforePrivate, plain.count("/private/x"))
	}

	// 16. Disabled mode uses a fresh origin and proves the browser's actual
	// query serialization reaches the wire without a policy prefetch.
	queryDisabled := newRobotsFixtureServer(t, robotsFixtureRules)
	disabledQuery := robotsIntegrationContext(t, queryDisabled.base+"/seed", driver, false)
	if _, _, err := getURLContent(queryDisabled.base+"/search?q='", disabledQuery.wd, 1, disabledQuery, "e2e", urlPurposePage); err != nil {
		t.Fatalf("disabled query navigation: %v", err)
	}
	if queryDisabled.count("/search?q=%27") != 1 {
		t.Fatalf("disabled literal-apostrophe wire requests = %d, want 1", queryDisabled.count("/search?q=%27"))
	}
	if queryDisabled.count("/robots.txt") != 0 {
		t.Fatalf("disabled query mode fetched robots.txt: %d", queryDisabled.count("/robots.txt"))
	}

	t.Logf("observed requests: plain robots=%d seed=%d public=%d private=%d allowed=%d a//b=%d a/b=%d; redirect robots=%d policy=%d blocked=%d; unknown robots=%d ok=%d; chain robots=%d ok=%d",
		plain.count("/robots.txt"), plain.count("/seed"), plain.count("/public"), plain.count("/private/x"),
		plain.count("/private/allowed"), plain.count("/a//b"), plain.count("/a/b"),
		redirected.count("/robots.txt"), redirected.count("/policy.txt"),
		redirected.count("/blocked"), unknown.count("/robots.txt"), unknown.count("/ok"),
		longChain.count("/robots.txt"), longChain.count("/ok"))
	t.Logf("query requests: wire-%%27=%d wire-%%2527=%d ordinary=%d wire-%%22=%d disabled-wire-%%27=%d",
		plain.count("/search?q=%27"), plain.count("/search?q=%2527"),
		plain.count("/search?q=plain"), plain.count("/search?q=%22"),
		queryDisabled.count("/search?q=%27"))
	t.Logf("worker accounting: skipped=%d pages=%d errors=%d; policy acquisitions=%d",
		ctx.Status.TotalSkipped.Load(), ctx.Status.TotalPages.Load(), ctx.Status.TotalErrors.Load(),
		plain.count("/robots.txt"))
}
