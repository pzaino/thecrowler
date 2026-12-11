package crawler

import (
	"errors"
	"testing"

	"github.com/go-auxiliaries/selenium"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

type validationElement struct {
	selenium.WebElement
	text    string
	textErr error
	attr    string
	attrErr error
}

func (e *validationElement) Text() (string, error)               { return e.text, e.textErr }
func (e *validationElement) GetAttribute(string) (string, error) { return e.attr, e.attrErr }

type validationDriver struct {
	selenium.WebDriver
	currentURL string
	bySelector map[string][]vdi.WebElement
	findErr    error
}

func (d *validationDriver) SessionID() string { return "validation-test" }
func (d *validationDriver) CurrentURL() (string, error) {
	if d.currentURL == "" {
		return "https://example.test/account", nil
	}
	return d.currentURL, nil
}
func (d *validationDriver) FindElements(_ string, selector string) ([]vdi.WebElement, error) {
	if d.findErr != nil {
		return nil, d.findErr
	}
	return d.bySelector[selector], nil
}

func loadValidationContext(group map[string]interface{}) *ProcessContext {
	return &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source: &cdb.Source{URL: "https://example.test/", Restricted: 1},
		srcCfg: map[string]interface{}{
			"crawling_config": map[string]interface{}{
				"site": "https://example.test/",
				"load_validation": map[string]interface{}{
					"groups": []interface{}{group},
				},
			},
		},
	}
}

func validationGroupMap(pattern, onFail string, validations []interface{}) map[string]interface{} {
	return map[string]interface{}{
		"url_pattern": pattern,
		"scope":       "all_crawled",
		"on_fail":     onFail,
		"validations": validations,
	}
}

func validationMap(checks []interface{}) map[string]interface{} {
	return map[string]interface{}{"dom_checks": checks}
}

func domCheckMap(selector string, conditions ...interface{}) map[string]interface{} {
	check := map[string]interface{}{"selector": selector}
	if len(conditions) > 0 {
		check["conditions"] = conditions
	}
	return check
}

func conditionMap(typ string, extra map[string]interface{}) map[string]interface{} {
	condition := map[string]interface{}{"type": typ}
	for key, value := range extra {
		condition[key] = value
	}
	return condition
}

func TestApplyLoadValidationMissingElementIsNormalFailure(t *testing.T) {
	ctx := loadValidationContext(validationGroupMap(".*/account", "skip", []interface{}{
		validationMap([]interface{}{domCheckMap("#required")}),
	}))
	driver := &validationDriver{}
	ctx.wd = driver

	status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err != nil {
		t.Fatalf("ApplyLoadValidation error = %v", err)
	}
	if status.Valid {
		t.Fatalf("missing selector was accepted: %+v", status)
	}
	if status.Action != VASkip {
		t.Fatalf("action = %q, want skip", status.Action)
	}
}

func TestApplyLoadValidationPresentElementPasses(t *testing.T) {
	ctx := loadValidationContext(validationGroupMap(".*/account", "mark_invalid", []interface{}{
		validationMap([]interface{}{domCheckMap("#required")}),
	}))
	driver := &validationDriver{bySelector: map[string][]vdi.WebElement{
		"#required": {&validationElement{text: "ready"}},
	}}
	ctx.wd = driver

	status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err != nil {
		t.Fatalf("ApplyLoadValidation error = %v", err)
	}
	if !status.Valid {
		t.Fatalf("present selector was rejected: %+v", status)
	}
}

func TestApplyLoadValidationNotExistsAndTextAndAttribute(t *testing.T) {
	tests := []struct {
		name string
		cond map[string]interface{}
		elem vdi.WebElement
		want bool
	}{
		{"not_exists empty", conditionMap("not_exists", nil), nil, true},
		{"not_exists present", conditionMap("not_exists", nil), &validationElement{}, false},
		{"count in range", conditionMap("count", map[string]interface{}{"min_count": 1, "max_count": 2}), &validationElement{}, true},
		{"text match", conditionMap("text", map[string]interface{}{"pattern": "ready"}), &validationElement{text: "ready now"}, true},
		{"text miss", conditionMap("text", map[string]interface{}{"pattern": "ready"}), &validationElement{text: "blocked"}, false},
		{"attribute match", conditionMap("attribute", map[string]interface{}{"attribute": "data-state", "pattern": "ready"}), &validationElement{attr: "ready"}, true},
		{"attribute miss", conditionMap("attribute", map[string]interface{}{"attribute": "data-state", "pattern": "ready"}), &validationElement{attr: "blocked"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := loadValidationContext(validationGroupMap(".*/account", "skip", []interface{}{
				validationMap([]interface{}{domCheckMap("#node", tt.cond)}),
			}))
			elems := []vdi.WebElement{}
			if tt.elem != nil {
				elems = append(elems, tt.elem)
			}
			ctx.wd = &validationDriver{bySelector: map[string][]vdi.WebElement{"#node": elems}}
			status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
			if err != nil {
				t.Fatalf("ApplyLoadValidation error = %v", err)
			}
			if status.Valid != tt.want {
				t.Fatalf("Valid = %v, want %v (%+v)", status.Valid, tt.want, status)
			}
		})
	}
}

func TestApplyLoadValidationLookupErrorFailsOpen(t *testing.T) {
	ctx := loadValidationContext(validationGroupMap(".*/account", "mark_invalid", []interface{}{
		validationMap([]interface{}{domCheckMap("#required")}),
	}))
	ctx.wd = &validationDriver{findErr: errors.New("selector engine unavailable")}

	status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err != nil {
		t.Fatalf("non-session lookup error should fail open, got error: %v", err)
	}
	if !status.Valid || status.Reason == "" {
		t.Fatalf("lookup error did not fail open explicitly: %+v", status)
	}
}

func TestApplyLoadValidationSessionErrorDoesNotFailOpen(t *testing.T) {
	ctx := loadValidationContext(validationGroupMap(".*/account", "mark_invalid", []interface{}{
		validationMap([]interface{}{domCheckMap("#required")}),
	}))
	ctx.wd = &validationDriver{findErr: &selenium.Error{Err: "invalid session id", Message: "gone"}}

	status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err == nil {
		t.Fatalf("session failure was swallowed: %+v", status)
	}
	if status.Valid {
		t.Fatal("session failure must not be reported as valid")
	}
}

func TestApplyLoadValidationMixedAndOr(t *testing.T) {
	// AND: one proven false must win over an unrelated lookup error.
	ctx := loadValidationContext(validationGroupMap(".*/account", "skip", []interface{}{
		validationMap([]interface{}{domCheckMap("#present"), domCheckMap("#missing")}),
	}))
	ctx.srcCfg["crawling_config"].(map[string]interface{})["load_validation"].(map[string]interface{})["groups"].([]interface{})[0].(map[string]interface{})["validations"].([]interface{})[0].(map[string]interface{})["all_checks_must_pass"] = true
	ctx.wd = &validationDriver{bySelector: map[string][]vdi.WebElement{"#present": {&validationElement{}}}}
	status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err != nil {
		t.Fatalf("AND validation error = %v", err)
	}
	if status.Valid || status.Action != VASkip {
		t.Fatalf("AND failure = %+v, want skip", status)
	}
}

func TestApplyLoadValidationAnyValidationSatisfiesFalseRequiresAll(t *testing.T) {
	validations := []interface{}{
		validationMap([]interface{}{domCheckMap("#present")}),
		validationMap([]interface{}{domCheckMap("#missing")}),
	}
	group := validationGroupMap(".*/account", "skip", validations)
	group["any_validation_satisfies"] = false
	ctx := loadValidationContext(group)
	ctx.wd = &validationDriver{bySelector: map[string][]vdi.WebElement{"#present": {&validationElement{}}}}

	status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err != nil {
		t.Fatalf("AND validations error = %v", err)
	}
	if status.Valid || status.Action != VASkip {
		t.Fatalf("AND validations = %+v, want skip", status)
	}

	group["any_validation_satisfies"] = true
	ctx = loadValidationContext(group)
	ctx.wd = &validationDriver{bySelector: map[string][]vdi.WebElement{"#present": {&validationElement{}}}}
	status, err = ApplyLoadValidation(ctx, &ctx.wd, 1)
	if err != nil {
		t.Fatalf("OR validations error = %v", err)
	}
	if !status.Valid {
		t.Fatalf("OR validations = %+v, want pass", status)
	}
}

func TestApplyLoadValidationOnFailActions(t *testing.T) {
	tests := []struct {
		name       string
		group      map[string]interface{}
		wantValid  bool
		wantAction ValidationAction
	}{
		{"skip", validationGroupMap(".*/account", "skip", []interface{}{validationMap([]interface{}{domCheckMap("#missing")})}), false, VASkip},
		{"mark_invalid", validationGroupMap(".*/account", "mark_invalid", []interface{}{validationMap([]interface{}{domCheckMap("#missing")})}), false, VAFail},
		{"log_only", validationGroupMap(".*/account", "log_only", []interface{}{validationMap([]interface{}{domCheckMap("#missing")})}), true, VALogOnly},
		{"retry", validationGroupMap(".*/account", "retry", []interface{}{validationMap([]interface{}{domCheckMap("#missing")})}), false, VARetry},
	}
	tests[3].group["max_retries"] = 2
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := loadValidationContext(tt.group)
			ctx.wd = &validationDriver{}
			status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
			if err != nil {
				t.Fatalf("ApplyLoadValidation: %v", err)
			}
			if status.Valid != tt.wantValid || status.Action != tt.wantAction {
				t.Fatalf("status = %+v, want valid=%v action=%s", status, tt.wantValid, tt.wantAction)
			}
		})
	}
}
