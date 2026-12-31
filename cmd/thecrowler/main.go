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

// Package main (TheCROWler) is the application.
// It's responsible for starting the crawler and kickstart the configuration
// reading and the database connection.
// Actual crawling is performed by the pkg/crawler package.
// The database connection is handled by the pkg/database package.
// The configuration is handled by the pkg/config package.
// Page info extraction is handled by the pkg/scrapper package.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/push"

	"golang.org/x/time/rate"

	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	crowler "github.com/pzaino/thecrowler/v2/pkg/crawler"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	infoseed "github.com/pzaino/thecrowler/v2/pkg/infoseed"
	mail "github.com/pzaino/thecrowler/v2/pkg/mail"
	rules "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	vdi "github.com/pzaino/thecrowler/v2/pkg/vdi"

	_ "github.com/lib/pq"
)

// PipelineStatusReport is a struct that holds the status report of a crawling pipeline.
type PipelineStatusReport struct {
	PipelineID      uint64           `json:"pipeline_id"`
	Source          string           `json:"source"`
	SourceID        uint64           `json:"source_id"`
	VDIID           string           `json:"vdi_id"`
	ContextID       string           `json:"context_id"`
	PipelineStatus  string           `json:"pipeline_status"`
	PipelineStage   string           `json:"pipeline_stage"`
	VDIState        string           `json:"vdi_state"`
	CrawlingStatus  string           `json:"crawling_status"`
	NetInfoStatus   string           `json:"netinfo_status"`
	HTTPInfoStatus  string           `json:"httpinfo_status"`
	RunningTime     string           `json:"running_time"`
	TotalPages      int64            `json:"total_pages"`
	TotalErrors     int64            `json:"total_errors"`
	TotalLinks      int64            `json:"total_links"`
	TotalSkipped    int64            `json:"total_skipped"`
	TotalDuplicates int64            `json:"total_duplicates"`
	TotalLinksToGo  int64            `json:"total_links_to_go"`
	TotalScrapes    int64            `json:"total_scrapes"`
	TotalActions    int64            `json:"total_actions"`
	LastRetry       int64            `json:"last_retry"`
	LastWait        float64          `json:"last_wait"`
	LastDelay       float64          `json:"last_delay"`
	CollectionState string           `json:"collection_state"`
	EmailSummary    *mail.RunSummary `json:"email_summary,omitempty"`
}

var (
	limiter     *rate.Limiter // Rate limiter
	configFile  *string       // Configuration file path
	config      cfg.Config    // Configuration "object"
	configMutex sync.RWMutex  // Mutex to protect the configuration
	sysReadyMtx sync.RWMutex  // Mutex to protect the SysReady variable
	sysReady    int           // System readiness status variable 0 = not ready, 1 = starting up, 2 = ready
	// GRulesEngine Global rules engine
	GRulesEngine rules.RuleEngine // GRulesEngine Global rules engine
	// Global DB handler
	dbHandler cdb.Handler
	// Global Pipeline Status registry (read only for reporting!).
	sysPipelineStatusMu sync.RWMutex
	sysPipelineStatus   *pipelineStatusRegistry
	// Global VDI pool pointer for read-only status/metrics snapshots.
	sysVDIPool atomic.Pointer[vdi.Pool]
)

func setSysPipelineStatus(registry *pipelineStatusRegistry) {
	sysPipelineStatusMu.Lock()
	sysPipelineStatus = registry
	sysPipelineStatusMu.Unlock()
}

func getSysPipelineStatus() *pipelineStatusRegistry {
	sysPipelineStatusMu.RLock()
	registry := sysPipelineStatus
	sysPipelineStatusMu.RUnlock()
	return registry
}

// WorkBlock is a struct that holds all the necessary information to instantiate a new
// crawling job on the pipeline. It's used to pass the information to the goroutines
// that will perform the actual crawling.
// claimedSource is one source plus the optional fenced attempt that owns it.
// Handoff is nil on the legacy path.
type claimedSource struct {
	Source  cdb.Source
	Handoff crowler.SourceCrawlCoordinator
}

type WorkBlock struct {
	db cdb.Handler
	//sel            *chan vdi.SeleniumInstance
	sel            *vdi.Pool
	sources        *[]claimedSource
	RulesEngine    *rules.RuleEngine
	PipelineStatus *pipelineStatusRegistry
	Config         *cfg.Config

	// ctx bounds acquisition/shutdown work for this batch. Nil uses Background.
	ctx context.Context
	// vdiBlocked is set once the eligible pool cannot make progress (all
	// quarantined/disabled/unconfigured). Pipeline workers stop consuming
	// additional claimed sources instead of hot-looping or leaking them.
	vdiBlocked       atomic.Bool
	vdiBlockedReason atomic.Value
}

func (wb *WorkBlock) context() context.Context {
	if wb != nil && wb.ctx != nil {
		return wb.ctx
	}
	return context.Background()
}

func (wb *WorkBlock) markVDIBlocked(err error) {
	if wb == nil || err == nil {
		return
	}
	if wb.vdiBlocked.CompareAndSwap(false, true) {
		wb.vdiBlockedReason.Store(err.Error())
		cmn.DebugMsg(cmn.DbgLvlError,
			"[DEBUG-VDI-Pool] no runnable eligible VDI remains; pausing source claims: %v", err)
	}
}

func (wb *WorkBlock) vdiBlockedError() string {
	if wb == nil || !wb.vdiBlocked.Load() {
		return ""
	}
	if value := wb.vdiBlockedReason.Load(); value != nil {
		if reason, ok := value.(string); ok {
			return reason
		}
	}
	return "eligible VDI pool unavailable"
}

// vdiAcquisitionTimeout bounds how long one claimed source may wait for an
// eligible VDI lease. It is deliberately finite and can be shortened by a
// shorter processing_timeout or remaining claim lease.
var vdiAcquisitionTimeout = 5 * time.Minute

func effectiveVDIAcquisitionTimeout(c *cfg.Config, source claimedSource) time.Duration {
	timeout := vdiAcquisitionTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	if c != nil {
		if processing := parseSourceCrawlConfigDuration(c.Crawler.ProcessingTimeout, 0); processing > 0 && processing < timeout {
			timeout = processing
		}
	}
	if source.Handoff != nil {
		if expiry := source.Handoff.LeaseExpiresAt(); !expiry.IsZero() {
			remaining := time.Until(expiry)
			if remaining <= 0 {
				return 0
			}
			if remaining < timeout {
				timeout = remaining
			}
		}
	}
	return timeout
}

func reportClaimedSourceOutcome(db *cdb.Handler, source claimedSource, outcome cdb.SourceCrawlTerminalOutcome, err error, timeout time.Duration) {
	if source.Handoff != nil {
		crowler.ReportFencedCrawlOutcome(db, source.Handoff, outcome, timeout)
		return
	}
	if err == nil {
		err = fmt.Errorf("source crawl terminated: %s", outcome)
	}
	crowler.UpdateSourceState(*db, source.Source.URL, err)
}

func pipelineAttemptFailedStatus(status *crowler.Status, err error, quarantined bool) {
	if status == nil {
		return
	}
	status.PipelineRunning.Store(3)
	if quarantined {
		status.PipelineStage.Store(crowler.PipelineStageQuarantined)
		status.Quarantined.Store(true)
		status.Finalized.Store(false)
	} else {
		status.PipelineStage.Store(crowler.PipelineStageFailed)
		status.Finalized.Store(true)
		status.SetEndTime(time.Now())
	}
	if err != nil {
		status.SetLastError(err.Error())
		status.TotalErrors.Add(1)
	}
}

func vdiUnavailableError(avail vdi.PoolAvailability, allowedNames string) error {
	switch {
	case avail.Eligible == 0 && avail.EndpointUnavailable > 0:
		return fmt.Errorf("%w: %d configured slot(s) for %q lack a usable host/port",
			vdi.ErrVDIEndpointUnavailable, avail.EndpointUnavailable, allowedNames)
	case avail.Eligible == 0:
		return fmt.Errorf("%w for allowed names %q", vdi.ErrNoEligibleVDI, allowedNames)
	case avail.Available == 0 && avail.Leased == 0 && avail.Recovering == 0 && avail.Quarantined > 0:
		return fmt.Errorf("%w: eligible=%d quarantined=%d disabled=%d",
			vdi.ErrAllVDIsQuarantined, avail.Eligible, avail.Quarantined, avail.Disabled)
	case avail.Available == 0 && avail.Leased == 0 && avail.Recovering == 0:
		return fmt.Errorf("%w: eligible=%d disabled=%d", vdi.ErrNoEligibleVDI, avail.Eligible, avail.Disabled)
	default:
		return nil
	}
}

// HealthCheck is a struct that holds the health status of the application.
type HealthCheck struct {
	Status string `json:"status"`
}

// ReadyCheck is a struct that holds the system readiness status.
type ReadyCheck struct {
	Status string `json:"ready"`
}

func setSysReady(newStatus int) {
	if newStatus < 0 || newStatus > 2 {
		return
	}
	sysReadyMtx.Lock()
	defer sysReadyMtx.Unlock()
	sysReady = newStatus
}

func getSysReady() int {
	sysReadyMtx.RLock()
	defer sysReadyMtx.RUnlock()
	return sysReady
}

// NewVDIPool is a function that creates a new VDI pool with the given configurations.
func NewVDIPool(p *vdi.Pool, configs []cfg.Selenium) error {
	p.Init(len(configs))
	if p == nil {
		return fmt.Errorf("creating VDI pool")
	}

	// Initialize the pool with the Selenium instances
	for i, seleniumConfig := range configs {
		selService, err := vdi.NewVDIService(seleniumConfig)
		if err != nil {
			return fmt.Errorf("creating VDI Instances: %s", err)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug2, "VDI instance %s:%d:%d created", seleniumConfig.Host, seleniumConfig.Port, i)
		selInstance := vdi.SeleniumInstance{
			Service: selService,
			Config:  seleniumConfig,
		}
		err = p.Add(selInstance)
		if err != nil {
			return fmt.Errorf("adding VDI instance to pool: %s", err)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug2, "VDI instance added to the pool")
	}
	return nil
}

// This function is responsible for performing database maintenance
// to keep it lean and fast. Note: it's specific for PostgreSQL.
func performDBMaintenance(db cdb.Handler) error {
	if db.DBMS() == cdb.DBSQLiteStr {
		return nil
	}

	// Define the maintenance commands
	var maintenanceCommands []string

	if db.DBMS() == cdb.DBPostgresStr {
		maintenanceCommands = []string{
			"VACUUM Keywords",
			"VACUUM MetaTags",
			"VACUUM WebObjects",
			"VACUUM SearchIndex",
			"VACUUM KeywordIndex",
			"VACUUM MetaTagsIndex",
			"VACUUM WebObjectsIndex",
			"REINDEX TABLE WebObjects",
			"REINDEX TABLE SearchIndex",
			"REINDEX TABLE KeywordIndex",
			"REINDEX TABLE WebObjectsIndex",
			"REINDEX TABLE MetaTagsIndex",
			"REINDEX TABLE NetInfoIndex",
			"REINDEX TABLE HTTPInfoIndex",
			"REINDEX TABLE SourceInformationSeedIndex",
			"REINDEX TABLE SourceOwnerIndex",
			"REINDEX TABLE SourceSearchIndex",
		}
	}

	for _, cmd := range maintenanceCommands {
		_, err := db.Exec(cmd)
		if err != nil {
			return fmt.Errorf("error executing maintenance command (%s): %w", cmd, err)
		}
	}

	return nil
}

// This function simply query the database for URLs that need to be crawled
const (
	sourceCrawlClaimLease               = 30 * time.Minute
	sourceCrawlDefaultErrorInterval     = 15 * time.Minute
	sourceCrawlDefaultProcessingTimeout = 24 * time.Hour
)

func newSourceCrawlClaimRequestID() (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw), nil
}

func parseSourceCrawlConfigDuration(value string, fallback time.Duration) time.Duration {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return fallback
	}
	if strings.HasSuffix(value, " day") || strings.HasSuffix(value, " days") {
		trimmed := strings.TrimSuffix(strings.TrimSuffix(value, " days"), " day")
		if n, err := strconv.ParseFloat(strings.TrimSpace(trimmed), 64); err == nil {
			return time.Duration(n * 24 * float64(time.Hour))
		}
		return fallback
	}
	replacements := []struct{ old, new string }{
		{" milliseconds", "ms"}, {" millisecond", "ms"}, {" msecs", "ms"}, {" msec", "ms"},
		{" seconds", "s"}, {" second", "s"}, {" secs", "s"}, {" sec", "s"},
		{" minutes", "m"}, {" minute", "m"}, {" mins", "m"}, {" min", "m"},
		{" hours", "h"}, {" hour", "h"}, {" hrs", "h"}, {" hr", "h"},
	}
	for _, item := range replacements {
		if strings.HasSuffix(value, item.old) {
			value = strings.TrimSuffix(value, item.old) + item.new
			break
		}
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

// retrieveAvailableSources claims work for this engine. Fenced mode uses the
// attempt claim API and carries one handoff per source; legacy mode keeps the
// existing update_sources path unchanged.
func retrieveAvailableSources(db cdb.Handler, maxSources int) ([]claimedSource, error) {
	if maxSources <= 0 {
		maxSources = config.Crawler.MaxSources
	}
	// The optional attempt capability is distinct from a corrupt or
	// unreadable fenced policy. Only a genuinely uninstalled optional schema
	// keeps the documented legacy path; a present but unreadable or corrupt
	// claim store fails closed so a fenced deployment cannot silently start
	// unfenced work.
	mode, modeErr := cdb.SourceCrawlClaimModePolicy(context.Background(), &db)
	if modeErr != nil {
		if errors.Is(modeErr, cdb.ErrSourceCrawlAttemptSchemaUnavailable) ||
			errors.Is(modeErr, cdb.ErrSourceCrawlAttemptUnsupported) {
			return retrieveLegacySources(db, maxSources)
		}
		return nil, fmt.Errorf("reading source crawl claim mode: %w", modeErr)
	}
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "legacy":
		return retrieveLegacySources(db, maxSources)
	case "fenced":
		sources, err := retrieveFencedSources(db, maxSources)
		if err == nil {
			return sources, nil
		}
		// The operator may have switched to legacy between the mode read and
		// the claim. Fall through only for that explicit race.
		if !errors.Is(err, cdb.ErrSourceCrawlClaimLegacyMode) {
			return nil, err
		}
		return retrieveLegacySources(db, maxSources)
	default:
		return nil, fmt.Errorf("invalid source crawl claim mode %q", mode)
	}
}

func retrieveFencedSources(db cdb.Handler, maxSources int) ([]claimedSource, error) {
	requestID, err := newSourceCrawlClaimRequestID()
	if err != nil {
		return nil, fmt.Errorf("generating fenced claim request: %w", err)
	}
	request := cdb.SourceCrawlClaimRequest{
		ClaimRequestID:    requestID,
		Limit:             maxSources,
		Priority:          config.Crawler.SourcePriority,
		EngineID:          cmn.GetEngineID(),
		Lease:             sourceCrawlClaimLease,
		LastOKUpdate:      parseSourceCrawlConfigDuration(config.Crawler.CrawlingIfOk, 0),
		LastErrorInterval: parseSourceCrawlConfigDuration(config.Crawler.CrawlingIfError, sourceCrawlDefaultErrorInterval),
		RegularCrawling:   parseSourceCrawlConfigDuration(config.Crawler.CrawlingInterval, 0),
		ProcessingTimeout: parseSourceCrawlConfigDuration(config.Crawler.ProcessingTimeout, sourceCrawlDefaultProcessingTimeout),
	}
	claims, err := cdb.ClaimSourceCrawlAttempts(context.Background(), &db, request)
	if err != nil {
		return nil, err
	}
	sources := make([]claimedSource, 0, len(claims))
	for _, claim := range claims {
		handoff, err := cdb.NewSourceCrawlHandoff(claim)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "creating fenced handoff for source %d: %v", claim.SourceID, err)
			continue
		}
		src, err := cdb.GetSourceByIDContext(context.Background(), &db, claim.SourceID)
		if err != nil || src == nil {
			cmn.DebugMsg(cmn.DbgLvlError, "loading fenced source %d: %v", claim.SourceID, err)
			crowler.ReportFencedCrawlFailure(&db, handoff, 10*time.Second)
			continue
		}
		if src.Disabled {
			crowler.ReportFencedCrawlOutcome(&db, handoff,
				cdb.SourceCrawlOutcomeCancelled, 10*time.Second)
			continue
		}
		if src.Config == nil {
			src.Config = new(json.RawMessage)
			*src.Config = cdb.DefaultSourceCfgJSON
		}
		sources = append(sources, claimedSource{Source: *src, Handoff: handoff})
	}
	return sources, nil
}

func retrieveLegacySources(db cdb.Handler, maxSources int) (sourcesToCrawl []claimedSource, err error) {
	// Check DB connection:
	if err := db.CheckConnection(config); err != nil {
		return nil, fmt.Errorf("error pinging the database: %w", err)
	}

	// Start a transaction bounded by database.transaction_timeout so a stalled
	// claim query cannot hold source-row locks indefinitely.
	txCtx, cancelTx := cdb.TransactionContext(context.Background(), &config)
	defer cancelTx()
	tx, err := db.BeginTx(txCtx, nil)
	if err != nil {
		return nil, cdb.NormalizeTransactionError(txCtx, err)
	}
	txStarted := time.Now()
	defer func() {
		// Best-effort rollback (no-op after a successful commit); also covers
		// panics between BEGIN and COMMIT.
		_ = tx.Rollback()
		err = cdb.NormalizeTransactionError(txCtx, err)
		cdb.LogTransactionOutcome("retrieveAvailableSources", txStarted, err)
	}()
	// Update the SQL query to fetch all necessary fields
	query := `
	SELECT
		l.source_id,
		l.source_uid,
		l.url,
		l.restricted,
		l.flags,
		l.config,
		l.sub_priority
	FROM
		update_sources($1,$2,$3,$4,$5,$6,$7) AS l
	ORDER BY l.sub_priority DESC, l.source_id ASC;`

	// Execute the query within the transaction
	if maxSources <= 0 {
		maxSources = config.Crawler.MaxSources
	}
	rows, err := tx.Query(query, maxSources, config.Crawler.SourcePriority, cmn.GetEngineID(), config.Crawler.CrawlingIfOk, config.Crawler.CrawlingIfError, config.Crawler.CrawlingInterval, config.Crawler.ProcessingTimeout)
	if err != nil {
		err2 := tx.Rollback()
		if err2 != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "rolling back transaction: %v", err2)
		}
		return nil, err
	}

	// Iterate over the results and store them in a slice
	for rows.Next() {
		var src cdb.Source
		if err := rows.Scan(&src.ID, &src.UID, &src.URL, &src.Restricted, &src.Flags, &src.Config, &src.SubPriority); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "scanning rows: %v", err)
			err2 := rows.Close()
			if err2 != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "closing rows iterator: %v", err2)
			}
			err2 = tx.Rollback()
			if err2 != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "rolling back transaction: %v", err2)
			}
			return nil, err
		}

		// Check if Config is nil and assign a default configuration if so
		if src.Config == nil {
			src.Config = new(json.RawMessage)
			*src.Config = cdb.DefaultSourceCfgJSON
		}

		// Append the source to the slice
		sourcesToCrawl = append(sourcesToCrawl, claimedSource{Source: src})
		src = cdb.Source{} // Reset the source
	}
	err = rows.Close() // Close the rows iterator
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "closing rows iterator: %v", err)
	}

	// Commit the transaction if everything is successful
	if err = tx.Commit(); err != nil {
		return nil, err
	}

	return sourcesToCrawl, nil
}

/*sel *chan vdi.SeleniumInstance */
// This function is responsible for checking the database for URLs that need to be crawled
// and kickstart the crawling process for each of them
func checkSources(db *cdb.Handler, sel *vdi.Pool, RulesEngine *rules.RuleEngine) {
	cmn.DebugMsg(cmn.DbgLvlInfo, "Checking sources...")
	if sel != nil {
		sysVDIPool.Store(sel)
	}
	// Initialize the concurrency-safe pipeline status registry.
	statusRegistry := newPipelineStatusRegistry(defaultPipelineStatusRetention)
	// Assign the global pipeline status registry pointer.
	setSysPipelineStatus(statusRegistry)
	now := time.Now()
	// Set the maintenance time
	maintenanceTime := now.Add(time.Duration(config.Crawler.Maintenance) * time.Minute)
	// Set the resource release time
	resourceReleaseTime := now.Add(time.Duration(5) * time.Minute)
	// Flag used to avoid repeating 0 sources found constantly
	gotSources := true // set to true by default for first source check (so it will log the first time)

	// Start the main loop
	defer configMutex.RUnlock()
	for {
		configMutex.RLock()

		if !config.Crawler.Schedule.IsActive(time.Now()) {
			// We are not active right now, so we can handle signals for reloading the configuration
			configMutex.RUnlock()
			time.Sleep(time.Duration(config.Crawler.QueryTimer) * time.Second)
			continue
		}

		// Do not claim new sources when every eligible VDI is offline.
		if sel != nil {
			avail := sel.Availability(config.Crawler.VDIName)
			if blockedErr := vdiUnavailableError(avail, config.Crawler.VDIName); blockedErr != nil &&
				avail.Available == 0 && avail.Leased == 0 && avail.Recovering == 0 {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-VDI-Pool] no runnable eligible VDI; deferring source claims: %v", blockedErr)
				configMutex.RUnlock()
				time.Sleep(time.Duration(config.Crawler.QueryTimer) * time.Second)
				continue
			}
		}

		// Retrieve the sources to crawl
		sourcesToCrawl, err := retrieveAvailableSources(*db, 0)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "retrieving sources: %v", err)
			// We are about to go to sleep, so we can handle signals for reloading the configuration
			configMutex.RUnlock()
			time.Sleep(time.Duration(config.Crawler.QueryTimer) * time.Second)
			continue
		}

		// Check if there are sources to crawl
		if len(sourcesToCrawl) == 0 {
			if gotSources {
				cmn.DebugMsg(cmn.DbgLvlDebug2, "No sources to crawl, sleeping...")
				gotSources = false
			}

			// Perform database maintenance if it's time
			now := time.Now()
			if now.After(maintenanceTime) {
				performDatabaseMaintenance(*db)
				maintenanceTime = now.Add(time.Duration(config.Crawler.Maintenance) * time.Minute)
				cmn.DebugMsg(cmn.DbgLvlDebug2, "Database maintenance every: %d", config.Crawler.Maintenance)
			}
			// We are about to go to sleep, so we can handle signals for reloading the configuration
			configMutex.RUnlock()
			if now.After(resourceReleaseTime) {
				// Release unneeded resources:
				runtime.GC()         // Run the garbage collector
				debug.FreeOSMemory() // Force release of unused memory to the OS
				resourceReleaseTime = now.Add(time.Duration(5) * time.Minute)
			}
			time.Sleep(time.Duration(config.Crawler.QueryTimer) * time.Second)
			continue
		}
		cmn.DebugMsg(cmn.DbgLvlDebug2, "Sources to crawl: %d", len(sourcesToCrawl))
		gotSources = true

		// Crawl each source
		workBlock := WorkBlock{
			db:             *db,
			sel:            sel,
			sources:        &sourcesToCrawl,
			RulesEngine:    RulesEngine,
			PipelineStatus: statusRegistry,
			Config:         &config,
			ctx:            context.Background(),
		}
		// Create a new WorkBlock for the crawling job
		batchUID := cmn.GenerateUID()
		event := cdb.Event{
			Action:    "new",
			Type:      "started_batch_crawling",
			SourceID:  0,
			Severity:  config.Crawler.SourcePriority,
			ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
			Details: map[string]interface{}{
				"uid":                batchUID,
				"node":               cmn.GetMicroServiceName(),
				"time":               time.Now(),
				"initial_batch_size": len(sourcesToCrawl),
			},
		}
		createEvent(*db, event, 0)
		totSrc := crawlSources(&workBlock) // Start the crawling of this batch of sources
		event = cdb.Event{
			Action:    "new",
			Type:      "completed_batch_crawling",
			SourceID:  0,
			Severity:  config.Crawler.SourcePriority,
			ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
			Details: map[string]interface{}{
				"uid":              batchUID,
				"node":             cmn.GetMicroServiceName(),
				"time":             time.Now(),
				"final_batch_size": totSrc,
			},
		}
		createEvent(*db, event, 0)
		cmn.DebugMsg(cmn.DbgLvlInfo, "Crawled '%d' sources in this batch", totSrc)

		// We have completed all jobs, so we can handle signals for reloading the configuration
		configMutex.RUnlock()

		sourcesToCrawl = []claimedSource{} // Reset the sources
	}
}

func performDatabaseMaintenance(db cdb.Handler) {
	cmn.DebugMsg(cmn.DbgLvlInfo, "Performing database maintenance...")
	if err := performDBMaintenance(db); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "performing database maintenance: %v", err)
	} else {
		cmn.DebugMsg(cmn.DbgLvlInfo, "Database maintenance completed successfully.")
	}
}

func createEvent(db cdb.Handler, event cdb.Event, flags int) {
	event.Action = strings.ToLower(strings.TrimSpace(event.Action))

	if (event.Action == "") && (flags&1 == 0) {
		cmn.DebugMsg(cmn.DbgLvlError, "Action field is empty, ignoring event")
		return
	}

	if event.Action == "new" { // nolint:goconst // it's ok here to have a duplicate "new"

		_, err := cdb.CreateEventWithRetries(&db, event)
		if err == nil {
			return // success!
		}

		// Final failure
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to create event on the DB after retries: %v", err)
	}
}

func getEngineID() int {
	engineName := cmn.GetMicroServiceName()
	engineMultiplier := 1
	// The engine ID is usually preceded by either a - or a _
	// So check if it contains either of them, if yes try to use them to extract the last part, otherwise use the last two chars
	if strings.Contains(engineName, "-") {
		parts := strings.Split(engineName, "-")
		lastPart := parts[len(parts)-1]
		if id, err := strconv.Atoi(lastPart); err == nil {
			engineMultiplier = id
		}
	} else if strings.Contains(engineName, "_") {
		parts := strings.Split(engineName, "_")
		lastPart := parts[len(parts)-1]
		if id, err := strconv.Atoi(lastPart); err == nil {
			engineMultiplier = id
		}
	} else if len(engineName) > 2 {
		lastPart := engineName[len(engineName)-2:]
		if id, err := strconv.Atoi(lastPart); err == nil {
			engineMultiplier = id
		}
	}
	return engineMultiplier
}

const nullSourceDeleteBatchSize = 1000

func deleteNullSources(db *cdb.Handler, sourceIDs <-chan uint64) {
	batch := make([]uint64, 0, nullSourceDeleteBatchSize)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	flush := func() {
		if len(batch) == 0 {
			return
		}
		if err := cdb.DeleteSources(db, batch); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "[DEBUG-Pipeline] Failed to delete %d null sources: %v", len(batch), err)
		}
		batch = batch[:0]
	}

	for {
		select {
		case sourceID, ok := <-sourceIDs:
			if !ok {
				flush()
				return
			}
			if sourceID == 0 {
				cmn.DebugMsg(cmn.DbgLvlWarn, "[DEBUG-Pipeline] Skipping deletion for null source with empty source ID")
				continue
			}
			batch = append(batch, sourceID)
			if len(batch) >= nullSourceDeleteBatchSize {
				flush()
			}
		case <-ticker.C:
			flush()
		}
	}
}

func crawlSources(wb *WorkBlock) uint64 {

	var (
		batchWg          sync.WaitGroup
		refillLock       cmn.SafeMutex // Mutex to protect the refill operation
		closeChanOnce    sync.Once
		TotalSources     atomic.Uint64 // Total Crawled Sources Counter
		BatchCompleted   atomic.Bool   // Entire Batch Completed (included Refills)
		LastActivity     atomic.Value  // Last Activity Timestamp
		PipelinesRunning atomic.Bool   // Pipelines are currently running
		RampUpRunning    atomic.Bool   // Ramp Up is currently running
		BusyInstances    atomic.Int32  // Number of busy pipelines
	)
	statusRegistry := wb.PipelineStatus
	if statusRegistry == nil {
		statusRegistry = newPipelineStatusRegistry(defaultPipelineStatusRetention)
		wb.PipelineStatus = statusRegistry
	}
	TotalSources.Store(0)
	BatchCompleted.Store(false)
	LastActivity.Store(time.Now())
	PipelinesRunning.Store(true)
	RampUpRunning.Store(true)
	BusyInstances.Store(0)

	nullSourceDeleteChanSize := wb.Config.Crawler.MaxSources * 2
	if nullSourceDeleteChanSize < nullSourceDeleteBatchSize {
		nullSourceDeleteChanSize = nullSourceDeleteBatchSize
	}
	nullSourceDeleteChan := make(chan uint64, nullSourceDeleteChanSize)
	var nullSourceDeleteWg sync.WaitGroup
	nullSourceDeleteWg.Add(1)
	go func() {
		defer nullSourceDeleteWg.Done()
		deleteNullSources(&wb.db, nullSourceDeleteChan)
	}()

	// Create the sources' queue (channel)
	sourceChan := make(chan claimedSource, wb.Config.Crawler.MaxSources*2)

	maxPipelines := len(config.Selenium) //nolint:gosec
	if wb.sel != nil {
		eligible := wb.sel.Availability(wb.Config.Crawler.VDIName).Eligible
		if eligible < maxPipelines {
			maxPipelines = eligible
		}
	}
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Pipeline] Max pipelines: %d (eligible VDIs: %d)", maxPipelines, maxPipelines)
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Pipeline] Max sources: %d", wb.Config.Crawler.MaxSources*2)

	// "Reports" goroutine, used to produce periodic read-only reports on the
	// pipelines status while this batch is active. It owns no status
	// execution state and terminates with the batch.
	reportStop := make(chan struct{})
	reportDone := make(chan struct{})
	var stopReportOnce sync.Once
	stopReporting := func() {
		stopReportOnce.Do(func() { close(reportStop) })
		<-reportDone
	}
	defer stopReporting()
	go func() {
		defer close(reportDone)
		interval := time.Duration(wb.Config.Crawler.ReportInterval) * time.Minute
		if interval <= 0 {
			interval = time.Minute
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		logStatus(statusRegistry)
		for {
			select {
			case <-reportStop:
				return
			case <-ticker.C:
				logStatus(statusRegistry)
			}
		}
	}()

	batchStop := make(chan struct{})
	watchdogDone := make(chan struct{})
	var stopBatchOnce sync.Once
	stopBatch := func() {
		stopBatchOnce.Do(func() { close(batchStop) })
		<-watchdogDone
	}
	defer stopBatch()

	// Scheduler-side batch activity: once ramp-up is over and no attempt owns
	// a status or sits in the source queue, the refill inactivity timer may
	// close the batch. Reporting never mutates this flow-control state.
	markIdleIfNoWork := func() {
		if !RampUpRunning.Load() && statusRegistry.ActiveCount() == 0 && len(sourceChan) == 0 {
			PipelinesRunning.Store(false)
		}
	}

	// "Refill" go routine: (used to avoid pipeline starvation during crawling)
	go func() {
		inactivityTimeout := 60 * time.Second
		timer := time.NewTimer(inactivityTimeout)
		// Determine the target queue capacity for refilling decisions
		targetCap := cap(sourceChan)
		if targetCap == 0 {
			// Unbuffered or unknown: fall back to VDIs count so we don’t block forever
			targetCap = len(wb.Config.Selenium)
		}
		// Optional: low/high water marks to smooth bursts
		lowWater := targetCap / 2 // start refilling when queue drops below this
		highWater := targetCap    // never exceed channel cap

		// helper to reset timer
		resetTimer := func() {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(inactivityTimeout)
		}

		defer func() {
			// make sure timer is stopped/drained to avoid leaks
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}

			defer func() {
				recover() //nolint:errcheck // avoid panic if somehow closed elsewhere
			}()

			closeChanOnce.Do(func() {
				close(sourceChan)
				BatchCompleted.Store(true)
				cmn.DebugMsg(cmn.DbgLvlInfo, "No new sources received in the last %v — closing pipeline.", inactivityTimeout)
				refillLock.Unlock() // this is a special lock which is self-aware, so we can safely try to unlock it here to ensure that if is locked we'll unlock and if it isn't we won't panic
			})
		}()

		// ensure LastActivity sane
		if v := LastActivity.Load(); v == nil {
			LastActivity.Store(time.Now())
		}

		for {
			select {
			case <-timer.C:
				// Timeout expired → no new sources, close pipeline
				if PipelinesRunning.Load() || RampUpRunning.Load() {
					last := LastActivity.Load().(time.Time)
					if time.Since(last) < (1 * time.Minute) {
						// Yes, so reset the timer anyway
						resetTimer()
						continue
					}
					PipelinesRunning.Store(false)
					RampUpRunning.Store(false)
					BatchCompleted.Store(true)
					time.Sleep(15 * time.Second) // Give some time to the pipelines to complete
				} else {
					cmn.DebugMsg(cmn.DbgLvlInfo, "No new sources received in the last %v — closing pipeline.", inactivityTimeout)
					return
				}
			default:
				refillLock.Lock()

				// First let's check if we are still in an active schedule:
				configMutex.RLock()
				if !wb.Config.Crawler.Schedule.IsActive(time.Now()) {
					// Not active, so we can close the channel and exit
					configMutex.RUnlock()
					BatchCompleted.Store(true)
					closeChanOnce.Do(func() {
						close(sourceChan)
						cmn.DebugMsg(cmn.DbgLvlInfo, "Crawling schedule is no longer active — closing pipeline.")
					})
					refillLock.Unlock()
					return
				}
				configMutex.RUnlock()

				// We are in active schedule, so check if we need to refill the source channel
				avail := wb.sel.Availability(wb.Config.Crawler.VDIName)
				if avail.Available > 0 && len(sourceChan) < lowWater {
					// We need to refill the source channel
					need := highWater - len(sourceChan)

					newSources := []claimedSource{}
					var err error
					if !BatchCompleted.Load() {
						newSources, err = monitorBatchAndRefill(wb, need)
					}
					if err != nil {
						cmn.DebugMsg(cmn.DbgLvlWarn, "monitorBatchAndRefill error: %v", err)
					} else if len(newSources) > 0 {
						LastActivity.Store(time.Now()) // Reset activity
						cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Refill] Refilling batch with %d new sources", len(newSources))
						if !BatchCompleted.Load() {
							for _, src := range newSources {
								sourceChan <- src
							}
							// Reset the timer because we received new sources
							resetTimer()
						}
					} else {
						// no data returned, but are we still collecting from sources?
						last := LastActivity.Load().(time.Time)
						if time.Since(last) < (1 * time.Minute) {
							// Yes, so reset the timer anyway
							resetTimer()
						}
					}
				} else if avail.Available == 0 || len(sourceChan) >= highWater {
					if blockedErr := vdiUnavailableError(avail, wb.Config.Crawler.VDIName); blockedErr != nil &&
						avail.Available == 0 && avail.Leased == 0 && avail.Recovering == 0 {
						wb.markVDIBlocked(blockedErr)
						BatchCompleted.Store(true)
						closeChanOnce.Do(func() { close(sourceChan) })
						refillLock.Unlock()
						return
					}
					// Reset the timer, we are busy
					resetTimer()
				}
				refillLock.Unlock()
				time.Sleep(2 * time.Second) // Avoid tight loop
			}
		}
	}()

	// "Inactivity Watchdog" (used to clean up pipelines that may be gone stale):
	go func() {
		defer close(watchdogDone)
		ticker := time.NewTicker(30 * time.Second) // check every 30 seconds
		defer ticker.Stop()

		for {
			select {
			case <-batchStop:
				return
			case <-ticker.C:
				last := LastActivity.Load().(time.Time)
				if (time.Since(last) > (5 * time.Minute)) && !PipelinesRunning.Load() && !RampUpRunning.Load() {
					cmn.DebugMsg(cmn.DbgLvlInfo, "No crawling activity for 5 minutes, closing sourceChan.")
					closeChanOnce.Do(func() {
						BatchCompleted.Store(true) // Set the batch as completed
						close(sourceChan)
						cmn.DebugMsg(cmn.DbgLvlInfo, "Closed sourceChan")
					})
					return
				} // else, reset the timer
				ticker.Reset(30 * time.Second) // Reset the ticker to avoid tight loop
			}
		}
	}()

	// Function to refresh the last activity timestamp (from external functions)
	RefreshLastActivity := func() {
		LastActivity.Store(time.Now())
	}

	// Get engine name and if it has an ID at the end use it as a multiplier
	engineMultiplier := getEngineID()

	ramp := config.Crawler.InitialRampUp
	if ramp < 0 {
		// Calculate the ramp-up factor based on the number of sources and the number of Selenium instances
		if len(config.Selenium) > 0 {
			ramp = config.Crawler.MaxSources / len(config.Selenium)
		} else {
			ramp = 1 // fallback: minimal ramping
		}
	}
	cmn.DebugMsg(cmn.DbgLvlDebug, "[DEBUG-Pipeline] Ramp-up factor: %d (engine multiplier: %d)", ramp, engineMultiplier)

	// First batch load into the queue: (initial load)
	LastActivity.Store(time.Now()) // Reset activity
	for _, source := range *wb.sources {
		sourceChan <- source
	}
	LastActivity.Store(time.Now()) // Reset activity

	for vdiID := 0; vdiID < maxPipelines; vdiID++ {
		RefreshLastActivity() // Reset activity
		if ramp > 0 {
			PipelinesRunning.Store(true)
			if vdiID > 0 {
				// Sleep for a ramp-up time based on the VDI ID and the ramp factor
				_, _ = waitSomeTime(float64(ramp), RefreshLastActivity)
			}
		}

		batchWg.Add(1)

		go func(vdiSlot int) {
			defer batchWg.Done()

			var (
				starves int // Counter for starvation
			)
			RefreshLastActivity() // Reset activity

			for {
				if wb.vdiBlocked.Load() {
					cmn.DebugMsg(cmn.DbgLvlWarn,
						"[DEBUG-Pipeline] VDI slot %d stopping claims: %s", vdiSlot+1, wb.vdiBlockedError())
					return
				}
				if wb.sel != nil {
					avail := wb.sel.Availability(wb.Config.Crawler.VDIName)
					if blockedErr := vdiUnavailableError(avail, wb.Config.Crawler.VDIName); blockedErr != nil &&
						avail.Available == 0 && avail.Leased == 0 && avail.Recovering == 0 {
						wb.markVDIBlocked(blockedErr)
						return
					}
				}
				// This function logs vdiSlot in human readable format (starting from 1 instead
				// of 0), this is because normally VDI instances are numbered starting from 1,
				// so it will be more intuitive to log them starting from 1 as well.
				var source claimedSource
				if !BatchCompleted.Load() {
					var ok bool
					// Fetch next available source in the queue:
					select {
					case source, ok = <-sourceChan:
						if !ok {
							// Channel is closed, let's check if we need to quit or not:
							cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Pipeline] Batch completed, exiting goroutine for VDI slot %d", vdiSlot+1)
							return
						}
					default:
						// No source available right now
						starves++
						if starves > 5 {
							cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Pipeline] No sources available for 5 iterations for VDI slot %d", vdiSlot+1)
							starves = 0 // Reset starvation counter
							// sleep 2 seconds and continue
							time.Sleep(2 * time.Second)
						} else {
							// short sleep to avoid tight loop
							time.Sleep(200 * time.Millisecond)
						}
						continue
					}
				} else {
					// Batch is completed, exit the goroutine
					cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Pipeline] Batch completed, exiting goroutine for VDI slot %d", vdiSlot+1)
					return
				}
				starves = 0           // Reset starvation counter
				RefreshLastActivity() // Reset activity

				// check if the source starts with the `null:` prefix, if yes, skip the crawling
				// and queue the placeholder source for deletion from the database.
				if isNullSource(source) {
					cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Pipeline] Source URL starts with 'null:', skipping crawling and deleting source ID %d on VDI slot %d", source.Source.ID, vdiSlot+1)
					handleNullSourceDeletion(&wb.db, source, nullSourceDeleteChan)
					markIdleIfNoWork()
					continue
				}

				TotalSources.Add(1)  // Increment the total sources counter
				BusyInstances.Add(1) // Increment busy instances counter

				// Allocate and reserve an independently owned status object
				// for this attempt before any VDI acquisition begins.
				attempt := statusRegistry.Acquire(source.Source)
				if attempt == nil || attempt.Status() == nil {
					cmn.DebugMsg(cmn.DbgLvlError,
						"[DEBUG-Pipeline] Could not allocate pipeline status for source %s (ID: %d) on VDI slot %d",
						source.Source.URL, source.Source.ID, vdiSlot+1)
					reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed,
						errors.New("pipeline status registry unavailable"), 10*time.Second)
					BusyInstances.Add(-1)
					if BusyInstances.Load() < 0 {
						BusyInstances.Store(0)
					}
					continue
				}
				status := attempt.Status()
				PipelinesRunning.Store(true)
				cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Pipeline] Received source: %s (ID: %d) for VDI slot %d on Pipeline: %d", source.Source.URL, source.Source.ID, vdiSlot+1, attempt.PipelineID()+1)

				// Start crawling the website.
				// startCrawling will spawn a crawling thread and return, so we need to wait for
				// that thread to complete:
				var crawlWG sync.WaitGroup
				startCrawling(wb, &crawlWG, source, status, RefreshLastActivity)
				crawlWG.Wait()

				// The terminal result has been received and the crawl
				// finalizer/lease disposition/source updates have completed:
				// release the exclusive status ownership. The retained status
				// object stays intact for reporting and any quarantined worker.
				if !statusRegistry.Release(attempt) {
					cmn.DebugMsg(cmn.DbgLvlWarn,
						"[DEBUG-Pipeline] Stale status ownership release ignored for source %d on Pipeline: %d",
						source.Source.ID, attempt.PipelineID()+1)
				}
				if config.Prometheus.Enabled {
					retireAttemptMetrics(statusRegistry, status.Snapshot())
				}
				markIdleIfNoWork()
				RefreshLastActivity() // Reset activity
				BusyInstances.Add(-1) // Decrement busy instances counter
				if BusyInstances.Load() < 0 {
					BusyInstances.Store(0)
				}
			}
		}(vdiID)

		// Log the VDI instance started
		cmn.DebugMsg(cmn.DbgLvlDebug2, "[DEBUG-Pipeline] Started VDI slot %d", vdiID+1)
	}

	RampUpRunning.Store(false) // Ramp-up phase is over
	markIdleIfNoWork()
	batchWg.Wait()
	// Sources still queued at batch shutdown were claimed but never crawled.
	// Release their fenced attempts without blocking the batch teardown;
	// anything not observed within the bounded drain window remains protected
	// by the attempt lease.
	go drainFencedSources(&wb.db, sourceChan)
	close(nullSourceDeleteChan)
	nullSourceDeleteWg.Wait()

	cmn.DebugMsg(cmn.DbgLvlInfo, "All sources in this batch have been crawled.")

	// Terminal status reports are retained by the ownership-aware registry
	// (bounded by its retention limit); batch teardown never mutates another
	// attempt's runtime status or quarantine visibility.

	return TotalSources.Load() // Return the total number of sources crawled
}

// isNullSource reports whether the claimed source is the special "null:"
// deletion marker.
func isNullSource(source claimedSource) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(source.Source.URL)), "null:")
}

// handleNullSourceDeletion keeps the legacy deletion behavior for unbound
// sources. A fenced attempt cannot prove that its deletion is still
// authorized: the lease may have expired or the source may have been
// superseded or transferred while queued. The deletion is quarantined and a
// terminal failure is recorded instead of deleting under a stale fence.
func handleNullSourceDeletion(db *cdb.Handler, source claimedSource,
	deleteChan chan<- uint64) {
	if source.Handoff != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn,
			"[DEBUG-Pipeline] Quarantining null: source deletion for fenced source ID %d",
			source.Source.ID)
		crowler.ReportFencedCrawlFailure(db, source.Handoff, 10*time.Second)
		return
	}
	deleteChan <- source.Source.ID
}

func drainFencedSources(db *cdb.Handler, sourceChan <-chan claimedSource) {
	timer := time.NewTimer(20 * time.Second)
	defer timer.Stop()
	for {
		select {
		case queued, ok := <-sourceChan:
			if !ok {
				return
			}
			if queued.Handoff != nil {
				crowler.ReportFencedCrawlOutcome(db, queued.Handoff,
					cdb.SourceCrawlOutcomeCancelled, 10*time.Second)
			}
		case <-timer.C:
			return
		}
	}
}

func waitSomeTime(delay float64, SessionRefresh func()) (time.Duration, error) {
	if delay < 1 {
		delay = 1
	}

	divider := math.Log10(delay+1) * 10 // Adjust multiplier as needed

	waitDuration := time.Duration(delay) * time.Second
	pollInterval := time.Duration(delay/divider) * time.Second // Check every pollInterval seconds to keep alive

	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-RampUp] Waiting for %v seconds...", delay)
	startTime := time.Now()
	for time.Since(startTime) < waitDuration {
		// Perform a controlled sleep so we can refresh the session timeout if needed
		time.Sleep(pollInterval)
		// refresh session timeout
		if SessionRefresh != nil {
			SessionRefresh()
		}
	}
	// Get the total delay
	totalDelay := time.Since(startTime)
	cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-RampUp] Waited for %v seconds", totalDelay.Seconds())

	return totalDelay, nil
}

func monitorBatchAndRefill(wb *WorkBlock, need int) ([]claimedSource, error) {
	available := wb.sel.AvailableFor(wb.Config.Crawler.VDIName)
	if available <= 0 {
		return nil, nil
	}
	if need <= 0 {
		need = available
	}
	newSources, err := retrieveAvailableSources(wb.db, need)
	if err != nil {
		return nil, err
	}
	return newSources, nil
}

// crawlWebsiteForStart is the crawler entry point used by startCrawling. It is
// a package variable so lifecycle tests can exercise scheduler/status
// failure paths deterministically without a live VDI/browser.
var crawlWebsiteForStart = crowler.CrawlWebsite

func startCrawling(wb *WorkBlock, wg *sync.WaitGroup, source claimedSource, status *crowler.Status, refresh func()) {
	if wg != nil {
		wg.Add(1)
	}

	if status != nil {
		status.PipelineStage.Store(crowler.PipelineStageWaitingForVDI)
	}

	emailDependencies, err := newEmailPipelineDependencies(wb.Config.Email, wb.db)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "configuring email crawling runtime: %v", err)
	}

	go func() {
		var (
			lease          *vdi.Lease
			browserStarted bool
		)
		defer func() {
			if recovered := recover(); recovered != nil {
				panicErr := fmt.Errorf("startCrawling panic recovered: %v", recovered)
				cmn.DebugMsg(cmn.DbgLvlError, "%v for source %d", panicErr, source.Source.ID)
				if lease != nil {
					if browserStarted {
						_ = lease.Quarantine("panic while crawl attempt owned the VDI lease")
					} else {
						_ = lease.Release()
					}
				}
				reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed, panicErr, 10*time.Second)
				pipelineAttemptFailedStatus(status, panicErr, browserStarted)
			}
			if wg != nil {
				wg.Done()
			}
		}()

		// Authoritatively revalidate the fenced claim before any potentially
		// blocking VDI acquisition.
		if source.Handoff != nil {
			if claimErr := crowler.ValidateFencedClaimStartup(&wb.db, source.Handoff,
				10*time.Second); claimErr != nil {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-startCrawling] fenced claim is not current before VDI acquisition for source %d: %v",
					source.Source.ID, claimErr)
				reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed, claimErr, 10*time.Second)
				pipelineAttemptFailedStatus(status, claimErr, false)
				return
			}
		}

		acqTimeout := effectiveVDIAcquisitionTimeout(wb.Config, source)
		if acqTimeout <= 0 {
			acqErr := fmt.Errorf("source %d claim lease expired before VDI acquisition", source.Source.ID)
			reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed, acqErr, 10*time.Second)
			pipelineAttemptFailedStatus(status, acqErr, false)
			return
		}
		if wb.sel == nil {
			acqErr := errors.New("VDI pool is nil")
			reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed, acqErr, 10*time.Second)
			pipelineAttemptFailedStatus(status, acqErr, false)
			return
		}

		acqCtx, cancelAcq := context.WithTimeout(wb.context(), acqTimeout)
		lease, vdiInstance, acquireErr := wb.sel.AcquireContext(acqCtx, wb.Config.Crawler.VDIName)
		cancelAcq()
		if acquireErr != nil {
			outcome := cdb.SourceCrawlOutcomeFailed
			if errors.Is(acquireErr, context.Canceled) {
				outcome = cdb.SourceCrawlOutcomeCancelled
			}
			if errors.Is(acquireErr, vdi.ErrAllVDIsQuarantined) ||
				errors.Is(acquireErr, vdi.ErrNoEligibleVDI) ||
				errors.Is(acquireErr, vdi.ErrVDIEndpointUnavailable) {
				wb.markVDIBlocked(acquireErr)
			}
			avail := wb.sel.Availability(wb.Config.Crawler.VDIName)
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-startCrawling] VDI acquisition failed for source %d (%s) after %s: %v (eligible=%d available=%d leased=%d quarantined=%d recovering=%d disabled=%d)",
				source.Source.ID, wb.Config.Crawler.VDIName, acqTimeout, acquireErr,
				avail.Eligible, avail.Available, avail.Leased, avail.Quarantined, avail.Recovering, avail.Disabled)
			reportClaimedSourceOutcome(&wb.db, source, outcome, acquireErr, 10*time.Second)
			pipelineAttemptFailedStatus(status, acquireErr, false)
			return
		}

		attemptID := ""
		if source.Handoff != nil {
			attemptID = source.Handoff.AttemptID()
		}
		lease.SetContextMetadata("", source.Source.ID, attemptID)

		// Revalidate immediately after the wait and before any browser work:
		// the claim may have expired or been superseded while waiting.
		if source.Handoff != nil {
			if claimErr := crowler.ValidateFencedClaimStartup(&wb.db, source.Handoff,
				10*time.Second); claimErr != nil {
				cmn.DebugMsg(cmn.DbgLvlWarn,
					"[DEBUG-startCrawling] fenced claim lost while waiting for VDI for source %d: %v",
					source.Source.ID, claimErr)
				if releaseErr := lease.Release(); releaseErr != nil {
					cmn.DebugMsg(cmn.DbgLvlError,
						"[DEBUG-startCrawling] could not release unused lease %s after claim loss: %v",
						lease.LeaseID(), releaseErr)
					_ = lease.Quarantine("claim lost after acquisition; unused lease release failed")
				}
				reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed, claimErr, 10*time.Second)
				pipelineAttemptFailedStatus(status, claimErr, false)
				return
			}
		}

		if status != nil {
			status.SetVDIID(vdiInstance.Config.Name)
			status.PipelineStage.Store(crowler.PipelineStageBrowserStarting)
		}
		cmn.DebugMsg(cmn.DbgLvlDebug2,
			"[DEBUG-startCrawling] acquired VDI instance '%s' slot=%d lease=%s for source %d (stage=browser_starting)",
			vdiInstance.Config.Name, lease.Index, lease.LeaseID(), source.Source.ID)

		completionCh := make(chan crowler.CrawlCompletion, 1)
		releaseVDI := make(chan vdi.SeleniumInstance, 1)
		pipelineIndex := uint64(0)
		if status != nil {
			pipelineIndex = status.Snapshot().PipelineID
		}
		args := crowler.Pars{
			Context:           wb.context(),
			SourceCrawl:       source.Handoff,
			DB:                wb.db,
			Src:               source.Source,
			Sel:               wb.sel,
			SelIdx:            lease.Index,
			RE:                wb.RulesEngine,
			Index:             pipelineIndex,
			Status:            status,
			Refresh:           refresh,
			EmailDependencies: emailDependencies,
			VDILease:          lease,
			Completion:        completionCh,
		}
		browserStarted = true
		crawlErr := crawlWebsiteForStart(&args, vdiInstance, releaseVDI)

		var completion crowler.CrawlCompletion
		select {
		case completion = <-completionCh:
		default:
			// Defensive fallback: every CrawlWebsite path must signal. If it
			// did not, keep the slot safe and still terminate the source.
			fallbackErr := errors.New("crawl finalizer did not report a terminal disposition")
			if crawlErr != nil {
				fallbackErr = fmt.Errorf("%w (crawl error: %v)", fallbackErr, crawlErr)
			}
			disp := vdi.LeaseDisposition{
				SlotIndex: lease.Index,
				VDIName:   lease.VDIName,
				LeaseID:   lease.LeaseID(),
				Reason:    "missing finalizer disposition",
				Err:       fallbackErr,
			}
			if qErr := lease.Quarantine(disp.Reason); qErr == nil {
				disp.Quarantined = true
			} else {
				disp.Err = qErr
			}
			reportClaimedSourceOutcome(&wb.db, source, cdb.SourceCrawlOutcomeFailed, fallbackErr, 10*time.Second)
			pipelineAttemptFailedStatus(status, fallbackErr, true)
			completion = crowler.CrawlCompletion{Err: crawlErr, VDI: disp, Time: time.Now()}
		}

		if completion.VDI.Reusable() {
			cmn.DebugMsg(cmn.DbgLvlDebug2,
				"[DEBUG-startCrawling] VDI instance '%s' slot=%d lease=%s released for reuse (verified termination)",
				vdiInstance.Config.Name, lease.Index, lease.LeaseID())
		} else if completion.VDI.Quarantined {
			cmn.DebugMsg(cmn.DbgLvlWarn,
				"[DEBUG-startCrawling] VDI instance '%s' slot=%d lease=%s quarantined; source %d lifecycle finalized: %s",
				vdiInstance.Config.Name, lease.Index, lease.LeaseID(), source.Source.ID, completion.VDI.Reason)
		} else if completion.VDI.Err != nil {
			cmn.DebugMsg(cmn.DbgLvlError,
				"[DEBUG-startCrawling] VDI instance '%s' slot=%d lease=%s disposition error: %v",
				vdiInstance.Config.Name, lease.Index, lease.LeaseID(), completion.VDI.Err)
		}
		if status != nil && completion.Err != nil && !status.Quarantined.Load() && !status.Finalized.Load() {
			pipelineAttemptFailedStatus(status, completion.Err, false)
		}
	}()
}

func logStatus(PipelineStatus interface{}) {
	// Log the status of the pipelines. Reporting is strictly observational:
	// it reads synchronized snapshots and never mutates execution state or
	// release ownership.
	const (
		sepRLine = "====================================="
		sepPLine = "-------------------------------------"
	)
	registry, _ := PipelineStatus.(*pipelineStatusRegistry)
	views := reportingStatusViews(PipelineStatus)
	report := "Pipelines status report\n"
	report += sepRLine + "\n"
	runningPipelines := 0

	for _, view := range views {
		status := view.Snapshot
		if status.PipelineRunning == 0 && !view.Active {
			continue
		}
		if view.Active && status.PipelineRunning == 1 {
			runningPipelines++
		}

		var totalRunningTime time.Duration
		if status.EndTime.IsZero() {
			totalRunningTime = time.Since(status.StartTime)
		} else {
			totalRunningTime = status.EndTime.Sub(status.StartTime)
		}
		totalLinksToGo := status.TotalLinks - (status.TotalPages + status.TotalSkipped + status.TotalDuplicates)
		if totalLinksToGo < 0 {
			totalLinksToGo = 0
		}

		// Prepare the report (pipelineID + 1 is to avoid the pipeline 0 which seems to confuse many people)
		report += fmt.Sprintf("               Pipeline: %d of %d\n", status.PipelineID+1, len(views))
		report += fmt.Sprintf("                 Source: %s\n", status.Source)
		report += fmt.Sprintf("              Source ID: %d\n", status.SourceID)
		report += fmt.Sprintf("                 VDI ID: %s\n", status.VDIID)
		report += fmt.Sprintf("         VDI Session ID: %s\n", status.VDISID)
		report += fmt.Sprintf("              ContextID: %s\n", status.ContextID)
		report += fmt.Sprintf("        Pipeline status: %s\n", StatusStr(int(status.PipelineRunning)))
		report += fmt.Sprintf("        Pipeline stage: %s\n", crowler.PipelineStageStr(status.PipelineStage))
		report += fmt.Sprintf("            VDI state: %s\n", statusVDIState(status))
		report += fmt.Sprintf("        Crawling status: %s\n", StatusStr(int(status.CrawlingRunning)))
		report += fmt.Sprintf("         NetInfo status: %s\n", StatusStr(int(status.NetInfoRunning)))
		report += fmt.Sprintf("        HTTPInfo status: %s\n", StatusStr(int(status.HTTPInfoRunning)))
		report += fmt.Sprintf("           Running Time: %s\n", totalRunningTime)
		report += fmt.Sprintf("    Total Crawled Pages: %d\n", status.TotalPages)
		report += fmt.Sprintf("           Total Errors: %d\n", status.TotalErrors)
		report += fmt.Sprintf("  Total Collected Links: %d\n", status.TotalLinks)
		report += fmt.Sprintf("    Total Skipped Links: %d\n", status.TotalSkipped)
		report += fmt.Sprintf(" Total Duplicated Links: %d\n", status.TotalDuplicates)
		report += fmt.Sprintf("Total Links to complete: %d\n", totalLinksToGo)
		report += fmt.Sprintf("          Total Scrapes: %d\n", status.TotalScraped)
		report += fmt.Sprintf("          Total Actions: %d\n", status.TotalActions)
		report += fmt.Sprintf("        Last Page Retry: %d\n", status.LastRetry)
		report += fmt.Sprintf("         Last Page Wait: %f\n", status.LastWait)
		report += fmt.Sprintf("        Last Page Delay: %f\n", status.LastDelay)
		report += fmt.Sprintf("       Collection State: %s\n", pipelineCollectionState(status))
		report += sepPLine + "\n"

		// Push metrics only for attempts still owned by an active scheduler.
		// Terminal reports remain readable in the registry and are never used
		// to delete or reset another attempt's metrics.
		if view.Active {
			updateMetricsForRegistry(registry, view.Status, status)
		}
	}
	if pool := sysVDIPool.Load(); pool != nil {
		updateVDIPoolMetrics(pool)
		stats := pool.Stats()
		avail := pool.Availability(config.Crawler.VDIName)
		report += fmt.Sprintf("VDI pool: total=%d available=%d leased=%d quarantined=%d recovering=%d disabled=%d waiting=%d acquire_timeouts=%d eligible=%d eligible_quarantined=%d\n",
			stats.Total, stats.Available, stats.Leased, stats.Quarantined, stats.Recovering, stats.Disabled,
			stats.Waiting, stats.AcquireTimeouts, avail.Eligible, avail.Quarantined)
	}
	report += sepRLine + "\n"
	engine := cmn.GetMicroServiceName()
	labels := prometheus.Labels{
		"engine": engine,
	}
	totalPipelinesRunning.With(labels).Set(float64(runningPipelines))
	if runningPipelines > 0 {
		cmn.DebugMsg(cmn.DbgLvlInfo, report)
	}
}

var (
	// Prometheus metrics
	totalPages = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_total_pages",
			Help: "Total number of pages crawled.",
		},
		[]string{"pipeline_id", "source"},
	)
	totalLinks = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_total_links",
			Help: "Total number of links collected.",
		},
		[]string{"pipeline_id", "source"},
	)
	totalErrors = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_total_errors",
			Help: "Total number of errors encountered.",
		},
		[]string{"pipeline_id", "source"},
	)
	totalPipelinesRunning = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_total_pipelines_running",
			Help: "Total number of pipelines currently running.",
		},
		[]string{"engine"},
	)

	gaugeTotalPages      = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_pages"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalLinks      = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_links"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalSkipped    = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_skipped"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalDuplicates = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_duplicates"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalErrors     = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_errors"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalScraped    = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_scraped"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalActions    = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_actions"}, []string{"engine", "pipeline_id", "source"})
	gaugeTotalFuzzing    = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_total_fuzzing"}, []string{"engine", "pipeline_id", "source"})
	gaugeCurrentDepth    = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_current_depth"}, []string{"engine", "pipeline_id", "source"})
	gaugeLastRetry       = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_last_retry"}, []string{"engine", "pipeline_id", "source"})
	gaugeLastWait        = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_last_wait"}, []string{"engine", "pipeline_id", "source"})
	gaugeLastDelay       = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_last_delay"}, []string{"engine", "pipeline_id", "source"})
	gaugePipelineRunning = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_pipeline_running"}, []string{"engine", "pipeline_id", "source"})
	gaugeCrawlingRunning = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_crawling_running"}, []string{"engine", "pipeline_id", "source"})
	gaugeNetInfoRunning  = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_netinfo_running"}, []string{"engine", "pipeline_id", "source"})
	gaugeHTTPInfoRunning = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_httpinfo_running"}, []string{"engine", "pipeline_id", "source"})
	gaugeDetectedState   = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_detected_state"}, []string{"engine", "pipeline_id", "source"})
	gaugePipelineStage   = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_pipeline_stage"}, []string{"engine", "pipeline_id", "source"})
	gaugeVDISlots        = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_slots"}, []string{"engine", "state"})
	gaugeVDIWaiting      = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_acquisition_waiting"}, []string{"engine"})
	gaugeVDIAcquired     = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_acquisitions"}, []string{"engine"})
	gaugeVDIReleased     = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_releases"}, []string{"engine"})
	gaugeVDIQuarantined  = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_quarantines"}, []string{"engine"})
	gaugeVDIRecovered    = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_recoveries"}, []string{"engine"})
	gaugeVDITimeouts     = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_acquisition_timeouts"}, []string{"engine"})
	gaugeVDIWaitSeconds  = prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "crowler_vdi_acquisition_wait_seconds"}, []string{"engine"})
)

func updateVDIPoolMetrics(pool *vdi.Pool) {
	if !config.Prometheus.Enabled || pool == nil {
		return
	}
	engine := cmn.GetMicroServiceName()
	stats := pool.Stats()
	states := map[string]int{
		"available":   stats.Available,
		"leased":      stats.Leased,
		"quarantined": stats.Quarantined,
		"recovering":  stats.Recovering,
		"disabled":    stats.Disabled,
	}
	for state, count := range states {
		gaugeVDISlots.With(prometheus.Labels{"engine": engine, "state": state}).Set(float64(count))
	}
	engineLabels := prometheus.Labels{"engine": engine}
	gaugeVDIWaiting.With(engineLabels).Set(float64(stats.Waiting))
	gaugeVDIAcquired.With(engineLabels).Set(float64(stats.Acquired))
	gaugeVDIReleased.With(engineLabels).Set(float64(stats.Released))
	gaugeVDIQuarantined.With(engineLabels).Set(float64(stats.QuarantinedTotal))
	gaugeVDIRecovered.With(engineLabels).Set(float64(stats.Recovered))
	gaugeVDITimeouts.With(engineLabels).Set(float64(stats.AcquireTimeouts))
	gaugeVDIWaitSeconds.With(engineLabels).Set(stats.AcquireWaitTotal.Seconds())
}

func vdiPoolSnapshot() map[string]interface{} {
	snapshot := map[string]interface{}{}
	pool := sysVDIPool.Load()
	if pool == nil {
		return snapshot
	}
	stats := pool.Stats()
	allowed := ""
	configMutex.RLock()
	if config.Crawler.VDIName != "" {
		allowed = config.Crawler.VDIName
	}
	configMutex.RUnlock()
	avail := pool.Availability(allowed)
	slots := make([]map[string]interface{}, 0)
	for _, slot := range pool.SlotStatuses() {
		entry := map[string]interface{}{
			"index": slot.Index,
			"name":  slot.VDIName,
			"state": slot.State.String(),
		}
		if slot.LeaseID != "" {
			entry["lease_id"] = slot.LeaseID
		}
		if slot.Quarantine != nil {
			entry["quarantine"] = map[string]interface{}{
				"reason":                  slot.Quarantine.Reason,
				"since":                   slot.Quarantine.Since.Format(time.RFC3339),
				"recovery_failure_reason": slot.Quarantine.RecoveryFailureReason,
			}
		}
		slots = append(slots, entry)
	}
	snapshot["total"] = stats.Total
	snapshot["available"] = stats.Available
	snapshot["leased"] = stats.Leased
	snapshot["quarantined"] = stats.Quarantined
	snapshot["recovering"] = stats.Recovering
	snapshot["disabled"] = stats.Disabled
	snapshot["waiting"] = stats.Waiting
	snapshot["acquired"] = stats.Acquired
	snapshot["released"] = stats.Released
	snapshot["quarantined_total"] = stats.QuarantinedTotal
	snapshot["recovered"] = stats.Recovered
	snapshot["acquisition_timeouts"] = stats.AcquireTimeouts
	snapshot["allowed_names"] = allowed
	snapshot["eligible"] = avail.Eligible
	snapshot["eligible_available"] = avail.Available
	snapshot["eligible_leased"] = avail.Leased
	snapshot["eligible_quarantined"] = avail.Quarantined
	snapshot["eligible_recovering"] = avail.Recovering
	snapshot["eligible_disabled"] = avail.Disabled
	snapshot["endpoint_unavailable"] = avail.EndpointUnavailable
	snapshot["slots"] = slots
	if blocked := vdiUnavailableError(avail, allowed); blocked != nil &&
		avail.Available == 0 && avail.Leased == 0 && avail.Recovering == 0 {
		snapshot["blocked_reason"] = blocked.Error()
	}
	return snapshot
}

// pipelineMetricsMu serializes metric storage/network operations only. Status
// ownership allocation never waits on it, and registry state locks are never
// held while pushing to or deleting from Pushgateway.
var pipelineMetricsMu sync.Mutex

const (
	pipelineMetricsNetworkTimeout = 5 * time.Second
	pipelineMetricsGroupingLabel  = "engine_id"
)

var pipelineMetricsHTTPClient = &http.Client{Timeout: pipelineMetricsNetworkTimeout}

func deleteMetricsFor(source interface{}) {
	deleteMetricsForRegistry(getSysPipelineStatus(), source)
}

func deleteMetricsForRegistry(registry *pipelineStatusRegistry, source interface{}) {
	status, ok := statusSnapshotFrom(source)
	if !ok {
		return
	}
	retireAttemptMetrics(registry, status)
}

// retireAttemptMetrics removes the local GaugeVec series owned by a released
// attempt and deletes this engine's Pushgateway group only when no active
// attempt remains. It never removes series still used by an active newer
// attempt with identical metric labels.
func retireAttemptMetrics(registry *pipelineStatusRegistry, status crowler.StatusSnapshot) {
	if !config.Prometheus.Enabled {
		return
	}
	pipelineMetricsMu.Lock()
	defer pipelineMetricsMu.Unlock()
	if registry != nil && registry.hasActiveMetricLabels(status.PipelineID, status.Source) {
		return
	}
	deleteLocalStatusMetrics(status)
	if registry != nil && registry.ActiveCount() > 0 {
		return
	}
	deleteEngineMetricsLocked(status)
	totalPipelinesRunning.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Set(0)
}

func deleteLocalStatusMetrics(status crowler.StatusSnapshot) {
	engine := cmn.GetMicroServiceName()
	pid := strconv.FormatUint(status.PipelineID, 10)
	labels := prometheus.Labels{
		"engine":      engine,
		"pipeline_id": pid,
		"source":      status.Source,
	}
	for _, vec := range []*prometheus.GaugeVec{
		gaugeTotalPages,
		gaugeTotalLinks,
		gaugeTotalSkipped,
		gaugeTotalDuplicates,
		gaugeTotalErrors,
		gaugeTotalScraped,
		gaugeTotalActions,
		gaugeTotalFuzzing,
		gaugeCurrentDepth,
		gaugeLastRetry,
		gaugeLastWait,
		gaugeLastDelay,
		gaugePipelineRunning,
		gaugeCrawlingRunning,
		gaugeNetInfoRunning,
		gaugeHTTPInfoRunning,
		gaugeDetectedState,
		gaugePipelineStage,
	} {
		vec.Delete(labels)
	}
	legacyLabels := prometheus.Labels{
		"pipeline_id": pid,
		"source":      status.Source,
	}
	for _, vec := range []*prometheus.GaugeVec{totalPages, totalLinks, totalErrors} {
		vec.Delete(legacyLabels)
	}
}

func pipelineMetricsPusher(url, engine string) *push.Pusher {
	return push.New(url, "crowler_engine").
		Grouping(pipelineMetricsGroupingLabel, engine).
		Client(pipelineMetricsHTTPClient)
}

func deleteEngineMetrics(status crowler.StatusSnapshot) {
	pipelineMetricsMu.Lock()
	defer pipelineMetricsMu.Unlock()
	deleteEngineMetricsLocked(status)
}

func deleteEngineMetricsLocked(status crowler.StatusSnapshot) {
	if !config.Prometheus.Enabled {
		return
	}
	engine := cmn.GetMicroServiceName()
	pid := strconv.FormatUint(status.PipelineID, 10)
	url := "http://" + config.Prometheus.Host + ":" + strconv.Itoa(config.Prometheus.Port)

	if err := pipelineMetricsPusher(url, engine).Delete(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Could not delete metrics for engine=%s pipeline=%s: %v", engine, pid, err)
	} else {
		cmn.DebugMsg(cmn.DbgLvlInfo, "Metrics deleted for engine=%s pipeline=%s", engine, pid)
	}
}

func updateMetrics(source interface{}) {
	status, ok := statusSnapshotFrom(source)
	if !ok {
		return
	}
	var statusPtr *crowler.Status
	if pointer, isPointer := source.(*crowler.Status); isPointer {
		statusPtr = pointer
	}
	updateMetricsForRegistry(getSysPipelineStatus(), statusPtr, status)
}

func updateMetricsForRegistry(registry *pipelineStatusRegistry, statusPtr *crowler.Status, status crowler.StatusSnapshot) {
	if !config.Prometheus.Enabled {
		return
	}
	if status.PipelineRunning != 1 {
		return
	}
	// Never push a stale reporting snapshot for an attempt whose ownership
	// ended (or whose numerical pipeline ID was reused by a newer attempt).
	if registry != nil && statusPtr != nil && !registry.isActiveStatus(statusPtr, status.PipelineID) {
		return
	}
	// Serialize metric network operations only; never hold a registry state
	// lock or block status ownership allocation during Pushgateway I/O.
	pipelineMetricsMu.Lock()
	defer pipelineMetricsMu.Unlock()
	if registry != nil && statusPtr != nil && !registry.isActiveStatus(statusPtr, status.PipelineID) {
		return
	}
	if statusPtr != nil {
		status = statusPtr.Snapshot()
	}
	if status.PipelineRunning != 1 {
		return
	}

	engine := cmn.GetMicroServiceName()
	pid := fmt.Sprintf("%d", status.PipelineID)
	url := "http://" + config.Prometheus.Host + ":" + strconv.Itoa(config.Prometheus.Port)

	labels := prometheus.Labels{
		"engine":      engine,
		"pipeline_id": pid,
		"source":      status.Source,
	}
	if stats, err := cdb.ConnectionStats(&dbHandler); err == nil {
		engineDBMetrics.UpdatePool(stats)
	}
	if pool := sysVDIPool.Load(); pool != nil {
		updateVDIPoolMetrics(pool)
	}

	// Update all metrics from the synchronized status snapshot.
	gaugeTotalPages.With(labels).Set(float64(status.TotalPages))
	gaugeTotalLinks.With(labels).Set(float64(status.TotalLinks))
	gaugeTotalSkipped.With(labels).Set(float64(status.TotalSkipped))
	gaugeTotalDuplicates.With(labels).Set(float64(status.TotalDuplicates))
	gaugeTotalErrors.With(labels).Set(float64(status.TotalErrors))
	gaugeTotalScraped.With(labels).Set(float64(status.TotalScraped))
	gaugeTotalActions.With(labels).Set(float64(status.TotalActions))
	gaugeTotalFuzzing.With(labels).Set(float64(status.TotalFuzzing))
	gaugeCurrentDepth.With(labels).Set(float64(status.CurrentDepth))
	gaugeLastRetry.With(labels).Set(float64(status.LastRetry))
	gaugeLastWait.With(labels).Set(status.LastWait)
	gaugeLastDelay.With(labels).Set(status.LastDelay)
	gaugePipelineRunning.With(labels).Set(float64(status.PipelineRunning))
	gaugeCrawlingRunning.With(labels).Set(float64(status.CrawlingRunning))
	gaugeNetInfoRunning.With(labels).Set(float64(status.NetInfoRunning))
	gaugeHTTPInfoRunning.With(labels).Set(float64(status.HTTPInfoRunning))
	gaugeDetectedState.With(labels).Set(float64(status.DetectedState))
	gaugePipelineStage.With(labels).Set(float64(status.PipelineStage))

	// Prepare push collector; grouping by engine_id isolates each engine's
	// Pushgateway group without adding labels already present on the metrics.
	p := pipelineMetricsPusher(url, engine).
		Collector(gaugeTotalPages).
		Collector(gaugeTotalLinks).
		Collector(gaugeTotalSkipped).
		Collector(gaugeTotalDuplicates).
		Collector(gaugeTotalErrors).
		Collector(gaugeTotalScraped).
		Collector(gaugeTotalActions).
		Collector(gaugeTotalFuzzing).
		Collector(gaugeCurrentDepth).
		Collector(gaugeLastRetry).
		Collector(gaugeLastWait).
		Collector(gaugeLastDelay).
		Collector(gaugePipelineRunning).
		Collector(gaugeCrawlingRunning).
		Collector(gaugeNetInfoRunning).
		Collector(gaugeHTTPInfoRunning).
		Collector(gaugeDetectedState).
		Collector(gaugePipelineStage).
		Collector(gaugeVDISlots).
		Collector(gaugeVDIWaiting).
		Collector(gaugeVDIAcquired).
		Collector(gaugeVDIReleased).
		Collector(gaugeVDIQuarantined).
		Collector(gaugeVDIRecovered).
		Collector(gaugeVDITimeouts).
		Collector(gaugeVDIWaitSeconds).
		Collector(totalPipelinesRunning)
	for _, collector := range engineDBMetrics.Collectors() {
		p = p.Collector(collector)
	}

	// Push metrics; reporting never mutates execution state or deletes another
	// attempt's metrics.
	if err := p.Push(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Could not push metrics: %v", err)
	} else {
		cmn.DebugMsg(cmn.DbgLvlInfo, "Metrics pushed for engine=%s pipeline=%s", engine, pid)
	}
}

func statusVDIState(source interface{}) string {
	status, ok := statusSnapshotFrom(source)
	if !ok {
		return "unknown"
	}
	if status.Quarantined {
		return "quarantined"
	}
	if status.VDIID == "" {
		if status.PipelineStage == crowler.PipelineStageWaitingForVDI {
			return "waiting"
		}
		return "none"
	}
	if status.Finalized || status.PipelineRunning >= 2 {
		return "released"
	}
	return "leased"
}

func pipelineCollectionState(source interface{}) string {
	status, ok := statusSnapshotFrom(source)
	if !ok {
		return "Fully operational"
	}
	if status.Quarantined || status.PipelineStage == crowler.PipelineStageQuarantined {
		return "VDI quarantined (offline)"
	}
	if status.DetectedState&0x01 != 0 {
		return "Stale-Processing detected!"
	}
	switch status.PipelineStage {
	case crowler.PipelineStageWaitingForVDI:
		return "Waiting for VDI"
	case crowler.PipelineStageBrowserStarting:
		return "Browser starting"
	case crowler.PipelineStageFinalizing:
		return "Finalizing"
	case crowler.PipelineStageFailed:
		return "Failed"
	case crowler.PipelineStageCompleted:
		return "Completed"
	default:
		return "Fully operational"
	}
}

// StatusStr returns a string representation of the status
func StatusStr(condition int) string {
	switch condition {
	case 0:
		return "Not started yet"
	case 1:
		return "Running"
	case 2:
		return "Completed"
	case 3:
		return "Completed with errors"
	default:
		return "Unknown"
	}
}

// CollectionState returns the comma separated collection states string
func CollectionState(condition int) string {
	csStr := "Fully operational"
	if condition&0x01 != 0 {
		csStr = "Stale-Processing detected!"
	}
	return csStr
}

/* vdiInstances *chan vdi.SeleniumInstance */

func initAll(configFile *string, config *cfg.Config,
	db *cdb.Handler, vdiInstances *vdi.Pool,
	RulesEngine *rules.RuleEngine, lmt **rate.Limiter) error {
	var err error
	currentSysReady := getSysReady()
	setSysReady(1) // Indicate system is starting up or being restarted

	// Reload the configuration file
	*config, err = cfg.LoadConfig(*configFile)
	if err != nil {
		return fmt.Errorf("loading configuration file: %s", err)
	}
	configureEngineDBQuota(*config)

	// Reset Key-Value Store
	cmn.KVStore = nil
	cmn.KVStore = cmn.NewKeyValueStore()

	// Reconnect to the database
	*db, err = cdb.NewHandler(*config)
	if err != nil {
		return fmt.Errorf("creating database handler: %s", err)
	}
	dbHandler = *db

	// Set the rate limiter
	var rl, bl int
	if strings.TrimSpace(config.Crawler.Control.RateLimit) == "" {
		config.Crawler.Control.RateLimit = "10,10"
	}
	if !strings.Contains(config.Crawler.Control.RateLimit, ",") {
		config.Crawler.Control.RateLimit = config.API.RateLimit + ",10"
	}
	rlStr := strings.Split(config.Crawler.Control.RateLimit, ",")[0]
	if rlStr == "" {
		rlStr = "10"
	}
	rl, err = strconv.Atoi(rlStr)
	if err != nil {
		rl = 10
	}
	blStr := strings.Split(config.Crawler.Control.RateLimit, ",")[1]
	if blStr == "" {
		blStr = "10"
	}
	bl, err = strconv.Atoi(blStr)
	if err != nil {
		bl = 10
	}
	*lmt = rate.NewLimiter(rate.Limit(rl), bl)

	// Reinitialize the VDI instances available to this engine
	err = NewVDIPool(vdiInstances, config.Selenium)
	if err != nil {
		setSysReady(0) // Indicate system is NOT ready
		return fmt.Errorf("creating VDI pool: %s", err)
	}

	// Initialize the rules engine
	*RulesEngine = rules.NewEmptyRuleEngine(config.RulesetsSchemaPath)
	err = RulesEngine.LoadRulesFromConfig(config)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "loading rules from configuration: %v", err)
	}
	cmn.DebugMsg(cmn.DbgLvlInfo, "Rulesets loaded: %d", RulesEngine.CountRulesets())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Detection rules loaded: %d", RulesEngine.CountDetectionRules())
	cmn.DebugMsg(cmn.DbgLvlInfo, "  Detection Noise Threshold: %f", RulesEngine.DetectionConfig.NoiseThreshold)
	cmn.DebugMsg(cmn.DbgLvlInfo, "  Detection Maybe Threshold: %f", RulesEngine.DetectionConfig.MaybeThreshold)
	cmn.DebugMsg(cmn.DbgLvlInfo, "  Detection Detected Threshold: %f", RulesEngine.DetectionConfig.DetectedThreshold)
	cmn.DebugMsg(cmn.DbgLvlInfo, "Action rules loaded: %d", RulesEngine.CountActionRules())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Scraping rules loaded: %d", RulesEngine.CountScrapingRules())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Crawling rules loaded: %d", RulesEngine.CountCrawlingRules())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Plugins loaded: %d", RulesEngine.CountPlugins())

	// Initialize the prometheus metrics
	if config.Prometheus.Enabled {
		prometheus.MustRegister(totalPages)
		prometheus.MustRegister(totalLinks)
		prometheus.MustRegister(totalErrors)
		for _, collector := range engineDBMetrics.Collectors() {
			prometheus.MustRegister(collector)
		}
	}

	// Start the crawler
	crowler.StartCrawler(*config)

	setSysReady(currentSysReady) // Restore previous system ready state
	return nil
}

func main() {
	setSysReady(1) // Indicate system is starting

	// Reading command line arguments
	configFile = flag.String("config", "./config.yaml", "Path to the configuration file")
	flag.Parse()

	// Initialize the logger
	cmn.InitLogger("TheCROWler")
	cmn.DebugMsg(cmn.DbgLvlInfo, "The CROWler Engine is starting...")
	cmn.DebugMsg(cmn.DbgLvlInfo, "Node   ID: %s", cmn.GetEngineID())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Node name: %s", cmn.GetMicroServiceName())
	nCPU := runtime.NumCPU()
	nUsableCPU := runtime.GOMAXPROCS(0)
	cmn.DebugMsg(cmn.DbgLvlInfo, "CPU cores available: %d, usable by this process: %d", nCPU, nUsableCPU)

	var m runtime.MemStats
	runtime.ReadMemStats(&m)

	heapUsed := m.HeapAlloc
	heapReserved := m.HeapSys
	heapIdle := m.HeapIdle
	heapReleased := m.HeapReleased
	heapInUse := m.HeapInuse
	cmn.DebugMsg(cmn.DbgLvlInfo, "Memory usage at startup: HeapUsed=%d bytes, HeapReserved=%d bytes, HeapIdle=%d bytes, HeapReleased=%d bytes, HeapInUse=%d bytes",
		heapUsed, heapReserved, heapIdle, heapReleased, heapInUse,
	)

	// Define db before we set signal handlers
	var db cdb.Handler
	var stopInformationSeeds func()

	// Define sel before we set signal handlers
	//var vdiInstances chan vdi.SeleniumInstance
	var vdiInstances vdi.Pool

	// Setting up a channel to listen for termination signals
	cmn.DebugMsg(cmn.DbgLvlInfo, "Setting up termination signals listener...")
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)

	// Use a select statement to block until a signal is received
	go func() {
		for {
			sig := <-signals
			switch sig {
			case syscall.SIGINT:
				// Handle SIGINT (Ctrl+C)
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGINT received, shutting down...")
				setSysReady(0)
				if stopInformationSeeds != nil {
					stopInformationSeeds()
				}
				closeResources(db, &vdiInstances) // Release resources after worker release
				time.Sleep(2 * time.Second)       // Give some time for metrics to be pushed before exiting
				os.Exit(0)

			case syscall.SIGTERM:
				// Handle SIGTERM
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGTERM received, shutting down...")
				setSysReady(0)
				if stopInformationSeeds != nil {
					stopInformationSeeds()
				}
				closeResources(db, &vdiInstances) // Release resources after worker release
				time.Sleep(2 * time.Second)       // Give some time for metrics to be pushed before exiting
				os.Exit(0)

			case syscall.SIGQUIT:
				// Handle SIGQUIT
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGQUIT received, shutting down...")
				setSysReady(0)
				if stopInformationSeeds != nil {
					stopInformationSeeds()
				}
				closeResources(db, &vdiInstances) // Release resources after worker release
				time.Sleep(2 * time.Second)       // Give some time for metrics to be pushed before exiting
				os.Exit(0)

			case syscall.SIGHUP:
				// Handle SIGHUP
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGHUP received, will reload configuration as soon as all pending jobs are completed...")
				configMutex.Lock()
				err := initAll(configFile, &config, &db, &vdiInstances, &GRulesEngine, &limiter)
				if err != nil {
					configMutex.Unlock()
					cmn.DebugMsg(cmn.DbgLvlFatal, "initializing the crawler: %v", err)
				}
				// Connect to the database
				err = db.Connect(config)
				if err != nil {
					configMutex.Unlock()
					closeResources(db, &vdiInstances) // Release resources
					cmn.DebugMsg(cmn.DbgLvlFatal, "connecting to the database: %v", err)
				}
				if err = applyEngineDBQuotaAfterConnect(config); err != nil {
					configMutex.Unlock()
					closeResources(db, &vdiInstances)
					cmn.DebugMsg(cmn.DbgLvlFatal, "applying engine database quota: %v", err)
				}
				// If the database is not compatible with the current startup requirements
				// log it and continue with the startup process
				if err = cdb.CheckStartupCompatibility(context.Background(), db); err != nil {
					cmn.DebugMsg(cmn.DbgLvlError, "%v", err)
				}
				if err = cdb.SyncConfiguredTimeSeriesMetrics(&db, config.TimeSeries); err != nil {
					configMutex.Unlock()
					closeResources(db, &vdiInstances) // Release resources
					cmn.DebugMsg(cmn.DbgLvlFatal, "synchronizing time-series metrics: %v", err)
				}
				cmn.DebugMsg(cmn.DbgLvlInfo, "Database connection re-established.")
				configMutex.Unlock()
				cmn.DebugMsg(cmn.DbgLvlInfo, "Configuration reloaded.")
				//go checkSources(&db, vdiInstances)
			}
		}
	}()

	// Initialize the crawler
	err := initAll(configFile, &config, &db, &vdiInstances, &GRulesEngine, &limiter)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlFatal, "initializing the crawler: %v", err)
	}

	// Check how many VDI slots do we have:
	cmn.DebugMsg(cmn.DbgLvlInfo, "VDI slots available: %d", vdiInstances.Size())

	// Connect to the database
	err = db.Connect(config)
	if err != nil {
		closeResources(db, &vdiInstances) // Release resources
		cmn.DebugMsg(cmn.DbgLvlFatal, "connecting to the database: %v", err)
	}
	if err = applyEngineDBQuotaAfterConnect(config); err != nil {
		closeResources(db, &vdiInstances)
		cmn.DebugMsg(cmn.DbgLvlFatal, "applying engine database quota: %v", err)
	}
	if err = cdb.CheckStartupCompatibility(context.Background(), db); err != nil {
		closeResources(db, &vdiInstances)
		cmn.DebugMsg(cmn.DbgLvlFatal, "%v", err)
	}
	if err = cdb.SyncConfiguredTimeSeriesMetrics(&db, config.TimeSeries); err != nil {
		closeResources(db, &vdiInstances) // Release resources
		cmn.DebugMsg(cmn.DbgLvlFatal, "synchronizing time-series metrics: %v", err)
	}
	cmn.DebugMsg(cmn.DbgLvlInfo, "Database connection established.")
	defer closeResources(db, &vdiInstances)

	// Start events listener
	notifyTimeout := 90 * time.Second
	go cdb.ListenForEvents(&db, handleNotification, notifyTimeout)

	// Start the information seed scheduler when configured. It wakes on
	// InformationSeed creation notifications, keeps polling as recovery, and
	// reclaims stale processing seeds through ClaimInformationSeeds.
	infoseed.SetMetricsEnabled(config.Prometheus.Enabled)
	seedBrowserDependencies := infoseed.NewBrowserDependencies(&vdiInstances, &config, &GRulesEngine)
	trustedSeedOwners := config.API.Auth.Enabled && strings.ToLower(strings.TrimSpace(config.API.Auth.Mode)) != "disabled"
	seedRunner := infoseed.NewRunner(&db, config.InformationSeed, infoseed.RunnerOptions{Browser: seedBrowserDependencies, TrustedOwners: trustedSeedOwners})
	if seedPlugins, ok := GRulesEngine.JSPlugins.GetPluginsByEventType("information_seed_candidate"); ok {
		for _, seedPlugin := range seedPlugins {
			seedRunner.Processors = append(seedRunner.Processors, infoseed.JSPluginProcessor{Plugin: seedPlugin, DB: &db, Timeout: config.InformationSeed.PluginLimits.Timeout, MaxOutputSizeBytes: config.InformationSeed.PluginLimits.MaxOutputSizeBytes})
		}
	}
	stopInformationSeeds = infoseed.StartScheduler(context.Background(), &db, config.InformationSeed, seedRunner, cmn.GetEngineID(), config.Crawler.SourcePriority)
	defer stopInformationSeeds()

	// Start the checkSources function in a goroutine
	cmn.DebugMsg(cmn.DbgLvlInfo, "Starting processing data (if any)...")
	go checkSources(&db, &vdiInstances, &GRulesEngine)

	// Start the internal/control API server
	srv := &http.Server{
		Addr: config.Crawler.Control.Host + ":" + fmt.Sprintf("%d", config.Crawler.Control.Port),

		// ReadHeaderTimeout is the amount of time allowed to read
		// request headers. The connection's read deadline is reset
		// after reading the headers and the Handler can decide what
		// is considered too slow for the body. If ReadHeaderTimeout
		// is zero, the value of ReadTimeout is used. If both are
		// zero, there is no timeout.
		ReadHeaderTimeout: time.Duration(config.Crawler.Control.ReadHeaderTimeout) * time.Second,

		// ReadTimeout is the maximum duration for reading the entire
		// request, including the body. A zero or negative value means
		// there will be no timeout.
		//
		// Because ReadTimeout does not let Handlers make per-request
		// decisions on each request body's acceptable deadline or
		// upload rate, most users will prefer to use
		// ReadHeaderTimeout. It is valid to use them both.
		ReadTimeout: time.Duration(config.Crawler.Control.ReadTimeout) * time.Second,

		// WriteTimeout is the maximum duration before timing out
		// writes of the response. It is reset whenever a new
		// request's header is read. Like ReadTimeout, it does not
		// let Handlers make decisions on a per-request basis.
		// A zero or negative value means there will be no timeout.
		WriteTimeout: time.Duration(config.Crawler.Control.WriteTimeout) * time.Second,

		// IdleTimeout is the maximum amount of time to wait for the
		// next request when keep-alive are enabled. If IdleTimeout
		// is zero, the value of ReadTimeout is used. If both are
		// zero, there is no timeout.
		IdleTimeout: time.Duration(config.Crawler.Control.Timeout) * time.Second,
	}

	// Set the handlers
	initAPIv1()

	cmn.DebugMsg(cmn.DbgLvlInfo, "System time: '%v'", time.Now())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Local location: '%s'", time.Local.String())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Engine Name: '%s'", cmn.GetMicroServiceName())

	cmn.DebugMsg(cmn.DbgLvlInfo, "Starting server on %s:%d", config.Crawler.Control.Host, config.Crawler.Control.Port)
	var rStatus error
	if strings.ToLower(strings.TrimSpace(config.Crawler.Control.SSLMode)) == cmn.EnableStr {
		setSysReady(2) // Indicate system is ready
		rStatus = srv.ListenAndServeTLS(config.API.CertFile, config.API.KeyFile)
	} else {
		setSysReady(2) // Indicate system is ready
		rStatus = srv.ListenAndServe()
	}
	setSysReady(0) // Indicate system is NOT ready
	statusMsg := "Server stopped."
	if rStatus != nil {
		statusMsg = fmt.Sprintf("Server stopped with error: %v", rStatus)
	}
	cmn.DebugMsg(cmn.DbgLvlFatal, statusMsg)
}

func handleNotification(payload string) {
	var event cdb.Event
	err := json.Unmarshal([]byte(payload), &event)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to decode notification payload: %v", err)
		return
	}

	// Log the event for debug purposes
	cmn.DebugMsg(cmn.DbgLvlDebug, "New Event Received of type '%s': %+v", strings.ToLower(strings.TrimSpace(event.Type)), event)

	// Process the Event
	processEvent(event)
}

func processEvent(event cdb.Event) {
	eventType := strings.ToLower(strings.TrimSpace(event.Type))
	//cmn.DebugMsg(cmn.DbgLvlDebug4, "Processing event of type: %s", eventType)
	switch eventType {
	case "crowler_heartbeat":
		// Heartbeat event
		processHeartbeatEvent(event)
	case "crowler_heartbeat_report":
		processEngineHeartbeatReport(event)
	case "system_event":
		// System event
		processSystemEvent(event)
	default:
		// Ignore event
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Ignoring event, not interested in this type: %s", event.Type)
	}
}

func processSystemEvent(event cdb.Event) {
	// check if event.Details contains a tag "action" and process it
	if event.Details["action"] == nil {
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Ignoring event, no action specified.")
		return
	}

	action := event.Details["action"].(string)
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "update_debug_level":
		// Check if there is a tag "level" and process it
		if event.Details["level"] == nil {
			cmn.DebugMsg(cmn.DbgLvlDebug5, "Ignoring event, no level specified.")
			return
		}
		// Update the debug level
		newLevel := event.Details["level"].(string)
		// Convert newLevel to a DebugLevel
		newLevel = strings.ToLower(newLevel)
		go updateDebugLevel(newLevel)
	default:
		// Ignore event
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Ignoring event, not interested in this action: %s", action)
	}
}

// processHeartbeatEvent will generate a new event with a response which contains the current pipeline status
func processHeartbeatEvent(event cdb.Event) {
	//cmn.DebugMsg(cmn.DbgLvlDebug4, "Processing heartbeat event: %+v", event)
	responseEvent := newHeartbeatResponseEvent(event, time.Now())

	// Send the response event to the database
	createEvent(dbHandler, responseEvent, 1)
}

func newHeartbeatResponseEvent(event cdb.Event, now time.Time) cdb.Event {
	responseEvent := cdb.Event{
		Type:      "crowler_heartbeat_response",
		Severity:  "crowler_system_info",
		Timestamp: now.Format(time.RFC3339),
		ExpiresAt: now.Add(1 * time.Minute).Format(time.RFC3339),
		Details:   make(map[string]interface{}),
	}
	responseEvent.Details["parent_event_id"] = event.ID
	responseEvent.Details["origin_type"] = "crowler-engine"
	responseEvent.Details["origin_name"] = cmn.GetMicroServiceName()
	responseEvent.Details["origin_time"] = now.Format(time.RFC3339)
	responseEvent.Details["status"] = "ok"
	responseEvent.Details["type"] = "heartbeat_response"
	// Add the current pipeline status and VDI pool snapshot to the response event
	responseEvent.Details["pipeline_status"] = pipelineStatusJSON(getSysPipelineStatus())
	responseEvent.Details["vdi_pool"] = vdiPoolSnapshot()

	responseEvent.Action = "new"
	return responseEvent
}

func pipelineStatusJSON(PipelineStatus interface{}) []PipelineStatusReport {
	views := reportingStatusViews(PipelineStatus)
	reports := make([]PipelineStatusReport, 0, len(views))

	for _, view := range views {
		status := view.Snapshot

		// Skip inactive/idle entries; terminal reports remain bounded in the
		// registry and keep their Completed/Failed status labels without being
		// mistaken for active work.
		if status.PipelineRunning == 0 && !view.Active {
			continue
		}

		var totalRunningTime time.Duration
		if status.EndTime.IsZero() {
			totalRunningTime = time.Since(status.StartTime)
		} else {
			totalRunningTime = status.EndTime.Sub(status.StartTime)
		}

		totalLinksToGo := status.TotalLinks -
			(status.TotalPages + status.TotalSkipped + status.TotalDuplicates)
		if totalLinksToGo < 0 {
			totalLinksToGo = 0
		}

		reports = append(reports, PipelineStatusReport{
			PipelineID:      status.PipelineID + 1,
			Source:          status.Source,
			SourceID:        status.SourceID,
			VDIID:           status.VDIID,
			ContextID:       status.ContextID,
			PipelineStatus:  StatusStr(int(status.PipelineRunning)),
			PipelineStage:   crowler.PipelineStageStr(status.PipelineStage),
			VDIState:        statusVDIState(status),
			CrawlingStatus:  StatusStr(int(status.CrawlingRunning)),
			NetInfoStatus:   StatusStr(int(status.NetInfoRunning)),
			HTTPInfoStatus:  StatusStr(int(status.HTTPInfoRunning)),
			RunningTime:     totalRunningTime.String(),
			TotalPages:      int64(status.TotalPages),
			TotalErrors:     int64(status.TotalErrors),
			TotalLinks:      int64(status.TotalLinks),
			TotalSkipped:    int64(status.TotalSkipped),
			TotalDuplicates: int64(status.TotalDuplicates),
			TotalLinksToGo:  int64(totalLinksToGo),
			TotalScrapes:    int64(status.TotalScraped),
			TotalActions:    int64(status.TotalActions),
			LastRetry:       int64(status.LastRetry),
			LastWait:        status.LastWait,
			LastDelay:       status.LastDelay,
			CollectionState: pipelineCollectionState(status),
			EmailSummary:    status.EmailSummary,
		})
	}

	return reports
}

func updateDebugLevel(newLevel string) {
	// Get configuration lock
	configMutex.Lock()
	defer configMutex.Unlock()

	var dbgLvl cmn.DbgLevel
	switch newLevel {
	case "debug":
		config.DebugLevel = 1
		cmn.SetDebugLevelFromString("debug")
	case "debug1":
		config.DebugLevel = 1
		cmn.SetDebugLevelFromString("debug1")
	case "debug2":
		config.DebugLevel = 2
		cmn.SetDebugLevelFromString("debug2")
	case "debug3":
		config.DebugLevel = 3
		cmn.SetDebugLevelFromString("debug3")
	case "debug4":
		config.DebugLevel = 4
		cmn.SetDebugLevelFromString("debug4")
	case "debug5":
		config.DebugLevel = 5
		cmn.SetDebugLevelFromString("debug5")
	case "info":
		config.DebugLevel = 0
		cmn.SetDebugLevelFromString("info")
	default:
		cmn.DebugMsg(cmn.DbgLvlDebug5, "Ignoring event, invalid debug level specified: %s", newLevel)
		return
	}

	// Update the debug level
	dbgLvl = cmn.DbgLevel(config.DebugLevel)
	cmn.SetDebugLevel(dbgLvl)
	cmn.DebugMsg(cmn.DbgLvlInfo, "Debug level updated to: %d", cmn.GetDebugLevel())
}

// initAPIv1 initializes the API v1 handlers
func initAPIv1() {
	// Health check
	healthCheckWithMiddlewares := SecurityHeadersMiddleware(RateLimitMiddleware(http.HandlerFunc(healthCheckHandler)))
	readyCheckWithMiddlewares := SecurityHeadersMiddleware(RateLimitMiddleware(http.HandlerFunc(readyCheckHandler)))

	http.Handle("/v1/health", healthCheckWithMiddlewares)
	http.Handle("/v1/health/", healthCheckWithMiddlewares)
	http.Handle("/v1/ready", readyCheckWithMiddlewares)
	http.Handle("/v1/ready/", readyCheckWithMiddlewares)

	// Config Check
	configCheckWithMiddlewares := SecurityHeadersMiddleware(RateLimitMiddleware(http.HandlerFunc(configCheckHandler)))

	http.Handle("/v1/config", configCheckWithMiddlewares)
}

// RateLimitMiddleware is a middleware for rate limiting
func RateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !limiter.Allow() {
			cmn.DebugMsg(cmn.DbgLvlDebug, "Rate limit exceeded")
			http.Error(w, "Too Many Requests", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// SecurityHeadersMiddleware adds security-related headers to responses
func SecurityHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Add various security headers here
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")

		next.ServeHTTP(w, r)
	})
}

// handleErrorAndRespond encapsulates common error handling and JSON response logic.
func handleErrorAndRespond(w http.ResponseWriter, err error, results interface{}, errMsg string, errCode int, successCode int) {
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug3, errMsg, err)
		http.Error(w, err.Error(), errCode)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(successCode) // Explicitly set the success status code
	if err := json.NewEncoder(w).Encode(results); err != nil {
		// Log the error and send a generic error message to the client
		cmn.DebugMsg(cmn.DbgLvlDebug3, "Error encoding JSON response: %v", err)
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}
}

func healthCheckHandler(w http.ResponseWriter, _ *http.Request) {
	// Create a JSON document with the health status
	healthStatus := HealthCheck{
		Status: "OK",
	}

	// Respond with the health status
	handleErrorAndRespond(w, nil, healthStatus, "Error in health Check: ", http.StatusInternalServerError, http.StatusOK)
}

func readyCheckHandler(w http.ResponseWriter, _ *http.Request) {
	sysReadyMtx.RLock()
	defer sysReadyMtx.RUnlock()

	msg := ""
	switch sysReady {
	case 1: // Starting up
		msg = "STARTING UP"
	case 2: // Ready
		msg = "READY"
	default:
		msg = "NOT READY"
	}

	// Create a JSON document with the readiness status
	readyStatus := ReadyCheck{
		Status: msg,
	}

	// Respond with the readiness status
	handleErrorAndRespond(w, nil, readyStatus, "Error in ready Check: ", http.StatusInternalServerError, http.StatusOK)
}

func configCheckHandler(w http.ResponseWriter, _ *http.Request) {
	// Make a copy of the configuration and remove the sensitive data
	configCopy := config
	configCopy.Database.Password = "********"

	// Respond with the configuration
	handleErrorAndRespond(w, nil, configCopy, "Error in configuration Check: ", http.StatusInternalServerError, http.StatusOK)
}

// sel chan vdi.SeleniumInstance
func closeResources(db cdb.Handler, sel *vdi.Pool) {
	// Close the database connection
	if db != nil {
		err := db.Close()
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "closing database connection: %v", err)
		} else {
			cmn.DebugMsg(cmn.DbgLvlInfo, "Database connection closed.")
		}
	}
	// Stop the Selenium services
	(*sel).StopAll()
	/*
		if sel != nil {
			close(sel)
		}
		for seleniumInstance := range sel {
			if seleniumInstance.Service != nil {
				err := seleniumInstance.Service.Stop()
				if err != nil {
					cmn.DebugMsg(cmn.DbgLvlError, "stopping Selenium instance: %v", err)
				}
			}
		}
	*/
	cmn.DebugMsg(cmn.DbgLvlInfo, "All services stopped.")
}
