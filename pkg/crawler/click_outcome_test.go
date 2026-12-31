package crawler

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func TestClassifyClickLanding(t *testing.T) {
	parent := "https://example.test/page"
	tests := []struct {
		name    string
		page    string
		current string
		windowA string
		windowB string
		want    error
	}{
		{"no navigation", parent, parent, "", "", errClickNoNavigation},
		{"same document fragment", parent, parent + "#section", "", "", errClickSameDocument},
		{"ordinary child navigation", parent, "https://example.test/child", "", "", nil},
		{"permitted redirect landing", parent, "https://example.test/target", "", "", nil},
		{"new window", parent, parent, "window-1", "window-2", errClickNewWindow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyClickLanding(tt.page, tt.current, tt.windowA, tt.windowB)
			if !errors.Is(got, tt.want) && got != tt.want {
				t.Fatalf("classifyClickLanding = %v, want %v", got, tt.want)
			}
		})
	}
}

type noNavigationClickDriver struct {
	validationFlowDriver
	current       string
	calls         int
	windowAfter   string
	handleCalls   int
	switchCalls   int
	windowsBefore []string
	windowsAfter  []string
	windowCalls   int
	closedTabs    int
	closeErr      error
}

func (d *noNavigationClickDriver) CurrentURL() (string, error) {
	d.calls++
	if d.calls == 1 {
		return "https://example.test/page", nil
	}
	return d.current, nil
}
func (d *noNavigationClickDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "document.URL"):
		return d.current, nil
	case strings.Contains(script, "document.readyState"):
		return "complete", nil
	default:
		return nil, nil
	}
}
func (d *noNavigationClickDriver) FindElement(string, string) (vdi.WebElement, error) {
	return &clickableLinkElement{driver: &clickLinkDriver{}}, nil
}
func (d *noNavigationClickDriver) CurrentWindowHandle() (string, error) {
	d.handleCalls++
	if d.windowAfter != "" && d.handleCalls > 1 {
		return d.windowAfter, nil
	}
	return "window-1", nil
}
func (d *noNavigationClickDriver) SwitchWindow(string) error {
	d.switchCalls++
	return nil
}
func (d *noNavigationClickDriver) WindowHandles() ([]string, error) {
	d.windowCalls++
	if len(d.windowsAfter) > 0 && d.windowCalls > 1 {
		return append([]string(nil), d.windowsAfter...), nil
	}
	if len(d.windowsBefore) > 0 {
		return append([]string(nil), d.windowsBefore...), nil
	}
	return []string{"window-1"}, nil
}
func (d *noNavigationClickDriver) Close() error {
	d.closedTabs++
	return d.closeErr
}

func TestClickLinkNoNavigationIsNotIndexedAsChild(t *testing.T) {
	parent := "https://example.test/page"
	driver := &noNavigationClickDriver{current: parent + "#section"}
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:       &cdb.Source{ID: 1, URL: parent, Restricted: 1},
		srcCfg:       map[string]interface{}{},
		Status:       &Status{},
		visitedLinks: map[string]bool{},
		re:           &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(driver)

	err := clickLink(ctx, "test", LinkItem{PageURL: parent, Link: "#section", ResolvedLink: parent + "#section"})
	if !errors.Is(err, errClickSameDocument) {
		t.Fatalf("clickLink err = %v, want same-document skip", err)
	}
	if len(ctx.visitedLinks) != 0 {
		t.Fatalf("destination was marked visited after a no-page click: %#v", ctx.visitedLinks)
	}
	if strings.Contains(err.Error(), "indexing") {
		t.Fatalf("unexpected indexing error: %v", err)
	}
}

func TestWorkerAccountsNoPageClickAsSkipped(t *testing.T) {
	parent := "https://example.test/page"
	driver := &noNavigationClickDriver{current: parent}
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{Interval: "0", BrowsingMode: optBrowsingHuman, MaxLinks: 10}},
		source:       &cdb.Source{ID: 1, URL: parent, Restricted: 1},
		srcCfg:       map[string]interface{}{},
		Status:       &Status{},
		visitedLinks: map[string]bool{},
		re:           &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(driver)
	jobs := make(chan LinkItem, 1)
	jobs <- LinkItem{PageURL: parent, Link: "#section", ResolvedLink: parent + "#section"}
	close(jobs)
	if err := worker(ctx, 1, jobs); err != nil {
		t.Fatalf("worker: %v", err)
	}
	if ctx.Status.TotalPages.Load() != 0 {
		t.Fatalf("no-page click counted as a page: %d", ctx.Status.TotalPages.Load())
	}
	if ctx.Status.TotalSkipped.Load() != 1 {
		t.Fatalf("no-page click was not counted as skipped: %d", ctx.Status.TotalSkipped.Load())
	}
}

var _ = selenium.WebDriver(nil)

func TestClickLinkNewWindowIsSkippedAndRestored(t *testing.T) {
	parent := "https://example.test/page"
	driver := &noNavigationClickDriver{current: parent}
	driver.windowAfter = "window-2"
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:       &cdb.Source{ID: 1, URL: parent, Restricted: 1},
		srcCfg:       map[string]interface{}{},
		Status:       &Status{},
		visitedLinks: map[string]bool{},
		re:           &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(driver)
	err := clickLink(ctx, "test", LinkItem{PageURL: parent, Link: "/child", ResolvedLink: "https://example.test/child"})
	if !errors.Is(err, errClickNewWindow) {
		t.Fatalf("clickLink err = %v, want new-window skip", err)
	}
	if driver.switchCalls == 0 {
		t.Fatal("new browser window was not restored to the parent")
	}
	if len(ctx.visitedLinks) != 0 {
		t.Fatalf("new-window destination was marked visited: %#v", ctx.visitedLinks)
	}
}

func TestClickLinkDetectsNewTabWhenCurrentContextStaysOnParent(t *testing.T) {
	parent := "https://example.test/page"
	driver := &noNavigationClickDriver{current: parent}
	driver.windowsBefore = []string{"window-1"}
	driver.windowsAfter = []string{"window-1", "window-2"}
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:       &cdb.Source{ID: 1, URL: parent, Restricted: 1},
		srcCfg:       map[string]interface{}{},
		Status:       &Status{},
		visitedLinks: map[string]bool{},
		re:           &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(driver)
	err := clickLink(ctx, "test", LinkItem{PageURL: parent, Link: "/newtab/", ResolvedLink: "https://example.test/newtab/"})
	if !errors.Is(err, errClickNewWindow) {
		t.Fatalf("clickLink err = %v, want new-window skip", err)
	}
	if driver.closedTabs != 1 {
		t.Fatalf("auxiliary tabs closed = %d, want 1", driver.closedTabs)
	}
	if len(ctx.visitedLinks) != 0 {
		t.Fatalf("new-tab destination was marked visited: %#v", ctx.visitedLinks)
	}
}

func TestClickLinkQuarantinesWhenAuxiliaryWindowCannotBeClosed(t *testing.T) {
	parent := "https://example.test/page"
	driver := &noNavigationClickDriver{current: parent, closeErr: errors.New("close timeout")}
	driver.windowsBefore = []string{"window-1"}
	driver.windowsAfter = []string{"window-1", "window-2"}
	ctx := &ProcessContext{
		config:       cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source:       &cdb.Source{ID: 1, URL: parent, Restricted: 1},
		srcCfg:       map[string]interface{}{},
		Status:       &Status{},
		visitedLinks: map[string]bool{},
		re:           &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(driver)
	err := clickLink(ctx, "test", LinkItem{PageURL: parent, Link: "/newtab/", ResolvedLink: "https://example.test/newtab/"})
	if !errors.Is(err, errClickNewWindow) {
		t.Fatalf("clickLink err = %v, want new-window skip", err)
	}
	if !ctx.sessionIsQuarantined() || !ctx.sessionHasUnsettledRemoteOperation() {
		t.Fatal("failed auxiliary-window cleanup was treated as a clean, reusable session")
	}
}

func TestClassifyClickLandingSkipsBrowserInternalDocument(t *testing.T) {
	if err := classifyClickLanding("https://example.test/page", "chrome://downloads/", "", ""); !errors.Is(err, errClickNoNavigation) {
		t.Fatalf("browser-internal landing = %v, want no-navigation skip", err)
	}
	if err := classifyClickLanding("https://example.test/page", "about:blank", "", ""); !errors.Is(err, errClickNoNavigation) {
		t.Fatalf("about:blank landing = %v, want no-navigation skip", err)
	}
}
