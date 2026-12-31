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

package main

import (
	"sync"
	"time"

	crowler "github.com/pzaino/thecrowler/v2/pkg/crawler"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

const (
	// defaultPipelineStatusRetention bounds terminal attempt reports so the
	// registry cannot grow without limit across long-running engine batches.
	defaultPipelineStatusRetention = 128
)

// pipelineStatusRegistry owns the runtime status objects of active collection
// attempts and retains a bounded history of terminal attempts for reporting.
//
// Ownership is explicit: a numerical pipeline slot is reserved only while an
// attempt holds an active lease. Release is token-checked so a delayed release
// or update from an old attempt can never affect a newer attempt that reused
// the same numerical pipeline ID.
type pipelineStatusRegistry struct {
	mu          sync.RWMutex
	entries     []*pipelineStatusEntry
	activeByID  map[uint64]*pipelineStatusEntry
	activeCount int
	nextToken   uint64
	maxRetained int
}

type pipelineStatusEntry struct {
	token       uint64
	pipelineID  uint64
	source      string
	status      *crowler.Status
	active      bool
	quarantined bool
	releasedAt  time.Time
}

// pipelineStatusAttempt is the ownership token held by one scheduler attempt.
type pipelineStatusAttempt struct {
	registry   *pipelineStatusRegistry
	token      uint64
	entry      *pipelineStatusEntry
	pipelineID uint64
	status     *crowler.Status
}

func (a *pipelineStatusAttempt) Status() *crowler.Status {
	if a == nil {
		return nil
	}
	return a.status
}

func (a *pipelineStatusAttempt) PipelineID() uint64 {
	if a == nil {
		return 0
	}
	return a.pipelineID
}

type pipelineStatusView struct {
	Status *crowler.Status
	Active bool
}

func newPipelineStatusRegistry(maxRetained int) *pipelineStatusRegistry {
	if maxRetained <= 0 {
		maxRetained = defaultPipelineStatusRetention
	}
	return &pipelineStatusRegistry{
		activeByID:  make(map[uint64]*pipelineStatusEntry),
		maxRetained: maxRetained,
	}
}

// Acquire atomically reserves an exclusively owned status object for one
// source collection attempt. Ownership is established before VDI acquisition
// and is independent of VDI slot ownership.
func (r *pipelineStatusRegistry) Acquire(source cdb.Source) *pipelineStatusAttempt {
	if r == nil {
		return nil
	}
	now := time.Now()
	r.mu.Lock()
	if r.activeByID == nil {
		r.activeByID = make(map[uint64]*pipelineStatusEntry)
	}
	// Reserve the lowest numerical ID not owned by an active attempt and not
	// still used by a retained quarantined report. A retained non-quarantined
	// report with the same numerical ID is retired when that ID is reused so
	// reports keep a single entry per pipeline_id; its Status object remains
	// alive for any delayed owner holding the pointer.
	var pipelineID uint64
	for {
		if _, used := r.activeByID[pipelineID]; used {
			pipelineID++
			continue
		}
		quarantined := false
		for _, entry := range r.entries {
			if entry != nil && !entry.active && entry.quarantined && entry.pipelineID == pipelineID {
				quarantined = true
				break
			}
		}
		if quarantined {
			pipelineID++
			continue
		}
		break
	}
	if len(r.entries) > 0 {
		oldLen := len(r.entries)
		kept := r.entries[:0]
		for _, entry := range r.entries {
			if entry != nil && !entry.active && !entry.quarantined && entry.pipelineID == pipelineID {
				continue
			}
			kept = append(kept, entry)
		}
		for idx := len(kept); idx < oldLen; idx++ {
			r.entries[idx] = nil
		}
		r.entries = kept
	}
	r.nextToken++
	token := r.nextToken
	status := &crowler.Status{}
	status.SetIdentity(pipelineID, source.ID, source.URL)
	status.SetStartTime(now)
	status.PipelineRunning.Store(1)
	status.PipelineStage.Store(crowler.PipelineStageWaitingForVDI)
	entry := &pipelineStatusEntry{
		token:      token,
		pipelineID: pipelineID,
		source:     source.URL,
		status:     status,
		active:     true,
	}
	attempt := &pipelineStatusAttempt{
		registry:   r,
		token:      token,
		entry:      entry,
		pipelineID: pipelineID,
		status:     status,
	}
	r.entries = append(r.entries, entry)
	r.activeByID[pipelineID] = entry
	r.activeCount++
	r.pruneLocked()
	r.mu.Unlock()
	return attempt
}

// Release relinquishes the active ownership held by attempt. Only the current
// owner of the exact runtime status object can release it; stale releases are
// ignored. The terminal status object remains available for bounded reporting
// and for any quarantined workers that still hold a reference to it.
func (r *pipelineStatusRegistry) Release(attempt *pipelineStatusAttempt) bool {
	if r == nil || attempt == nil || attempt.registry != r {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	entry := attempt.entry
	if entry == nil || !entry.active || entry.token != attempt.token ||
		entry.status != attempt.status {
		return false
	}
	if current := r.activeByID[entry.pipelineID]; current != entry {
		return false
	}
	status := entry.status
	if status != nil && status.PipelineRunning.Load() < 2 {
		// A scheduler must only release after the terminal result has been
		// received. If a lifecycle path failed to leave a terminal state,
		// fail closed rather than silently recycling a live-looking attempt.
		status.SetEndTime(time.Now())
		status.PipelineRunning.Store(3)
		status.TotalErrors.Add(1)
		if status.Quarantined.Load() {
			status.PipelineStage.Store(crowler.PipelineStageQuarantined)
			status.Finalized.Store(false)
		} else {
			status.PipelineStage.Store(crowler.PipelineStageFailed)
			status.Finalized.Store(true)
		}
		if status.GetLastError() == "" {
			status.SetLastError("crawl attempt finished without a terminal disposition")
		}
	}
	if status != nil && status.Quarantined.Load() {
		entry.quarantined = true
	}
	entry.active = false
	entry.releasedAt = time.Now()
	delete(r.activeByID, entry.pipelineID)
	if r.activeCount > 0 {
		r.activeCount--
	}
	r.pruneLocked()
	return true
}

// views returns a stable pointer snapshot for reporting. Callers must not hold
// the registry lock while snapshotting status fields or performing metrics
// work.
func (r *pipelineStatusRegistry) views() []pipelineStatusView {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	views := make([]pipelineStatusView, 0, len(r.entries))
	for _, entry := range r.entries {
		if entry == nil || entry.status == nil {
			continue
		}
		views = append(views, pipelineStatusView{Status: entry.status, Active: entry.active})
	}
	return views
}

func (r *pipelineStatusRegistry) ActiveCount() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.activeCount
}

// isActiveStatus reports whether status is still the exact runtime status
// object owned by an active attempt with the given numerical pipeline ID.
func (r *pipelineStatusRegistry) isActiveStatus(status *crowler.Status, pipelineID uint64) bool {
	if r == nil || status == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	entry := r.activeByID[pipelineID]
	return entry != nil && entry.active && entry.status == status
}

// hasActiveMetricLabels reports whether any active attempt currently uses the
// exact metric label pair (pipeline_id, source). Delayed cleanup for an old
// owner must skip deleting those series when a newer active attempt has reused
// the same labels.
func (r *pipelineStatusRegistry) hasActiveMetricLabels(pipelineID uint64, source string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, entry := range r.activeByID {
		if entry != nil && entry.active && entry.pipelineID == pipelineID && entry.source == source {
			return true
		}
	}
	return false
}

func (r *pipelineStatusRegistry) Len() int {
	if r == nil {
		return 0
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.entries)
}

func (r *pipelineStatusRegistry) activeAttemptCountLocked() int {
	return r.activeCount
}

// pruneLocked evicts the oldest terminal entries beyond the retention bound.
// Active attempts are never evicted; quarantined terminal reports are kept in
// preference to ordinary completed reports while the bound allows.
func (r *pipelineStatusRegistry) pruneLocked() {
	if r == nil || r.maxRetained <= 0 {
		return
	}
	terminal := 0
	for _, entry := range r.entries {
		if entry != nil && !entry.active {
			terminal++
		}
	}
	excess := terminal - r.maxRetained
	if excess <= 0 {
		return
	}
	drop := make(map[*pipelineStatusEntry]bool, excess)
	for _, entry := range r.entries {
		if excess == 0 {
			break
		}
		if entry == nil || entry.active || entry.quarantined {
			continue
		}
		drop[entry] = true
		excess--
	}
	if excess > 0 {
		for _, entry := range r.entries {
			if excess == 0 {
				break
			}
			if entry == nil || entry.active || drop[entry] {
				continue
			}
			drop[entry] = true
			excess--
		}
	}
	if len(drop) == 0 {
		return
	}
	oldLen := len(r.entries)
	kept := r.entries[:0]
	for _, entry := range r.entries {
		if entry == nil || drop[entry] {
			continue
		}
		kept = append(kept, entry)
	}
	for idx := len(kept); idx < oldLen; idx++ {
		r.entries[idx] = nil
	}
	r.entries = kept
}
