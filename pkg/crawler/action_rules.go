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

// Package crawler implements the crawling logic of the application.
// It's responsible for crawling a website and extracting information from it.
package crawler

import (
	"context"
	"fmt"
	"strings"
	"time"

	browseractions "github.com/pzaino/thecrowler/v2/pkg/browser/actions"
	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	scraper "github.com/pzaino/thecrowler/v2/pkg/scraper"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

const (
	defaultActionRulesConfig = "{\"config\":\"default\"}"
	defaultRbeeActionURL     = "http://localhost:3000/v1/rb"
)

func processActionRules(wd *vdi.WebDriver, ctx *ProcessContext, url string) {
	if err := ctx.checkCrawlFence(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "skipping action rules after crawl fence loss: %v", err)
		return
	}
	if err := ctx.requireSessionCommand(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "skipping action rules after session quarantine: %v", err)
		return
	}
	cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-ProcActionRules] Starting to search and process CROWler Action rules...")
	// Run Action Rules if any
	if ctx.source.Config != nil {
		// Execute the CROWler rules
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ProcActionRules] Executing CROWler configured Action rules...")
		// Execute the rules
		if strings.TrimSpace(string((*ctx.source.Config))) == defaultActionRulesConfig {
			runDefaultActionRules(wd, ctx)
		} else {
			configStr := string((*ctx.source.Config))
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ProcActionRules] Configuration: %v", configStr)
		}
	}
	// Check for rules based on the URL
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ProcActionRules] Executing CROWler URL based Action rules (if any)...")
	// If the URL matches a rule, execute it
	processURLRules(wd, ctx, url)

}

func processURLRules(wd *vdi.WebDriver, ctx *ProcessContext, url string) {
	// Find all the rulesets that match the URL
	rsl, err := ctx.re.GetAllRulesetByURL(url)
	if err == nil && len(rsl) != 0 {
		for _, rs := range rsl {
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ProcURLRules] Executing ruleset: %s", rs.Name)
			// Execute all the rules in the ruleset
			executeActionRules(ctx, rs.GetAllEnabledActionRulesForScope(ctx.GetContextID(), runtimeScope(ctx), true), wd)
			// Clean up non-persistent rules
			cmn.KVStore.DeleteByCID(ctx.GetContextID())
		}
	}

	// Find all the rulesgroup that match the URL
	rgl, err := ctx.re.GetAllRulesGroupByURL(url)
	if err == nil && len(rgl) != 0 {
		for _, rg := range rgl {
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-ProcURLRules] Executing rule group: %s", rg.GroupName)
			// Set the environment variables for the rule group
			rg.SetEnv(ctx.GetContextID())
			// Execute all the rules in the rule group
			executeActionRules(ctx, rg.GetActionRulesForScope(runtimeScope(ctx)), wd)
			// Clean up non-persistent rules
			cmn.KVStore.DeleteByCID(ctx.GetContextID())
		}
	}

}

func executeActionRules(ctx *ProcessContext, actionRules []rules.ActionRule, wd *vdi.WebDriver) {
	runtime := newActionRuntime(ctx, wd)
	for i := range actionRules {
		if err := ctx.checkCrawlFence(); err != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "stopping action rules after crawl fence loss: %v", err)
			return
		}
		if err := ctx.requireSessionCommand(); err != nil {
			cmn.DebugMsg(cmn.DbgLvlWarn, "stopping action rules after session quarantine: %v", err)
			return
		}
		currentCrowlerMeta(ctx).AddObjectType(actionRules[i].ObjectType...)
		if err := browseractions.ExecuteRule(context.Background(), runtime, &actionRules[i]); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "executing action rule: %v", err)
			continue
		}
		currentCrowlerMeta(ctx).AddProducedByRule(actionRules[i].RuleName)
		ctx.Status.TotalActions.Add(1)
	}
}

func newActionRuntime(ctx *ProcessContext, wd *vdi.WebDriver) *browseractions.Runtime {
	if wd == nil && ctx != nil {
		wd = ctx.GetWebDriver()
	}
	var driver vdi.WebDriver
	if wd != nil {
		driver = *wd
	}
	return &browseractions.Runtime{
		ContextID:  actionContextID(ctx),
		WebDriver:  driver,
		Rules:      &crawlerActionLookup{ctx: ctx, wd: wd},
		Cookies:    &crawlerCookieSink{ctx: ctx},
		Results:    &crawlerActionResultSink{ctx: ctx},
		Screenshot: crawlerScreenshotHook(ctx, wd),
		CheckStatus: func(actionCtx context.Context) error {
			if err := actionCtx.Err(); err != nil {
				return err
			}
			if ctx != nil {
				if err := ctx.checkCrawlFence(); err != nil {
					return err
				}
				if err := ctx.requireSessionCommand(); err != nil {
					return err
				}
				if ctx.Status != nil && ctx.Status.PipelineRunning.Load() > 1 {
					return browseractions.ErrRuntimeStopped
				}
			}
			return nil
		},
		Options: browseractions.Options{HBS: browseractions.HBSOptions{
			Enabled:          true,
			SeleniumFallback: true,
			Rbee:             browseractions.RbeeEndpoints{Action: defaultRbeeActionURL},
		}},
	}
}

type crawlerActionResultSink struct {
	ctx *ProcessContext
}

func (s *crawlerActionResultSink) StoreResult(_ context.Context, key, value string) error {
	if s == nil || s.ctx == nil {
		return fmt.Errorf("crawler action result sink is unavailable")
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return fmt.Errorf("crawler action result key is empty")
	}
	ensureKVStore()
	source := ""
	if s.ctx.source != nil {
		source = s.ctx.source.URL
	}
	props := cmn.NewKVStoreProperty(false, false, true, false, source, s.ctx.GetContextID(), "string")
	return cmn.KVStore.Set(key, value, props)
}

func actionContextID(ctx *ProcessContext) string {
	if ctx == nil || ctx.source == nil {
		return ""
	}
	return ctx.GetContextID()
}

type crawlerActionLookup struct {
	ctx *ProcessContext
	wd  *vdi.WebDriver
}

func (l *crawlerActionLookup) FindElement(_ context.Context, selector rules.Selector) (vdi.WebElement, error) {
	result, err := crawlerExtractor(l.ctx, l.wd).FindElement(scraper.LookupRequest{Selector: selector})
	if err != nil {
		return nil, err
	}
	return result.Elements[0], nil
}

func (l *crawlerActionLookup) PluginScript(_ context.Context, name string) (string, bool, error) {
	if l == nil || l.ctx == nil || l.ctx.re == nil {
		return "", false, nil
	}
	plugin, exists := l.ctx.re.JSPlugins.GetPlugin(name)
	if !exists {
		return "", false, nil
	}
	return plugin.String(), true, nil
}

func (l *crawlerActionLookup) CallPlugin(_ context.Context,
	name string,
	value string,
	params map[string]interface{},
) error {
	if l == nil || l.ctx == nil {
		return fmt.Errorf("crawler action runtime is unavailable")
	}
	if value != "" {
		params["value"] = value
	}
	res := executeRuleCall(l.ctx, l.wd, RuleCallRequest{
		Kind:       RuleCallKindPlugin,
		PluginName: name,
		Params:     params,
		TimeoutSec: 30,
		OnError:    "fail",
		Caller:     "action.execute_javascript",
	})
	if !res.Success {
		return fmt.Errorf("%s", res.Error)
	}
	return nil
}

type crawlerCookieSink struct {
	ctx *ProcessContext
}

func (s *crawlerCookieSink) CollectCookies(_ context.Context, cookies map[string]interface{}) error {
	if s == nil || s.ctx == nil || len(cookies) == 0 {
		return nil
	}
	if s.ctx.CollectedCookies == nil {
		s.ctx.CollectedCookies = make(map[string]interface{})
	}
	for name, value := range cookies {
		s.ctx.CollectedCookies[name] = value
	}
	return nil
}

func crawlerScreenshotHook(ctx *ProcessContext, wd *vdi.WebDriver) browseractions.ScreenshotHook {
	return func(_ context.Context, filename string, maxHeight int) error {
		if ctx != nil {
			if err := ctx.checkCrawlFence(); err != nil {
				return err
			}
			if err := ctx.requireSessionCommand(); err != nil {
				return err
			}
			if docURL, probeErr := ctx.probeCurrentDocumentURL(); probeErr == nil {
				if isBrowserNavigationErrorDocumentURL(docURL) {
					return fmt.Errorf("refusing screenshot of browser-generated error document: %s", boundedOutcomeURL(docURL))
				}
			} else if navigationProbeIsFatal(probeErr) {
				return probeErr
			}
			if outcome := ctx.currentDocumentOutcomeSnapshot(); outcome != nil && outcome.ErrorDocument {
				return fmt.Errorf("refusing screenshot of browser-generated error document")
			}
		}
		_, err := TakeScreenshot(wd, filename, maxHeight)
		return err
	}
}
func DefaultActionConfig(url string) cfg.SourceConfig {
	return cfg.SourceConfig{
		FormatVersion: "1.0",
		Author:        "The CROWler team",
		CreatedAt:     time.Now(),
		Description:   "Default configuration",
		SourceName:    "Example Source",
		CrawlingConfig: cfg.CrawlingConfig{
			Site: url,
		},
		ExecutionPlan: []cfg.ExecutionPlanItem{
			{
				Label: "Default Execution Plan",
				Conditions: cfg.Condition{
					URLPatterns: []string{url},
				},
				RuleGroups: []string{"CookieAcceptanceRulesExtended"},
			},
		},
	}
}

func runDefaultActionRules(wd *vdi.WebDriver, ctx *ProcessContext) {
	if err := ctx.checkCrawlFence(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "skipping default action rules after crawl fence loss: %v", err)
		return
	}
	if err := ctx.requireSessionCommand(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "skipping default action rules after session quarantine: %v", err)
		return
	}
	// Execute the default scraping rules
	cmn.DebugMsg(cmn.DbgLvlDebug, "Executing default action rules...")

	// Get the default scraping rules
	url, err := (*wd).CurrentURL()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "getting the current URL: %v", err)
		url = ""
	}
	rs := DefaultActionConfig(url)
	// Check if the conditions are met
	if len(rs.ExecutionPlan) == 0 {
		cmn.DebugMsg(cmn.DbgLvlDebug, "No execution plan found for the current URL")
		return
	}
	// Execute all the rules in the ruleset
	for _, r := range rs.ExecutionPlan {
		// Check the conditions
		if !checkActionPreConditions(r.Conditions, url) {
			continue
		}
		condition, conditionErr := rules.ParseActionCondition(r.AdditionalConditions)
		if conditionErr != nil {
			continue
		}
		matches, err := browseractions.ConditionsMatch(context.Background(), newActionRuntime(ctx, wd), condition)
		if err != nil || !matches {
			continue
		}
		executeActionPlanItem(r,
			func() { executePlannedRulesets(wd, ctx, r) },
			func() { executePlannedRuleGroups(wd, ctx, r) },
			func() { executePlannedRules(wd, ctx, r) },
		)
	}
}

func executeActionPlanItem(item cfg.ExecutionPlanItem, rulesets, ruleGroups, rules func()) {
	if len(item.Rulesets) > 0 {
		rulesets()
	}
	if len(item.RuleGroups) > 0 {
		ruleGroups()
	}
	if len(item.Rules) > 0 {
		rules()
	}
}

// checkActionPreConditions checks if the pre conditions are met
// for example if the page URL is listed in the list of URLs
// for which this rule is valid.
func checkActionPreConditions(conditions cfg.Condition, url string) bool {
	canProceed := true
	// Check the URL patterns
	if len(conditions.URLPatterns) > 0 {
		for _, pattern := range conditions.URLPatterns {
			if strings.Contains(url, pattern) {
				canProceed = true
			} else {
				canProceed = false
			}
		}
	}
	return canProceed
}

// executePlannedRules executes the rules in the execution plan
func executePlannedRules(wd *vdi.WebDriver, ctx *ProcessContext, planned cfg.ExecutionPlanItem) {
	// Execute the rules in the execution plan
	cmn.DebugMsg(cmn.DbgLvlDebug, "Executing planned rules...")
	// Get the rule
	for _, ruleName := range planned.Rules {
		if ruleName == "" {
			continue
		}
		executeActionRuleByName(ruleName, wd, ctx)
	}
}

func executeActionRuleByName(ruleName string, wd *vdi.WebDriver, ctx *ProcessContext) {
	rule, err := ctx.re.GetActionRuleByName(ruleName)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "getting action rule: %v", err)
		return
	}

	// Execute the rule through the shared browser action runtime.
	if err = browseractions.ExecuteRule(context.Background(), newActionRuntime(ctx, wd), rule); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "executing action rule: %v", err)
	}
}

// executePlannedRuleGroups executes the rule groups in the execution plan
func executePlannedRuleGroups(wd *vdi.WebDriver, ctx *ProcessContext, planned cfg.ExecutionPlanItem) {
	// Execute the rule groups in the execution plan
	cmn.DebugMsg(cmn.DbgLvlDebug, "Executing planned rule groups...")
	// Get the rule group
	for _, ruleGroupName := range planned.RuleGroups {
		if strings.TrimSpace(ruleGroupName) == "" {
			continue
		}
		rg, err := ctx.re.GetRuleGroupByName(ruleGroupName)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "getting rule group '%s': %v", ruleGroupName, err)
		} else {
			// Execute the rule group
			actionRules := rg.GetActionRulesForScope(runtimeScope(ctx))
			executeActionRules(ctx, actionRules, wd)
			ctx.Status.TotalActions.Add(int32(len(actionRules)))
		}
	}
}

// executePlannedRulesets executes the rulesets in the execution plan
func executePlannedRulesets(wd *vdi.WebDriver, ctx *ProcessContext, planned cfg.ExecutionPlanItem) {
	// Execute the rulesets in the execution plan
	cmn.DebugMsg(cmn.DbgLvlDebug, "Executing planned rulesets...")
	// Get the ruleset
	for _, rulesetName := range planned.Rulesets {
		if rulesetName == "" {
			continue
		}
		rs, err := ctx.re.GetRulesetByName(rulesetName)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "getting ruleset: %v", err)
		} else {
			// Execute the ruleset
			executeActionRules(ctx, rs.GetAllEnabledActionRulesForScope(ctx.GetContextID(), runtimeScope(ctx), true), wd)
			// Clean up non-persistent rules
			cmn.KVStore.DeleteByCID(ctx.GetContextID())
		}
	}
}
