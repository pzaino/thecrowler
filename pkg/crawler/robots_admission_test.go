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
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/pkg/config"
	cdb "github.com/pzaino/thecrowler/pkg/database"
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
