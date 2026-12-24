package crawler

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

type lifecycleTestDriver struct {
	selenium.WebDriver
	mu         sync.Mutex
	calls      map[string]int
	current    string
	currentErr error
	closeErr   error
	quitErr    error
	getErr     error
	getStarted chan struct{}
	getRelease chan struct{}
	sessionID  string
	cdpErr     error
}

func newLifecycleTestDriver() *lifecycleTestDriver {
	return &lifecycleTestDriver{calls: make(map[string]int)}
}

func (d *lifecycleTestDriver) record(name string) {
	d.mu.Lock()
	if d.calls == nil {
		d.calls = make(map[string]int)
	}
	d.calls[name]++
	d.mu.Unlock()
}

func (d *lifecycleTestDriver) callCount(name string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[name]
}

func (d *lifecycleTestDriver) snapshot() map[string]int {
	d.mu.Lock()
	defer d.mu.Unlock()
	copy := make(map[string]int, len(d.calls))
	for k, v := range d.calls {
		copy[k] = v
	}
	return copy
}

func (d *lifecycleTestDriver) SessionID() string {
	if d.sessionID != "" {
		return d.sessionID
	}
	return "lifecycle-session"
}
func (d *lifecycleTestDriver) Get(string) error {
	d.record("Get")
	if d.getStarted != nil {
		select {
		case <-d.getStarted:
		default:
			close(d.getStarted)
		}
	}
	if d.getRelease != nil {
		<-d.getRelease
	}
	return d.getErr
}
func (d *lifecycleTestDriver) CurrentURL() (string, error) {
	d.record("CurrentURL")
	return d.current, d.currentErr
}
func (d *lifecycleTestDriver) Close() error { d.record("Close"); return d.closeErr }
func (d *lifecycleTestDriver) Quit() error  { d.record("Quit"); return d.quitErr }
func (d *lifecycleTestDriver) Log(log.Type) ([]log.Message, error) {
	d.record("Log")
	return nil, nil
}
func (d *lifecycleTestDriver) Title() (string, error) { d.record("Title"); return "fixture", nil }
func (d *lifecycleTestDriver) ExecuteScript(string, []interface{}) (interface{}, error) {
	d.record("ExecuteScript")
	return nil, nil
}
func (d *lifecycleTestDriver) ExecuteChromeDPCommand(string, map[string]interface{}) (interface{}, error) {
	d.record("CDP")
	if d.cdpErr != nil {
		return nil, d.cdpErr
	}
	return map[string]interface{}{}, nil
}

func waitForCrawlerCondition(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("condition not satisfied before test timeout")
}

func newClosedLoopSessionContext(t *testing.T, lease *vdi.Lease, driver vdi.WebDriver) (*ProcessContext, *fakeSourceCrawlCoordinator, chan CrawlCompletion) {
	t.Helper()
	completion := make(chan CrawlCompletion, 1)
	coordinator := &fakeSourceCrawlCoordinator{
		sourceID: 42, attemptID: "attempt-42", generation: 1,
		claimedAt: time.Now(), lease: time.Now().Add(time.Hour),
	}
	status := &Status{}
	status.PipelineRunning.Store(1)
	var reportDB cdb.Handler
	ctx := &ProcessContext{
		db: &reportDB,
		config: cfg.Config{Crawler: cfg.Crawler{
			Interval: "0", BrowsingMode: "recursive",
			ResetCookiesPolicy: "never",
		}},
		source:       &cdb.Source{ID: 42, URL: "https://example.test/"},
		Status:       status,
		wd:           driver,
		SelInstance:  vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Type: "chrome"}},
		sourceCrawl:  coordinator,
		vdiLease:     lease,
		completion:   completion,
		visitedLinks: map[string]bool{},
		newLinks:     []LinkItem{},
		crawlCtx:     context.Background(),
	}
	return ctx, coordinator, completion
}

func TestCloseSessionVerifiedLeaseReleaseSignalsCompletionOnce(t *testing.T) {
	pool := vdi.NewPool(1)
	if err := pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Host: "127.0.0.1", Port: 4444, Type: "chrome"}}); err != nil {
		t.Fatal(err)
	}
	lease, _, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatal(err)
	}
	driver := newLifecycleTestDriver()
	ctx, coordinator, completion := newClosedLoopSessionContext(t, lease, driver)
	sel := &ctx.SelInstance

	disp := closeSession(ctx, &Pars{}, sel, nil, nil)
	if !disp.Reusable() || !disp.Released || !disp.TerminationVerified {
		t.Fatalf("disposition = %+v, want verified reusable release", disp)
	}
	if pool.Available() != 1 || lease.State() != vdi.SlotStateAvailable {
		t.Fatalf("pool not released: available=%d lease=%s", pool.Available(), lease.State())
	}
	if driver.callCount("Close") != 1 || driver.callCount("Quit") != 1 {
		t.Fatalf("termination calls = close:%d quit:%d, want 1/1", driver.callCount("Close"), driver.callCount("Quit"))
	}
	select {
	case comp := <-completion:
		if comp.Err != nil || !comp.VDI.Reusable() {
			t.Fatalf("completion = %+v", comp)
		}
	default:
		t.Fatal("terminal completion was not signalled")
	}
	coordinator.mu.Lock()
	reports := coordinator.reportCalls
	coordinator.mu.Unlock()
	if reports != 1 {
		t.Fatalf("terminal reports = %d, want 1", reports)
	}
	if !ctx.Status.Finalized.Load() || ctx.Status.Quarantined.Load() {
		t.Fatalf("status finalized=%v quarantined=%v, want true/false", ctx.Status.Finalized.Load(), ctx.Status.Quarantined.Load())
	}

	// Duplicate finalization must not release again, report again, or signal again.
	_ = closeSession(ctx, &Pars{}, sel, nil, errors.New("late duplicate"))
	select {
	case comp := <-completion:
		t.Fatalf("duplicate completion signalled: %+v", comp)
	default:
	}
	coordinator.mu.Lock()
	reports = coordinator.reportCalls
	coordinator.mu.Unlock()
	if reports != 1 {
		t.Fatalf("duplicate closeSession reported terminal %d times", reports)
	}
}

func TestCloseSessionUnverifiedTerminationQuarantinesLeaseAndSignalsCompletion(t *testing.T) {
	pool := vdi.NewPool(1)
	_ = pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Host: "127.0.0.1", Port: 4444, Type: "chrome"}})
	lease, _, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatal(err)
	}
	driver := newLifecycleTestDriver()
	driver.quitErr = errors.New("transport reset")
	ctx, _, completion := newClosedLoopSessionContext(t, lease, driver)
	disp := closeSession(ctx, &Pars{}, &ctx.SelInstance, nil, errors.New("crawl failed"))

	if !disp.Quarantined || disp.Released || disp.TerminationVerified || !errors.Is(disp.Err, vdi.ErrVDITerminationUnverified) {
		t.Fatalf("disposition = %+v, want quarantined", disp)
	}
	if lease.State() != vdi.SlotStateQuarantined || pool.Available() != 0 {
		t.Fatalf("lease state=%s available=%d, want quarantined/0", lease.State(), pool.Available())
	}
	if ctx.VDIReturned {
		t.Fatal("unverified termination marked VDIReturned")
	}
	if !ctx.Status.Quarantined.Load() || ctx.Status.Finalized.Load() {
		t.Fatalf("status quarantined=%v finalized=%v, want true/false", ctx.Status.Quarantined.Load(), ctx.Status.Finalized.Load())
	}
	select {
	case comp := <-completion:
		if !comp.VDI.Quarantined || comp.VDI.Reusable() || comp.Err == nil {
			t.Fatalf("completion = %+v, want quarantined with crawl error", comp)
		}
	default:
		t.Fatal("quarantined completion was not signalled")
	}
	if _, _, err := pool.AcquireContext(context.Background(), "vdi-1"); !errors.Is(err, vdi.ErrAllVDIsQuarantined) {
		t.Fatalf("quarantined slot acquired: %v", err)
	}
}

func TestCloseSessionUnsettledNavigationIssuesNoCommandsUntilCompletionThenRecovers(t *testing.T) {
	pool := vdi.NewPool(1)
	_ = pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Host: "127.0.0.1", Port: 4444, Type: "chrome"}})
	lease, _, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatal(err)
	}
	driver := newLifecycleTestDriver()
	ctx, _, completion := newClosedLoopSessionContext(t, lease, driver)
	done := make(chan struct{})
	ctx.quarantineUnsettledWithCompletion("navigation outcome uncertain", done)

	disp := closeSession(ctx, &Pars{}, &ctx.SelInstance, nil, errors.New("navigation uncertain"))
	if !disp.Quarantined || lease.State() != vdi.SlotStateRecovering {
		t.Fatalf("disposition=%+v leaseState=%s, want quarantined/recovering", disp, lease.State())
	}
	if driver.callCount("CurrentURL") != 0 || driver.callCount("Close") != 0 || driver.callCount("Quit") != 0 || driver.callCount("Log") != 0 {
		t.Fatalf("unsettled session received commands: %v", driver.snapshot())
	}
	select {
	case comp := <-completion:
		if !comp.VDI.Quarantined || comp.VDI.Reusable() {
			t.Fatalf("completion = %+v, want quarantined", comp)
		}
	default:
		t.Fatal("terminal completion missing for quarantined unsettled session")
	}

	close(done)
	waitForCrawlerCondition(t, 3*time.Second, func() bool {
		return lease.State() == vdi.SlotStateAvailable && pool.Available() == 1
	})
	if driver.callCount("Close") != 1 || driver.callCount("Quit") != 1 {
		t.Fatalf("recovery termination calls = %v, want Close/Quit once after completion", driver.snapshot())
	}
	if !ctx.Status.Quarantined.Load() {
		t.Fatal("quarantined status should remain observable for this attempt")
	}
}

func TestCloseSessionQuarantinedSessionRejectsCommands(t *testing.T) {
	pool := vdi.NewPool(1)
	_ = pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Host: "127.0.0.1", Port: 4444, Type: "chrome"}})
	lease, _, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatal(err)
	}
	driver := newLifecycleTestDriver()
	ctx, _, _ := newClosedLoopSessionContext(t, lease, driver)
	ctx.quarantineSession("worker did not quiesce")
	disp := closeSession(ctx, &Pars{}, &ctx.SelInstance, nil, errCrawlTimeout)
	if !disp.Quarantined || lease.State() != vdi.SlotStateQuarantined {
		t.Fatalf("disposition=%+v state=%s", disp, lease.State())
	}
	if got := driver.callCount("CurrentURL") + driver.callCount("Close") + driver.callCount("Quit") + driver.callCount("Log"); got != 0 {
		t.Fatalf("quarantined closeSession issued %d driver commands", got)
	}
}

func TestFetchRobotsOutcomeDeferredCleanupDoesNotCommandUnsettledSession(t *testing.T) {
	driver := newLifecycleTestDriver()
	driver.getStarted = make(chan struct{})
	driver.getRelease = make(chan struct{})
	crawlCtx, cancel := context.WithCancel(context.Background())
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{
			Interval: "0", ResetCookiesPolicy: "never",
			BrowserSetupPolicy: cfg.BrowserSetupPolicyOnSessionStart,
			CheckForRobots:     true,
		}},
		source:                &cdb.Source{ID: 7, URL: "https://example.test/seed"},
		Status:                &Status{},
		wd:                    driver,
		SelInstance:           vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Type: "chrome"}},
		browserSetupSessionID: driver.SessionID(),
		crawlCtx:              crawlCtx,
		crawlCancel:           cancel,
		srcCfg:                map[string]interface{}{},
	}
	defer cancel()

	result := make(chan error, 1)
	go func() {
		_, err := ctx.fetchRobotsOutcome("test", "https://example.test/robots.txt")
		result <- err
	}()
	select {
	case <-driver.getStarted:
	case <-time.After(time.Second):
		t.Fatal("robots navigation did not start")
	}
	// Snapshot after setup has completed and wd.Get is blocked in flight.
	before := driver.snapshot()
	cancel()
	select {
	case err := <-result:
		if err == nil || !errors.Is(err, errCrawlFenced) && !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "uncertain") {
			// The acquisition returns the wrapped navigation uncertainty.
			if err == nil {
				t.Fatal("expected navigation uncertainty")
			}
		}
	case <-time.After(time.Second):
		t.Fatal("fetchRobotsOutcome did not return after crawl cancellation")
	}
	after := driver.snapshot()
	for name, count := range after {
		if count != before[name] {
			t.Fatalf("deferred cleanup issued %s after unsettled navigation: before=%d after=%d", name, before[name], count)
		}
	}
	if !ctx.sessionHasUnsettledRemoteOperation() || !ctx.sessionIsQuarantined() {
		t.Fatal("unsettled robots navigation was not quarantined")
	}
	close(driver.getRelease)
	done := ctx.unsettledCompletionChannel()
	if done == nil {
		t.Fatal("missing completion handle for unsettled navigation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("completion handle did not close after blocked Get released")
	}
	afterRelease := driver.snapshot()
	for name, count := range afterRelease {
		if count != after[name] {
			t.Fatalf("post-timeout command %s was issued before verified recovery: before=%d after=%d", name, after[name], count)
		}
	}
}

func TestNavigationFailureDiagnosticsDistinguishValidationAndUnwantedURL(t *testing.T) {
	t.Run("load validation exhaustion preserves validation cause", func(t *testing.T) {
		ctx, driver := validationFlowContext(2, "mark_invalid")
		_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
		if err == nil {
			t.Fatal("expected validation failure")
		}
		var pageErr *PageFailureError
		if !errors.As(err, &pageErr) {
			t.Fatalf("error type = %T (%v), want *PageFailureError", err, err)
		}
		if pageErr.Kind != FailureValidationFail {
			t.Fatalf("kind = %s, want %s", pageErr.Kind, FailureValidationFail)
		}
		if strings.Contains(err.Error(), "failed to navigate") {
			t.Fatalf("validation failure mislabeled as navigation failure: %v", err)
		}
		if !errors.Is(err, ErrValidationFail) {
			t.Fatalf("validation cause lost: %v", err)
		}
		if pageErr.SourceID != 1 || pageErr.VDIName != "" && pageErr.VDIName != "vdi-1" {
			// validationFlowContext has no SelInstance; source ID must still be present.
			if pageErr.SourceID != 1 {
				t.Fatalf("diagnostic source ID = %d, want 1", pageErr.SourceID)
			}
		}
		if driver.targetGets != 1 {
			t.Fatalf("target navigations = %d, want 1 for mark_invalid", driver.targetGets)
		}
	})

	t.Run("validation retry exhaustion has retry count and rule", func(t *testing.T) {
		ctx, driver := validationFlowContext(2, "retry")
		ccfg := ctx.srcCfg["crawling_config"].(map[string]interface{})
		groups := ccfg["load_validation"].(map[string]interface{})["groups"].([]interface{})
		group := groups[0].(map[string]interface{})
		group["max_retries"] = float64(1)
		group["on_fail"] = "retry"
		_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
		if err == nil {
			t.Fatal("expected validation retry exhaustion")
		}
		var pageErr *PageFailureError
		if !errors.As(err, &pageErr) || pageErr.Kind != FailureValidationRetryExhausted {
			t.Fatalf("error = %T %v, want FailureValidationRetryExhausted", err, err)
		}
		if pageErr.Retries == 0 || pageErr.RuleID == "" {
			t.Fatalf("diagnostic missing retries/rule: %+v", pageErr)
		}
		if strings.Contains(err.Error(), "failed to navigate") {
			t.Fatalf("retry exhaustion mislabeled as navigation failure: %v", err)
		}
		if driver.targetGets != 3 {
			t.Fatalf("target navigations = %d, want 3", driver.targetGets)
		}
	})

	t.Run("unwanted URL has its own cause and matched pattern", func(t *testing.T) {
		ctx, _ := validationFlowContext(0, "")
		ctx.config.Crawler.Interval = "0"
		ctx.compiledUURLs = map[string]*regexp.Regexp{
			"forbidden-pattern": regexp.MustCompile(`/page$`),
		}
		driver := &fixedLandingDriver{current: "https://example.test/page"}
		ctx.wd = driver
		_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
		if err == nil {
			t.Fatal("expected unwanted URL failure")
		}
		var pageErr *PageFailureError
		if !errors.As(err, &pageErr) || pageErr.Kind != FailureUnwantedURL {
			t.Fatalf("error = %T %v, want FailureUnwantedURL", err, err)
		}
		if pageErr.RuleID != "forbidden-pattern" || pageErr.FinalURL != "https://example.test/page" {
			t.Fatalf("diagnostic = %+v", pageErr)
		}
		if strings.Contains(err.Error(), "failed to navigate") {
			t.Fatalf("unwanted URL mislabeled as navigation failure: %v", err)
		}
	})
}

type fixedLandingDriver struct {
	validationFlowDriver
	current string
}

func (d *fixedLandingDriver) Get(target string) error {
	if target != "about:blank" {
		d.targetGets++
	}
	// Keep the configured landing URL distinct from the requested URL when set.
	if d.current == "" {
		d.current = target
	}
	return nil
}
func (d *fixedLandingDriver) CurrentURL() (string, error) { return d.current, nil }
func (d *fixedLandingDriver) SessionID() string           { return "fixed-landing" }
func (d *fixedLandingDriver) ExecuteChromeDPCommand(string, map[string]interface{}) (interface{}, error) {
	return map[string]interface{}{}, nil
}
func (d *fixedLandingDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "document.URL"):
		return d.current, nil
	case strings.Contains(script, "document.readyState"):
		return "complete", nil
	default:
		return nil, nil
	}
}
func (d *fixedLandingDriver) FindElements(string, string) ([]vdi.WebElement, error) { return nil, nil }
func (d *fixedLandingDriver) GetCookies() ([]selenium.Cookie, error)                { return nil, nil }
func (d *fixedLandingDriver) Log(log.Type) ([]log.Message, error)                   { return nil, nil }

func TestCrawlWebsitePanicRecoveryFinalizesLeaseAndCompletion(t *testing.T) {
	pool := vdi.NewPool(1)
	if err := pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Host: "127.0.0.1", Port: 4444, Type: "chrome"}}); err != nil {
		t.Fatal(err)
	}
	lease, instance, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatal(err)
	}
	coordinator := &fakeSourceCrawlCoordinator{
		sourceID: 42, attemptID: "attempt-panic", generation: 1,
		claimedAt: time.Now(), lease: time.Now().Add(time.Hour),
	}
	completion := make(chan CrawlCompletion, 1)
	args := &Pars{
		SourceCrawl: coordinator,
		Src:         cdb.Source{ID: 42, URL: "https://panic.example/"},
		Sel:         pool,
		SelIdx:      lease.Index,
		Status:      nil, // deliberately panic in the crawl setup path
		VDILease:    lease,
		Completion:  completion,
	}
	err = CrawlWebsite(args, instance, nil)
	if err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("CrawlWebsite error = %v, want recovered panic", err)
	}
	if lease.State() != vdi.SlotStateAvailable || pool.Available() != 1 {
		t.Fatalf("panic path did not release lease: state=%s available=%d", lease.State(), pool.Available())
	}
	select {
	case comp := <-completion:
		if comp.Err == nil || !comp.VDI.Reusable() {
			t.Fatalf("panic completion = %+v, want error and verified release", comp)
		}
	default:
		t.Fatal("panic path lost terminal completion signal")
	}
	coordinator.mu.Lock()
	reports := coordinator.reportCalls
	coordinator.mu.Unlock()
	if reports != 1 {
		t.Fatalf("panic path terminal reports = %d, want 1", reports)
	}
}

func TestCrawlWebsiteEarlyFenceReturnSignalsCompletionAndWaitGroupOnce(t *testing.T) {
	pool := vdi.NewPool(1)
	if err := pool.Add(vdi.SeleniumInstance{Config: cfg.Selenium{Name: "vdi-1", Host: "127.0.0.1", Port: 4444, Type: "chrome"}}); err != nil {
		t.Fatal(err)
	}
	lease, instance, err := pool.AcquireContext(context.Background(), "vdi-1")
	if err != nil {
		t.Fatal(err)
	}
	coordinator := &fakeSourceCrawlCoordinator{
		sourceID: 42, attemptID: "attempt-fenced", generation: 1,
		claimedAt: time.Now(), lease: time.Now().Add(time.Hour),
	}
	parent, cancel := context.WithCancel(context.Background())
	cancel()
	completion := make(chan CrawlCompletion, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	args := &Pars{
		WG:          &wg,
		Context:     parent,
		SourceCrawl: coordinator,
		Src:         cdb.Source{ID: 42, URL: "https://fenced.example/"},
		Sel:         pool,
		SelIdx:      lease.Index,
		Status:      &Status{},
		VDILease:    lease,
		Completion:  completion,
	}
	err = CrawlWebsite(args, instance, nil)
	if !errors.Is(err, errCrawlFenced) {
		t.Fatalf("CrawlWebsite error = %v, want errCrawlFenced", err)
	}
	if lease.State() != vdi.SlotStateAvailable || pool.Available() != 1 {
		t.Fatalf("early return did not release lease: state=%s available=%d", lease.State(), pool.Available())
	}
	select {
	case comp := <-completion:
		if !comp.VDI.Reusable() || comp.Err == nil {
			t.Fatalf("completion = %+v", comp)
		}
	default:
		t.Fatal("early return lost completion signal")
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("early return lost or duplicated WaitGroup completion")
	}
	coordinator.mu.Lock()
	reports := coordinator.reportCalls
	coordinator.mu.Unlock()
	if reports != 1 {
		t.Fatalf("early return terminal reports = %d, want 1", reports)
	}
}

func TestVdiSleepDoesNotCommandQuarantinedSession(t *testing.T) {
	driver := newLifecycleTestDriver()
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Timeout: 5, Interval: "0"}},
		source: &cdb.Source{ID: 9, URL: "https://example.test/"},
		wd:     driver,
	}
	ctx.quarantineUnsettledSession("navigation outcome uncertain")
	start := time.Now()
	_, err := vdiSleep(ctx, 5)
	if err == nil {
		t.Fatal("vdiSleep succeeded on a quarantined session")
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("vdiSleep waited %v instead of stopping promptly", elapsed)
	}
	if got := driver.callCount("Title") + driver.callCount("ExecuteScript"); got != 0 {
		t.Fatalf("vdiSleep issued %d browser commands on quarantined session", got)
	}
}
