// Package main (events) implements the CROWler Events Handler engine.
package main

// Path: services/events/main.go

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/time/rate"
	"gopkg.in/yaml.v2"

	agt "github.com/pzaino/thecrowler/v2/pkg/agent"
	auth "github.com/pzaino/thecrowler/v2/pkg/auth"
	cmn "github.com/pzaino/thecrowler/v2/pkg/common"
	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
	cdb "github.com/pzaino/thecrowler/v2/pkg/database"
	plg "github.com/pzaino/thecrowler/v2/pkg/plugin"
	rset "github.com/pzaino/thecrowler/v2/pkg/ruleset"
	ws "github.com/pzaino/thecrowler/v2/pkg/ws"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/push"
	"github.com/qri-io/jsonschema"
)

const (
	errTooManyRequests = "Too Many Requests"
	//errRateLimitExceed = "Rate limit exceeded"

	actionInsert = "insert"

	sysEventDBMaintenance = "db_maintenance"

	eventTypeSystem = "system_event"
)

var (
	configFile  *string
	config      cfg.Config
	configMutex = &sync.Mutex{}
	limiter     *rate.Limiter
	lmtRL       = 0
	lmtBL       = 0

	sysReadyMtx sync.RWMutex // Mutex to protect the SysReady variable
	sysReady    int          // System readiness status variable 0 = not ready, 1 = starting up, 2 = ready

	eventsHTTPServerMtx    sync.RWMutex
	eventsHTTPServer       *http.Server
	eventsShutdownComplete = make(chan struct{})
	apiEventJobs           sync.WaitGroup
	apiEventsAccepting     atomic.Bool

	// dbHandler is the database handler
	dbHandler cdb.Handler

	// PluginRegister is the plugin register
	PluginRegister *plg.JSPluginRegister

	clientLimiters    = make(map[string]*rate.Limiter)
	clientLimiterSeen = make(map[string]time.Time)
	limitersMutex     sync.Mutex
	jobQueue          = make(chan cdb.Event, 160_000) // buffered notification queue
	apiEventQ         = make(chan cdb.Event, 160_000) // API create requests; DB-only work
	internalQ         = make(chan cdb.Event, 160_000) // other internal DB-only work
	externalQ         = make(chan cdb.Event, 160_000) // buffered larger; JS+DB work

	mainInstance = []string{"crowler-events", "crowler-events-0"}
	eventsWSHub  *ws.Hub
)

type eventNotificationHandler func(string)

// eventsStartupPlan keeps the one scalable responsibility (receiving database
// notifications) separate from the responsibilities owned only by the master.
type eventsStartupPlan struct {
	notificationHandler           eventNotificationHandler
	ownsSingletonResponsibilities bool
}

func planEventsStartup(isMaster bool) eventsStartupPlan {
	if isMaster {
		return eventsStartupPlan{
			notificationHandler:           handleNotification,
			ownsSingletonResponsibilities: true,
		}
	}

	return eventsStartupPlan{notificationHandler: handleReplicaNotification}
}

func startEventsNotificationListener(
	db *cdb.Handler,
	timeout time.Duration,
	plan eventsStartupPlan,
	listen func(*cdb.Handler, func(string), time.Duration),
) {
	listen(db, plan.notificationHandler, timeout)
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

func main() {
	setSysReady(1) // Indicate system is starting

	// Parse the command line arguments
	configFile = flag.String("config", "./config.yaml", "Path to the configuration file")
	flag.Parse()

	// Initialize the logger
	cmn.InitLogger("TheCROWlerEventsAPI")
	cmn.DebugMsg(cmn.DbgLvlInfo, "The CROWler Events API is starting...")
	cmn.DebugMsg(cmn.DbgLvlInfo, "  Node ID: %s", cmn.GetEngineID())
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

	// Register metrics
	registerMetrics()

	// Setting up a channel to listen for termination signals
	cmn.DebugMsg(cmn.DbgLvlInfo, "Setting up termination signals listener...")
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGHUP)

	// Define signal handling
	go func() {
		for {
			sig := <-signals
			switch sig {
			case syscall.SIGINT:
				// Handle SIGINT (Ctrl+C)
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGINT received, shutting down...")
				setSysReady(0)
				stopTimeSeriesMaintenance()
				updateMetrics()
				time.Sleep(2 * time.Second) // Give some time for metrics to be pushed before exiting
				os.Exit(0)

			case syscall.SIGTERM:
				// Handle SIGTERM
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGTERM received, shutting down...")
				setSysReady(0)
				stopTimeSeriesMaintenance()
				updateMetrics()
				time.Sleep(2 * time.Second) // Give some time for metrics to be pushed before exiting
				os.Exit(0)

			case syscall.SIGQUIT:
				// Handle SIGQUIT
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGQUIT received, shutting down...")
				setSysReady(0)
				stopTimeSeriesMaintenance()
				updateMetrics()
				time.Sleep(2 * time.Second) // Give some time for metrics to be pushed before exiting
				os.Exit(0)

			case syscall.SIGHUP:
				// Handle SIGHUP
				cmn.DebugMsg(cmn.DbgLvlInfo, "SIGHUP received, will reload configuration as soon as all pending jobs are completed...")
				configMutex.Lock()
				err := initAll(configFile, &config, &limiter)
				if err != nil {
					configMutex.Unlock()
					cmn.DebugMsg(cmn.DbgLvlFatal, "Error initializing the crawler: %v", err)
				}
				configMutex.Unlock()
			}
		}
	}()

	// Initialize the configuration
	err := initAll(configFile, &config, &limiter)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlFatal, "Error initializing the crawler: %v", err)
		os.Exit(-1)
	}

	// Start async event workers
	for i := 0; i < runtime.NumCPU(); i++ {
		go eventWorker()
	}
	startAPICreateWorkers(runtime.NumCPU())    // latency-sensitive API persistence workers
	startInternalWorkers(runtime.NumCPU())     // other internal events workers
	startExternalWorkers(runtime.NumCPU() * 2) // external events workers

	// Setup prometheus push gateway if enabled
	if config.Prometheus.Enabled && strings.TrimSpace(config.Prometheus.Host) != "" {
		go func() {
			for {
				updateMetrics()
				time.Sleep(3 * time.Second)
			}
		}()
	}

	addr := ""
	if config.Events.UseGoogleCloudRun {
		addr = cloudRunAddr(config)
	} else {
		addr = fmt.Sprintf("%s:%d", config.Events.Host, config.Events.Port)
	}

	srv := &http.Server{
		Addr:    addr,
		Handler: cmn.SensitivePathMiddleware(http.DefaultServeMux),

		// ReadHeaderTimeout is the amount of time allowed to read
		// request headers. The connection's read deadline is reset
		// after reading the headers and the Handler can decide what
		// is considered too slow for the body. If ReadHeaderTimeout
		// is zero, the value of ReadTimeout is used. If both are
		// zero, there is no timeout.
		ReadHeaderTimeout: time.Duration(config.Events.ReadHeaderTimeout) * time.Second,

		// ReadTimeout is the maximum duration for reading the entire
		// request, including the body. A zero or negative value means
		// there will be no timeout.
		//
		// Because ReadTimeout does not let Handlers make per-request
		// decisions on each request body's acceptable deadline or
		// upload rate, most users will prefer to use
		// ReadHeaderTimeout. It is valid to use them both.
		ReadTimeout: time.Duration(config.Events.ReadTimeout) * time.Second,

		// WriteTimeout is the maximum duration before timing out
		// writes of the response. It is reset whenever a new
		// request's header is read. Like ReadTimeout, it does not
		// let Handlers make decisions on a per-request basis.
		// A zero or negative value means there will be no timeout.
		WriteTimeout: time.Duration(config.Events.WriteTimeout) * time.Second,

		// IdleTimeout is the maximum amount of time to wait for the
		// next request when keep-alive are enabled. If IdleTimeout
		// is zero, the value of ReadTimeout is used. If both are
		// zero, there is no timeout.
		IdleTimeout: time.Duration(config.Events.IdleTimeout) * time.Second,
	}
	eventsHTTPServerMtx.Lock()
	eventsHTTPServer = srv
	eventsHTTPServerMtx.Unlock()

	_ = runtime.GOMAXPROCS(runtime.NumCPU())

	// Set the handlers
	initAPIv1()

	cmn.DebugMsg(cmn.DbgLvlInfo, "System time: '%v'", time.Now())
	cmn.DebugMsg(cmn.DbgLvlInfo, "Local location: '%v'", time.Local.String())

	instance := strings.ToLower(strings.TrimSpace(cmn.GetMicroServiceName()))

	if strings.TrimSpace(config.Events.MasterEventsManager) == "" {
		if instance == mainInstance[0] || instance == mainInstance[1] {
			config.Events.MasterEventsManager = instance
		} else {
			config.Events.MasterEventsManager = mainInstance[0]
		}
	}

	config.Events.MasterEventsManager = strings.ToLower(strings.TrimSpace(config.Events.MasterEventsManager))

	notifyTimeout := parseDuration(config.Events.HeartbeatTimeout)
	startup := planEventsStartup(instance == config.Events.MasterEventsManager)

	// Every instance owns exactly one database notification listener. The
	// selected callback limits replicas to heartbeat responses.
	go startEventsNotificationListener(&dbHandler, notifyTimeout, startup, cdb.ListenForEvents)

	// Start the event janitor (cleans up expired events from the DB)
	if startup.ownsSingletonResponsibilities {
		// We are on the Master Instance, start the events janitor
		go startEventJanitor(&dbHandler, time.Minute, config)

		// Provider listeners are singleton lifecycle owners. Their durable crawl
		// requests are claimed atomically by one of the scalable crawler engines.
		if config.Email.Enabled {
			go newEmailListenerManager(&dbHandler, config.Email).Run(context.Background())
		}

		// Start events scheduler and isolated time-series maintenance.
		cdb.StartScheduler(&dbHandler, config)
		maintenanceCtx, maintenanceCancel := context.WithCancel(context.Background())
		setTimeSeriesMaintenanceCancel(maintenanceCancel)
		startTimeSeriesAggregationScheduler(maintenanceCtx, &dbHandler, config.TimeSeries)
		startTimeSeriesRetentionScheduler(maintenanceCtx, &dbHandler, config.TimeSeries)

		// Start heartbeat loop if enabled
		if config.Events.HeartbeatEnabled {
			go startHeartbeatLoop(&dbHandler, config)
		}
	}

	cmn.DebugMsg(cmn.DbgLvlInfo, "Starting server on %s:%d", config.Events.Host, config.Events.Port)
	apiEventsAccepting.Store(true)
	setSysReady(2) // Indicate system is ready
	var serveErr error
	if strings.ToLower(strings.TrimSpace(config.Events.SSLMode)) == cmn.EnableStr {
		serveErr = srv.ListenAndServeTLS(config.Events.CertFile, config.Events.KeyFile)
	} else {
		serveErr = srv.ListenAndServe()
	}
	setSysReady(0) // Indicate system is NOT ready
	if errors.Is(serveErr, http.ErrServerClosed) {
		<-eventsShutdownComplete
		return
	}
	if serveErr != nil {
		cmn.DebugMsg(cmn.DbgLvlFatal, "Server return: %v", serveErr)
	}
}

func shutdownEventsHTTPServer(sig os.Signal) {
	defer close(eventsShutdownComplete)
	cmn.DebugMsg(cmn.DbgLvlInfo, "%s received, draining accepted API events...", sig)
	apiEventsAccepting.Store(false)
	setSysReady(0)

	eventsHTTPServerMtx.RLock()
	srv := eventsHTTPServer
	eventsHTTPServerMtx.RUnlock()
	if eventsWSHub != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = eventsWSHub.Shutdown(ctx)
		cancel()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := srv.Shutdown(ctx); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Graceful HTTP shutdown failed: %v", err)
			_ = srv.Close()
		}
		cancel()
	}

	// Do not terminate while an acknowledged in-memory request is outstanding.
	// If the database is temporarily unavailable, workers continue retrying and
	// shutdown waits rather than discarding accepted events.
	apiEventJobs.Wait()
	cmn.DebugMsg(cmn.DbgLvlInfo, "All accepted API events were persisted")
	updateMetrics()
}

func cloudRunAddr(cfg cfg.Config) string {
	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		if cfg.Events.Port > 0 {
			port = strconv.Itoa(cfg.Events.Port)
		} else {
			port = "8080"
		}
	}

	// Cloud Run requires listening on all interfaces.
	return "0.0.0.0:" + port
}

func startEventJanitor(db *cdb.Handler, interval time.Duration, config cfg.Config) {
	ticker := time.NewTicker(interval)
	auditTicker := time.NewTicker(mcpMutationAuditCleanupInterval)
	go func() {
		defer ticker.Stop()
		defer auditTicker.Stop()
		for {
			select {
			case <-ticker.C:
				cleanupExpiredEvents(db)
				if strings.TrimSpace(config.Events.SysDBWebObjectsRetention) != "" {
					threshold := parseDuration(config.Events.SysDBWebObjectsRetention)
					cleanupTooOldWebObjects(db, threshold)
				}
			case <-auditTicker.C:
				cleanupMCPMutationAudit(db, config)
			}
		}
	}()
}

// cleanupMCPMutationAudit removes at most one bounded batch of expired durable
// MCP mutation audit rows. Unknown event types are retained deliberately.
func cleanupMCPMutationAudit(db *cdb.Handler, config cfg.Config) {
	if db == nil || *db == nil {
		return
	}
	retention := mcpMutationAuditRetention(config.Events.MCPAuditRetention)
	cutoff := time.Now().UTC().Add(-retention)
	ctx, cancel := context.WithTimeout(context.Background(), mcpMutationAuditCleanupTimeout)
	defer cancel()
	removed, err := cdb.CleanupMCPMutationAudit(ctx, db, cutoff, cdb.MCPMutationAuditCleanupMaxBatch)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "MCP mutation audit cleanup failed: %v", err)
		return
	}
	if removed > 0 {
		cmn.DebugMsg(cmn.DbgLvlDebug, "MCP mutation audit cleanup removed %d expired rows", removed)
	}
}

func cleanupExpiredEvents(db *cdb.Handler) {
	// 1. Cleanup expired Events
	res, err := (*db).Exec(`
		DELETE FROM Events
		WHERE expires_at IS NOT NULL
		  AND expires_at < now()
	`)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError,
			"Event cleanup failed: %v", err)
		return
	}

	if rows, err := res.RowsAffected(); err == nil && rows > 0 {
		cmn.DebugMsg(cmn.DbgLvlDebug,
			"Event cleanup removed %d expired events", rows)
	}

	// 2. Cleanup inactive, executed, non-recurring schedules
	res, err = (*db).Exec(`
		DELETE FROM EventSchedules
		WHERE
			active = FALSE
			AND last_run IS NOT NULL
			AND last_run < now()
			AND (recurrence_interval IS NULL OR recurrence_interval = '')
	`)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError,
			"EventSchedules cleanup failed: %v", err)
		return
	}

	if rows, err := res.RowsAffected(); err == nil && rows > 0 {
		cmn.DebugMsg(cmn.DbgLvlDebug,
			"EventSchedules cleanup removed %d stale schedules", rows)
	}
}

func cleanupTooOldWebObjects(db *cdb.Handler, olderThan time.Duration) {
	cutoff := time.Now().UTC().Add(-olderThan)

	res, err := (*db).Exec(`
		WITH doomed AS (
			SELECT wo.object_id
			FROM WebObjects wo
			WHERE wo.last_updated_at < $1
			  AND NOT EXISTS (
			        SELECT 1
			        FROM WebObjectsIndex woi
			        WHERE woi.object_id = wo.object_id
			  )
			LIMIT 5000
		)
		DELETE FROM WebObjects
		WHERE object_id IN (SELECT object_id FROM doomed);
	`, cutoff)

	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError,
			"WebObjects cleanup failed: %v", err)
		return
	}

	if rows, err := res.RowsAffected(); err == nil && rows > 0 {
		cmn.DebugMsg(cmn.DbgLvlDebug,
			"WebObjects cleanup removed %d old web objects", rows)
	}
}

func runDailyEventJanitor(db *cdb.Handler) {
	res, err := (*db).Exec(`
		DELETE FROM Events
		WHERE expires_at IS NOT NULL
		  AND expires_at < now() - interval '1 day'
	`)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError,
			"Daily event janitor failed: %v", err)
		return
	}

	rows, err := res.RowsAffected()
	if err == nil && rows > 0 {
		cmn.DebugMsg(cmn.DbgLvlInfo,
			"Daily event janitor removed %d expired events", rows)
	}
}

func initAll(configFile *string, config *cfg.Config, lmt **rate.Limiter) error {
	// Reading the configuration file
	var err error
	currentSysReady := getSysReady()
	setSysReady(1) // Indicate system is starting up or being restarted

	*config, err = cfg.LoadConfig(*configFile)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlFatal, "Error reading config file: %v", err)
	}
	if cfg.IsEmpty(*config) {
		cmn.DebugMsg(cmn.DbgLvlFatal, "Config file is empty")
	}

	// Set the OS variable
	config.OS = runtime.GOOS

	// Set the rate limiter
	var rl, bl int
	if strings.TrimSpace(config.Events.RateLimit) == "" {
		config.Events.RateLimit = "10,10"
	}
	if !strings.Contains(config.Events.RateLimit, ",") {
		config.Events.RateLimit = config.Events.RateLimit + ",10"
	}
	rlStr := strings.Split(config.Events.RateLimit, ",")[0]
	if rlStr == "" {
		rlStr = "10"
	}
	rl, err = strconv.Atoi(rlStr)
	if err != nil {
		rl = 10
	}
	blStr := strings.Split(config.Events.RateLimit, ",")[1]
	if blStr == "" {
		blStr = "10"
	}
	bl, err = strconv.Atoi(blStr)
	if err != nil {
		bl = 10
	}
	limitersMutex.Lock()
	lmtRL = rl
	lmtBL = bl
	clientLimiters = make(map[string]*rate.Limiter)
	clientLimiterSeen = make(map[string]time.Time)
	limitersMutex.Unlock()
	*lmt = rate.NewLimiter(rate.Limit(rl), bl)

	// Reload Plugins
	cmn.DebugMsg(cmn.DbgLvlInfo, "Reloading plugins...")
	PluginRegister = plg.NewJSPluginRegister().LoadPluginsFromConfig(config, "event_plugin")

	// Initialize the Agents Engine
	cmn.DebugMsg(cmn.DbgLvlInfo, "Initializing agents engine...")
	agt.AgentsEngine = agt.NewJobEngine()
	agt.RegisterActions(agt.AgentsEngine) // Use the initialized `agt.AgentsEngine`
	if err := agt.SetMCPOperatorConfig(config.MCP); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "invalid MCP operator configuration: %v", err)
		return fmt.Errorf("invalid MCP operator configuration: %w", err)
	}
	agtCfg := config.Agents
	agt.AgentsRegistry = agt.NewJobConfig()
	err = agt.AgentsRegistry.LoadConfig(agtCfg)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "loading agents configuration: %v", err)
	}

	// Reset Key-Value Store
	cmn.KVStore = nil
	cmn.KVStore = cmn.NewKeyValueStore()

	// Initialize the database
	cmn.DebugMsg(cmn.DbgLvlInfo, "Initializing database...")
	configureEventsQuota(*config)
	connected := false
	dbHandler, err = cdb.NewHandler(*config)
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Error allocating database resources: %v", err)
	} else {
		for !connected {
			err = dbHandler.Connect(*config)
			if err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "Error opening database connection: %v", err)
				time.Sleep(5 * time.Second)
				continue
			}
			connected = true
		}
		if err = applyEventsQuotaAfterConnect(*config); err != nil {
			return fmt.Errorf("apply Events database quota: %w", err)
		}
		if err = cdb.CheckStartupCompatibility(context.Background(), dbHandler); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "%v", err)
		}
		cmn.DebugMsg(cmn.DbgLvlInfo, "Database connection established")
	}

	setSysReady(currentSysReady) // Restore previous system ready state
	return nil
}

// PluginText is a struct for receive a plugin text in upload
type PluginText struct {
	Plugin string `json:"plugin"`
}

// initAPIv1 initializes the API v1 handlers
func initAPIv1() {
	tagsNone := []string{}
	tagsHealth := []string{"Health"}
	tagsDocs := []string{"Documentation"}

	// Health check
	healthCheckWithMiddlewares := withRoute(http.HandlerFunc(healthCheckHandler), []string{http.MethodGet})
	readyCheckWithMiddlewares := withRoute(http.HandlerFunc(readyCheckHandler), []string{http.MethodGet})

	http.Handle("/v1/health", healthCheckWithMiddlewares)
	http.Handle("/v1/health/", healthCheckWithMiddlewares)
	cmn.RegisterAPIRoute("/v1/health", []string{"GET"}, "Health check endpoint", tagsHealth, false, false, 200, nil, nil, nil)

	http.Handle("/v1/ready", readyCheckWithMiddlewares)
	http.Handle("/v1/ready/", readyCheckWithMiddlewares)
	cmn.RegisterAPIRoute("/v1/ready", []string{"GET"}, "Readiness check endpoint", tagsHealth, false, false, 200, nil, nil, nil)

	// Events API endpoints
	createEventWithMiddlewares := withRoute(http.HandlerFunc(createEventHandler), []string{http.MethodPost}, "events:*")
	scheduleEventWithMiddlewares := withRoute(http.HandlerFunc(scheduleEventHandler), []string{http.MethodPost}, "events:*")
	checkEventWithMiddlewares := withRoute(http.HandlerFunc(checkEventHandler), []string{http.MethodGet}, "events:*")
	updateEventWithMiddlewares := withRoute(http.HandlerFunc(updateEventHandler), []string{http.MethodPost}, "events:*")
	removeEventWithMiddlewares := withRoute(http.HandlerFunc(removeEventHandler), []string{http.MethodGet, http.MethodPost}, "events:*")
	removeEventsBeforeWithMiddlewares := withRoute(http.HandlerFunc(removeEventsBeforeHandler), []string{http.MethodGet, http.MethodPost}, "events:*")
	listEventsWithMiddlewares := withRoute(http.HandlerFunc(listEventsHandler), []string{http.MethodGet}, "events:*")

	eventsWSHub = ws.NewHub("events", ws.Config(config.Events.WebSocket))
	http.Handle("/v1/event/ws", withRoute(http.HandlerFunc(eventsWSHub.Handler), []string{http.MethodGet}, "events:*"))
	cmn.RegisterAPIRoute("/v1/event/ws", []string{"GET"}, "WebSocket live event updates endpoint", tagsNone, false, false, 101, nil, nil, nil)

	baseAPI := "/v1/event/"

	http.Handle(baseAPI+"create", createEventWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"create", []string{"POST"}, "Create a new event", tagsNone, false, false, 201, cdb.Event{}, nil, EventResponse{})

	http.Handle(baseAPI+"schedule", scheduleEventWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"schedule", []string{"POST"}, "Schedule a new event", tagsNone, false, false, 201, ScheduleEventRequest{}, nil, EventScheduleResponse{})

	http.Handle(baseAPI+"status", checkEventWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"status", []string{"GET"}, "Check the status of an event by its ID", tagsNone, false, false, 200, nil, eventStatusQuery{}, []cdb.Event{})

	http.Handle(baseAPI+"update", updateEventWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"update", []string{"POST"}, "Update an existing event by its ID", tagsNone, false, false, 204, cdb.Event{}, nil, EventUpdateResponse{})

	http.Handle(baseAPI+"remove", removeEventWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"remove", []string{"GET", "POST"}, "Remove an event by its ID (POST preferred; GET deprecated)", tagsNone, false, false, 204, nil, APIEventREquest{}, EventUpdateResponse{})

	http.Handle(baseAPI+"remove_before", removeEventsBeforeWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"remove_before", []string{"GET", "POST"}, "Remove events before a certain timestamp (POST preferred; GET deprecated)", tagsNone, false, false, 204, nil, APIRemoveBeforeRequest{}, EventResponse{})

	http.Handle(baseAPI+"list", listEventsWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"list", []string{"GET"}, "List events with bounded pagination", tagsNone, false, false, 200, nil, eventListQuery{}, []cdb.Event{})

	// Authenticated user-triggered manual agent execution. Only agents with a
	// manual trigger and the events operator scope are eligible.
	http.Handle("/v1/agent/run", withRoute(http.HandlerFunc(agentRunHandler), []string{http.MethodPost}, "events:*", "events:agent:run"))
	cmn.RegisterAPIRoute("/v1/agent/run", []string{"POST"}, "Run a registered manual agent as the authenticated operator", tagsNone, true, false, 200, agentRunRequest{}, nil, agentRunResponse{})

	// Handle uploads

	uploadRulesetHandlerWithMiddlewares := withRoute(http.HandlerFunc(uploadRulesetHandler), []string{http.MethodPost}, "events:*")
	uploadPluginHandlerWithMiddlewares := withRoute(http.HandlerFunc(uploadPluginHandler), []string{http.MethodPost}, "events:*")
	uploadAgentHandlerWithMiddlewares := withRoute(http.HandlerFunc(uploadAgentHandler), []string{http.MethodPost}, "events:*")

	baseAPI = "/v1/upload/"

	http.Handle(baseAPI+"ruleset", uploadRulesetHandlerWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"ruleset", []string{"POST"}, "Upload a new ruleset", tagsNone, false, false, 201, rset.Ruleset{}, nil, cmn.StdAPISuccess{})

	http.Handle(baseAPI+"plugin", uploadPluginHandlerWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"plugin", []string{"POST"}, "Upload a new plugin", tagsNone, false, false, 201, PluginText{}, nil, cmn.StdAPISuccess{})

	http.Handle(baseAPI+"agent", uploadAgentHandlerWithMiddlewares)
	cmn.RegisterAPIRoute(baseAPI+"agent", []string{"POST"}, "Upload a new agent configuration", tagsNone, false, false, 201, agt.JobConfig{}, nil, cmn.StdAPISuccess{})

	if config.Events.EnableAPIDocs {
		// OpenAPI spec endpoint
		http.Handle("/v1/openapi.json", withRoute(http.HandlerFunc(openapiHandler), []string{http.MethodGet}))
		cmn.RegisterAPIRoute("/v1/openapi.json", []string{"GET"}, "OpenAPI 3.0.3 specification (generated at runtime)", tagsDocs, false, false, 200, nil, nil, nil)

		// Finally the docs endpoint
		http.Handle("/v1/docs", withRoute(http.HandlerFunc(openapiHandler), []string{http.MethodGet}))
		cmn.RegisterAPIRoute("/v1/docs", []string{"GET"}, "API documentation and available endpoints", tagsDocs, false, false, 200, nil, nil, nil)
	}
}

func docsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	handleErrorAndRespond(
		w,
		nil,
		map[string]any{
			"service":   "CROWler Events API",
			"version":   "v1",
			"endpoints": cmn.GetAPIRoutes(),
		},
		"",
		http.StatusInternalServerError,
		http.StatusOK,
	)
}

func openapiHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	routes := cmn.GetAPIRoutes()

	serverURL := ""
	scheme := "http"
	if strings.ToLower(strings.TrimSpace(config.API.SSLMode)) == cmn.EnableStr {
		scheme = "https"
	}

	// If host is 0.0.0.0, leave serverURL blank (Swagger UI can still work).
	const localhost = "http://localhost"
	host := strings.TrimSpace(config.Events.URL)
	port := ""
	if (config.Events.Port != 80) && (config.Events.Port != 443) && (config.Events.Port != 0) {
		port = fmt.Sprintf(":%d", config.Events.Port)
	}
	if host == "" {
		host = strings.TrimSpace(config.Events.Host)
		if (host != "") && (host != "0.0.0.0") && (host != "::") {
			serverURL = fmt.Sprintf("%s://%s%s", scheme, host, port)
		} else {
			serverURL = localhost // Default to localhost if host is not set or is a wildcard
			if port != "" {
				serverURL += port
			}
		}
	} else {
		// If we have a URL configured, use it as the base for the server URL (but ensure it has the correct scheme and port)
		if !strings.HasPrefix(host, "http://") && !strings.HasPrefix(host, "https://") {
			host = fmt.Sprintf("%s://%s", scheme, host)
		}
		serverURL = host
	}
	if serverURL == "" {
		serverURL = localhost
		if port != "" {
			serverURL += port
		}
	}
	// Check if the serverURL got the port attached twice (e.g., if config.API.URL already included the port)
	if strings.Count(serverURL, ":") > 2 && strings.Contains(serverURL, port) {
		serverURL = strings.Replace(serverURL, port, "", 1)
	}

	spec := cmn.BuildOpenAPISpec(routes, cmn.OpenAPIOptions{
		Title:       "CROWler Events API",
		Version:     "v1",
		Description: "Dynamically generated OpenAPI spec from the running server route registry.",
		ServerURL:   serverURL,
		Contact: &cmn.OpenAPIContact{
			Name:  "CROWler Team",
			URL:   "https://github.com/pzaino/thecrowler",
			Email: "",
		},
		Tags: []cmn.OpenAPITag{
			{Name: "API", Description: "Endpoints for creating, managing, and querying events."},
			{Name: "Health", Description: "Endpoints related to health and readiness checks."},
			{Name: "Documentation", Description: "Endpoints related to API documentation and specifications."},
		},
	})

	handleErrorAndRespond(w, nil, spec, "", http.StatusInternalServerError, http.StatusOK)
}

const (
	maxTrackedClientLimiters = 4096
	clientLimiterIdleTTL     = 15 * time.Minute
)

// RateLimitMiddleware is a middleware for rate limiting
func getLimiter(ip string) *rate.Limiter {
	limitersMutex.Lock()
	defer limitersMutex.Unlock()
	now := time.Now()
	if lmtBL <= 0 {
		lmtBL = 10
	}
	if lmtRL <= 0 {
		lmtRL = 10
	}
	if clientLimiters == nil {
		clientLimiters = make(map[string]*rate.Limiter)
	}
	if clientLimiterSeen == nil {
		clientLimiterSeen = make(map[string]time.Time)
	}
	if limiter, exists := clientLimiters[ip]; exists {
		clientLimiterSeen[ip] = now
		return limiter
	}
	if len(clientLimiters) >= maxTrackedClientLimiters {
		pruneClientLimitersLocked(now)
	}
	if len(clientLimiters) >= maxTrackedClientLimiters {
		var oldestIP string
		var oldest time.Time
		for candidate, seen := range clientLimiterSeen {
			if oldestIP == "" || seen.Before(oldest) {
				oldestIP = candidate
				oldest = seen
			}
		}
		if oldestIP == "" {
			for candidate := range clientLimiters {
				oldestIP = candidate
				break
			}
		}
		if oldestIP != "" {
			delete(clientLimiters, oldestIP)
			delete(clientLimiterSeen, oldestIP)
		}
	}
	limiter := rate.NewLimiter(rate.Limit(lmtRL), lmtBL)
	clientLimiters[ip] = limiter
	clientLimiterSeen[ip] = now
	return limiter
}

func pruneClientLimitersLocked(now time.Time) {
	for ip := range clientLimiters {
		seen, ok := clientLimiterSeen[ip]
		if !ok || now.Sub(seen) > clientLimiterIdleTTL {
			delete(clientLimiters, ip)
			delete(clientLimiterSeen, ip)
		}
	}
	for ip := range clientLimiterSeen {
		if _, ok := clientLimiters[ip]; !ok {
			delete(clientLimiterSeen, ip)
		}
	}
}

func withAll(m http.Handler) http.Handler {
	return withRoute(m, nil)
}

func methodAllowedMiddleware(next http.Handler, methods ...string) http.Handler {
	if len(methods) == 0 {
		return next
	}
	allowed := make(map[string]bool, len(methods))
	for _, method := range methods {
		allowed[strings.ToUpper(strings.TrimSpace(method))] = true
	}
	allowHeader := strings.Join(methods, ", ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[strings.ToUpper(r.Method)] {
			w.Header().Set("Allow", allowHeader)
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func eventScopeMatches(got, need string) bool {
	if got == need || got == "*" {
		return true
	}
	if strings.HasSuffix(got, "*") {
		return strings.HasPrefix(need, strings.TrimSuffix(got, "*"))
	}
	return false
}

func requireEventScopes(next http.Handler, scopes ...string) http.Handler {
	if len(scopes) == 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !auth.Enabled(config.Events.Auth) {
			next.ServeHTTP(w, r)
			return
		}
		id, ok := auth.FromContext(r.Context())
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		allowed := false
		for _, got := range id.Scopes {
			for _, need := range scopes {
				if eventScopeMatches(strings.TrimSpace(got), need) {
					allowed = true
					break
				}
			}
			if allowed {
				break
			}
		}
		if !allowed {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func withRoute(m http.Handler, methods []string, scopes ...string) http.Handler {
	h := m
	if len(scopes) > 0 {
		h = requireEventScopes(h, scopes...)
	}
	h = auth.Middleware(config.Events.Auth, dbHandler)(h)
	h = RateLimitMiddleware(h)
	h = methodAllowedMiddleware(h, methods...)
	h = CORSHeadersMiddleware(h)
	h = KeepAliveHeadersMiddleware(h)
	h = SecurityHeadersMiddleware(h)
	h = RecoverMiddleware(h)
	return cmn.SensitivePathMiddleware(h)
}

// RecoverMiddleware captures panics from handlers and returns 500 instead of crashing the process.
func RecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				// log the panic with stack for post-mortem
				cmn.DebugMsg(cmn.DbgLvlError, "HTTP panic: %v\n%s", rec, debug.Stack())
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// RateLimitMiddleware is a middleware for rate limiting
func RateLimitMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip := r.RemoteAddr
		if host, _, err := net.SplitHostPort(ip); err == nil {
			ip = host
		}
		if !getLimiter(ip).Allow() {
			http.Error(w, errTooManyRequests, http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// KeepAliveHeadersMiddleware adds keep-alive headers to responses
func KeepAliveHeadersMiddleware(next http.Handler) http.Handler {
	kaTimeout := config.Events.IdleTimeout
	kaTimeoutStr := fmt.Sprintf("timeout=%d", kaTimeout)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 1 {
			w.Header().Set("Connection", "keep-alive")
			w.Header().Set("Keep-Alive", kaTimeoutStr)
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
		// w.Header().Set("Content-Security-Policy", "default-src 'self'")

		next.ServeHTTP(w, r)
	})
}

// CORSHeadersMiddleware applies the Events service CORS policy from configuration.
// The policy is read per request so configuration reloads take effect.
func CORSHeadersMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cors := config.Events.CORS
		cmn.CORSHeadersMiddleware(cmn.CORSOptions{
			Enabled:        cors.Enabled,
			AllowedOrigins: cors.AllowedOrigins,
		})(next).ServeHTTP(w, r)
	})
}

func healthCheckHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/health" && r.URL.Path != "/v1/health/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Create a JSON document with the health status
	healthStatus := HealthCheck{
		Status: "OK",
	}

	// Respond with the health status
	handleErrorAndRespond(w, nil, healthStatus, "Error in health Check: ", http.StatusInternalServerError, http.StatusOK)
}

func readyCheckHandler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/ready" && r.URL.Path != "/v1/ready/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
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

/*
func createEventHandler(w http.ResponseWriter, r *http.Request) {
	var event cdb.Event
	err := json.NewDecoder(r.Body).Decode(&event)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid request body: ", http.StatusBadRequest, http.StatusOK)
		return
	}

	uid, err := cdb.CreateEvent(&dbHandler, event)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to create event: ", http.StatusInternalServerError, http.StatusOK)
		return
	}

	response := map[string]string{"message": "Event created successfully", "event_id": uid}
	handleErrorAndRespond(w, nil, response, "Error creating event: ", http.StatusInternalServerError, http.StatusCreated)
}
*/

// EventResponse is the struct for the response of event creation
type EventResponse struct {
	ID  string `json:"event_id"`
	Msg string `json:"message"`
}

func createEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Invalid request method", http.StatusMethodNotAllowed)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}

	var event cdb.Event
	if err := decodeEventJSONBody(w, r, &event); err != nil {
		status := eventBodyErrorStatus(err)
		if status == http.StatusRequestEntityTooLarge {
			http.Error(w, "Request body too large", status)
		} else {
			http.Error(w, "Invalid body", status)
		}
		return
	}
	event.Type = strings.TrimSpace(event.Type)
	if strings.TrimSpace(event.Type) == "" || len(event.Type) > 128 {
		http.Error(w, "Missing event_type", http.StatusBadRequest)
		return
	}
	if !authorizeEventControlWrite(r, event.Type, event.Action) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := validateEmailLifecycleEvent(event); err != nil {
		http.Error(w, "Invalid event payload", http.StatusBadRequest)
		return
	}
	if !apiEventsAccepting.Load() {
		http.Error(w, "Events manager is shutting down", http.StatusServiceUnavailable)
		return
	}

	if event.Timestamp == "" {
		event.Timestamp = time.Now().Format(time.RFC3339Nano)
	}
	event.ID = cdb.GenerateEventUID(event)
	event.Action = actionInsert
	if event.ExpiresAt == "" {
		event.ExpiresAt = time.Now().Add(5 * time.Minute).Format(time.RFC3339)
	}

	// Admission is deliberately non-blocking. The 160k buffer absorbs bursts; if
	// it is exhausted, reply immediately so clients can retry instead of adding
	// unbounded latency or memory pressure.
	apiEventJobs.Add(1)
	select {
	case apiEventQ <- event:
	default:
		apiEventJobs.Done()
		w.Header().Set("Retry-After", "1")
		http.Error(w, "Events queue is full", http.StatusServiceUnavailable)
		return
	}

	response := EventResponse{
		ID:  event.ID,
		Msg: "Event creation scheduled successfully",
	}
	handleErrorAndRespond(w, nil, response, "Error creating event: ", http.StatusInternalServerError, http.StatusCreated)
}

// EventScheduleResponse is the struct for the response of event scheduling
type EventScheduleResponse struct {
	EventID       string `json:"event_id"`
	Message       string `json:"message"`
	ScheduledTime string `json:"scheduled_time"`
}

func scheduleEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "Invalid request method", http.StatusMethodNotAllowed)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}

	var req ScheduleEventRequest
	if err := decodeEventJSONBody(w, r, &req); err != nil {
		http.Error(w, "Invalid request body", eventBodyErrorStatus(err))
		return
	}
	if strings.TrimSpace(req.ScheduleAt) == "" {
		http.Error(w, "Missing schedule_at", http.StatusBadRequest)
		return
	}
	req.Event.Type = strings.TrimSpace(req.Event.Type)
	if req.Event.Type == "" || len(req.Event.Type) > 128 {
		http.Error(w, "Missing event_type", http.StatusBadRequest)
		return
	}
	if !authorizeEventControlWrite(r, req.Event.Type, req.Event.Action) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := validateEmailLifecycleEvent(req.Event); err != nil {
		http.Error(w, "Invalid event payload", http.StatusBadRequest)
		return
	}
	// Scheduled API events never carry internal control actions.
	req.Event.Action = ""

	// Generate deterministic ID now
	req.Event.ID = cdb.GenerateEventUID(req.Event)

	scheduledTime, err := cdb.ScheduleEvent(
		&dbHandler,
		req.Event,
		req.ScheduleAt,
		req.Recurrence,
	)
	if err != nil {
		handleErrorAndRespond(
			w,
			err,
			nil,
			"Failed to schedule event: ",
			http.StatusInternalServerError,
			http.StatusOK,
		)
		return
	}

	response := EventScheduleResponse{
		EventID:       req.Event.ID,
		Message:       "Event scheduled successfully",
		ScheduledTime: scheduledTime.Format(time.RFC3339),
	}

	handleErrorAndRespond(
		w,
		nil,
		response,
		"",
		http.StatusInternalServerError,
		http.StatusCreated,
	)
}

// APIEventREquest is the struct for the request of event removal
type APIEventREquest struct {
	EventID string `json:"event_id"`
}

// eventStatusQuery documents the singular event status lookup selector.
type eventStatusQuery struct {
	EventID string `json:"event_id" yaml:"event_id" required:"true" desc:"Event identifier (event_sha256) to look up. This is a singular lookup and has no pagination parameters."`
}

func removeEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		handleErrorAndRespond(w, errors.New("Invalid request method"), nil, "Invalid request method", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Warning", `299 - "GET mutation is deprecated; use POST"`)
	}
	eventID, paramErr := eventRequestParameterChecked(r, "event_id")
	if paramErr != nil {
		handleErrorAndRespond(w, paramErr, nil, "Invalid request", eventBodyErrorStatus(paramErr), http.StatusOK)
		return
	}
	if eventID == "" {
		handleErrorAndRespond(w, errors.New("No event ID"), nil, "Missing event_id parameter: ", http.StatusBadRequest, http.StatusOK)
		return
	}

	tx, err := dbHandler.BeginTx(r.Context(), nil)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove event: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	defer func() { _ = tx.Rollback() }()

	selectQuery := `SELECT event_type FROM Events WHERE event_sha256 = $1` + eventSelectForUpdateSuffix(dbHandler.DBMS())
	var existingType string
	if err = tx.QueryRowContext(r.Context(), selectQuery, eventID).Scan(&existingType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			handleErrorAndRespond(w, errors.New("event not found"), nil, "Event not found", http.StatusNotFound, http.StatusOK)
		} else {
			handleErrorAndRespond(w, err, nil, "Failed to remove event: ", http.StatusInternalServerError, http.StatusOK)
		}
		return
	}
	if !authorizeEventControlWrite(r, existingType, "") {
		handleErrorAndRespond(w, errors.New("forbidden"), nil, "Forbidden", http.StatusForbidden, http.StatusOK)
		return
	}
	result, err := tx.ExecContext(r.Context(), `DELETE FROM Events WHERE event_sha256 = $1`, eventID)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove event: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	if affected, affErr := result.RowsAffected(); affErr == nil && affected == 0 {
		handleErrorAndRespond(w, errors.New("event not found"), nil, "Event not found", http.StatusNotFound, http.StatusOK)
		return
	}
	if err = tx.Commit(); err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove event: ", http.StatusInternalServerError, http.StatusOK)
		return
	}

	response := EventResponse{
		ID:  eventID,
		Msg: "Event removed successfully",
	}
	handleErrorAndRespond(w, nil, response, "Error removing event: ", http.StatusInternalServerError, http.StatusOK)
}

type APIRemoveBeforeRequest struct {
	Timestamp string `json:"timestamp"`
}

func removeEventsBeforeHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		handleErrorAndRespond(w, errors.New("Invalid request method"), nil, "Invalid request method", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	if r.Method == http.MethodGet {
		w.Header().Set("Deprecation", "true")
		w.Header().Set("Warning", `299 - "GET mutation is deprecated; use POST"`)
	}
	before, paramErr := eventRequestParameterChecked(r, "timestamp")
	if paramErr != nil {
		handleErrorAndRespond(w, paramErr, nil, "Invalid request", eventBodyErrorStatus(paramErr), http.StatusOK)
		return
	}
	if before == "" {
		handleErrorAndRespond(w, errors.New("No 'timestamp' parameter"), nil, "Missing 'timestamp' parameter: ", http.StatusBadRequest, http.StatusOK)
		return
	}

	// Ensure that the 'before' parameter is a valid timestamp
	parsedTime, err := time.Parse(time.RFC3339, before)
	if err != nil {
		// Try parsing as a simple date (YYYY-MM-DD)
		parsedTime, err = time.Parse("2006-01-02", before)
		if err != nil {
			// Try to transform before into a valid timestamp
			beforeInt, err := strconv.ParseInt(before, 10, 64)
			if err != nil {
				handleErrorAndRespond(w, err, nil, "Invalid 'before' parameter: ", http.StatusBadRequest, http.StatusOK)
				return
			}
			// Convert the timestamp to a valid RFC3339 format
			parsedTime = time.Unix(beforeInt, 0)
		}
	}

	// Convert parsed time to RFC3339 for consistency
	before = parsedTime.Format(time.RFC3339)

	tx, err := dbHandler.BeginTx(r.Context(), nil)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	defer func() { _ = tx.Rollback() }()

	// Authorization and bulk deletion share one transaction. If any reserved
	// control-plane event would be removed, the caller must be authorized for
	// that reserved type (administrators only); mixed batches are rejected
	// atomically rather than partially deleting ordinary events.
	lockSuffix := eventSelectForUpdateSuffix(dbHandler.DBMS())
	selectQuery := `SELECT DISTINCT event_type FROM Events WHERE event_timestamp < $1 AND ` + reservedEventTypeSQLPredicate
	if lockSuffix != "" {
		selectQuery = `SELECT event_type FROM Events WHERE event_timestamp < $1 AND ` + reservedEventTypeSQLPredicate + lockSuffix
	}
	rows, err := tx.QueryContext(r.Context(), selectQuery, before)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	forbidden := false
	for rows.Next() {
		var reservedType string
		if scanErr := rows.Scan(&reservedType); scanErr != nil {
			_ = rows.Close()
			handleErrorAndRespond(w, scanErr, nil, "Failed to remove events: ", http.StatusInternalServerError, http.StatusOK)
			return
		}
		if !authorizeEventControlWrite(r, reservedType, "") {
			forbidden = true
		}
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		_ = rows.Close()
		handleErrorAndRespond(w, rowsErr, nil, "Failed to remove events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	_ = rows.Close()
	if forbidden {
		handleErrorAndRespond(w, errors.New("forbidden"), nil, "Forbidden", http.StatusForbidden, http.StatusOK)
		return
	}
	deleteQuery := `DELETE FROM Events WHERE event_timestamp < $1`
	if !canWriteReservedControlEvents(r) {
		// Defense in depth against a concurrent reserved insert between the
		// authorization query and deletion: non-administrators can never
		// delete a reserved control-plane row in this transaction.
		deleteQuery += ` AND NOT ` + reservedEventTypeSQLPredicate
	}
	if _, err = tx.ExecContext(r.Context(), deleteQuery, before); err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	if err = tx.Commit(); err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to remove events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}

	//response := map[string]string{"message": "Events removed successfully"}
	response := EventResponse{
		ID:  "",
		Msg: "Events removed successfully",
	}
	handleErrorAndRespond(w, nil, response, "Error removing events: ", http.StatusInternalServerError, http.StatusOK)
}

func listEventsHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		handleErrorAndRespond(w, errors.New("Invalid request method"), nil, "Invalid request method", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	limit, offset, err := parseEventListPagination(r)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid pagination", http.StatusBadRequest, http.StatusOK)
		return
	}
	rows, err := dbHandler.ExecuteQuery(`SELECT event_sha256, created_at, last_updated_at, source_id, event_type, event_severity, event_timestamp, details FROM Events ORDER BY event_timestamp DESC, event_sha256 ASC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to retrieve events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	defer rows.Close() //nolint:errcheck // We can't check returned error when using defer

	events := make([]cdb.Event, 0, limit)
	for rows.Next() {
		var event cdb.Event
		var details string

		err := rows.Scan(&event.ID, &event.CreatedAt, &event.LastUpdatedAt, &event.SourceID, &event.Type, &event.Severity, &event.Timestamp, &details)
		if err != nil {
			handleErrorAndRespond(w, err, events, "Error scanning events: ", http.StatusInternalServerError, http.StatusOK)
			return
		}

		event.Details = cmn.ConvertStringToMap(details)
		events = append(events, event)
	}

	if err := rows.Err(); err != nil {
		handleErrorAndRespond(w, err, events, "Error reading events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}

	handleErrorAndRespond(w, nil, events, "Error listing events: ", http.StatusInternalServerError, http.StatusOK)
}

func checkEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		handleErrorAndRespond(w, errors.New("Invalid request method"), nil, "Invalid request method", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	eventID := r.URL.Query().Get("event_id")
	if eventID == "" {
		handleErrorAndRespond(w, errors.New("No event ID"), nil, "Missing event_id parameter: ", http.StatusBadRequest, http.StatusOK)
		return
	}

	rows, err := dbHandler.ExecuteQuery(`SELECT event_sha256, created_at, last_updated_at, source_id, event_type, event_severity, event_timestamp, details FROM Events WHERE event_sha256 = $1`, eventID)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to retrieve events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	defer rows.Close() //nolint:errcheck // We can't check returned error when using defer

	var events []cdb.Event
	for rows.Next() {
		var event cdb.Event
		var details string

		err := rows.Scan(&event.ID, &event.CreatedAt, &event.LastUpdatedAt, &event.SourceID, &event.Type, &event.Severity, &event.Timestamp, &details)
		if err != nil {
			handleErrorAndRespond(w, err, events, "Error scanning events: ", http.StatusInternalServerError, http.StatusOK)
			return
		}

		// Convert JSON details string back to map
		event.Details = cmn.ConvertStringToMap(details)
		events = append(events, event)
	}

	if err := rows.Err(); err != nil {
		handleErrorAndRespond(w, err, events, "Error reading events: ", http.StatusInternalServerError, http.StatusOK)
		return
	}

	handleErrorAndRespond(w, nil, events, "Error listing events: ", http.StatusInternalServerError, http.StatusOK)
}

// EventUpdateResponse is the struct for the response of event update
type EventUpdateResponse struct {
	ID      string `json:"event_id"`
	Message string `json:"message"`
}

func updateEventHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		handleErrorAndRespond(w, errors.New("Invalid request method"), nil, "Invalid request method", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	eventID, paramErr := eventRequestParameterChecked(r, "event_id")
	if paramErr != nil {
		handleErrorAndRespond(w, paramErr, nil, "Invalid request body", eventBodyErrorStatus(paramErr), http.StatusOK)
		return
	}
	if eventID == "" {
		handleErrorAndRespond(w, errors.New("Missing event_id parameter"), nil, "Invalid request: ", http.StatusBadRequest, http.StatusOK)
		return
	}

	var event cdb.Event
	if err := decodeEventJSONBody(w, r, &event); err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid request body", eventBodyErrorStatus(err), http.StatusOK)
		return
	}
	event.Type = strings.TrimSpace(event.Type)
	if event.Type == "" || len(event.Type) > 128 {
		handleErrorAndRespond(w, errors.New("event_type is required"), nil, "Invalid request body", http.StatusBadRequest, http.StatusOK)
		return
	}
	if !authorizeEventControlWrite(r, event.Type, event.Action) {
		handleErrorAndRespond(w, errors.New("forbidden"), nil, "Forbidden", http.StatusForbidden, http.StatusOK)
		return
	}
	if err := validateEmailLifecycleEvent(event); err != nil {
		handleErrorAndRespond(w, err, nil, "Invalid event payload", http.StatusBadRequest, http.StatusOK)
		return
	}

	tx, err := dbHandler.BeginTx(r.Context(), nil)
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Error updating event: ", http.StatusInternalServerError, http.StatusOK)
		return
	}
	defer func() { _ = tx.Rollback() }()

	selectQuery := `SELECT event_type FROM Events WHERE event_sha256 = $1` + eventSelectForUpdateSuffix(dbHandler.DBMS())
	var existingType string
	if err = tx.QueryRowContext(r.Context(), selectQuery, eventID).Scan(&existingType); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			handleErrorAndRespond(w, errors.New("event not found"), nil, "Event not found", http.StatusNotFound, http.StatusOK)
		} else {
			handleErrorAndRespond(w, err, nil, "Error updating event: ", http.StatusInternalServerError, http.StatusOK)
		}
		return
	}
	if !authorizeEventControlWrite(r, existingType, "") {
		handleErrorAndRespond(w, errors.New("forbidden"), nil, "Forbidden", http.StatusForbidden, http.StatusOK)
		return
	}

	result, err := tx.ExecContext(r.Context(), `UPDATE Events SET event_type = $1, event_severity = $2, event_timestamp = $3, details = $4 WHERE event_sha256 = $5`, event.Type, event.Severity, event.Timestamp, cmn.ConvertMapToString(event.Details), eventID)
	if err == nil {
		if affected, affErr := result.RowsAffected(); affErr == nil && affected == 0 {
			handleErrorAndRespond(w, errors.New("event not found"), nil, "Event not found", http.StatusNotFound, http.StatusOK)
			return
		}
	}
	if err == nil {
		err = tx.Commit()
	}

	response := EventUpdateResponse{
		ID:      eventID,
		Message: "Event updated successfully",
	}

	handleErrorAndRespond(w, err, response, "Error updating event: ", http.StatusInternalServerError, http.StatusOK)
}

// Handle the notification received
var enqueueNotificationEvent = func(event cdb.Event) bool {
	return enqueueWithTimeout(jobQueue, event, 0)
}

func handleNotification(payload string) {
	var event cdb.Event
	mEventsTotalReceived.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
	if err := json.Unmarshal([]byte(payload), &event); err == nil {
		if strings.EqualFold(strings.TrimSpace(event.Type), "crowler_heartbeat_report") {
			processEventsHeartbeatReport(event)
			return
		}
		if strings.EqualFold(strings.TrimSpace(event.Type), "crowler_heartbeat") {
			if _, err := respondToHeartbeat(&dbHandler, event); err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "HEARTBEAT: failed to persist response to %s: %v", event.ID, err)
			}
		}
		if eventsWSHub != nil {
			eventsWSHub.Broadcast("event", event)
		}
		// Put the event in the jobQueue
		if !enqueueNotificationEvent(event) {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Job queue full; dropping event %s (type=%s)", event.ID, event.Type)
			mEventsTotalDropped.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
			return
		}
	} else {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to decode notification: %v", err)
		mEventsTotalDropped.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
	}
}

var replicaHeartbeatResponder = func(event cdb.Event) error {
	_, err := respondToHeartbeat(&dbHandler, event)
	return err
}

// handleReplicaNotification accepts only fleet-control heartbeat traffic. Replica listeners
// must never feed the master event-processing paths.
func handleReplicaNotification(payload string) {
	var event cdb.Event
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		cmn.DebugMsg(cmn.DbgLvlDebug, "Failed to decode replica notification: %v", err)
		return
	}

	switch strings.ToLower(strings.TrimSpace(event.Type)) {
	case "crowler_heartbeat":
		if err := replicaHeartbeatResponder(event); err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "HEARTBEAT: replica failed to persist response to %s: %v", event.ID, err)
		}
		return
	case "crowler_heartbeat_report":
		processEventsHeartbeatReport(event)
		return
	default:
		return
	}
}

func startAPICreateWorkers(n int) {
	for i := 0; i < n; i++ {
		go func() {
			for event := range apiEventQ {
				persistQueuedAPIEvent(event)
				apiEventJobs.Done()
			}
		}()
	}
}

var createQueuedAPIEvent = func(ctx context.Context, event cdb.Event) error {
	_, err := cdb.CreateEvent(ctx, &dbHandler, event)
	if err == nil && eventsWSHub != nil {
		eventsWSHub.Broadcast("event.created", event)
	}
	return err
}

func persistQueuedAPIEvent(event cdb.Event) {
	for !persistQueuedAPIEventUntilSuccess(event) {
		time.Sleep(20 * time.Millisecond)
	}
}

func persistQueuedAPIEventUntilSuccess(event cdb.Event) (completed bool) {
	defer func() {
		if rec := recover(); rec != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "API event worker panic on event %s: %v\n%s", event.ID, rec, debug.Stack())
			completed = false
		}
	}()

	const callTimeout = 5 * time.Second
	for attempt := 1; ; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
		err := createQueuedAPIEvent(ctx, event)
		cancel()
		if err == nil {
			return true
		}

		delay := time.Duration(1<<min(attempt-1, 7)) * 20 * time.Millisecond
		jitter := time.Duration(rand.Int63n(int64(delay / 2))) //nolint:gosec // jitter, not cryptography
		if (attempt == 1) || (attempt%10 == 0) {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Queued API event %s insert failed (attempt %d): %v; retrying in %s",
				event.ID, attempt, err, delay+jitter)
		}
		time.Sleep(delay + jitter)
	}
}

func startInternalWorkers(n int) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range internalQ {
				safe(func() { processInternalEvent(e) }, e)
			}
		}()
	}
}

func startExternalWorkers(n int) {
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range externalQ {
				safe(func() { processEvent(e) }, e)
			}
		}()
	}
}

func safe(fn func(), e cdb.Event) {
	defer func() {
		if rec := recover(); rec != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Worker panic on event %s: %v\n%s", e.ID, rec, debug.Stack())
		}
	}()
	fn()
}

// eventWorker is a goroutine that processes events from the jobQueue
func eventWorker() {
	for event := range jobQueue {
		func(e cdb.Event) {
			defer func() {
				if rec := recover(); rec != nil {
					cmn.DebugMsg(cmn.DbgLvlError, "Worker panic on event %s: %v\n%s", e.ID, rec, debug.Stack())
					// continue; this job is dropped, but the worker survives
				}
			}()
			if strings.TrimSpace(e.Action) != "" {
				// processInternalEvent(e)
				// internal job
				_ = enqueueWithTimeout(internalQ, e, 0)
			} else {
				// processEvent(e)
				// plugin/agent job
				_ = enqueueWithTimeout(externalQ, e, 0)
			}
		}(event)
	}
}

func enqueueWithTimeout(q chan cdb.Event, e cdb.Event, t time.Duration) bool {
	if t <= 0 {
		// Enqueue without timeout
		q <- e
		return true
	}
	// Enqueue with timeout
	timer := time.NewTimer(t)
	defer timer.Stop()
	select {
	case q <- e:
		return true
	case <-timer.C:
		cmn.DebugMsg(cmn.DbgLvlWarn, "Queue full; dropping event %s (type=%s)", e.ID, e.Type)
		return false
	}
}

// Process Events that have the Action field populated
func processInternalEvent(event cdb.Event) {
	event.Action = strings.ToLower(strings.TrimSpace(event.Action))

	if event.Action == "" {
		cmn.DebugMsg(cmn.DbgLvlError, "Action field is empty, ignoring event")
		return
	}
	mEventsTotalInternal.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()

	const (
		maxRetries  = 5
		baseDelay   = 20 * time.Millisecond
		callTimeout = 5 * time.Second
	)

	if event.Action == actionInsert {
		// Retry logic with linear backoff
		var err error
		for i := 0; i < maxRetries; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
			_, err = cdb.CreateEvent(ctx, &dbHandler, event)
			cancel() // Cancel the context to free resources
			if err == nil {
				if eventsWSHub != nil {
					eventsWSHub.Broadcast("event.created", event)
				}
				return // success!
			}

			if !isRetryable(err) {
				cmn.DebugMsg(cmn.DbgLvlError, "CreateEvent non-retryable error: %v", err)
				mEventsTotalDropped.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
				return
			}

			cmn.DebugMsg(cmn.DbgLvlWarn, "CreateEvent failed (attempt %d/%d): %v", i+1, maxRetries, err)

			// jittered exponential backoff
			sleep := time.Duration(1<<i) * baseDelay
			if sleep > 2*time.Second {
				sleep = 2 * time.Second
			}
			jitter := time.Duration(rand.Int63n(int64(sleep / 2))) // nolint:gosec // we want a random jitter here, the non particularly good rand function is not a problem
			cmn.DebugMsg(cmn.DbgLvlWarn, "CreateEvent failed (attempt %d/%d): %v. Backing off %s",
				i+1, maxRetries, err, sleep+jitter)
			time.Sleep(sleep + jitter)
		}

		// Final failure
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to create event on the DB after retries: %v", err)
		mEventsTotalDropped.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
	}

	if event.Action == sysEventDBMaintenance {
		err := performDBMaintenance(dbHandler)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Database maintenance failed: %v", err)
		} else {
			cmn.DebugMsg(cmn.DbgLvlInfo, "Database maintenance completed successfully")
		}
		// remove the event after maintenance
		_, err = dbHandler.Exec(`DELETE FROM Events WHERE event_sha256 = $1`, event.ID)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to remove DB maintenance event: %v", err)
		}
	}
}

func handleSystemEvent(db *cdb.Handler, event cdb.Event) {
	var systemAction string
	// Check if we have an event.Action first
	if event.Action != "" {
		systemAction = event.Action
	} else {
		var ok bool
		systemAction, ok = event.Details["action"].(string)
		if !ok || strings.TrimSpace(systemAction) == "" {
			cmn.DebugMsg(cmn.DbgLvlWarn, "System event has no valid system_action, ignoring")
			return
		}
	}

	systemAction = strings.ToLower(strings.TrimSpace(systemAction))

	switch systemAction {
	case sysEventDBMaintenance:
		// Perform database maintenance
		err := performDBMaintenance(*db)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Database maintenance failed: %v", err)
		} else {
			cmn.DebugMsg(cmn.DbgLvlInfo, "Database maintenance completed successfully")
		}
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
		cmn.DebugMsg(cmn.DbgLvlWarn, "Unknown system_action '%s', ignoring", systemAction)
	}
}

// Update the debug level of the application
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
			"VACUUM (ANALYZE) Keywords",
			"VACUUM (ANALYZE) MetaTags",
			"VACUUM (ANALYZE) WebObjects",
			"VACUUM (ANALYZE) Sessions",
			"VACUUM (ANALYZE) Events",
			"VACUUM (ANALYZE) NetInfo",
			"VACUUM (ANALYZE) HTTPInfo",
			"VACUUM (ANALYZE) SearchIndex",
			"VACUUM (ANALYZE) KeywordIndex",
			"VACUUM (ANALYZE) MetaTagsIndex",
			"VACUUM (ANALYZE) WebObjectsIndex",
			"VACUUM (ANALYZE) NetInfoIndex",
			"VACUUM (ANALYZE) HTTPInfoIndex",
			"VACUUM (ANALYZE) SourceInformationSeedIndex",
			"VACUUM (ANALYZE) SourceOwnerIndex",
			"VACUUM (ANALYZE) SourceSearchIndex",
			"VACUUM (ANALYZE) SourceSessionIndex",
			"VACUUM (ANALYZE) SourceCategoryIndex",
			"VACUUM (ANALYZE) OwnerRelationships",
		}
		/*
			 TODO: Add monthly maintenance with these:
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
		*/
	}

	// Execute the maintenance commands and collect all the errors
	var errs []error
	for _, cmd := range maintenanceCommands {
		_, err := db.Exec(cmd)
		if err != nil {
			errs = append(errs, fmt.Errorf("error executing maintenance command (%s): %w", cmd, err))
		}
	}

	if len(errs) > 0 {
		var sb strings.Builder
		sb.WriteString("database maintenance encountered errors:\n")

		for _, err := range errs {
			sb.WriteString("- ")
			sb.WriteString(err.Error())
			sb.WriteString("\n")
		}

		return errors.New(sb.String())
	}

	return nil
}

func isRetryable(err error) bool {
	if err == nil {
		return false
	}
	// Example: Check for specific error messages or types
	retryableErrors := []string{
		"deadlock detected",
		"could not serialize access",
		"connection refused",
		"connection reset by peer",
		"temporary network error",
	}

	errMsg := strings.ToLower(err.Error())
	for _, retryable := range retryableErrors {
		if strings.Contains(errMsg, retryable) {
			return true
		}
	}
	return false
}

// agentInputConfig builds the trusted runtime context for an agent triggered by
// an event. Rollout flags come from process configuration, never from the event
// payload, so an event producer cannot relax identity or contract enforcement.
func agentInputConfig(event cdb.Event, metaData map[string]interface{}) map[string]interface{} {
	iCfg := make(map[string]interface{})
	iCfg["vdi_hook"] = nil
	iCfg["db_handler"] = dbHandler
	iCfg["plugins_register"] = PluginRegister
	iCfg["event"] = event
	iCfg["meta_data"] = metaData
	configMutex.Lock()
	runtimeFlags := config.Agent
	configMutex.Unlock()
	iCfg["agent_runtime"] = runtimeFlags
	return iCfg
}

// sourceEventMetaData extracts optional source metadata without trusting its
// shape. Source configs are operator data, but a missing or malformed
// meta_data object must not panic event processing or block agent dispatch.
func sourceEventMetaData(configMap map[string]interface{}) map[string]interface{} {
	metaData := make(map[string]interface{})
	if configMap == nil {
		return metaData
	}
	raw, ok := configMap["meta_data"]
	if !ok || raw == nil {
		return metaData
	}
	if parsed, ok := raw.(map[string]interface{}); ok {
		return parsed
	}
	return metaData
}

// Process the "external" event
func processEvent(event cdb.Event) {

	if maybeHandleHeartbeatResponse(event) {
		mEventsTotalDropped.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
		return
	}

	if event.Type == eventTypeSystem {
		handleSystemEvent(&dbHandler, event)
	}

	p, pExists := PluginRegister.GetPluginsByEventType(event.Type)
	a, aExists := agt.AgentsRegistry.GetAgentsByEventType(event.Type)

	// Check if we have a Plugin for this event
	if !pExists && !aExists {
		if (event.Type != eventTypeSystem) && (event.Type != "crowler_heartbeat") {
			cmn.DebugMsg(cmn.DbgLvlDebug4, "[DEBUG-ProcessEvent] No Plugins or Agents found to handle event type '%s', ignoring event", event.Type)
		}
		mEventsTotalDropped.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
		return
	}
	mEventsTotalExternal.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()

	// Set a shared state for the event processing
	processingResult := []string{}

	// Check if the event is associated with a source_id > 0
	metaData := make(map[string]interface{})
	var source *cdb.Source
	var err error
	configMap := make(map[string]interface{})
	if event.SourceID > 0 {
		// Retrieve the source details
		source, err = cdb.GetSourceByID(&dbHandler, event.SourceID)
		if err != nil {
			cmn.DebugMsg(cmn.DbgLvlError, "Failed to retrieve source details: %v (probably source removed already by the system or the user)", err)
		} else if source.Config != nil {
			// extract the source details -> meta_data
			if err := json.Unmarshal(*source.Config, &configMap); err != nil {
				cmn.DebugMsg(cmn.DbgLvlError, "unmarshalling config: %v", err)
			} else {
				metaData = sourceEventMetaData(configMap)
			}
		}
	}

	if pExists {
		// Convert the event struct to a map
		eventMap := make(map[string]interface{})
		eventMap["json_data"] = event

		// leave it blank for now
		eventMap["currentURL"] = ""

		// Add the source metadata to the event map
		eventMap["meta_data"] = metaData

		// Execute the plugin
		for _, plugin := range p {
			// Execute the plugin
			rval, err := plugin.Execute(
				nil,
				&dbHandler,
				config.Plugins.PluginsTimeout,
				eventMap,
			)
			if err != nil {
				cmn.DebugMsg(
					cmn.DbgLvlError,
					"executing plugin '%s': %v",
					plugin.Name,
					err,
				)

				processingResult = append(
					processingResult,
					"failure",
				)

				mEventsTotalErrors.With(
					prometheus.Labels{
						"engine": cmn.GetMicroServiceName(),
					},
				).Inc()

				continue
			}

			// Parse the plugin response
			rvalStr := cmn.ConvertMapToString(rval)
			var pluginResp PluginResponse
			err = json.Unmarshal([]byte(rvalStr), &pluginResp)
			if err != nil {
				cmn.DebugMsg(
					cmn.DbgLvlError,
					"parsing plugin '%s' response: %v",
					plugin.Name,
					err,
				)

				processingResult = append(
					processingResult,
					"failure",
				)

				mEventsTotalErrors.With(
					prometheus.Labels{
						"engine": cmn.GetMicroServiceName(),
					},
				).Inc()

				continue
			}

			// Handle the parsed response
			handlePluginResponse(pluginResp)

			// Set the processing status and result
			if pluginResp.Success {
				processingResult = append(processingResult, "success")
			} else {
				processingResult = append(processingResult, "failure")
			}
		}
	}

	if aExists {
		// generate the minimal iCfg
		iCfg := agentInputConfig(event, metaData)
		cmn.DebugMsg(cmn.DbgLvlDebug3, "[DEBUG-ProcessEvent] Source Config: %v", configMap)

		for _, ac := range a {
			// Execute the agents
			err := agt.AgentsEngine.ExecuteJobs(ac, iCfg)
			if err != nil {
				processingResult = append(processingResult, "failure")
				// retrieve ac.Jobs names list:
				var jobs string
				for _, job := range ac.Jobs {
					if jobs != "" {
						jobs += ", " + strings.TrimSpace(job.Name)
					} else {
						jobs = strings.TrimSpace(job.Name)
					}
				}
				cmn.DebugMsg(cmn.DbgLvlError, "Failed to execute agent '%s': %v", jobs, err)
				mEventsTotalErrors.With(prometheus.Labels{"engine": cmn.GetMicroServiceName()}).Inc()
			} else {
				processingResult = append(processingResult, "success")
			}
		}
	}

	// Determine the "global processing" status for the event:
	processingSuccess := true
	if len(processingResult) > 0 {
		for _, result := range processingResult {
			if strings.ToLower(strings.TrimSpace(result)) == "failure" {
				// We had at least one failure so we take it and report
				processingSuccess = false
				break
			}
		}
	}

	// Remove the event if needed. The decision is a pure function so the
	// documented policy can be tested deterministically; see
	// eventRemovalAction and services/events/event_retention_test.go.
	switch eventRemovalAction(config.Events.EventRemoval, processingSuccess) {
	case eventRemovalExpire:
		expireEvent(event.ID)
	case eventRemovalDelete:
		removeHandledEvent(event.ID)
	}
}

// eventRemovalOutcome is the closed outcome of the consumer acknowledgement
// policy in events.automatic_events_removal.
type eventRemovalOutcome int

const (
	// eventRemovalKeep leaves the event row untouched. It is the outcome of the
	// explicit "never" policy and of any unrecognised value.
	eventRemovalKeep eventRemovalOutcome = iota
	// eventRemovalExpire marks the row processed by moving expires_at forward,
	// which is what the empty policy (the documented default) does.
	eventRemovalExpire
	// eventRemovalDelete removes the handled row immediately.
	eventRemovalDelete
)

// eventRemovalAction maps the configured acknowledgement policy and the
// processing outcome to the action the consumer takes on the event row.
//
// The consumer policy is independent of the janitor: every event is also
// created with a finite expires_at, and the janitor deletes rows once that
// timestamp has passed. "never" therefore means "the consumer never removes or
// expires the row", not "the row is permanent".
func eventRemovalAction(policy string, processingSuccess bool) eventRemovalOutcome {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "":
		return eventRemovalExpire
	case cmn.AlwaysStr:
		return eventRemovalDelete
	case "on_success":
		if processingSuccess {
			return eventRemovalDelete
		}
		return eventRemovalKeep
	case "on_failure":
		if !processingSuccess {
			return eventRemovalDelete
		}
		return eventRemovalKeep
	default:
		// "never" and any unrecognised value keep the row for the janitor.
		return eventRemovalKeep
	}
}

func expireEvent(eventID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cdb.SetEventAsProcessed(ctx, &dbHandler, eventID); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to expire event: %v", err)
	}
}

func removeHandledEvent(eventID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := dbHandler.ExecContext(ctx, `DELETE FROM Events WHERE event_sha256 = $1`, eventID); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "Failed to remove event: %v", err)
	}
}

func handlePluginResponse(resp PluginResponse) {
	if resp.Success {
		cmn.DebugMsg(cmn.DbgLvlDebug, "Plugin executed successfully: %s", resp.Message)

		// Optionally handle the API response if present
		if resp.APIResponse != nil {
			cmn.DebugMsg(cmn.DbgLvlDebug5, "API response: %v", resp.APIResponse)
			// Add any specific handling logic for APIResponse here
		}
	} else {
		if resp.Message != "" {
			cmn.DebugMsg(cmn.DbgLvlError, "executing plugin: %s", resp.Message)
		}
		// Add any error handling logic here, such as retries or reporting
	}
}

// Uploads Handlers

// Escape JSON string to avoid issues when embedding text in JSON
func escapeJSON(input string) string {
	replacer := strings.NewReplacer(
		"\\", "\\\\",
		"\"", "\\\"",
		"\n", "\\n",
		"\r", "\\r",
		"\t", "\\t",
	)
	return replacer.Replace(input)
}

// Handler to upload a ruleset
var announceRulesetUpload = func(event cdb.Event) error {
	if dbHandler == nil {
		return fmt.Errorf("database handler unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := cdb.CreateEvent(ctx, &dbHandler, event)
	return err
}

var announcePluginUpload = func(event cdb.Event) error {
	if dbHandler == nil {
		return fmt.Errorf("database handler unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := cdb.CreateEvent(ctx, &dbHandler, event)
	return err
}

func resolveRulesetSchemaPath() string {
	candidates := []string{}
	if config.RulesetsSchemaPath != "" {
		candidates = append(candidates, config.RulesetsSchemaPath)
	}
	candidates = append(candidates, "./schemas/crowler-ruleset-schema.json", "../schemas/crowler-ruleset-schema.json",
		"../../schemas/crowler-ruleset-schema.json", "../../../schemas/crowler-ruleset-schema.json")
	for _, candidate := range candidates {
		if candidate == "" {
			continue
		}
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return "./schemas/crowler-ruleset-schema.json"
}

var (
	rulesetValidationMu             sync.Mutex
	rulesetSchemaCache              *jsonschema.Schema
	rulesetSchemaCacheKey           string
	errRulesetValidationUnavailable = errors.New("ruleset validation unavailable")
)

func validateRuleset(data []byte, fileType string) error {
	// qri/jsonschema uses shared schema-registry state during loading and
	// validation. Serialize both operations and cache the immutable schema so
	// concurrent uploads cannot race or repeatedly parse the schema document.
	rulesetValidationMu.Lock()
	defer rulesetValidationMu.Unlock()
	schemaPath := resolveRulesetSchemaPath()
	if rulesetSchemaCache == nil || rulesetSchemaCacheKey != schemaPath {
		schema, err := rset.LoadSchema(schemaPath)
		if err != nil {
			return errRulesetValidationUnavailable
		}
		rulesetSchemaCache = schema
		rulesetSchemaCacheKey = schemaPath
	}
	return rset.ValidateRulesetConfig(rulesetSchemaCache, data, fileType, rset.RulesetValidationStrict)
}

func uploadErrorMessage(w http.ResponseWriter, status int, message string) {
	handleErrorAndRespond(w, errors.New(message), nil, message, status, http.StatusOK)
}

func uploadRulesetHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		uploadErrorMessage(w, http.StatusMethodNotAllowed, "Invalid request method")
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	filename, data, err := readMultipartUpload(w, r, "ruleset", maxRulesetUploadBytes)
	if err != nil {
		if errors.Is(err, errUploadBodyTooLarge) {
			uploadErrorMessage(w, http.StatusRequestEntityTooLarge, "Ruleset exceeds size limit")
			return
		}
		cmn.DebugMsg(cmn.DbgLvlWarn, "Ruleset upload rejected: %v", err)
		uploadErrorMessage(w, http.StatusBadRequest, "Failed to read file")
		return
	}
	fileType, err := sanitizeRulesetUploadName(filename)
	if err != nil {
		if strings.Contains(err.Error(), "extension") {
			uploadErrorMessage(w, http.StatusUnsupportedMediaType, "Ruleset must use .yaml, .yml, or .json")
		} else {
			uploadErrorMessage(w, http.StatusBadRequest, "Invalid filename")
		}
		return
	}
	if err := validateRuleset(data, fileType); err != nil {
		if errors.Is(err, errRulesetValidationUnavailable) {
			cmn.DebugMsg(cmn.DbgLvlError, "Ruleset validation schema is unavailable")
			uploadErrorMessage(w, http.StatusInternalServerError, "Ruleset validation unavailable")
			return
		}
		cmn.DebugMsg(cmn.DbgLvlWarn, "Ruleset %s upload rejected by validation", filename)
		uploadErrorMessage(w, http.StatusBadRequest, "Invalid ruleset")
		return
	}

	uploadMu.Lock()
	defer uploadMu.Unlock()
	destination, err := installUploadFile(rulesetsUploadDir, filename, data)
	if err != nil {
		switch {
		case errors.Is(err, errUploadCollision):
			uploadErrorMessage(w, http.StatusConflict, "Ruleset already exists")
		case errors.Is(err, errUploadUnsafePath):
			uploadErrorMessage(w, http.StatusBadRequest, "Invalid upload destination")
		default:
			cmn.DebugMsg(cmn.DbgLvlError, "Ruleset %s save failed: %v", filename, err)
			uploadErrorMessage(w, http.StatusInternalServerError, "Failed to save file")
		}
		return
	}

	event := cdb.Event{
		Type:      "new_ruleset",
		ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
		Details: map[string]interface{}{
			"filename": filepath.Base(destination),
			"type":     "ruleset",
		},
	}
	if err := announceRulesetUpload(event); err != nil {
		_ = os.Remove(destination) // #nosec G703 -- destination is a validated upload path under rulesetsUploadDir
		cmn.DebugMsg(cmn.DbgLvlWarn, "Ruleset %s rolled back after event failure: %v", filename, err)
		uploadErrorMessage(w, http.StatusInternalServerError, "Failed to create event")
		return
	}

	response := cmn.StdAPISuccess{
		OpCode:  201,
		Message: "Ruleset uploaded and event created successfully",
	}
	handleErrorAndRespond(w, nil, response, "", http.StatusInternalServerError, http.StatusCreated)
}

// Handler to upload a plugin
func uploadPluginHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		uploadErrorMessage(w, http.StatusMethodNotAllowed, "Invalid request method")
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}
	filename, data, err := readMultipartUpload(w, r, "plugin", maxPluginUploadBytes)
	if err != nil {
		if errors.Is(err, errUploadBodyTooLarge) {
			uploadErrorMessage(w, http.StatusRequestEntityTooLarge, "Plugin exceeds size limit")
			return
		}
		cmn.DebugMsg(cmn.DbgLvlWarn, "Plugin upload rejected: %v", err)
		uploadErrorMessage(w, http.StatusBadRequest, "Failed to read file")
		return
	}
	if _, err := sanitizePluginUploadName(filename); err != nil {
		if strings.Contains(err.Error(), "extension") {
			uploadErrorMessage(w, http.StatusUnsupportedMediaType, "Plugin must use the .js extension")
		} else {
			uploadErrorMessage(w, http.StatusBadRequest, "Invalid filename")
		}
		return
	}
	plgSrc := string(data)
	if err := plg.ValidatePluginScript(plgSrc); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Plugin %s upload rejected by validation", filename)
		uploadErrorMessage(w, http.StatusBadRequest, "Invalid plugin")
		return
	}
	plgObj := plg.NewJSPlugin(plgSrc)

	uploadMu.Lock()
	defer uploadMu.Unlock()
	if PluginRegister == nil {
		uploadErrorMessage(w, http.StatusServiceUnavailable, "Plugin registry unavailable")
		return
	}
	if _, exists := PluginRegister.GetPlugin(filename); exists {
		uploadErrorMessage(w, http.StatusConflict, "Plugin already exists")
		return
	}
	destination, err := installUploadFile(pluginsUploadDir, filename, data)
	if err != nil {
		switch {
		case errors.Is(err, errUploadCollision):
			uploadErrorMessage(w, http.StatusConflict, "Plugin already exists")
		case errors.Is(err, errUploadUnsafePath):
			uploadErrorMessage(w, http.StatusBadRequest, "Invalid upload destination")
		default:
			cmn.DebugMsg(cmn.DbgLvlError, "Plugin %s save failed: %v", filename, err)
			uploadErrorMessage(w, http.StatusInternalServerError, "Failed to save file")
		}
		return
	}
	PluginRegister.Register(filename, *plgObj)

	event := cdb.Event{
		Type:      "new_plugin",
		ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
		Details: map[string]interface{}{
			"filename": filepath.Base(destination),
			"type":     "plugin",
		},
	}
	if err := announcePluginUpload(event); err != nil {
		PluginRegister.Remove(filename)
		_ = os.Remove(destination) // #nosec G703 -- destination is a validated upload path under pluginsUploadDir
		cmn.DebugMsg(cmn.DbgLvlWarn, "Plugin %s rolled back after event failure: %v", filename, err)
		uploadErrorMessage(w, http.StatusInternalServerError, "Failed to create event")
		return
	}

	response := cmn.StdAPISuccess{
		OpCode:  201,
		Message: "Plugin uploaded and event created successfully",
	}
	handleErrorAndRespond(w, nil, response, "", http.StatusInternalServerError, http.StatusCreated)
}

// Agent upload hardening policy. Every upload is validated under strict
// mode, written atomically, and registered through the same normalizer the
// production startup loader uses. Transaction boundary: the file plus the
// registry entry commit as one unit (register failure removes the file);
// the new_agent announcement is best-effort afterwards and never rolls back
// a committed upload. DB and filesystem are not one transaction.
const (
	maxAgentUploadBytes = 1 << 20 // 1 MiB: manifests are small declarative files
)

// agentsUploadDir is the agent directory uploads persist to. It mirrors the
// local loader's default ("./agents/*.yaml"); tests override it.
var agentsUploadDir = "./agents"

// announceAgentUpload publishes the new_agent event. It is a seam so tests
// can run without a database; failures are logged and never fail a
// committed upload.
var announceAgentUpload = func(event cdb.Event) error {
	if dbHandler == nil {
		return fmt.Errorf("database handler unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := cdb.CreateEvent(ctx, &dbHandler, event)
	return err
}

// allowedAgentUploadExt reports whether the filename carries a loader-visible
// manifest extension.
func allowedAgentUploadExt(name string) (string, bool) {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	switch ext {
	case "yaml", "yml", "json":
		return ext, true
	default:
		return "", false
	}
}

// sanitizeAgentUploadName validates an uploaded manifest filename. It must be
// a bare name (the Go HTTP stack already strips directories server-side, but
// the handler must not trust that), never . or .., and must carry a
// loader-visible extension. It returns the file type for validation.
func sanitizeAgentUploadName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || len(name) > maxUploadFilenameLen ||
		strings.HasPrefix(name, ".") || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid filename")
	}
	if filepath.Base(name) != name ||
		strings.Contains(name, "/") || strings.Contains(name, "\\") ||
		strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("invalid filename")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("invalid filename")
		}
	}
	fileType, ok := allowedAgentUploadExt(name)
	if !ok {
		return "", fmt.Errorf("unsupported file extension")
	}
	return fileType, nil
}

// Handler to upload an agent
func uploadAgentHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		handleErrorAndRespond(w, errors.New("Invalid request method"), nil, "Invalid request method", http.StatusMethodNotAllowed, http.StatusOK)
		return
	}
	if !requireEventScopeRequest(w, r, "events:*") {
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxAgentUploadBytes+uploadMultipartSlack)
	file, header, err := r.FormFile("agent")
	if err != nil {
		if isUploadTooLarge(err) {
			handleErrorAndRespond(w, err, nil, "Agent manifest exceeds size limit", http.StatusRequestEntityTooLarge, http.StatusOK)
		} else {
			handleErrorAndRespond(w, err, nil, "Failed to read file", http.StatusBadRequest, http.StatusOK)
		}
		return
	}
	defer file.Close() //nolint:errcheck // Don't lint for error not checked, this is a defer statement

	// Filename must be a bare loader-visible manifest name.
	fileType, err := sanitizeAgentUploadName(header.Filename)
	if err != nil {
		if strings.Contains(err.Error(), "extension") {
			handleErrorAndRespond(w, err, nil, "Agent manifest must use .yaml, .yml, or .json", http.StatusUnsupportedMediaType, http.StatusOK)
		} else {
			handleErrorAndRespond(w, err, nil, "Invalid filename", http.StatusBadRequest, http.StatusOK)
		}
		return
	}

	data, err := io.ReadAll(io.LimitReader(file, maxAgentUploadBytes+1))
	if err != nil {
		handleErrorAndRespond(w, err, nil, "Failed to read file", http.StatusInternalServerError, http.StatusOK)
		return
	}
	if len(data) > maxAgentUploadBytes {
		handleErrorAndRespond(w, errors.New("Agent manifest exceeds size limit"), nil, "Agent manifest exceeds size limit", http.StatusRequestEntityTooLarge, http.StatusOK)
		return
	}

	// Same environment interpolation the startup loader applies, before
	// validation, so upload-time checks see what a restart will load.
	interpolated := cmn.InterpolateEnvVars(string(data))

	if agt.AgentsRegistry == nil {
		handleErrorAndRespond(w, errors.New("Agent registry unavailable"), nil, "Failed to register agent", http.StatusInternalServerError, http.StatusOK)
		return
	}

	// Always-strict validation, with the live registry so cross-agent
	// Decision targets resolve exactly as they will at runtime.
	if err := agt.ValidateAgentConfig([]byte(interpolated), fileType, agt.ValidationModeStrict, agt.AgentsRegistry.Registry()); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s rejected by strict validation", header.Filename)
		handleErrorAndRespond(w, err, nil, "Invalid agent configuration", http.StatusBadRequest, http.StatusOK)
		return
	}

	// Same decode plus normalization the startup loader uses. A manifest
	// that validates but cannot normalize (e.g. identity/name mismatch) is
	// a client error: reject before anything is written.
	agentConfig := agt.NewJobConfig()
	if err := yaml.Unmarshal([]byte(interpolated), agentConfig); err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s could not be parsed", header.Filename)
		handleErrorAndRespond(w, err, nil, "Failed to parse agent configuration", http.StatusBadRequest, http.StatusOK)
		return
	}
	def, err := agentConfig.NormalizeToAgentDefinition(agt.AgentSourceMetadata{Location: "upload:" + header.Filename})
	if err != nil {
		cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s rejected by normalization", header.Filename)
		handleErrorAndRespond(w, err, nil, "Invalid agent configuration", http.StatusBadRequest, http.StatusOK)
		return
	}
	cmn.DebugMsg(cmn.DbgLvlDebug, "Agent upload %s normalized as agent %s", header.Filename, def.Identity.AgentID)

	// Deterministic duplicates: an already-registered id or name is a
	// conflict before anything touches the disk, so the original file is
	// never clobbered by a rejected re-upload.
	if reg := agt.AgentsRegistry.Registry(); reg != nil {
		if _, exists := reg.GetByID(def.Identity.AgentID); exists {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s conflicts: duplicate agent_id %s", header.Filename, def.Identity.AgentID)
			handleErrorAndRespond(w, fmt.Errorf("duplicate agent_id: %s", def.Identity.AgentID), nil, "Agent already registered", http.StatusConflict, http.StatusOK)
			return
		}
		if _, exists := reg.GetByName(def.Identity.Name); exists {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s conflicts: duplicate agent name %s", header.Filename, def.Identity.Name)
			handleErrorAndRespond(w, fmt.Errorf("duplicate agent name: %s", def.Identity.Name), nil, "Agent already registered", http.StatusConflict, http.StatusOK)
			return
		}
	}

	// Atomic durable write: temp file in the destination directory, then an
	// atomic no-replace hard link. No partial file is ever visible under the
	// final name and an existing destination is never overwritten.
	uploadMu.Lock()
	defer uploadMu.Unlock()
	// Re-check duplicate registration under the upload lock.
	if reg := agt.AgentsRegistry.Registry(); reg != nil {
		if _, exists := reg.GetByID(def.Identity.AgentID); exists {
			uploadErrorMessage(w, http.StatusConflict, "Agent already registered")
			return
		}
		if _, exists := reg.GetByName(def.Identity.Name); exists {
			uploadErrorMessage(w, http.StatusConflict, "Agent already registered")
			return
		}
	}
	filename, err := installUploadFile(agentsUploadDir, header.Filename, []byte(interpolated))
	if err != nil {
		if errors.Is(err, errUploadCollision) {
			uploadErrorMessage(w, http.StatusConflict, "Agent already exists")
			return
		}
		if errors.Is(err, errUploadUnsafePath) {
			uploadErrorMessage(w, http.StatusBadRequest, "Invalid upload destination")
			return
		}
		cmn.DebugMsg(cmn.DbgLvlError, "Agent upload %s save failed: %v", header.Filename, err)
		uploadErrorMessage(w, http.StatusInternalServerError, "Failed to save file")
		return
	}

	// Live registration through the same normalizer; on failure roll the
	// file back so disk and registry cannot diverge. Duplicate ids/names
	// are deterministic conflicts, not silent overwrites.
	if err := agt.AgentsRegistry.RegisterAgentE(agentConfig); err != nil {
		_ = os.Remove(filename) // #nosec G703 -- filename is a validated upload path under agentsUploadDir
		if strings.Contains(strings.ToLower(err.Error()), "duplicate") {
			cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s conflicts: %v", header.Filename, err)
			uploadErrorMessage(w, http.StatusConflict, "Agent already registered")
		} else {
			uploadErrorMessage(w, http.StatusInternalServerError, "Failed to register agent")
		}
		return
	}

	// Best-effort announcement only: the upload is committed at this point.
	event := cdb.Event{
		Type:      "new_agent",
		ExpiresAt: time.Now().Add(2 * time.Minute).Format(time.RFC3339),
		Details: map[string]interface{}{
			"filename": header.Filename,
			"type":     "agent",
		},
	}
	if err := announceAgentUpload(event); err != nil {
		// Filename only: never log manifest content or backend details (may carry credentials).
		cmn.DebugMsg(cmn.DbgLvlWarn, "Agent upload %s committed but announcement failed", header.Filename)
	}

	cmn.DebugMsg(cmn.DbgLvlInfo, "Agent upload %s accepted (%d bytes)", header.Filename, len(data))
	response := cmn.StdAPISuccess{
		OpCode:  201,
		Message: "Agent uploaded and registered successfully",
	}

	handleErrorAndRespond(w, nil, response, "", http.StatusInternalServerError, http.StatusCreated)
}

// --------------------------------------------
// Handle Prometheus Push Gateway integration
// --------------------------------------------

// Prometheus Metrics for Events Manager
var (
	mEventsTotalReceived = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "crowler_events_total_received",
			Help: "Total number of events received, from DB or API",
		},
		[]string{"engine"},
	)

	mEventsTotalProcessed = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "crowler_events_total_processed",
			Help: "Total number of events fully processed",
		},
		[]string{"engine"},
	)

	mEventsTotalInternal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "crowler_events_total_internal",
			Help: "Total events processed as internal events",
		},
		[]string{"engine"},
	)

	mEventsTotalExternal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "crowler_events_total_external",
			Help: "Total events processed by plugins or agents",
		},
		[]string{"engine"},
	)

	mEventsTotalErrors = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "crowler_events_total_errors",
			Help: "Total number of errors while processing events",
		},
		[]string{"engine"},
	)

	mEventsTotalDropped = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "crowler_events_total_dropped",
			Help: "Events dropped because queues were full",
		},
		[]string{"engine"},
	)

	mQueueJobLength = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_events_queue_jobs",
			Help: "Current number of items in jobQueue",
		},
		[]string{"engine"},
	)

	mQueueAPILength = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_events_queue_api_create",
			Help: "Current number of accepted API create requests waiting for a DB worker",
		},
		[]string{"engine"},
	)

	mQueueInternalLength = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_events_queue_internal",
			Help: "Current number of items in internalQ",
		},
		[]string{"engine"},
	)

	mQueueExternalLength = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_events_queue_external",
			Help: "Current number of items in externalQ",
		},
		[]string{"engine"},
	)

	mWorkersRunning = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_events_workers_running",
			Help: "Number of workers active",
		},
		[]string{"engine"},
	)

	mSysReady = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "crowler_events_ready_state",
			Help: "System readiness state (0=down,1=starting,2=ready)",
		},
		[]string{"engine"},
	)

	mActiveFleetNodes = prometheus.NewGauge(
		prometheus.GaugeOpts{
			Name: "crowler_active_fleet_nodes",
			Help: "Number of nodes that responded to the latest heartbeat",
		},
	)
)

func registerMetrics() {
	prometheus.MustRegister(
		mEventsTotalReceived,
		mEventsTotalProcessed,
		mEventsTotalInternal,
		mEventsTotalExternal,
		mEventsTotalErrors,
		mEventsTotalDropped,
		mQueueJobLength,
		mQueueAPILength,
		mQueueInternalLength,
		mQueueExternalLength,
		mWorkersRunning,
		mSysReady,
		mActiveFleetNodes,
	)
	for _, collector := range eventsDBMetrics.Collectors() {
		prometheus.MustRegister(collector)
	}
}

func updateMetrics() {
	if !config.Prometheus.Enabled {
		return
	}

	engine := cmn.GetMicroServiceName()
	labels := prometheus.Labels{"engine": engine}

	// Queue sizes
	mQueueJobLength.With(labels).Set(float64(len(jobQueue)))
	mQueueAPILength.With(labels).Set(float64(len(apiEventQ)))
	mQueueInternalLength.With(labels).Set(float64(len(internalQ)))
	mQueueExternalLength.With(labels).Set(float64(len(externalQ)))

	// Workers running: not exact number but proportional
	mWorkersRunning.With(labels).Set(float64(runtime.NumGoroutine()))

	// Ready state
	mSysReady.With(labels).Set(float64(getSysReady()))
	if stats, err := cdb.ConnectionStats(&dbHandler); err == nil {
		eventsDBMetrics.UpdatePool(stats)
	}

	// Pushgateway
	url := "http://" + config.Prometheus.Host + ":" + strconv.Itoa(config.Prometheus.Port)

	p := push.New(url, "crowler_events").
		Collector(mQueueJobLength).
		Collector(mQueueAPILength).
		Collector(mQueueInternalLength).
		Collector(mQueueExternalLength).
		Collector(mWorkersRunning).
		Collector(mSysReady).
		Collector(mEventsTotalReceived).
		Collector(mEventsTotalProcessed).
		Collector(mEventsTotalInternal).
		Collector(mEventsTotalExternal).
		Collector(mEventsTotalErrors).
		Collector(mEventsTotalDropped).
		Collector(mActiveFleetNodes)
	for _, collector := range eventsDBMetrics.Collectors() {
		p = p.Collector(collector)
	}

	if err := p.Push(); err != nil {
		cmn.DebugMsg(cmn.DbgLvlError, "EventsAPI Prometheus push failed: %v", err)
	}
}
