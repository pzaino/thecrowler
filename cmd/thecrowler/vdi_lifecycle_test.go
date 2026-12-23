package main

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	crowler "github.com/pzaino/thecrowler/v2/pkg/crawler"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

type lifecycleTestCoordinator struct {
	mu           sync.Mutex
	sourceID     uint64
	attemptID    string
	lease        time.Time
	validations  []cdb.SourceCrawlFenceStatus
	validateCall int
	reports      []cdb.SourceCrawlTerminalOutcome
	reportCalls  int
}

func (f *lifecycleTestCoordinator) SourceID() uint64          { return f.sourceID }
func (f *lifecycleTestCoordinator) AttemptID() string         { return f.attemptID }
func (f *lifecycleTestCoordinator) Generation() uint64        { return 1 }
func (f *lifecycleTestCoordinator) ClaimedAt() time.Time      { return time.Now() }
func (f *lifecycleTestCoordinator) LeaseExpiresAt() time.Time { return f.lease }
func (f *lifecycleTestCoordinator) Bound() bool               { return false }
func (f *lifecycleTestCoordinator) RenewLease(context.Context, *cdb.Handler, time.Duration) (cdb.SourceCrawlLeaseResult, error) {
	return cdb.SourceCrawlLeaseResult{Result: cdb.SourceCrawlResultApplied, LeaseExpiresAt: f.lease}, nil
}
func (f *lifecycleTestCoordinator) ReportTerminal(_ context.Context, _ *cdb.Handler,
	outcome cdb.SourceCrawlTerminalOutcome, _ time.Time) (cdb.SourceCrawlTerminalResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reportCalls++
	f.reports = append(f.reports, outcome)
	return cdb.SourceCrawlTerminalResult{Result: cdb.SourceCrawlResultApplied}, nil
}
func (f *lifecycleTestCoordinator) ValidateCurrent(context.Context, *cdb.Handler) (cdb.SourceCrawlFenceStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validateCall++
	if len(f.validations) == 0 {
		return cdb.SourceCrawlFenceStatus{Result: cdb.SourceCrawlFenceActive}, nil
	}
	idx := f.validateCall - 1
	if idx >= len(f.validations) {
		idx = len(f.validations) - 1
	}
	return f.validations[idx], nil
}
func (f *lifecycleTestCoordinator) ValidateTx(context.Context, *sql.Tx, *cdb.Handler) error {
	return nil
}

func newLifecycleMainPool(t *testing.T, names ...string) *vdi.Pool {
	t.Helper()
	pool := vdi.NewPool(len(names))
	for i, name := range names {
		if err := pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{
			Name: name, Host: "127.0.0.1", Port: 4500 + i, Type: "chrome",
		}}); err != nil {
			t.Fatalf("add VDI %q: %v", name, err)
		}
	}
	return pool
}

func newLifecycleMainWorkBlock(pool *vdi.Pool, allowed string) *WorkBlock {
	statuses := []crowler.Status{{
		PipelineID: 0,
		Source:     "https://example.test/",
		SourceID:   42,
		StartTime:  time.Now(),
	}}
	statuses[0].PipelineRunning.Store(1)
	statuses[0].PipelineStage.Store(crowler.PipelineStageWaitingForVDI)
	return &WorkBlock{
		sel:            pool,
		PipelineStatus: &statuses,
		Config: &cfg.Config{Crawler: cfg.Crawler{
			VDIName:    allowed,
			MaxSources: 1,
		}},
		ctx: context.Background(),
	}
}

func waitWG(t *testing.T, wg *sync.WaitGroup, timeout time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Fatalf("wait group did not finish within %s", timeout)
	}
}

func TestStartCrawlingAcquisitionTimeoutTerminatesWithBoundedWait(t *testing.T) {
	oldTimeout := vdiAcquisitionTimeout
	vdiAcquisitionTimeout = 35 * time.Millisecond
	t.Cleanup(func() { vdiAcquisitionTimeout = oldTimeout })

	pool := newLifecycleMainPool(t, "vdi-1")
	blockingLease, _, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatalf("hold slot: %v", err)
	}
	defer func() { _ = blockingLease.Release() }()

	coordinator := &lifecycleTestCoordinator{
		sourceID: 42, attemptID: "attempt-42", lease: time.Now().Add(time.Hour),
	}
	wb := newLifecycleMainWorkBlock(pool, "vdi-1")
	source := claimedSource{
		Source:  cdb.Source{ID: 42, URL: "https://example.test/"},
		Handoff: coordinator,
	}
	var wg sync.WaitGroup
	start := time.Now()
	startCrawling(wb, &wg, source, 0, nil)
	waitWG(t, &wg, 2*time.Second)
	if elapsed := time.Since(start); elapsed < 30*time.Millisecond || elapsed > time.Second {
		t.Fatalf("bounded acquisition returned after %v", elapsed)
	}
	status := &(*wb.PipelineStatus)[0]
	if status.LastError == "" || !strings.Contains(status.LastError, "busy") {
		t.Fatalf("status LastError = %q, want busy acquisition timeout", status.LastError)
	}
	if status.PipelineStage.Load() != crowler.PipelineStageFailed || !status.Finalized.Load() || status.Quarantined.Load() {
		t.Fatalf("status after acquisition timeout: stage=%d finalized=%v quarantined=%v",
			status.PipelineStage.Load(), status.Finalized.Load(), status.Quarantined.Load())
	}
	coordinator.mu.Lock()
	reports := append([]cdb.SourceCrawlTerminalOutcome(nil), coordinator.reports...)
	coordinator.mu.Unlock()
	if len(reports) != 1 || reports[0] != cdb.SourceCrawlOutcomeFailed {
		t.Fatalf("terminal reports = %v, want one failed", reports)
	}
	if pool.Stats().AcquireTimeouts != 1 {
		t.Fatalf("pool acquisition timeout counter = %d, want 1", pool.Stats().AcquireTimeouts)
	}
	if blockingLease.State() != vdi.SlotStateLeased {
		t.Fatalf("original owner lease state = %s, want leased", blockingLease.State())
	}
}

func TestStartCrawlingPreAcquisitionClaimLossPreventsBrowserWork(t *testing.T) {
	pool := newLifecycleMainPool(t, "vdi-1")
	coordinator := &lifecycleTestCoordinator{
		sourceID: 42, attemptID: "attempt-42", lease: time.Now().Add(time.Hour),
		validations: []cdb.SourceCrawlFenceStatus{{
			Result: cdb.SourceCrawlFenceStale, Reason: "claim_superseded",
		}},
	}
	wb := newLifecycleMainWorkBlock(pool, "vdi-1")
	source := claimedSource{Source: cdb.Source{ID: 42, URL: "https://example.test/"}, Handoff: coordinator}
	var wg sync.WaitGroup
	startCrawling(wb, &wg, source, 0, nil)
	waitWG(t, &wg, 2*time.Second)

	if pool.Stats().Acquired != 0 || pool.Available() != 1 {
		t.Fatalf("claim loss still acquired VDI: stats=%+v available=%d", pool.Stats(), pool.Available())
	}
	status := &(*wb.PipelineStatus)[0]
	if !status.Finalized.Load() || status.LastError == "" {
		t.Fatalf("status after pre-acquire claim loss = %+v", status)
	}
	coordinator.mu.Lock()
	reports := append([]cdb.SourceCrawlTerminalOutcome(nil), coordinator.reports...)
	coordinator.mu.Unlock()
	if len(reports) != 1 || reports[0] != cdb.SourceCrawlOutcomeFailed {
		t.Fatalf("terminal reports = %v, want one failed", reports)
	}
}

func TestStartCrawlingPostAcquisitionClaimLossReleasesUnusedLease(t *testing.T) {
	pool := newLifecycleMainPool(t, "vdi-1")
	coordinator := &lifecycleTestCoordinator{
		sourceID: 42, attemptID: "attempt-42", lease: time.Now().Add(time.Hour),
		validations: []cdb.SourceCrawlFenceStatus{
			{Result: cdb.SourceCrawlFenceActive},
			{Result: cdb.SourceCrawlFenceStale, Reason: "lease_superseded_while_waiting"},
		},
	}
	wb := newLifecycleMainWorkBlock(pool, "vdi-1")
	source := claimedSource{Source: cdb.Source{ID: 42, URL: "https://example.test/"}, Handoff: coordinator}
	var wg sync.WaitGroup
	startCrawling(wb, &wg, source, 0, nil)
	waitWG(t, &wg, 2*time.Second)

	stats := pool.Stats()
	if stats.Acquired != 1 || stats.Released != 1 || stats.Leased != 0 || stats.Quarantined != 0 || pool.Available() != 1 {
		t.Fatalf("post-acquire claim loss did not safely release unused lease: stats=%+v available=%d", stats, pool.Available())
	}
	status := &(*wb.PipelineStatus)[0]
	if !status.Finalized.Load() || status.LastError == "" {
		t.Fatalf("status after post-acquire claim loss = %+v", status)
	}
	coordinator.mu.Lock()
	validations := coordinator.validateCall
	reports := append([]cdb.SourceCrawlTerminalOutcome(nil), coordinator.reports...)
	coordinator.mu.Unlock()
	if validations < 2 {
		t.Fatalf("claim validations = %d, want pre and post acquisition checks", validations)
	}
	if len(reports) != 1 || reports[0] != cdb.SourceCrawlOutcomeFailed {
		t.Fatalf("terminal reports = %v, want one failed", reports)
	}
}

func TestStartCrawlingAllQuarantinedDoesNotAcquireOtherEngineVDI(t *testing.T) {
	pool := newLifecycleMainPool(t, "vdi-1", "vdi-2", "vdi-3", "vdi-5")
	for _, name := range []string{"vdi-1", "vdi-2", "vdi-3"} {
		lease, _, err := pool.AcquireContext(context.Background(), name)
		if err != nil {
			t.Fatalf("acquire %s: %v", name, err)
		}
		if err := lease.Quarantine("three-slot quarantine fixture"); err != nil {
			t.Fatalf("quarantine %s: %v", name, err)
		}
	}
	coordinator := &lifecycleTestCoordinator{
		sourceID: 42, attemptID: "attempt-42", lease: time.Now().Add(time.Hour),
	}
	wb := newLifecycleMainWorkBlock(pool, "vdi-1,vdi-2,vdi-3")
	source := claimedSource{Source: cdb.Source{ID: 42, URL: "https://example.test/"}, Handoff: coordinator}
	var wg sync.WaitGroup
	startCrawling(wb, &wg, source, 0, nil)
	waitWG(t, &wg, 2*time.Second)

	if !wb.vdiBlocked.Load() || !strings.Contains(wb.vdiBlockedError(), "quarantined") {
		t.Fatalf("blocked=%v reason=%q, want observable all-quarantined state", wb.vdiBlocked.Load(), wb.vdiBlockedError())
	}
	avail := pool.Availability("vdi-5")
	if avail.Available != 1 || avail.Leased != 0 {
		t.Fatalf("other-engine VDI was consumed: %+v", avail)
	}
	allowed := pool.Availability("vdi-1,vdi-2,vdi-3")
	if allowed.Quarantined != 3 || allowed.Available != 0 {
		t.Fatalf("allowed pool availability = %+v", allowed)
	}
	_status := &(*wb.PipelineStatus)[0]
	if !_status.Finalized.Load() || !strings.Contains(_status.LastError, "quarantined") {
		t.Fatalf("status after all-quarantined acquisition = lastError=%q finalized=%v", _status.LastError, _status.Finalized.Load())
	}
}

func TestPipelineReportWaitingForVDIForOverTwoMinutesIsNotStaleOrCancelling(t *testing.T) {
	statuses := []crowler.Status{{
		PipelineID: 0,
		Source:     "https://example.test/",
		SourceID:   42,
		StartTime:  time.Now().Add(-10 * time.Minute),
	}}
	statuses[0].PipelineRunning.Store(1)
	statuses[0].PipelineStage.Store(crowler.PipelineStageWaitingForVDI)

	reports := pipelineStatusJSON(&statuses)
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	report := reports[0]
	if report.PipelineStage != crowler.PipelineStageStr(crowler.PipelineStageWaitingForVDI) {
		t.Fatalf("pipeline_stage = %q", report.PipelineStage)
	}
	if report.CollectionState == "Stale-Processing detected!" || report.CollectionState != "Waiting for VDI" {
		t.Fatalf("collection_state = %q, want Waiting for VDI", report.CollectionState)
	}
	if report.VDIState != "waiting" {
		t.Fatalf("vdi_state = %q, want waiting", report.VDIState)
	}
	if statuses[0].DetectedState.Load() != 0 {
		t.Fatalf("status report mutated DetectedState: %d", statuses[0].DetectedState.Load())
	}
	if statuses[0].PipelineRunning.Load() != 1 {
		t.Fatalf("status report reset active waiting PipelineRunning: %d", statuses[0].PipelineRunning.Load())
	}
	ctx := &crowler.ProcessContext{Status: &statuses[0]}
	if err := ctx.GetVDIAbortError(); err != nil {
		t.Fatalf("waiting status caused execution abort: %v", err)
	}

	// logStatus is equally non-destructive for the waiting stage.
	logStatus(&statuses)
	if statuses[0].DetectedState.Load() != 0 {
		t.Fatalf("logStatus mutated DetectedState: %d", statuses[0].DetectedState.Load())
	}
}

func TestPipelineReportQuarantinedStageRemainsVisibleAndNotReused(t *testing.T) {
	statuses := []crowler.Status{{
		PipelineID: 1,
		Source:     "https://quarantine.example/",
		SourceID:   43,
		StartTime:  time.Now().Add(-time.Minute),
		VDIID:      "vdi-1",
	}}
	statuses[0].PipelineRunning.Store(3)
	statuses[0].PipelineStage.Store(crowler.PipelineStageQuarantined)
	statuses[0].Quarantined.Store(true)

	reports := pipelineStatusJSON(&statuses)
	if len(reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(reports))
	}
	if reports[0].PipelineStage != crowler.PipelineStageStr(crowler.PipelineStageQuarantined) ||
		reports[0].VDIState != "quarantined" ||
		reports[0].CollectionState != "VDI quarantined (offline)" {
		t.Fatalf("quarantined report = %+v", reports[0])
	}
	if statuses[0].PipelineRunning.Load() != 3 || !statuses[0].Quarantined.Load() {
		t.Fatalf("quarantined report was reset: running=%d quarantined=%v",
			statuses[0].PipelineRunning.Load(), statuses[0].Quarantined.Load())
	}
	wb := &WorkBlock{PipelineStatus: &statuses}
	if idx := getAvailableOrNewPipelineStatus(wb); idx == 0 {
		t.Fatal("quarantined status slot was made available for reuse")
	}
}

func TestEffectiveVDIAcquisitionTimeoutBoundedByClaimAndProcessingTimeout(t *testing.T) {
	oldTimeout := vdiAcquisitionTimeout
	vdiAcquisitionTimeout = 30 * time.Second
	t.Cleanup(func() { vdiAcquisitionTimeout = oldTimeout })

	c := &cfg.Config{Crawler: cfg.Crawler{ProcessingTimeout: "10 seconds"}}
	if got := effectiveVDIAcquisitionTimeout(c, claimedSource{}); got != 10*time.Second {
		t.Fatalf("processing-timeout bound = %v, want 10s", got)
	}
	coordinator := &lifecycleTestCoordinator{lease: time.Now().Add(2 * time.Second)}
	if got := effectiveVDIAcquisitionTimeout(c, claimedSource{Handoff: coordinator}); got > 2*time.Second || got <= 0 {
		t.Fatalf("claim-lease bound = %v, want <=2s", got)
	}
	expired := &lifecycleTestCoordinator{lease: time.Now().Add(-time.Second)}
	if got := effectiveVDIAcquisitionTimeout(c, claimedSource{Handoff: expired}); got != 0 {
		t.Fatalf("expired claim timeout = %v, want 0", got)
	}
}
