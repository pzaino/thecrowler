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

// Package detection implements the detection library for the Crowler.
package detection

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// useNetAPITestServer points ScanWithNetAPI at srv and empties the answer cache for the test.
func useNetAPITestServer(t *testing.T, srv *httptest.Server) {
	t.Helper()
	saved := netAPICompromisedCheckURL
	netAPICompromisedCheckURL = srv.URL + "/api-json/?method=compromised-check&value="
	netAPICacheMu.Lock()
	netAPICache = make(map[string]netAPICacheEntry)
	netAPICacheMu.Unlock()
	t.Cleanup(func() {
		netAPICompromisedCheckURL = saved
		netAPICacheMu.Lock()
		netAPICache = make(map[string]netAPICacheEntry)
		netAPICacheMu.Unlock()
	})
}

func TestScanWithNetAPI(t *testing.T) {
	var gotMethod, gotValue string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.URL.Query().Get("method")
		gotValue = r.URL.Query().Get("value")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"value":"` + gotValue + `","type":"domain","listed_now":true,"listed_ever":true,"threat_type":"related-phishing"}`))
	}))
	defer srv.Close()
	useNetAPITestServer(t, srv)

	tests := []struct {
		in   string
		want string
	}{
		{"https://sub.example.com/login?x=1", "sub.example.com"},
		{"http://example.org:8080/", "example.org"},
		{"Example.NET", "example.net"},
		{"http://192.0.2.10/path", "192.0.2.10"},
		{"http://[2001:db8::1]:8443/", "2001:db8::1"},
	}
	for _, tt := range tests {
		gotMethod, gotValue = "", ""
		result := ScanWithNetAPI(tt.in)
		if gotMethod != "compromised-check" {
			t.Errorf("%s: method = %q, want compromised-check", tt.in, gotMethod)
		}
		if gotValue != tt.want {
			t.Errorf("%s: value = %q, want %q", tt.in, gotValue, tt.want)
		}
		if result == nil || result["listed_now"] != true {
			t.Errorf("%s: unexpected result %v", tt.in, result)
		}
	}

	if result := ScanWithNetAPI(""); result != nil {
		t.Errorf("empty URL: expected nil, got %v", result)
	}
}

func TestScanWithNetAPICache(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"value":"example.com","type":"domain","listed_now":false,"listed_ever":false}`))
	}))
	defer srv.Close()
	useNetAPITestServer(t, srv)

	first := ScanWithNetAPI("https://example.com/a")
	second := ScanWithNetAPI("https://example.com/b")
	if calls != 1 {
		t.Errorf("two pages of one host made %d requests, want 1", calls)
	}
	if first == nil || second == nil || second["listed_now"] != false {
		t.Errorf("unexpected results %v / %v", first, second)
	}
}

func TestScanWithNetAPIErrorAnswer(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate_limited","message":"Too many requests","retry_after":60}`))
	}))
	defer srv.Close()
	useNetAPITestServer(t, srv)

	if result := ScanWithNetAPI("https://example.com/"); result != nil {
		t.Errorf("error answer: expected nil, got %v", result)
	}
	ScanWithNetAPI("https://example.com/")
	if calls != 2 {
		t.Errorf("an error answer must not be cached: %d requests, want 2", calls)
	}
}

func TestTrdPRequestInfoPostBody(t *testing.T) {
	var got map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decoding the posted body: %v", err)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	result := requestInfo(&trdPRequest{Provider: "test", Method: "POST", URL: srv.URL, Body: map[string]interface{}{"url": "https://example.com/"}})
	if got["url"] != "https://example.com/" {
		t.Errorf("posted body = %v, want the url field", got)
	}
	if result == nil || result["ok"] != true {
		t.Errorf("unexpected result %v", result)
	}
}
