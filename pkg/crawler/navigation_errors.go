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
	"fmt"
	"strings"
)

// NavigationFailureKind identifies the distinct failure phase of a page load
// so operators can tell a real WebDriver navigation failure from a policy,
// validation or indexing refusal.
type NavigationFailureKind string

const (
	FailureNavigation               NavigationFailureKind = "navigation_failure"
	FailureNavigationUncertain      NavigationFailureKind = "navigation_uncertain_timeout"
	FailureBrowserErrorDocument     NavigationFailureKind = "browser_error_document"
	FailureBrowserSetup             NavigationFailureKind = "browser_setup_failure"
	FailureUnwantedURL              NavigationFailureKind = "unwanted_url_redirect"
	FailureForbiddenRedirect        NavigationFailureKind = "forbidden_redirect"
	FailureFinalURLScope            NavigationFailureKind = "final_url_out_of_scope"
	FailureValidationEvaluation     NavigationFailureKind = "load_validation_evaluation_failure"
	FailureValidationRetryExhausted NavigationFailureKind = "load_validation_retry_exhausted"
	FailureValidationSkip           NavigationFailureKind = "load_validation_skip"
	FailureValidationFail           NavigationFailureKind = "load_validation_fail"
	FailureIndexing                 NavigationFailureKind = "indexing_failure"
	FailureCrawlFenceOrLeaseLoss    NavigationFailureKind = "crawl_fence_or_lease_loss"
)

// EventTypeNavigationFailed is the source-associated diagnostic event emitted
// for failed page navigations, including transport failures and browser error
// documents that never produce a web object.
const EventTypeNavigationFailed = "navigation_failed"

// PageFailureError is a typed, bounded diagnostic for one page-load failure.
// It intentionally excludes browser session secrets and page payloads.
type PageFailureError struct {
	Kind            NavigationFailureKind
	Phase           string
	SourceID        uint64
	VDIName         string
	AttemptID       string
	RequestedURL    string
	FinalURL        string
	Retries         int
	RuleID          string
	DocumentOutcome *DocumentOutcome
	Original        error
}

func (e *PageFailureError) Error() string {
	if e == nil {
		return ""
	}
	var parts []string
	parts = append(parts, string(e.Kind))
	if e.Phase != "" {
		parts = append(parts, "phase="+e.Phase)
	}
	if e.SourceID != 0 {
		parts = append(parts, fmt.Sprintf("source_id=%d", e.SourceID))
	}
	if e.VDIName != "" {
		parts = append(parts, fmt.Sprintf("vdi=%q", e.VDIName))
	}
	if e.AttemptID != "" {
		parts = append(parts, fmt.Sprintf("attempt=%q", e.AttemptID))
	}
	if e.RequestedURL != "" {
		parts = append(parts, fmt.Sprintf("url=%q", e.RequestedURL))
	}
	if e.FinalURL != "" && e.FinalURL != e.RequestedURL {
		parts = append(parts, fmt.Sprintf("final_url=%q", e.FinalURL))
	}
	if e.Retries > 0 {
		parts = append(parts, fmt.Sprintf("retries=%d", e.Retries))
	}
	if e.RuleID != "" {
		parts = append(parts, fmt.Sprintf("rule=%q", e.RuleID))
	}
	if e.DocumentOutcome != nil {
		if e.DocumentOutcome.TransportFailure != "" {
			parts = append(parts, "transport_failure="+e.DocumentOutcome.TransportFailure)
		}
		if e.DocumentOutcome.ErrorDocument {
			parts = append(parts, "error_document=true")
		}
		if e.DocumentOutcome.DocumentURL != "" && e.DocumentOutcome.ErrorDocument {
			parts = append(parts, fmt.Sprintf("document_url=%q", e.DocumentOutcome.DocumentURL))
		}
	}
	if e.Original != nil {
		parts = append(parts, "cause="+strings.TrimSpace(e.Original.Error()))
	}
	return strings.Join(parts, " ")
}

func (e *PageFailureError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Original
}

// Is keeps classification stable when callers test a failure kind.
func (e *PageFailureError) Is(target error) bool {
	if e == nil {
		return false
	}
	if other, ok := target.(*PageFailureError); ok {
		return e.Kind == other.Kind
	}
	return false
}

func (ctx *ProcessContext) pageFailure(
	kind NavigationFailureKind,
	phase, requestedURL, finalURL string,
	retries int,
	ruleID string,
	cause error,
) error {
	diag := &PageFailureError{
		Kind:         kind,
		Phase:        phase,
		RequestedURL: requestedURL,
		FinalURL:     finalURL,
		Retries:      retries,
		RuleID:       ruleID,
		Original:     cause,
	}
	if ctx != nil {
		if ctx.source != nil {
			diag.SourceID = ctx.source.ID
		}
		diag.VDIName = strings.TrimSpace(ctx.SelInstance.Config.Name)
		if diag.VDIName == "" && ctx.SelID >= 0 && ctx.SelID < len(ctx.config.Selenium) {
			diag.VDIName = strings.TrimSpace(ctx.config.Selenium[ctx.SelID].Name)
		}
		if ctx.sourceCrawl != nil {
			diag.AttemptID = ctx.sourceCrawl.AttemptID()
		}
		diag.DocumentOutcome = ctx.currentDocumentOutcomeSnapshot()
		if navigationFailureKindReportsEvent(kind) {
			ctx.emitNavigationFailureEvent(diag)
		}
	}
	return diag
}
