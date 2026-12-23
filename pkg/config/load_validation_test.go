package config

import (
	"encoding/json"
	"testing"
)

func loadValidationBoolPtr(v bool) *bool { return &v }
func loadValidationIntPtr(v int) *int    { return &v }

func fullLoadValidationForTest() *LoadValidationConfig {
	return &LoadValidationConfig{Groups: []LoadValidationGroup{{
		URLPattern: ".*/account/.*",
		Scope:      "all_crawled",
		Validations: []LoadValidation{{
			DOMChecks: []LoadValidationDOMCheck{{
				Selector: "#account",
				Timeout:  "2",
				Conditions: []LoadValidationDOMCondition{{
					Type:     "exists",
					MinCount: loadValidationIntPtr(1),
				}, {
					Type:     "count",
					MinCount: loadValidationIntPtr(1),
					MaxCount: loadValidationIntPtr(3),
				}, {
					Type:      "attribute",
					Attribute: "data-state",
					Pattern:   "ready|loading",
				}},
			}},
			AllChecksMustPass: true,
			OnFail:            "retry",
			MaxRetries:        2,
		}},
		AnyValidationSatisfies: loadValidationBoolPtr(false),
		OnFail:                 "mark_invalid",
		MaxRetries:             1,
	}}}
}

func TestCrawlingConfigRoundTripsLoadValidation(t *testing.T) {
	original := SourceConfig{
		Version:       "1.0",
		FormatVersion: "1.0.0",
		SourceName:    "validation-round-trip",
		CrawlingConfig: CrawlingConfig{
			Site:           "https://example.test/",
			SourceType:     "website",
			LoadValidation: fullLoadValidationForTest(),
		},
		Custom: map[string]interface{}{"extension": "preserved"},
	}

	encoded, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded SourceConfig
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.CrawlingConfig.LoadValidation == nil {
		t.Fatal("load_validation was dropped")
	}
	if len(decoded.CrawlingConfig.LoadValidation.Groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(decoded.CrawlingConfig.LoadValidation.Groups))
	}
	group := decoded.CrawlingConfig.LoadValidation.Groups[0]
	if group.AnyValidationSatisfies == nil || *group.AnyValidationSatisfies {
		t.Fatal("any_validation_satisfies was not preserved")
	}
	if len(group.Validations) != 1 || len(group.Validations[0].DOMChecks) != 1 {
		t.Fatalf("nested validation shape was not preserved: %+v", group)
	}
	check := group.Validations[0].DOMChecks[0]
	if check.Selector != "#account" || len(check.Conditions) != 3 {
		t.Fatalf("dom check was not preserved: %+v", check)
	}
	if decoded.CrawlingConfig.LoadValidation.Groups[0].Validations[0].DOMChecks[0].Conditions[1].MaxCount == nil {
		t.Fatal("max_count pointer was not preserved")
	}
	if decoded.Custom["extension"] != "preserved" {
		t.Fatal("custom extension map was not preserved")
	}

	// Encoding again must be stable and must not add unrelated source keys.
	encodedAgain, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("re-marshal: %v", err)
	}
	var left, right map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &left); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encodedAgain, &right); err != nil {
		t.Fatal(err)
	}
	if len(left) != len(right) {
		t.Fatalf("round-trip changed top-level key count: %d -> %d", len(left), len(right))
	}
}

func TestCrawlingConfigIsNotEmptyWithOnlyLoadValidation(t *testing.T) {
	config := CrawlingConfig{LoadValidation: fullLoadValidationForTest()}
	if config.IsEmpty() {
		t.Fatal("a validation-only crawling_config must not be treated as empty")
	}
	if (CrawlingConfig{}).IsEmpty() != true {
		t.Fatal("zero CrawlingConfig must remain empty")
	}
}

func TestCrawlingConfigRejectsNullAndMalformedLoadValidation(t *testing.T) {
	for _, body := range []string{
		`{"site":"https://example.test/","load_validation":null}`,
		`{"site":"https://example.test/","load_validation":"invalid"}`,
		`{"site":"https://example.test/","load_validation":[]}`,
	} {
		var config CrawlingConfig
		if err := json.Unmarshal([]byte(body), &config); err == nil {
			t.Fatalf("malformed load_validation accepted: %s", body)
		}
	}
}
