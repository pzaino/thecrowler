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
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// The parser in this file is intentionally pure: it performs no network or
// browser work, reads no configuration and mutates no state. It implements the
// group/rule grammar and the path matcher described by RFC 9309 sections
// 2.2-2.2.4. Callers own acquisition and policy storage.
const (
	// robotsProductToken is the stable product token used to select the
	// applicable group. It is a deliberate protocol constant: source
	// configuration, pages and browser output can never change it.
	robotsProductToken = "theCROWler"

	// robotsMaxDocumentBytes bounds the parsed document. RFC 9309 requires
	// supporting at least 500 KiB; 512 KiB gives a small safety margin.
	robotsMaxDocumentBytes = 512 * 1024

	// robotsMaxRules bounds the number of compiled rules. A document below
	// robotsMaxDocumentBytes can normally express far fewer rules than this,
	// so exceeding the limit indicates a hostile or pathological file. The
	// parser returns an error so the caller records the document as
	// unavailable and ignores it rather than silently applying a truncated
	// rule set.
	robotsMaxRules = 10000

	// robotsMaxRedirects is the minimum consecutive redirect count RFC 9309
	// asks crawlers to follow. A longer chain observed through browser network
	// events is recorded as an unavailable policy and ignored at admission.
	robotsMaxRedirects = 5
)

var (
	errRobotsRuleLimit    = errors.New("robots.txt rule limit exceeded")
	errRobotsNoCompleteLn = errors.New("robots.txt document has no complete line within the parse limit")
)

// robotsRule is one compiled Allow or Disallow directive.
//
// Literal prefix rules (the common case) are matched without the regular
// expression engine. Wildcard and end-anchored patterns carry a compiled
// expression built only from quoted literal segments plus REP's `*` and `$`,
// never from arbitrary remote regular expressions.
type robotsRule struct {
	allow       bool
	specificity int
	literal     string
	expression  *regexp.Regexp
}

func (r robotsRule) matches(target string) bool {
	if r.expression == nil {
		return strings.HasPrefix(target, r.literal)
	}
	return r.expression.MatchString(target)
}

type robotsGroup struct {
	agents []string
	rules  []robotsRule
}

// parseRobotsDocument parses a robots.txt document and returns the rules that
// apply to the given product token. A syntactically malformed line is ignored
// while the remaining valid rules are retained, as required by RFC 9309
// section 2.3.1.5. An error is returned only when the bounded input/rule
// limits make interpretation unsafe; the caller records the document as an
// unavailable policy and ignores it rather than applying a partial rule set.
func parseRobotsDocument(content []byte, token string) ([]robotsRule, error) {
	if len(content) == 0 {
		return nil, nil
	}
	if len(content) > robotsMaxDocumentBytes {
		content = truncateRobotsDocument(content, robotsMaxDocumentBytes)
		if len(content) == 0 {
			// An oversized single line cannot be interpreted as a complete
			// directive. Return a parse error so the caller records an
			// unavailable policy instead of a successfully parsed empty file.
			return nil, errRobotsNoCompleteLn
		}
	}
	content = bytes.TrimPrefix(content, []byte{0xEF, 0xBB, 0xBF})

	groups := make([]robotsGroup, 0, 4)
	current := robotsGroup{}
	hasRules := false
	ruleCount := 0

	flush := func() {
		if len(current.agents) > 0 || len(current.rules) > 0 {
			groups = append(groups, current)
		}
		current = robotsGroup{}
		hasRules = false
	}

	for _, rawLine := range splitRobotsLines(content) {
		line := stripRobotsComment(rawLine)
		line = strings.Trim(line, " \t")
		if line == "" {
			continue
		}

		separator := strings.IndexByte(line, ':')
		if separator < 0 {
			// Malformed line: ignore it without terminating the group.
			continue
		}
		key := strings.ToLower(strings.Trim(line[:separator], " \t"))
		value := strings.Trim(line[separator+1:], " \t")

		switch key {
		case "user-agent":
			if hasRules {
				flush()
			}
			if value != "" {
				current.agents = append(current.agents, value)
			}
		case "allow", "disallow":
			if len(current.agents) == 0 {
				// RFC 9309 section 2.2.2: rules outside any group are ignored.
				continue
			}
			hasRules = true
			if value == "" {
				// An empty directive is not a match-all rule.
				continue
			}
			rule, ok := compileRobotsRule(value, key == "allow")
			if !ok {
				continue
			}
			ruleCount++
			if ruleCount > robotsMaxRules {
				return nil, fmt.Errorf("%w: more than %d rules", errRobotsRuleLimit, robotsMaxRules)
			}
			current.rules = append(current.rules, rule)
		default:
			// Unknown records (for example Sitemap) must not terminate a
			// group and must not interfere with valid rules.
			continue
		}
	}
	flush()

	return selectRobotsRules(groups, token), nil
}

// selectRobotsRules combines every group whose user-agent value matches the
// product token exactly (case-insensitively). Only when no such group exists
// are `*` groups combined. If neither exists, no rules apply.
func selectRobotsRules(groups []robotsGroup, token string) []robotsRule {
	var specific []robotsRule
	var wildcard []robotsRule
	specificGroup := false
	wildcardGroup := false

	for _, group := range groups {
		groupSpecific := false
		groupWildcard := false
		for _, agent := range group.agents {
			agent = strings.TrimSpace(agent)
			switch {
			case agent == "":
				continue
			case agent == "*":
				groupWildcard = true
			case strings.EqualFold(agent, token):
				groupSpecific = true
			}
		}
		if groupSpecific {
			specificGroup = true
			specific = append(specific, group.rules...)
		}
		if groupWildcard {
			wildcardGroup = true
			wildcard = append(wildcard, group.rules...)
		}
	}

	if specificGroup {
		return specific
	}
	if wildcardGroup {
		return wildcard
	}
	return nil
}

// compileRobotsRule translates one REP path pattern into a matcher without
// accepting regular expression syntax from the document. Specificity follows
// the established longest-pattern interpretation of RFC 9309: the number of
// octets in the canonicalized REP pattern, including each wildcard and the
// optional terminal anchor. A literal encoded %2A or %24 is not syntax and is
// counted as its encoded octets.
func compileRobotsRule(pattern string, allow bool) (robotsRule, bool) {
	if pattern == "" {
		return robotsRule{}, false
	}

	anchored := false
	if strings.HasSuffix(pattern, "$") {
		anchored = true
		pattern = strings.TrimSuffix(pattern, "$")
	}

	segments := strings.Split(pattern, "*")
	canonical := make([]string, 0, len(segments))
	specificity := 0
	for index, segment := range segments {
		escaped := canonicalizeRobotsOctets(segment)
		canonical = append(canonical, escaped)
		if index > 0 {
			specificity++ // the REP wildcard octet between segments
		}
		specificity += len(escaped)
	}
	if anchored {
		specificity++ // the terminal anchor octet
	}

	rule := robotsRule{allow: allow, specificity: specificity}
	if len(segments) == 1 && !anchored {
		rule.literal = canonical[0]
		return rule, true
	}

	var expression strings.Builder
	expression.WriteString("^")
	for index, segment := range canonical {
		if index > 0 {
			expression.WriteString(".*")
		}
		expression.WriteString(regexp.QuoteMeta(segment))
	}
	if anchored {
		expression.WriteString("$")
	}
	compiled, err := regexp.Compile(expression.String())
	if err != nil {
		// QuoteMeta plus literal `.*`/`$` cannot produce an invalid
		// expression; treat an impossible failure as a malformed rule.
		return robotsRule{}, false
	}
	rule.expression = compiled
	return rule, true
}

// splitRobotsLines accepts LF, CRLF and lone CR line endings.
func splitRobotsLines(content []byte) []string {
	normalized := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	normalized = bytes.ReplaceAll(normalized, []byte("\r"), []byte("\n"))
	return strings.Split(string(normalized), "\n")
}

// stripRobotsComment removes everything from the first comment marker. The
// marker cannot be expressed inside a pattern except as %23, which is not
// touched by this function.
func stripRobotsComment(line string) string {
	if index := strings.IndexByte(line, '#'); index >= 0 {
		return line[:index]
	}
	return line
}

// truncateRobotsDocument keeps only complete lines up to limit bytes so an
// incomplete final directive is never interpreted as complete. A document with
// no line terminator at all yields no content.
func truncateRobotsDocument(content []byte, limit int) []byte {
	if len(content) <= limit {
		return content
	}
	window := content[:limit]
	lf := bytes.LastIndexByte(window, '\n')
	cr := bytes.LastIndexByte(window, '\r')
	switch {
	case lf >= 0 && lf >= cr:
		return content[:lf+1]
	case cr >= 0:
		return content[:cr+1]
	default:
		return nil
	}
}

// canonicalizeRobotsOctets implements the RFC 9309 comparison encoding:
// unreserved ASCII octets stay literal, percent-encoded unreserved octets are
// decoded, percent-encoded reserved/outside-range octets keep their encoded
// form with uppercase hex, and raw octets outside printable ASCII (including
// UTF-8 continuation bytes) are percent-encoded. Reserved characters keep
// their literal spelling when they appear literally, so `/`, `?` and `=` in a
// rule still describe the URI request target. REP's own special characters
// (`*` and `$`) are always encoded on both sides: the pattern compiler has
// already consumed their wildcard/anchor meaning before reaching here, and a
// literal one in a URI must be matched through its %2A/%24 spelling.
func canonicalizeRobotsOctets(value string) string {
	if value == "" {
		return value
	}
	const upperHex = "0123456789ABCDEF"
	var builder strings.Builder
	builder.Grow(len(value))
	for index := 0; index < len(value); index++ {
		current := value[index]
		if current == '%' && index+2 < len(value) {
			high, highOK := robotsHexValue(value[index+1])
			low, lowOK := robotsHexValue(value[index+2])
			if highOK && lowOK {
				decoded := high<<4 | low
				if isRobotsUnreserved(decoded) {
					builder.WriteByte(decoded)
				} else {
					builder.WriteByte('%')
					builder.WriteByte(upperHex[decoded>>4])
					builder.WriteByte(upperHex[decoded&0x0F])
				}
				index += 2
				continue
			}
		}
		if isRobotsUnreserved(current) ||
			(current >= 0x21 && current <= 0x7E && current != '*' && current != '$') {
			builder.WriteByte(current)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(upperHex[current>>4])
		builder.WriteByte(upperHex[current&0x0F])
	}
	return builder.String()
}

func isRobotsUnreserved(value byte) bool {
	return (value >= 'a' && value <= 'z') ||
		(value >= 'A' && value <= 'Z') ||
		(value >= '0' && value <= '9') ||
		value == '-' || value == '.' || value == '_' || value == '~'
}

func robotsHexValue(value byte) (byte, bool) {
	switch {
	case value >= '0' && value <= '9':
		return value - '0', true
	case value >= 'a' && value <= 'f':
		return value - 'a' + 10, true
	case value >= 'A' && value <= 'F':
		return value - 'A' + 10, true
	default:
		return 0, false
	}
}
