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

package crawler

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"
)

func testRobotsPolicy(t *testing.T, document string) *robotsPolicy {
	t.Helper()
	rules, err := parseRobotsDocument([]byte(document), robotsProductToken)
	if err != nil {
		t.Fatalf("parseRobotsDocument: %v", err)
	}
	return &robotsPolicy{
		origin:    "https://example.test",
		state:     robotsPolicyKnown,
		rules:     rules,
		fetchedAt: time.Now(),
	}
}

func testRobotsAllows(t *testing.T, policy *robotsPolicy, rawURL string) bool {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("url.Parse(%q): %v", rawURL, err)
	}
	return policy.allowsRequestTarget(robotsRequestTarget(parsed))
}

func TestParseRobotsGroupSelection(t *testing.T) {
	const merged = `
User-agent: theCROWler
Disallow: /first

User-agent: otherbot
Disallow: /other

User-agent: THECROWLER
Disallow: /second

User-agent: theCROWler
Disallow: /third
`
	policy := testRobotsPolicy(t, merged)
	for _, target := range []string{"/first", "/second", "/third"} {
		if testRobotsAllows(t, policy, target) {
			t.Errorf("%s: specific matching groups must be merged", target)
		}
	}
	if !testRobotsAllows(t, policy, "/other") {
		t.Error("/other: a different product token must not apply")
	}

	multiAgent := `
User-agent: otherbot
User-agent: theCROWler
Disallow: /shared
`
	if testRobotsAllows(t, testRobotsPolicy(t, multiAgent), "/shared") {
		t.Error("a group with multiple user-agent lines must apply")
	}

	wildcardOnly := `
User-agent: otherbot
Disallow: /not-ours

User-agent: *
Disallow: /wild
`
	policy = testRobotsPolicy(t, wildcardOnly)
	if testRobotsAllows(t, policy, "/wild") {
		t.Error("wildcard group must apply when no specific group matches")
	}
	if !testRobotsAllows(t, policy, "/not-ours") {
		t.Error("a non-matching specific group must not apply")
	}

	specificShadowsWildcard := `
User-agent: *
Disallow: /wild

User-agent: theCROWler
Allow: /wild
`
	policy = testRobotsPolicy(t, specificShadowsWildcard)
	if !testRobotsAllows(t, policy, "/wild") {
		t.Error("a matching specific group must replace the wildcard group")
	}

	emptySpecificGroup := `
User-agent: *
Disallow: /wild

User-agent: theCROWler
`
	if !testRobotsAllows(t, testRobotsPolicy(t, emptySpecificGroup), "/wild") {
		t.Error("an empty matching specific group implicitly allows everything")
	}

	if rules := selectRobotsRules(nil, robotsProductToken); len(rules) != 0 {
		t.Fatalf("no groups must yield no rules, got %d", len(rules))
	}
}

func TestParseRobotsSpecificityAndPrecedence(t *testing.T) {
	policy := testRobotsPolicy(t, `
User-agent: *
Disallow: /private
Allow: /private/public
Disallow: /private/public/secret
`)
	cases := map[string]bool{
		"/private":                    false,
		"/private/x":                  false,
		"/private/public":             true,
		"/private/public/x":           true,
		"/private/public/secret":      false,
		"/private/public/secret/deep": false,
		"/other":                      true,
	}
	for target, want := range cases {
		if got := testRobotsAllows(t, policy, target); got != want {
			t.Errorf("%s: allowed=%v, want %v", target, got, want)
		}
	}

	for name, document := range map[string]string{
		"disallow then allow": "User-agent: *\nDisallow: /same\nAllow: /same\n",
		"allow then disallow": "User-agent: *\nAllow: /same\nDisallow: /same\n",
	} {
		if !testRobotsAllows(t, testRobotsPolicy(t, document), "/same") {
			t.Errorf("%s: an equivalent Allow must win the tie", name)
		}
	}

	empty := testRobotsPolicy(t, "User-agent: *\nDisallow:\nAllow:\n")
	if !testRobotsAllows(t, empty, "/anything") {
		t.Error("empty Allow/Disallow values must not become match-all rules")
	}

	root := testRobotsPolicy(t, "User-agent: *\nDisallow: /\n")
	if testRobotsAllows(t, root, "/anything") {
		t.Error("Disallow: / must deny every path")
	}
}

func TestParseRobotsSpecialCharacters(t *testing.T) {
	policy := testRobotsPolicy(t, `
User-agent: *
Disallow: /*.gif$
Disallow: /wild/*/fixed
Disallow: /literal%2A
Disallow: /price%24
Disallow: /a+b(c).html
Disallow: /Case
Disallow: /dir/$
`)
	cases := map[string]bool{
		"/image.gif":           false,
		"/deep/image.gif":      false,
		"/image.gif?cache=1":   true,
		"/image.gif/":          true,
		"/wild/fixed":          true,
		"/wild//fixed":         false,
		"/wild/any/fixed":      false,
		"/wild/a/b/fixed":      false,
		"/literal*":            false,
		"/literal%2A":          false,
		"/price$":              false,
		"/a+b(c).html":         false,
		"/aab(c).html":         true,
		"/Case":                false,
		"/case":                true,
		"/dir/":                false,
		"/dir":                 true,
		"/dir/file":            true,
		"/unrelated":           true,
		"/wild/anything-else":  true,
		"/literalX":            true,
		"/price":               true,
		"/literal%2a-encoded":  false,
		"/literal%2a-encodedx": false,
	}
	for target, want := range cases {
		if got := testRobotsAllows(t, policy, target); got != want {
			t.Errorf("%s: allowed=%v, want %v", target, got, want)
		}
	}

	anchored := testRobotsPolicy(t, "User-agent: *\nDisallow: /exact$\n")
	if testRobotsAllows(t, anchored, "/exact") {
		t.Error("terminal $ must match the exact path")
	}
	if !testRobotsAllows(t, anchored, "/exact/more") || !testRobotsAllows(t, anchored, "/exact?q=1") {
		t.Error("terminal $ must not act as a prefix")
	}
}

func TestParseRobotsPercentEncoding(t *testing.T) {
	policy := testRobotsPolicy(t, `
User-agent: *
Disallow: /foo/bar/%62%61%7A
Disallow: /foo/bar/%E3%83%84
Disallow: /foo%2fbar
Disallow: /space%20here
Disallow: /query?url=https%3A%2F%2Fexample.test
`)
	cases := map[string]bool{
		"/foo/bar/baz":                          false,
		"/foo/bar/%62%61%7A":                    false,
		"/foo/bar/%E3%83%84":                    false,
		"/foo/bar/ツ":                            false,
		"/foo%2Fbar":                            false,
		"/foo%2fbar":                            false,
		"/foo/bar":                              true,
		"/space here":                           false,
		"/space%20here":                         false,
		"/query?url=https%3A%2F%2Fexample.test": false,
		"/query?url=https://example.test":       true,
	}
	for target, want := range cases {
		if got := testRobotsAllows(t, policy, target); got != want {
			t.Errorf("%s: allowed=%v, want %v", target, got, want)
		}
	}

	// RFC 9309 Figure 6: a literal special character in a URI is matched
	// through its percent-encoded spelling.
	literal := testRobotsPolicy(t, "User-agent: *\nDisallow: /path/file-with-a-%2A.html\n")
	if testRobotsAllows(t, literal, "/path/file-with-a-*.html") {
		t.Error("%2A in a rule must match a literal * in the URI")
	}
}

func TestParseRobotsLinesCommentsAndMalformedInput(t *testing.T) {
	document := "\xEF\xBB\xBF# leading comment\r\n" +
		"Disallow: /before-any-group\r\n" +
		"User-agent: *\r" +
		"Sitemap: https://example.test/sitemap.xml\n" +
		"Disallow: /blocked # trailing comment\n" +
		"this line is malformed\n" +
		"disallow /also-malformed\n" +
		"Unknown: value\n" +
		"Allow: /blocked/allowed\n"
	policy := testRobotsPolicy(t, document)
	if !testRobotsAllows(t, policy, "/before-any-group") {
		t.Error("rules before the first group must be ignored")
	}
	if testRobotsAllows(t, policy, "/blocked") {
		t.Error("a valid rule with a trailing comment must apply")
	}
	if !testRobotsAllows(t, policy, "/blocked/allowed") {
		t.Error("unknown and malformed records must not discard valid rules")
	}
	if !testRobotsAllows(t, policy, "/malformed") {
		t.Error("malformed lines must be ignored")
	}
}

func TestParseRobotsTruncationAndLimits(t *testing.T) {
	document := "User-agent: *\nDisallow: /blocked\n" +
		strings.Repeat("A", robotsMaxDocumentBytes) + "\nDisallow: /late\n"
	rules, err := parseRobotsDocument([]byte(document), robotsProductToken)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	policy := &robotsPolicy{state: robotsPolicyKnown, rules: rules, fetchedAt: time.Now()}
	if testRobotsAllows(t, policy, "/blocked") {
		t.Error("complete lines before the limit must be applied")
	}
	if !testRobotsAllows(t, policy, "/late") {
		t.Error("a directive after the truncation point must not be applied")
	}

	// A single line longer than the limit contains no complete directive.
	oneLine := strings.Repeat("x", robotsMaxDocumentBytes+10)
	if got := truncateRobotsDocument([]byte(oneLine), robotsMaxDocumentBytes); len(got) != 0 {
		t.Fatalf("a line with no terminator must yield no complete content, got %d bytes", len(got))
	}
	if _, err := parseRobotsDocument([]byte(oneLine), robotsProductToken); !errors.Is(err, errRobotsNoCompleteLn) {
		t.Fatalf("oversized single line err = %v, want %v", err, errRobotsNoCompleteLn)
	}

	var builder strings.Builder
	builder.WriteString("User-agent: *\n")
	for index := 0; index <= robotsMaxRules; index++ {
		fmt.Fprintf(&builder, "Disallow: /rule-%d\n", index)
	}
	if _, err := parseRobotsDocument([]byte(builder.String()), robotsProductToken); err == nil {
		t.Fatal("exceeding the bounded rule count must return a parse error so the policy is ignored")
	}
}

func TestCanonicalizeRobotsOctets(t *testing.T) {
	cases := map[string]string{
		"/plain/path":          "/plain/path",
		"/foo%62ar":            "/foobar",
		"/foo%2fbar":           "/foo%2Fbar",
		"/foo%2Fbar":           "/foo%2Fbar",
		"/caf%C3%A9":           "/caf%C3%A9",
		"/café":                "/caf%C3%A9",
		"/a b":                 "/a%20b",
		"/literal*":            "/literal%2A",
		"/price$":              "/price%24",
		"/already%2a":          "/already%2A",
		"/question?x=1&y=%7e":  "/question?x=1&y=~",
		"/percent%":            "/percent%",
		"/nonascii-\xff":       "/nonascii-%FF",
		"/colon:and;semi,com":  "/colon:and;semi,com",
		"/bracket[and]paren()": "/bracket[and]paren()",
	}
	for input, want := range cases {
		if got := canonicalizeRobotsOctets(input); got != want {
			t.Errorf("canonicalizeRobotsOctets(%q) = %q, want %q", input, got, want)
		}
	}
}

func FuzzParseRobotsDocument(f *testing.F) {
	for _, seed := range []string{
		"",
		"User-agent: *\nDisallow: /\n",
		"User-agent: theCROWler\nAllow: /a/*/b$\n",
		"\xEF\xBB\xBFuser-agent: *\r\ndisallow: /x\r\n",
		"# comment\nMalformed\nUser-agent:\n",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, content []byte) {
		rules, err := parseRobotsDocument(content, robotsProductToken)
		if err != nil {
			return
		}
		policy := &robotsPolicy{state: robotsPolicyKnown, rules: rules, fetchedAt: time.Now()}
		for _, target := range []string{"/", "/a", "/a/b", "/%2F", "/*", "/$", "/ä"} {
			_ = policy.allowsRequestTarget(canonicalizeRobotsOctets(target))
		}
	})
}

func TestRobotsSpecificityUsesFullCanonicalPattern(t *testing.T) {
	cases := []struct {
		name     string
		allow    string
		disallow string
		target   string
		want     bool
	}{
		{"anchor is longer than prefix", "/private", "/private$", "/private", false},
		{"anchor is not a prefix match", "/private", "/private$", "/private/more", true},
		{"anchor allow wins by length", "/private$", "/private", "/private", true},
		{"wildcard is longer than prefix", "/private", "/private*", "/private/more", false},
		{"wildcard is longer than literal", "/a/b", "/a/*b", "/a/b", false},
		{"wildcard allow wins by length", "/a/*b", "/a/b", "/a/b", true},
		{"equivalent anchor tie allows", "/same$", "/same$", "/same", true},
		{"equivalent canonical spelling allows", "/a%62", "/ab", "/ab", true},
		{"encoded wildcard is literal", "/literal%2A", "/literal*", "/literal%2A", true},
	}
	for _, tc := range cases {
		for _, order := range []string{"allow-first", "disallow-first"} {
			t.Run(tc.name+"/"+order, func(t *testing.T) {
				document := "User-agent: *\n"
				if order == "allow-first" {
					document += "Allow: " + tc.allow + "\nDisallow: " + tc.disallow + "\n"
				} else {
					document += "Disallow: " + tc.disallow + "\nAllow: " + tc.allow + "\n"
				}
				policy := testRobotsPolicy(t, document)
				if got := testRobotsAllows(t, policy, tc.target); got != tc.want {
					t.Fatalf("%s: allowed=%v, want %v", tc.target, got, tc.want)
				}
			})
		}
	}
}
