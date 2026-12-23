package crawler

import (
	"html"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestExtractLinksPreservesAuthoritativeURL(t *testing.T) {
	urls := []string{
		"http://example.com/",
		"http://example.com",
		"https://example.com/path/",
		"https://example.com/path",
		"https://example.com/path///",
		"https://example.com/SomePath/",
		"https://example.com/a//b/",
		"https://example.com/a%2Fb/",
		"https://example.com/?q=ABC",
		"https://example.com/?q=abc/",
		"https://example.com/?q=a+b",
		"https://example.com/?q=a%2Bb",
		"https://example.com/?q=%252F",
		"https://example.com/?url=https%3A%2F%2Fexample.org%2F",
		"https://example.com/?b=2&a=1",
		"https://example.com/?a=1&a=2",
		"https://example.com/path/#section/",
		"https://example.com:443/path/",
		"https://example.com/path?",
	}

	modes := []string{
		optBrowsingRecu,
		optBrowsingHuman,
		optBrowsingRCRecu,
	}

	for _, mode := range modes {
		t.Run(mode, func(t *testing.T) {
			base := cfg.NewConfig()
			base.Crawler.BrowsingMode = mode
			ctx := &ProcessContext{config: *base}

			for _, want := range urls {
				t.Run(want, func(t *testing.T) {
					pageURL := "https://example.com/articles/"
					markup := `<html><body><a id="target" href="` + html.EscapeString(want) + `">link</a></body></html>`
					links := extractLinks(ctx, markup, pageURL)
					if len(links) != 1 {
						t.Fatalf("extractLinks() returned %d links, want 1: %#v", len(links), links)
					}
					got := links[0]
					if got.Link != want {
						t.Fatalf("extracted link = %q, want %q", got.Link, want)
					}
					if got.PageURL != pageURL {
						t.Fatalf("page URL = %q, want %q", got.PageURL, pageURL)
					}

					jobs := make(chan LinkItem, 1)
					jobs <- got
					close(jobs)
					queued := <-jobs
					if queued.Link != want {
						t.Fatalf("queued link = %q, want %q", queued.Link, want)
					}
				})
			}
		})
	}
}

// TestNormalizeURLComparisonHelperIsUnchanged keeps the existing comparison
// helper semantics explicit while Fix A stops using it for authoritative links.
func TestNormalizeURLComparisonHelperIsUnchanged(t *testing.T) {
	tests := []struct {
		name  string
		input string
		flags uint
		want  string
	}{
		{name: "trims path terminator", input: " https://Example.com/Path/ ", flags: 0, want: "https://Example.com/Path"},
		{name: "optional lower case", input: "https://Example.com/Path/", flags: 1, want: "https://example.com/path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeURL(tt.input, tt.flags); got != tt.want {
				t.Fatalf("normalizeURL(%q, %d) = %q, want %q", tt.input, tt.flags, got, tt.want)
			}
		})
	}
}
