package crawler

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

type historyDriver struct {
	selenium.WebDriver
	current string
	back    int
	ready   string
	urlErr  error
	backErr error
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
