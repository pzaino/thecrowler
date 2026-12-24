package crawler

import (
	"strings"
	"testing"

	"github.com/go-auxiliaries/selenium"
	"github.com/go-auxiliaries/selenium/log"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	"github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

type validationFlowDriver struct {
	selenium.WebDriver
	targetGets int
	current    string
}

func (d *validationFlowDriver) SessionID() string { return "validation-flow" }
func (d *validationFlowDriver) Get(target string) error {
	if target != "about:blank" {
		d.targetGets++
	}
	d.current = target
	return nil
}
func (d *validationFlowDriver) CurrentURL() (string, error) { return d.current, nil }
func (d *validationFlowDriver) PageSource() (string, error) {
	return "<html><body>fixture</body></html>", nil
}
func (d *validationFlowDriver) Title() (string, error) { return "fixture", nil }
func (d *validationFlowDriver) ExecuteScript(script string, _ []interface{}) (interface{}, error) {
	switch {
	case strings.Contains(script, "document.URL"):
		return d.current, nil
	case strings.Contains(script, "document.readyState"):
		return "complete", nil
	default:
		return nil, nil
	}
}
func (d *validationFlowDriver) ExecuteChromeDPCommand(string, map[string]interface{}) (interface{}, error) {
	return map[string]interface{}{"identifier": "fixture"}, nil
}
func (d *validationFlowDriver) FindElements(string, string) ([]vdi.WebElement, error) {
	return nil, nil
}
func (d *validationFlowDriver) GetCookies() ([]selenium.Cookie, error) { return nil, nil }
func (d *validationFlowDriver) Log(log.Type) ([]log.Message, error)    { return nil, nil }

func validationFlowContext(retries int, onFail string) (*ProcessContext, *validationFlowDriver) {
	driver := &validationFlowDriver{current: "https://example.test/page"}
	group := map[string]interface{}{
		"url_pattern": ".*/page",
		"scope":       "all_crawled",
		"on_fail":     onFail,
		"validations": []interface{}{map[string]interface{}{
			"dom_checks": []interface{}{map[string]interface{}{"selector": "#required"}},
		}},
	}
	ctx := &ProcessContext{
		config: cfg.Config{Crawler: cfg.Crawler{Interval: "0"}},
		source: &cdb.Source{ID: 1, URL: "https://example.test/page", Restricted: 1},
		srcCfg: map[string]interface{}{
			"crawling_config": map[string]interface{}{
				"site":                "https://example.test/",
				"retries_on_redirect": float64(retries),
				"load_validation": map[string]interface{}{
					"groups": []interface{}{group},
				},
			},
		},
		Status: &Status{},
		re:     &ruleset.RuleEngine{},
	}
	ctx.wd = vdi.WebDriver(driver)
	return ctx, driver
}

func TestGetURLContentValidationFailureDoesNotFallThroughAtZeroRetries(t *testing.T) {
	for _, onFail := range []string{"skip", "mark_invalid", ""} {
		t.Run(onFail, func(t *testing.T) {
			ctx, driver := validationFlowContext(0, onFail)
			_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
			if err == nil {
				t.Fatal("validation failure fell through as success")
			}
			if driver.targetGets != 1 {
				t.Fatalf("target navigations = %d, want 1", driver.targetGets)
			}
		})
	}
}

func TestGetURLContentValidationRetriesAreBounded(t *testing.T) {
	for _, retries := range []int{0, 1, 3} {
		t.Run("retries_"+strings.Repeat("x", retries), func(t *testing.T) {
			ctx, driver := validationFlowContext(retries, "")
			_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
			if err == nil {
				t.Fatal("validation failure fell through as success")
			}
			if driver.targetGets != retries+1 {
				t.Fatalf("target navigations = %d, want %d", driver.targetGets, retries+1)
			}
		})
	}
}

func TestGetURLContentValidationLogOnlyCanBeAccepted(t *testing.T) {
	ctx, _ := validationFlowContext(0, "log_only")
	if _, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage); err != nil {
		t.Fatalf("log_only validation should be accepted: %v", err)
	}
}

func TestGetURLContentValidationSkipReturnsBeforeRetry(t *testing.T) {
	ctx, driver := validationFlowContext(4, "skip")
	_, _, err := getURLContent("https://example.test/page", ctx.wd, 1, ctx, "test", urlPurposePage)
	if err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Fatalf("error = %v, want validation skip", err)
	}
	if driver.targetGets != 1 {
		t.Fatalf("target navigations = %d, want 1", driver.targetGets)
	}
}

func TestApplyLoadValidationMarksMatchedGroupsConfigured(t *testing.T) {
	for _, action := range []string{"skip", "log_only", "mark_invalid", "retry"} {
		t.Run(action, func(t *testing.T) {
			ctx, _ := validationFlowContext(0, action)
			ccfg := ctx.srcCfg["crawling_config"].(map[string]interface{})
			group := ccfg["load_validation"].(map[string]interface{})["groups"].([]interface{})[0].(map[string]interface{})
			group["on_fail"] = action
			group["max_retries"] = float64(1)
			status, err := ApplyLoadValidation(ctx, &ctx.wd, 1)
			if err != nil {
				t.Fatalf("ApplyLoadValidation: %v", err)
			}
			if !status.Configured {
				t.Fatalf("matched group was reported as not configured: %+v", status)
			}
		})
	}
}
