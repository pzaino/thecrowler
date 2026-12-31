// Copyright 2026 Paolo Fabio Zaino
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
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

// pageBudgetDecision is the result of atomically attempting to reserve one
// successful-page slot for a page-producing job.
type pageBudgetDecision int

const (
	pageBudgetUnlimited pageBudgetDecision = iota
	pageBudgetReserved
	pageBudgetExhausted
	pageBudgetTemporarilyReserved
)

// pageBudgetState is attempt-local state. It is intentionally never shared
// between ProcessContext instances or crawl attempts.
type pageBudgetState struct {
	mu       sync.Mutex
	reserved int
	notify   chan struct{}
}

// pageReservation represents one attempt-owned slot in the successful-page
// budget. Exactly one of commit or release resolves it. The atomic flag makes
// accidental double resolution safe and observable.
type pageReservation struct {
	ctx      *ProcessContext
	resolved atomic.Bool
}

const (
	crawlStopReasonFrontierExhausted = "frontier_exhausted"
	crawlStopReasonMaxLinksReached   = "max_links_reached"
	crawlStopReasonMaxLinksTruncated = "max_links_truncated"
	crawlStopReasonMaxDepthReached   = "max_depth_reached"
	crawlStopReasonPolicyExhausted   = "policy_exhausted"
	crawlStopReasonCancelled         = "cancelled"
	crawlStopReasonTerminalFailure   = "terminal_failure"

	crawlEligibilityBasisLocalAdmission = "local_admission_only"
)

type crawlLoopOutcome struct {
	recorded    bool
	stopReason  string
	truncated   bool
	omitted     int
	eligibility string
}

type maxLinksCompletionDiagnostics struct {
	Event                               string `json:"event"`
	SourceID                            uint64 `json:"source_id"`
	AttemptID                           string `json:"attempt_id"`
	MaxLinks                            int64  `json:"max_links"`
	SuccessfulPages                     int64  `json:"successful_pages"`
	MaxLinksReached                     bool   `json:"max_links_reached"`
	TruncatedByMaxLinks                 bool   `json:"truncated_by_max_links"`
	EligibleUnattemptedDestinations     int    `json:"eligible_unattempted_destinations"`
	CrawlDepth                          int32  `json:"crawl_depth"`
	StopReason                          string `json:"stop_reason"`
	EligibilityBasis                    string `json:"eligibility_basis"`
	PreventDuplicateURLs                bool   `json:"prevent_duplicate_urls"`
	DatabaseDuplicateEligibilityChecked bool   `json:"database_duplicate_eligibility_checked"`
}

func (ctx *ProcessContext) configuredMaxLinks() int64 {
	if ctx == nil {
		return 0
	}
	limit := int64(ctx.config.Crawler.MaxLinks)
	if limit <= 0 {
		return 0
	}
	return limit
}

func (ctx *ProcessContext) maxLinksReached() bool {
	limit := ctx.configuredMaxLinks()
	if limit <= 0 || ctx == nil || ctx.Status == nil {
		return false
	}
	return int64(ctx.Status.TotalPages.Load()) >= limit
}

func (ctx *ProcessContext) notifyPageBudgetLocked() {
	if ctx == nil {
		return
	}
	if ctx.pageBudget.notify != nil {
		close(ctx.pageBudget.notify)
		ctx.pageBudget.notify = nil
	}
}

// tryReservePageSlot atomically checks successful_pages + reserved_slots against
// max_links. When the limit is temporarily filled only by in-flight
// reservations, it returns the state notification channel so the caller can
// wait without holding any crawler mutex. When the limit is genuinely reached
// it returns pageBudgetExhausted.
func (ctx *ProcessContext) tryReservePageSlot() (*pageReservation, pageBudgetDecision, <-chan struct{}) {
	if ctx == nil || ctx.Status == nil {
		return nil, pageBudgetUnlimited, nil
	}
	limit := ctx.configuredMaxLinks()
	if limit <= 0 {
		return nil, pageBudgetUnlimited, nil
	}
	ctx.pageBudget.mu.Lock()
	defer ctx.pageBudget.mu.Unlock()

	successful := int64(ctx.Status.TotalPages.Load())
	if successful >= limit {
		return nil, pageBudgetExhausted, nil
	}
	if successful+int64(ctx.pageBudget.reserved) >= limit {
		if ctx.pageBudget.notify == nil {
			ctx.pageBudget.notify = make(chan struct{})
		}
		return nil, pageBudgetTemporarilyReserved, ctx.pageBudget.notify
	}
	ctx.pageBudget.reserved++
	return &pageReservation{ctx: ctx}, pageBudgetReserved, nil
}

// waitForPageSlot waits cancellation-aware for either a reservation or a
// definitive outcome. It never holds visited/link/budget locks while waiting
// or doing browser, database or network work.
func (ctx *ProcessContext) waitForPageSlot() (*pageReservation, pageBudgetDecision, error) {
	for {
		if ctx == nil {
			return nil, pageBudgetUnlimited, nil
		}
		if stopErr := ctx.workerStopError(); stopErr != nil {
			return nil, 0, stopErr
		}
		reservation, decision, waitCh := ctx.tryReservePageSlot()
		if decision != pageBudgetTemporarilyReserved {
			return reservation, decision, nil
		}
		ctxDone := ctx.crawlContext().Done()
		select {
		case <-waitCh:
		case <-ctxDone:
			if stopErr := ctx.workerStopError(); stopErr != nil {
				return nil, 0, stopErr
			}
			if err := ctx.crawlContext().Err(); err != nil {
				return nil, 0, fmt.Errorf("%w: %w", errCrawlAborted, err)
			}
			return nil, 0, errCrawlAborted
		}
	}
}

func (r *pageReservation) commit() bool {
	if r == nil || r.ctx == nil || r.ctx.Status == nil {
		return false
	}
	if !r.resolved.CompareAndSwap(false, true) {
		return false
	}
	ctx := r.ctx
	ctx.pageBudget.mu.Lock()
	if ctx.pageBudget.reserved > 0 {
		ctx.pageBudget.reserved--
	}
	ctx.Status.TotalPages.Add(1)
	ctx.notifyPageBudgetLocked()
	ctx.pageBudget.mu.Unlock()
	return true
}

func (r *pageReservation) release() bool {
	if r == nil || r.ctx == nil {
		return false
	}
	if !r.resolved.CompareAndSwap(false, true) {
		return false
	}
	ctx := r.ctx
	ctx.pageBudget.mu.Lock()
	if ctx.pageBudget.reserved > 0 {
		ctx.pageBudget.reserved--
	}
	ctx.notifyPageBudgetLocked()
	ctx.pageBudget.mu.Unlock()
	return true
}

func (ctx *ProcessContext) commitPageSlot(reservation *pageReservation) {
	if ctx == nil || ctx.Status == nil {
		return
	}
	if reservation != nil {
		reservation.commit()
		return
	}
	// Unlimited max_links path: no page-budget lock contention is introduced.
	ctx.Status.TotalPages.Add(1)
}

func (ctx *ProcessContext) releasePageSlot(reservation *pageReservation) {
	if reservation != nil {
		reservation.release()
	}
}

func (ctx *ProcessContext) pageReservationCount() int {
	if ctx == nil {
		return 0
	}
	ctx.pageBudget.mu.Lock()
	defer ctx.pageBudget.mu.Unlock()
	return ctx.pageBudget.reserved
}

func (ctx *ProcessContext) recordPageAttempt() {
	if ctx != nil {
		ctx.pageAttempts.Add(1)
	}
}

// deferFrontierLink returns a candidate to the same-depth frontier. It is used
// only for locally admissible candidates that are temporarily blocked by an
// in-flight claim or by page-budget admission; the candidate's raw LinkItem
// fields are preserved exactly.
func (ctx *ProcessContext) deferFrontierLink(item LinkItem) {
	if ctx == nil {
		return
	}
	ctx.linksMutex.Lock()
	ctx.deferredLinks = append(ctx.deferredLinks, item)
	ctx.linksMutex.Unlock()
}

func (ctx *ProcessContext) takeDeferredLinks() []LinkItem {
	if ctx == nil {
		return nil
	}
	ctx.linksMutex.Lock()
	links := ctx.deferredLinks
	ctx.deferredLinks = nil
	ctx.linksMutex.Unlock()
	return links
}

func (ctx *ProcessContext) takeNewLinks() []LinkItem {
	if ctx == nil {
		return nil
	}
	ctx.linksMutex.Lock()
	links := ctx.newLinks
	ctx.newLinks = nil
	ctx.linksMutex.Unlock()
	return links
}

func (ctx *ProcessContext) recordCrawlLoopOutcome(stopReason string, omitted int, truncated bool) {
	if ctx == nil {
		return
	}
	if truncated {
		omitted = max(omitted, 0)
	}
	ctx.crawlOutcomeMu.Lock()
	ctx.crawlOutcome = crawlLoopOutcome{
		recorded:    true,
		stopReason:  stopReason,
		truncated:   truncated,
		omitted:     omitted,
		eligibility: crawlEligibilityBasisLocalAdmission,
	}
	ctx.crawlOutcomeMu.Unlock()
}

func (ctx *ProcessContext) copyCrawlLoopOutcome() crawlLoopOutcome {
	if ctx == nil {
		return crawlLoopOutcome{}
	}
	ctx.crawlOutcomeMu.Lock()
	defer ctx.crawlOutcomeMu.Unlock()
	return ctx.crawlOutcome
}

// countLocallyEligibleUnattemptedDestinations reports distinct normalized
// destinations in the supplied unattempted frontier that pass local admission
// checks (restriction, unwanted URLs, source URL exclusion, user URL patterns,
// robots policy when enabled) and are not already visited or pending. It does
// not increment status counters and deliberately performs no database or
// network requests solely for reporting.
func (ctx *ProcessContext) countLocallyEligibleUnattemptedDestinations(links []LinkItem) int {
	if ctx == nil || len(links) == 0 {
		return 0
	}
	wid := "max_links_report"
	if ctx.source != nil {
		wid = ctx.GetContextID() + "_max_links"
	}
	seen := make(map[string]struct{}, len(links))
	omitted := 0
	for _, item := range links {
		destination := strings.TrimSpace(crawlDestination(ctx, item))
		if destination == "" {
			continue
		}
		key := normalizeVisitedLink(destination)
		if key == "" {
			continue
		}
		if _, duplicate := seen[key]; duplicate {
			continue
		}
		policyApprovedExternal := classifySourceProtocol(item.PageURL) == SourceProtocolEmail
		if skipURLWithExternalApproval(ctx, wid, destination, policyApprovedExternal) {
			continue
		}
		if ctx.isVisitedOrPendingLink(destination) {
			continue
		}
		seen[key] = struct{}{}
		omitted++
	}
	return omitted
}

func (ctx *ProcessContext) deriveCrawlStopReason(reached bool) string {
	if ctx == nil {
		if reached {
			return crawlStopReasonMaxLinksReached
		}
		return crawlStopReasonFrontierExhausted
	}
	abortReason := strings.ToLower(strings.TrimSpace(ctx.crawlAbortReasonString()))
	if ctx.crawlAborted() || abortReason != "" {
		if abortReason == "panic" {
			return crawlStopReasonTerminalFailure
		}
		return crawlStopReasonCancelled
	}
	if ctx.Status != nil {
		snapshot := ctx.Status.Snapshot()
		lastError := strings.ToLower(strings.TrimSpace(snapshot.LastError))
		if snapshot.PipelineRunning == 3 || lastError != "" {
			if strings.Contains(lastError, "timeout") ||
				strings.Contains(lastError, "cancel") ||
				strings.Contains(lastError, "crawl attempt aborted") {
				return crawlStopReasonCancelled
			}
			return crawlStopReasonTerminalFailure
		}
	}
	if reached {
		return crawlStopReasonMaxLinksReached
	}
	return crawlStopReasonFrontierExhausted
}

func (ctx *ProcessContext) buildMaxLinksCompletionDiagnostics() maxLinksCompletionDiagnostics {
	diag := maxLinksCompletionDiagnostics{
		Event:            "crawl_completion",
		EligibilityBasis: crawlEligibilityBasisLocalAdmission,
	}
	if ctx == nil {
		return diag
	}
	if ctx.source != nil {
		diag.SourceID = ctx.source.ID
	}
	diag.AttemptID = ctx.SourceCrawlAttemptID()
	diag.MaxLinks = int64(ctx.config.Crawler.MaxLinks)
	diag.PreventDuplicateURLs = ctx.config.Crawler.PreventDuplicateURLs
	// Reporting-only eligibility checks never issue database queries. When
	// PreventDuplicateURLs is enabled, this explicitly identifies that the
	// reported omitted count is a local-admission count rather than a
	// guaranteed database-duplicate-filtered count.
	diag.DatabaseDuplicateEligibilityChecked = false

	if ctx.Status != nil {
		snapshot := ctx.Status.Snapshot()
		if diag.SourceID == 0 {
			diag.SourceID = snapshot.SourceID
		}
		diag.SuccessfulPages = int64(snapshot.TotalPages)
		diag.CrawlDepth = snapshot.CurrentDepth
	}
	diag.MaxLinksReached = diag.MaxLinks > 0 && diag.SuccessfulPages >= diag.MaxLinks

	outcome := ctx.copyCrawlLoopOutcome()
	if outcome.recorded {
		diag.StopReason = outcome.stopReason
		diag.TruncatedByMaxLinks = outcome.truncated
		diag.EligibleUnattemptedDestinations = outcome.omitted
		if strings.TrimSpace(outcome.eligibility) != "" {
			diag.EligibilityBasis = outcome.eligibility
		}
	} else {
		diag.StopReason = ctx.deriveCrawlStopReason(diag.MaxLinksReached)
	}
	if !diag.MaxLinksReached {
		diag.TruncatedByMaxLinks = false
	}
	if strings.TrimSpace(diag.StopReason) == "" {
		diag.StopReason = ctx.deriveCrawlStopReason(diag.MaxLinksReached)
	}
	return diag
}

func (ctx *ProcessContext) logMaxLinksCompletionDiagnostics() {
	if ctx == nil || ctx.Status == nil || ctx.configuredMaxLinks() <= 0 {
		return
	}
	ctx.maxLinksLogOnce.Do(func() {
		diag := ctx.buildMaxLinksCompletionDiagnostics()
		payload, err := json.Marshal(diag)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "marshalling crawl completion diagnostics: %v", err)
			return
		}
		cmn.DebugMsg(cmn.DbgLvlInfo, "crawl completion diagnostics: %s", string(payload))
	})
}
