package crawler

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

type rightClickIndexFailureDriver struct {
	*pageSourceDriver
	current string
}

func (d *rightClickIndexFailureDriver) CurrentURL() (string, error) { return d.current, nil }
func (d *rightClickIndexFailureDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "document.URL"):
		return d.current, nil
	case strings.Contains(script, "document.readyState"):
		return "complete", nil
	case strings.Contains(script, "history.back"):
		return nil, nil
	default:
		return nil, nil
	}
}
func (d *rightClickIndexFailureDriver) ExecuteChromeDPCommand(string, map[string]interface{}) (interface{}, error) {
	return nil, errors.New("CDP unavailable")
}
func (d *rightClickIndexFailureDriver) FindElement(string, string) (vdi.WebElement, error) {
	return nil, errors.New("fixture uses page-source fallback")
}
func (d *rightClickIndexFailureDriver) Log(log.Type) ([]log.Message, error) { return nil, nil }
func (d *rightClickIndexFailureDriver) GetCookies() ([]selenium.Cookie, error) {
	return nil, nil
}

func TestRightClickPropagatesIndexingFailure(t *testing.T) {
	handler := openB2RSQLiteHandler(t)
	sourceURL := "https://example.test/right-click-index-failure/"
	sourceID := seedFencedRefreshSource(t, handler, "right-click-index-failure", sourceURL, "right click")
	driver := &rightClickIndexFailureDriver{
		pageSourceDriver: &pageSourceDriver{html: `<html><body><h1>fixture</h1></body></html>`},
		current:          sourceURL,
	}
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:       &cdb.Source{ID: sourceID, URL: sourceURL, Restricted: 1},
		srcCfg:       map[string]interface{}{},
		visitedLinks: map[string]bool{},
		re:           &ruleset.RuleEngine{},
		Status:       &Status{},
		db:           &handler,
	}
	ctx.wd = vdi.WebDriver(driver)
	// Force the indexing transaction to fail after collection.
	if err := handler.Close(); err != nil {
		t.Fatalf("close handler: %v", err)
	}

	err := rightClick(ctx, "test", LinkItem{
		PageURL:      sourceURL,
		Link:         sourceURL,
		ResolvedLink: sourceURL,
	})
	if err == nil {
		t.Fatal("rightClick hid an indexing failure")
	}
	if !strings.Contains(err.Error(), "index") && !strings.Contains(err.Error(), "database") {
		t.Logf("indexing error classification: %v", err)
	}
}
