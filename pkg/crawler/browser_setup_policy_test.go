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
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func browserSetupPolicyContext(policy string, driver *fakeSetupDriver) *ProcessContext {
	ctx := setupTestContext("chrome")
	ctx.config.Crawler.ResetCookiesPolicy = "never"
	ctx.config.Crawler.BrowserSetupPolicy = policy
	ctx.wd = driver
	return ctx
}

func TestBrowserSetupPolicyAlwaysRunsGenericSetupPerPage(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-always"}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyAlways, driver)
	for i := 0; i < 2; i++ {
		if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
			t.Fatalf("setup call %d: %v", i+1, err)
		}
	}
	if driver.getCalls != 2 {
		t.Fatalf("generic setup navigations = %d, want 2", driver.getCalls)
	}
}

func TestBrowserSetupPolicyOmittedPreservesAlways(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-default"}
	ctx := browserSetupPolicyContext("", driver)
	for i := 0; i < 2; i++ {
		if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
			t.Fatalf("setup call %d: %v", i+1, err)
		}
	}
	if driver.getCalls != 2 {
		t.Fatalf("generic setup navigations = %d, want historical 2", driver.getCalls)
	}
}

func TestBrowserSetupPolicyOnSessionStartRunsOncePerSession(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-reused"}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyOnSessionStart, driver)
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("first setup: %v", err)
	}
	firstCDP := len(driver.cdpMethods)
	if firstCDP == 0 {
		t.Fatal("first setup did not perform page-specific CDP preparation")
	}
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("second setup: %v", err)
	}
	if driver.getCalls != 1 {
		t.Fatalf("generic setup navigations = %d, want 1 for the reused session", driver.getCalls)
	}
	if len(driver.cdpMethods) <= firstCDP {
		t.Fatal("second page did not perform page-specific CDP preparation")
	}
}

func TestBrowserSetupPolicyOnSessionStartResetsForReplacementSession(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-one"}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyOnSessionStart, driver)
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("first setup: %v", err)
	}
	replacement := &fakeSetupDriver{sessionID: "sess-two"}
	ctx.wd = replacement
	if err := setupBrowserForPurpose(replacement, ctx, urlPurposePage); err != nil {
		t.Fatalf("replacement setup: %v", err)
	}
	if driver.getCalls != 1 || replacement.getCalls != 1 {
		t.Fatalf("generic setup navigations = old:%d replacement:%d, want one each",
			driver.getCalls, replacement.getCalls)
	}
	if got := ctx.browserSetupSessionID; got != "sess-two" {
		t.Fatalf("recorded session = %q, want sess-two", got)
	}
}

func TestBrowserSetupPolicyFailedSetupIsRetried(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-failure", getErr: errors.New("blank navigation failed")}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyOnSessionStart, driver)
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("setup failure must preserve the historical log-and-continue path: %v", err)
	}
	if driver.getCalls != 1 {
		t.Fatalf("first attempt navigations = %d, want 1", driver.getCalls)
	}
	if ctx.browserSetupSessionID != "" {
		t.Fatalf("failed setup recorded session %q", ctx.browserSetupSessionID)
	}

	driver.getErr = nil
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("retry setup: %v", err)
	}
	if driver.getCalls != 2 {
		t.Fatalf("retry did not rerun generic setup: navigations=%d", driver.getCalls)
	}
	if ctx.browserSetupSessionID != "sess-failure" {
		t.Fatalf("successful retry recorded session %q", ctx.browserSetupSessionID)
	}
}

func TestBrowserSetupPolicyPartialSetupFailureIsRetried(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-partial", scriptErr: errors.New("reinforcement failed")}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyOnSessionStart, driver)
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("partial setup failure must preserve the historical log-and-continue path: %v", err)
	}
	if ctx.browserSetupSessionID != "" {
		t.Fatalf("partial failed setup recorded session %q", ctx.browserSetupSessionID)
	}
	driver.scriptErr = nil
	if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
		t.Fatalf("retry setup: %v", err)
	}
	if driver.getCalls != 2 {
		t.Fatalf("retry did not rerun generic setup after partial failure: navigations=%d", driver.getCalls)
	}
}

func TestBrowserSetupPolicyEmptySessionIDIsNotReused(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: ""}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyOnSessionStart, driver)
	for i := 0; i < 2; i++ {
		if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
			t.Fatalf("setup call %d: %v", i+1, err)
		}
	}
	if driver.getCalls != 2 {
		t.Fatalf("generic setup navigations = %d, want 2 without a session identity", driver.getCalls)
	}
}

func TestOnSessionStartKeepsUserAgentRefreshPerPage(t *testing.T) {
	driver := &fakeSetupDriver{sessionID: "sess-identity"}
	ctx := browserSetupPolicyContext(cfg.BrowserSetupPolicyOnSessionStart, driver)
	// The historical setup path refreshes the User-Agent when the cookie
	// policy is "always". That refresh is independent of the generic-session
	// setup policy and must keep running per page.
	ctx.config.Crawler.ResetCookiesPolicy = "always"
	for i := 0; i < 2; i++ {
		if err := setupBrowserForPurpose(driver, ctx, urlPurposePage); err != nil {
			t.Fatalf("setup call %d: %v", i+1, err)
		}
	}
	if driver.getCalls != 1 {
		t.Fatalf("generic setup navigations = %d, want 1", driver.getCalls)
	}
	addScriptCalls := 0
	for _, method := range driver.cdpMethods {
		if method == "Page.addScriptToEvaluateOnNewDocument" {
			addScriptCalls++
		}
	}
	if addScriptCalls != 2 {
		t.Fatalf("identity script refreshes = %d, want one per page (2)", addScriptCalls)
	}
}
