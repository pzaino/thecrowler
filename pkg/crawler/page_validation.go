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
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	exi "github.com/pzaino/thecrowler/v2/pkg/exprterpreter"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

// Typed errors so callers can react.
var (
	ErrValidationNotSatisfied = errors.New("validation not satisfied") // no explicit retry; caller decides
	ErrValidationSkip         = errors.New("validation skip")
	ErrValidationFail         = errors.New("validation fail")
	ErrValidationLogOnly      = errors.New("validation log only")
)

// ValidationAction expresses what the caller should do if the page didn't validate.
type ValidationAction string

const (
	VANone    ValidationAction = "none"     // no explicit action; caller's general retry policy applies
	VARetry   ValidationAction = "retry"    // rule asks to retry
	VASkip    ValidationAction = "skip"     // skip this page
	VAFail    ValidationAction = "fail"     // mark invalid and abort
	VALogOnly ValidationAction = "log_only" // log once, then treat as valid
)

// ValidationStatus is a pure decision object. No reloads, no logs here.
type ValidationStatus struct {
	Valid      bool             // true when the page is considered valid per rules
	Configured bool             // true when a validation group matched this document
	Action     ValidationAction // action to take if not Valid (or special case log_only)
	RetryKey   string           // stable key for per-rule retry budget (e.g. "g0.v2" or "g1")
	MaxRetries int              // per-rule retry budget to honor when Action=retry
	Reason     string           // optional, human-readable note for debugging
}

// When a rule asks to retry, we return this typed error.
// The caller tracks how many times a given Key has been retried.
type retryDirective struct {
	Key string // unique key for this rule or specific validation
	Max int    // max retries requested by the rule
}

func (e *retryDirective) Error() string { return "validation retry requested" }

type loadValidationConfig = cfg.LoadValidationConfig

// One URL pattern, many validations.
type validationGroup = cfg.LoadValidationGroup

// One validation is a set of DOM checks.
type validation = cfg.LoadValidation

// Select elements, then evaluate conditions against them.
type domCheck = cfg.LoadValidationDOMCheck

// A single condition evaluated against the selected element set.
type domCondition = cfg.LoadValidationDOMCondition

func ApplyLoadValidation(ctx *ProcessContext, wd *vdi.WebDriver, level int) (ValidationStatus, error) {
	var st ValidationStatus

	// Pull config
	ccfg, ok := ctx.srcCfg["crawling_config"].(map[string]interface{})
	if !ok {
		st.Valid = true // neutral pass
		return st, nil
	}
	rawLV, ok := ccfg["load_validation"]
	if !ok {
		st.Valid = true
		return st, nil
	}

	b, err := json.Marshal(rawLV)
	if err != nil {
		st.Valid = true
		return st, nil
	}
	var lv loadValidationConfig
	if err := json.Unmarshal(b, &lv); err != nil {
		st.Valid = true
		return st, nil
	}
	if len(lv.Groups) == 0 {
		st.Valid = true
		return st, nil
	}

	curURL, err := (*wd).CurrentURL()
	if err != nil {
		st.Valid = true
		return st, nil
	}
	seedSite := ""
	if v, ok := ccfg["site"].(string); ok {
		seedSite = v
	}

	// First-match-wins across groups.
	for gIdx, g := range lv.Groups {
		if !groupInScope(g.Scope, seedSite, curURL, level) {
			continue
		}
		re, gre := regexp.Compile(g.URLPattern)
		if gre != nil || !re.MatchString(curURL) {
			continue
		}
		st.Configured = true

		anySatisfies := g.AnyValidationSatisfies == nil || *g.AnyValidationSatisfies
		var pendingRetry *ValidationStatus
		passed := false
		failed := false
		var firstEvalErr error

		for vIdx, v := range g.Validations {
			ok, verr := evaluateDOMChecksWithMode(ctx, wd, v.DOMChecks, v.AllChecksMustPass)
			switch {
			case verr != nil:
				if firstEvalErr == nil {
					firstEvalErr = verr
				}
			case ok:
				passed = true
			default:
				failed = true
				if strings.EqualFold(v.OnFail, "retry") && v.MaxRetries > 0 && pendingRetry == nil {
					pendingRetry = &ValidationStatus{
						Valid:      false,
						Configured: true,
						Action:     VARetry,
						RetryKey:   fmt.Sprintf("g%d.v%d", gIdx, vIdx),
						MaxRetries: v.MaxRetries,
						Reason:     "per-validation retry",
					}
				}
			}
		}

		if anySatisfies {
			if passed {
				st.Valid = true
				return st, nil
			}
			// A normal failed assertion must not be hidden by an unrelated
			// evaluation error. Apply on_fail when at least one validation
			// executed and did not match.
			if !failed && firstEvalErr != nil {
				if fatal := validationFatalError(ctx, firstEvalErr); fatal != nil {
					return st, fatal
				}
				st.Valid = true
				st.Reason = "validation evaluation error; fail-open"
				return st, nil
			}
		} else {
			if failed {
				// AND semantics: one proven non-match disproves the group even
				// if another check could not be evaluated.
			} else if firstEvalErr != nil {
				if fatal := validationFatalError(ctx, firstEvalErr); fatal != nil {
					return st, fatal
				}
				st.Valid = true
				st.Reason = "validation evaluation error; fail-open"
				return st, nil
			} else {
				st.Valid = true
				return st, nil
			}
		}

		// Prefer per-validation retry if available.
		if pendingRetry != nil {
			return *pendingRetry, nil
		}

		// Apply group-level on_fail.
		switch strings.ToLower(strings.TrimSpace(g.OnFail)) {
		case "retry":
			if g.MaxRetries > 0 {
				return ValidationStatus{
					Valid:      false,
					Configured: true,
					Action:     VARetry,
					RetryKey:   fmt.Sprintf("g%d", gIdx),
					MaxRetries: g.MaxRetries,
					Reason:     "group retry",
				}, nil
			}
			return ValidationStatus{Valid: false, Configured: true, Action: VANone, Reason: "group retry without budget"}, nil
		case "skip":
			return ValidationStatus{Valid: false, Configured: true, Action: VASkip}, nil
		case "log_only":
			// Caller logs once, then proceeds as valid.
			return ValidationStatus{Valid: true, Configured: true, Action: VALogOnly}, nil
		case "mark_invalid":
			return ValidationStatus{Valid: false, Configured: true, Action: VAFail}, nil
		default:
			// No explicit action: let the caller's general retry policy decide.
			return ValidationStatus{Valid: false, Configured: true, Action: VANone}, nil
		}
	}

	// No group matched → neutral pass
	st.Valid = true
	return st, nil
}

func validationFatalError(ctx *ProcessContext, err error) error {
	if ctx != nil {
		if fenceErr := ctx.checkCrawlFence(); fenceErr != nil {
			return fenceErr
		}
	}
	if isWebDriverSessionUnavailable(err) {
		return fmt.Errorf("page validation requires a live WebDriver session: %w", err)
	}
	return nil
}

// validateClickedDocument applies the source validation policy to a document
// reached through a human click or right-click. A click is never replayed to
// satisfy a validation retry budget; the mode-specific limitation is returned
// as a normal page failure instead.
func (ctx *ProcessContext) validateClickedDocument() error {
	status, evalErr := ApplyLoadValidation(ctx, &ctx.wd, 1)
	ctx.setCurrentDocumentValidation(status)
	if evalErr != nil {
		return fmt.Errorf("page validation evaluation failed: %w", evalErr)
	}
	if status.Valid {
		if status.Action == VALogOnly {
			cmn.DebugMsg(cmn.DbgLvlWarn, "load_validation -> log_only: %s", status.Reason)
		}
		return nil
	}
	switch status.Action {
	case VASkip:
		return fmt.Errorf("page skipped by validation")
	case VAFail:
		return fmt.Errorf("page validation failed")
	case VARetry:
		return fmt.Errorf("page validation requested a retry; click retries are not performed")
	default:
		return fmt.Errorf("page validation failed")
	}
}

func evalValidationGroup(ctx *ProcessContext, wd *vdi.WebDriver, g validationGroup) (bool, error) {
	// Default OR across validations. A proven pass wins; without a pass, an
	// evaluation error is reported rather than converted into a normal failure.
	var firstErr error
	for idx, v := range g.Validations {
		ok, err := evalOneValidation(ctx, wd, v)
		if ok {
			return true, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
		cmn.DebugMsg(cmn.DbgLvlDebug3, "validation #%d failed: %v", idx, err)
	}
	return false, firstErr
}

func evalOneValidation(ctx *ProcessContext, wd *vdi.WebDriver, v validation) (bool, error) {
	attempts := 1
	if strings.EqualFold(v.OnFail, "retry") && v.MaxRetries > 0 {
		attempts = v.MaxRetries + 1
	}
	var last error
	for i := 0; i < attempts; i++ {
		ok, err := evaluateDOMChecksWithMode(ctx, wd, v.DOMChecks, v.AllChecksMustPass)
		if ok {
			return true, nil
		}
		last = err
		// brief settle time between retries of the same validation
		if i < attempts-1 {
			if _, sleepErr := vdiSleep(ctx, 0.8); sleepErr != nil {
				return false, sleepErr
			}
		}
	}
	return false, last
}

func evaluateDOMChecksWithMode(ctx *ProcessContext, wd *vdi.WebDriver, checks []domCheck, allMust bool) (bool, error) {
	if len(checks) == 0 {
		return true, nil
	}

	var firstErr error
	failed := false
	for i, dc := range checks {
		// Optional per-check wait.
		if strings.TrimSpace(dc.Timeout) != "" {
			sec := exi.GetFloat(dc.Timeout)
			if sec > 0 {
				if _, sleepErr := vdiSleep(ctx, sec); sleepErr != nil {
					return false, sleepErr
				}
			}
		}
		if err := ctx.requireSessionCommand(); err != nil {
			return false, err
		}
		elems, err := (*wd).FindElements(vdi.ByCSSSelector, dc.Selector)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("check %d lookup: %w", i, err)
			}
			continue
		}

		ok, evalErr := evalDomCheck(ctx, wd, dc, elems)
		if evalErr != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("check %d: %w", i, evalErr)
			}
			continue
		}
		if ok {
			if !allMust {
				return true, nil
			}
			continue
		}
		failed = true
		if allMust {
			// AND: a proven non-match disproves the checks even if another
			// check could not be evaluated.
			return false, nil
		}
	}

	if allMust {
		if failed {
			return false, nil
		}
		if firstErr != nil {
			return false, firstErr
		}
		return true, nil
	}

	// OR: a pass already returned true. Without a pass, an evaluation error
	// means the result is unknown; otherwise every check was evaluated and did
	// not match.
	if firstErr != nil {
		return false, firstErr
	}
	return false, nil
}

func evalDomCheck(_ *ProcessContext, _ *vdi.WebDriver, dc domCheck, elems []vdi.WebElement) (bool, error) {
	// Default behavior if no conditions were specified: "exists >= 1".
	if len(dc.Conditions) == 0 {
		return len(elems) >= 1, nil
	}

	// ANY-of conditions passes the check. A pass wins over an unrelated error;
	// without a pass, an error means the result is unknown.
	var firstErr error
	for _, cond := range dc.Conditions {
		ok, err := evalConditionOnElements(cond, elems)
		if ok {
			return true, nil
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if firstErr != nil {
		return false, firstErr
	}
	return false, nil
}

func evalConditionOnElements(cond domCondition, elems []vdi.WebElement) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(cond.Type)) {
	case "exists":
		min := 1
		if cond.MinCount != nil {
			min = *cond.MinCount
		}
		if min < 0 {
			return false, fmt.Errorf("exists: min_count must be non-negative")
		}
		return len(elems) >= min, nil

	case "not_exists":
		return len(elems) == 0, nil

	case "count":
		min := 0
		if cond.MinCount != nil {
			min = *cond.MinCount
		}
		max := -1
		if cond.MaxCount != nil {
			max = *cond.MaxCount
		}
		if min < 0 || (cond.MaxCount != nil && max < 0) {
			return false, fmt.Errorf("count: limits must be non-negative")
		}
		n := len(elems)
		if n < min {
			return false, nil
		}
		if max >= 0 && n > max {
			return false, nil
		}
		return true, nil

	case "text":
		if cond.Pattern == "" {
			return false, fmt.Errorf("text: missing pattern")
		}
		re, err := regexp.Compile(cond.Pattern)
		if err != nil {
			return false, fmt.Errorf("text: bad regex: %v", err)
		}
		evaluated := false
		var firstErr error
		for _, e := range elems {
			t, textErr := e.Text()
			if textErr != nil {
				if firstErr == nil {
					firstErr = textErr
				}
				continue
			}
			evaluated = true
			if re.MatchString(strings.TrimSpace(t)) {
				return true, nil
			}
		}
		if !evaluated && firstErr != nil {
			return false, fmt.Errorf("text: reading elements: %w", firstErr)
		}
		return false, nil

	case "attribute":
		if cond.Attribute == "" || cond.Pattern == "" {
			return false, fmt.Errorf("attribute: missing attribute or pattern")
		}
		re, err := regexp.Compile(cond.Pattern)
		if err != nil {
			return false, fmt.Errorf("attribute: bad regex: %v", err)
		}
		evaluated := false
		var firstErr error
		for _, e := range elems {
			val, attrErr := e.GetAttribute(cond.Attribute)
			if attrErr != nil {
				if firstErr == nil {
					firstErr = attrErr
				}
				continue
			}
			evaluated = true
			if re.MatchString(strings.TrimSpace(val)) {
				return true, nil
			}
		}
		if !evaluated && firstErr != nil {
			return false, fmt.Errorf("attribute: reading elements: %w", firstErr)
		}
		return false, nil

	default:
		return false, fmt.Errorf("unknown condition type: %s", cond.Type)
	}
}

func groupInScope(scope, seed, current string, level int) bool {
	s := strings.ToLower(strings.TrimSpace(scope))
	if s == "" {
		s = "source_domain"
	}
	switch s {
	case "seed_only":
		return level <= 0
	case "all_crawled":
		return true
	case "same_origin":
		seedU, _ := url.Parse(seed)
		curU, _ := url.Parse(current)
		return sameOrigin(seedU, curU)
	case "source_domain":
		seedU, _ := url.Parse(seed)
		curU, _ := url.Parse(current)
		return sameRegistrableDomain(seedU.Hostname(), curU.Hostname())
	default:
		return true
	}
}

func sameOrigin(seedU, curU *url.URL) bool {
	if seedU == nil || curU == nil {
		return false
	}
	ap := seedU.Port()
	if ap == "" {
		ap = defaultPort(seedU.Scheme)
	}
	bp := curU.Port()
	if bp == "" {
		bp = defaultPort(curU.Scheme)
	}
	return strings.EqualFold(seedU.Scheme, curU.Scheme) &&
		strings.EqualFold(seedU.Hostname(), curU.Hostname()) &&
		ap == bp
}

func defaultPort(scheme string) string {
	switch strings.ToLower(scheme) {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

// simple suffix-based domain match
func sameRegistrableDomain(seed, cur string) bool {
	seed = strings.ToLower(strings.TrimSpace(seed))
	cur = strings.ToLower(strings.TrimSpace(cur))
	if seed == "" || cur == "" {
		return false
	}
	return seed == cur || strings.HasSuffix(seed, "."+cur) || strings.HasSuffix(cur, "."+seed)
}
