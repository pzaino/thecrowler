package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseSearchFunctionQuerySourceIDBIGINT(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/v1/search/webobjects_by_source?source_id=9223372036854775807", nil)
	query, err := parseSearchFunctionQuery(request)
	if err != nil {
		t.Fatalf("parseSearchFunctionQuery() error = %v", err)
	}
	if query.SourceID != int64(9223372036854775807) {
		t.Fatalf("SourceID = %d, want max BIGINT", query.SourceID)
	}
}

func TestParseSearchFunctionQueryRejectsSourceIDOutsideBIGINT(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/v1/search/webobjects_by_source?source_id=9223372036854775808", nil)
	if _, err := parseSearchFunctionQuery(request); err == nil {
		t.Fatal("parseSearchFunctionQuery() accepted source_id outside BIGINT range")
	}
}

func TestParseSearchFunctionQuerySourceUIDLookups(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/v1/search/source_uid_by_name?source_uid=stable-uid&source_name=Example+Source&source_url=https%3A%2F%2Fexample.test", nil)
	query, err := parseSearchFunctionQuery(request)
	if err != nil {
		t.Fatalf("parseSearchFunctionQuery() error = %v", err)
	}
	if query.SourceUID != "stable-uid" || query.SourceName != "Example Source" || query.SourceURL != "https://example.test" {
		t.Fatalf("unexpected source lookup query: %#v", query)
	}
}

func TestParseSearchFunctionQueryPaginationValidation(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		wantLimit  int
		wantOffset int
		wantErr    bool
	}{
		{name: "omitted defaults parsed as zero then normalized", path: "/v1/search/webobjects_by_source?source_id=7", wantLimit: 0, wantOffset: 0},
		{name: "explicit valid values", path: "/v1/search/webobjects_by_source?source_id=7&limit=10&offset=5", wantLimit: 10, wantOffset: 5},
		{name: "limit zero", path: "/v1/search/webobjects_by_source?source_id=7&limit=0", wantLimit: 0, wantOffset: 0},
		{name: "negative limit", path: "/v1/search/webobjects_by_source?source_id=7&limit=-1", wantErr: true},
		{name: "negative offset", path: "/v1/search/webobjects_by_source?source_id=7&offset=-1", wantErr: true},
		{name: "nonnumeric limit", path: "/v1/search/webobjects_by_source?source_id=7&limit=abc", wantErr: true},
		{name: "nonnumeric offset", path: "/v1/search/webobjects_by_source?source_id=7&offset=xyz", wantErr: true},
		{name: "overflow limit", path: "/v1/search/webobjects_by_source?source_id=7&limit=999999999999999999999999999", wantErr: true},
		{name: "overflow offset", path: "/v1/search/webobjects_by_source?source_id=7&offset=999999999999999999999999999", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, tc.path, nil)
			query, err := parseSearchFunctionQuery(request)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseSearchFunctionQuery(%q) error = %v, wantErr %v", tc.path, err, tc.wantErr)
			}
			if err == nil && (query.Limit != tc.wantLimit || query.Offset != tc.wantOffset) {
				t.Fatalf("parsed pagination = (%d, %d), want (%d, %d)", query.Limit, query.Offset, tc.wantLimit, tc.wantOffset)
			}
		})
	}

	t.Run("post body", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodPost, "/v1/search/webobjects_by_source_uid",
			strings.NewReader(`{"source_uid":"source-uid","limit":25,"offset":3}`))
		query, err := parseSearchFunctionQuery(request)
		if err != nil {
			t.Fatalf("parseSearchFunctionQuery: %v", err)
		}
		if query.SourceUID != "source-uid" || query.Limit != 25 || query.Offset != 3 {
			t.Fatalf("parsed POST query = %+v", query)
		}
		for _, body := range []string{
			`{"source_uid":"source-uid","limit":-1}`,
			`{"source_uid":"source-uid","offset":-1}`,
			`{"source_uid":"source-uid","limit":"bad"}`,
			`{"source_uid":"source-uid","limit":999999999999999999999999999}`,
		} {
			request := httptest.NewRequest(http.MethodPost, "/v1/search/webobjects_by_source_uid", strings.NewReader(body))
			if _, err := parseSearchFunctionQuery(request); err == nil {
				t.Fatalf("invalid POST pagination was accepted: %s", body)
			}
		}
	})
}
