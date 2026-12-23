package crawler

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func TestQuarantinedSessionRejectsFurtherBrowserWork(t *testing.T) {
	ctx, driver := validationFlowContext(0, "skip")
	ctx.quarantineSession("test quarantine")

	if _, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage); err == nil {
		t.Fatal("quarantined session accepted a navigation")
	} else if !errors.Is(err, errSessionQuarantined) {
		t.Fatalf("error = %v, want errSessionQuarantined", err)
	}
	if driver.targetGets != 0 {
		t.Fatalf("browser was used after quarantine: %d target navigations", driver.targetGets)
	}
}

func TestUnsettledQuarantineIsDistinctAndTerminal(t *testing.T) {
	ctx, driver := validationFlowContext(0, "skip")
	ctx.quarantineUnsettledSession("uncertain navigation")

	if !ctx.sessionIsQuarantined() || !ctx.sessionHasUnsettledRemoteOperation() {
		t.Fatal("unsettled quarantine flags were not recorded")
	}
	err := ctx.requireSessionCommand()
	if err == nil || !errors.Is(err, errSessionQuarantined) {
		t.Fatalf("requireSessionCommand = %v", err)
	}
	if !strings.Contains(err.Error(), "unsettled") {
		t.Fatalf("error does not identify uncertain remote operation: %v", err)
	}

	// A normal quarantine is equally terminal but does not imply an active
	// remote command.
	normal := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source: &cdb.Source{ID: 1, URL: "https://example.test/"},
		wd:     driver,
	}
	normal.quarantineSession("worker did not quiesce")
	if normal.sessionHasUnsettledRemoteOperation() {
		t.Fatal("worker-quiescence quarantine was classified as unsettled")
	}
	if err := normal.requireSessionCommand(); err == nil || !errors.Is(err, errSessionQuarantined) {
		t.Fatalf("normal quarantine command gate = %v", err)
	}
}

func TestQuarantinedSessionRejectsConcurrentWorkersWithoutBrowserUse(t *testing.T) {
	ctx, driver := validationFlowContext(0, "skip")
	ctx.quarantineUnsettledSession("uncertain navigation")

	const workers = 8
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if !errors.Is(err, errSessionQuarantined) {
			t.Fatalf("concurrent worker error = %v, want errSessionQuarantined", err)
		}
	}
	if got := driver.targetGets; got != 0 {
		t.Fatalf("browser was used by a concurrent worker after quarantine: %d navigations", got)
	}
}

func TestActionRulesDoNotRunAfterQuarantine(t *testing.T) {
	ctx, driver := validationFlowContext(0, "skip")
	raw := json.RawMessage(`{"action_rules":[{"rule_name":"must-not-run","scope":"website","action_type":"get_alert_text","store_as":"alert"}]}`)
	ctx.source.Config = &raw
	ctx.quarantineUnsettledSession("uncertain navigation")
	processActionRules(&ctx.wd, ctx, "https://example.test/page")
	if driver.targetGets != 0 {
		t.Fatalf("action rules used the browser after quarantine: %d navigations", driver.targetGets)
	}
}

func TestClickLinkStopsBeforeClickAfterFenceLoss(t *testing.T) {
	parent := "https://example.test/page"
	web := &clickLinkDriver{}
	crawlCtx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx := &ProcessContext{
		config:   cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:   &cdb.Source{ID: 1, URL: parent, Restricted: 1},
		srcCfg:   map[string]interface{}{},
		Status:   &Status{},
		crawlCtx: crawlCtx,
		re:       &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(web)
	err := clickLink(ctx, "test", LinkItem{PageURL: parent, Link: "/child/", ResolvedLink: "https://example.test/child/"})
	if !errors.Is(err, errCrawlFenced) {
		t.Fatalf("clickLink error = %v, want errCrawlFenced", err)
	}
	if web.clicks != 0 {
		t.Fatalf("element was clicked after fence loss: %d", web.clicks)
	}
}

func TestActionRulesStopAfterFenceLoss(t *testing.T) {
	web := &clickLinkDriver{}
	crawlCtx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx := &ProcessContext{
		config:   cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:   &cdb.Source{ID: 1, URL: "https://example.test/"},
		crawlCtx: crawlCtx,
		re:       &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(web)
	processActionRules(&ctx.wd, ctx, "https://example.test/")
	if web.calls != 0 || web.clicks != 0 {
		t.Fatalf("action rules used the browser after fence loss: calls=%d clicks=%d", web.calls, web.clicks)
	}
}
