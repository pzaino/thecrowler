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
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func robotsAdmissionContext(t *testing.T, enabled bool, document string) *ProcessContext {
	t.Helper()
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{CheckForRobots: enabled, MaxLinks: 0}},
		source:       &cdb.Source{ID: 7, URL: "https://example.test/", Restricted: 4},
		Status:       &Status{},
		srcCfg:       map[string]interface{}{},
		visitedLinks: map[string]bool{},
	}
	if enabled {
		ctx.setRobotsPolicy(testRobotsPolicy(t, document))
	}
	return ctx
}

func TestSkipURLRobotsPolicyInteraction(t *testing.T) {
	const document = `
User-agent: *
Disallow: /private
Allow: /private/allowed
`

	t.Run("disabled preserves existing admission", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, false, document)
		if skipURL(ctx, "test", "https://example.test/private/x") {
			t.Fatal("disabled mode must not apply robots policy")
		}
	})

	t.Run("denied and allowed targets", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, document)
		if !skipURL(ctx, "test", "https://example.test/private/x") {
			t.Fatal("disallowed target must be skipped")
		}
		if skipURL(ctx, "test", "https://example.test/private/allowed/x") {
			t.Fatal("Allow exception must be admitted")
		}
		if skipURL(ctx, "test", "https://example.test/public") {
			t.Fatal("unmatched target must be admitted")
		}
	})

	t.Run("unknown origin is denied", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, document)
		if !skipURL(ctx, "test", "https://other.example.test/page") {
			t.Fatal("unknown origin must be denied while robots checking is enabled")
		}
	})

	t.Run("known empty policy permits", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, "User-agent: otherbot\nDisallow: /\n")
		if skipURL(ctx, "test", "https://example.test/anything") {
			t.Fatal("no matching group must allow")
		}
	})

	t.Run("ignored unavailable policy permits", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /\n")
		ctx.setRobotsPolicy(&robotsPolicy{
			origin:    "https://example.test",
			state:     robotsPolicyUnreachable,
			fetchedAt: time.Now(),
		})
		if skipURL(ctx, "test", "https://example.test/anything") {
			t.Fatal("an unavailable cached policy must be ignored at admission")
		}
		if allowed, reason := ctx.robotsDecision("https://example.test/anything"); !allowed || reason != robotsReasonUnreachable {
			t.Fatalf("allowed=%v reason=%q, want ignored unavailable policy", allowed, reason)
		}
	})

	t.Run("existing exclusions win over robots Allow", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, "User-agent: *\nAllow: /\n")
		ctx.compiledUURLs = map[string]*regexp.Regexp{
			"/private": regexp.MustCompile(`/private`),
		}
		if !skipURL(ctx, "test", "https://example.test/private/x") {
			t.Fatal("unwanted_urls must still skip even when robots allows")
		}

		ctx = robotsAdmissionContext(t, true, "User-agent: *\nAllow: /\n")
		ctx.userURLPatterns = []string{"!/private"}
		if !skipURL(ctx, "test", "https://example.test/private/x") {
			t.Fatal("a negative user pattern must still skip even when robots allows")
		}
	})

	t.Run("user include cannot override robots Disallow", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
		ctx.userURLPatterns = []string{`^https://example\.test/private`}
		if !skipURL(ctx, "test", "https://example.test/private/x") {
			t.Fatal("robots denial must still apply after a user include pattern")
		}
	})

	t.Run("restriction level still wins", func(t *testing.T) {
		ctx := robotsAdmissionContext(t, true, "User-agent: *\nAllow: /\n")
		ctx.source.Restricted = 0
		if !skipURL(ctx, "test", "https://example.test/other") {
			t.Fatal("the existing restricted policy must still skip")
		}
	})
}

// panickingDriver fails the test if any WebDriver method is used. It proves
// that a robots-policy skip is decided before browser navigation.
type panickingDriver struct {
	selenium.WebDriver
}

func TestWorkerSkipsRobotsTargetWithoutNavigation(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	ctx.wd = &panickingDriver{}

	jobs := make(chan LinkItem, 1)
	jobs <- LinkItem{PageURL: "https://example.test/", Link: "https://example.test/private/x"}
	close(jobs)

	if err := worker(ctx, 1, jobs); err != nil {
		t.Fatalf("worker: %v", err)
	}
	if got := ctx.Status.TotalSkipped.Load(); got != 1 {
		t.Fatalf("TotalSkipped = %d, want 1", got)
	}
	if got := ctx.Status.TotalPages.Load(); got != 0 {
		t.Fatalf("TotalPages = %d, want 0", got)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 0 {
		t.Fatalf("TotalErrors = %d, want 0", got)
	}
	if ctx.visitedLinks["https://example.test/private/x"] {
		t.Fatal("a denied target must not be marked visited as a page")
	}
}

func TestGetURLContentRejectsDeniedTargetBeforeBrowserWork(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	ctx.wd = &panickingDriver{}
	_, _, err := getURLContent("https://example.test/private/x", ctx.wd, 1, ctx, "test", urlPurposePage)
	if !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("err = %v, want errRobotsDisallowed before WebDriver use", err)
	}

	disabled := robotsAdmissionContext(t, false, "User-agent: *\nDisallow: /private\n")
	_, _, err = getURLContent("https://example.test/private/x", nil, 1, disabled, "test", urlPurposePage)
	if err == nil || strings.Contains(err.Error(), "robots") {
		t.Fatalf("disabled mode reached the robots guard: %v", err)
	}
}

func TestGuardRobotsDestination(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")

	if err := ctx.guardRobotsDestination(""); !errors.Is(err, errRobotsDestinationUnresolved) {
		t.Fatalf("empty destination err = %v", err)
	}
	if err := ctx.guardRobotsDestination("https://example.test/private/x"); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("denied destination err = %v", err)
	}
	if err := ctx.guardRobotsDestination("https://example.test/public"); err != nil {
		t.Fatalf("allowed destination err = %v", err)
	}

	disabled := robotsAdmissionContext(t, false, "User-agent: *\nDisallow: /private\n")
	if err := disabled.guardRobotsDestination(""); err != nil {
		t.Fatalf("disabled mode must not guard destinations: %v", err)
	}
}

// fakeLinkElement fakes the narrow WebElement surface used by destination
// resolution.
type fakeLinkElement struct {
	selenium.WebElement
	property  string
	attribute string
	propErr   error
	attrErr   error
}

func (e *fakeLinkElement) GetProperty(string) (string, error) { return e.property, e.propErr }
func (e *fakeLinkElement) GetAttribute(string) (string, error) {
	return e.attribute, e.attrErr
}

func TestResolveLinkElementDestination(t *testing.T) {
	element := &fakeLinkElement{property: "https://example.test/private/resolved"}
	destination, err := resolveLinkElementDestination(element, "https://example.test/page")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if destination != "https://example.test/private/resolved" {
		t.Fatalf("destination = %q", destination)
	}

	// The attribute fallback resolves a relative href against the current page.
	element = &fakeLinkElement{propErr: errors.New("no property"), attribute: "/private/relative"}
	destination, err = resolveLinkElementDestination(element, "https://example.test/dir/page")
	if err != nil {
		t.Fatalf("resolve relative: %v", err)
	}
	if destination != "https://example.test/private/relative" {
		t.Fatalf("relative destination = %q", destination)
	}

	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	if err := ctx.guardRobotsDestination(destination); !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("resolved denied destination err = %v", err)
	}

	if _, err := resolveLinkElementDestination(nil, "https://example.test/"); err == nil {
		t.Fatal("nil element must fail closed")
	}
	if _, err := resolveLinkElementDestination(&fakeLinkElement{propErr: errors.New("x"), attrErr: errors.New("y")}, "https://example.test/"); err == nil {
		t.Fatal("unresolvable href must fail closed")
	}
}

// warmupDriver records navigations and supports the setupBrowser surface.
type warmupDriver struct {
	fakeSetupDriver
	visited []string
}

func (d *warmupDriver) Get(target string) error {
	d.visited = append(d.visited, target)
	return nil
}

func TestSetupBrowserWarmupRespectsRobotsPolicy(t *testing.T) {
	base := func(enabled bool) *ProcessContext {
		ctx := &ProcessContext{
			config: cfg.Config{Crawler: cfg.Crawler{
				Platform:           "desktop",
				ResetCookiesPolicy: "never",
				ForceSFSSameOrigin: true,
			}},
			source: &cdb.Source{URL: "https://example.test/"},
			SelID:  0,
			srcCfg: map[string]interface{}{"crawling_config": map[string]interface{}{"site": "https://example.test/"}},
		}
		ctx.config.Crawler.CheckForRobots = enabled
		return ctx
	}

	t.Run("no policy means no warm-up", func(t *testing.T) {
		ctx := base(true)
		driver := &warmupDriver{fakeSetupDriver: fakeSetupDriver{sessionID: "warmup-1"}}
		ctx.wd = driver
		if err := setupBrowser(driver, ctx); err != nil {
			t.Fatalf("setupBrowser: %v", err)
		}
		for _, visited := range driver.visited {
			if visited == "https://example.test/" {
				t.Fatal("the target must not be requested before its policy is known")
			}
		}
	})

	t.Run("allowed policy enables the warm-up", func(t *testing.T) {
		ctx := base(true)
		ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nAllow: /\n"))
		driver := &warmupDriver{fakeSetupDriver: fakeSetupDriver{sessionID: "warmup-2"}}
		ctx.wd = driver
		if err := setupBrowser(driver, ctx); err != nil {
			t.Fatalf("setupBrowser: %v", err)
		}
		if !containsString(driver.visited, "https://example.test/") {
			t.Fatalf("allowed warm-up did not run: %v", driver.visited)
		}
	})

	t.Run("denied policy skips the warm-up", func(t *testing.T) {
		ctx := base(true)
		ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nDisallow: /\n"))
		driver := &warmupDriver{fakeSetupDriver: fakeSetupDriver{sessionID: "warmup-3"}}
		ctx.wd = driver
		if err := setupBrowser(driver, ctx); err != nil {
			t.Fatalf("setupBrowser: %v", err)
		}
		if containsString(driver.visited, "https://example.test/") {
			t.Fatalf("denied warm-up must be skipped: %v", driver.visited)
		}
	})

	t.Run("ignored unavailable policy permits the warm-up", func(t *testing.T) {
		ctx := base(true)
		ctx.setRobotsPolicy(&robotsPolicy{
			origin:    "https://example.test",
			state:     robotsPolicyUnreachable,
			fetchedAt: time.Now(),
		})
		driver := &warmupDriver{fakeSetupDriver: fakeSetupDriver{sessionID: "warmup-ignored"}}
		ctx.wd = driver
		if err := setupBrowser(driver, ctx); err != nil {
			t.Fatalf("setupBrowser: %v", err)
		}
		if !containsString(driver.visited, "https://example.test/") {
			t.Fatalf("ignored policy must not block the warm-up: %v", driver.visited)
		}
	})

	t.Run("policy resource never warms up", func(t *testing.T) {
		ctx := base(true)
		ctx.setRobotsPolicy(testRobotsPolicy(t, "User-agent: *\nAllow: /\n"))
		driver := &warmupDriver{fakeSetupDriver: fakeSetupDriver{sessionID: "warmup-4"}}
		ctx.wd = driver
		if err := setupBrowserForPurpose(driver, ctx, urlPurposeRobotsPolicy); err != nil {
			t.Fatalf("setupBrowserForPurpose: %v", err)
		}
		if containsString(driver.visited, "https://example.test/") {
			t.Fatalf("policy navigation must not warm up the target: %v", driver.visited)
		}
	})

	t.Run("disabled mode keeps the warm-up", func(t *testing.T) {
		ctx := base(false)
		driver := &warmupDriver{fakeSetupDriver: fakeSetupDriver{sessionID: "warmup-5"}}
		ctx.wd = driver
		if err := setupBrowser(driver, ctx); err != nil {
			t.Fatalf("setupBrowser: %v", err)
		}
		if !containsString(driver.visited, "https://example.test/") {
			t.Fatalf("disabled mode must preserve the warm-up: %v", driver.visited)
		}
	})
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestRobotsPolicyDoesNotExpireWithinWindow(t *testing.T) {
	policy := testRobotsPolicy(t, "User-agent: *\nDisallow: /private\n")
	policy.fetchedAt = time.Now().Add(-23 * time.Hour)
	if !policy.allowsRequestTarget("/public") {
		t.Fatal("a policy inside the 24 hour window must remain usable")
	}
}

func TestRobotsScopeLimitedToHTTPSources(t *testing.T) {
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{CheckForRobots: true}},
		source: &cdb.Source{ID: 9, URL: "ftp://example.test/pub/", Restricted: 4},
		Status: &Status{},
		srcCfg: map[string]interface{}{},
	}
	// The policy table must not affect a non-HTTP(S) source, even for HTTP
	// links discovered from it.
	if allowed, reason := ctx.robotsDecision("https://other.example.test/page"); !allowed || reason != robotsReasonNotApplicable {
		t.Fatalf("allowed=%v reason=%q, want not-applicable", allowed, reason)
	}
	if skipURL(ctx, "test", "https://other.example.test/page") {
		t.Fatal("a non-HTTP source must keep its existing admission behaviour")
	}
}

func TestIsRobotsPolicyRefusal(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"disallowed", errRobotsDisallowed, true},
		{"wrapped disallowed", fmt.Errorf("navigation: %w", errRobotsDisallowed), true},
		{"unresolved", errRobotsDestinationUnresolved, true},
		{"wrapped unresolved", fmt.Errorf("resolve: %w", errRobotsDestinationUnresolved), true},
		{"transport", errors.New("connection reset"), false},
		{"critical", errors.New(errCriticalError), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRobotsPolicyRefusal(tc.err); got != tc.want {
				t.Fatalf("isRobotsPolicyRefusal(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

// policyWorkerDriver drives clickLink to the unresolved-destination path
// without touching the network or a real browser.
type policyWorkerDriver struct {
	selenium.WebDriver
	current string
}

func (d *policyWorkerDriver) SessionID() string { return "fake-session" }
func (d *policyWorkerDriver) CurrentURL() (string, error) {
	return d.current, nil
}
func (d *policyWorkerDriver) Title() (string, error) { return "fake title", nil }
func (d *policyWorkerDriver) FindElement(string, string) (vdi.WebElement, error) {
	return &fakeLinkElement{propErr: errors.New("no property"), attrErr: errors.New("no attribute")}, nil
}

func TestWorkerAccountsPolicyRefusalAsSkip(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nAllow: /\n")
	ctx.config.Crawler.BrowsingMode = optBrowsingHuman
	ctx.wd = &policyWorkerDriver{current: "https://example.test/"}
	ctx.re = &ruleset.RuleEngine{}

	jobs := make(chan LinkItem, 1)
	jobs <- LinkItem{PageURL: "https://example.test/", Link: "https://example.test/page"}
	close(jobs)

	if err := worker(ctx, 1, jobs); err != nil {
		t.Fatalf("worker: %v", err)
	}
	if got := ctx.Status.TotalSkipped.Load(); got != 1 {
		t.Fatalf("TotalSkipped = %d, want 1", got)
	}
	if got := ctx.Status.TotalErrors.Load(); got != 0 {
		t.Fatalf("TotalErrors = %d, want 0; a policy refusal is not a generic error", got)
	}
	if got := ctx.Status.TotalPages.Load(); got != 0 {
		t.Fatalf("TotalPages = %d, want 0", got)
	}
	if ctx.visitedLinks["https://example.test/page"] {
		t.Fatal("an unresolved policy target must not be marked visited as a successful page")
	}
}

func TestRightClickRejectsDeniedLandingBeforeActions(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	ctx.config.Crawler.Interval = "0"
	ctx.re = &ruleset.RuleEngine{}
	defaultConfig := json.RawMessage(defaultActionRulesConfig)
	ctx.source.Config = &defaultConfig
	driver := &rightClickDriver{current: "https://example.test/public"}
	ctx.wd = driver

	link := LinkItem{PageURL: "https://example.test/public", Link: "https://example.test/public"}
	err := rightClick(ctx, "test", link)
	if !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("rightClick err = %v, want errRobotsDisallowed", err)
	}
	if driver.currentCalls != 2 {
		t.Fatalf("CurrentURL calls = %d, want 2 (pre-action acceptance must stop before Action Rules)", driver.currentCalls)
	}
}

// rightClickDriver returns an allowed resolved href, then lands on the denied
// current URL supplied by the test.
type rightClickDriver struct {
	selenium.WebDriver
	current      string
	currentCalls int
}

func (d *rightClickDriver) SessionID() string { return "fake-session" }
func (d *rightClickDriver) Title() (string, error) {
	return "fake title", nil
}
func (d *rightClickDriver) CurrentURL() (string, error) {
	d.currentCalls++
	return d.current, nil
}
func (d *rightClickDriver) Log(log.Type) ([]log.Message, error) { return nil, nil }
func (d *rightClickDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	if strings.Contains(script, "querySelector") {
		// resolveRightClickDestination pre-check: pretend the resolved link is
		// allowed, then simulate the browser landing on the denied document.
		d.current = "https://example.test/private"
		return "https://example.test/public", nil
	}
	return nil, nil
}

func TestClickLinkRejectsDeniedLandingAfterActions(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	ctx.config.Crawler.Interval = "0"
	ctx.re = &ruleset.RuleEngine{}
	driver := &clickLinkDriver{}
	ctx.wd = driver

	link := LinkItem{PageURL: "https://example.test/public", Link: "https://example.test/public"}
	err := clickLink(ctx, "test", link)
	if !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("clickLink err = %v, want errRobotsDisallowed", err)
	}
	if driver.clicks != 1 {
		t.Fatalf("click count = %d, want 1", driver.clicks)
	}
}

type clickLinkDriver struct {
	selenium.WebDriver
	calls  int
	clicks int
}

func (d *clickLinkDriver) SessionID() string      { return "fake-session" }
func (d *clickLinkDriver) Title() (string, error) { return "fake title", nil }
func (d *clickLinkDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "document.URL"):
		return "https://example.test/public", nil
	case strings.Contains(script, "document.readyState"):
		return "complete", nil
	default:
		return nil, nil
	}
}
func (d *clickLinkDriver) Log(log.Type) ([]log.Message, error) { return nil, nil }
func (d *clickLinkDriver) CurrentURL() (string, error) {
	d.calls++
	switch d.calls {
	case 1, 2, 3:
		return "https://example.test/public", nil
	default:
		return "https://example.test/private", nil
	}
}
func (d *clickLinkDriver) FindElement(string, string) (vdi.WebElement, error) {
	return &clickableLinkElement{driver: d, href: "https://example.test/public"}, nil
}

type clickableLinkElement struct {
	selenium.WebElement
	driver *clickLinkDriver
	href   string
}

func (e *clickableLinkElement) GetProperty(string) (string, error) { return e.href, nil }
func (e *clickableLinkElement) Click() error {
	e.driver.clicks++
	return nil
}

func TestRightClickCurrentURLErrorRemainsGeneric(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nAllow: /\n")
	ctx.re = &ruleset.RuleEngine{}
	ctx.wd = &currentURLErrorDriver{}
	err := rightClick(ctx, "test", LinkItem{PageURL: "https://example.test/public", Link: "https://example.test/public"})
	if err == nil {
		t.Fatal("expected a browser error")
	}
	if isRobotsPolicyRefusal(err) {
		t.Fatalf("browser failure was misclassified as a robots policy skip: %v", err)
	}
}

type currentURLErrorDriver struct {
	selenium.WebDriver
}

func (d *currentURLErrorDriver) SessionID() string { return "fake-session" }
func (d *currentURLErrorDriver) CurrentURL() (string, error) {
	return "", errors.New("session lost")
}

func TestClickLinkRejectsDeniedLandingBeforeActions(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	ctx.config.Crawler.Interval = "0"
	ctx.re = &ruleset.RuleEngine{}
	defaultConfig := json.RawMessage(defaultActionRulesConfig)
	ctx.source.Config = &defaultConfig
	driver := &clickLinkPreActionDriver{}
	ctx.wd = driver

	link := LinkItem{PageURL: "https://example.test/public", Link: "https://example.test/public"}
	err := clickLink(ctx, "test", link)
	if !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("clickLink err = %v, want errRobotsDisallowed", err)
	}
	if driver.currentCalls != 2 {
		t.Fatalf("CurrentURL calls = %d, want 2 (pre-action acceptance must stop before Action Rules)", driver.currentCalls)
	}
}

type clickLinkPreActionDriver struct {
	selenium.WebDriver
	currentCalls int
	clicks       int
}

func (d *clickLinkPreActionDriver) SessionID() string      { return "fake-session" }
func (d *clickLinkPreActionDriver) Title() (string, error) { return "fake title", nil }
func (d *clickLinkPreActionDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "document.URL"):
		return "https://example.test/public", nil
	case strings.Contains(script, "document.readyState"):
		return "complete", nil
	default:
		return nil, nil
	}
}
func (d *clickLinkPreActionDriver) Log(log.Type) ([]log.Message, error) { return nil, nil }
func (d *clickLinkPreActionDriver) CurrentURL() (string, error) {
	d.currentCalls++
	if d.currentCalls == 1 {
		return "https://example.test/public", nil
	}
	return "https://example.test/private", nil
}
func (d *clickLinkPreActionDriver) FindElement(string, string) (vdi.WebElement, error) {
	return &clickableLinkElement{driver: &clickLinkDriver{}, href: "https://example.test/public"}, nil
}

func TestRightClickRejectsDeniedLandingAfterActions(t *testing.T) {
	ctx := robotsAdmissionContext(t, true, "User-agent: *\nDisallow: /private\n")
	ctx.config.Crawler.Interval = "0"
	ctx.re = &ruleset.RuleEngine{}
	driver := &rightClickPostActionDriver{}
	ctx.wd = driver

	err := rightClick(ctx, "test", LinkItem{PageURL: "https://example.test/public", Link: "https://example.test/public"})
	if !errors.Is(err, errRobotsDisallowed) {
		t.Fatalf("rightClick err = %v, want errRobotsDisallowed", err)
	}
	if driver.currentCalls != 4 {
		t.Fatalf("CurrentURL calls = %d, want 4 (post-action acceptance check)", driver.currentCalls)
	}
}

type rightClickPostActionDriver struct {
	selenium.WebDriver
	currentCalls int
}

func (d *rightClickPostActionDriver) SessionID() string      { return "fake-session" }
func (d *rightClickPostActionDriver) Title() (string, error) { return "fake title", nil }
func (d *rightClickPostActionDriver) CurrentURL() (string, error) {
	d.currentCalls++
	if d.currentCalls >= 3 {
		return "https://example.test/private", nil
	}
	return "https://example.test/public", nil
}
func (d *rightClickPostActionDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	if strings.Contains(script, "document.readyState") {
		return "complete", nil
	}
	return "https://example.test/public", nil
}
func (d *rightClickPostActionDriver) Log(log.Type) ([]log.Message, error) { return nil, nil }
