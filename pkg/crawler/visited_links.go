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

import cmn "github.com/pzaino/thecrowler/v2/pkg/common"

// Visited-link admission is shared by all workers of one ProcessContext. The
// map stores fully normalized URLs; pendingLinks reserves a URL between
// admission and the job's terminal classification so two workers cannot crawl
// the same normalized destination concurrently. Callers must never perform
// browser, network or database work while these locks are held.

func normalizeVisitedLink(raw string) string {
	return cmn.NormalizeURL(raw)
}

// isVisitedLink reports whether raw is already marked visited. It does not
// consider an in-flight job.
func (ctx *ProcessContext) isVisitedLink(raw string) bool {
	if ctx == nil {
		return false
	}
	key := normalizeVisitedLink(raw)
	ctx.visitedLinksMutex.RLock()
	defer ctx.visitedLinksMutex.RUnlock()
	return ctx.visitedLinks != nil && ctx.visitedLinks[key]
}

// hasVisitedLinkMatching checks the existing visited-map semantics using
// normalized comparison on both sides, and also treats an in-flight claim as
// a duplicate.
func (ctx *ProcessContext) hasVisitedLinkMatching(raw string) bool {
	if ctx == nil {
		return false
	}
	target := normalizeVisitedLink(raw)
	ctx.visitedLinksMutex.RLock()
	defer ctx.visitedLinksMutex.RUnlock()
	for visited := range ctx.visitedLinks {
		if normalizeVisitedLink(visited) == target {
			return true
		}
	}
	if ctx.pendingVisitedLinks != nil {
		if _, pending := ctx.pendingVisitedLinks[target]; pending {
			return true
		}
	}
	return false
}

// claimVisitedLink atomically admits one normalized destination for
// processing. duplicate is true when the URL is already visited or currently
// claimed by another worker; in that case claimed is false and no state is
// changed.
func (ctx *ProcessContext) claimVisitedLink(raw string) (claimed, duplicate bool) {
	claimed, visited, pending := ctx.claimVisitedLinkDetailed(raw)
	return claimed, visited || pending
}

// claimVisitedLinkDetailed atomically distinguishes an already-visited
// destination from one only temporarily claimed by an in-flight worker. The
// distinction lets the worker defer an alternative LinkItem occurrence instead
// of permanently discarding it while the first occurrence may still fail,
// roll back admission and permit a retry.
func (ctx *ProcessContext) claimVisitedLinkDetailed(raw string) (claimed, visited, pending bool) {
	if ctx == nil {
		return false, true, false
	}
	key := normalizeVisitedLink(raw)
	ctx.visitedLinksMutex.Lock()
	defer ctx.visitedLinksMutex.Unlock()
	if ctx.visitedLinks != nil && ctx.visitedLinks[key] {
		return false, true, false
	}
	if ctx.pendingVisitedLinks != nil {
		if _, inFlight := ctx.pendingVisitedLinks[key]; inFlight {
			return false, false, true
		}
	}
	if ctx.pendingVisitedLinks == nil {
		ctx.pendingVisitedLinks = make(map[string]struct{})
	}
	ctx.pendingVisitedLinks[key] = struct{}{}
	return true, false, false
}

// isVisitedOrPendingLink reports whether raw is already visited or currently
// admitted by a worker. Reporting helpers use it to avoid counting previously
// visited destinations or in-flight duplicate occurrences as omitted work.
func (ctx *ProcessContext) isVisitedOrPendingLink(raw string) bool {
	if ctx == nil {
		return false
	}
	key := normalizeVisitedLink(raw)
	ctx.visitedLinksMutex.RLock()
	defer ctx.visitedLinksMutex.RUnlock()
	if ctx.visitedLinks != nil && ctx.visitedLinks[key] {
		return true
	}
	if ctx.pendingVisitedLinks != nil {
		if _, pending := ctx.pendingVisitedLinks[key]; pending {
			return true
		}
	}
	return false
}

// rollbackVisitedClaim releases an in-flight admission that ended in a
// policy/scope/no-page skip, without marking the URL visited.
func (ctx *ProcessContext) rollbackVisitedClaim(raw string) {
	if ctx == nil {
		return
	}
	key := normalizeVisitedLink(raw)
	ctx.visitedLinksMutex.Lock()
	if ctx.pendingVisitedLinks != nil {
		delete(ctx.pendingVisitedLinks, key)
	}
	ctx.visitedLinksMutex.Unlock()
}

// markVisitedLink completes admission of raw and clears any matching in-flight
// reservation.
func (ctx *ProcessContext) markVisitedLink(raw string) {
	if ctx == nil {
		return
	}
	key := normalizeVisitedLink(raw)
	ctx.visitedLinksMutex.Lock()
	if ctx.visitedLinks == nil {
		ctx.visitedLinks = make(map[string]bool)
	}
	ctx.visitedLinks[key] = true
	if ctx.pendingVisitedLinks != nil {
		delete(ctx.pendingVisitedLinks, key)
	}
	ctx.visitedLinksMutex.Unlock()
}

// markVisitedLinks marks several URLs (for example destination and effective
// URL after a click) under one lock acquisition.
func (ctx *ProcessContext) markVisitedLinks(urls ...string) {
	if ctx == nil {
		return
	}
	keys := make([]string, 0, len(urls))
	for _, raw := range urls {
		keys = append(keys, normalizeVisitedLink(raw))
	}
	ctx.visitedLinksMutex.Lock()
	if ctx.visitedLinks == nil {
		ctx.visitedLinks = make(map[string]bool)
	}
	for _, key := range keys {
		ctx.visitedLinks[key] = true
		if ctx.pendingVisitedLinks != nil {
			delete(ctx.pendingVisitedLinks, key)
		}
	}
	ctx.visitedLinksMutex.Unlock()
}

// clearVisitedLinks resets both the visited and in-flight maps during
// non-quarantined session cleanup.
func (ctx *ProcessContext) clearVisitedLinks() {
	if ctx == nil {
		return
	}
	ctx.visitedLinksMutex.Lock()
	ctx.visitedLinks = nil
	ctx.pendingVisitedLinks = nil
	ctx.visitedLinksMutex.Unlock()
}
