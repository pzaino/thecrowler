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

// Package crawler implements the crawling logic of the application.
// It's responsible for crawling a website and extracting information from it.
package crawler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-auxiliaries/selenium/log"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	httpi "github.com/pzaino/thecrowler/v2/pkg/httpinfo"
	neti "github.com/pzaino/thecrowler/v2/pkg/netinfo"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

// ProcessContext is a struct that holds the context of the crawling process
// It's used to pass data between functions and goroutines and holds the
// DB index of the source page after it's indexed.
type ProcessContext struct {
	pStatus                int                       // Process status indicator (0=running, 1=stopped, 2=paused)
	SelID                  int                       // The Selenium ID
	SelInstance            vdi.SeleniumInstance      // The Selenium instance
	WG                     *sync.WaitGroup           // The Caller's WaitGroup
	fpIdx                  uint64                    // The index of the source page after it's indexed
	config                 cfg.Config                // The configuration object (from the config package)
	db                     *cdb.Handler              // The database handler
	wd                     vdi.WebDriver             // The Selenium WebDriver
	linksMutex             sync.Mutex                // Mutex to protect the newLinks and deferredLinks slices
	newLinks               []LinkItem                // The new links found during the crawling process (next-depth frontier)
	deferredLinks          []LinkItem                // Same-depth candidates deferred for a retry due to in-flight claims or page-budget admission
	source                 *cdb.Source               // The source to crawl
	srcCfg                 map[string]interface{}    // Will store the source Config in an Unmarshaled format
	enforceFinalURLScope   bool                      // Source opted into final-document scope acceptance
	acceptInsecureCerts    bool                      // Source opted into the browser acceptInsecureCerts capability
	compiledUURLs          map[string]*regexp.Regexp // Compiled regex patterns for unwanted URLs
	wg                     sync.WaitGroup            // WaitGroup to wait for all page workers to finish
	wgNetInfo              sync.WaitGroup            // WaitGroup to wait for network info to finish
	sel                    *vdi.Pool                 // The Selenium instances channel (sel *chan vdi.SeleniumInstance)
	ni                     *neti.NetInfo             // The network information of the web page
	hi                     *httpi.HTTPDetails        // The HTTP header information of the web page
	re                     *rules.RuleEngine         // The rule engine
	getURLMutex            sync.Mutex                // Mutex to protect the getURLContent function
	accessVDIMutex         sync.Mutex                // Mutex to protect access to the VDI instance
	closeSession           sync.Mutex                // Mutex to protect the closeSession function
	crawlCtx               context.Context           // Fenced crawl cancellation context
	crawlCancel            context.CancelFunc        // Cancels crawlCtx on shutdown or fence loss
	crawlAbortOnce         sync.Once                 // Ensures the abort reason is recorded once
	crawlAbortReason       atomic.Value              // Stable reason for crawl cancellation
	sourceCrawl            SourceCrawlCoordinator    // Optional fenced attempt handoff
	quarantineOnce         sync.Once                 // Ensures a session is quarantined once
	sessionQuarantined     atomic.Bool               // Session must not be released by the finalizer
	sessionUnsettledRemote atomic.Bool               // A remote browser command may still be active
	quarantineReason       atomic.Value              // Stable diagnostic reason for quarantine
	unsettledDoneMu        sync.Mutex                // Guards unsettledDone
	unsettledDone          <-chan struct{}           // Closes when outstanding wd.Get completes
	vdiTerminationVerified atomic.Bool               // VDI session termination was proven
	vdiLease               *vdi.Lease                // Exact pool ownership token for this crawl
	completion             chan<- CrawlCompletion    // One-shot terminal/disposition signal
	completionOnce         sync.Once                 // Guards completion delivery
	sessionFinalized       bool                      // closeSession completed exactly once
	visitedLinksMutex      sync.RWMutex              // Guards visitedLinks and pendingVisitedLinks
	visitedLinks           map[string]bool           // Map to keep track of visited links
	pendingVisitedLinks    map[string]struct{}       // In-flight normalized URL admissions
	pageBudget             pageBudgetState           // Attempt-local successful-page budget reservations
	pageAttempts           atomic.Int64              // Internal count of jobs admitted past local policy/duplicate checks
	admissionFiltered      atomic.Int64              // Internal count of locally policy-rejected candidates (not status counters)
	admissionDuplicates    atomic.Int64              // Internal count of already-visited/database duplicate candidates (not status counters)
	crawlOutcomeMu         sync.Mutex                // Guards crawlOutcome
	crawlOutcome           crawlLoopOutcome          // Final stop-reason/omission outcome for completion diagnostics
	maxLinksLogOnce        sync.Once                 // Emits at most one capped-crawl completion diagnostic log
	userURLPatterns        []string                  // User-defined URL patterns
	userURLBlockPatterns   []string                  // User-defined URL block patterns
	Status                 *Status                   // Status of the crawling process
	CollectedCookies       map[string]interface{}    // Collected cookies
	VDIReturned            bool                      // Flag to indicate if the VDI instance was returned
	SelClosed              bool                      // Flag to indicate if the Selenium instance was closed
	VDIOperationMutex      sync.Mutex                // Mutex to protect the VDI operations
	RefreshCrawlingTimer   func()                    // Function to refresh the crawling timer
	ruleCallState          *ruleCallRuntimeState     // Runtime guardrails for plugin/agent rule calls
	crowlerMeta            CrowlerMeta               // Shared metadata document for the current source/link
	performanceLogs        performanceLogStore       // Temporary Perf Log storage per page
	currentDocument        *DocumentOutcome          // Main-document outcome for the current navigation
	currentDocumentMu      sync.Mutex                // Guards currentDocument

	userPatternsMu          sync.RWMutex     // Guards compiled user URL pattern cache
	compiledUserURLPatterns []userURLPattern // Validated compiled user URL patterns
	userURLPatternsReady    bool             // Cache has been compiled for current patterns
	userURLPatternsInvalid  bool             // A configured pattern failed validation (fail closed)

	sessionCertificateMu             sync.Mutex // Guards the tracked session certificate policy
	sessionCertificateID             string     // WebDriver session ID for the tracked policy
	sessionCertificateAcceptInsecure bool       // Effective acceptInsecureCerts policy for that session

	// suppressNavigationFailureEvents prevents best-effort robots.txt policy
	// navigations from emitting page-navigation failure events.
	suppressNavigationFailureEvents atomic.Int32

	// browserSetupSessionID records the WebDriver session whose generic
	// browser setup completed successfully. It is only used when the effective
	// browser_setup_policy is on_session_start.
	browserSetupSessionID string

	// Effective downstream proxy resolved once at the source boundary. The
	// resolver stores the exact value that the browser launcher must use so a
	// validated sticky listener cannot drift from the actual launch proxy.
	effectiveProxy       string
	effectiveProxySet    bool
	effectiveProxySource string

	// Deterministic test seams for the sticky-session boundary. Production
	// values are nil and fall back to the real rotator, os.Getenv and
	// crypto/rand.
	stickyRotator     stickySessionRotator
	stickyCDPRotator  stickyCDPSessionRotator
	stickyGetenv      func(string) string
	stickyKeyGenerate func() (string, error)

	// effectiveVDI is the single per-crawl VDI/profile/proxy decision. It is
	// computed once in CrawlWebsite and consumed by the source-start boundary.
	effectiveVDI *cfg.EffectiveVDISelection

	// robotsPolicies is the source-local Robots Exclusion Protocol table,
	// keyed by normalized HTTP(S) origin. Policies are immutable once
	// published, so workers only need the read lock. robotsFetched is the
	// scratch result of the current policy navigation; robotsFetch is a test
	// seam and is nil in production.
	robotsMu       sync.RWMutex
	robotsPolicies map[string]*robotsPolicy
	robotsFetched  robotsFetchOutcome
	robotsFetch    func(*ProcessContext, string, string) (robotsFetchOutcome, error)
}

const performanceLogSeenLimit = 16384

type performanceLogStore struct {
	mu        sync.Mutex
	entries   []log.Message
	seen      map[string]struct{}
	seenOrder []string
}

// performanceLogKey stores a compact digest instead of the complete event
// message. The full JSON can be large; retaining it for every event would make
// deduplication memory grow with the entire source crawl.
func performanceLogKey(entry log.Message) string {
	sum := sha256.Sum256([]byte(entry.Timestamp.UTC().Format(time.RFC3339Nano) + "|" + string(entry.Level) + "|" + entry.Message))
	return hex.EncodeToString(sum[:])
}

func (s *performanceLogStore) appendUnique(entries []log.Message) {
	if s.seen == nil {
		s.seen = make(map[string]struct{}, len(entries))
	}
	for _, entry := range entries {
		key := performanceLogKey(entry)
		if _, exists := s.seen[key]; exists {
			continue
		}
		for len(s.seen) >= performanceLogSeenLimit && len(s.seenOrder) > 0 {
			oldest := s.seenOrder[0]
			s.seenOrder = s.seenOrder[1:]
			delete(s.seen, oldest)
		}
		s.seen[key] = struct{}{}
		s.seenOrder = append(s.seenOrder, key)
		s.entries = append(s.entries, entry)
	}
}

func ingestPerformanceLogs(ctx *ProcessContext) (retErr error) {
	if ctx == nil || ctx.wd == nil {
		return errors.New("WebDriver is nil")
	}
	if err := ctx.requireSessionCommand(); err != nil {
		return err
	}
	if abortErr := ctx.GetVDIAbortError(); abortErr != nil {
		return abortErr
	}
	// Performance logging is optional telemetry. A driver that cannot answer
	// the log command must not crash or abort page collection; the caller sees
	// an explicit ingestion error and treats the evidence as unavailable.
	defer func() {
		if recovered := recover(); recovered != nil {
			retErr = fmt.Errorf("retrieving performance logs: driver panic: %v", recovered)
		}
	}()

	logs, err := ctx.wd.Log(log.Performance)
	if err != nil {
		return fmt.Errorf("retrieving performance logs: %w", err)
	}

	if len(logs) == 0 {
		return nil
	}

	ctx.performanceLogs.mu.Lock()
	ctx.performanceLogs.appendUnique(logs)
	ctx.performanceLogs.mu.Unlock()

	for _, entry := range logs {
		logNavigationFailureEntry(entry)
	}

	return nil
}

func logNavigationFailureEntry(entry log.Message) {
	var event struct {
		Message struct {
			Method string `json:"method"`
			Params struct {
				RequestID     string `json:"requestId"`
				Type          string `json:"type"`
				ErrorText     string `json:"errorText"`
				BlockedReason string `json:"blockedReason"`
				Canceled      bool   `json:"canceled"`
			} `json:"params"`
		} `json:"message"`
	}

	if err := json.Unmarshal([]byte(entry.Message), &event); err != nil {
		return
	}

	if event.Message.Method != "Network.loadingFailed" {
		return
	}

	// Avoid filling the logs with normal canceled resources.
	// We're interested primarily in navigation/document failures.
	if !strings.EqualFold(event.Message.Params.Type, "Document") {
		return
	}

	cmn.DebugMsg(
		cmn.DbgLvlError,
		"[NAV-FAIL] requestID=%s type=%s error=%s blockedReason=%s canceled=%v",
		event.Message.Params.RequestID,
		event.Message.Params.Type,
		event.Message.Params.ErrorText,
		event.Message.Params.BlockedReason,
		event.Message.Params.Canceled,
	)
}

func (ctx *ProcessContext) clearPerformanceLogs() {
	ctx.performanceLogs.mu.Lock()
	defer ctx.performanceLogs.mu.Unlock()
	ctx.performanceLogs.entries = nil
	// Keep the seen set: a browser driver that returns cumulative logs must not
	// re-associate a previous page's events with the next navigation.
}

func (ctx *ProcessContext) performanceLogSnapshot() ([]log.Message, bool) {
	if err := ingestPerformanceLogs(ctx); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "retrieving performance logs: %v", err)
		// Cached entries are not proof of fresh evidence, but they remain useful
		// for diagnostics only when ingestion itself succeeded previously.
	}

	ctx.performanceLogs.mu.Lock()
	defer ctx.performanceLogs.mu.Unlock()
	if len(ctx.performanceLogs.entries) == 0 {
		return nil, false
	}
	entries := make([]log.Message, len(ctx.performanceLogs.entries))
	copy(entries, ctx.performanceLogs.entries)
	return entries, true
}

// GetContextID returns a unique context ID for the ProcessContext
func (ctx *ProcessContext) GetContextID() string {
	return fmt.Sprintf("%d-%d", ctx.SelID, ctx.source.ID)
}

// GetWebDriver returns the WebDriver object from the ProcessContext
func (ctx *ProcessContext) GetWebDriver() *vdi.WebDriver {
	return &ctx.wd
}

// GetConfig returns the Config object from the ProcessContext
func (ctx *ProcessContext) GetConfig() *cfg.Config {
	return &ctx.config
}

// effectiveBrowserType returns the browser type selected for this crawl. It
// prefers the effective per-crawl VDI copy set by the source-start boundary and
// falls back to the merged configuration for paths that run before it.
func (ctx *ProcessContext) effectiveBrowserType() string {
	if ctx == nil {
		return ""
	}
	if browser := strings.TrimSpace(ctx.SelInstance.Config.Type); browser != "" {
		return browser
	}
	if ctx.SelID >= 0 && ctx.SelID < len(ctx.config.Selenium) {
		return strings.TrimSpace(ctx.config.Selenium[ctx.SelID].Type)
	}
	return ""
}

// GetSource returns the Source in the format of *cdb.Source from the ProcessContext
func (ctx *ProcessContext) GetSource() *cdb.Source {
	return ctx.source
}

// GetVDIClosedFlag returns the VDI closed flag from the ProcessContext
func (ctx *ProcessContext) GetVDIClosedFlag() *bool {
	return &ctx.SelClosed
}

// SetVDIClosedFlag sets the VDI closed flag in the ProcessContext
func (ctx *ProcessContext) SetVDIClosedFlag(flag bool) {
	ctx.SelClosed = flag
}

// GetVDIOperationMutex returns the VDI operation mutex from the ProcessContext
func (ctx *ProcessContext) GetVDIOperationMutex() *sync.Mutex {
	return &ctx.VDIOperationMutex
}

// GetVDIReturnedFlag returns the VDI returned flag from the ProcessContext
func (ctx *ProcessContext) GetVDIReturnedFlag() *bool {
	return &ctx.VDIReturned
}

// SetVDIReturnedFlag sets the VDI returned flag in the ProcessContext
func (ctx *ProcessContext) SetVDIReturnedFlag(flag bool) {
	ctx.VDIReturned = flag
}

// GetVDIInstance returns the VDI instance from the ProcessContext
func (ctx *ProcessContext) GetVDIInstance() *vdi.SeleniumInstance {
	return &ctx.SelInstance
}

func (ctx *ProcessContext) GetVDIAbortError() error {
	if ctx == nil {
		return nil
	}
	if ctx.sessionHasUnsettledRemoteOperation() {
		return errSessionQuarantined
	}
	if ctx.sessionIsQuarantined() {
		return errSessionQuarantined
	}
	if ctx.crawlAborted() {
		reason := ctx.crawlAbortReasonString()
		if reason == "" {
			reason = "cancelled"
		}
		return fmt.Errorf("crawl aborted (%s): %w", reason, ctx.crawlContext().Err())
	}
	return nil
}

// SessionQuarantined exposes the narrow quarantine state to pkg/vdi cleanup.
func (ctx *ProcessContext) SessionQuarantined() bool {
	return ctx.sessionIsQuarantined()
}

// SessionHasUnsettledRemoteOperation exposes unsettled state to pkg/vdi.
func (ctx *ProcessContext) SessionHasUnsettledRemoteOperation() bool {
	return ctx.sessionHasUnsettledRemoteOperation()
}

// SourceCrawlAttemptID returns the fenced attempt ID when available.
func (ctx *ProcessContext) SourceCrawlAttemptID() string {
	if ctx == nil || ctx.sourceCrawl == nil {
		return ""
	}
	return ctx.sourceCrawl.AttemptID()
}

// ResetVDITerminationVerification clears a proof that belonged to a replaced
// session so the finalizer must verify the replacement session separately.
func (ctx *ProcessContext) ResetVDITerminationVerification() {
	if ctx != nil {
		ctx.vdiTerminationVerified.Store(false)
	}
}

// LoadSourceConfiguration extracts and prepares the source configuration
// from the database Source entry and populates the ProcessContext fields.
func (ctx *ProcessContext) LoadSourceConfiguration() error {
	if ctx.source == nil || ctx.source.Config == nil {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ProcessContext] No source configuration found.")
		return nil
	}

	sourceConfig := make(map[string]interface{})
	err := json.Unmarshal(*ctx.source.Config, &sourceConfig)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-ProcessContext] Unmarshalling source configuration: %v", err)
		return err
	}

	ctx.srcCfg = sourceConfig
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-ProcessContext] Source configuration extracted: %v", ctx.srcCfg)

	// Extract crawling_config section if present
	crawlingConfig, _ := ctx.srcCfg["crawling_config"].(map[string]interface{})

	// Source-scoped certificate acceptance is decoded strictly at ingestion;
	// a non-boolean value here leaves the secure default rather than enabling
	// the capability by accident.
	ctx.acceptInsecureCerts = false
	if value, ok := crawlingConfig["accept_insecure_certs"].(bool); ok {
		ctx.acceptInsecureCerts = value
	}

	// The final-URL scope opt-in is source-only. The typed decoder enforces
	// the strict boolean contract before this loader runs; a non-boolean value
	// here is left disabled rather than enabling a policy by accident.
	ctx.enforceFinalURLScope = false
	if value, ok := crawlingConfig["enforce_final_url_scope"].(bool); ok {
		ctx.enforceFinalURLScope = value
	}

	// Process unwanted_urls patterns
	if unwantedURLs, ok := crawlingConfig["unwanted_urls"]; ok {
		if unwantedURLsSlice, ok := unwantedURLs.([]any); ok {
			ctx.compiledUURLs = make(map[string]*regexp.Regexp)
			for _, pattern := range unwantedURLsSlice {
				if strPattern, ok := pattern.(string); ok {
					re, err := regexp.Compile(strPattern)
					if err != nil {
						cmn.DebugMsg(cmn.DbgLvlError, "Compiling unwanted URL pattern '%s': %v", strPattern, err)
						continue
					}
					ctx.compiledUURLs[strPattern] = re
				}
			}
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-ProcessContext] Compiled unwanted URL patterns: %d", len(ctx.compiledUURLs))
		}
	}

	// Extract URL patterns and block patterns from execution_plan
	userURLPatterns := []string{}
	userURLBlockPatterns := []string{}

	if executionPlanRaw, ok := sourceConfig["execution_plan"]; ok {
		if executionPlan, ok := executionPlanRaw.([]interface{}); ok {
			for _, planRaw := range executionPlan {
				if plan, ok := planRaw.(map[string]interface{}); ok {
					if conditionsRaw, ok := plan["conditions"]; ok {
						if conditions, ok := conditionsRaw.(map[string]interface{}); ok {
							if urlPatternsRaw, ok := conditions["url_patterns"]; ok {
								if urlPatterns, ok := urlPatternsRaw.([]interface{}); ok {
									for _, pattern := range urlPatterns {
										if strPattern, ok := pattern.(string); ok {
											userURLPatterns = append(userURLPatterns, strPattern)
										}
									}
								}
							}
							if urlBlockPatternsRaw, ok := conditions["url_block_patterns"]; ok {
								if urlBlockPatterns, ok := urlBlockPatternsRaw.([]interface{}); ok {
									for _, pattern := range urlBlockPatterns {
										if strPattern, ok := pattern.(string); ok {
											userURLBlockPatterns = append(userURLBlockPatterns, strPattern)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	ctx.setUserURLPatterns(userURLPatterns)
	ctx.userURLBlockPatterns = userURLBlockPatterns

	if err := ctx.loadRuleParameters(); err != nil {
		return err
	}

	cmn.DebugMsg(cmn.DbgLvlDebug3,
		"[DEBUG-ProcessContext] Loaded %d include and %d exclude URL patterns",
		len(ctx.userURLPatterns), len(ctx.userURLBlockPatterns))

	return nil
}
