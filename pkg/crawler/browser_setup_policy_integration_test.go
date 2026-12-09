//go:build integration

package crawler

// Opt-in real-Selenium verification for the per-source browser setup policy.
// It is intentionally credential-free and uses local fixtures only.
//
//	THECROWLER_E2E_WEBDRIVER=1 \
//	THECROWLER_E2E_WEBDRIVER_URL=http://127.0.0.1:4444/wd/hub \
//	THECROWLER_E2E_FIXTURE_HOST=<address reachable from Selenium> \
//	go test -tags=integration ./pkg/crawler -run '^TestBrowserSetupPolicyBrowserFixture$' -count=1 -v
//
// A skipped run is not a passing browser verification.

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func browserSetupFixtureHost() string {
	host := strings.TrimSpace(os.Getenv("THECROWLER_E2E_FIXTURE_HOST"))
	if host == "" {
		return "127.0.0.1"
	}
	return host
}

func newBrowserSetupFixture(t *testing.T) string {
	t.Helper()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = fmt.Fprintf(w, "<html><head><title>setup fixture</title></head><body>page %s</body></html>", r.URL.Path)
	})
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen fixture: %v", err)
	}
	srv := &http.Server{Handler: handler}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return fmt.Sprintf("http://%s:%d", browserSetupFixtureHost(), ln.Addr().(*net.TCPAddr).Port)
}

func browserSetupIntegrationContext(base string, driver selenium.WebDriver) *ProcessContext {
	ctx := &ProcessContext{
		config: cfg.Config{
			Crawler: cfg.Crawler{
				Platform:           "desktop",
				BrowserPlatform:    "linux",
				Interval:           "0",
				Delay:              "0",
				Timeout:            15,
				MaxRetries:         1,
				ResetCookiesPolicy: "never",
				ChangeUserAgent:    "never",
				BrowserSetupPolicy: cfg.BrowserSetupPolicyOnSessionStart,
				BrowsingMode:       "recursive",
			},
		},
		SelID:        0,
		source:       &cdb.Source{ID: 1, URL: base + "/one", Restricted: 4},
		Status:       &Status{},
		srcCfg:       map[string]interface{}{},
		visitedLinks: map[string]bool{},
	}
	ctx.config.Selenium = []cfg.Selenium{{Type: "chrome"}}
	ctx.wd = driver
	return ctx
}

func TestBrowserSetupPolicyBrowserFixture(t *testing.T) {
	if strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER")) != "1" {
		t.Skip("set THECROWLER_E2E_WEBDRIVER=1 and provide a reachable Selenium endpoint")
	}
	endpoint := strings.TrimSpace(os.Getenv("THECROWLER_E2E_WEBDRIVER_URL"))
	if endpoint == "" {
		endpoint = "http://127.0.0.1:4444/wd/hub"
	}
	logSeleniumGridVersions(t, endpoint)

	caps := selenium.Capabilities{"browserName": "chrome"}
	caps.AddLogging(log.Capabilities{"performance": "ALL", "browser": "ALL"})
	driver, err := selenium.NewRemote(caps, endpoint)
	if err != nil {
		t.Fatalf("create Selenium session at %s: %v", endpoint, err)
	}
	defer func() { _ = driver.Quit() }()
	if strings.TrimSpace(driver.SessionID()) == "" {
		t.Fatal("Selenium session is empty")
	}
	if err := driver.Get("about:blank"); err != nil {
		t.Fatalf("Selenium session is not usable: %v", err)
	}

	base := newBrowserSetupFixture(t)
	ctx := browserSetupIntegrationContext(base, driver)

	// Establish the persistent identity registration once. Generic setup is
	// then exercised under on_session_start.
	if err := changeUserAgent(&driver, ctx); err != nil {
		t.Fatalf("establish browser identity: %v", err)
	}
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("first browser setup: %v", err)
	}
	if err := driver.Get(base + "/one"); err != nil {
		t.Fatalf("navigate page one: %v", err)
	}
	firstUA, err := driver.ExecuteScript("return navigator.userAgent", nil)
	if err != nil {
		t.Fatalf("read page one user agent: %v", err)
	}
	firstWebdriver, err := driver.ExecuteScript("return navigator.webdriver", nil)
	if err != nil {
		t.Fatalf("read page one webdriver flag: %v", err)
	}
	if firstWebdriver == true {
		t.Fatal("identity script did not remove navigator.webdriver on page one")
	}

	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("second browser setup: %v", err)
	}
	if err := driver.Get(base + "/two"); err != nil {
		t.Fatalf("navigate page two: %v", err)
	}
	secondUA, err := driver.ExecuteScript("return navigator.userAgent", nil)
	if err != nil {
		t.Fatalf("read page two user agent: %v", err)
	}
	secondWebdriver, err := driver.ExecuteScript("return navigator.webdriver", nil)
	if err != nil {
		t.Fatalf("read page two webdriver flag: %v", err)
	}
	if secondWebdriver == true {
		t.Fatal("identity script did not survive the second navigation")
	}
	if fmt.Sprint(firstUA) != fmt.Sprint(secondUA) {
		t.Fatalf("user agent changed across reused session: page1=%v page2=%v", firstUA, secondUA)
	}
	if driver.SessionID() == "" {
		t.Fatal("browser session was unexpectedly replaced")
	}
}
