package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	agentpkg "github.com/pzaino/thecrowler/v2/pkg/agent"
)

func TestParseSourcePagesPagination(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rawLimit    string
		wantLimit   int
		wantLimitOK bool
		rawOffset   string
		wantOffset  int
		wantOffOK   bool
	}{
		{"defaults", "", 100, true, "", 0, true},
		{"bounds", "1", 1, true, "0", 0, true},
		{"max", "500", 500, true, "10", 10, true},
		{"limit zero", "0", 0, false, "", 0, true},
		{"limit over", "501", 0, false, "", 0, true},
		{"limit text", "x", 0, false, "", 0, true},
		{"offset negative", "", 100, true, "-1", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit, err := parseSourcePagesLimit(tc.rawLimit)
			if (err == nil) != tc.wantLimitOK || (tc.wantLimitOK && limit != tc.wantLimit) {
				t.Fatalf("limit = %d, err = %v, want %d/%v", limit, err, tc.wantLimit, tc.wantLimitOK)
			}
			offset, err := parseSourcePagesOffset(tc.rawOffset)
			if (err == nil) != tc.wantOffOK || (tc.wantOffOK && offset != tc.wantOffset) {
				t.Fatalf("offset = %d, err = %v, want %d/%v", offset, err, tc.wantOffset, tc.wantOffOK)
			}
		})
	}
}

func TestSourcePagesAuthorizationError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want int
	}{
		{agentpkg.ErrCrawlSourceOwnershipMissing, http.StatusForbidden},
		{agentpkg.ErrCrawlSourceForbidden, http.StatusForbidden},
		{agentpkg.ErrCrawlSourceAuthorizationUnavailable, http.StatusServiceUnavailable},
	} {
		if got := sourcePagesAuthorizationError(tc.err); got != tc.want {
			t.Fatalf("sourcePagesAuthorizationError(%v) = %d, want %d", tc.err, got, tc.want)
		}
	}
}

func TestSourcePagesResponseShape(t *testing.T) {
	response := sourcePagesResponse{
		SourceID:  7,
		SourceUID: "uid",
		View:      "source_current",
		Items:     []apiSourcePageResult{},
		Pagination: sourcePagesPagination{
			Limit: 100, Offset: 0, Count: 0, HasMore: false,
		},
	}
	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded["view"] != "source_current" {
		t.Fatalf("view = %v", decoded["view"])
	}
	items, ok := decoded["items"].([]interface{})
	if !ok || len(items) != 0 {
		t.Fatalf("items = %#v, want empty array", decoded["items"])
	}
}

func TestParseSourcePagesSourceID(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		want    uint64
		wantErr bool
	}{
		{"1", 1, false},
		{"9223372036854775807", 9223372036854775807, false},
		{"9223372036854775808", 0, true},
		{"18446744073709551615", 0, true},
		{"0", 0, true},
		{"-1", 0, true},
		{"", 0, true},
		{"abc", 0, true},
	} {
		got, err := parseSourcePagesSourceID(tc.raw)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("parseSourcePagesSourceID(%q) = (%d, %v), want (%d, err=%v)",
				tc.raw, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestSourcePagesHandlerRejectsNonGet(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/v1/console/source/pages?source_id=1", nil)
	recorder := httptest.NewRecorder()
	sourcePagesHandler(recorder, request)
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
	}
	if allow := recorder.Header().Get("Allow"); allow != http.MethodGet {
		t.Fatalf("Allow = %q, want %q", allow, http.MethodGet)
	}
}
