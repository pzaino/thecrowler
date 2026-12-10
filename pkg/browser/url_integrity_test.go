package browser

import (
	"context"
	"testing"
	"time"
)

func TestNavigatePreservesAuthoritativeURL(t *testing.T) {
	urls := []string{
		"http://example.com/",
		"http://example.com",
		"https://example.com/path/",
		"https://example.com/path",
		"https://example.com/path///",
		"https://example.com/SomePath/",
		"https://example.com/a//b/",
		"https://example.com/a%2Fb/",
		"https://example.com/?q=abc/",
		"https://example.com/?q=a+b",
		"https://example.com/?q=a%2Bb",
		"https://example.com/?q=%252F",
		"https://example.com/?b=2&a=1",
		"https://example.com/?a=1&a=2",
		"https://example.com/path/#section/",
		"https://example.com:443/path/",
		"https://example.com/path?",
	}
	for _, url := range urls {
		t.Run(url, func(t *testing.T) {
			driver := &fakeDriver{}
			if err := Navigate(context.Background(), driver, url, time.Second); err != nil {
				t.Fatalf("Navigate() error = %v", err)
			}
			driver.mu.Lock()
			visited := append([]string(nil), driver.visited...)
			driver.mu.Unlock()
			if len(visited) != 1 {
				t.Fatalf("navigation calls = %#v, want one", visited)
			}
			if visited[0] != url {
				t.Fatalf("navigated URL = %q, want %q", visited[0], url)
			}
		})
	}
}
