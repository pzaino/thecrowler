package crawler

import (
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func TestResolveLinkDestinationForms(t *testing.T) {
	base := "https://example.test/a/b/page.html?x=1"
	tests := []struct {
		name string
		href string
		want string
	}{
		{"root-relative", "/child/", "https://example.test/child/"},
		{"document-relative", "child/", "https://example.test/a/b/child/"},
		{"parent-relative", "../child/", "https://example.test/a/child/"},
		{"query-only", "?p=2", "https://example.test/a/b/page.html?p=2"},
		{"scheme-relative", "//cdn.example.test/lib.js", "https://cdn.example.test/lib.js"},
		{"absolute-preserved", "https://Example.TEST/Path///?q=A%2Bb#Frag", "https://Example.TEST/Path///?q=A%2Bb#Frag"},
		{"fragment-only", "#section", "https://example.test/a/b/page.html?x=1#section"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := resolveLinkDestination(base, tt.href)
			if err != nil {
				t.Fatalf("resolveLinkDestination: %v", err)
			}
			if got != tt.want {
				t.Fatalf("resolved = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestExtractLinksPreservesRawHrefAndResolvesBase(t *testing.T) {
	base := cfg.NewConfig()
	base.Crawler.BrowsingMode = optBrowsingRecu
	ctx := &ProcessContext{config: *base}
	markup := `<html><head><base href="/assets/sub/"></head><body>
		<a id="one" href="child/">child</a>
		<a id="two" href="../up/">up</a>
		<a id="three" href="https://Example.TEST/Path///?q=A%2Bb#Frag">absolute</a>
	</body></html>`

	links := extractLinks(ctx, markup, "https://example.test/docs/page.html")
	if len(links) != 3 {
		t.Fatalf("links = %d, want 3: %#v", len(links), links)
	}
	if links[0].Link != "child/" || links[0].ResolvedLink != "https://example.test/assets/sub/child/" {
		t.Fatalf("first link = %#v", links[0])
	}
	if links[1].Link != "../up/" || links[1].ResolvedLink != "https://example.test/assets/up/" {
		t.Fatalf("second link = %#v", links[1])
	}
	if links[2].Link != "https://Example.TEST/Path///?q=A%2Bb#Frag" ||
		links[2].ResolvedLink != "https://Example.TEST/Path///?q=A%2Bb#Frag" {
		t.Fatalf("absolute link was reserialized: %#v", links[2])
	}
	if links[0].PageURL != "https://example.test/docs/page.html" {
		t.Fatalf("page URL = %q", links[0].PageURL)
	}
}

func TestCrawlDestinationUsesResolvedFieldBeforeRawHref(t *testing.T) {
	ctx := &ProcessContext{source: &cdb.Source{URL: "https://example.test/start/"}}
	item := LinkItem{
		PageURL:      "https://example.test/docs/page.html",
		Link:         "child/",
		ResolvedLink: "https://example.test/docs/child/",
	}
	if got := crawlDestination(ctx, item); got != "https://example.test/docs/child/" {
		t.Fatalf("crawlDestination = %q", got)
	}
	item.ResolvedLink = ""
	if got := crawlDestination(ctx, item); got != "https://example.test/docs/child/" {
		t.Fatalf("legacy fallback = %q", got)
	}
}

type rightClickSelectorDriver struct {
	selenium.WebDriver
	script string
	args   []interface{}
}

func (d *rightClickSelectorDriver) ExecuteScript(script string, args []interface{}) (interface{}, error) {
	d.script = script
	d.args = args
	return "https://example.test/target?q='x'", nil
}

func TestResolveRightClickDestinationUsesEscapedSelector(t *testing.T) {
	driver := &rightClickSelectorDriver{}
	href := `/target?q='x'&path="quoted"\back`
	got, err := resolveRightClickDestination(driver, href)
	if err != nil {
		t.Fatalf("resolveRightClickDestination: %v", err)
	}
	if got != "https://example.test/target?q='x'" {
		t.Fatalf("resolved = %q", got)
	}
	if strings.Contains(driver.script, href) {
		t.Fatalf("raw href was interpolated into JavaScript: %s", driver.script)
	}
	if len(driver.args) != 1 {
		t.Fatalf("selector argument count = %d", len(driver.args))
	}
	selector, ok := driver.args[0].(string)
	if !ok || selector != linkHrefCSSSelector(href) {
		t.Fatalf("selector argument = %#v", driver.args[0])
	}
	if !strings.Contains(selector, `\"quoted\"`) {
		t.Fatalf("selector did not escape quote: %s", selector)
	}
}

var _ vdi.WebDriver = (*rightClickSelectorDriver)(nil)

func TestExtractLinksIgnoresNonHTTPSBase(t *testing.T) {
	base := cfg.NewConfig()
	base.Crawler.BrowsingMode = optBrowsingRecu
	ctx := &ProcessContext{config: *base}
	markup := `<html><head><base href="ftp://files.example.test/assets/"></head><body><a href="child/">child</a></body></html>`
	links := extractLinks(ctx, markup, "https://example.test/docs/page.html")
	if len(links) != 1 {
		t.Fatalf("links = %d", len(links))
	}
	if links[0].ResolvedLink != "https://example.test/docs/child/" {
		t.Fatalf("non-HTTP base retargeted HTML resolution: %#v", links[0])
	}
	if links[0].Link != "child/" {
		t.Fatalf("raw href changed: %#v", links[0])
	}
}
