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

package vdi

import (
	"fmt"
	"strings"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

// InsecureCertificatePolicyProvider is the optional narrow interface a
// ProcessContext implements when it resolves the per-source
// crawling_config.accept_insecure_certs policy. Contexts that do not implement
// it keep the secure default (false).
type InsecureCertificatePolicyProvider interface {
	AcceptInsecureCerts() bool
}

// SessionCertificatePolicyTracker records the effective acceptInsecureCerts
// policy of the WebDriver session created for a context. It lets the launcher
// prove that a session created for a permissive source is never silently
// reused for a source requiring certificate enforcement.
type SessionCertificatePolicyTracker interface {
	SessionCertificatePolicy(sessionID string) (acceptInsecure bool, known bool)
	RecordSessionCertificatePolicy(sessionID string, acceptInsecure bool)
}

func acceptInsecureCertsForContext(ctx ProcessContextInterface) bool {
	if provider, ok := ctx.(InsecureCertificatePolicyProvider); ok {
		return provider.AcceptInsecureCerts()
	}
	return false
}

func browserSupportsAcceptInsecureCerts(browser string) bool {
	switch strings.ToLower(strings.TrimSpace(browser)) {
	case BrowserChrome, BrowserChromium, BrowserFirefox:
		return true
	default:
		return false
	}
}

// enforceSessionCertificatePolicyIsolation terminates an existing tracked
// session whose acceptInsecureCerts policy differs from the requested policy.
// The caller then creates a fresh session with the correct capability; an
// unverified termination fails closed and quarantines the session.
func enforceSessionCertificatePolicyIsolation(
	ctx ProcessContextInterface,
	requested bool,
	vdiName string,
) error {
	if ctx == nil {
		return nil
	}
	wdPtr := ctx.GetWebDriver()
	if wdPtr == nil || *wdPtr == nil {
		return nil
	}
	existing := *wdPtr
	sessionID := strings.TrimSpace(existing.SessionID())
	if sessionID == "" {
		return nil
	}
	tracker, ok := ctx.(SessionCertificatePolicyTracker)
	if !ok {
		return nil
	}
	knownPolicy, known := tracker.SessionCertificatePolicy(sessionID)
	if !known || knownPolicy == requested {
		return nil
	}
	cmn.DebugMsg(cmn.DbgLvlWarn,
		"terminating browser session %s on VDI %q: acceptInsecureCerts policy changed from %t to %t",
		sessionID, vdiName, knownPolicy, requested)
	verified := TerminateWebDriverSession(existing, time.Sleep)
	if !verified {
		reason := "session certificate policy change could not terminate old session"
		if quarantiner, ok := ctx.(interface{ QuarantineUnsettledSession(string) }); ok {
			quarantiner.QuarantineUnsettledSession(reason)
		} else if quarantiner, ok := ctx.(interface{ QuarantineSession(string) }); ok {
			quarantiner.QuarantineSession(reason)
		}
		return fmt.Errorf(
			"cannot safely reuse browser session on VDI %q with changed acceptInsecureCerts policy",
			vdiName)
	}
	*wdPtr = nil
	return nil
}

// sessionCreationPolicyError turns a capability rejection into an immediate
// clear diagnostic instead of consuming the full VDI reconnect retry budget.
// The W3C session response is the authoritative capability negotiation: the
// go-auxiliaries/selenium Capabilities() helper is not usable against modern
// W3C Selenium servers, so an unsupported browser is rejected before launch
// and a driver rejection is surfaced here instead of being retried.
func sessionCreationPolicyError(err error, requested bool, vdiName string) error {
	if !requested || err == nil {
		return nil
	}
	message := strings.ToLower(strings.TrimSpace(err.Error()))
	if strings.Contains(message, "acceptinsecurecerts") ||
		strings.Contains(message, "accept insecure certs") {
		return fmt.Errorf(
			"browser/driver rejected acceptInsecureCerts for VDI %q: %w",
			vdiName, err)
	}
	if strings.Contains(message, "invalid argument") ||
		strings.Contains(message, "not supported") ||
		strings.Contains(message, "unsupported") {
		return fmt.Errorf(
			"browser/driver rejected session capabilities while acceptInsecureCerts=true was requested for VDI %q: %w",
			vdiName, err)
	}
	return nil
}
