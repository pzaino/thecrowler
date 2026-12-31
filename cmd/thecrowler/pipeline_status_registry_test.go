package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	crowler "github.com/pzaino/thecrowler/v2/pkg/crawler"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func acquireTestStatus(t *testing.T, registry *pipelineStatusRegistry, sourceID uint64, url string) *pipelineStatusAttempt {
	t.Helper()
	attempt := registry.Acquire(cdb.Source{ID: sourceID, URL: url})
	if attempt == nil || attempt.Status() == nil {
		t.Fatal("status allocation returned nil")
	}
	return attempt
}

func assertUniqueReportPipelineIDs(t *testing.T, reports []PipelineStatusReport) {
	t.Helper()
	seen := make(map[uint64]bool, len(reports))
	for _, report := range reports {
		if seen[report.PipelineID] {
			t.Fatalf("duplicate pipeline_id %d in reports: %+v", report.PipelineID, reports)
		}
		seen[report.PipelineID] = true
	}
}

func TestPipelineStatusCachedSlotCollisionRegression(t *testing.T) {
	registry := newPipelineStatusRegistry(8)

	// Scheduler A acquires a slot and completes its collection.
	a1 := acquireTestStatus(t, registry, 1, "https://a1.example/")
	statusA1 := a1.Status()
	statusA1.TotalPages.Store(4)
	statusA1.PipelineRunning.Store(2)
	statusA1.PipelineStage.Store(crowler.PipelineStageCompleted)
	statusA1.Finalized.Store(true)
	statusA1.SetEndTime(time.Now())
	if !registry.Release(a1) {
		t.Fatal("collection A release failed")
	}

	// Scheduler B acquires the available numerical slot.
	b := acquireTestStatus(t, registry, 2, "https://b.example/")
	statusB := b.Status()
	if statusB == statusA1 {
		t.Fatal("B reused A's runtime status object")
	}

	// Scheduler A receives another source. It must not reuse a cached slot
	// that B now owns, even though A's previous attempt used the same slot.
	a2 := acquireTestStatus(t, registry, 3, "https://a2.example/")
	statusA2 := a2.Status()
	if a2.PipelineID() == b.PipelineID() {
		t.Fatalf("concurrent attempts share reserved pipeline ID %d", a2.PipelineID())
	}
	if statusA2 == statusB || statusA2 == statusA1 {
		t.Fatal("new attempt shares a runtime status object")
	}

	statusB.TotalPages.Store(11)
	statusB.SetVDIID("vdi-b")
	statusA2.TotalPages.Store(2)
	statusA2.SetVDIID("vdi-a2")
	if got := statusB.Snapshot(); got.TotalPages != 11 || got.VDIID != "vdi-b" {
		t.Fatalf("B status was overwritten by concurrent A attempt: %+v", got)
	}
	if got := statusA2.Snapshot(); got.TotalPages != 2 || got.VDIID != "vdi-a2" {
		t.Fatalf("A2 status was overwritten by B attempt: %+v", got)
	}
	if registry.ActiveCount() != 2 {
		t.Fatalf("active attempts = %d, want 2", registry.ActiveCount())
	}
	if !registry.Release(a2) || !registry.Release(b) {
		t.Fatal("active attempt release failed")
	}
	if registry.Release(a1) {
		t.Fatal("stale A release was accepted after ownership ended")
	}
}

func TestPipelineStatusRegistryExpansionPreservesPointers(t *testing.T) {
	registry := newPipelineStatusRegistry(4)
	pinned := acquireTestStatus(t, registry, 1, "https://pinned.example/")
	pinnedStatus := pinned.Status()
	pinnedStatus.SetVDIID("vdi-pinned")
	pinnedStatus.TotalPages.Store(7)

	for i := 0; i < 64; i++ {
		attempt := acquireTestStatus(t, registry, uint64(100+i), fmt.Sprintf("https://expand-%d.example/", i))
		attempt.Status().TotalPages.Store(int32(i))
		attempt.Status().PipelineRunning.Store(2)
		attempt.Status().PipelineStage.Store(crowler.PipelineStageCompleted)
		if !registry.Release(attempt) {
			t.Fatalf("expansion attempt %d release failed", i)
		}
	}
	if registry.Len() > registry.maxRetained+registry.ActiveCount() {
		t.Fatalf("registry grew without bound: len=%d active=%d retainedMax=%d",
			registry.Len(), registry.ActiveCount(), registry.maxRetained)
	}
	if pinned.Status() != pinnedStatus {
		t.Fatal("active status pointer was replaced during registry growth")
	}
	pinnedStatus.SetVDIID("vdi-pinned-updated")
	pinnedStatus.TotalPages.Store(77)
	pinnedStatus.TotalErrors.Store(3)
	var found bool
	for _, report := range pipelineStatusJSON(registry) {
		if report.SourceID == 1 {
			found = true
			if report.TotalPages != 77 || report.TotalErrors != 3 || report.VDIID != "vdi-pinned-updated" {
				t.Fatalf("pinned report did not observe pointer updates: %+v", report)
			}
		}
	}
	if !found {
		t.Fatal("pinned active attempt missing from reports after expansion")
	}
	if !registry.Release(pinned) {
		t.Fatal("pinned release failed")
	}
}

func TestPipelineStatusReportingIsConcurrentAndReadOnly(t *testing.T) {
	oldConfig := config
	t.Cleanup(func() { config = oldConfig })
	configMutex.Lock()
	config.Prometheus.Enabled = false
	configMutex.Unlock()

	registry := newPipelineStatusRegistry(16)
	active := acquireTestStatus(t, registry, 1, "https://active.example/")
	activeStatus := active.Status()
	activeStatus.SetVDIID("vdi-active")
	activeStatus.TotalPages.Store(5)
	activeStatus.TotalLinks.Store(9)

	terminalNotFinalized := acquireTestStatus(t, registry, 2, "https://terminal.example/")
	terminalStatus := terminalNotFinalized.Status()
	terminalStatus.PipelineRunning.Store(2)
	terminalStatus.PipelineStage.Store(crowler.PipelineStageCompleted)
	terminalStatus.TotalPages.Store(12)

	start := make(chan struct{})
	var wg sync.WaitGroup
	const iterations = 40

	wg.Add(4)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			attempt := registry.Acquire(cdb.Source{
				ID:  uint64(1000 + i),
				URL: fmt.Sprintf("https://work-%d.example/", i),
			})
			if attempt == nil || attempt.Status() == nil {
				t.Errorf("status allocation returned nil")
				return
			}
			status := attempt.Status()
			status.TotalPages.Store(int32(i))
			status.SetVDIID(fmt.Sprintf("vdi-%d", i))
			status.PipelineRunning.Store(2)
			status.PipelineStage.Store(crowler.PipelineStageCompleted)
			registry.Release(attempt)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			logStatus(registry)
			_ = pipelineStatusJSON(registry)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			reports := pipelineStatusJSON(registry)
			for _, report := range reports {
				if report.PipelineID == 0 {
					_ = report.CollectionState
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iterations; i++ {
			activeStatus.TotalPages.Add(1)
			activeStatus.SetLastWait(float64(i))
			activeStatus.SetLastDelay(float64(i) / 2)
			activeStatus.SetVDISID(fmt.Sprintf("session-%d", i))
			_ = activeStatus.Snapshot()
		}
	}()
	close(start)
	wg.Wait()

	if got := activeStatus.Snapshot(); got.PipelineRunning != 1 || got.Finalized || got.Quarantined {
		t.Fatalf("reporting mutated active attempt: %+v", got)
	}
	if got := terminalStatus.Snapshot(); got.PipelineRunning != 2 || got.Finalized || got.Quarantined {
		t.Fatalf("reporting mutated terminal-not-finalized attempt: %+v", got)
	}
	if registry.ActiveCount() != 2 {
		t.Fatalf("active attempts after reporting = %d, want 2", registry.ActiveCount())
	}
	if registry.Len() > registry.maxRetained+registry.ActiveCount() {
		t.Fatalf("registry not bounded: len=%d active=%d", registry.Len(), registry.ActiveCount())
	}
	reports := pipelineStatusJSON(registry)
	if len(reports) == 0 {
		t.Fatal("no reports returned")
	}
	assertUniqueReportPipelineIDs(t, reports)
	if !registry.Release(active) || !registry.Release(terminalNotFinalized) {
		t.Fatal("attempt release failed after concurrent reporting")
	}
}

func TestPipelineStatusStaleOwnerCannotAffectNewAttempt(t *testing.T) {
	registry := newPipelineStatusRegistry(8)
	a := acquireTestStatus(t, registry, 1, "https://old.example/")
	numericID := a.PipelineID()
	statusA := a.Status()
	statusA.TotalPages.Store(5)
	statusA.SetLastError("attempt A done")
	statusA.PipelineRunning.Store(2)
	statusA.Finalized.Store(true)
	if !registry.Release(a) {
		t.Fatal("attempt A release failed")
	}

	b := acquireTestStatus(t, registry, 2, "https://new.example/")
	if b.PipelineID() != numericID {
		t.Fatalf("expected numeric pipeline ID reuse for stale-owner test: got %d want %d", b.PipelineID(), numericID)
	}
	statusB := b.Status()
	if statusB == statusA {
		t.Fatal("new attempt reused old runtime status object")
	}
	statusB.TotalPages.Store(11)
	statusB.SetLastError("attempt B active")
	statusB.SetVDIID("vdi-b")
	statusB.PipelineRunning.Store(1)

	// Delayed updates and a stale release associated with attempt A.
	statusA.TotalPages.Store(999)
	statusA.SetLastError("late attempt A")
	statusA.SetVDIID("late-vdi")
	statusA.PipelineRunning.Store(3)
	if registry.Release(a) {
		t.Fatal("stale release for attempt A was accepted")
	}

	gotB := statusB.Snapshot()
	if gotB.SourceID != 2 || gotB.Source != "https://new.example/" || gotB.TotalPages != 11 ||
		gotB.LastError != "attempt B active" || gotB.VDIID != "vdi-b" || gotB.PipelineRunning != 1 {
		t.Fatalf("attempt B affected by stale attempt A: %+v", gotB)
	}
	reports := pipelineStatusJSON(registry)
	assertUniqueReportPipelineIDs(t, reports)
	for _, report := range reports {
		if report.SourceID != 2 || report.TotalPages != 11 {
			t.Fatalf("stale retained A report still visible after ID reuse: %+v", reports)
		}
	}
	if registry.ActiveCount() != 1 {
		t.Fatalf("active attempts = %d, want 1", registry.ActiveCount())
	}
	if !registry.Release(b) {
		t.Fatal("attempt B release failed")
	}
}

func TestPipelineStatusQuarantinedAttemptIsolation(t *testing.T) {
	registry := newPipelineStatusRegistry(4)
	q := acquireTestStatus(t, registry, 43, "https://quarantine.example/")
	statusQ := q.Status()
	statusQ.PipelineRunning.Store(3)
	statusQ.PipelineStage.Store(crowler.PipelineStageQuarantined)
	statusQ.Quarantined.Store(true)
	statusQ.Finalized.Store(false)
	statusQ.SetVDIID("vdi-1")
	if !registry.Release(q) {
		t.Fatal("quarantined attempt release failed")
	}

	reports := pipelineStatusJSON(registry)
	if len(reports) != 1 || reports[0].CollectionState != "VDI quarantined (offline)" {
		t.Fatalf("quarantined report = %+v", reports)
	}
	newAttempt := acquireTestStatus(t, registry, 44, "https://fresh.example/")
	if newAttempt.Status() == statusQ {
		t.Fatal("new attempt overwrote quarantined status object")
	}
	statusQ.TotalErrors.Store(5)
	statusQ.SetLastError("late quarantined worker")
	gotNew := newAttempt.Status().Snapshot()
	if gotNew.SourceID != 44 || gotNew.TotalErrors != 0 || gotNew.LastError != "" {
		t.Fatalf("quarantined worker update leaked into new attempt: %+v", gotNew)
	}
	if !registry.Release(newAttempt) {
		t.Fatal("new attempt release failed")
	}
	// The quarantined report remains retained within the bounded history.
	var quarantineVisible bool
	for _, report := range pipelineStatusJSON(registry) {
		if report.SourceID == 43 && report.PipelineStage == crowler.PipelineStageStr(crowler.PipelineStageQuarantined) {
			quarantineVisible = true
		}
	}
	if !quarantineVisible {
		t.Fatal("quarantined status report disappeared immediately")
	}
	if statusQ.Quarantined.Load() != true || statusQ.Finalized.Load() != false {
		t.Fatalf("quarantined flags changed: quarantined=%v finalized=%v",
			statusQ.Quarantined.Load(), statusQ.Finalized.Load())
	}
}

func TestDeleteMetricsForDoesNotDeleteNewerAttemptMetrics(t *testing.T) {
	deletes := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			select {
			case deletes <- r.URL.Path:
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}

	oldConfig := config
	t.Cleanup(func() { config = oldConfig })
	oldRegistry := getSysPipelineStatus()
	registry := newPipelineStatusRegistry(8)
	setSysPipelineStatus(registry)
	t.Cleanup(func() { setSysPipelineStatus(oldRegistry) })
	configMutex.Lock()
	config.Prometheus.Enabled = true
	config.Prometheus.Host = host
	config.Prometheus.Port = port
	configMutex.Unlock()

	oldAttempt := acquireTestStatus(t, registry, 1, "https://old-metrics.example/")
	oldStatus := oldAttempt.Status()
	oldStatus.PipelineRunning.Store(3)
	oldStatus.PipelineStage.Store(crowler.PipelineStageFailed)
	if !registry.Release(oldAttempt) {
		t.Fatal("old attempt release failed")
	}
	newAttempt := acquireTestStatus(t, registry, 2, "https://new-metrics.example/")
	if newAttempt.PipelineID() != oldAttempt.PipelineID() {
		t.Fatalf("expected numeric pipeline ID reuse, got %d vs %d",
			newAttempt.PipelineID(), oldAttempt.PipelineID())
	}

	// Delayed cleanup for the old attempt while the newer attempt with the
	// same numerical pipeline ID is active must not delete the job.
	deleteMetricsFor(oldStatus)
	select {
	case path := <-deletes:
		t.Fatalf("delayed old attempt deleted active newer metrics: %s", path)
	default:
	}

	if !registry.Release(newAttempt) {
		t.Fatal("new attempt release failed")
	}
	// Now no attempt is active; cleanup for the old attempt is allowed.
	deleteMetricsFor(oldStatus)
	select {
	case <-deletes:
	case <-time.After(2 * time.Second):
		t.Fatal("idle metric cleanup did not reach Pushgateway")
	}
}

func TestMetricsNetworkOperationsDoNotBlockStatusAcquisition(t *testing.T) {
	pushStarted := make(chan struct{})
	pushRelease := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			once.Do(func() { close(pushStarted) })
			<-pushRelease
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig := config
	t.Cleanup(func() { config = oldConfig })
	configMutex.Lock()
	config.Prometheus.Enabled = true
	config.Prometheus.Host = host
	config.Prometheus.Port = port
	configMutex.Unlock()

	registry := newPipelineStatusRegistry(8)
	first := acquireTestStatus(t, registry, 1, "https://metrics-block.example/")
	pushDone := make(chan struct{})
	go func() {
		defer close(pushDone)
		updateMetricsForRegistry(registry, first.Status(), first.Status().Snapshot())
	}()
	select {
	case <-pushStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("metrics push did not start")
	}
	acquired := make(chan *pipelineStatusAttempt, 1)
	go func() {
		acquired <- registry.Acquire(cdb.Source{ID: 2, URL: "https://second.example/"})
	}()
	var second *pipelineStatusAttempt
	select {
	case second = <-acquired:
	case <-time.After(time.Second):
		t.Fatal("status acquisition blocked behind in-flight metrics push")
	}
	if second == nil || second.Status() == nil {
		t.Fatal("second status allocation failed")
	}
	close(pushRelease)
	select {
	case <-pushDone:
	case <-time.After(2 * time.Second):
		t.Fatal("metrics push did not finish after release")
	}
	registry.Release(first)
	registry.Release(second)
}

func TestStaleMetricsSnapshotCannotPushForNewAttempt(t *testing.T) {
	pushes := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == http.MethodPost {
			pushes <- r.Method + " " + r.URL.Path
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	oldConfig := config
	t.Cleanup(func() { config = oldConfig })
	configMutex.Lock()
	config.Prometheus.Enabled = true
	config.Prometheus.Host = host
	config.Prometheus.Port = port
	configMutex.Unlock()

	registry := newPipelineStatusRegistry(8)
	oldAttempt := acquireTestStatus(t, registry, 1, "https://stale-metrics.example/")
	oldStatus := oldAttempt.Status()
	oldStatus.PipelineRunning.Store(2)
	oldStatus.PipelineStage.Store(crowler.PipelineStageCompleted)
	if !registry.Release(oldAttempt) {
		t.Fatal("old attempt release failed")
	}
	newAttempt := acquireTestStatus(t, registry, 2, "https://new-metrics.example/")
	if newAttempt.PipelineID() != oldAttempt.PipelineID() {
		t.Fatalf("expected numeric ID reuse, got %d vs %d",
			newAttempt.PipelineID(), oldAttempt.PipelineID())
	}
	// Simulate a stale reporting snapshot still carrying the old owner's
	// active state and pointer after the numeric ID was reused.
	oldStatus.PipelineRunning.Store(1)
	oldStatus.TotalPages.Store(99)
	updateMetricsForRegistry(registry, oldStatus, oldStatus.Snapshot())
	select {
	case push := <-pushes:
		t.Fatalf("stale old owner pushed metrics for reused pipeline ID: %s", push)
	default:
	}
	updateMetricsForRegistry(registry, newAttempt.Status(), newAttempt.Status().Snapshot())
	select {
	case <-pushes:
	case <-time.After(2 * time.Second):
		t.Fatal("active newer attempt metrics push missing")
	}
	registry.Release(newAttempt)
}

func TestPipelineStatusFailurePathsReleaseOwnership(t *testing.T) {
	oldCrawl := crawlWebsiteForStart
	t.Cleanup(func() { crawlWebsiteForStart = oldCrawl })

	t.Run("context cancellation during VDI acquisition", func(t *testing.T) {
		pool := newLifecycleMainPool(t, "vdi-1")
		held, _, err := pool.AcquireContext(context.Background(), "vdi-1")
		if err != nil {
			t.Fatalf("hold slot: %v", err)
		}
		defer func() { _ = held.Release() }()
		wb := newLifecycleMainWorkBlock(pool, "vdi-1")
		parent, cancel := context.WithCancel(context.Background())
		cancel()
		wb.ctx = parent
		coordinator := &lifecycleTestCoordinator{
			sourceID: 42, attemptID: "attempt-cancelled", lease: time.Now().Add(time.Hour),
		}
		source := claimedSource{Source: cdb.Source{ID: 42, URL: "https://cancel.example/"}, Handoff: coordinator}
		attempt := wb.PipelineStatus.Acquire(source.Source)
		status := attempt.Status()
		var wg sync.WaitGroup
		startCrawling(wb, &wg, source, status, nil)
		waitWG(t, &wg, 2*time.Second)
		if !status.Finalized.Load() || status.PipelineRunning.Load() != 3 || status.GetLastError() == "" {
			t.Fatalf("cancelled acquisition status = %+v", status.Snapshot())
		}
		coordinator.mu.Lock()
		reports := append([]cdb.SourceCrawlTerminalOutcome(nil), coordinator.reports...)
		coordinator.mu.Unlock()
		if len(reports) != 1 || reports[0] != cdb.SourceCrawlOutcomeCancelled {
			t.Fatalf("terminal reports = %v, want cancelled", reports)
		}
		if !wb.PipelineStatus.Release(attempt) {
			t.Fatal("failed attempt ownership was not releasable")
		}
		if wb.PipelineStatus.Release(attempt) {
			t.Fatal("duplicate release accepted")
		}
	})

	t.Run("crawl failure disposition", func(t *testing.T) {
		pool := newLifecycleMainPool(t, "vdi-1")
		wb := newLifecycleMainWorkBlock(pool, "vdi-1")
		coordinator := &lifecycleTestCoordinator{
			sourceID: 43, attemptID: "attempt-fail", lease: time.Now().Add(time.Hour),
		}
		source := claimedSource{Source: cdb.Source{ID: 43, URL: "https://fail.example/"}, Handoff: coordinator}
		attempt := wb.PipelineStatus.Acquire(source.Source)
		status := attempt.Status()
		crawlErr := errors.New("browser startup failed")
		crawlWebsiteForStart = func(args *crowler.Pars, _ vdi.SeleniumInstance, _ chan<- vdi.SeleniumInstance) error {
			if args.VDILease != nil {
				if err := args.VDILease.Release(); err != nil {
					return err
				}
			}
			disp := vdi.LeaseDisposition{}
			if args.VDILease != nil {
				disp = vdi.LeaseDisposition{
					SlotIndex: args.VDILease.Index, VDIName: args.VDILease.VDIName,
					LeaseID: args.VDILease.LeaseID(), Released: true, TerminationVerified: true,
				}
			}
			if args.Completion != nil {
				args.Completion <- crowler.CrawlCompletion{Err: crawlErr, VDI: disp, Time: time.Now()}
			}
			return crawlErr
		}
		var wg sync.WaitGroup
		startCrawling(wb, &wg, source, status, nil)
		waitWG(t, &wg, 2*time.Second)
		if !status.Finalized.Load() || status.PipelineRunning.Load() != 3 ||
			!strings.Contains(status.GetLastError(), "browser startup failed") {
			t.Fatalf("crawl failure status = %+v", status.Snapshot())
		}
		if !wb.PipelineStatus.Release(attempt) {
			t.Fatal("failed crawl attempt release failed")
		}
		if wb.PipelineStatus.ActiveCount() != 0 {
			t.Fatalf("active attempts after release = %d", wb.PipelineStatus.ActiveCount())
		}
	})

	t.Run("recovered panic quarantines status and lease", func(t *testing.T) {
		pool := newLifecycleMainPool(t, "vdi-1")
		wb := newLifecycleMainWorkBlock(pool, "vdi-1")
		coordinator := &lifecycleTestCoordinator{
			sourceID: 44, attemptID: "attempt-panic", lease: time.Now().Add(time.Hour),
		}
		source := claimedSource{Source: cdb.Source{ID: 44, URL: "https://panic.example/"}, Handoff: coordinator}
		attempt := wb.PipelineStatus.Acquire(source.Source)
		status := attempt.Status()
		crawlWebsiteForStart = func(*crowler.Pars, vdi.SeleniumInstance, chan<- vdi.SeleniumInstance) error {
			panic("simulated browser panic")
		}
		var wg sync.WaitGroup
		startCrawling(wb, &wg, source, status, nil)
		waitWG(t, &wg, 2*time.Second)
		if !status.Quarantined.Load() || status.Finalized.Load() || status.PipelineRunning.Load() != 3 {
			t.Fatalf("panic status = %+v", status.Snapshot())
		}
		if pool.Stats().Quarantined != 1 {
			t.Fatalf("panic lease not quarantined: %+v", pool.Stats())
		}
		if !wb.PipelineStatus.Release(attempt) {
			t.Fatal("quarantined panic attempt release failed")
		}
		reports := pipelineStatusJSON(wb.PipelineStatus)
		if len(reports) != 1 || reports[0].CollectionState != "VDI quarantined (offline)" {
			t.Fatalf("quarantined panic report = %+v", reports)
		}
	})

	t.Run("missing completion disposition quarantines", func(t *testing.T) {
		pool := newLifecycleMainPool(t, "vdi-1")
		wb := newLifecycleMainWorkBlock(pool, "vdi-1")
		coordinator := &lifecycleTestCoordinator{
			sourceID: 45, attemptID: "attempt-missing", lease: time.Now().Add(time.Hour),
		}
		source := claimedSource{Source: cdb.Source{ID: 45, URL: "https://missing.example/"}, Handoff: coordinator}
		attempt := wb.PipelineStatus.Acquire(source.Source)
		status := attempt.Status()
		crawlWebsiteForStart = func(*crowler.Pars, vdi.SeleniumInstance, chan<- vdi.SeleniumInstance) error {
			return nil
		}
		var wg sync.WaitGroup
		startCrawling(wb, &wg, source, status, nil)
		waitWG(t, &wg, 2*time.Second)
		if !status.Quarantined.Load() || status.Finalized.Load() ||
			!strings.Contains(status.GetLastError(), "finalizer did not report") {
			t.Fatalf("missing disposition status = %+v", status.Snapshot())
		}
		if pool.Stats().Quarantined != 1 {
			t.Fatalf("missing disposition lease not quarantined: %+v", pool.Stats())
		}
		if !wb.PipelineStatus.Release(attempt) {
			t.Fatal("missing disposition attempt release failed")
		}
	})
}

func TestPipelineStatusHighConcurrencyAndRepeatedBatches(t *testing.T) {
	oldConfig := config
	t.Cleanup(func() { config = oldConfig })
	configMutex.Lock()
	config.Prometheus.Enabled = false
	configMutex.Unlock()

	registry := newPipelineStatusRegistry(32)
	const workers = 8
	const attemptsPerWorker = 50

	var activeMu sync.Mutex
	activeIDs := make(map[uint64]bool)
	activePointers := make(map[*crowler.Status]bool)
	var acquired atomic.Int64
	var released atomic.Int64
	var wg sync.WaitGroup
	for workerID := 0; workerID < workers; workerID++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < attemptsPerWorker; i++ {
				sourceID := uint64(workerID*1000 + i)
				attempt := registry.Acquire(cdb.Source{
					ID:  sourceID,
					URL: fmt.Sprintf("https://concurrent-%d.example/", sourceID),
				})
				acquired.Add(1)
				activeMu.Lock()
				if activeIDs[attempt.PipelineID()] {
					activeMu.Unlock()
					t.Errorf("pipeline ID %d simultaneously owned", attempt.PipelineID())
					return
				}
				if activePointers[attempt.Status()] {
					activeMu.Unlock()
					t.Errorf("status pointer simultaneously owned")
					return
				}
				activeIDs[attempt.PipelineID()] = true
				activePointers[attempt.Status()] = true
				activeMu.Unlock()

				attempt.Status().TotalPages.Store(int32(i))
				attempt.Status().SetLastError("")
				_ = pipelineStatusJSON(registry)
				attempt.Status().PipelineRunning.Store(2)
				attempt.Status().PipelineStage.Store(crowler.PipelineStageCompleted)
				// Remove from the test's active set before releasing ownership
				// so a concurrently acquired reused ID is not flagged as a
				// simultaneous owner.
				activeMu.Lock()
				delete(activeIDs, attempt.PipelineID())
				delete(activePointers, attempt.Status())
				activeMu.Unlock()
				if !registry.Release(attempt) {
					t.Errorf("release failed for source %d", sourceID)
					return
				}
				released.Add(1)
			}
		}(workerID)
	}
	wg.Wait()
	if acquired.Load() != released.Load() || registry.ActiveCount() != 0 {
		t.Fatalf("ownership leak: acquired=%d released=%d active=%d",
			acquired.Load(), released.Load(), registry.ActiveCount())
	}
	if registry.Len() > registry.maxRetained {
		t.Fatalf("retained registry entries = %d, want <= %d", registry.Len(), registry.maxRetained)
	}
	// Reusing the same registry for another batch remains bounded/functional.
	next := acquireTestStatus(t, registry, 9999, "https://next-batch.example/")
	if registry.Release(next) != true {
		t.Fatal("next batch attempt release failed")
	}
	if len(pipelineStatusJSON(registry)) == 0 {
		t.Fatal("terminal report missing after repeated batches")
	}
}
