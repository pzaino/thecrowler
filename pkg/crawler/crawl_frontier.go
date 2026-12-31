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
	"errors"
	"strings"
	"time"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
)

// crawlWebFrontier runs the breadth-first page frontier loop. The frontier is
// preserved independently from the successful-page budget: discovered
// candidates are never sliced by remaining max_links capacity before worker
// admission. Workers enforce local/DB/visited/robots policies and reserve a
// page-budget slot only after admission. Temporarily unavailable capacity is
// waited for, while genuine limit exhaustion returns candidates to the
// same-depth deferred frontier so they can be counted accurately and retried
// only while capacity genuinely remains.
func (ctx *ProcessContext) crawlWebFrontier(initialLinks []LinkItem, workerCount int) error {
	if ctx == nil || ctx.Status == nil {
		return nil
	}
	if stopErr := ctx.frontierAbortCheck(); stopErr != nil {
		return stopErr
	}
	ctx.Status.TotalLinks.Store(int32(len(initialLinks))) // #nosec G115 -- legacy int32 status field; max_links itself is compared as int64.

	if ctx.source == nil || ctx.source.Restricted == 0 {
		switch {
		case ctx.maxLinksReached():
			ctx.recordCrawlLoopOutcome(crawlStopReasonMaxLinksReached, 0, false)
		case len(initialLinks) > 0:
			ctx.recordCrawlLoopOutcome(crawlStopReasonPolicyExhausted, 0, false)
		default:
			ctx.recordCrawlLoopOutcome(crawlStopReasonFrontierExhausted, 0, false)
		}
		return nil
	}

	allLinks := initialLinks
	currentDepth := 0
	maxDepth := checkMaxDepth(ctx.config.Crawler.MaxDepth)
	workers := workerCount
	if workers < 1 {
		workers = 1
	}

	var (
		lastRoundHadCandidates bool
		lastRoundAttempts      int64
		lastRoundFiltered      int64
		lastRoundDuplicates    int64
	)

	for currentDepth < maxDepth && len(allLinks) > 0 {
		if stopErr := ctx.frontierAbortCheck(); stopErr != nil {
			return stopErr
		}
		if ctx.maxLinksReached() {
			omitted := ctx.countLocallyEligibleUnattemptedDestinations(allLinks)
			stopReason := crawlStopReasonMaxLinksReached
			truncated := false
			if omitted > 0 {
				stopReason = crawlStopReasonMaxLinksTruncated
				truncated = true
			}
			ctx.recordCrawlLoopOutcome(stopReason, omitted, truncated)
			ctx.Status.CurrentDepth.Add(1)
			return nil
		}

		currentFrontier := allLinks
		roundAttemptsBefore := ctx.pageAttempts.Load()
		roundFilteredBefore := ctx.admissionFiltered.Load()
		roundDuplicatesBefore := ctx.admissionDuplicates.Load()

		for len(currentFrontier) > 0 {
			if stopErr := ctx.frontierAbortCheck(); stopErr != nil {
				return stopErr
			}
			// Each same-depth round drains its own frontier. Candidates
			// deferred by checkout/budget admission are re-run at this same
			// depth; links discovered by successful pages remain in newLinks
			// for the next depth. A non-positive configured worker count must
			// still perform the crawl with one worker rather than silently
			// enqueueing work with no consumer.
			jobs := make(chan LinkItem, len(currentFrontier))
			errChan := make(chan error, workers)

			for w := 1; w <= workers; w++ {
				ctx.wg.Add(1)
				go func(w int) {
					defer ctx.wg.Done()
					if err := worker(ctx, w, jobs); err != nil {
						errChan <- err
					}
				}(w)
			}
			for _, link := range currentFrontier {
				jobs <- link
			}
			close(jobs)
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-CrawlWebsite] Enqueued jobs: %d", len(currentFrontier))

			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] Waiting for workers to finish...")
			ctx.wg.Wait()
			close(errChan)

			if workerErr := ctx.consumeFrontierWorkerErrors(errChan); workerErr != nil {
				return ctx.recordFrontierTerminalOutcome(workerErr)
			}
			// A cancellation or fence loss can occur during the final job
			// without a worker returning an error (for example after the job
			// returned success). Never report that attempt as a normal
			// frontier or max_links completion.
			if stopErr := ctx.frontierAbortCheck(); stopErr != nil {
				return stopErr
			}
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] All workers finished.")

			deferred := ctx.takeDeferredLinks()
			if ctx.maxLinksReached() {
				pending := deferred
				canDescend := ctx.config.Crawler.MaxDepth == 0 || currentDepth+1 < maxDepth
				nextLinks := ctx.takeNewLinks()
				if canDescend && len(nextLinks) > 0 {
					pending = append(pending, nextLinks...)
				}
				omitted := ctx.countLocallyEligibleUnattemptedDestinations(pending)
				stopReason := crawlStopReasonMaxLinksReached
				truncated := false
				if omitted > 0 {
					stopReason = crawlStopReasonMaxLinksTruncated
					truncated = true
				}
				ctx.recordCrawlLoopOutcome(stopReason, omitted, truncated)
				ctx.Status.CurrentDepth.Add(1)
				return nil
			}

			if len(deferred) > 0 {
				currentFrontier = deferred
				continue
			}
			break
		}

		lastRoundHadCandidates = len(currentFrontier) > 0 || len(allLinks) > 0
		lastRoundAttempts = ctx.pageAttempts.Load() - roundAttemptsBefore
		lastRoundFiltered = ctx.admissionFiltered.Load() - roundFilteredBefore
		lastRoundDuplicates = ctx.admissionDuplicates.Load() - roundDuplicatesBefore

		nextLinks := ctx.takeNewLinks()
		if len(nextLinks) > 0 {
			ctx.Status.TotalLinks.Add(int32(len(nextLinks))) // #nosec G115 -- legacy int32 status field.
		}
		allLinks = nextLinks
		currentDepth++
		ctx.Status.CurrentDepth.Add(1)
		if ctx.config.Crawler.MaxDepth == 0 {
			maxDepth = currentDepth + 1
		}
	}

	if stopErr := ctx.frontierAbortCheck(); stopErr != nil {
		return stopErr
	}
	switch {
	case ctx.maxLinksReached():
		ctx.recordCrawlLoopOutcome(crawlStopReasonMaxLinksReached, 0, false)
	case len(allLinks) > 0 && currentDepth >= maxDepth:
		ctx.recordCrawlLoopOutcome(crawlStopReasonMaxDepthReached, 0, false)
	case lastRoundHadCandidates && lastRoundAttempts == 0 && (lastRoundFiltered > 0 || lastRoundDuplicates > 0):
		ctx.recordCrawlLoopOutcome(crawlStopReasonPolicyExhausted, 0, false)
	default:
		ctx.recordCrawlLoopOutcome(crawlStopReasonFrontierExhausted, 0, false)
	}
	return nil
}

// consumeFrontierWorkerErrors applies the established attempt-isolation and
// fenced-indexing failure rules to worker errors.
func (ctx *ProcessContext) consumeFrontierWorkerErrors(errChan <-chan error) error {
	for workerErr := range errChan {
		if terminalErr := ctx.handleFrontierWorkerError(workerErr); terminalErr != nil {
			return terminalErr
		}
	}
	return nil
}

// handleFrontierWorkerError applies terminal worker-error accounting. Legacy
// non-critical errors keep their historical log-and-continue behaviour, while
// abort, fence loss, quarantine, fenced indexing failures and critical errors
// stop the frontier attempt.
func (ctx *ProcessContext) handleFrontierWorkerError(workerErr error) error {
	if workerErr == nil {
		return nil
	}
	cmn.DebugMsg(cmn.DbgLvlError, "Worker error: %v", workerErr)

	switch {
	case fencedIndexingFailure(ctx.sourceCrawl, workerErr):
		ctx.Status.SetEndTime(time.Now())
		ctx.Status.CrawlingRunning.Store(3)
		ctx.Status.PipelineRunning.Store(3)
		ctx.Status.TotalErrors.Add(1)
		ctx.Status.SetLastError(workerErr.Error())
		cmn.DebugMsg(cmn.DbgLvlError,
			"fenced crawl failed on page indexing: %v", workerErr)
		return workerErr
	case errors.Is(workerErr, errCrawlAborted) ||
		errors.Is(workerErr, errCrawlFenced) ||
		ctx.crawlAborted():
		if ctx.Status.PipelineRunning.Load() != 3 {
			ctx.Status.SetEndTime(time.Now())
			ctx.Status.CrawlingRunning.Store(3)
			ctx.Status.PipelineRunning.Store(3)
			ctx.Status.TotalErrors.Add(1)
			ctx.Status.SetLastError(workerErr.Error())
		}
		cmn.DebugMsg(cmn.DbgLvlError,
			"crawl worker stopped because the attempt was aborted: %v", workerErr)
		return workerErr
	case errors.Is(workerErr, errSessionQuarantined):
		ctx.Status.SetEndTime(time.Now())
		ctx.Status.CrawlingRunning.Store(3)
		ctx.Status.PipelineRunning.Store(3)
		ctx.Status.TotalErrors.Add(1)
		ctx.Status.SetLastError(workerErr.Error())
		cmn.DebugMsg(cmn.DbgLvlError,
			"crawl worker stopped because the browser session was quarantined: %v", workerErr)
		return workerErr
	case strings.Contains(workerErr.Error(), errCriticalError):
		ctx.Status.SetEndTime(time.Now())
		ctx.Status.CrawlingRunning.Store(3)
		ctx.Status.PipelineRunning.Store(3)
		ctx.Status.TotalErrors.Add(1)
		ctx.Status.SetLastError(workerErr.Error())
		cmn.DebugMsg(cmn.DbgLvlError, "encountered "+errCriticalError+": %v. Stopping crawling for Source: %d", workerErr, ctx.source.ID)
		return workerErr
	}
	return nil
}

// frontierAbortCheck detects an attempt that became non-runnable between jobs
// or while workers were draining, applies the same terminal accounting as a
// returned worker error and records the terminal diagnostic outcome.
func (ctx *ProcessContext) frontierAbortCheck() error {
	if ctx == nil {
		return nil
	}
	stopErr := ctx.workerStopError()
	if stopErr == nil {
		return nil
	}
	if terminalErr := ctx.handleFrontierWorkerError(stopErr); terminalErr != nil {
		return ctx.recordFrontierTerminalOutcome(terminalErr)
	}
	return nil
}

func (ctx *ProcessContext) recordFrontierTerminalOutcome(workerErr error) error {
	stopReason := crawlStopReasonTerminalFailure
	abortReason := strings.ToLower(strings.TrimSpace(ctx.crawlAbortReasonString()))
	switch {
	case abortReason == "panic":
		stopReason = crawlStopReasonTerminalFailure
	case ctx.crawlAborted() || abortReason != "":
		stopReason = crawlStopReasonCancelled
	case errors.Is(workerErr, errSessionQuarantined):
		stopReason = crawlStopReasonTerminalFailure
	case errors.Is(workerErr, errCrawlAborted) || errors.Is(workerErr, errCrawlFenced):
		stopReason = crawlStopReasonCancelled
	}
	ctx.recordCrawlLoopOutcome(stopReason, 0, false)
	return workerErr
}
