//go:build integration

package crawler

// Opt-in real-Selenium test for the robots.txt lifecycle.
//
// The default suite proves the parser, policy table, admission and event
// decoding deterministically. This test exercises the same code against a real
// browser and local HTTP fixtures with independent request counters:
//
//	THECROWLER_E2E_WEBDRIVER=1 \
//	  THECROWLER_E2E_WEBDRIVER_URL=http://127.0.0.1:4444/wd/hub \
//	  go test -tags=integration ./pkg/crawler -run TestRobotsTxtBrowserFixture -v
//
// Selenium must be able to reach the loopback fixtures created by this test
// (run it on the same host, or use a compatible network namespace). No external
// site, account or credential is used. A skipped run is not evidence that the
// browser path works.

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/pkg/config"
	cdb "github.com/pzaino/thecrowler/pkg/database"
	"github.com/pzaino/thecrowler/pkg/ruleset"
)

type robotsFixtureServer struct {
	server  *httptest.Server
	robots  atomic.Int32
	policy  atomic.Int32
	seed    atomic.Int32
	public  atomic.Int32
	private atomic.Int32
	allowed atomic.Int32
	blocked atomic.Int32
	ok      atomic.Int32
}

func newRobotsFixtureServer(t *testing.T, robotsRedirect bool) *robotsFixtureServer {
	t.Helper()
	fixture := &robotsFixtureServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, r *http.Request) {
		fixture.robots.Add(1)
		if robotsRedirect {
			http.Redirect(w, r, "/policy.txt", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /private\nAllow: /private/allowed\n"))
	})
	mux.HandleFunc("/policy.txt", func(w http.ResponseWriter, r *http.Request) {
		fixture.policy.Add(1)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("User-agent: *\nDisallow: /blocked\n"))
	})
	page := func(counter *atomic.Int32, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(body))
		}
	}
	mux.HandleFunc("/seed", page(&fixture.seed, `<html><body><a href="/public">public</a><a href="/private/x">private</a></body></html>`))
	mux.HandleFunc("/public", page(&fixture.public, `<html><body>public</body></html>`))
	mux.HandleFunc("/private/x", page(&fixture.private, `<html><body>private</body></html>`))
	mux.HandleFunc("/private/allowed", page(&fixture.allowed, `<html><body>allowed</body></html>`))
	mux.HandleFunc("/blocked", page(&fixture.blocked, `<html><body>blocked</body></html>`))
	mux.HandleFunc("/ok", page(&fixture.ok, `<html><body>ok</body></html>`))
	fixture.server = httptest.NewServer(mux)
	t.Cleanup(fixture.server.Close)
	return fixture
}

func robotsIntegrationContext(t *testing.T, sourceURL string, driver selenium.WebDriver, enabled bool) *ProcessContext {
	t.Helper()
	ctx := &ProcessContext{
		config: cfg.Config{
			Crawler: cfg.Crawler{
				CheckForRobots:     enabled,
				Interval:           "1",
				Delay:              "0",
				Timeout:            10,
				MaxRetries:         1,
				ResetCookiesPolicy: "never",
			},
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

	driver, err := selenium.NewRemote(selenium.Capabilities{"browserName": browser}, endpoint)
	if err != nil {
		t.Fatalf("create Selenium session at %s: %v", endpoint, err)
	}
	defer func() {
		_ = driver.Quit()
	}()

	plain := newRobotsFixtureServer(t, false)
	redirected := newRobotsFixtureServer(t, true)
	other := newRobotsFixtureServer(t, false)

	ctx := robotsIntegrationContext(t, plain.server.URL+"/seed", driver, true)
	ctx.SelID = 0

	// 1. Policy acquisition uses the existing session, before any target.
	if err := ctx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("ensureRobotsPolicy: %v", err)
	}
	if plain.robots.Load() != 1 {
		t.Fatalf("robots.txt requests = %d, want 1", plain.robots.Load())
	}
	if plain.seed.Load() != 0 {
		t.Fatalf("seed requests before policy evaluation = %d, want 0", plain.seed.Load())
	}
	if allowed, reason := ctx.robotsDecision(plain.server.URL + "/private/x"); allowed {
		t.Fatalf("/private must be denied, got %s", reason)
	}
	if allowed, reason := ctx.robotsDecision(plain.server.URL + "/private/allowed"); !allowed {
		t.Fatalf("/private/allowed must be admitted, got %s", reason)
	}

	// 2. A denied target never reaches the browser.
	if _, _, err := getURLContent(plain.server.URL+"/private/x", ctx.wd, 1, ctx, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("denied navigation err = %v", err)
	}
	if plain.private.Load() != 0 {
		t.Fatalf("denied target requests = %d, want 0", plain.private.Load())
	}

	// 3. A permitted target navigates on the same session.
	if _, _, err := getURLContent(plain.server.URL+"/public", ctx.wd, 1, ctx, "e2e", urlPurposePage); err != nil {
		t.Fatalf("allowed navigation: %v", err)
	}
	if plain.public.Load() != 1 {
		t.Fatalf("allowed target requests = %d, want 1", plain.public.Load())
	}
	if plain.robots.Load() != 1 {
		t.Fatalf("policy was fetched more than once: %d", plain.robots.Load())
	}

	// 4. An origin without an acquired policy is not traversed.
	unknown := robotsIntegrationContext(t, other.server.URL+"/seed", driver, true)
	if _, _, err := getURLContent(other.server.URL+"/ok", unknown.wd, 1, unknown, "e2e", urlPurposePage); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("unknown origin err = %v", err)
	}
	if other.ok.Load() != 0 {
		t.Fatalf("unknown-origin target requests = %d, want 0", other.ok.Load())
	}

	// 5. A browser-managed policy redirect binds the rules to the original
	// origin, and the redirect destination is not used as a policy origin.
	redirectCtx := robotsIntegrationContext(t, redirected.server.URL+"/seed", driver, true)
	if err := redirectCtx.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("redirected ensureRobotsPolicy: %v", err)
	}
	if redirected.robots.Load() != 1 || redirected.policy.Load() != 1 {
		t.Fatalf("redirect chain requests: robots=%d policy=%d, want 1/1",
			redirected.robots.Load(), redirected.policy.Load())
	}
	if allowed, reason := redirectCtx.robotsDecision(redirected.server.URL + "/blocked"); allowed {
		t.Fatalf("redirected policy /blocked must be denied, got %s", reason)
	}
	if allowed, reason := redirectCtx.robotsDecision(redirected.server.URL + "/ok"); !allowed {
		t.Fatalf("redirected policy /ok must be admitted, got %s", reason)
	}
	if redirected.blocked.Load() != 0 {
		t.Fatalf("redirected denied target requests = %d, want 0", redirected.blocked.Load())
	}

	// 6. The disabled path performs no policy request and keeps admission.
	before := plain.robots.Load()
	disabled := robotsIntegrationContext(t, plain.server.URL+"/seed", driver, false)
	if err := disabled.ensureRobotsPolicy("e2e"); err != nil {
		t.Fatalf("disabled ensureRobotsPolicy: %v", err)
	}
	if plain.robots.Load() != before {
		t.Fatalf("disabled mode requested robots.txt: %d -> %d", before, plain.robots.Load())
	}
	if allowed, _ := disabled.robotsDecision(plain.server.URL + "/private/x"); !allowed {
		t.Fatal("disabled mode must not apply a robots policy")
	}

	t.Logf("observed requests: robots=%d policy=%d seed=%d public=%d private=%d allowed=%d blocked=%d ok=%d",
		plain.robots.Load(), redirected.policy.Load(), plain.seed.Load(), plain.public.Load(),
		plain.private.Load(), plain.allowed.Load(), redirected.blocked.Load(), other.ok.Load())
}
