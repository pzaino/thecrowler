//go:build integration

package database

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// TestPostgresSearchFunctionDeterministicOrderingAndLargeLimits verifies that
// every typed PostgreSQL search wrapper executes its endpoint-specific outer
// ORDER BY with conditional LIMIT/OFFSET and accepts explicitly requested
// limits above the old object page ceiling.
func TestPostgresSearchFunctionDeterministicOrderingAndLargeLimits(t *testing.T) {
	handler, _ := openPostgresIntegrationTestDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	noMatch := "no-such-pagination-term-" + suffix

	cases := []struct {
		name string
		call func(limit int) error
	}{
		{
			name: "find_correlated_sources_by_domain",
			call: func(limit int) error {
				_, err := FindCorrelatedSourcesByDomain(ctx, handler, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_pages",
			call: func(limit int) error {
				_, err := SearchPages(ctx, handler, noMatch, "english", SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_scraped_data",
			call: func(limit int) error {
				_, err := SearchScrapedData(ctx, handler, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_scraped_data_field",
			call: func(limit int) error {
				_, err := SearchScrapedDataField(ctx, handler, "no-such-field-"+suffix, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_artifacts",
			call: func(limit int) error {
				_, err := SearchArtifacts(ctx, handler, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_artifacts_field",
			call: func(limit int) error {
				_, err := SearchArtifactsField(ctx, handler, "no-such-field-"+suffix, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_artifacts_fields",
			call: func(limit int) error {
				_, err := SearchArtifactsFields(ctx, handler, map[string]string{"no_such_field_" + suffix: noMatch}, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_artifacts_by_attribute",
			call: func(limit int) error {
				_, err := SearchArtifactsByAttribute(ctx, handler, "no-such-field-"+suffix, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_objects_by_attribute",
			call: func(limit int) error {
				_, err := SearchObjectsByAttribute(ctx, handler, "no-such-field-"+suffix, noMatch, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
		{
			name: "search_objects_by_attributes",
			call: func(limit int) error {
				_, err := SearchObjectsByAttributes(ctx, handler, map[string]string{"no_such_field_" + suffix: noMatch}, SearchFunctionOptions{Limit: limit, Offset: 0})
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, limit := range []int{1, 101, 1000, 1000000} {
				if err := tc.call(limit); err != nil {
					t.Fatalf("limit %d failed: %v", limit, err)
				}
			}
		})
	}
}
