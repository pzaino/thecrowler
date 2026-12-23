package crawler

import (
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"

	"github.com/pzaino/thecrowler/v2/pkg/vdi"
)

func TestResolveLinkURL(t *testing.T) {
	tests := []struct {
		name string
		base string
		href string
		want string
	}{
		{
			name: "path relative",
			base: "https://example.test/articles/",
			href: "details/",
			want: "https://example.test/articles/details/",
		},
		{
			name: "root relative",
			base: "https://example.test/articles/",
			href: "/details/",
			want: "https://example.test/details/",
		},
		{
			name: "absolute",
			base: "https://example.test/articles/",
			href: "https://other.test/path/",
			want: "https://other.test/path/",
		},
		{
			name: "fragment",
			base: "https://example.test/articles/",
			href: "#section/",
			want: "https://example.test/articles/#section/",
		},
		{
			name: "trimmed",
			base: "https://example.test/articles/",
			href: "  details/  ",
			want: "https://example.test/articles/details/",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveLinkURL(tt.base, tt.href); got != tt.want {
				t.Fatalf("resolveLinkURL(%q, %q) = %q, want %q", tt.base, tt.href, got, tt.want)
			}
		})
	}
}

func TestLinkHrefCSSSelectorEscapesAttributeValue(t *testing.T) {
	selector := linkHrefCSSSelector(`/path"with\quotes/`)
	if !strings.HasPrefix(selector, `a[href="`) || !strings.HasSuffix(selector, `"]`) {
		t.Fatalf("selector = %q, want quoted href attribute selector", selector)
	}
	if !strings.Contains(selector, `\"with`) {
		t.Fatalf("selector = %q, quote was not escaped", selector)
	}
	if !strings.Contains(selector, `\\quotes`) {
		t.Fatalf("selector = %q, backslash was not escaped", selector)
	}
}

type linkLookupDriver struct {
	selenium.WebDriver
	by    string
	value string
	calls int
}

func (d *linkLookupDriver) FindElement(by, value string) (vdi.WebElement, error) {
	d.calls++
	d.by = by
	d.value = value
	return &linkLookupElement{}, nil
}

type linkLookupElement struct {
	selenium.WebElement
}

func TestFindLinkElementUsesExactHrefSelector(t *testing.T) {
	driver := &linkLookupDriver{}
	element, err := findLinkElement(driver, "/overview/")
	if err != nil {
		t.Fatalf("findLinkElement: %v", err)
	}
	if element == nil {
		t.Fatal("findLinkElement returned nil element")
	}
	if driver.calls != 1 {
		t.Fatalf("FindElement calls = %d, want 1", driver.calls)
	}
	if driver.by != vdi.ByCSSSelector {
		t.Fatalf("selector type = %q, want %q", driver.by, vdi.ByCSSSelector)
	}
	if driver.value != `a[href="/overview/"]` {
		t.Fatalf("selector = %q, want exact href selector", driver.value)
	}
}
