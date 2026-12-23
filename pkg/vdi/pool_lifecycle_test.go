package vdi

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
)

func waitForPoolCondition(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition was not satisfied before the bounded test timeout")
}

func TestPoolLeaseLifecycleAndGeneration(t *testing.T) {
	pool := newTestPool(t, "alpha")
	lease1, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	if lease1.State() != SlotStateLeased {
		t.Fatalf("state = %s, want leased", lease1.State())
	}
	stats := pool.Stats()
	if stats.Available != 0 || stats.Leased != 1 || stats.Acquired != 1 {
		t.Fatalf("stats after acquire = %+v", stats)
	}
	if err := lease1.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if err := lease1.Release(); err != nil {
		t.Fatalf("second Release must be idempotent: %v", err)
	}
	if lease1.State() != SlotStateAvailable || pool.Available() != 1 {
		t.Fatalf("state after release = %s available=%d", lease1.State(), pool.Available())
	}

	lease2, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("reacquire: %v", err)
	}
	defer func() { _ = lease2.Release() }()
	if lease2.Index != lease1.Index || lease2.LeaseID() == lease1.LeaseID() {
		t.Fatalf("reacquire lease identity = %q/%q, want new generation on same slot", lease1.LeaseID(), lease2.LeaseID())
	}
	stats = pool.Stats()
	if stats.Acquired != 2 || stats.Released != 1 || stats.Leased != 1 {
		t.Fatalf("stats after reacquire = %+v", stats)
	}
}

func TestPoolQuarantineRequiresVerifiedRecoveryAndRejectsStaleOwner(t *testing.T) {
	pool := newTestPool(t, "alpha")
	lease1, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	lease1.SetContextMetadata("session-1", 42, "attempt-1")
	if err := lease1.Quarantine("old browser command unsettled"); err != nil {
		t.Fatalf("Quarantine: %v", err)
	}
	if lease1.State() != SlotStateQuarantined || pool.Available() != 0 {
		t.Fatalf("state=%s available=%d, want quarantined/0", lease1.State(), pool.Available())
	}
	rec, ok := pool.QuarantineInfo(lease1.Index)
	if !ok || rec.Reason != "old browser command unsettled" || rec.SourceID != 42 || rec.AttemptID != "attempt-1" || rec.SessionID != "session-1" {
		t.Fatalf("quarantine record = %+v ok=%v", rec, ok)
	}
	if err := lease1.Release(); !errors.Is(err, ErrLeaseQuarantined) {
		t.Fatalf("Release on quarantined lease = %v, want ErrLeaseQuarantined", err)
	}
	if err := pool.RecoverLease(lease1, false); !errors.Is(err, ErrVDITerminationUnverified) {
		t.Fatalf("unverified Recover = %v, want ErrVDITerminationUnverified", err)
	}
	if lease1.State() != SlotStateQuarantined {
		t.Fatalf("unverified recovery changed state to %s", lease1.State())
	}

	// A new acquisition must fail promptly with a typed all-quarantined error.
	start := time.Now()
	if _, _, err := pool.AcquireContext(context.Background(), "alpha"); !errors.Is(err, ErrAllVDIsQuarantined) {
		t.Fatalf("acquire all quarantined = %v, want ErrAllVDIsQuarantined", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("all-quarantined acquisition waited %v instead of returning promptly", elapsed)
	}

	if err := lease1.Recover(true); err != nil {
		t.Fatalf("verified Recover: %v", err)
	}
	if lease1.State() != SlotStateAvailable || pool.Available() != 1 {
		t.Fatalf("state after recovery = %s available=%d", lease1.State(), pool.Available())
	}
	if err := lease1.Release(); err != nil {
		t.Fatalf("idempotent Release after recovery: %v", err)
	}

	lease2, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("acquire after recovery: %v", err)
	}
	// A stale old lease must not touch the new owner.
	if err := lease1.Release(); err != nil {
		t.Fatalf("stale lease Release should be idempotent no-op: %v", err)
	}
	if lease2.State() != SlotStateLeased || pool.Available() != 0 {
		t.Fatalf("stale lease affected new owner: state=%s available=%d", lease2.State(), pool.Available())
	}
	if err := lease2.Release(); err != nil {
		t.Fatalf("lease2 Release: %v", err)
	}
	stats := pool.Stats()
	if stats.QuarantinedTotal != 1 || stats.Recovered != 1 {
		t.Fatalf("lifecycle stats = %+v", stats)
	}
}

func TestPoolStartRecoveryWaitsForOutstandingCompletion(t *testing.T) {
	pool := newTestPool(t, "alpha")
	lease, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	if err := lease.Quarantine("navigation unsettled"); err != nil {
		t.Fatalf("Quarantine: %v", err)
	}
	done := make(chan struct{})
	var calls atomic.Int32
	if err := lease.StartRecovery(done, func() bool {
		calls.Add(1)
		return true
	}, time.Second); err != nil {
		t.Fatalf("StartRecovery: %v", err)
	}
	if lease.State() != SlotStateRecovering {
		t.Fatalf("state = %s, want recovering", lease.State())
	}
	if err := lease.StartRecovery(done, func() bool { return true }, time.Second); err == nil {
		t.Fatal("second concurrent recovery was accepted")
	}
	if calls.Load() != 0 {
		t.Fatal("termination ran before the outstanding operation completed")
	}
	close(done)
	waitForPoolCondition(t, time.Second, func() bool {
		return lease.State() == SlotStateAvailable && pool.Available() == 1
	})
	if calls.Load() != 1 {
		t.Fatalf("termination calls = %d, want 1", calls.Load())
	}
	if pool.Stats().Recovered != 1 {
		t.Fatalf("recovered count = %d, want 1", pool.Stats().Recovered)
	}
}

func TestPoolRecoveryTimeoutLeavesSlotQuarantined(t *testing.T) {
	pool := newTestPool(t, "alpha")
	lease, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	if err := lease.Quarantine("permanently unsettled"); err != nil {
		t.Fatalf("Quarantine: %v", err)
	}
	neverDone := make(chan struct{})
	var calls atomic.Int32
	if err := lease.StartRecovery(neverDone, func() bool {
		calls.Add(1)
		return true
	}, 25*time.Millisecond); err != nil {
		t.Fatalf("StartRecovery: %v", err)
	}
	waitForPoolCondition(t, time.Second, func() bool {
		return lease.State() == SlotStateQuarantined &&
			func() bool {
				rec, ok := pool.QuarantineInfo(lease.Index)
				return ok && rec.RecoveryFailureReason != ""
			}()
	})
	if calls.Load() != 0 {
		t.Fatal("termination ran although the outstanding operation never completed")
	}
	if pool.Available() != 0 {
		t.Fatalf("slot became available after failed recovery: %d", pool.Available())
	}
	if _, _, err := pool.AcquireContext(context.Background(), "alpha"); !errors.Is(err, ErrAllVDIsQuarantined) {
		t.Fatalf("acquire after failed recovery = %v, want ErrAllVDIsQuarantined", err)
	}
}

func TestPoolAcquireContextFailureClassificationsAndTimeout(t *testing.T) {
	t.Run("no matching configured VDI", func(t *testing.T) {
		pool := newTestPool(t, "alpha")
		if _, _, err := pool.AcquireContext(context.Background(), "missing"); !errors.Is(err, ErrNoEligibleVDI) {
			t.Fatalf("err = %v, want ErrNoEligibleVDI", err)
		}
	})

	t.Run("all eligible busy waits until bounded context expires", func(t *testing.T) {
		pool := newTestPool(t, "alpha")
		lease, _, err := pool.AcquireContext(context.Background(), "alpha")
		if err != nil {
			t.Fatalf("first acquire: %v", err)
		}
		defer func() { _ = lease.Release() }()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		defer cancel()
		_, _, err = pool.AcquireContext(ctx, "alpha")
		if !errors.Is(err, ErrAllVDIsBusy) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want ErrAllVDIsBusy + DeadlineExceeded", err)
		}
		if pool.Stats().AcquireTimeouts != 1 {
			t.Fatalf("acquisition timeouts = %d, want 1", pool.Stats().AcquireTimeouts)
		}
	})

	t.Run("unconfigured endpoint", func(t *testing.T) {
		pool := newTestPool(t, "alpha")
		pool.mu.Lock()
		pool.slot[0].Config.Host = ""
		pool.mu.Unlock()
		if _, _, err := pool.AcquireContext(context.Background(), "alpha"); !errors.Is(err, ErrVDIEndpointUnavailable) {
			t.Fatalf("err = %v, want ErrVDIEndpointUnavailable", err)
		}
	})
}

func TestPoolCompatibilityReleaseCannotReleaseLaterOwner(t *testing.T) {
	pool := newTestPool(t, "alpha")
	index, _, err := pool.Acquire("alpha")
	if err != nil {
		t.Fatalf("compatibility Acquire: %v", err)
	}
	pool.Release(index, "alpha")
	if pool.Available() != 1 {
		t.Fatalf("available after compatibility release = %d, want 1", pool.Available())
	}
	lease, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext after compatibility release: %v", err)
	}
	// Delayed old compatibility release must not touch the new AcquireContext lease.
	pool.Release(index, "alpha")
	if lease.State() != SlotStateLeased || pool.Available() != 0 {
		t.Fatalf("stale compatibility release affected new lease: state=%s available=%d", lease.State(), pool.Available())
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("lease Release: %v", err)
	}
	if pool.Available() != 1 {
		t.Fatalf("available after lease release = %d, want 1", pool.Available())
	}
}

func TestPoolRemoveRefusesIndexShiftWithActiveOwnership(t *testing.T) {
	pool := newTestPool(t, "alpha", "beta")
	lease, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	pool.Remove(0)
	if pool.Size() != 2 {
		t.Fatalf("pool size after refused removal = %d, want 2", pool.Size())
	}
	if err := lease.Release(); err != nil {
		t.Fatalf("Release: %v", err)
	}
	pool.Remove(0)
	if pool.Size() != 1 {
		t.Fatalf("pool size after idle removal = %d, want 1", pool.Size())
	}
	next, instance, err := pool.AcquireContext(context.Background(), "beta")
	if err != nil {
		t.Fatalf("acquire remaining slot: %v", err)
	}
	if next.Index != 0 || instance.Config.Name != "beta" {
		t.Fatalf("remaining slot = index %d name %q", next.Index, instance.Config.Name)
	}
	_ = next.Release()
}

func TestPoolConcurrentLifecycleAndRecoveryRace(t *testing.T) {
	pool := newTestPool(t, "alpha", "beta", "gamma")
	const workers = 24
	const iterations = 40
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				lease, _, err := pool.AcquireContext(ctx, "alpha,beta,gamma")
				cancel()
				if err != nil {
					// With three slots all transiently quarantined while a
					// recovery is still settling, prompt all-quarantined is a
					// valid bounded outcome; keep exercising the rest of the
					// lifecycle instead of treating it as a test failure.
					if errors.Is(err, ErrAllVDIsQuarantined) {
						continue
					}
					errs <- err
					return
				}
				switch (worker + i) % 4 {
				case 0:
					if err := lease.Quarantine("race test quarantine"); err != nil {
						errs <- err
						return
					}
					done := make(chan struct{})
					close(done)
					if err := lease.StartRecovery(done, func() bool { return true }, time.Second); err != nil {
						errs <- err
						return
					}
					waitForPoolCondition(t, time.Second, func() bool {
						return lease.State() == SlotStateAvailable
					})
				case 1:
					if err := lease.Release(); err != nil {
						errs <- err
						return
					}
					_ = lease.Release()
				default:
					if err := lease.Release(); err != nil {
						errs <- err
						return
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent lifecycle error: %v", err)
	}
	stats := pool.Stats()
	if stats.Available != 3 || stats.Leased != 0 || stats.Quarantined != 0 || stats.Recovering != 0 {
		t.Fatalf("final pool stats = %+v, want all 3 available", stats)
	}
}

// resetDriver is a deterministic fake WebDriver for ResetVDI/DisposeLease.
type resetDriver struct {
	selenium.WebDriver
	currentCalls int
	closeCalls   int
	quitCalls    int
	currentErr   error
	closeErr     error
	quitErr      error
	sessionID    string
}

func (d *resetDriver) CurrentURL() (string, error) {
	d.currentCalls++
	return "https://example.test/", d.currentErr
}
func (d *resetDriver) Close() error { d.closeCalls++; return d.closeErr }
func (d *resetDriver) Quit() error  { d.quitCalls++; return d.quitErr }
func (d *resetDriver) SessionID() string {
	if d.sessionID == "" {
		return "reset-session"
	}
	return d.sessionID
}

type resetTestContext struct {
	mu             sync.Mutex
	wd             WebDriver
	closed         bool
	returned       bool
	verified       bool
	quarantined    bool
	unsettled      bool
	quarantine     string
	instance       SeleniumInstance
	replacement    WebDriver
	replacementErr error
	connectCalls   int
	operationMutex sync.Mutex
}

func (c *resetTestContext) GetWebDriver() *WebDriver { return &c.wd }
func (c *resetTestContext) GetConfig() *cfg.Config   { return &cfg.Config{} }
func (c *resetTestContext) GetSource() *cdb.Source   { return &cdb.Source{ID: 7} }
func (c *resetTestContext) GetVDIClosedFlag() *bool  { return &c.closed }
func (c *resetTestContext) SetVDIClosedFlag(v bool)  { c.closed = v }
func (c *resetTestContext) GetVDIOperationMutex() *sync.Mutex {
	return &c.operationMutex
}
func (c *resetTestContext) GetVDIReturnedFlag() *bool { return &c.returned }
func (c *resetTestContext) SetVDIReturnedFlag(v bool) { c.returned = v }
func (c *resetTestContext) GetVDIInstance() *SeleniumInstance {
	return &c.instance
}
func (c *resetTestContext) GetVDIAbortError() error                  { return nil }
func (c *resetTestContext) VDITerminationVerified() bool             { return c.verified }
func (c *resetTestContext) MarkVDITerminationVerified()              { c.verified = true }
func (c *resetTestContext) ResetVDITerminationVerification()         { c.verified = false }
func (c *resetTestContext) SessionQuarantined() bool                 { return c.quarantined }
func (c *resetTestContext) SessionHasUnsettledRemoteOperation() bool { return c.unsettled }
func (c *resetTestContext) QuarantineSession(reason string) {
	c.quarantined = true
	c.quarantine = reason
}
func (c *resetTestContext) QuarantineUnsettledSession(reason string) {
	c.quarantined = true
	c.unsettled = true
	c.quarantine = reason
}
func (c *resetTestContext) ConnectReplacementVDI(SeleniumInstance, int) (WebDriver, error) {
	c.connectCalls++
	if c.replacementErr != nil {
		return nil, c.replacementErr
	}
	return c.replacement, nil
}

func TestResetVDIRequiresVerifiedTerminationBeforeReplacement(t *testing.T) {
	t.Run("uncertain termination never connects replacement", func(t *testing.T) {
		old := &resetDriver{quitErr: errors.New("transport reset")}
		ctx := &resetTestContext{
			wd:          old,
			replacement: &resetDriver{sessionID: "new-session"},
			instance:    SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1"}},
		}
		err := ResetVDI(ctx, 0)
		if !errors.Is(err, ErrVDITerminationUnverified) {
			t.Fatalf("ResetVDI error = %v, want ErrVDITerminationUnverified", err)
		}
		if ctx.connectCalls != 0 {
			t.Fatalf("replacement connect calls = %d, want 0", ctx.connectCalls)
		}
		if !ctx.unsettled || ctx.quarantine == "" {
			t.Fatalf("uncertain reset was not quarantined: %+v", ctx)
		}
		if ctx.wd != old {
			t.Fatal("old WebDriver pointer was replaced despite unverified termination")
		}
	})

	t.Run("verified termination allows replacement and resets verification", func(t *testing.T) {
		old := &resetDriver{}
		replacement := &resetDriver{sessionID: "new-session"}
		ctx := &resetTestContext{
			wd:          old,
			verified:    true,
			replacement: replacement,
			instance:    SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1"}},
		}
		if err := ResetVDI(ctx, 0); err != nil {
			t.Fatalf("ResetVDI: %v", err)
		}
		if old.closeCalls == 0 || old.quitCalls == 0 {
			t.Fatalf("old session was not terminated: close=%d quit=%d", old.closeCalls, old.quitCalls)
		}
		if ctx.connectCalls != 1 {
			t.Fatalf("replacement connect calls = %d, want 1", ctx.connectCalls)
		}
		if ctx.wd != replacement {
			t.Fatal("replacement WebDriver was not installed")
		}
		if ctx.closed || ctx.returned || ctx.verified {
			t.Fatalf("replacement flags = closed:%v returned:%v verified:%v, want false/false/false", ctx.closed, ctx.returned, ctx.verified)
		}
	})

	t.Run("already quarantined or unsettled issues no commands", func(t *testing.T) {
		for _, fields := range []struct{ quarantined, unsettled bool }{{true, false}, {false, true}} {
			old := &resetDriver{}
			ctx := &resetTestContext{
				wd:          old,
				quarantined: fields.quarantined,
				unsettled:   fields.unsettled,
				replacement: &resetDriver{},
				instance:    SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1"}},
			}
			if err := ResetVDI(ctx, 0); !errors.Is(err, ErrVDITerminationUnverified) {
				t.Fatalf("ResetVDI error = %v, want ErrVDITerminationUnverified", err)
			}
			if old.currentCalls != 0 || old.closeCalls != 0 || old.quitCalls != 0 || ctx.connectCalls != 0 {
				t.Fatalf("quarantined reset issued commands: driver current=%d close=%d quit=%d connect=%d",
					old.currentCalls, old.closeCalls, old.quitCalls, ctx.connectCalls)
			}
		}
	})

	t.Run("connect failure leaves nil driver and quarantines slot", func(t *testing.T) {
		old := &resetDriver{}
		ctx := &resetTestContext{
			wd:             old,
			replacementErr: errors.New("selenium unavailable"),
			instance:       SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1"}},
		}
		if err := ResetVDI(ctx, 0); err == nil {
			t.Fatal("expected replacement connect failure")
		}
		if ctx.wd != nil {
			t.Fatal("failed replacement left old or new WebDriver installed")
		}
		if ctx.closed {
			t.Fatal("failed replacement marked session closed/verified")
		}
		if !ctx.quarantined {
			t.Fatal("failed replacement did not quarantine the VDI session")
		}
	})
}

func TestQuitSeleniumVerifiedRefusesCommandsOnQuarantinedSession(t *testing.T) {
	driver := &resetDriver{}
	ctx := &resetTestContext{
		wd:          driver,
		quarantined: true,
		unsettled:   true,
	}
	if QuitSeleniumVerified(ctx) {
		t.Fatal("quarantined session reported verified termination")
	}
	if driver.currentCalls != 0 || driver.closeCalls != 0 || driver.quitCalls != 0 {
		t.Fatalf("quarantined session received commands: current=%d close=%d quit=%d",
			driver.currentCalls, driver.closeCalls, driver.quitCalls)
	}
}

func TestDisposeLeaseVerifiedReleaseAndUnverifiedQuarantine(t *testing.T) {
	t.Run("verified release", func(t *testing.T) {
		pool := newTestPool(t, "alpha")
		lease, _, err := pool.AcquireContext(context.Background(), "alpha")
		if err != nil {
			t.Fatalf("AcquireContext: %v", err)
		}
		driver := &resetDriver{}
		ctx := &resetTestContext{
			wd:       driver,
			instance: SeleniumInstance{Config: cfg.Selenium{Name: "alpha"}},
		}
		disp := DisposeLease(ctx, &ctx.instance, lease, nil)
		if !disp.Reusable() || !disp.Released || !disp.TerminationVerified {
			t.Fatalf("disposition = %+v, want verified reusable release", disp)
		}
		if pool.Available() != 1 || lease.State() != SlotStateAvailable {
			t.Fatalf("pool after dispose: available=%d state=%s", pool.Available(), lease.State())
		}
		if !ctx.returned {
			t.Fatal("returned flag was not set only after verified release")
		}
	})

	t.Run("unverified quarantine", func(t *testing.T) {
		pool := newTestPool(t, "alpha")
		lease, _, err := pool.AcquireContext(context.Background(), "alpha")
		if err != nil {
			t.Fatalf("AcquireContext: %v", err)
		}
		driver := &resetDriver{quitErr: errors.New("transport reset")}
		ctx := &resetTestContext{
			wd:       driver,
			instance: SeleniumInstance{Config: cfg.Selenium{Name: "alpha"}},
		}
		disp := DisposeLease(ctx, &ctx.instance, lease, nil)
		if !disp.Quarantined || disp.Released || disp.TerminationVerified || !errors.Is(disp.Err, ErrVDITerminationUnverified) {
			t.Fatalf("disposition = %+v, want quarantined", disp)
		}
		if lease.State() != SlotStateQuarantined || pool.Available() != 0 {
			t.Fatalf("pool after unverified dispose: state=%s available=%d", lease.State(), pool.Available())
		}
		if ctx.returned {
			t.Fatal("unverified cleanup set returned flag")
		}
	})
}

func TestDisposeLeaseQuarantinedSessionDoesNotWaitOnOperationMutex(t *testing.T) {
	pool := newTestPool(t, "alpha")
	lease, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	driver := &resetDriver{}
	ctx := &resetTestContext{
		wd:          driver,
		quarantined: true,
		unsettled:   true,
		instance:    SeleniumInstance{Config: cfg.Selenium{Name: "alpha"}},
	}
	// Simulate a worker still holding the VDI operation mutex inside a
	// blocked remote command while the crawl timeout finalizer runs.
	ctx.operationMutex.Lock()
	defer ctx.operationMutex.Unlock()

	done := make(chan LeaseDisposition, 1)
	go func() {
		done <- DisposeLease(ctx, &ctx.instance, lease, nil)
	}()
	select {
	case disp := <-done:
		if !disp.Quarantined || disp.Reusable() {
			t.Fatalf("disposition = %+v, want quarantined non-reusable", disp)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("DisposeLease blocked on the operation mutex for a quarantined session")
	}
	if driver.currentCalls != 0 || driver.closeCalls != 0 || driver.quitCalls != 0 {
		t.Fatalf("quarantined dispose issued commands: current=%d close=%d quit=%d",
			driver.currentCalls, driver.closeCalls, driver.quitCalls)
	}
	if lease.State() != SlotStateQuarantined || pool.Available() != 0 {
		t.Fatalf("lease state=%s available=%d, want quarantined/0", lease.State(), pool.Available())
	}
}

type panicQuitDriver struct {
	resetDriver
	panicQuit bool
}

func (d *panicQuitDriver) Quit() error {
	if d.panicQuit {
		panic("driver quit panic")
	}
	return d.resetDriver.Quit()
}

func TestDisposeLeaseRecoversPanickingDriverAndQuarantines(t *testing.T) {
	pool := newTestPool(t, "alpha")
	lease, _, err := pool.AcquireContext(context.Background(), "alpha")
	if err != nil {
		t.Fatalf("AcquireContext: %v", err)
	}
	driver := &panicQuitDriver{panicQuit: true}
	ctx := &resetTestContext{
		wd:       driver,
		instance: SeleniumInstance{Config: cfg.Selenium{Name: "alpha"}},
	}
	disp := DisposeLease(ctx, &ctx.instance, lease, nil)
	if !disp.Quarantined || disp.Reusable() || disp.TerminationVerified {
		t.Fatalf("disposition = %+v, want quarantined after driver panic", disp)
	}
	if lease.State() != SlotStateQuarantined || pool.Available() != 0 {
		t.Fatalf("lease state=%s available=%d, want quarantined/0", lease.State(), pool.Available())
	}
}
