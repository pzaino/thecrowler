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

// Package crawler implements crawl orchestration, source preparation, protocol dispatch, worker scheduling, queue management, indexing calls, source state updates, and crawl completion events.
package crawler

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"golang.org/x/text/unicode/norm"

	"github.com/PuerkitoBio/goquery"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	httpi "github.com/pzaino/thecrowler/v2/pkg/httpinfo"
	neti "github.com/pzaino/thecrowler/v2/pkg/netinfo"
	tse "github.com/pzaino/thecrowler/v2/pkg/timeseries"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"
)

const (
	dbConnCheckErr             = "checking database connection: %v\n"
	dbConnTransErr             = "committing transaction: %v"
	errFailedToRetrieveMetrics = "failed to retrieve navigation timing metrics: %v"
	errCriticalError           = "[critical]"
	errWExtractingPageInfo     = "Worker %s: Error extracting page info: %v\n"
	errWorkerLog               = "Worker %s: Error indexing page %s: %v\n"

	optDNSLookup = "dns_lookup"
	optTCPConn   = "tcp_connection"
	optTTFB      = "time_to_first_byte"
	optContent   = "content_load"
	optPageLoad  = "page_load"

	optBrowsingHuman  = "human"
	optBrowsingAuto   = "auto"
	optBrowsingRecu   = "recursive"
	optBrowsingRCRecu = "right_click_recursive"
	optBrowsingMobile = "mobile"
	optCookiesOnReq   = "on_request"

	binaryDataOmitted = "[binary data omitted]"
)

var (
	config cfg.Config // Configuration "object"
)

var pageIndexingAdmissions = newIndexingAdmissionRegistry()

// CrawlWebsite is responsible for crawling a website, it's the main entry point
// and it's called from the main.go when there is a Source to crawl.
func CrawlWebsite(args *Pars, sel vdi.SeleniumInstance, releaseVDI chan<- vdi.SeleniumInstance) (retErr error) {
	if args == nil {
		return errors.New("crawl arguments are nil")
	}
	var (
		err          error
		timeoutTimer *time.Timer
	)

	// Initialize the process context.
	processCtx := NewProcessContext(args)
	if processCtx == nil {
		crawlErr := errors.New("failed to create a new ProcessContext")
		cmn.DebugMsg(cmn.DbgLvlError, "failed to create a new ProcessContext")
		reportFencedCrawlFailure(args, crawlErr)
		disp := vdi.LeaseDisposition{}
		if args.VDILease != nil {
			disp.SlotIndex = args.VDILease.Index
			disp.VDIName = args.VDILease.VDIName
			disp.LeaseID = args.VDILease.LeaseID()
			if releaseErr := args.VDILease.Release(); releaseErr == nil {
				disp.Released = true
				disp.TerminationVerified = true
			} else {
				_ = args.VDILease.Quarantine("failed to finalize lease after ProcessContext creation failure")
				disp.Quarantined = true
				disp.Err = releaseErr
			}
		}
		if args.Status != nil {
			args.Status.SetEndTime(time.Now())
			args.Status.PipelineRunning.Store(3)
			args.Status.PipelineStage.Store(PipelineStageFailed)
			args.Status.Finalized.Store(true)
			args.Status.TotalErrors.Add(1)
			args.Status.SetLastError(crawlErr.Error())
		}
		cmn.DebugMsg(cmn.DbgLvlError, "Crawling process aborted for source: %s", args.Src.URL)
		if args.WG != nil {
			args.WG.Done()
		}
		if releaseVDI != nil {
			select {
			case releaseVDI <- sel:
			default:
			}
		}
		if args.Completion != nil {
			args.Completion <- CrawlCompletion{Err: crawlErr, VDI: disp, Time: time.Now()}
		}
		return crawlErr
	}
	processCtx.vdiLease = args.VDILease
	processCtx.completion = args.Completion

	// We have process context, so we can proceed. Stop the heartbeat and
	// cancel the crawl context when this call finishes.
	defer processCtx.crawlCancel()
	stopHeartbeat := startSourceCrawlHeartbeat(processCtx, processCtx.db)
	defer stopHeartbeat()

	// Single authoritative finalizer: it runs for normal completion, every
	// early return, timeout, cancellation and panic-recovered paths. The
	// lease disposition and terminal result are signalled exactly once.
	defer func() {
		if recovered := recover(); recovered != nil {
			retErr = fmt.Errorf("crawl panic recovered: %v", recovered)
			if processCtx.Status != nil {
				processCtx.Status.PipelineRunning.Store(3)
				processCtx.Status.TotalErrors.Add(1)
				processCtx.Status.SetLastError(retErr.Error())
			}
			processCtx.abortCrawl("panic")
			cmn.DebugMsg(cmn.DbgLvlError, "recovered panic while crawling source %d: %v",
				processCtx.sourceIDForLogs(), recovered)
		}
		if timeoutTimer != nil {
			timeoutTimer.Stop()
		}
		closeSession(processCtx, args, &sel, releaseVDI, retErr)
	}()

	if err := processCtx.checkCrawlFence(); err != nil {
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		processCtx.Status.SetLastError(err.Error())
		return err
	}
	// Authoritative pre-work check: the local handoff identity is not
	// permission. Re-establish the fenced policy, current claim, generation,
	// lease and source state before any external work starts.
	if err := processCtx.validateFencedClaim(); err != nil {
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		processCtx.Status.SetLastError(err.Error())
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"fenced claim is not current for source %s: %v", args.Src.URL, err)
		return err
	}

	// Pipeline has started.
	processCtx.Status.SetStartTime(time.Now())
	processCtx.Status.PipelineRunning.Store(1) // active pipeline (stage distinguishes waiting/running)
	processCtx.Status.PipelineStage.Store(PipelineStageBrowserStarting)
	processCtx.SelInstance = sel
	processCtx.CollectedCookies = make(map[string]any)
	processCtx.SetVDIReturnedFlag(false)
	processCtx.RefreshCrawlingTimer = args.Refresh
	processCtx.pStatus = 1 // Processing started

	cid := processCtx.GetContextID()
	processCtx.Status.SetContextID(cid) // Store context ID in status (this should be the only place where it's set!)

	if contentTypeDetectionMap.IsEmpty() {
		cmn.DebugMsg(cmn.DbgLvlDebug, "Content type detection rules are empty, loading them...")
		// Load the content type detection rules
		if cfgErr := loadContentTypeDetectionRules("./support/content_type_detection.yaml"); cfgErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "loading content type detection rules: %v", cfgErr)
		}
	}

	// Combine default configuration with the source configuration. The
	// browser-session boundary is decoded strictly before any protocol work:
	// the sticky decision must never be silently lost because the stored JSON
	// is malformed. The decoded subtree is also the provenance source for the
	// canonical and custom.vdi proxy layers.
	var sourceCfg cfg.SourceConfig
	var sourceRaw json.RawMessage
	var sourceCfgErr error
	protocol := classifySourceProtocol(args.Src.URL)
	if processCtx.source != nil && processCtx.source.Config != nil {
		sourceRaw = *processCtx.source.Config
		if len(bytes.TrimSpace(sourceRaw)) == 0 {
			// An empty stored value is equivalent to no configuration; keep the
			// historical log-and-continue behavior for it.
			sourceRaw = nil
		}
	}
	if sourceRaw != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] Custom Source configuration found, decoding and combining it for this source...")
		// The session-boundary subtree is decoded strictly and independently:
		// a malformed crawling_config or custom.vdi sticky profile may hide the
		// sticky decision, so it must fail closed.
		sessionCfg, sessionErr := cfg.DecodeSourceSessionConfig(sourceRaw)
		if sessionErr != nil {
			if protocol == SourceProtocolWeb {
				sourceCfgErr = fmt.Errorf("decoding source configuration: %w", sessionErr)
				cmn.DebugMsg(cmn.DbgLvlError, "%v", sourceCfgErr)
			} else {
				// Non-browser sources cannot opt into sticky sessions. Keep the
				// historical log-and-continue behavior for dirty legacy rows.
				cmn.DebugMsg(cmn.DbgLvlError,
					"decoding non-browser source session configuration: %v", sessionErr)
			}
		} else {
			sourceCfg.CrawlingConfig = sessionCfg.CrawlingConfig
			sourceCfg.Custom = sessionCfg.Custom
			processCtx.enforceFinalURLScope = sourceCfg.CrawlingConfig.EnforceFinalURLScope != nil &&
				*sourceCfg.CrawlingConfig.EnforceFinalURLScope
			processCtx.acceptInsecureCerts = sourceCfg.CrawlingConfig.EffectiveAcceptInsecureCerts()
		}

		customSticky, customStickyErr := cfg.SourceCustomVDIHasSticky(sourceCfg.Custom)
		if customStickyErr != nil && sourceCfgErr == nil {
			sourceCfgErr = fmt.Errorf("decoding custom.vdi sticky configuration: %w", customStickyErr)
			cmn.DebugMsg(cmn.DbgLvlError, "%v", sourceCfgErr)
		}
		explicitSticky := sourceCfg.CrawlingConfig.StickySession != nil && *sourceCfg.CrawlingConfig.StickySession
		robotsRequested := sourceCfg.CrawlingConfig.CheckForRobots != nil
		finalURLScopeRequested := sourceCfg.CrawlingConfig.EnforceFinalURLScope != nil && *sourceCfg.CrawlingConfig.EnforceFinalURLScope
		acceptInsecureRequested := sourceCfg.CrawlingConfig.AcceptInsecureCerts != nil && *sourceCfg.CrawlingConfig.AcceptInsecureCerts
		_, hasVDIOverride := sourceCfg.Custom["vdi"]

		if sourceCfgErr == nil {
			combined, cfgErr := cfg.CombineConfig(processCtx.config, sourceRaw)
			if cfgErr != nil {
				if explicitSticky || customSticky || hasVDIOverride || robotsRequested || finalURLScopeRequested || acceptInsecureRequested {
					// A sticky request, an explicit robots opt-in, a final-URL
					// scope opt-in, a certificate acceptance opt-in or a VDI
					// override is privileged. An unrelated malformed field must
					// not silently drop the selected profile/proxy, change the
					// effective VDI or discard the requested policy.
					sourceCfgErr = fmt.Errorf("decoding source configuration: %w", cfgErr)
					cmn.DebugMsg(cmn.DbgLvlError, "%v", sourceCfgErr)
				} else {
					// Preserve the historical per-source merge result when an
					// unrelated field is malformed and the source has no
					// privileged override to lose.
					cmn.DebugMsg(cmn.DbgLvlError, "combining source configuration: %v", cfgErr)
				}
			} else {
				processCtx.config = combined
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] Source configuration combined successfully.")
			}
		}

		if sourceCfgErr == nil && hasVDIOverride {
			// Apply only the session-boundary VDI overrides to a fresh copy.
			// This is idempotent after a successful full merge, but it keeps
			// the effective VDI isolated from the process-global slice.
			sessionSource := cfg.SourceConfig{}
			if sourceCfg.Custom != nil {
				if rawVDI, ok := sourceCfg.Custom["vdi"]; ok {
					sessionSource.Custom = map[string]interface{}{"vdi": rawVDI}
				}
			}
			sessionMerged := cfg.CombineConfigs(processCtx.config, sessionSource)
			processCtx.config.Selenium = sessionMerged.Selenium
		}
	}

	// Log the crawling process
	cmn.DebugMsg(cmn.DbgLvlDebug5, "[DEBUG-CrawlWebsite] Crawling using: %s", processCtx.config.Crawler.BrowsingMode)

	var timeout time.Duration
	timeout = parseProcessingTimeout(processCtx.config.Crawler.ProcessingTimeout) - 1
	if timeout == 0 {
		timeout = 20 * time.Minute // default fallback
		timeout -= time.Second
	}

	timeoutTimer = time.NewTimer(timeout)

	if err := processCtx.checkCrawlFence(); err != nil {
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		processCtx.Status.SetLastError(err.Error())
		return err
	}
	if sourceCfgErr != nil {
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		processCtx.Status.SetLastError(sourceCfgErr.Error())
		err = sourceCfgErr
		return err
	}

	explicitSticky := sourceCfg.CrawlingConfig.StickySession != nil && *sourceCfg.CrawlingConfig.StickySession
	customSticky, customStickyErr := cfg.SourceCustomVDIHasSticky(sourceCfg.Custom)
	if customStickyErr != nil {
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		processCtx.Status.SetLastError(customStickyErr.Error())
		err = customStickyErr
		return err
	}
	if protocol != SourceProtocolWeb {
		if explicitSticky || customSticky {
			stickyErr := fmt.Errorf("sticky_session is only supported for browser-backed web sources")
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(stickyErr.Error())
			err = stickyErr
			return err
		}
		// Non-web protocols do not enter the sticky source boundary. Email
		// sources may create a browser for approved web links; network-only
		// sources never launch one. No rotation is performed for either.
		if sessionErr := processCtx.resolveNonWebSourceSession(protocol, sel, sourceCfg, sourceRaw); sessionErr != nil {
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(sessionErr.Error())
			err = sessionErr
			return err
		}
	} else {
		selection, selectionErr := cfg.ResolveEffectiveVDI(cfg.EffectiveVDIInput{
			Leased:      sel.Config,
			LeasedIndex: args.SelIdx,
			Merged:      processCtx.config.Selenium,
			Source:      sourceCfg,
			Raw:         sourceRaw,
		})
		if selectionErr != nil {
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(selectionErr.Error())
			err = selectionErr
			return err
		}
		processCtx.effectiveVDI = &selection
		if stickyErr := validateStickySourceBoundary(selection.Sticky, protocol, sourceCfg.CrawlingConfig, args.Src.URL); stickyErr != nil {
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(stickyErr.Error())
			err = stickyErr
			return err
		}
	}
	switch protocol {
	case SourceProtocolEmail:
		processCtx.Status.PipelineStage.Store(PipelineStageRunning)
		emailArgs := *args
		var webQueue *bufferedWebCrawlQueue
		if emailArgs.WebCrawlQueue == nil {
			webQueue = &bufferedWebCrawlQueue{}
			emailArgs.WebCrawlQueue = webQueue
		}
		err = crawlEmailWithResultHandler(processCtx.crawlContext(), &emailArgs, emailIndexResultHandler{processCtx: processCtx})
		if err == nil && webQueue != nil {
			if fenceErr := processCtx.checkCrawlFence(); fenceErr != nil {
				err = fenceErr
			} else {
				err = crawlEmailWebLinks(processCtx, sel, webQueue.drain())
			}
		}
		if err != nil {
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(err.Error())
			cmn.DebugMsg(cmn.DbgLvlError, "crawling email source %s: %v", args.Src.URL, err)
			return err
		}
		processCtx.Status.PipelineRunning.Store(2)
		processCtx.Status.SetEndTime(time.Now())
		return nil
	case SourceProtocolNetwork:
		processCtx.Status.PipelineStage.Store(PipelineStageRunning)
		if err := processCtx.checkCrawlFence(); err != nil {
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(err.Error())
			return err
		}
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] URL %s has no HTTP(S) or FTP(S) protocol, collecting network information only...", args.Src.URL)
		processCtx.GetNetInfo(args.Src.URL)
		if networkInfoCollectionFailed(processCtx.Status.NetInfoRunning.Load()) {
			// The only work of a network-only source is network-information
			// collection. If the collector recorded a failure, the crawl must
			// not be reported as completed just because no row insertion was
			// attempted.
			crawlErr := errors.New("network information collection failed")
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(crawlErr.Error())
			cmn.DebugMsg(cmn.DbgLvlError,
				"network information collection failed for %s", args.Src.URL)
			UpdateSourceStateForCrawl(processCtx, args, crawlErr)
			processCtx.Status.SetEndTime(time.Now())
			err = crawlErr
			return err
		}
		_, indexErr := processCtx.IndexNetInfo(1)
		if crawlErr := networkOnlyCrawlResult(indexErr, processCtx.crawlAborted()); crawlErr != nil {
			// A failed network-information index is a failed crawl. Returning
			// nil here let deferred terminal reporting record a completed
			// operation for work that never reached the index.
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(crawlErr.Error())
			if errors.Is(crawlErr, errCrawlFenced) {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"network information indexing cancelled for %s: %v", args.Src.URL, indexErr)
			} else {
				cmn.DebugMsg(cmn.DbgLvlError, "indexing network information: %v", indexErr)
			}
			UpdateSourceStateForCrawl(processCtx, args, crawlErr)
			processCtx.Status.SetEndTime(time.Now())
			err = crawlErr
			return err
		}
		processCtx.Status.PipelineRunning.Store(2)
		UpdateSourceStateForCrawl(processCtx, args, nil)
		processCtx.Status.SetEndTime(time.Now())
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] Finished collecting network information for: %s", args.Src.URL)
		return nil
	case SourceProtocolWeb:
		// Continue with the existing browser-backed crawl path.
	}

	// Source-start browser boundary: resolve one proxy decision, perform at
	// most one sticky-session rotation for an opted-in source, and only then
	// create the WebDriver session. Page workers and refreshes never re-enter
	// this path.
	err = processCtx.startBrowserCrawl(sel, sourceCfg, sourceRaw, func() error {
		return processCtx.ConnectToVDI(processCtx.SelInstance)
	})
	if err != nil {
		UpdateSourceStateForCrawl(processCtx, args, err)
		processCtx.Status.SetEndTime(time.Now())
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		processCtx.Status.SetLastError(err.Error())
		cmn.DebugMsg(cmn.DbgLvlError, "starting browser-backed crawl: %v", err)
		return err
	}
	processCtx.Status.CrawlingRunning.Store(1)
	processCtx.Status.PipelineStage.Store(PipelineStageRunning)

	// Extract custom configuration from the source
	sourceConfig := make(map[string]interface{})
	if processCtx.source.Config != nil {
		// Unmarshal the JSON RawMessage into a map[string]interface{}
		err := json.Unmarshal(*processCtx.source.Config, &sourceConfig)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "unmarshalling source configuration: %v", err)
		}
		processCtx.srcCfg = sourceConfig
		_ = processCtx.loadRuleParameters()
		// Log only the document shape: source documents can carry extension
		// values that must not be copied into logs.
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-CrawlWebsite] Source configuration extracted (%d top-level keys)", len(processCtx.srcCfg))
		crawlingConfig := make(map[string]any)
		crawlingConfig, _ = processCtx.srcCfg["crawling_config"].(map[string]interface{})
		// Check if we have UnwantedURLs in the source configuration (and if so compile the patterns)
		unwantedURLs, ok := crawlingConfig["unwanted_urls"]
		if ok {
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-CrawlWebsite] Found unwanted_urls in source configuration: %v", unwantedURLs)
			if unwantedURLsSlice, ok := unwantedURLs.([]interface{}); ok {
				cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-CrawlWebsite] Found unwanted_urls in source configuration: %v", unwantedURLsSlice)
				processCtx.compiledUURLs = make(map[string]*regexp.Regexp)
				for _, pattern := range unwantedURLsSlice {
					if strPattern, ok := pattern.(string); ok {
						// Compile the regex pattern
						re, err := regexp.Compile(strPattern)
						if err != nil {
							cmn.DebugMsg(cmn.DbgLvlError, "compiling unwanted URL pattern '%s': %v", strPattern, err)
							continue
						}
						processCtx.compiledUURLs[strPattern] = re
					}
				}
			}
		}
	}

	// Extract URLs patterns the user wants to include/exclude
	processCtx.userURLPatterns = make([]string, 0)
	processCtx.userURLBlockPatterns = make([]string, 0)

	// Navigate the hierarchy: execution_plan -> conditions -> url_patterns
	if executionPlanRaw, ok := sourceConfig["execution_plan"]; ok {
		if executionPlan, ok := executionPlanRaw.([]interface{}); ok {
			for _, planRaw := range executionPlan {
				if plan, ok := planRaw.(map[string]interface{}); ok {
					if conditionsRaw, ok := plan["conditions"]; ok {
						if conditions, ok := conditionsRaw.(map[string]interface{}); ok {
							// Extract the include and exclude patterns
							if urlPatternsRaw, ok := conditions["url_patterns"]; ok {
								if urlPatterns, ok := urlPatternsRaw.([]interface{}); ok {
									// Convert []interface{} to []string
									for _, pattern := range urlPatterns {
										if strPattern, ok := pattern.(string); ok {
											processCtx.userURLPatterns = append(processCtx.userURLPatterns, strPattern)
										}
									}
								}
							}
							if urlBlockPatternsRaw, ok := conditions["url_block_patterns"]; ok {
								if urlBlockPatterns, ok := urlBlockPatternsRaw.([]interface{}); ok {
									// Convert []interface{} to []string
									for _, pattern := range urlBlockPatterns {
										if strPattern, ok := pattern.(string); ok {
											processCtx.userURLBlockPatterns = append(processCtx.userURLBlockPatterns, strPattern)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}

	done := make(chan struct{})

	// Wrap the entire crawling workflow into a goroutine
	go func() {
		defer close(done)

		// Crawl the initial URL and collect its page data.
		var (
			pageSource   vdi.WebDriver
			htmlContent  string
			initialLinks []LinkItem
		)
		pageSource, htmlContent, initialLinks, tErr := processCtx.CrawlInitialURL(processCtx.SelInstance)
		if tErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "crawling initial URL: %v", tErr)
			processCtx.Status.SetEndTime(time.Now())
			processCtx.Status.CrawlingRunning.Store(3)
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.TotalErrors.Add(1)
			processCtx.Status.SetLastError(tErr.Error())
			return
		}
		processCtx.RefreshCrawlingTimer()
		_ = vdi.Refresh(processCtx) // Refresh the WebDriver session

		// Get screenshot of the page
		processCtx.TakeScreenshot(pageSource, args.Src.URL, processCtx.fpIdx)
		processCtx.RefreshCrawlingTimer()
		_ = vdi.Refresh(processCtx) // Refresh the WebDriver session

		// Initial links were collected with the initial page data. Keep the
		// existing refresh point that occurred after first-page link extraction.
		processCtx.RefreshCrawlingTimer()
		_ = vdi.Refresh(processCtx) // Refresh the WebDriver session

		// Add alternative_links to initial links:
		srcConfig := processCtx.srcCfg["crawling_config"]
		if srcConfig != nil {
			if crawlingConfig, ok := srcConfig.(map[string]interface{}); ok {
				// Check if there are any user-defined URL patterns to match
				if urlPatterns, ok := crawlingConfig["alternative_links"]; ok {
					if patterns, ok := urlPatterns.([]interface{}); ok {
						// Use the user-defined URL patterns
						for _, pattern := range patterns {
							if patternStr, ok := pattern.(string); ok {
								// Check if pattern is already in initialLinks
								found := false
								for _, link := range initialLinks {
									if link.Link == patternStr {
										found = true
										break
									}
								}
								if !found {
									pURL, _ := processCtx.wd.CurrentURL()
									resolved := patternStr
									if resolvedURL, resolveErr := resolveLinkDestination(pURL, patternStr); resolveErr == nil {
										resolved = resolvedURL
									}
									link := LinkItem{
										PageURL:      pURL,
										PageLevel:    1,
										Link:         patternStr,
										ElementID:    "",
										ResolvedLink: resolved,
									}
									// Add the user-defined link to the pageInfo.Links
									initialLinks = append(initialLinks, link)
									cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-CrawlWebsite] Added user-defined link: %s", patternStr)
								}
							}
						}
					}
				}
			}
		}
		cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-CrawlWebsite] Initial links extracted: %d", len(initialLinks))
		if processCtx.RefreshCrawlingTimer != nil {
			processCtx.RefreshCrawlingTimer()
		}
		_ = vdi.Refresh(processCtx) // Refresh the WebDriver session

		// Refresh the page
		tErr = processCtx.RefreshVDIConnection(processCtx.SelInstance)
		if tErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "refreshing VDI connection: %v", tErr)
			if processCtx != nil {
				if processCtx.Status != nil {
					processCtx.Status.SetEndTime(time.Now())
					processCtx.Status.CrawlingRunning.Store(3)
					processCtx.Status.PipelineRunning.Store(3)
					processCtx.Status.TotalErrors.Add(1)
					processCtx.Status.SetLastError(tErr.Error())
				}
			}
			return
		}

		// track workers used for NetInfo and HTTPInfo to wait for them later before indexing the network information
		usedWorkersFromPool := 0

		// Get network information
		processCtx.wgNetInfo.Add(1)
		usedWorkersFromPool++
		go func(ctx *ProcessContext) {
			defer ctx.wgNetInfo.Done()
			ctx.GetNetInfo(ctx.source.URL)
			_, tErr := ctx.IndexNetInfo(1)
			if tErr != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "indexing network information: %v", tErr)
			}
		}(processCtx)

		// Get HTTP header information
		if processCtx.config.HTTPHeaders.Enabled {
			processCtx.wgNetInfo.Add(1)
			usedWorkersFromPool++
			go func(ctx *ProcessContext, htmlContent string) {
				defer ctx.wgNetInfo.Done()
				ctx.GetHTTPInfo(ctx.source.URL, htmlContent)
				_, tErr := ctx.IndexNetInfo(2)
				if tErr != nil {
					cmn.DebugMsg(cmn.DbgLvlError, "indexing HTTP information: %v", tErr)
				}
			}(processCtx, htmlContent)
		} else {
			processCtx.Status.HTTPInfoRunning.Store(2)
		}
		// Any early return from this crawl goroutine must still account for
		// the background network/HTTP information collectors before the
		// attempt can be finalized.
		defer processCtx.wgNetInfo.Wait()

		// Crawl the website
		allLinks := initialLinks // links extracted from the initial page
		var currentDepth int
		maxDepth := checkMaxDepth(processCtx.config.Crawler.MaxDepth) // set a maximum depth for crawling
		newLinksFound := int32(len(initialLinks))                     // nolint:gosec // this is generated by the code and handled by the code
		processCtx.Status.TotalLinks.Store(newLinksFound)
		if processCtx.source.Restricted != 0 {
			// Restriction level is higher than 0, so we need to crawl the website
			for (currentDepth < maxDepth) && (newLinksFound > 0) {
				// Create a channel to enqueue jobs
				jobs := make(chan LinkItem, len(allLinks))
				// Create a channel to collect errors
				errChan := make(chan error, config.Crawler.Workers-usedWorkersFromPool)

				// Launch worker goroutines
				for w := 1; w <= config.Crawler.Workers-usedWorkersFromPool; w++ {
					processCtx.wg.Add(1)

					go func(w int) {
						defer processCtx.wg.Done()
						if err := worker(processCtx, w, jobs); err != nil {
							// Send any error from the worker to the error channel
							errChan <- err
						}
					}(w)
				}

				// Enqueue jobs (allLinks)
				for _, link := range allLinks {
					jobs <- link
				}
				close(jobs)
				cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-CrawlWebsite] Enqueued jobs: %d", len(allLinks))

				// Wait for workers to finish and collect new links
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] Waiting for workers to finish...")
				processCtx.wg.Wait()
				close(errChan)

				// Handle any errors from workers. This goroutine deliberately
				// does not write the outer crawl error: that variable is read
				// by the deferred terminal reporter after the select and must
				// only be written by the CrawlWebsite goroutine.
				for workerErr := range errChan {
					if workerErr != nil {
						// Log the error
						cmn.DebugMsg(cmn.DbgLvlError, "Worker error: %v", workerErr)

						// A fenced crawl must fail when an in-scope page could
						// not be indexed, even if the failure is not marked
						// critical for the legacy path.
						if fencedIndexingFailure(processCtx.sourceCrawl, workerErr) {
							processCtx.Status.SetEndTime(time.Now())
							processCtx.Status.CrawlingRunning.Store(3)
							processCtx.Status.PipelineRunning.Store(3)
							processCtx.Status.TotalErrors.Add(1)
							processCtx.Status.SetLastError(workerErr.Error())
							cmn.DebugMsg(cmn.DbgLvlError,
								"fenced crawl failed on page indexing: %v", workerErr)
							return
						}

						// An attempt-scoped abort (timeout, lost fence, cancelled
						// context, quarantine) must not be reported as a
						// successful completion just because a worker returned
						// with unread jobs still queued.
						if errors.Is(workerErr, errCrawlAborted) {
							if processCtx.Status.PipelineRunning.Load() != 3 {
								processCtx.Status.SetEndTime(time.Now())
								processCtx.Status.CrawlingRunning.Store(3)
								processCtx.Status.PipelineRunning.Store(3)
								processCtx.Status.TotalErrors.Add(1)
								processCtx.Status.SetLastError(workerErr.Error())
							}
							cmn.DebugMsg(cmn.DbgLvlError,
								"crawl worker stopped because the attempt was aborted: %v", workerErr)
							return
						}

						// Check if the error contains errCriticalError
						if strings.Contains(workerErr.Error(), errCriticalError) {
							// Update source with error state
							processCtx.Status.SetEndTime(time.Now())
							processCtx.Status.CrawlingRunning.Store(3)
							processCtx.Status.PipelineRunning.Store(3)
							processCtx.Status.TotalErrors.Add(1)
							processCtx.Status.SetLastError(workerErr.Error())

							// Log the critical error and return to stop processing
							cmn.DebugMsg(cmn.DbgLvlError, "encountered "+errCriticalError+": %v. Stopping crawling for Source: %d", workerErr, processCtx.source.ID)
							return
						}
					}
				}
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] All workers finished.")

				// Prepare for the next iteration
				func() {
					processCtx.linksMutex.Lock()
					defer processCtx.linksMutex.Unlock()
					if len(processCtx.newLinks) > 0 {
						// If MaxLinks is set, limit the number of new links
						if processCtx.config.Crawler.MaxLinks > 0 && ((processCtx.Status.TotalPages.Load() + int32(len(processCtx.newLinks))) > int32(processCtx.config.Crawler.MaxLinks)) { // nolint:gosec // this is generated by the code and handled by the code
							linksToCrawl := int32(processCtx.config.Crawler.MaxLinks) - processCtx.Status.TotalPages.Load() // nolint:gosec // this is generated by the code and handled by the code
							if linksToCrawl <= 0 {
								// Remove all new links
								processCtx.newLinks = []LinkItem{}
							} else {
								processCtx.newLinks = processCtx.newLinks[:linksToCrawl]
							}
						}
						newLinksFound = int32(len(processCtx.newLinks)) // nolint:gosec // this is generated by the code and handled by the code
						processCtx.Status.TotalLinks.Add(newLinksFound)
						allLinks = processCtx.newLinks
					} else {
						newLinksFound = 0
					}
					processCtx.newLinks = []LinkItem{} // reset newLinks
				}()

				// Increment the current depth
				currentDepth++
				processCtx.Status.CurrentDepth.Add(1)
				if processCtx.config.Crawler.MaxDepth == 0 {
					maxDepth = currentDepth + 1
				}
			}
		}

		if processCtx.config.Crawler.ResetCookiesPolicy == cmn.AlwaysStr {
			// Reset cookies after crawling
			func() {
				processCtx.getURLMutex.Lock()
				defer processCtx.getURLMutex.Unlock()
				_ = ResetSiteSession(processCtx)
			}()
		}

		// Crawling work is finished; lease disposition is owned exclusively by
		// the single closeSession finalizer below.
		processCtx.Status.CrawlingRunning.Store(2)

		// Index the network information
		processCtx.wgNetInfo.Wait()

		// Do not overwrite an abort/failure recorded while the crawl was
		// draining with a successful terminal state.
		if processCtx.crawlAborted() || processCtx.Status.PipelineRunning.Load() == 3 {
			processCtx.Status.CrawlingRunning.Store(3)
			processCtx.Status.PipelineRunning.Store(3)
			processCtx.Status.SetEndTime(time.Now())
			if processCtx.Status.GetLastError() == "" {
				if abortErr := processCtx.GetVDIAbortError(); abortErr != nil {
					processCtx.Status.SetLastError(abortErr.Error())
				} else {
					processCtx.Status.SetLastError("crawling failed")
				}
			}
			return
		}

		// Pipeline has completed
		processCtx.Status.SetEndTime(time.Now())
		processCtx.Status.PipelineRunning.Store(2)
	}()

	// Wait for the crawling process to finish or timeout
	select {
	case <-timeoutTimer.C:
		// Timeout hit. Record one stable reason, stop admission of new work,
		// then wait a bounded interval for the worker and its indexing
		// transactions to quiesce. Never return a VDI session to the pool while
		// an old worker may still be operating on it.
		cmn.DebugMsg(cmn.DbgLvlError, "Crawling timed out for source: %s", args.Src.URL)
		processCtx.Status.PipelineRunning.Store(3)
		processCtx.Status.CrawlingRunning.Store(3)
		processCtx.Status.TotalErrors.Add(1)
		// Mark the attempt terminal before cancelling its context so a racing
		// worker cannot classify the timeout as an unclassified abort and
		// overwrite LastError or increment errors a second time.
		processCtx.abortCrawl("timeout")
		if !awaitCrawlQuiescence(done, crawlShutdownGrace) {
			processCtx.quarantineSession("timeout: crawl worker did not quiesce")
		}
		UpdateSourceStateForCrawl(processCtx, args, errCrawlTimeout)
		err = errCrawlTimeout
		return err
	case <-done:
		lastError := processCtx.Status.GetLastError()
		if lastError != "" ||
			processCtx.Status.PipelineRunning.Load() == 3 ||
			processCtx.crawlAborted() {

			switch {
			case lastError != "":
				err = errors.New(lastError)
			case processCtx.crawlAborted():
				err = processCtx.GetVDIAbortError()
				if err == nil {
					err = errCrawlFenced
				}
			default:
				err = errors.New("crawling failed")
			}

			cmn.DebugMsg(
				cmn.DbgLvlError,
				"[DEBUG-CrawlWebsite] Crawling failed for source %s: %v",
				args.Src.URL,
				err,
			)

			return err
		}
		// Crawling completed successfully
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-CrawlWebsite] Crawling completed for source: %s", args.Src.URL)
	}
	return nil
}

func parseProcessingTimeout(timeoutStr string) time.Duration {
	timeoutStr = strings.TrimSpace(strings.ToLower(timeoutStr))

	if timeoutStr == "" {
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-parseProcessingTimeout] Processing timeout is empty, using default 20m")
		return 20 * time.Minute // Default fallback
	}
	cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-parseProcessingTimeout] Processing timeout set to: %s", timeoutStr)

	// Normalize known time units
	replacements := []struct {
		old string
		new string
	}{
		{" minutes", "m"},
		{" minute", "m"},
		{" mins", "m"},
		{" min", "m"},
		{" hours", "h"},
		{" hour", "h"},
		{" hrs", "h"},
		{" hr", "h"},
		{" seconds", "s"},
		{" second", "s"},
		{" secs", "s"},
		{" sec", "s"},
	}

	for _, i := range replacements {
		timeoutStr = strings.ReplaceAll(timeoutStr, i.old, i.new)
	}

	// Handle days, weeks, months, years
	// Note: months and years are approximate (30 and 365 days)
	unitMultipliers := map[string]time.Duration{
		"s":       1 * time.Second,
		"sec":     1 * time.Second,
		"secs":    1 * time.Second,
		"second":  1 * time.Second,
		"seconds": 1 * time.Second,
		"minute":  1 * time.Minute,
		"minutes": 1 * time.Minute,
		"mutes":   1 * time.Minute,
		"m":       1 * time.Minute,
		"h":       1 * time.Hour,
		"hr":      1 * time.Hour,
		"hrs":     1 * time.Hour,
		"hour":    1 * time.Hour,
		"hours":   1 * time.Hour,
		"d":       24 * time.Hour,
		"day":     24 * time.Hour,
		"days":    24 * time.Hour,
		"w":       7 * 24 * time.Hour,
		"week":    7 * 24 * time.Hour,
		"weeks":   7 * 24 * time.Hour,
		"mo":      30 * 24 * time.Hour,
		"month":   30 * 24 * time.Hour,
		"months":  30 * 24 * time.Hour,
		"y":       365 * 24 * time.Hour,
		"year":    365 * 24 * time.Hour,
		"years":   365 * 24 * time.Hour,
	}

	// Match numeric value followed by unit
	re := regexp.MustCompile(`^(\d+)\s*(s|sec|secs|second|seconds|m|minute|minutes|mutes|h|hr|hrs|hour|hours|day|days|week|weeks|month|months|year|years|d|w|mo|y)$`)
	if matches := re.FindStringSubmatch(timeoutStr); matches != nil {
		value, err := strconv.Atoi(matches[1])
		if err == nil {
			unit := matches[2]
			if mult, ok := unitMultipliers[unit]; ok {
				dur := time.Duration(value) * mult
				return clampDuration(dur, timeoutStr)
			}
		}
	}

	// Fallback to native duration parsing
	dur, err := time.ParseDuration(timeoutStr)
	if err != nil || dur <= 0 {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Invalid timeout format: %s, falling back to 20m", timeoutStr)
		dur = 20 * time.Minute
	}

	return clampDuration(dur, timeoutStr)
}

func clampDuration(dur time.Duration, originalInput string) time.Duration {
	if dur < 0 {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Negative timeout duration: %s, falling back to 20m", originalInput)
		dur = 20 * time.Minute
	}
	if dur > 24*time.Hour {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Timeout duration too large: %s, falling back to 24h", originalInput)
		dur = 24 * time.Hour
	}
	if dur < 1*time.Second {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Timeout duration too small: %s, falling back to 30s", originalInput)
		dur = 30 * time.Second
	}
	if dur > time.Second {
		dur -= time.Second
	}
	return dur
}

func closeSession(ctx *ProcessContext,
	args *Pars, sel *vdi.SeleniumInstance,
	releaseVDI chan<- vdi.SeleniumInstance,
	err error) vdi.LeaseDisposition {
	disposition := vdi.LeaseDisposition{}
	if ctx == nil {
		return disposition
	}
	ctx.closeSession.Lock()
	defer ctx.closeSession.Unlock()

	if ctx.sessionFinalized {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-closeSession] Pipeline already finalized for source: %v", ctx.sourceIDForLogs())
		if ctx.vdiLease != nil {
			disposition.AlreadyDisposed = true
		}
		return disposition
	}
	ctx.sessionFinalized = true

	if ctx.Status != nil {
		ctx.Status.PipelineStage.Store(PipelineStageFinalizing)
	}

	// Allow a new sources batch job to be processed (if any) in the caller.
	if ctx.WG != nil {
		defer ctx.WG.Done()
	} else if args != nil && args.WG != nil {
		defer args.WG.Done()
	}

	// One deterministic lease disposition: verified release or quarantine.
	// A normal quarantine is not retried against the session.
	disposition = vdi.DisposeLease(ctx, sel, ctx.vdiLease, releaseVDI)
	quarantined := disposition.Quarantined || ctx.sessionIsQuarantined()
	if quarantined {
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"leaving quarantined VDI session for source %d out of the pool (lease=%s reason=%q)",
			ctx.sourceIDForLogs(), disposition.LeaseID, ctx.quarantineReasonString())
		// If the quarantine came from an unsettled remote command and the
		// browser layer gave us its completion channel, schedule one bounded
		// pool recovery goroutine. The source lifecycle already terminates.
		if ctx.vdiLease != nil && ctx.sessionHasUnsettledRemoteOperation() {
			if done := ctx.unsettledCompletionChannel(); done != nil {
				wd := ctx.wd
				terminate := func() bool {
					return vdi.TerminateWebDriverSession(wd, time.Sleep)
				}
				if recErr := ctx.vdiLease.StartRecovery(done, terminate, time.Minute); recErr != nil {
					cmn.DebugMsg(cmn.DbgLvlWarn,
						"could not start VDI recovery for lease %s: %v", disposition.LeaseID, recErr)
				} else {
					cmn.DebugMsg(cmn.DbgLvlInfo,
						"started bounded VDI recovery for quarantined lease %s after unsettled navigation",
						disposition.LeaseID)
				}
			}
		}
	}

	// Signal pipeline completion.
	if ctx.Status != nil {
		if quarantined {
			ctx.Status.PipelineRunning.Store(3)
			ctx.Status.PipelineStage.Store(PipelineStageQuarantined)
			ctx.Status.Quarantined.Store(true)
		} else if ctx.Status.PipelineRunning.Load() == 1 || err != nil {
			ctx.Status.PipelineRunning.Store(3)
			ctx.Status.PipelineStage.Store(PipelineStageFailed)
		} else {
			ctx.Status.PipelineStage.Store(PipelineStageCompleted)
		}
	}
	cmn.DebugMsg(cmn.DbgLvlInfo, "Pipeline completed for source: %v", ctx.sourceIDForLogs())
	// A quarantined worker may still be writing Status, maps and session
	// state. The finalizer must not race it, clear memory it still uses, or
	// mark the pipeline state it may later update.
	if !quarantined && ctx.Status != nil {
		ctx.Status.SetEndTime(time.Now())
		ctx.Status.Finalized.Store(true)
	}
	emitCompletionEvent := false
	var terminalResult cdb.SourceCrawlTerminalResult
	if ctx.sourceCrawl != nil {
		outcome := decideCrawlTerminalOutcome(err, ctx.crawlAborted())
		terminalResult = ctx.reportSourceCrawlTerminal(err)
		emitCompletionEvent = shouldEmitCrawlCompletedEvent(
			ctx.config.Crawler.CreateEventWhenDone, true,
			terminalResult.Result == cdb.SourceCrawlResultApplied &&
				outcome == cdb.SourceCrawlOutcomeCompleted)
	} else if args != nil {
		UpdateSourceState(args.DB, args.Src.URL, err)
		emitCompletionEvent = shouldEmitCrawlCompletedEvent(
			ctx.config.Crawler.CreateEventWhenDone, false, false)
	}
	if quarantined {
		emitCompletionEvent = false
	}

	if emitCompletionEvent && ctx.Status != nil {
		if createErr := CreateCrawlCompletedEvent(*ctx.db, ctx.source.ID, ctx.Status); createErr != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to create crawl completed event in DB: %v", createErr)
		}
	}

	if !quarantined {
		cmn.KVStore.CleanSession(ctx.GetContextID())
		func() {
			ctx.linksMutex.Lock()
			ctx.newLinks = nil
			ctx.CollectedCookies = nil
			ctx.linksMutex.Unlock()
		}()
		ctx.clearVisitedLinks()
		ctx.pStatus = 10
	} else {
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"skipping session cleanup for quarantined source %d", ctx.sourceIDForLogs())
	}

	// Deliver exactly one terminal/disposition signal. The signal is sent even
	// when the lease remains quarantined; callers must inspect disposition or
	// pool state before assuming the slot is reusable.
	if ctx.completion != nil {
		ctx.completionOnce.Do(func() {
			ctx.completion <- CrawlCompletion{Err: err, VDI: disposition, Time: time.Now()}
		})
	}
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-closeSession] Returning from crawling a source.")
	return disposition
}

func (ctx *ProcessContext) sourceIDForLogs() uint64 {
	if ctx == nil || ctx.source == nil {
		return 0
	}
	return ctx.source.ID
}

// CreateCrawlCompletedEvent creates a new event in the database to indicate that the crawl has completed
func CreateCrawlCompletedEvent(db cdb.Handler, sourceID uint64, status *Status) error {
	if status == nil {
		return errors.New("crawl status is nil")
	}
	snapshot := status.Snapshot()
	lStatus := NonAtomicStatus{
		PipelineID:      snapshot.PipelineID,
		SourceID:        snapshot.SourceID,
		VDIID:           snapshot.VDIID,
		Source:          snapshot.Source,
		TotalPages:      snapshot.TotalPages,
		TotalLinks:      snapshot.TotalLinks,
		TotalSkipped:    snapshot.TotalSkipped,
		TotalDuplicates: snapshot.TotalDuplicates,
		TotalErrors:     snapshot.TotalErrors,
		TotalScraped:    snapshot.TotalScraped,
		TotalActions:    snapshot.TotalActions,
		TotalFuzzing:    snapshot.TotalFuzzing,
		StartTime:       snapshot.StartTime,
		EndTime:         snapshot.EndTime,
		CurrentDepth:    snapshot.CurrentDepth,
		LastWait:        snapshot.LastWait,
		LastDelay:       snapshot.LastDelay,
		LastError:       snapshot.LastError,
		EmailSummary:    snapshot.EmailSummary,
		// Flags values: 0 - Not started yet, 1 - Running, 2 - Completed, 3 - Error
		NetInfoRunning:  snapshot.NetInfoRunning,  // Flag to check if network info is already gathered
		HTTPInfoRunning: snapshot.HTTPInfoRunning, // Flag to check if HTTP info is already gathered
		PipelineRunning: snapshot.PipelineRunning, // Flag to check if the pipeline is still running
		CrawlingRunning: snapshot.CrawlingRunning, // Flag to check if the crawling is still running
		DetectedState:   snapshot.DetectedState,   // Detected state of the source
	}

	// Convert Status into a JSON string
	statusJSON, err := json.Marshal(lStatus)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "marshalling status to JSON: %v", err)
	}
	var statusMap map[string]interface{}
	err = json.Unmarshal(statusJSON, &statusMap)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "unmarshalling status to map: %v", err)
	}

	// Create a new event
	event := cdb.Event{
		SourceID:  sourceID,
		Type:      "crawl_completed",
		Severity:  cdb.EventSeverityInfo,
		ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
		Details:   statusMap,
	}

	// Use PostgreSQL placeholders ($1, $2, etc.) and include event_timestamp
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err = cdb.CreateEvent(ctx, &db, event)
	cancel()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "inserting event into database: %v", err)
		return err
	}

	return err
}

// NewProcessContext creates a new process context
func NewProcessContext(args *Pars) *ProcessContext {
	if config.IsEmpty() {
		config = *cfg.NewConfig()
	}
	parent := args.Context
	if parent == nil {
		parent = context.Background()
	}
	crawlCtx, crawlCancel := context.WithCancel(parent)
	newPCtx := ProcessContext{
		source:      &args.Src,
		db:          &args.DB,
		sel:         args.Sel,
		re:          args.RE,
		SelID:       args.SelIdx,
		Status:      args.Status,
		WG:          args.WG,
		crawlCtx:    crawlCtx,
		crawlCancel: crawlCancel,
		sourceCrawl: args.SourceCrawl,
		vdiLease:    args.VDILease,
		completion:  args.Completion,
	}
	newPCtx.config = *cfg.DeepCopyConfig(&config)
	newPCtx.visitedLinks = make(map[string]bool)
	return &newPCtx
}

func checkMaxDepth(maxDepth int) int {
	if maxDepth == 0 {
		return 1
	}
	return maxDepth
}

func resetPageInfo(p *PageInfo) {
	p.URL = ""
	p.Title = ""
	p.HTML = ""
	p.BodyText = ""
	p.Summary = ""
	p.DetectedLang = ""
	p.DetectedType = ""
	p.PerfInfo = PerformanceLog{}
	p.DocumentOutcome = nil
	p.MetaTags = []MetaTag{}
	p.ScrapedData = []ScrapedItem{}
	p.Links = p.Links[:0] // Reset slice without reallocating
}

// GetNetInfo is responsible for gathering network information for a Source
func (ctx *ProcessContext) GetNetInfo(_ string) {
	if err := ctx.checkCrawlFence(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "skipping network information after crawl fence loss: %v", err)
		return
	}
	ctx.Status.NetInfoRunning.Store(1)

	// Create a new NetInfo instance
	ctx.ni = &neti.NetInfo{}
	if ctx.crowlerMeta == nil {
		ctx.crowlerMeta = NewCrowlerMetaFromSource(ctx.source, ctx.srcCfg)
	}
	ctx.crowlerMeta.EnsureSourceUID(ctx.source)
	ctx.ni.CrowlerMeta = map[string]interface{}(ctx.crowlerMeta)
	c := ctx.config.NetworkInfo
	ctx.ni.Config = &c

	// Call GetNetInfo to retrieve network information
	cmn.DebugMsg(cmn.DbgLvlDebug, "Gathering network information for %s...", ctx.source.URL)
	err := ctx.ni.GetNetInfo(ctx.source.URL)
	ctx.Status.NetInfoRunning.Store(2)

	// Check for errors
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "GetNetInfo(%s) returned an error: %v", ctx.source.URL, err)
		ctx.Status.NetInfoRunning.Store(3)
		return
	}
}

// GetHTTPInfo is responsible for gathering HTTP header information for a Source
func (ctx *ProcessContext) GetHTTPInfo(url string, htmlContent string) {
	ctx.Status.HTTPInfoRunning.Store(1)
	// Create a new HTTPDetails instance
	ctx.hi = &httpi.HTTPDetails{}
	browser := ctx.effectiveBrowserType()
	var err error
	c := httpi.Config{
		URL:             url,
		CustomHeader:    map[string]string{"User-Agent": cmn.UsrAgentStrMap[browser+"-desktop01"]},
		FollowRedirects: ctx.config.HTTPHeaders.FollowRedirects,
		Timeout:         ctx.config.HTTPHeaders.Timeout,
		SSLDiscovery:    ctx.config.HTTPHeaders.SSLDiscovery,
	}
	// The independent HTTP metadata client must not issue a known-denied
	// target GET or follow a redirect into a denied destination while robots
	// checking is enabled. The predicate is a local policy read. This client
	// is never used to acquire robots.txt.
	if ctx.robotsCheckingEnabled() {
		c.AllowURL = func(rawURL string) bool {
			allowed, _ := ctx.robotsDecisionFor(rawURL, robotsHTTPClientRequest)
			return allowed
		}
	}
	if len(ctx.config.HTTPHeaders.Proxies) > 0 {
		c.Proxies = ctx.config.HTTPHeaders.Proxies
	}

	// Call GetHTTPInfo to retrieve HTTP header information
	cmn.DebugMsg(cmn.DbgLvlInfo, "Gathering HTTP Headers information for %s...", ctx.source.URL)
	ctx.hi, err = httpi.ExtractHTTPInfo(c, ctx.re, htmlContent)
	if ctx.hi != nil {
		if ctx.crowlerMeta == nil {
			ctx.crowlerMeta = NewCrowlerMetaFromSource(ctx.source, ctx.srcCfg)
		}
		ctx.crowlerMeta.EnsureSourceUID(ctx.source)
		addDetectionProducedByRules(ctx.crowlerMeta, ctx.re, ctx.GetContextID(), runtimeScope(ctx), ctx.hi.DetectedEntities)
		ctx.hi.CrowlerMeta = map[string]interface{}(ctx.crowlerMeta)
	}
	ctx.Status.HTTPInfoRunning.Store(2)

	// Check for errors
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "while retrieving HTTP Headers Information: %v", ctx.source.URL, err)
		ctx.Status.HTTPInfoRunning.Store(3)
		return
	}
}

// IndexPage is responsible for indexing a crawled page in the database
func (ctx *ProcessContext) IndexPage(pageInfo *PageInfo) (uint64, error) {
	return ctx.IndexPageContext(ctx.crawlContext(), pageInfo)
}

// IndexPageContext synchronously indexes a page. Cancellation can stop a page
// while it is waiting for indexing admission; after admission, persistence runs
// to completion so a partially observed page/change chain is never introduced.
func (ctx *ProcessContext) IndexPageContext(waitCtx context.Context, pageInfo *PageInfo) (uint64, error) {
	(*pageInfo).sourceID = ctx.source.ID
	(*pageInfo).Config = &ctx.config
	if ctx.crowlerMeta == nil {
		ctx.crowlerMeta = NewCrowlerMetaFromSource(ctx.source, ctx.srcCfg)
	}
	ctx.crowlerMeta.EnsureSourceUID(ctx.source)
	(*pageInfo).CrowlerMeta = ctx.crowlerMeta
	indexURL := strings.TrimSpace(ctx.source.URL)
	if effective := strings.TrimSpace(pageInfo.URL); effective != "" {
		indexURL = effective
	}
	return indexPageContext(waitCtx, ctx, indexURL, pageInfo)
}

// IndexNetInfo indexes the network information of a source in the database
func (ctx *ProcessContext) IndexNetInfo(flags int) (uint64, error) {
	if err := ctx.checkCrawlFence(); err != nil {
		return 0, err
	}
	pageInfo := PageInfo{}
	pageInfo.HTTPInfo = ctx.hi
	pageInfo.NetInfo = ctx.ni
	pageInfo.sourceID = ctx.source.ID
	if pageInfo.NetInfo != nil {
		if pageInfo.NetInfo.CrowlerMeta == nil {
			newCrowlerMeta := NewCrowlerMetaFromSource(ctx.source, ctx.srcCfg)
			pageInfo.NetInfo.CrowlerMeta = map[string]interface{}(newCrowlerMeta)
		} else {
			CrowlerMeta(pageInfo.NetInfo.CrowlerMeta).EnsureSourceUID(ctx.source)
		}
	}
	if pageInfo.HTTPInfo != nil {
		if pageInfo.HTTPInfo.CrowlerMeta == nil {
			newCrowlerMeta := NewCrowlerMetaFromSource(ctx.source, ctx.srcCfg)
			pageInfo.HTTPInfo.CrowlerMeta = map[string]interface{}(newCrowlerMeta)
		} else {
			CrowlerMeta(pageInfo.HTTPInfo.CrowlerMeta).EnsureSourceUID(ctx.source)
		}
	}
	return indexNetInfo(*ctx.db, ctx.source.URL, &pageInfo, flags, ctx.validateIndexingFence)
}

// UpdateSourceState is responsible for updating the state of a Source in
// the database after crawling it (it does consider errors too)
func UpdateSourceState(db cdb.Handler, sourceURL string, crawlError error) {
	var err error

	// Before updating the source state, check if the database connection is still alive
	err = db.WaitForConnection(config, 0)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, dbConnCheckErr, err)
		return
	}

	if crawlError != nil {
		// Update the source with error details
		_, err = db.Exec(`UPDATE Sources SET last_crawled_at = NOW(), status = 'error',
                          last_error = $1, last_error_at = NOW()
                          WHERE url = $2`, crawlError.Error(), sourceURL)
	} else {
		// Update the source as successfully crawled
		_, err = db.Exec(`UPDATE Sources SET last_crawled_at = NOW(), status = 'completed'
                          WHERE url = $1`, sourceURL)
	}

	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "updating source state for URL %s: %v", sourceURL, err)
	}
}

// indexPage is responsible for indexing a crawled page in the database
// I had to write this function quickly, so it's not very efficient.
// Persistence is synchronous and guarded by the page-indexing admission controller.
// The permit spans the transaction and post-commit keyword writes so callers never
// observe reordered or incomplete per-page change chains.
func indexPage(ctx *ProcessContext, url string, pageInfo *PageInfo) (uint64, error) {
	return indexPageContext(ctx.crawlContext(), ctx, url, pageInfo)
}

func indexPageContext(
	waitCtx context.Context,
	ctx *ProcessContext,
	url string,
	pageInfo *PageInfo,
) (resultIndexID uint64, retErr error) {
	defer func() {
		if retErr != nil && !errors.Is(retErr, errIndexingFailure) {
			retErr = fmt.Errorf("%w: %w", errIndexingFailure, retErr)
		}
	}()
	if pageInfo == nil {
		return 0, errors.New("pageInfo cannot be nil")
	}
	if ctx == nil {
		return 0, errors.New("process context cannot be nil")
	}
	if strings.TrimSpace(url) == "" {
		return 0, errors.New("url cannot be empty")
	}
	if err := ctx.checkCrawlFence(); err != nil {
		return 0, err
	}

	pageInfo.URL = url
	EnsurePageCrowlerMeta(pageInfo, ctx.source, ctx.srcCfg)

	if waitCtx == nil {
		waitCtx = context.Background()
	}

	release, err := pageIndexingAdmissions.acquire(
		waitCtx,
		ctx.config.Crawler.IndexingConcurrency,
	)
	if err != nil {
		return 0, err
	}
	defer release()

	db := *ctx.db
	processCfg := ctx.GetConfig()

	if err = db.WaitForConnection(*processCfg, 0); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, dbConnCheckErr, err)
		return 0, err
	}

	cmn.DebugMsg(
		cmn.DbgLvlDebug4,
		"[DEBUG-Indexing] Database ready, Indexing page: %s",
		url,
	)

	var indexID uint64

	// Refresh existing content when configured.
	//
	// Both refresh paths now share one implementation: the page row is locked,
	// a page linked to more than one source is refused, only this page's object
	// links are replaced, and an object row is deleted only when no page
	// references it. The whole replacement runs inside the main indexing
	// transaction, so a failure or a lost fence cannot leave the old generation
	// deleted.
	//
	// This supersedes the historical legacy behaviour, which deleted the page's
	// objects in a separate transaction and removed globally hash-shared object
	// rows that other pages still referenced (WP-REL230-RC2 / RC2-B).
	refreshContent := ctx.config.Crawler.RefreshContent

	var sourceID uint64
	if ctx.source != nil {
		sourceID = ctx.source.ID
	}

	var knownIndexID uint64

	// ------------------------------------------------------------
	// Transaction 1: Main page indexing
	// ------------------------------------------------------------

	txCtx, cancelTx := cdb.TransactionContext(
		waitCtx,
		processCfg,
	)
	defer cancelTx()

	tx, err := db.BeginTx(txCtx, nil)
	if err != nil {
		return 0, cdb.NormalizeTransactionError(txCtx, err)
	}
	if err := ctx.validateIndexingFence(tx); err != nil {
		_ = tx.Rollback()
		return 0, err
	}

	// Refresh keeps the page lock, the cross-source decision and every
	// destructive write inside this transaction, for both the legacy and the
	// fenced path, so a rollback restores the old generation completely.
	dbms := db.DBMS()
	var refreshIndexID uint64
	var refreshPageExists bool
	if refreshContent {
		if err := acquireFencedRefreshSerializationTx(txCtx, tx, dbms); err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		refreshIndexID, refreshPageExists, err =
			lockFencedRefreshPageTx(txCtx, tx, dbms, url)
		if err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		if refreshPageExists {
			if err := ensureFencedRefreshSingleSourceTx(txCtx, tx, dbms,
				refreshIndexID, sourceID); err != nil {
				_ = tx.Rollback()
				return 0, err
			}
		}
	}

	txStarted := time.Now()
	txCommitted := false
	phase := "upsert_search_index"

	defer func() {
		_ = tx.Rollback()

		if txCommitted {
			cdb.LogTransactionOutcome(
				"indexPage",
				txStarted,
				nil,
			)
			if retErr != nil {
				logIndexPagePhase(
					"indexPage",
					phase,
					txStarted,
					sourceID,
					knownIndexID,
					retErr,
				)
			}
			return
		}

		retErr = cdb.NormalizeTransactionError(txCtx, retErr)

		cdb.LogTransactionOutcome(
			"indexPage",
			txStarted,
			retErr,
		)

		if retErr != nil {
			logIndexPagePhase(
				"indexPage",
				phase,
				txStarted,
				sourceID,
				knownIndexID,
				retErr,
			)
		}
	}()

	// SearchIndex.
	indexID, err = insertOrUpdateSearchIndex(tx, url, pageInfo)
	if err != nil {
		rollbackTransaction(tx)
		return 0, err
	}

	knownIndexID = indexID

	// WebObjects.
	phase = "upsert_webobject"

	objID, detailsJSON, objectHash, err :=
		insertOrUpdateWebObjects(tx, indexID, pageInfo)
	if err != nil {
		rollbackTransaction(tx)
		return 0, err
	}

	// Fenced refresh: replace the page's old object links with the object just
	// written, then delete only objects that no page references any more. The
	// old generation is restored by rollback if anything below fails or the
	// fence is lost before commit.
	if refreshContent {
		if refreshPageExists && refreshIndexID != indexID {
			rollbackTransaction(tx)
			return 0, fmt.Errorf(
				"refresh page identity mismatch: locked=%d upserted=%d",
				refreshIndexID, indexID)
		}
		if refreshPageExists {
			if err := replaceFencedPageObjectsTx(txCtx, tx, dbms, indexID,
				uint64(objID)); err != nil {
				rollbackTransaction(tx)
				return 0, err
			}
		}
	}

	// Commit the main page transaction.
	phase = "commit"

	if err = ctx.validateIndexingFence(tx); err != nil {
		rollbackTransaction(tx)
		return 0, err
	}
	if err = commitTransaction(tx); err != nil {
		rollbackTransaction(tx)
		return 0, err
	}

	txCommitted = true

	cmn.DebugMsg(
		cmn.DbgLvlDebug4,
		"[DEBUG-Indexing] Main transaction committed for indexID: %d",
		indexID,
	)

	// ------------------------------------------------------------
	// Post-commit: Keywords
	// ------------------------------------------------------------

	phase = "post_commit_keywords"

	if pageInfo.Config.Crawler.CollectKeywords {
		err = insertKeywordsWithTimeSeriesWithFence(
			db,
			indexID,
			pageInfo,
			pageInfo.Config,
			ctx.validateIndexingFence,
		)
		if err != nil {
			cmn.DebugMsg(
				cmn.DbgLvlError,
				"inserting keywords for indexID %d: %v",
				indexID,
				err,
			)

			// Preserve existing behavior.
			return indexID, err
		}
	}

	// ------------------------------------------------------------
	// Transaction 2: MetaTags
	// ------------------------------------------------------------

	if pageInfo.Config.Crawler.CollectMetaTags {
		phase = "insert_metatags"

		tx4Ctx, cancelTx4 := cdb.TransactionContext(
			waitCtx,
			processCfg,
		)

		tx4Started := time.Now()

		tx4, tx4Err := db.BeginTx(tx4Ctx, nil)
		if tx4Err == nil {
			if fenceErr := ctx.validateIndexingFence(tx4); fenceErr != nil {
				tx4Err = fenceErr
			}
		}
		if tx4Err == nil {
			tx4Err = insertMetaTagsOnly(
				tx4,
				indexID,
				pageInfo.MetaTags,
			)

			if tx4Err == nil {
				tx4Err = tx4.Commit()
			}

			// Safe after a successful commit; releases the transaction
			// on any earlier error.
			_ = tx4.Rollback()
		}

		tx4Err = cdb.NormalizeTransactionError(tx4Ctx, tx4Err)
		cancelTx4()

		cdb.LogTransactionOutcome(
			"insertMetaTags",
			tx4Started,
			tx4Err,
		)

		if tx4Err != nil {
			cmn.DebugMsg(
				cmn.DbgLvlError,
				"MetaTags indexing failed for indexID %d: %v",
				indexID,
				tx4Err,
			)

			logIndexPagePhase(
				"insertMetaTags",
				phase,
				tx4Started,
				sourceID,
				indexID,
				tx4Err,
			)

			// The main page transaction has committed.
			// Continue processing keywords, ObjectAttributes and Time Series.
		} else {
			cmn.DebugMsg(
				cmn.DbgLvlDebug4,
				"[DEBUG-Indexing] MetaTags committed for indexID: %d",
				indexID,
			)
		}
	}

	// Stored all the main page information successfully.

	// ------------------------------------------------------------
	// Transaction 3: ObjectAttributes
	// ------------------------------------------------------------

	phase = "index_object_attributes"

	tx2Ctx, cancelTx2 := cdb.TransactionContext(
		waitCtx,
		processCfg,
	)
	defer cancelTx2()

	tx2, err := db.BeginTx(tx2Ctx, nil)
	if err != nil {
		err = cdb.NormalizeTransactionError(tx2Ctx, err)

		cmn.DebugMsg(
			cmn.DbgLvlError,
			"starting ObjectAttributes transaction for indexID %d: %v",
			indexID,
			err,
		)
	} else if fenceErr := ctx.validateIndexingFence(tx2); fenceErr != nil {
		_ = tx2.Rollback()
		err = fenceErr
		cmn.DebugMsg(cmn.DbgLvlError,
			"ObjectAttributes indexing fenced out for indexID %d: %v", indexID, err)
	} else {
		tx2Started := time.Now()
		tx2Committed := false

		// indexObjectAttributes must perform persistence only.
		// Its Time Series emission must be moved to tx3.
		err = indexObjectAttributes(
			tx2,
			objID,
			"webobject",
			detailsJSON,
			processCfg,
			nil,
		)

		if err == nil {
			err = tx2.Commit()
			if err == nil {
				tx2Committed = true
			}
		}

		if !tx2Committed {
			_ = tx2.Rollback()
			err = cdb.NormalizeTransactionError(tx2Ctx, err)

			cmn.DebugMsg(
				cmn.DbgLvlError,
				"ObjectAttributes indexing failed for indexID %d, objectID %d: %v",
				indexID,
				objID,
				err,
			)
		} else {
			cmn.DebugMsg(
				cmn.DbgLvlDebug4,
				"[DEBUG-Indexing] ObjectAttributes committed for objectID: %d",
				objID,
			)
		}

		cdb.LogTransactionOutcome(
			"indexObjectAttributes",
			tx2Started,
			err,
		)
	}

	// ------------------------------------------------------------
	// Transaction 4: Time Series
	// ------------------------------------------------------------

	phase = "emit_artifact_timeseries"

	tx3Ctx, cancelTx3 := cdb.TransactionContext(
		waitCtx,
		processCfg,
	)
	defer cancelTx3()

	tx3, err := db.BeginTx(tx3Ctx, nil)
	if err != nil {
		err = cdb.NormalizeTransactionError(tx3Ctx, err)

		cmn.DebugMsg(
			cmn.DbgLvlError,
			"starting Time Series transaction for indexID %d: %v",
			indexID,
			err,
		)
	} else if fenceErr := ctx.validateIndexingFence(tx3); fenceErr != nil {
		_ = tx3.Rollback()
		err = fenceErr
		cmn.DebugMsg(cmn.DbgLvlError,
			"Time Series emission fenced out for indexID %d: %v", indexID, err)
	} else {
		tx3Started := time.Now()
		tx3Committed := false

		metricEmitter := newCrawlerIndexedArtifactEmitter(
			tx3,
			processCfg,
		)

		metricSnapshot, tsErr :=
			metricEmitter.LoadEnabledMetricSnapshot()

		if tsErr == nil {
			tsErr = emitPersistedArtifact(
				tx3,
				processCfg,
				metricSnapshot,
				tse.IndexedArtifactInput{
					SourceKind: cfg.TimeSeriesSourceWebObject,
					IndexID:    indexID,
					RowID:      uint64(objID),

					ObjectType: "webobject",
					ObjectID:   uint64(objID),

					SubjectKey: objectHash,
					Hash:       objectHash,

					RawValue: string(detailsJSON),
					Value:    objectHash,

					Details: decodeArtifactDetails(detailsJSON),

					ObservedAt:      time.Now().UTC(),
					SourceUpdatedAt: utcNowPointer(),
				},
			)
		}

		if tsErr == nil {
			tsErr = tx3.Commit()
			if tsErr == nil {
				tx3Committed = true
			}
		}

		if !tx3Committed {
			_ = tx3.Rollback()
			tsErr = cdb.NormalizeTransactionError(
				tx3Ctx,
				tsErr,
			)

			cmn.DebugMsg(
				cmn.DbgLvlError,
				"Time Series emission failed for indexID %d, objectID %d: %v",
				indexID,
				objID,
				tsErr,
			)
		} else {
			cmn.DebugMsg(
				cmn.DbgLvlDebug4,
				"[DEBUG-Indexing] Time Series committed for objectID: %d",
				objID,
			)
		}

		cdb.LogTransactionOutcome(
			"emitArtifactTimeSeries",
			tx3Started,
			tsErr,
		)
	}

	// Main page indexing succeeded regardless of post-commit
	// ObjectAttributes or Time Series failures.
	return indexID, nil
}

// formatIndexPagePhase builds the single aggregated diagnostic line emitted for
// a failed indexPage phase. It intentionally includes no page payload, HTML,
// attributes, or SQL arguments; only the operation, phase, timing, identifiers,
// and the timeout classification.
func formatIndexPagePhase(operation, phase string, elapsed time.Duration, sourceID, indexID uint64, err error) string {
	return fmt.Sprintf(
		"operation=%s phase=%s elapsed=%s source_id=%d index_id=%d timeout=%t error=%v",
		operation, phase, elapsed, sourceID, indexID, cdb.IsTransactionTimeout(err), err,
	)
}

func logIndexPagePhase(operation, phase string, started time.Time, sourceID, indexID uint64, err error) {
	cmn.DebugMsg(cmn.DbgLvlError, "%s", formatIndexPagePhase(operation, phase, time.Since(started), sourceID, indexID, err))
}

func insertMetaTagsOnly(
	tx *sql.Tx,
	indexID uint64,
	metaTags []MetaTag,
) error {
	prepared := prepareMetaTags(metaTags)

	for start := 0; start < len(prepared); start += postgresMetaTagBatchSize {
		end := min(start+postgresMetaTagBatchSize, len(prepared))

		_, err := persistPostgresMetaTagBatch(
			tx,
			indexID,
			prepared[start:end],
		)
		if err != nil {
			return err
		}
	}

	return nil
}

func indexObjectAttributes(
	tx *sql.Tx,
	objectID int64,
	objectType string,
	detailsJSON []byte,
	currCfg *cfg.Config,
	metricSnapshot *tse.EnabledMetricSnapshot,
) error {

	if currCfg == nil || currCfg.AttributesIndexing.IsEmpty() {
		return nil
	}

	var data map[string]interface{}
	if err := json.Unmarshal(detailsJSON, &data); err != nil {
		return err
	}

	attrs := attributeDefinitionsForObject(currCfg, objectType)
	emitter := &tse.Emitter{
		Repository:  cdb.TransactionTimeSeriesRepository{Tx: tx, DBMS: cdb.DBPostgresStr},
		Scopes:      crawlerObjectAttributeScopeResolver{tx: tx},
		Cardinality: crawlerTimeSeriesCardinalityGuard{tx: tx},
		Config:      &currCfg.TimeSeries,
		Logger:      crawlerTimeSeriesLogger{},
	}

	// --- build lookup ---
	attrMap := make(map[string]cfg.AttributeDefinition)
	for _, a := range attrs {
		attrMap[a.Key] = a
	}

	// --- execution state ---
	executed := make(map[string]bool)

	// --- queue ---
	queue := []cfg.AttributeDefinition{}

	// --- seed: only index=true ---
	for _, a := range attrs {
		if a.Index {
			queue = append(queue, a)
		}
	}

	// --- process queue ---
	for len(queue) > 0 {
		attr := queue[0]
		queue = queue[1:]

		id := attr.Key + "|" + attr.Path
		if executed[id] {
			continue
		}
		executed[id] = true

		// --- extract ---
		var values []ExtractedValue

		if attr.IsCommandPath() {
			ctxCmd := CommandContext{
				ObjectID: objectID,
				Data:     data,
			}
			for _, value := range ExecuteCommand(attr, ctxCmd) {
				values = append(values, ExtractedValue{Value: value})
			}
		} else {
			tokens := GetParsedPath(attr.Path)
			values = ExtractWithTokensAndContext(data, tokens)
		}

		if len(values) == 0 {
			continue
		}

		cmn.DebugMsg(cmn.DbgLvlDebug4,
			"[DEBUG-Indexing] Attr key=%s extracted=%d",
			attr.Key, len(values),
		)

		// --- insert values ---
		for _, v := range values {
			raw := ToString(v.Value)
			if raw == "" {
				continue
			}

			normalized := ApplyNormalizers(raw, attr.Normalizers)
			if normalized == "" {
				continue
			}

			hash := hashString(normalized)

			inserted, err := insertObjectAttribute(
				tx,
				objectID,
				objectType,
				attr.Key,
				raw,
				normalized,
				hash,
				attr.IndexType,
				v.SourcePath, v.ContextPath, v.ContextRef,
			)
			if err != nil {
				return err
			}
			if !inserted {
				continue
			}
			if currCfg.TimeSeries.Enabled {
				siblings, siblingErr := loadObjectAttributeSiblings(tx, uint64(objectID), objectType, v.ContextRef)
				if siblingErr != nil {
					if currCfg.TimeSeries.Defaults.FailurePolicy == cfg.TimeSeriesFailureFailIndexing {
						return siblingErr
					}
					if currCfg.TimeSeries.Defaults.FailurePolicy != cfg.TimeSeriesFailureSkip {
						crawlerTimeSeriesLogger{}.Errorf("load sibling attributes: %v", siblingErr)
					}
					continue
				}
				if err = emitter.EmitObjectAttribute(metricSnapshot, tse.ObjectAttributeInput{
					ObjectType: objectType, ObjectID: uint64(objectID), AttributeKey: attr.Key,
					RawValue: raw, NormalizedValue: normalized, AttributeType: attr.IndexType,
					SelectorPath: attr.Path, Transformations: append([]string(nil), attr.Normalizers...),
					ObjectDetails: data, SiblingAttributes: siblings, ObservedAt: time.Now().UTC(),
				}); err != nil {
					return err
				}
			}
		}

		// --- trigger RunAlso ---
		for _, depKey := range attr.RunAlso {
			if dep, ok := attrMap[depKey]; ok {
				queue = append(queue, dep)
			}
		}
	}

	return nil
}

func hashString(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func insertObjectAttribute(
	tx *sql.Tx,
	objectID int64,
	objectType string,
	key string,
	raw string,
	normalized string,
	hash string,
	attrType string,
	sourcePath string,
	contextPath string,
	contextRef string,
) (bool, error) {

	result, err := tx.Exec(`
		INSERT INTO ObjectAttributes
			(object_id, object_type, attribute_key, attribute_value, normalized_value, value_hash, attribute_type, source_path, context_path, context_ref)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, ''), NULLIF($9, ''), NULLIF($10, ''))
		ON CONFLICT DO NOTHING
	`,
		objectID,
		objectType,
		key,
		raw, // maps to attribute_value
		normalized,
		hash,
		attrType,
		sourcePath, contextPath, contextRef,
	)

	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return rows == 1, nil
}

// indexNetInfo indexes the network information of a source in the database
func indexNetInfo(db cdb.Handler, url string, pageInfo *PageInfo, flags int,
	fence func(*sql.Tx) error) (resultIndexID uint64, retErr error) {
	// Acquire a lock to ensure that only one goroutine is accessing the database
	//indexPageMutex.Lock()
	//defer indexPageMutex.Unlock()

	pageInfo.URL = url

	// Before updating the source state, check if the database connection is still alive
	err := db.WaitForConnection(config, 0)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, dbConnCheckErr, err)
		return 0, err
	}

	// Start a transaction bounded by database.transaction_timeout.
	// indexNetInfo has no caller context plumbed through, so the bound is
	// derived from the page configuration alone.
	txCtx, cancelTx := cdb.TransactionContext(context.Background(), pageInfo.Config)
	defer cancelTx()
	tx, err := db.BeginTx(txCtx, nil)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "starting transaction: %v", err)
		return 0, cdb.NormalizeTransactionError(txCtx, err)
	}
	if fence != nil {
		if fenceErr := fence(tx); fenceErr != nil {
			_ = tx.Rollback()
			return 0, fenceErr
		}
	}
	txStarted := time.Now()
	defer func() {
		_ = tx.Rollback()
		retErr = cdb.NormalizeTransactionError(txCtx, retErr)
		cdb.LogTransactionOutcome("indexNetInfo", txStarted, retErr)
	}()
	metricEmitter := newCrawlerIndexedArtifactEmitter(tx, pageInfo.Config)
	metricSnapshot, err := metricEmitter.LoadEnabledMetricSnapshot()
	if err != nil {
		rollbackTransaction(tx)
		return 0, err
	}

	// Insert or update the page in SearchIndex
	indexID, err := insertOrUpdateSearchIndex(tx, url, pageInfo)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "inserting or updating SearchIndex: %v", err)
		rollbackTransaction(tx)
		return 0, err
	}

	// If flags first bit is set to 1 or if flags is 0, try to insert NetInfo
	if flags == 1 || flags == 0 {
		// Insert NetInfo into the database (if available)
		if pageInfo.NetInfo != nil {
			err = insertNetInfo(tx, indexID, pageInfo.NetInfo, pageInfo.Config, metricSnapshot)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "inserting NetInfo: %v", err)
				rollbackTransaction(tx)
				return 0, err
			}
		}
	}

	// If flags second bit is set to 1 or if flags is 0, try to insert HTTPInfo
	if flags == 2 || flags == 0 {
		// Insert HTTPInfo into the database (if available)
		if pageInfo.HTTPInfo != nil {
			err = insertHTTPInfo(tx, indexID, pageInfo.HTTPInfo, pageInfo.Config, metricSnapshot)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "inserting HTTPInfo: %v", err)
				rollbackTransaction(tx)
				return 0, err
			}
		}
	}

	// Commit the transaction
	err = commitTransaction(tx)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, dbConnTransErr, err)
		rollbackTransaction(tx)
		return 0, err
	}

	// Return the index ID
	return indexID, nil
}

// insertOrUpdateSearchIndex inserts or updates a search index entry in the database.
// It takes a transaction object (tx), the URL of the page (url), and the page information (pageInfo).
// It returns the index ID of the inserted or updated entry and an error, if any.
func insertOrUpdateSearchIndex(tx *sql.Tx, url string, pageInfo *PageInfo) (uint64, error) {
	var indexID uint64 // The index ID of the page (supports very large numbers)

	// Check if detectedLang and detectedType are not empty and are valid UTF8 strings
	if !utf8.ValidString((*pageInfo).DetectedLang) {
		(*pageInfo).DetectedLang = ""
	}
	if !utf8.ValidString((*pageInfo).DetectedType) {
		(*pageInfo).DetectedType = ""
	}

	// Check if title and summary are not empty and are valid UTF8 strings
	if !utf8.ValidString((*pageInfo).Title) {
		(*pageInfo).Title = "No Title"
	}
	if !utf8.ValidString((*pageInfo).Summary) {
		(*pageInfo).Summary = ""
	}

	// Step 1: Insert into SearchIndex
	err := tx.QueryRow(`
		INSERT INTO SearchIndex
			(page_url, title, summary, detected_lang, detected_type, last_updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (page_url) DO UPDATE
		SET
			title = COALESCE(NULLIF(BTRIM(EXCLUDED.title), ''), SearchIndex.title),
    		summary = COALESCE(NULLIF(BTRIM(EXCLUDED.summary), ''), SearchIndex.summary),

    		detected_lang = COALESCE(NULLIF(BTRIM(EXCLUDED.detected_lang), ''), SearchIndex.detected_lang),
    		detected_type = COALESCE(NULLIF(BTRIM(EXCLUDED.detected_type), ''), SearchIndex.detected_type),

			last_updated_at = NOW()
		RETURNING index_id`,
		url, strLeft((*pageInfo).Title, 255), (*pageInfo).Summary,
		strLeft((*pageInfo).DetectedLang, 8), strLeft((*pageInfo).DetectedType, 255)).Scan(&indexID)
	if err != nil {
		return 0, err // Handle error appropriately
	}

	// Step 2: Insert into SourceSearchIndex for the associated sourceID
	_, err = tx.Exec(`
		INSERT INTO SourceSearchIndex (source_id, index_id)
		VALUES ($1, $2)
		ON CONFLICT (source_id, index_id) DO NOTHING`, (*pageInfo).sourceID, indexID)
	if err != nil {
		return 0, err // Handle error appropriately
	}

	return indexID, nil
}

func strLeft(s string, x int) string {
	runes := []rune(s)
	if x < 0 || x > len(runes) {
		return s
	}
	return string(runes[:x])
}

// insertOrUpdateWebObjects inserts or updates a web object entry in the database.
// It takes a transaction object (tx), the index ID of the page (indexID), and the page information (pageInfo).
// It returns an error, if any.
func insertOrUpdateWebObjects(tx *sql.Tx, indexID uint64, pageInfo *PageInfo) (int64, []byte, string, error) {
	// Prepare the "Details" field for insertion
	details := make(map[string]any)
	if pageInfo.CrowlerMeta == nil {
		pageInfo.CrowlerMeta = NewCrowlerMeta(nil, nil)
	}
	details[CrowlerMetaKey] = pageInfo.CrowlerMeta
	details["performance"] = (*pageInfo).PerfInfo
	if pageInfo.DocumentOutcome != nil {
		details["document_outcome"] = pageInfo.DocumentOutcome
	}
	links := []string{}
	for _, link := range (*pageInfo).Links {
		links = append(links, link.Link)
	}
	details["links"] = links
	details["detected_tech"] = (*pageInfo).DetectedTech

	// Create a JSON out of the details
	detailsJSON, err := normalizeJSON(details)
	if err != nil {
		return 0, nil, "", err
	}
	// Print the detailsJSON
	//fmt.Println(string(detailsJSON))

	detectedTechJSON, err := normalizeJSON((*pageInfo).DetectedTech)
	if err != nil {
		detectedTechJSON = []byte{}
	}

	var scrapedDataJSON []byte
	if len((*pageInfo).ScrapedData) > 0 {
		// Prepare the "Scraped Data" field for insertion
		scrapedDoc1 := make(map[string]interface{})
		// Transform the scraped data into a JSON object
		for _, value := range (*pageInfo).ScrapedData {
			if value == nil {
				continue
			}
			scrapedItemJSON, err := normalizeJSON(value)
			if err != nil {
				return 0, nil, "", err
			}
			doc2 := make(map[string]interface{})
			err = json.Unmarshal(scrapedItemJSON, &doc2)
			if err != nil {
				return 0, nil, "", err
			}

			// Add scrapedItemJSON to ScrapedJSON document
			mergeMaps(scrapedDoc1, doc2)
		}
		// Wrap ScrapedDoc1 in a "scraped" tag
		scrapedDoc1 = map[string]interface{}{"scraped_data": scrapedDoc1}

		// Convert the scraped data to JSON
		scrapedDataJSON, err = normalizeJSON(scrapedDoc1)
		if err != nil {
			return 0, nil, "", err
		}

		// Combine the scraped data and the details
		if len(scrapedDataJSON) > 0 {
			var doc1 map[string]any
			var doc2 map[string]any

			err := json.Unmarshal(detailsJSON, &doc1)
			if err != nil {
				return 0, nil, "", err
			}
			err = json.Unmarshal(scrapedDataJSON, &doc2)
			if err != nil {
				return 0, nil, "", err
			}

			// Merges doc2 into doc1
			mergeMaps(doc1, doc2)

			detailsJSON, err = normalizeJSON(doc1)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "normalizing JSON: %v", err)
				return 0, nil, "", err
			}
		}
		// For debugging purposes:
		/*
			// Extract the "links" tag from detailsJSON
			var processedDetails map[string]interface{}
			err = json.Unmarshal(detailsJSON, &processedDetails)
			if err != nil {
				return 0, nil, "", err
			}
			// Print the links tag
			fmt.Printf("Processed Links: %v\n", processedDetails["links"])
			fmt.Printf("-------------------------\n")
			fmt.Printf("Received Links: %v\n", pageInfo.Links)
		*/
		//fmt.Println(string(detailsJSON))
	}

	// Rebuild the complete document after value-level cleanup. PostgreSQL JSONB
	// rejects U+0000 and malformed Unicode escapes even when Go can marshal them.
	var finalDetails any
	if err := json.Unmarshal(detailsJSON, &finalDetails); err != nil {
		return 0, nil, "", fmt.Errorf("decoding WebObject details before insert: %w", err)
	}
	detailsJSON, err = normalizeJSON(finalDetails)
	if err != nil {
		return 0, nil, "", fmt.Errorf("normalizing WebObject details before insert: %w", err)
	}

	// Extract Scraped Data and Detected Tech from detailsJSON
	htmlContent := bytes.ToValidUTF8([]byte((*pageInfo).HTML), []byte{})
	textContent := bytes.ToValidUTF8([]byte((*pageInfo).BodyText), []byte{})

	// Calculate the SHA256 hash of the body text
	hasher := sha256.New()
	bytesToHash := []byte{}
	if len(textContent) > 0 {
		bytesToHash = []byte(textContent)
	} else if len(htmlContent) > 0 {
		bytesToHash = []byte(htmlContent)
	} else {
		hasher.Write([]byte(detailsJSON))
	}
	bytesToHash = append(bytesToHash, scrapedDataJSON...)
	bytesToHash = append(bytesToHash, detectedTechJSON...)
	hasher.Write(bytesToHash)
	hash := hex.EncodeToString(hasher.Sum(nil))

	var objID int64

	// Step 1: Insert into WebObjects
	err = tx.QueryRow(`
		WITH upsert AS (
		INSERT INTO WebObjects (object_hash, object_content, object_html, details)
		VALUES ($1, $2, $3, $4::jsonb)
		ON CONFLICT (object_hash) DO UPDATE
		SET
			object_content = COALESCE(
				NULLIF(BTRIM(EXCLUDED.object_content), ''),
				WebObjects.object_content
			),
			details = COALESCE(
				NULLIF(EXCLUDED.details, '{}'::jsonb),
				WebObjects.details
			)
		RETURNING object_id
	)
	SELECT object_id
	FROM upsert
	FOR UPDATE;`, hash, textContent, htmlContent, detailsJSON).Scan(&objID)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "inserting into WebObjectsIndex: %v", detailsJSON)
		return objID, detailsJSON, hash, err
	}

	// Step 2: Insert into WebObjectsIndex for the associated sourceID
	_, err = tx.Exec(`
		INSERT INTO WebObjectsIndex (index_id, object_id)
		VALUES ($1, $2)
		ON CONFLICT (index_id, object_id) DO NOTHING`, indexID, objID)
	if err != nil {
		return objID, detailsJSON, hash, err
	}

	return objID, detailsJSON, hash, nil
}

func mergeMaps(dst, src map[string]interface{}) {
	for key, valueSrc := range src {
		if valueDst, ok := dst[key]; ok {
			// Check if both are maps and do a recursive merge
			if mapValueSrc, okSrc := valueSrc.(map[string]interface{}); okSrc {
				if mapValueDst, okDst := valueDst.(map[string]interface{}); okDst {
					mergeMaps(mapValueDst, mapValueSrc)
					continue
				}
			}
			// Otherwise, replace the destination value with the source value
		}
		dst[key] = valueSrc
	}
}

// insertNetInfo inserts network information into the database for a given index ID.
// It takes a transaction, index ID, and a NetInfo object as parameters.
// It returns an error if there was a problem executing the SQL statement.
func insertNetInfo(tx *sql.Tx, indexID uint64, netInfo *neti.NetInfo, currCfg *cfg.Config, snapshot *tse.EnabledMetricSnapshot) error {
	// encode the NetInfo object as JSON
	details, err := json.Marshal(netInfo)
	if err != nil {
		return err
	}

	// Calculate the SHA256 hash of the details
	hasher := sha256.New()
	hasher.Write(details)
	hash := hex.EncodeToString(hasher.Sum(nil))

	var netinfoID int64
	// Attempt to insert into NetInfo, or on conflict update as needed and return the netinfo_id
	err = tx.QueryRow(`
		INSERT INTO NetInfo (details_hash, details)
		VALUES ($1, $2::jsonb)
		ON CONFLICT (details_hash) DO UPDATE
		SET
			details = COALESCE(
				NULLIF(EXCLUDED.details, '{}'::jsonb),
				NetInfo.details
			)
		RETURNING netinfo_id;
	`, hash, details).Scan(&netinfoID)
	if err != nil {
		return err
	}

	_, err = tx.Exec(`
    INSERT INTO NetInfoIndex (netinfo_id, index_id)
    VALUES ($1, $2)
    ON CONFLICT (netinfo_id, index_id) DO UPDATE
    SET last_updated_at = CURRENT_TIMESTAMP
	`, netinfoID, indexID)
	if err != nil {
		return err
	}

	if err = indexObjectAttributes(tx, netinfoID, "netinfo", details, currCfg, snapshot); err != nil {
		return err
	}
	return emitPersistedArtifact(tx, currCfg, snapshot, tse.IndexedArtifactInput{
		SourceKind: cfg.TimeSeriesSourceNetInfo, IndexID: indexID, RowID: uint64(netinfoID),
		ObjectType: "netinfo", ObjectID: uint64(netinfoID), SubjectKey: hash, Hash: hash,
		RawValue: string(details), Value: hash, Details: decodeArtifactDetails(details), ObservedAt: time.Now().UTC(), SourceUpdatedAt: utcNowPointer(),
	})
}

// insertHTTPInfo inserts HTTP header information into the database for a given index ID.
// It takes a transaction, index ID, and an HTTPDetails object as parameters.
// It returns an error if there was a problem executing the SQL statement.
func insertHTTPInfo(tx *sql.Tx, indexID uint64, httpInfo *httpi.HTTPDetails, currCfg *cfg.Config, snapshot *tse.EnabledMetricSnapshot) error {
	// Encode the HTTPDetails object as JSON
	details, err := json.Marshal(httpInfo)
	if err != nil {
		return err
	}

	// calculate the SHA256 hash of the details
	hasher := sha256.New()
	hasher.Write(details)
	hash := hex.EncodeToString(hasher.Sum(nil))

	// Insert or update HTTPInfo and return httpinfo_id
	var httpinfoID int64
	err = tx.QueryRow(`
        INSERT INTO HTTPInfo (details_hash, details)
        VALUES ($1, $2::jsonb)
        ON CONFLICT (details_hash) DO UPDATE
		SET
			details = COALESCE(
				NULLIF(EXCLUDED.details, '{}'::jsonb),
				HTTPInfo.details
			)
		RETURNING httpinfo_id;
    `, hash, details).Scan(&httpinfoID)
	if err != nil {
		return err
	}

	// Now, insert or update the HTTPInfoIndex to link the HTTPInfo entry with the indexID
	_, err = tx.Exec(`
        INSERT INTO HTTPInfoIndex (httpinfo_id, index_id)
        VALUES ($1, $2)
        ON CONFLICT (httpinfo_id, index_id) DO UPDATE
        SET last_updated_at = CURRENT_TIMESTAMP
    `, httpinfoID, indexID)
	if err != nil {
		return err
	}

	if err = indexObjectAttributes(tx, httpinfoID, "httpinfo", details, currCfg, snapshot); err != nil {
		return err
	}
	return emitPersistedArtifact(tx, currCfg, snapshot, tse.IndexedArtifactInput{
		SourceKind: cfg.TimeSeriesSourceHTTPInfo, IndexID: indexID, RowID: uint64(httpinfoID),
		ObjectType: "httpinfo", ObjectID: uint64(httpinfoID), SubjectKey: hash, Hash: hash,
		RawValue: string(details), Value: hash, Details: decodeArtifactDetails(details), ObservedAt: time.Now().UTC(), SourceUpdatedAt: utcNowPointer(),
	})
}

func truncateUTF8(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// insertMetaTags inserts meta tags into the database for a given index ID.
// It takes a transaction, index ID, and a map of meta tags as parameters.
// Each meta tag is inserted into the MetaTags table with the corresponding index ID, name, and content.
// Returns an error if there was a problem executing the SQL statement.
func insertMetaTags(tx *sql.Tx, indexID uint64, metaTags []MetaTag) error {
	// Keep the legacy per-row path used by the portable database integrations;
	// the crawler's PostgreSQL path below is deliberately set-oriented.
	for _, metatag := range metaTags {
		name := metatag.Name
		if len(name) > 256 {
			name = truncateUTF8(name, 256)
		}
		content := metatag.Content
		if len(content) > 1024 {
			content = truncateUTF8(content, 1024)
		}
		if !utf8.ValidString(name) {
			name = strings.ToValidUTF8(name, "")
		}
		if !utf8.ValidString(content) {
			content = strings.ToValidUTF8(content, "")
		}
		var metatagID int64
		err := tx.QueryRow(`SELECT metatag_id FROM MetaTags WHERE name = $1 AND content = $2`, name, content).Scan(&metatagID)
		if errors.Is(err, sql.ErrNoRows) {
			err = tx.QueryRow(`INSERT INTO MetaTags (name, content) VALUES ($1, $2)
				ON CONFLICT (name, content) DO UPDATE SET name = EXCLUDED.name
				RETURNING metatag_id`, name, content).Scan(&metatagID)
		}
		if err != nil {
			return err
		}
		if err = tx.QueryRow(`INSERT INTO MetaTagsIndex (index_id, metatag_id) VALUES ($1, $2)
			ON CONFLICT (index_id, metatag_id) DO UPDATE SET metatag_id = EXCLUDED.metatag_id
			RETURNING sim_id`, indexID, metatagID).Scan(new(uint64)); err != nil {
			return err
		}
	}
	return nil
}

func insertMetaTagsWithTimeSeries(tx *sql.Tx, indexID uint64, metaTags []MetaTag, currCfg *cfg.Config, snapshot *tse.EnabledMetricSnapshot) error {
	emitter := newCrawlerIndexedArtifactEmitter(tx, currCfg)
	prepared := prepareMetaTags(metaTags)
	for start := 0; start < len(prepared); start += postgresMetaTagBatchSize {
		end := min(start+postgresMetaTagBatchSize, len(prepared))
		persisted, err := persistPostgresMetaTagBatch(tx, indexID, prepared[start:end])
		if err != nil {
			return err
		}
		for _, stored := range persisted {
			if emitter != nil {
				err = emitter.EmitIndexedArtifact(snapshot, metaTagTimeSeriesInput(indexID, stored))
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func metaTagTimeSeriesInput(indexID uint64, stored persistedMetaTag) tse.IndexedArtifactInput {
	canonicalName := strings.ToLower(strings.TrimSpace(norm.NFC.String(stored.name)))
	return tse.IndexedArtifactInput{
		SourceKind: cfg.TimeSeriesSourceMetatag, IndexID: indexID,
		RowID: uint64(stored.metatagID), LinkID: stored.metatagIndexID,
		SubjectKey: canonicalName, Name: stored.name, RawValue: stored.content, Value: stored.content,
		Attributes: map[string]interface{}{"name": stored.name, "content": stored.content},
		ObservedAt: time.Now().UTC(),
	}
}

const postgresMetaTagBatchSize = 500

type persistedMetaTag struct {
	name, content  string
	metatagID      int64
	metatagIndexID uint64
}

// prepareMetaTags performs cleanup before truncation so malformed byte sequences
// cannot turn into replacement runes at a boundary. PostgreSQL's name column is
// VARCHAR(255); content retains the crawler's established 1024-rune limit.
func prepareMetaTags(metaTags []MetaTag) []persistedMetaTag {
	result := make([]persistedMetaTag, 0, len(metaTags))
	type metaTagKey struct{ name, content string }
	seen := make(map[metaTagKey]struct{}, len(metaTags))
	for _, metatag := range metaTags {
		name := truncateUTF8(strings.ToValidUTF8(metatag.Name, ""), 255)
		content := truncateUTF8(strings.ToValidUTF8(metatag.Content, ""), 1024)
		key := metaTagKey{name: name, content: content}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, persistedMetaTag{name: name, content: content})
	}
	return result
}

// persistPostgresMetaTagBatch uses array parameters so both statement count and
// parameter count remain bounded. The resolving statement runs after INSERT's
// conflict waits, recovering the authoritative row and relationship identities.
func persistPostgresMetaTagBatch(tx *sql.Tx, indexID uint64, batch []persistedMetaTag) ([]persistedMetaTag, error) {
	if len(batch) == 0 {
		return nil, nil
	}
	names, contents := make([]string, len(batch)), make([]string, len(batch))
	for i := range batch {
		names[i], contents[i] = batch[i].name, batch[i].content
	}
	if _, err := tx.Exec(`
		WITH input AS (
			SELECT name, content FROM unnest($1::text[], $2::text[]) AS i(name, content)
		)
		INSERT INTO MetaTags (name, content)
		SELECT name, content FROM input
		ON CONFLICT (name, content) DO NOTHING`, pq.Array(names), pq.Array(contents)); err != nil {
		return nil, err
	}
	// Link insertion and identity lookup are separate statements on purpose. A
	// conflicting INSERT waits for its concurrent owner, and the following
	// READ COMMITTED snapshot can then see that owner's committed row. Avoiding
	// a dummy UPDATE preserves the relationship timestamps and skips its WAL.
	if _, err := tx.Exec(`
		WITH input AS (
			SELECT name, content
			FROM unnest($1::text[], $2::text[]) AS i(name, content)
		), resolved AS (
			SELECT m.metatag_id
			FROM input i JOIN MetaTags m ON m.name = i.name AND m.content = i.content
		)
		INSERT INTO MetaTagsIndex (index_id, metatag_id)
		SELECT $3, metatag_id FROM resolved
		ON CONFLICT (index_id, metatag_id) DO NOTHING`, pq.Array(names), pq.Array(contents), indexID); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`
		WITH input AS (
			SELECT name, content, ordinality
			FROM unnest($1::text[], $2::text[]) WITH ORDINALITY AS i(name, content, ordinality)
		)
		SELECT i.name, i.content, m.metatag_id, mi.sim_id
		FROM input i
		JOIN MetaTags m ON m.name = i.name AND m.content = i.content
		JOIN MetaTagsIndex mi ON mi.metatag_id = m.metatag_id AND mi.index_id = $3
		ORDER BY i.ordinality`, pq.Array(names), pq.Array(contents), indexID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]persistedMetaTag, 0, len(batch))
	for rows.Next() {
		var stored persistedMetaTag
		if err = rows.Scan(&stored.name, &stored.content, &stored.metatagID, &stored.metatagIndexID); err != nil {
			return nil, err
		}
		result = append(result, stored)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(result) != len(batch) {
		return nil, fmt.Errorf("PostgreSQL metatag upsert returned %d of %d rows", len(result), len(batch))
	}
	return result, nil
}

func canonicalKeyword(keyword string) string {
	if len(keyword) > 256 {
		keyword = truncateUTF8(keyword, 256)
	}
	keyword = strings.TrimSpace(keyword)
	if !utf8.ValidString(keyword) {
		keyword = strings.ToValidUTF8(keyword, "")
	}
	return strings.ToLower(norm.NFC.String(keyword))
}

func insertKeyword(db cdb.Handler, keyword string) (int, error) {
	keyword = canonicalKeyword(keyword)
	if keyword == "" {
		return 0, fmt.Errorf("invalid keyword")
	}

	var keywordID int

	// Try to insert the keyword. ON CONFLICT DO NOTHING avoids rewriting
	// an existing keyword row just to retrieve its ID.
	err := db.QueryRow(`
		INSERT INTO Keywords (keyword)
		VALUES ($1)
		ON CONFLICT (keyword) DO UPDATE
		SET keyword = EXCLUDED.keyword
		WHERE Keywords.last_updated_at <
			CURRENT_TIMESTAMP - INTERVAL '30 seconds'
		RETURNING keyword_id;`,
		keyword,
	).Scan(&keywordID)

	if err == nil {
		return keywordID, nil
	}

	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}

	// Another worker already inserted the keyword, or inserted it while this
	// worker was attempting the INSERT. This is a separate statement, so under
	// PostgreSQL READ COMMITTED it sees the newly committed row.
	err = db.QueryRow(`
		SELECT keyword_id
		FROM Keywords
		WHERE LOWER(keyword) = $1`,
		keyword,
	).Scan(&keywordID)
	if err != nil {
		return 0, err
	}

	return keywordID, nil
}

func uniqueStrings(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if !utf8.ValidString(s) {
			s = strings.ToValidUTF8(s, "")
		}
		if s == "" {
			continue
		}
		s = norm.NFC.String(s)
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func insertKeywords(db cdb.Handler, indexID uint64, pageInfo *PageInfo) error {
	return insertKeywordsWithTimeSeries(db, indexID, pageInfo, nil)
}

func insertKeywordsWithTimeSeries(
	db cdb.Handler,
	indexID uint64,
	pageInfo *PageInfo,
	currCfg *cfg.Config,
) error {
	return insertKeywordsWithTimeSeriesWithFence(db, indexID, pageInfo, currCfg, nil)
}

func insertKeywordsWithTimeSeriesWithFence(
	db cdb.Handler,
	indexID uint64,
	pageInfo *PageInfo,
	currCfg *cfg.Config,
	fence func(*sql.Tx) error,
) error {
	cmn.DebugMsg(
		cmn.DbgLvlDebug4,
		"[DEBUG-Indexing] Inserting keywords for indexID: %d",
		indexID,
	)

	ordered, occurrences := preparePageKeywords(pageInfo)

	collectTimeSeries := currCfg != nil && currCfg.TimeSeries.Enabled
	var timeSeriesInputs []tse.IndexedArtifactInput

	var persisted []persistedKeyword
	var err error
	if db.DBMS() == cdb.DBPostgresStr {
		persisted, err = upsertPostgresKeywords(db, currCfg, indexID, ordered, occurrences, fence)
	} else {
		persisted, err = upsertPortableKeywords(db, indexID, ordered, occurrences)
	}
	if err != nil {
		return err
	}

	if collectTimeSeries {
		timeSeriesInputs = keywordTimeSeriesInputs(indexID, persisted)
	}

	return emitIndexedArtifactsStandalone(db, currCfg, timeSeriesInputs)
}

func preparePageKeywords(pageInfo *PageInfo) ([]string, map[string]int64) {
	occurrences := make(map[string]int64, len(pageInfo.Keywords))
	for _, keyword := range pageInfo.Keywords {
		normalized := canonicalKeyword(keyword)
		if normalized != "" {
			occurrences[normalized]++
		}
	}

	// Preserve the existing normalized/sorted PageInfo behavior.
	pageInfo.Keywords = uniqueStrings(pageInfo.Keywords)
	sort.Strings(pageInfo.Keywords)

	ordered := make([]string, 0, len(occurrences))
	seen := make(map[string]struct{}, len(occurrences))
	for _, keyword := range pageInfo.Keywords {
		normalized := canonicalKeyword(keyword)
		if normalized == "" {
			continue
		}
		if _, ok := seen[normalized]; ok {
			continue
		}

		seen[normalized] = struct{}{}
		ordered = append(ordered, normalized)
	}
	return ordered, occurrences
}

func keywordTimeSeriesInputs(indexID uint64, persisted []persistedKeyword) []tse.IndexedArtifactInput {
	inputs := make([]tse.IndexedArtifactInput, 0, len(persisted))
	for _, stored := range persisted {
		inputs = append(inputs, tse.IndexedArtifactInput{
			SourceKind: cfg.TimeSeriesSourceKeyword, IndexID: indexID,
			RowID: uint64(stored.keywordID), LinkID: stored.keywordIndexID,
			SubjectKey: stored.keyword, Name: stored.keyword, RawValue: stored.keyword,
			Value: stored.occurrences, Occurrences: stored.occurrences,
			Attributes: map[string]interface{}{
				"keyword": stored.keyword, "occurrences": stored.occurrences,
			},
			ObservedAt: time.Now().UTC(),
		})
	}
	return inputs
}

type persistedKeyword struct {
	keyword        string
	keywordID      int64
	keywordIndexID uint64
	occurrences    int64
}

func upsertPortableKeywords(db cdb.Handler, indexID uint64, ordered []string, occurrences map[string]int64) ([]persistedKeyword, error) {
	result := make([]persistedKeyword, 0, len(ordered))
	for _, keyword := range ordered {
		keywordID, err := insertKeyword(db, keyword)
		if err != nil {
			return nil, err
		}

		count := occurrences[keyword]
		if count < 1 {
			count = 1
		}

		var keywordIndexID uint64
		var storedOccurrences sql.NullInt64

		err = db.QueryRow(`
			INSERT INTO KeywordIndex (keyword_id, index_id, occurrences)
			VALUES ($1, $2, $3)
			ON CONFLICT (keyword_id, index_id)
			DO UPDATE SET occurrences = EXCLUDED.occurrences
			RETURNING keyword_index_id, occurrences`,
			keywordID,
			indexID,
			count,
		).Scan(&keywordIndexID, &storedOccurrences)
		if err != nil {
			return nil, err
		}

		count = 1
		if storedOccurrences.Valid {
			count = storedOccurrences.Int64
		}

		result = append(result, persistedKeyword{keyword, int64(keywordID), keywordIndexID, count})
	}
	return result, nil
}

// PostgreSQL arrays keep the statement and parameter counts bounded. Batches are
// committed together, so callers never observe a page with only some keyword links.
const postgresKeywordBatchSize = 500

func upsertPostgresKeywords(db cdb.Handler, currCfg *cfg.Config, indexID uint64, ordered []string, occurrences map[string]int64, fence func(*sql.Tx) error) (persisted []persistedKeyword, retErr error) {
	if len(ordered) == 0 {
		return nil, nil
	}
	txCtx, cancelTx := cdb.TransactionContext(context.Background(), currCfg)
	defer cancelTx()
	tx, err := db.BeginTx(txCtx, nil)
	if err != nil {
		return nil, cdb.NormalizeTransactionError(txCtx, err)
	}
	defer func() {
		_ = tx.Rollback()
		retErr = cdb.NormalizeTransactionError(txCtx, retErr)
	}()
	if fence != nil {
		if fenceErr := fence(tx); fenceErr != nil {
			return nil, fenceErr
		}
	}

	result, err := upsertPostgresKeywordRowsTx(tx, indexID, ordered, occurrences)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}

// upsertPostgresKeywordRowsTx performs the bounded, transactional keyword and
// KeywordIndex upsert on an already open transaction.
//
// It is split out from upsertPostgresKeywords so a test can run the exact
// production statement against one transaction. The thirty-second suppression
// window compares `Keywords.last_updated_at` with `CURRENT_TIMESTAMP`, and
// PostgreSQL evaluates `CURRENT_TIMESTAMP` once per transaction. Running the
// baseline and the upsert in the same transaction is therefore the only way to
// probe the window boundary without either waiting thirty real seconds or
// letting scheduler delay decide which branch executes.
func upsertPostgresKeywordRowsTx(tx *sql.Tx, indexID uint64, ordered []string, occurrences map[string]int64) ([]persistedKeyword, error) {
	if tx == nil {
		return nil, errors.New("postgres keyword upsert requires an active transaction")
	}

	result := make([]persistedKeyword, 0, len(ordered))
	for start := 0; start < len(ordered); start += postgresKeywordBatchSize {
		end := min(start+postgresKeywordBatchSize, len(ordered))
		keywords := ordered[start:end]
		counts := make([]int64, len(keywords))
		for i, keyword := range keywords {
			counts[i] = occurrences[keyword]
			if counts[i] < 1 {
				counts[i] = 1
			}
		}

		_, queryErr := tx.Exec(`
			WITH input AS (
				SELECT keyword FROM unnest($1::text[]) AS i(keyword)
			)
			INSERT INTO Keywords (keyword)
			SELECT keyword FROM input
			ON CONFLICT (keyword) DO UPDATE SET keyword = EXCLUDED.keyword
			WHERE Keywords.last_updated_at < CURRENT_TIMESTAMP - INTERVAL '30 seconds'`,
			pq.Array(keywords))
		if queryErr != nil {
			return nil, queryErr
		}

		// Resolving in a second statement is intentional. Under READ COMMITTED it
		// obtains a fresh snapshot after a concurrent conflicting inserter commits.
		rows, queryErr := tx.Query(`
			WITH input AS (
				SELECT keyword, occurrences, ordinality
				FROM unnest($1::text[], $2::bigint[]) WITH ORDINALITY AS i(keyword, occurrences, ordinality)
			), resolved AS (
				SELECT i.keyword, i.occurrences, i.ordinality, k.keyword_id
				FROM input i JOIN Keywords k ON LOWER(k.keyword) = i.keyword
			), linked AS (
				INSERT INTO KeywordIndex (keyword_id, index_id, occurrences)
				SELECT keyword_id, $3, occurrences FROM resolved
				ON CONFLICT (keyword_id, index_id) DO UPDATE SET occurrences = EXCLUDED.occurrences
				RETURNING keyword_index_id, keyword_id, occurrences
			)
			SELECT r.keyword, r.keyword_id, l.keyword_index_id, l.occurrences
			FROM resolved r JOIN linked l USING (keyword_id)
			ORDER BY r.ordinality`, pq.Array(keywords), pq.Array(counts), indexID)
		if queryErr != nil {
			return nil, queryErr
		}
		for rows.Next() {
			var stored persistedKeyword
			if scanErr := rows.Scan(&stored.keyword, &stored.keywordID, &stored.keywordIndexID, &stored.occurrences); scanErr != nil {
				_ = rows.Close()
				return nil, scanErr
			}
			result = append(result, stored)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if len(result) != end {
			return nil, fmt.Errorf("PostgreSQL keyword upsert returned %d of %d rows", len(result), end)
		}
	}
	return result, nil
}

// rollbackTransaction rolls back a transaction.
// It takes a pointer to a sql.Tx as input and rolls back the transaction.
// If an error occurs during the rollback, it logs the error.
func rollbackTransaction(tx *sql.Tx) {
	err := tx.Rollback()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "rolling back transaction: %v", err)
	}
}

// commitTransaction commits the given SQL transaction.
// It returns an error if the commit fails.
func commitTransaction(tx *sql.Tx) error {
	err := tx.Commit()
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, dbConnTransErr, err)
		return err
	}
	return nil
}

/*
// insertKeywordWithRetries is responsible for storing the extracted keywords in the database
// It's written to be efficient and avoid deadlocks, but this right now is not required
// because indexPage uses a mutex to ensure that only one goroutine is indexing a page
// at a time. However, when implementing multiple transactions in indexPage, this function
// will be way more useful than it is now.
func insertKeywordWithRetries(tx *sql.Tx, keyword string) (int, error) {
	const maxRetries = 3
	var keywordID int

	if len(keyword) > 256 {
		keyword = keyword[:255]
	}

	for i := 0; i < maxRetries; i++ {
		err := tx.QueryRow(`INSERT INTO Keywords (keyword)
                            VALUES ($1) ON CONFLICT (keyword) DO NOTHING
                            RETURNING keyword_id`, keyword).
			Scan(&keywordID)
		if err != nil {
			if err == sql.ErrNoRows {
				// Keyword already exists, fetch its ID
				err = tx.QueryRow(`
					SELECT keyword_id FROM Keywords WHERE keyword = $1
				`, strings.TrimSpace(keyword)).Scan(&keywordID)
			}
		}

		if err != nil {
			if strings.Contains(err.Error(), "deadlock detected") {
				if i == maxRetries-1 {
					cmn.DebugMsg(cmn.DbgLvlError, "Failed to insert keyword after retries: '%s', %v", keyword, err)
					cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-Indexing] Failed to insert keyword after retries: '%s', %v", keyword, err)
					return 0, err
				}
				time.Sleep(time.Duration(i) * 100 * time.Millisecond) // Exponential backoff
				continue
			}
			return 0, err
		}
		return keywordID, nil
	}
	cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-Indexing] Failed to insert keyword after retries: '%s'", keyword)
	return 0, fmt.Errorf("failed to insert keyword after retries: %s", keyword)
}
*/

func isDBSafeText(v any) bool {
	cmn.DebugMsg(cmn.DbgLvlDebug5, "XHR response_body dynamic type: %T", v)

	switch x := v.(type) {
	case nil:
		return true

	case string:
		return checkTextBytes([]byte(x))

	case []byte:
		return checkTextBytes(x)

	case json.RawMessage:
		return checkTextBytes([]byte(x))

	case *string:
		if x == nil {
			return true
		}
		return checkTextBytes([]byte(*x))

	case *json.RawMessage:
		if x == nil {
			return true
		}
		return checkTextBytes([]byte(*x))

	case map[string]any:
		for _, v := range x {
			if !isDBSafeText(v) {
				return false
			}
		}
		return true

	case []any:
		for _, v := range x {
			if !isDBSafeText(v) {
				return false
			}
		}
		return true

	default:
		// numbers, bools, structs, etc. are DB-safe
		return true
	}
}
func checkTextBytes(b []byte) bool {
	// TEXT / JSONB cannot contain NUL bytes
	if bytes.IndexByte(b, 0x00) != -1 {
		return false
	}

	// JSON text must be valid UTF-8
	if !utf8.Valid(b) {
		return false
	}

	return true
}

// IsValidURL checks if the string is a valid URL.
func IsValidURL(u string) bool {
	// Check the obvious
	u = strings.TrimSpace(u)
	if u == "" {
		return false
	}

	// Prepend a scheme if it's missing
	if !strings.Contains(u, "://") {
		u = "http://" + u
	}

	// Check if the URL has an allowed protocol
	if !IsValidURIProtocol(u) {
		return false
	}

	// Check if u is ONLY a protocol (aka not a full URL)
	if strings.HasSuffix(u, "://") && classifySourceProtocol(u) == SourceProtocolWeb {
		return false
	}

	// Parse the URL and check for errors
	_, err := url.ParseRequestURI(u)
	return err == nil
}

// IsValidURIProtocol checks if the URI has a valid protocol.
func IsValidURIProtocol(u string) bool {
	return classifySourceProtocol(u) == SourceProtocolWeb
}

// extractLinks extracts all the links from the given HTML content.
// It uses the goquery library to parse the HTML and find all the <a> tags.
// Each link is then added to a slice and returned.
func extractLinks(ctx *ProcessContext, htmlContent string, url string) []LinkItem {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(htmlContent))
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "loading HTML content: %v", err)
	}

	// Find all the links in the document
	var links []LinkItem
	if ctx.config.Crawler.BrowsingMode == optBrowsingHuman ||
		ctx.config.Crawler.BrowsingMode == optBrowsingRecu ||
		ctx.config.Crawler.BrowsingMode == optBrowsingRCRecu {
		documentBase := documentBaseURL(url, doc)
		doc.Find("a").Each(func(_ int, item *goquery.Selection) {
			linkTag := item
			link, _ := linkTag.Attr("href")
			link = strings.TrimSpace(link)
			linkItem := LinkItem{
				PageURL:   url,  // URL of the page where the link was found (CurrentURL)
				Link:      link, // Raw href, preserved for lookup and provenance
				ElementID: item.AttrOr("id", ""),
			}
			if resolved, err := resolveLinkDestination(documentBase, link); err == nil {
				linkItem.ResolvedLink = resolved
			}
			if link != "" && IsValidURL(link) {
				links = append(links, linkItem)
			}
		})
	} else {
		// Generate the link using fuzzing rules (crawling rules)
		links = generateLinks(ctx, url)
	}
	return links
}

// generateLinks generates links based on the crawling rules
// TODO: This function needs improvements
func generateLinks(ctx *ProcessContext, url string) []LinkItem {
	var links []LinkItem
	state := newLifecycleRuntimeState(20)
	for _, rule := range ctx.re.GetAllEnabledCrawlingRules(ctx.GetContextID(), runtimeScope(ctx)) {
		lnkSet, err := FuzzURLWithLifecycle(ctx, &ctx.wd, state, url, rule, int(ctx.Status.CurrentDepth.Load()))
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "generating links: %v", err)
			continue
		}
		for _, lnk := range lnkSet {
			links = append(links, LinkItem{PageURL: url, Link: lnk})
		}
	}
	return links
}

// normalizeURL normalizes a URL by trimming trailing slashes and converting it to lowercase.
/* flags:
   1: Convert to lowercase
*/
//nolint:unused // retained as the established comparison helper; authoritative link extraction no longer calls it.
func normalizeURL(url string, flags uint) string {
	// Trim spaces
	url = strings.TrimSpace(url)
	// Trim trailing slash
	url = strings.TrimRight(url, "/")
	// Convert to lowercase
	if flags&1 == 1 {
		url = strings.ToLower(url)
	}
	return url
}

// isExternalLink checks if the link is external (aka outside the Source domain)
// isExternalLink checks if linkURL is external to sourceURL based on domainLevel.
// domainLevel:
// 0: Fully restricted          (only the base URL is allowed, discard everything else)
// 1: l1 domain restricted      (must contain base URL, for instance example.com/test/*)
// 2: l2 domain restricted      (must contain SLD, for instance example.com, so if base URL is example.com/test1/, example.com/test2/* is allowed)
// 3: l3 domain restricted      (must contain TLD only, for instance .com, so if base URL is example.com/test1/, example.com/test2/*, google.com/ is allowed)
// 4: No restrictions           (global crawl, aka crawl everything you find)
// Returns true if the link is external, false otherwise.
// Use domainLevel 0 if you want to restrict crawling to the base URL only.
// Use domainLevel 1 if you want to restrict crawling to the base URL and its subdirectories.
// Use domainLevel 2 if you want to restrict crawling to the base URL and its subdomains.
// Use domainLevel 3 if you want to restrict crawling to the base URL and its TLD.
// Use domainLevel 4 if you want to crawl everything.
func isExternalLink(sourceURL, linkURL string, domainLevel uint) bool {
	// No restrictions
	if domainLevel == 4 {
		return false
	}

	linkURL = strings.TrimSpace(linkURL)
	if strings.HasPrefix(linkURL, "/") {
		return false // Relative URL, not external
	}

	sourceParsed, err := url.Parse(sourceURL)
	if err != nil {
		return false // Parsing error
	}

	linkParsed, err := url.Parse(linkURL)
	if err != nil {
		return false // Parsing error
	}

	srcDomainParts := strings.Split(sourceParsed.Hostname(), ".")
	linkDomainParts := strings.Split(linkParsed.Hostname(), ".")

	// Fully restricted, compare the entire URLs
	if domainLevel == 0 {
		return sourceParsed.String() != linkParsed.String()
	}

	// Check if the link URL has the source URL as prefix (if domainLevel is 1).
	// The authority must match first: a raw string prefix alone would admit
	// host lookalikes (`example.test.other.test`) and userinfo spellings
	// (`example.test@other.test`) whose parsed host is a different authority.
	// The prefix check is retained after the authority check so the historical
	// path/scheme/port behaviour of level 1 is otherwise unchanged.
	if domainLevel == 1 {
		cmn.DebugMsg(cmn.DbgLvlDebug3, "Restriction level 1, Source Domain: %s, Link Domain: %s", sourceURL, linkParsed.String())
		if !sameHostname(sourceParsed, linkParsed) {
			return true
		}
		return !strings.HasPrefix(linkParsed.String(), sourceURL)
	}

	// Get domain parts based on domainLevel
	// This simplify handling domainLevel 2 and 3
	srcDomain, linkDomain := getDomainParts(srcDomainParts, domainLevel), getDomainParts(linkDomainParts, domainLevel)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "Source Domain: %s, Link Domain: %s", srcDomain, linkDomain)

	// Compare the relevant parts of the domain
	return srcDomain != linkDomain
}

// sameHostname compares two parsed URLs by DNS hostname. The comparison is
// case-insensitive and treats a single trailing DNS dot as the same absolute
// name. Scheme, port, userinfo and path are deliberately not compared here:
// level 1 continues to apply its historical raw-prefix check after the
// authority boundary, so existing same-host path/port behaviour is preserved.
func sameHostname(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	left := strings.TrimSuffix(strings.ToLower(a.Hostname()), ".")
	right := strings.TrimSuffix(strings.ToLower(b.Hostname()), ".")
	return left != "" && left == right
}

// getDomainParts extracts domain parts based on the domainLevel.
func getDomainParts(parts []string, level uint) string {
	partCount := len(parts)
	switch {
	case level == 1 && partCount >= 3: // l3 domain restricted
		return strings.Join(parts[partCount-3:], ".")
	case level == 2 && partCount >= 2: // l2 domain restricted
		return strings.Join(parts[partCount-2:], ".")
	case level == 3 && partCount >= 1: // l1 domain restricted
		return parts[partCount-1]
	default:
		return strings.Join(parts, ".")
	}
}

// isRobotsPolicyRefusal reports whether a worker error is a deliberate local
// robots-policy refusal rather than a transport, session or indexing failure.
func isRobotsPolicyRefusal(err error) bool {
	return errors.Is(err, errRobotsDisallowed) || errors.Is(err, errRobotsDestinationUnresolved)
}

// isClickNoPageNavigation reports a click that did not produce a new document.
// It is a skipped target, not a successful page and not a transport failure.
func isClickNoPageNavigation(err error) bool {
	return errors.Is(err, errClickNoNavigation) ||
		errors.Is(err, errClickSameDocument) ||
		errors.Is(err, errClickNewWindow)
}

// workerStopError reports whether this crawl attempt (and only this attempt)
// has entered a state where its page workers must stop. It checks the
// attempt's own cancellation/quarantine state first and falls back to the
// attempt-owned status terminal state so a critical failure cannot be
// mistaken for successful completion with jobs still unread.
func (ctx *ProcessContext) workerStopError() error {
	if ctx == nil {
		return nil
	}
	if err := ctx.GetVDIAbortError(); err != nil {
		return fmt.Errorf("%w: %w", errCrawlAborted, err)
	}
	if ctx.Status != nil && ctx.Status.PipelineRunning.Load() > 1 {
		if lastErr := strings.TrimSpace(ctx.Status.GetLastError()); lastErr != "" {
			return fmt.Errorf("%w: %s", errCrawlAborted, lastErr)
		}
		return errCrawlAborted
	}
	return nil
}

// processJobForWorker is the per-job entry point used by worker. It is a
// package variable so worker lifecycle tests can exercise job continuation
// and attempt cancellation deterministically without a live browser session.
var processJobForWorker = processJob

// worker is the worker function that is responsible for crawling a page
func worker(processCtx *ProcessContext, id int, jobs chan LinkItem) error {
	var skippedURLs []LinkItem
	var err error

	wid := processCtx.GetContextID() + "_" + strconv.Itoa(id)

	// Loop over the jobs channel and process each job
	for url := range jobs {
		if stopErr := processCtx.workerStopError(); stopErr != nil {
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Stopping worker because the attempt is no longer runnable: %v\n", wid, stopErr)
			return stopErr
		}
		// Check if the URL should be skipped
		if (processCtx.config.Crawler.MaxLinks > 0) && (processCtx.Status.TotalPages.Load() >= int32(processCtx.config.Crawler.MaxLinks)) { // nolint:gosec // Values are generated and handled by the code
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Stopping due reached max_links limit: %d\n", wid, processCtx.Status.TotalPages.Load())
			return nil // We return here because we reached the max_links limit!
		}

		// Resolve the actual crawl destination. Raw hrefs remain in url.Link for
		// element lookup, provenance and log messages; admission and navigation
		// use the absolute resolved destination.
		urlLink := crawlDestination(processCtx, url)

		// Check if the URL should be skipped
		policyApprovedExternal := classifySourceProtocol(url.PageURL) == SourceProtocolEmail
		skip := skipURLWithExternalApproval(processCtx, wid, urlLink, policyApprovedExternal)
		if skip {
			processCtx.Status.TotalSkipped.Add(1)
			skippedURLs = append(skippedURLs, url)
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: URL '%s' being skipped due skipping rules\n", wid, url.Link)
			continue
		}
		claimed, duplicate := processCtx.claimVisitedLink(urlLink)
		if duplicate {
			// URL already visited or currently being processed by another worker
			processCtx.Status.TotalDuplicates.Add(1)
			cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: URL '%s' already visited\n", wid, url.Link)
			continue
		}
		if !claimed {
			processCtx.Status.TotalDuplicates.Add(1)
			continue
		}

		// Check if the URL should be skipped
		if (processCtx.config.Crawler.MaxLinks > 0) && (processCtx.Status.TotalPages.Load() >= int32(processCtx.config.Crawler.MaxLinks)) { // nolint:gosec // Values are generated and handled by the code
			processCtx.rollbackVisitedClaim(urlLink)
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Stopping due reached max_links limit: %d\n", wid, processCtx.Status.TotalPages.Load())
			return nil // We return here because we reached the max_links limit!
		}

		// Check if we have already crawled this URL from another instance
		if processCtx.config.Crawler.PreventDuplicateURLs {
			alreadyCrawled, _ := cdb.IsURLKnown(urlLink, processCtx.db)
			if alreadyCrawled {
				processCtx.rollbackVisitedClaim(urlLink)
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: URL '%s' already crawled by another worker\n", wid, url.Link)
				continue
			}
		}

		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Preparing to start job %s\n", wid, url.Link)

		// Process the job
		if strings.ToLower(strings.TrimSpace(processCtx.config.Crawler.BrowsingMode)) == optBrowsingRecu {
			err = processJobForWorker(processCtx, wid, urlLink, skippedURLs)
		} else if strings.ToLower(strings.TrimSpace(processCtx.config.Crawler.BrowsingMode)) == optBrowsingRCRecu {
			// Right Click Recursive Mode
			err = rightClick(processCtx, wid, url)
		} else if strings.ToLower(strings.TrimSpace(processCtx.config.Crawler.BrowsingMode)) == optBrowsingHuman {
			// Human Mode
			// Find the <a> element that contains the URL and click it
			err = clickLink(processCtx, wid, url)
		} else {
			// Fuzzing Mode
			// Fuzzy works like recursive, however instead of extracting links from the page, it generates links based on the crawling rules
			err = processJob(processCtx, wid, urlLink, skippedURLs)
		}
		policyRefused := isRobotsPolicyRefusal(err)
		scopeRefused := errors.Is(err, errFinalURLOutOfScope)
		switch {
		case err == nil:
			processCtx.markVisitedLink(urlLink)
			processCtx.Status.TotalPages.Add(1)
			cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-Worker] %s: Returned to the main worker routine for '%s'\n", wid, url.Link)
		case isClickNoPageNavigation(err):
			processCtx.rollbackVisitedClaim(urlLink)
			processCtx.Status.TotalSkipped.Add(1)
			skippedURLs = append(skippedURLs, url)
			cmn.DebugMsg(cmn.DbgLvlDebug2,
				"[DEBUG-Worker] %s: URL '%s' did not produce a new page: %v\n",
				wid, url.Link, err)
			continue
		case scopeRefused:
			processCtx.rollbackVisitedClaim(urlLink)
			// The source opted into final-URL scope enforcement and the
			// browser landed outside it. This is a deliberate policy refusal,
			// not a successful page and not a transport failure. The link
			// remains in the collected discovery data.
			processCtx.Status.TotalSkipped.Add(1)
			skippedURLs = append(skippedURLs, url)
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: URL '%s' refused by final URL scope policy: %v\n",
				wid, url.Link, err)
			continue
		case policyRefused:
			processCtx.rollbackVisitedClaim(urlLink)
			// A deliberate policy refusal is a skipped target, not a
			// successful page and not a generic navigation failure. The link
			// remains in the collected discovery data. A final-document
			// rejection may follow a browser-managed request; the log wording
			// records that it was rejected after the request rather than
			// claiming that no request occurred.
			processCtx.Status.TotalSkipped.Add(1)
			skippedURLs = append(skippedURLs, url)
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-Worker] %s: URL '%s' refused by robots policy after admission: %v\n",
				wid, url.Link, err)
			// Keep the refused link in skippedURLs for the next successful
			// page instead of clearing it with a processed page's data.
			continue
		default:
			processCtx.markVisitedLink(urlLink)
			processCtx.Status.TotalErrors.Add(1)
			// A fenced crawl must report a page-indexing failure to the
			// terminal reporter. Legacy crawls keep the historical behaviour of
			// logging non-critical worker errors and continuing.
			if fencedIndexingFailure(processCtx.sourceCrawl, err) {
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Returning indexing failure for '%s': %v\n", wid, url.Link, err)
				return err
			}
			if strings.Contains(err.Error(), errCriticalError) {
				cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Returned to the main worker routine for '%s' with a critical error: %v\n", wid, url.Link, err)
				return err
			}
			cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-Worker] %s: Returned to the main worker routine for '%s' with an error: %v\n", wid, url.Link, err)
		}

		// Clear the skipped URLs
		skippedURLs = nil

		if (processCtx.config.Crawler.MaxLinks > 0) && (processCtx.Status.TotalPages.Load() >= int32(processCtx.config.Crawler.MaxLinks)) { // nolint:gosec // Values are generated and handled by the code
			cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Stopping due reached max_links limit: %d\n", wid, processCtx.Status.TotalPages.Load())
			break // We break here because we reached the max_links limit!
		}
	}

	return nil
}

func skipURL(processCtx *ProcessContext, id string, url string) bool {
	return skipURLWithExternalApproval(processCtx, id, url, false)
}

func skipURLWithExternalApproval(processCtx *ProcessContext, id string, url string, allowExternal bool) bool {
	// Check if the URL is empty
	url = strings.TrimSpace(url)
	if url == "" {
		return true
	}

	// Check if the URL is absolute or relative
	if strings.HasPrefix(url, "/") {
		url, _ = combineURLs(processCtx.source.URL, url)
	}

	// Check if the URL is valid (aka if it's within the allowed restricted boundaries)
	if !allowExternal && (processCtx.source.Restricted != 4) && isExternalLink(processCtx.source.URL, url, processCtx.source.Restricted) {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: Skipping URL '%s' due 'external' policy.\n", id, url)
		return true
	}

	// Check if the URL matches any of the Unwanted URLs:
	if unwantedURLMatched(processCtx.compiledUURLs, url) {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: Skipping URL '%s' due unwanted URL pattern.\n", id, url)
		return true
	}

	// Check if the URL is the same as the Source URL (in which case skip it)
	if url == processCtx.source.URL {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: Skipping URL '%s' as it is the same as the source URL\n", id, url)
		return true
	}

	// Check if the URL matches user defined patterns (negative or positive).
	// The first matching pattern decides; no match is a skip.
	if userURLPatternsSkip(processCtx.userURLPatterns, url) {
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Worker] %s: Skipping URL '%s' due to user-defined pattern policy\n", id, url)
		return true
	}

	// Robots Exclusion Protocol admission is deliberately the last local
	// check. An Allow rule in robots.txt can never override an existing
	// restriction, unwanted pattern or user include/exclude policy. The
	// evaluation is local and read-only.
	if allowed, reason := processCtx.robotsDecision(url); !allowed {
		cmn.DebugMsg(cmn.DbgLvlDebug2,
			"[DEBUG-Worker] %s: Skipping URL '%s' due to robots.txt policy (%s)\n", id, url, reason)
		return true
	}

	// If none of the conditions matched, do not skip
	return false
}

// Function to determine if a pattern is negative (e.g., begins with a "!" or other logic you define)
func isNegativePattern(pattern string) bool {
	// For example, assume negative patterns start with "!".
	return strings.HasPrefix(pattern, "!")
}

func processJob(processCtx *ProcessContext, id, url string, skippedURLs []LinkItem) error {
	// Get start time
	processJobStartTime := time.Now()

	// Process the job using VDI
	pageCache, currentURL, err := processJobVDI(processCtx, id, url, skippedURLs, processJobStartTime)
	if err != nil || pageCache == nil {
		// Get elapsed time
		elapsed := time.Since(processJobStartTime)
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Finished processing job '%s' with error: %v in %v\n", id, url, err, elapsed)
		return err
	}

	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Indexing page '%s' with %d links found.\n", id, currentURL, len(pageCache.Links))
	pageCache.Config = &processCtx.config
	startTime := time.Now()
	_, err = indexPage(processCtx, currentURL, pageCache)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, errWorkerLog, id, url, err)
	}
	elapsed := time.Since(startTime)
	processCtx.markVisitedLink(url)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Indexed page '%s' in %v\n", id, currentURL, elapsed)

	// Add the new links to the process context
	if len(pageCache.Links) > 0 {
		func() {
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Adding %d new links to the process context.\n", id, len(pageCache.Links))
			startTime := time.Now()
			processCtx.linksMutex.Lock()
			defer processCtx.linksMutex.Unlock()
			processCtx.newLinks = append(processCtx.newLinks, pageCache.Links...)
			elapsed := time.Since(startTime)
			cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-Worker] %s: Successfully added new links to the process context in %v\n", id, elapsed)
		}()
	}
	resetPageInfo(pageCache) // Reset the PageInfo object

	if fenceErr := processCtx.checkCrawlFence(); fenceErr != nil {
		err = fenceErr
	}

	elapsedFullTime := time.Since(processJobStartTime)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Finished processing job '%s' with error: %v in %v\n", id, url, err, elapsedFullTime)
	} else {
		cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Worker] %s: Finished processing job '%s' in %v, returning to worker routine.\n", id, url, elapsedFullTime)
	}
	return err
}

// combineURLs is a utility function to combine a base URL with a relative URL
func combineURLs(baseURL, relativeURL string) (string, error) {
	parsedURL, err := url.Parse(baseURL)
	if err != nil {
		return "", err // Handle parsing error
	}

	// Reconstruct the base URL with the scheme and hostname
	reconstructedBaseURL := parsedURL.Scheme + "://" + parsedURL.Host

	// Combine with relative URL
	if strings.HasPrefix(relativeURL, "/") {
		return reconstructedBaseURL + relativeURL, nil
	}
	return relativeURL, nil
}

// StartCrawler is responsible for initializing the crawler
func StartCrawler(cf cfg.Config) {
	config = cf
}

/*
func getLocalNetworks() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return []string{}
	}
	var networks []string
	for _, addr := range addrs {
		if ipnet, ok := addr.(*net.IPNet); ok && !ipnet.IP.IsLoopback() {
			if ipnet.IP.To4() != nil {
				networks = append(networks, ipnet.IP.String())
			}
		}
	}
	// Transform the networks to CIDR format
	for i, network := range networks {
		_, ipnet, _ := net.ParseCIDR(network + "/24")
		networks[i] = ipnet.String()
	}

	return networks
}
*/
