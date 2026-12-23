package crawler

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

type historyDriver struct {
	selenium.WebDriver
	current  string
	back     int
	getCalls int
	getErr   error
	ready    string
	urlErr   error
	backErr  error
}

func (d *historyDriver) Get(target string) error {
	d.getCalls++
	if d.getErr != nil {
		return d.getErr
	}
	d.current = target
	return nil
}

func (d *historyDriver) SessionID() string { return "history-test" }
func (d *historyDriver) CurrentURL() (string, error) {
	if d.urlErr != nil {
		return "", d.urlErr
	}
	if d.current == "" {
		return "https://example.test/parent", nil
	}
	return d.current, nil
}
func (d *historyDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "history.back"):
		d.back++
		return nil, d.backErr
	case strings.Contains(script, "document.readyState"):
		if d.ready == "" {
			return "complete", nil
		}
		return d.ready, nil
	default:
		return nil, nil
	}
}

func TestGoBackToVerifiesParent(t *testing.T) {
	driver := &historyDriver{}
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		wd:     driver,
	}
	if err := goBackTo(ctx, "https://example.test/parent"); err != nil {
		t.Fatalf("goBackTo: %v", err)
	}
	if driver.back != 1 {
		t.Fatalf("history.back calls = %d", driver.back)
	}
}

func TestGoBackToStopsOnLostFence(t *testing.T) {
	driver := &historyDriver{}
	crawlCtx, cancel := context.WithCancel(context.Background())
	cancel()
	ctx := &ProcessContext{
		config:   cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		wd:       driver,
		crawlCtx: crawlCtx,
	}
	err := goBackTo(ctx, "https://example.test/parent")
	if !errors.Is(err, errCrawlFenced) {
		t.Fatalf("error = %v, want errCrawlFenced", err)
	}
	if driver.back != 0 {
		t.Fatalf("history operation ran after fence loss: %d", driver.back)
	}
}

func TestGoBackToReportsSessionFailure(t *testing.T) {
	driver := &historyDriver{urlErr: errors.New("invalid session id")}
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		wd:     driver,
	}
	err := goBackTo(ctx, "https://example.test/parent")
	if err == nil {
		t.Fatal("expected session failure")
	}
	if driver.back != 1 {
		t.Fatalf("history.back calls = %d", driver.back)
	}
}

func TestGoBackToFallsBackToDirectParentRestoration(t *testing.T) {
	previous := historyRestoreTimeout
	historyRestoreTimeout = 50 * time.Millisecond
	defer func() { historyRestoreTimeout = previous }()

	driver := &historyDriver{current: "https://example.test/child"}
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		wd:     driver,
	}
	if err := goBackTo(ctx, "https://example.test/parent"); err != nil {
		t.Fatalf("goBackTo: %v", err)
	}
	if driver.back != 1 || driver.getCalls != 1 {
		t.Fatalf("history steps=%d direct=%d, want 1/1", driver.back, driver.getCalls)
	}
	if driver.current != "https://example.test/parent" {
		t.Fatalf("restored URL = %q", driver.current)
	}
}

func TestGoBackToDirectRestorationStopsAfterFenceLoss(t *testing.T) {
	previous := historyRestoreTimeout
	historyRestoreTimeout = 1 * time.Millisecond
	defer func() { historyRestoreTimeout = previous }()

	driver := &historyDriver{current: "https://example.test/child"}
	crawlCtx, cancel := context.WithCancel(context.Background())
	ctx := &ProcessContext{
		config:   cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		wd:       driver,
		crawlCtx: crawlCtx,
	}
	cancel()
	err := goBackTo(ctx, "https://example.test/parent")
	if !errors.Is(err, errCrawlFenced) {
		t.Fatalf("error = %v, want errCrawlFenced", err)
	}
	if driver.getCalls != 0 {
		t.Fatalf("direct restoration navigated after fence loss: %d", driver.getCalls)
	}
}
