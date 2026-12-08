//go:build integration

package crawler

// Opt-in real-Selenium verification for crawling_config.enforce_final_url_scope.
//
//	THECROWLER_E2E_WEBDRIVER=1 \
//	THECROWLER_E2E_WEBDRIVER_URL=http://127.0.0.1:4444/wd/hub \
//	THECROWLER_E2E_FIXTURE_HOST=<address reachable from Selenium> \
//	go test -tags=integration ./pkg/crawler -run '^TestFinalURLScopeBrowserFixture$' -count=1 -v
//
// The fixture uses two controlled .test hostnames and a local HTTP server only.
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

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
)

type finalURLScopeFixture struct {
	base string
	mu   sync.Mutex
	hits map[string]int
}

func newFinalURLScopeFixture(t *testing.T) *finalURLScopeFixture {
	t.Helper()
	fixture := &finalURLScopeFixture{hits: make(map[string]int)}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if parsedHost, _, err := net.SplitHostPort(host); err == nil {
			host = parsedHost
		}
		fixture.mu.Lock()
		fixture.hits[host+r.RequestURI]++
		fixture.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		switch r.URL.Path {
		case "/redir-other":
			http.Redirect(w, r, fixture.baseFor("scope-b.test")+"/final", http.StatusFound)
		case "/shop/redir-outside":
			http.Redirect(w, r, "/outside", http.StatusFound)
		case "/base":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, `<html><head><base href="%s/"></head><body><a href="/target">target</a></body></html>`, fixture.baseFor("scope-b.test"))
		case "/seed", "/shop", "/same", "/outside", "/final", "/target":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, "<html><body>fixture %s %s</body></html>", r.Host, r.URL.Path)
		default:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = fmt.Fprintf(w, "<html><body>fixture %s %s</body></html>", r.Host, r.URL.Path)
		}
	})
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen fixture: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	fixture.base = fmt.Sprintf("http://%s:%d", finalURLScopeFixtureHost(t), ln.Addr().(*net.TCPAddr).Port)
	return fixture
}

func finalURLScopeFixtureHost(t *testing.T) string {
	t.Helper()
	host := strings.TrimSpace(os.Getenv("THECROWLER_E2E_FIXTURE_HOST"))
	if host == "" {
		host = "127.0.0.1"
	}
	return host
}

func (f *finalURLScopeFixture) baseFor(host string) string {
	parsed := strings.TrimPrefix(f.base, "http://")
	port := parsed[strings.LastIndex(parsed, ":"):]
	return "http://" + host + port
}

func (f *finalURLScopeFixture) count(host, requestURI string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[host+requestURI]
}

func newFinalURLScopeChrome(t *testing.T, endpoint, hostIP string) selenium.WebDriver {
	t.Helper()
	args := []string{
		"--no-proxy-server",
		"--headless=new",
		"--host-resolver-rules=MAP scope-a.test " + hostIP + ", MAP scope-b.test " + hostIP,
	}
	caps := selenium.Capabilities{
		"browserName":        "chrome",
		"goog:chromeOptions": map[string]interface{}{"args": args},
	}
	caps.AddLogging(log.Capabilities{"performance": "ALL"})
	driver, err := selenium.NewRemote(caps, endpoint)
	if err != nil {
		t.Fatalf("Selenium session: %v", err)
	}
	t.Cleanup(func() { _ = driver.Quit() })
	return driver
}

func finalURLScopeContext(driver selenium.WebDriver, sourceURL string, restricted uint, enabled bool) *ProcessContext {
	ctx := &ProcessContext{
		config: cfg.Config{
			Crawler: cfg.Crawler{
				BrowsingMode:       "recursive",
				Interval:           "0",
				Delay:              "0",
				Timeout:            15,
				MaxRetries:         0,
				MaxLinks:           100,
				MaxDepth:           5,
				ResetCookiesPolicy: "never",
			},
			HTTPHeaders: cfg.HTTPConfig{FollowRedirects: true},
		},
		source:               &cdb.Source{ID: 1, URL: sourceURL, Restricted: restricted},
		Status:               &Status{},
		srcCfg:               map[string]interface{}{"crawling_config": map[string]interface{}{"enforce_final_url_scope": enabled}},
		enforceFinalURLScope: enabled,
		re:                   &ruleset.RuleEngine{},
		visitedLinks:         map[string]bool{},
	}
	ctx.wd = driver
	return ctx
}

func TestFinalURLScopeBrowserFixture(t *testing.T) {
	if strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER")) != "1" {
		t.Skip("set THECROWLER_E2E_WEBDRIVER=1")
	}
	endpoint := strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER_URL"))
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4444/wd/hub"
	}
	fixture := newFinalURLScopeFixture(t)
	driver := newFinalURLScopeChrome(t, endpoint, finalURLScopeFixtureHost(t))
	source := fixture.baseFor("scope-a.test") + "/"

	// Positive control: same-host navigation is accepted with the opt-in on.
	ctx := finalURLScopeContext(driver, source, 1, true)
	before := fixture.count("scope-a.test", "/same")
	if _, _, err := getURLContent(source+"same", ctx.wd, 1, ctx, "scope-test", urlPurposePage); err != nil {
		t.Fatalf("same-host navigation: %v", err)
	}
	if got := fixture.count("scope-a.test", "/same") - before; got != 1 {
		t.Fatalf("same-host requests = %d, want 1", got)
	}

	// Historical behaviour remains when the opt-in is disabled.
	ctx = finalURLScopeContext(driver, source, 1, false)
	before = fixture.count("scope-b.test", "/final")
	if _, _, err := getURLContent(source+"redir-other", ctx.wd, 1, ctx, "scope-test", urlPurposePage); err != nil {
		t.Fatalf("opt-out cross-origin redirect should be accepted: %v", err)
	}
	if got := fixture.count("scope-b.test", "/final") - before; got != 1 {
		t.Fatalf("opt-out final requests = %d, want 1", got)
	}

	// Opt-in cross-origin redirect is refused after the browser has requested
	// the final document.
	ctx = finalURLScopeContext(driver, source, 1, true)
	before = fixture.count("scope-b.test", "/final")
	_, _, err := getURLContent(source+"redir-other", ctx.wd, 1, ctx, "scope-test", urlPurposePage)
	if !errors.Is(err, errFinalURLOutOfScope) {
		t.Fatalf("opt-in cross-origin redirect error = %v, want errFinalURLOutOfScope", err)
	}
	if got := fixture.count("scope-b.test", "/final") - before; got != 1 {
		t.Fatalf("opt-in final requests = %d, want 1 (acceptance is not interception)", got)
	}

	// Same-origin redirect that leaves a level-1 path subtree is refused.
	shop := fixture.baseFor("scope-a.test") + "/shop"
	ctx = finalURLScopeContext(driver, shop, 1, true)
	_, _, err = getURLContent(shop+"/redir-outside", ctx.wd, 1, ctx, "scope-test", urlPurposePage)
	if !errors.Is(err, errFinalURLOutOfScope) {
		t.Fatalf("opt-in subtree redirect error = %v, want errFinalURLOutOfScope", err)
	}
	if fixture.count("scope-a.test", "/outside") == 0 {
		t.Fatal("fixture did not observe the same-origin redirect target request")
	}

	// Right-click resolves the element href against <base>; with the opt-in
	// enabled, the cross-host landing document must be refused before
	// collection/indexing.
	basePage := fixture.baseFor("scope-a.test") + "/base"
	ctx = finalURLScopeContext(driver, basePage, 1, true)
	if _, _, err := getURLContent(basePage, ctx.wd, 1, ctx, "scope-test", urlPurposePage); err != nil {
		t.Fatalf("base page navigation: %v", err)
	}
	before = fixture.count("scope-b.test", "/target")
	err = rightClick(ctx, "scope-test", LinkItem{PageURL: basePage, Link: "/target"})
	if !errors.Is(err, errFinalURLOutOfScope) {
		t.Fatalf("right-click <base> error = %v, want errFinalURLOutOfScope", err)
	}
	if got := fixture.count("scope-b.test", "/target") - before; got != 1 {
		t.Fatalf("right-click <base> final requests = %d, want 1", got)
	}
}
