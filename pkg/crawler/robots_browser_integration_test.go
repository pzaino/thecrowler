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

	cfg "github.com/pzaino/thecrowler/pkg/config"
	cdb "github.com/pzaino/thecrowler/pkg/database"
	"github.com/pzaino/thecrowler/pkg/ruleset"
)

type robotsFixtureMode string

const (
	robotsFixtureRules       robotsFixtureMode = "rules"
	robotsFixtureNotFound    robotsFixtureMode = "not-found"
	robotsFixtureUnavailable robotsFixtureMode = "unavailable"
	robotsFixtureRedirect    robotsFixtureMode = "redirect"
	robotsFixtureNoContent   robotsFixtureMode = "no-content"
	robotsFixtureLongChain   robotsFixtureMode = "long-chain"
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
		default:
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("User-agent: *\nDisallow: /private\nAllow: /private/allowed\nDisallow: /a/b$\nDisallow: /blocked\n"))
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
	if capabilities, capErr := driver.Capabilities(); capErr == nil {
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

	// 2. Actual worker admission and navigation on the leased session.
	if !skipURL(ctx, "e2e", plain.base+"/private/x") {
		t.Fatal("admission did not skip a denied child")
	}
	if skipURL(ctx, "e2e", plain.base+"/public") {
		t.Fatal("admission skipped an allowed child")
	}
	if _, _, err := getURLContent(plain.base+"/private/x", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("denied child navigation err = %v", err)
	}
	if plain.count("/private/x") != 0 {
		t.Fatalf("denied child requests = %d, want 0", plain.count("/private/x"))
	}
	if _, _, err := getURLContent(plain.base+"/public", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("allowed child navigation: %v", err)
	}
	if plain.count("/public") != 1 {
		t.Fatalf("allowed child requests = %d, want 1", plain.count("/public"))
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

	// 9. 503 is unreachable and denies the origin without a target request.
	unavailableCtx := robotsIntegrationContext(t, unavailable.base+"/seed", driver, true)
	if err := unavailableCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("503 ensureRobotsPolicy: %v", err)
	}
	if policy, found := unavailableCtx.robotsPolicyForOrigin(unavailable.base); !found || policy.state != robotsPolicyUnreachable {
		t.Fatalf("503 policy state = %+v found=%v, want unreachable", policy, found)
	}
	if !skipURL(unavailableCtx, "e2e", unavailable.base+"/ok") {
		t.Fatal("unreachable origin was admitted")
	}
	if unavailable.count("/ok") != 0 {
		t.Fatalf("unreachable-policy target requests = %d, want 0", unavailable.count("/ok"))
	}

	// 10. A confirmed 204 has no committed document but is a known empty
	// policy; the narrow frame-only fallback must not deny the origin.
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

	// 12. More than five observed hops must not install an allow policy.
	chainCtx := robotsIntegrationContext(t, longChain.base+"/seed", driver, true)
	if err := chainCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("long-chain ensureRobotsPolicy: %v", err)
	}
	if policy, found := chainCtx.robotsPolicyForOrigin(longChain.base); !found || policy.state != robotsPolicyUnreachable {
		t.Fatalf("long-chain policy state = %+v found=%v, want unreachable", policy, found)
	}
	if !skipURL(chainCtx, "e2e", longChain.base+"/ok") {
		t.Fatal("long-chain origin was admitted")
	}
	if longChain.count("/ok") != 0 {
		t.Fatalf("long-chain target requests = %d, want 0", longChain.count("/ok"))
	}

	// 13. Disabled mode performs no policy prefetch and keeps ordinary
	// navigation working.
	disabled := robotsIntegrationContext(t, plain.base+"/seed", driver, false)
	beforeRobots := plain.count("/robots.txt")
	if err := disabled.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("disabled ensureRobotsPolicy: %v", err)
	}
	if plain.count("/robots.txt") != beforeRobots {
		t.Fatalf("disabled mode requested robots.txt: %d -> %d", beforeRobots, plain.count("/robots.txt"))
	}
	beforePrivate := plain.count("/private/x")
	if _, _, err := getURLContent(plain.base+"/private/x", disabled.wd, 1, disabled, "e2e", urlPurposePage); err != nil {
		t.Fatalf("disabled navigation: %v", err)
	}
	if plain.count("/private/x") != beforePrivate+1 {
		t.Fatalf("disabled navigation did not request the target: %d -> %d", beforePrivate, plain.count("/private/x"))
	}

	// 14. XHR collection is disabled throughout; the seed page's log buffer
	// must not contain the policy navigation.
	if ctx.config.Crawler.CollectXHR {
		t.Fatal("fixture unexpectedly enabled XHR collection")
	}
	if err := ingestPerformanceLogs(ctx); err == nil {
		if logs, ok := ctx.performanceLogSnapshot(); ok {
			for _, entry := range logs {
				if strings.Contains(entry.Message, `/robots.txt`) && strings.Contains(entry.Message, `"type":"Document"`) {
					t.Fatalf("policy navigation leaked into the seed page performance log: %s", entry.Message)
				}
			}
		}
	}

	t.Logf("observed requests: plain robots=%d seed=%d public=%d private=%d a//b=%d a/b=%d; redirect robots=%d policy=%d blocked=%d; unknown robots=%d ok=%d; chain robots=%d ok=%d",
		plain.count("/robots.txt"), plain.count("/seed"), plain.count("/public"), plain.count("/private/x"),
		plain.count("/a//b"), plain.count("/a/b"), redirected.count("/robots.txt"), redirected.count("/policy.txt"),
		redirected.count("/blocked"), unknown.count("/robots.txt"), unknown.count("/ok"),
		longChain.count("/robots.txt"), longChain.count("/ok"))
}
