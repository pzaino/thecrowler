// Copyright 2023 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package httpinfo

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// TestHTTPMetadataURLPolicy proves the optional AllowURL predicate stops a
// known-denied initial request and a denied redirect destination before the
// request is issued. With the predicate nil (the disabled-robots path) the
// client keeps its ordinary redirect behaviour.
func TestHTTPMetadataURLPolicy(t *testing.T) {
	var allowedHits, deniedHits, redirectHits atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/allowed":
			allowedHits.Add(1)
			_, _ = w.Write([]byte("ok"))
		case "/denied":
			deniedHits.Add(1)
			_, _ = w.Write([]byte("denied"))
		case "/redirect":
			redirectHits.Add(1)
			http.Redirect(w, r, "/denied", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	policy := func(rawURL string) bool {
		return !strings.Contains(rawURL, "/denied")
	}

	t.Run("allowed request", func(t *testing.T) {
		config := Config{URL: server.URL + "/allowed", Timeout: 5, AllowURL: policy}
		resp, err := sendHTTPRequest(createHTTPClient(config), config)
		if err != nil {
			t.Fatalf("sendHTTPRequest: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
	})

	t.Run("denied initial request is not issued", func(t *testing.T) {
		before := deniedHits.Load()
		config := Config{URL: server.URL + "/denied", Timeout: 5, AllowURL: policy}
		if _, err := sendHTTPRequest(createHTTPClient(config), config); err == nil {
			t.Fatal("a denied initial request must be refused")
		}
		if deniedHits.Load() != before {
			t.Fatal("the denied target received a request")
		}
	})

	t.Run("denied redirect destination is not requested", func(t *testing.T) {
		before := deniedHits.Load()
		config := Config{
			URL:             server.URL + "/redirect",
			Timeout:         5,
			FollowRedirects: true,
			AllowURL:        policy,
		}
		resp, err := sendHTTPRequest(createHTTPClient(config), config)
		if resp != nil {
			defer resp.Body.Close()
		}
		if err == nil {
			t.Fatal("a redirect into a denied destination must fail")
		}
		if deniedHits.Load() != before {
			t.Fatal("the denied redirect destination received a request")
		}
	})

	t.Run("nil policy preserves ordinary redirects", func(t *testing.T) {
		before := deniedHits.Load()
		config := Config{URL: server.URL + "/redirect", Timeout: 5, FollowRedirects: true}
		resp, err := sendHTTPRequest(createHTTPClient(config), config)
		if err != nil {
			t.Fatalf("sendHTTPRequest: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d", resp.StatusCode)
		}
		if deniedHits.Load() != before+1 {
			t.Fatal("ordinary redirect behaviour changed when the policy is nil")
		}
	})

	if allowedHits.Load() == 0 || redirectHits.Load() == 0 {
		t.Fatalf("fixture was not exercised: allowed=%d redirect=%d", allowedHits.Load(), redirectHits.Load())
	}
}

// TestHTTPMetadataRequestTargetRepresentation proves net/http preserves dot
// segments and an explicit empty query in the request target. The robots
// policy evaluates this representation for the metadata client rather than
// the browser's resolved path.
func TestHTTPMetadataRequestTargetRepresentation(t *testing.T) {
	var requestURIs []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestURIs = append(requestURIs, r.RequestURI)
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	for target, want := range map[string]string{
		"/public/../private": "/public/../private",
		"/page?":             "/page?",
		"/a\\b":              "/a%5Cb",
		"/search?q='":        "/search?q='",
		"/search?q=%27":      "/search?q=%27",
		"/search?q=%2527":    "/search?q=%2527",
	} {
		requestURIs = nil
		config := Config{URL: server.URL + target, Timeout: 5, AllowURL: func(string) bool { return true }}
		resp, err := sendHTTPRequest(createHTTPClient(config), config)
		if err != nil {
			t.Fatalf("%s: sendHTTPRequest: %v", target, err)
		}
		_ = resp.Body.Close()
		if len(requestURIs) != 1 || requestURIs[0] != want {
			t.Fatalf("%s: request target = %q, want %q", target, requestURIs, want)
		}
	}
}
