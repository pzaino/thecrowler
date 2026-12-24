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
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	browser "github.com/pzaino/thecrowler/v2/pkg/browser"
	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

// Crawler-specific browser setup composes the shared lifecycle mechanics with
// URL filtering, XHR collection, and source policy.

func cleanUpBrowser(wd vdi.WebDriver) error {
	if err := browser.Cleanup(wd, browser.CleanupOptions{}); err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug3, "failed to clean up browser: %v", err)
		return err
	}
	return nil
}

func setupBrowser(wd vdi.WebDriver, ctx *ProcessContext) error {
	return setupBrowserForPurpose(wd, ctx, urlPurposePage)
}

// setupBrowserForPurpose performs the same browser preparation for ordinary
// pages and for the robots.txt policy resource. The purpose only suppresses
// the optional same-origin warm-up navigation: a policy resource must never
// request the target before the policy is known, and the warm-up itself must
// be admitted by the acquired policy.
func setupBrowserForPurpose(wd vdi.WebDriver, ctx *ProcessContext, purpose urlLoadPurpose) error {
	if wd == nil {
		return errors.New("WebDriver is nil, cannot setup browser")
	}

	if ctx.VDIReturned {
		return nil
	}

	var err error
	// Change the User Agent (if needed; historical coupling to the cookie
	// policy is preserved, see refreshUserAgentOnSetup). A failure here
	// means the session may hold UA-A script state against a UA-B
	// selection, so setup aborts before any navigation (including the
	// same-origin pre-navigation below) and the caller retries without
	// navigating on a partially configured identity.
	if refreshUserAgentOnSetup(ctx.config.Crawler.ResetCookiesPolicy) {
		if err := changeUserAgent(&(ctx.wd), ctx); err != nil {
			return fmt.Errorf("setting up browser identity: %w", err)
		}
	}

	if ctx.genericBrowserSetupRequired(wd) {
		// Only the generic browser.Setup call is session-scoped. Identity
		// refresh, URL blocking, XHR collection and the guarded warm-up below
		// remain page-specific and must keep running for every page.
		err = browser.Setup(context.Background(), wd, browser.SetupOptions{
			InitialURL:               "about:blank",
			SetGPUPatch:              ctx.config.Crawler.SetVDIGPUPatch,
			ReinforceBrowserSettings: true,
		})
		if err != nil {
			return fmt.Errorf("setting up browser session: %w", err)
		}
		ctx.markGenericBrowserSetupComplete(wd)
	}

	// Block URLs if any (URLs firewall)
	err = blockCDPURLs(wd, ctx)
	if err != nil {
		// This error is not critical; we log it but continue execution.
		cmn.DebugMsg(cmn.DbgLvlError, "blocking URLs: %v", err)
	}

	if ctx.config.Crawler.ForceSFSSameOrigin && purpose != urlPurposeRobotsPolicy {
		// We need to ensure that sec-fetch-site is set to same-origin before we get our URL
		srcConfig := ctx.srcCfg["crawling_config"]
		srcConfigMap, ok := srcConfig.(map[string]interface{})
		if !ok {
			cmn.DebugMsg(cmn.DbgLvlError, "srcConfig is not a map[string]interface{}")
		} else {
			homeURLInf := srcConfigMap["site"]
			homeURL, ok := homeURLInf.(string)
			if !ok {
				cmn.DebugMsg(cmn.DbgLvlError, "homeURLInf is not a string: %v", homeURLInf)
			} else if !ctx.finalURLAllowed(homeURL, homeURL) {
				// The warm-up is an ordinary navigation to the configured
				// site. When final-URL scope enforcement is enabled it must
				// not request an out-of-scope target.
				cmn.DebugMsg(cmn.DbgLvlDebug2,
					"skipping same-origin warm-up for %s: outside source scope", homeURL)
			} else if allowed, reason := ctx.robotsDecision(homeURL); !allowed {
				// The warm-up is an ordinary navigation to the configured
				// site. When robots checking is enabled it must not request a
				// target before the acquired policy permits it.
				cmn.DebugMsg(cmn.DbgLvlDebug2,
					"skipping same-origin warm-up for %s: %s", homeURL, reason)
			} else {
				_ = wd.Get(homeURL)
			}
		}
	}

	// XHR collection is crawler behavior, not browser session setup.
	if ctx.config.Crawler.CollectXHR {
		err = enableCDPNetworkLogging(ctx.wd, getCDPDelay(ctx.config))
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "adding XHR Hook: %v", err)
		}
	}

	return nil
}

// genericBrowserSetupRequired reports whether the generic browser session
// setup must run for this WebDriver. The historical "always" policy (and any
// omitted or unrecognized policy) always requires it. on_session_start requires
// it until a setup has succeeded for the current live session.
func (ctx *ProcessContext) genericBrowserSetupRequired(wd vdi.WebDriver) bool {
	if ctx == nil || wd == nil {
		return true
	}
	if ctx.config.Crawler.EffectiveBrowserSetupPolicy() != cfg.BrowserSetupPolicyOnSessionStart {
		return true
	}
	sessionID := strings.TrimSpace(wd.SessionID())
	if sessionID == "" {
		// Without a session identity there is no safe reuse proof.
		return true
	}
	return strings.TrimSpace(ctx.browserSetupSessionID) != sessionID
}

// markGenericBrowserSetupComplete records the session only after browser.Setup
// has returned successfully. A failed setup must be retried on the next page
// rather than being treated as prepared.
func (ctx *ProcessContext) markGenericBrowserSetupComplete(wd vdi.WebDriver) {
	if ctx == nil || wd == nil {
		return
	}
	ctx.browserSetupSessionID = strings.TrimSpace(wd.SessionID())
}

func waitForDomComplete(wd vdi.WebDriver, timeout time.Duration) error {
	return browser.WaitForDOMReady(context.Background(), wd, timeout, 200*time.Millisecond)
}

func getWithTimeout(ctx context.Context, wd *vdi.WebDriver, url string, timeout time.Duration) error {
	if wd == nil {
		return errors.New("[critical] WebDriver is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := browser.Navigate(ctx, *wd, url, timeout); err != nil {
		// Navigation errors are page failures, not automatically terminal crawl
		// failures. Session-unavailable and uncertain outcomes are classified
		// explicitly by their callers.
		return err
	}
	return nil
}
