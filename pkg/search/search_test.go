package search

import (
	"strings"
	"testing"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

func TestParseAdvancedQueryMatchesLegacySemantics(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	parsed, err := engine.ParseAdvancedQuery("SELECT * FROM table WHERE ", "title:value1 summary:value2 &limit:25 &offset:5", "")
	if err != nil {
		t.Fatalf("ParseAdvancedQuery() error = %v", err)
	}
	if !strings.Contains(parsed.SQL(), "k.keyword = $3 OR k.keyword = $4") {
		t.Fatalf("SQL() = %q, want keyword equality parameters", parsed.SQL())
	}
	want := []any{"%value1%", "%value2%", "value1", "value2", 25, 5}
	got := parsed.Params()
	if len(got) != len(want) {
		t.Fatalf("Params() = %#v, want %#v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Params()[%d] = %#v, want %#v", i, got[i], want[i])
		}
	}
}

func TestSearchSelectsContentTemplateFromConfig(t *testing.T) {
	withoutContent := NewSearcher(nil, cfg.Config{})
	parsed, err := withoutContent.ParseAdvancedQuery(sqlSearchIndexBodyNoContent, "crowler", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parsed.SQL(), "'' AS content") {
		t.Fatalf("SQL() should suppress content: %q", parsed.SQL())
	}

	withConfig := cfg.Config{}
	withConfig.API.ReturnContent = true
	withContent := NewSearcher(nil, withConfig)
	parsed, err = withContent.ParseAdvancedQuery(sqlSearchIndexBody, "crowler", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(parsed.SQL(), "wo.object_content AS content") {
		t.Fatalf("SQL() should return content: %q", parsed.SQL())
	}
}

func TestWebObjectsBySourceIDQueryUsesBIGINTParameter(t *testing.T) {
	if !strings.Contains(sqlWebObjectsBySourceID, "ssi.source_id = $1") {
		t.Fatalf("query does not filter source_id with a parameter: %q", sqlWebObjectsBySourceID)
	}
	if !strings.Contains(sqlWebObjectsBySourceID, "SourceSearchIndex AS ssi") {
		t.Fatalf("query does not join SourceSearchIndex: %q", sqlWebObjectsBySourceID)
	}
	if !strings.Contains(sqlWebObjectsBySourceID, "s.source_uid") {
		t.Fatalf("query does not return source_uid: %q", sqlWebObjectsBySourceID)
	}
}

func TestSourceWebObjectQueriesJoinSearchIndexForPageURL(t *testing.T) {
	queries := map[string]string{
		"source_id":  sqlWebObjectsBySourceID,
		"source_uid": sqlWebObjectsBySourceUID,
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			for _, fragment := range []string{
				"SearchIndex AS si ON woi.index_id = si.index_id",
				"si.page_url",
				"wo.object_link",
				"wo.details",
			} {
				if !strings.Contains(query, fragment) {
					t.Fatalf("%s query missing %q: %s", name, fragment, query)
				}
			}
			if strings.Index(query, "si.page_url") > strings.Index(query, "wo.object_link") {
				t.Fatalf("%s query projects page_url after object_link: %s", name, query)
			}
			if strings.Contains(query, "LEFT JOIN\n    SearchIndex AS si") {
				t.Fatalf("%s query must require the indexed page association: %s", name, query)
			}
		})
	}
}

func TestSourceWebObjectQueriesUseDeterministicBoundedAssociations(t *testing.T) {
	queries := map[string]string{
		"source_id":  sqlWebObjectsBySourceID,
		"source_uid": sqlWebObjectsBySourceUID,
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			for _, fragment := range []string{
				"WITH source_associations AS",
				"LIMIT $2 OFFSET $3",
				"ROW_NUMBER() OVER",
				"COUNT(*) OVER ()",
				"page_position < $2",
				"association_count >= $2",
				"ORDER BY",
				"wo.created_at DESC",
				"wo.object_id DESC",
				"si.index_id DESC",
			} {
				if !strings.Contains(query, fragment) {
					t.Fatalf("%s query missing %q: %s", name, fragment, query)
				}
			}
			limitPosition := strings.Index(query, "LIMIT $2 OFFSET $3")
			if limitPosition < 0 {
				t.Fatalf("%s query has no LIMIT/OFFSET clause", name)
			}
			payloadPosition := strings.Index(query, "wo.object_content")
			if payloadPosition <= limitPosition {
				t.Fatalf("%s query loads full object payload before paging associations", name)
			}
			if strings.Contains(query[:limitPosition], "wo.object_content") ||
				strings.Contains(query[:limitPosition], "wo.object_html") ||
				strings.Contains(query[:limitPosition], "wo.details") {
				t.Fatalf("%s association page loads large payload columns: %s", name, query)
			}
		})
	}
}

func TestGenericWebObjectQueryProjectionRemainsUnchanged(t *testing.T) {
	if strings.Contains(sqlWebObjectsBody, "si.page_url") {
		t.Fatalf("generic webobject projection unexpectedly changed: %s", sqlWebObjectsBody)
	}
	if strings.Contains(sqlWebObjectsBody, "page_url") {
		t.Fatalf("generic webobject projection unexpectedly selects page_url: %s", sqlWebObjectsBody)
	}
}

func TestSourceUIDQueriesUseParametersAndReturnStableIdentifier(t *testing.T) {
	queries := map[string]struct {
		query     string
		filter    string
		wantJoin  string
		wantOrder string
	}{
		"web objects": {
			query:     sqlWebObjectsBySourceUID,
			filter:    "s.source_uid = $1",
			wantJoin:  "SourceSearchIndex AS ssi",
			wantOrder: "wo.created_at DESC",
		},
		"name lookup": {
			query:     sqlSourceUIDByName,
			filter:    "LOWER(name) = LOWER($1)",
			wantJoin:  "source_uid, name, url",
			wantOrder: "source_id",
		},
		"URL lookup": {
			query:     sqlSourceUIDByURL,
			filter:    "LOWER(url) = LOWER($1)",
			wantJoin:  "source_uid, name, url",
			wantOrder: "source_id",
		},
	}
	for name, test := range queries {
		t.Run(name, func(t *testing.T) {
			for _, fragment := range []string{test.filter, test.wantJoin, test.wantOrder} {
				if !strings.Contains(test.query, fragment) {
					t.Fatalf("query %q does not contain %q", test.query, fragment)
				}
			}
		})
	}
}

func TestTrackableSearchQueriesReturnSourceUID(t *testing.T) {
	queries := map[string]string{
		"pages":            sqlSearchIndexBody,
		"pages_no_content": sqlSearchIndexBodyNoContent,
		"screenshots":      sqlScreenshotBody,
		"web_objects":      sqlWebObjectsBody,
		"scraped_data":     sqlScrapedDataBody,
		"correlated_sites": sqlCorrelatedSitesBody,
		"net_info":         sqlNetInfoBody,
		"http_info":        sqlHTTPInfoBody,
	}
	for name, query := range queries {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(query, "source_uid") {
				t.Fatalf("query does not return source_uid: %q", query)
			}
		})
	}
}

func TestCorrelatedSitesQueryDoesNotAppendDanglingWhere(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	parsed, err := engine.ParseAdvancedQuery(sqlCorrelatedSitesBody, "example.com", "self-contained")
	if err != nil {
		t.Fatalf("ParseAdvancedQuery returned error: %v", err)
	}
	if strings.HasSuffix(strings.TrimSpace(parsed.SQL()), "WHERE") {
		t.Fatalf("correlated-sites query has a dangling WHERE clause: %q", parsed.SQL())
	}
}

func TestParseSelfContainedSearchInputUsesRawDomainAndPagination(t *testing.T) {
	tests := []struct {
		name       string
		input      string
		wantDomain string
		wantLimit  int
		wantOffset int
	}{
		{name: "plain domain", input: "example.com", wantDomain: "example.com", wantLimit: 10, wantOffset: 0},
		{name: "spaced modifiers", input: "example.com &limit:25 &offset:5", wantDomain: "example.com", wantLimit: 25, wantOffset: 5},
		{name: "attached modifiers", input: "example.com&limit:30&offset:7", wantDomain: "example.com", wantLimit: 30, wantOffset: 7},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotDomain, gotLimit, gotOffset, err := parseSelfContainedSearchInput(test.input)
			if err != nil {
				t.Fatalf("parseSelfContainedSearchInput() error = %v", err)
			}
			if gotDomain != test.wantDomain || gotLimit != test.wantLimit || gotOffset != test.wantOffset {
				t.Fatalf("parseSelfContainedSearchInput() = (%q, %d, %d), want (%q, %d, %d)", gotDomain, gotLimit, gotOffset, test.wantDomain, test.wantLimit, test.wantOffset)
			}
		})
	}
}

func TestCorrelatedSitesDirectQueryUsesTypedPaginationParameters(t *testing.T) {
	domain, limit, offset, err := parseSelfContainedSearchInput("example.com &limit:25 &offset:5")
	if err != nil {
		t.Fatal(err)
	}
	sqlQuery := sqlCorrelatedSitesBody + " ORDER BY created_at DESC, source_id DESC, url ASC, order_netinfo_id DESC NULLS LAST, order_httpinfo_id DESC NULLS LAST LIMIT $2 OFFSET $3;"
	params := []any{domain, limit, offset}
	if params[0] != "example.com" {
		t.Fatalf("domain parameter = %#v, want raw domain", params[0])
	}
	if !strings.Contains(sqlQuery, "find_correlated_sources_by_domain($1)") {
		t.Fatalf("correlated-sites query does not pass the domain as $1: %q", sqlQuery)
	}
	if !strings.Contains(sqlQuery, "LIMIT $2 OFFSET $3") {
		t.Fatalf("correlated-sites query does not use contiguous typed pagination placeholders: %q", sqlQuery)
	}
}

func TestParsedQueryAccessorsReturnDefensiveParamsCopy(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	parsed, err := engine.ParseAdvancedQuery("SELECT 1 WHERE ", "crowler", "")
	if err != nil {
		t.Fatal(err)
	}
	params := parsed.Params()
	params[0] = "changed"
	if parsed.Params()[0] == "changed" {
		t.Fatal("Params returned the ParsedQuery backing slice")
	}
	if parsed.Limit() != 10 || parsed.Offset() != 0 {
		t.Fatalf("pagination = (%d, %d), want (10, 0)", parsed.Limit(), parsed.Offset())
	}
}

func TestParseAdvancedQueryPaginationModifiers(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	tests := []struct {
		name       string
		query      string
		wantLimit  int
		wantOffset int
	}{
		{name: "colon modifiers with spaces", query: "login &limit:25 &offset:2", wantLimit: 25, wantOffset: 2},
		{name: "equals modifiers with spaces", query: "login &limit=30 &offset=3", wantLimit: 30, wantOffset: 3},
		{name: "colon modifiers attached", query: "login&limit:35&offset:4", wantLimit: 35, wantOffset: 4},
		{name: "equals modifiers attached", query: "login&limit=40&offset=5", wantLimit: 40, wantOffset: 5},
		{name: "offset only", query: "login &offset:2", wantLimit: 10, wantOffset: 2},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := engine.ParseAdvancedQuery("SELECT * FROM table WHERE ", test.query, "")
			if err != nil {
				t.Fatalf("ParseAdvancedQuery() error = %v", err)
			}
			if parsed.Limit() != test.wantLimit || parsed.Offset() != test.wantOffset {
				t.Fatalf(
					"pagination = (%d, %d), want (%d, %d)",
					parsed.Limit(),
					parsed.Offset(),
					test.wantLimit,
					test.wantOffset,
				)
			}

			params := parsed.Params()
			if got := params[len(params)-2]; got != test.wantLimit {
				t.Errorf("limit parameter = %v, want %d", got, test.wantLimit)
			}
			if got := params[len(params)-1]; got != test.wantOffset {
				t.Errorf("offset parameter = %v, want %d", got, test.wantOffset)
			}
			if strings.Contains(parsed.SQL(), "offset") || strings.Contains(parsed.SQL(), "limit") {
				t.Errorf("SQL() contains pagination modifier as a search term: %q", parsed.SQL())
			}
		})
	}
}

func TestParseAdvancedQueryKeepsURLQueryStringTogether(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	input := "https://www.cyaraportal.us/cyarawebidentity/login?ReturnUrl=/cyarawebidentity/connect/authorize/callback?client_id=cyara.web.portal&response_type=id_token%20token&scope=accounts%20openid%20profile&state=authentication-properties"

	parsed, err := engine.ParseAdvancedQuery("SELECT * FROM table WHERE ", input, "")
	if err != nil {
		t.Fatalf("ParseAdvancedQuery() error = %v", err)
	}

	params := parsed.Params()
	if got, want := params[0], "%"+strings.ToLower(input)+"%"; got != want {
		t.Fatalf("search parameter = %#v, want %#v", got, want)
	}
	if got := strings.Count(parsed.SQL(), "LOWER(page_url) LIKE"); got != 1 {
		t.Fatalf("SQL() has %d URL conditions, want 1: %q", got, parsed.SQL())
	}
}

func TestParseAdvancedQueryPreservesLiteralURLQueryParametersNamedLimitAndOffset(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	input := "https://example.com/login?first=one&second=two&limit=7&offset=3"

	parsed, err := engine.ParseAdvancedQuery("SELECT * FROM table WHERE ", input, "")
	if err != nil {
		t.Fatalf("ParseAdvancedQuery() error = %v", err)
	}

	params := parsed.Params()
	if got, want := params[0], "%"+strings.ToLower(input)+"%"; got != want {
		t.Fatalf("search parameter = %#v, want %#v", got, want)
	}
	if parsed.Limit() != DefaultObjectPageLimit || parsed.Offset() != 0 {
		t.Fatalf("pagination = (%d, %d), want (%d, 0)", parsed.Limit(), parsed.Offset(), DefaultObjectPageLimit)
	}
}

func TestParseAdvancedQueryExplicitPageOverridesEmbeddedModifiers(t *testing.T) {
	engine := NewSearcher(nil, cfg.Config{})
	parsed, err := engine.ParseAdvancedQueryWithPage(
		"SELECT * FROM table WHERE ",
		"login &limit:25 &offset:5",
		"",
		PageOverride{Limit: 1000, LimitSet: true, Offset: 0, OffsetSet: true},
	)
	if err != nil {
		t.Fatalf("ParseAdvancedQueryWithPage() error = %v", err)
	}
	if parsed.Limit() != 1000 || parsed.Offset() != 0 {
		t.Fatalf("pagination = (%d, %d), want (1000, 0)", parsed.Limit(), parsed.Offset())
	}
}
