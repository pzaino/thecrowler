// Copyright 2026 Paolo Fabio Zaino
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"time"

	cfg "github.com/pzaino/thecrowler/v2/pkg/config"
)

const timeSeriesAggregationLockKey = "crowler:timeseries:aggregation"

const timeSeriesAggregationReleaseTimeout = 5 * time.Second

const (
	timeSeriesReplacementMaxAttempts = 3
	timeSeriesReplacementRetryDelay  = 10 * time.Millisecond
	// Each aggregate contributes 48 bind parameters. The maximum 250-row
	// statement uses 12,000 parameters, comfortably below PostgreSQL's 65,535
	// parameter limit and SQLite's 32,766 default.
	timeSeriesAggregateUpsertMaxBatchSize = 250
	timeSeriesSQLiteUpsertBatchSize       = 10
)

func timeSeriesAggregateUpsertBatchSize(dbms string) int {
	// Local SQLite benchmarks show its large-statement parsing cost overtakes
	// round-trip savings above small batches. PostgreSQL benefits from amortizing
	// client/server round trips and remains well inside its parameter limit.
	if dbms == DBSQLiteStr {
		return timeSeriesSQLiteUpsertBatchSize
	}
	return timeSeriesAggregateUpsertMaxBatchSize
}

var (
	// ErrTimeSeriesAggregationRunning indicates that another worker owns the aggregation lease.
	ErrTimeSeriesAggregationRunning = errors.New("time-series aggregation already running")
	// ErrTimeSeriesAggregationIncompleteHistory refuses an explicit aggregate
	// rebuild whose range precedes raw history that scheduled retention may have
	// physically deleted.
	ErrTimeSeriesAggregationIncompleteHistory = errors.New("time-series aggregation range precedes retained raw history")
	timeSeriesAggregationMutex                sync.Mutex
)

// TimeSeriesRange is a half-open UTC interval [Start, End).
type TimeSeriesRange struct {
	Start time.Time
	End   time.Time
}

// TimeSeriesAggregationOptions bounds one incremental or explicit range run.
type TimeSeriesAggregationOptions struct {
	Range       *TimeSeriesRange
	Overlap     time.Duration
	BatchSize   int
	MaxBatches  int
	MaxDuration time.Duration
	Now         time.Time
	RunKey      string
}

// TimeSeriesAggregationResult reports deterministic work performed by a run.
type TimeSeriesAggregationResult struct {
	Range                 TimeSeriesRange
	ObservationsProcessed int
	AggregatesReplaced    int
	BatchesProcessed      int
	WindowsProcessed      int
	MetricsSkipped        int
	Checkpoint            time.Time
	BudgetExhausted       bool
}

// TimeSeriesRetentionOptions configures bounded raw and aggregate pruning.
// RawRetention/AggregateRetention are fixed-duration fallbacks used by legacy
// callers. RawWindow/AggregateWindow take precedence when Specified, allowing
// calendar months and years as well as explicit "keep forever".
type TimeSeriesRetentionOptions struct {
	Now                time.Time
	RawRetention       time.Duration
	AggregateRetention time.Duration
	RawWindow          cfg.TimeSeriesRetentionWindow
	AggregateWindow    cfg.TimeSeriesRetentionWindow
	BatchSize          int
	MaxBatches         int
	MaxDuration        time.Duration
	DryRun             bool
	// RequireAggregationCheckpoint prevents raw deletion before the durable
	// aggregation checkpoint has advanced past the candidate rows. Scheduled
	// retention enables this whenever aggregation is enabled.
	RequireAggregationCheckpoint bool
	// AggregationOverlap is the late-data window rewound by incremental
	// aggregation. Retention keeps raw observations at least this far behind the
	// checkpoint so the overlap can still be recomputed without losing rows.
	AggregationOverlap time.Duration
}

// TimeSeriesRetentionResult reports candidate and deleted rows without deleting metric definitions.
type TimeSeriesRetentionResult struct {
	RawCandidates       int64
	AggregateCandidates int64
	RawDeleted          int64
	AggregatesDeleted   int64
	BatchesProcessed    int
	MetricsProcessed    int
	MetricsSkipped      int
	WatermarksUpdated   int
	BudgetExhausted     bool
	// SkipReasons contains bounded machine-readable reason codes, never
	// metric content or SQL errors.
	SkipReasons []string
}

type timeSeriesAggregateAccumulator struct {
	aggregate TimeSeriesAggregate
	values    []float64
	distinct  map[string]struct{}
	firstTime time.Time
	lastTime  time.Time
}

// timeSeriesAggregationCursor is private to the aggregation scanner. Public
// observation queries intentionally retain their offset-based API, while the
// scanner uses the selected metric clock plus the immutable primary key to
// make page boundaries deterministic.
type timeSeriesAggregationCursor struct {
	timestamp     time.Time
	observationID uint64
	valid         bool
}

func timeSeriesAggregationTimeColumn(basis cfg.TimeSeriesTimeBasis) (string, error) {
	switch basis {
	case "", cfg.TimeSeriesTimeObservedAt:
		return "observed_at", nil
	case cfg.TimeSeriesTimeEventAt:
		return "effective_at", nil
	case cfg.TimeSeriesTimeSourceTimestamp:
		return "source_updated_at", nil
	default:
		return "", fmt.Errorf("unsupported time-series time basis %q", basis)
	}
}

// queryTimeSeriesAggregationPage reads one keyset page. It deliberately does
// not reuse QueryTimeSeriesObservationsContext: that function is a public,
// offset-paginated query ordered by observed_at for backwards compatibility.
func queryTimeSeriesAggregationPage(ctx context.Context, db *Handler, dbms string, metricID uint64, basis cfg.TimeSeriesTimeBasis, scanRange TimeSeriesRange, cursor timeSeriesAggregationCursor, limit int) (TimeSeriesObservationQueryResult, error) {
	column, err := timeSeriesAggregationTimeColumn(basis)
	if err != nil {
		return TimeSeriesObservationQueryResult{}, err
	}
	filter := TimeSeriesQueryFilter{MetricID: &metricID, Start: &scanRange.Start, End: &scanRange.End, TimeBasis: basis}
	conditions, args, p, err := buildTimeSeriesQueryConditions(dbms, filter, "o")
	if err != nil {
		return TimeSeriesObservationQueryResult{}, err
	}
	if cursor.valid {
		later := p.Next()
		equal := p.Next()
		id := p.Next()
		conditions = append(conditions, "(o."+column+" > "+later+" OR (o."+column+" = "+equal+" AND o.observation_id > "+id+"))")
		args = append(args, cursor.timestamp.UTC(), cursor.timestamp.UTC(), cursor.observationID)
	}
	query := `SELECT ` + prefixColumns(timeSeriesObservationColumns, "o") +
		` FROM TimeSeriesObservations o WHERE ` + strings.Join(conditions, " AND ") +
		` ORDER BY o.` + column + ` ASC, o.observation_id ASC LIMIT ` + p.Next()
	args = append(args, limit+1)

	rows, err := (*db).QueryContext(ctx, query, args...)
	if err != nil {
		return TimeSeriesObservationQueryResult{}, fmt.Errorf("query time-series aggregation page: %w", err)
	}
	defer rows.Close()
	observations := make([]TimeSeriesObservation, 0, limit+1)
	for rows.Next() {
		observation, scanErr := scanTimeSeriesObservation(rows.Scan)
		if scanErr != nil {
			return TimeSeriesObservationQueryResult{}, scanErr
		}
		observations = append(observations, *observation)
	}
	if err = rows.Err(); err != nil {
		return TimeSeriesObservationQueryResult{}, err
	}
	hasMore := len(observations) > limit
	if hasMore {
		observations = observations[:limit]
	}
	return TimeSeriesObservationQueryResult{Observations: observations, Count: len(observations), HasMore: hasMore}, nil
}

// timeSeriesAggregationLease owns the dedicated PostgreSQL session on which
// the advisory lock was acquired. PostgreSQL session locks must be released on
// that exact connection.
type timeSeriesAggregationLease struct {
	conn   *sql.Conn
	key    string
	keys   []string
	unlock func(context.Context, string) (bool, error)
	close  func() error
}

func acquireTimeSeriesAggregationLease(ctx context.Context, db *Handler, dbms string) (*timeSeriesAggregationLease, error) {
	lease := &timeSeriesAggregationLease{key: timeSeriesAggregationLockKey}
	switch dbms {
	case DBSQLiteStr:
		// SQLite aggregation is serialized only by timeSeriesAggregationMutex.
		// This no-op lease does not coordinate aggregation across processes.
		return lease, nil
	case DBPostgresStr:
		// PostgreSQL advisory locks belong to a session, so retain one
		// dedicated connection for the entire aggregation invocation.
	default:
		return nil, fmt.Errorf("unsupported database type for time-series aggregation lease: %s", dbms)
	}

	provider, ok := (*db).(DedicatedConnectionProvider)
	if !ok {
		return nil, fmt.Errorf("acquire aggregation lease: PostgreSQL handler does not provide dedicated connections")
	}

	conn, err := provider.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("reserve aggregation lease connection: %w", err)
	}
	lease.conn = conn
	lease.unlock = func(ctx context.Context, key string) (bool, error) {
		var unlocked bool
		err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, key).Scan(&unlocked)
		return unlocked, err
	}
	lease.close = conn.Close

	var acquired bool
	err = conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, lease.key).Scan(&acquired)
	if err != nil {
		closeErr := conn.Close()
		if closeErr != nil {
			return nil, errors.Join(err, fmt.Errorf("close aggregation lease connection: %w", closeErr))
		}
		return nil, err
	}
	if !acquired {
		closeErr := conn.Close()
		if closeErr != nil {
			return nil, errors.Join(ErrTimeSeriesAggregationRunning, fmt.Errorf("close aggregation lease connection: %w", closeErr))
		}
		return nil, ErrTimeSeriesAggregationRunning
	}

	return lease, nil
}

func (lease *timeSeriesAggregationLease) release() error {
	if lease == nil || (lease.conn == nil && lease.unlock == nil && lease.close == nil) {
		return nil
	}

	releaseCtx, cancel := context.WithTimeout(context.Background(), timeSeriesAggregationReleaseTimeout)
	defer cancel()

	var unlockErr error
	keys := lease.keys
	if len(keys) == 0 && lease.key != "" {
		keys = []string{lease.key}
	}
	for _, key := range keys {
		unlocked, err := lease.unlock(releaseCtx, key)
		if err != nil {
			unlockErr = errors.Join(unlockErr, fmt.Errorf("unlock %q: %w", key, err))
			continue
		}
		if !unlocked {
			unlockErr = errors.Join(unlockErr, fmt.Errorf("time-series maintenance advisory lock %q was not owned by the retained connection", key))
		}
	}
	if unlockErr != nil {
		unlockErr = fmt.Errorf("release time-series maintenance lease: %w", unlockErr)
	}

	var closeErr error
	if lease.close != nil {
		closeErr = lease.close()
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("close time-series maintenance lease connection: %w", closeErr)
	}
	return errors.Join(unlockErr, closeErr)
}

func releaseTimeSeriesAggregationLease(lease *timeSeriesAggregationLease, primaryErr error) error {
	return errors.Join(primaryErr, lease.release())
}

// AggregateTimeSeriesRange recomputes complete buckets intersecting an explicit range.
// Existing rows in those buckets are replaced in one transaction, which also repairs
// groups whose entity or other scope assignment changed after their first aggregation.
func AggregateTimeSeriesRange(ctx context.Context, db *Handler, affected TimeSeriesRange, options TimeSeriesAggregationOptions) (TimeSeriesAggregationResult, error) {
	options.Range = &affected
	return RunTimeSeriesAggregation(ctx, db, options)
}

// ReaggregateTimeSeriesBackfill accepts the affected range emitted by delayed
// entity assignment backfill. AffectedEnd is inclusive in the backfill result,
// so it is converted to this service's half-open range.
func ReaggregateTimeSeriesBackfill(ctx context.Context, db *Handler, backfill EntityObservationBackfillResult, options TimeSeriesAggregationOptions) (TimeSeriesAggregationResult, error) {
	if backfill.AffectedStart == nil || backfill.AffectedEnd == nil {
		return TimeSeriesAggregationResult{}, nil
	}
	return AggregateTimeSeriesRange(ctx, db, TimeSeriesRange{Start: backfill.AffectedStart.UTC(), End: backfill.AffectedEnd.UTC().Add(time.Nanosecond)}, options)
}

// RunTimeSeriesAggregation performs a bounded incremental run. When Range is nil,
// the durable checkpoint minus Overlap is used so delayed observations update existing buckets.
func RunTimeSeriesAggregation(
	ctx context.Context,
	db *Handler,
	options TimeSeriesAggregationOptions,
) (result TimeSeriesAggregationResult, err error) {
	dbms, err := validateTimeSeriesDB(db)
	if err != nil {
		return result, err
	}

	if ctx == nil {
		ctx = context.Background()
	}

	if options.Now.IsZero() {
		options.Now = time.Now().UTC()
	}
	options.Now = options.Now.UTC()

	if options.BatchSize <= 0 {
		options.BatchSize = 1000
	}
	if options.MaxBatches <= 0 {
		options.MaxBatches = 10
	}
	if options.RunKey == "" {
		options.RunKey = "timeseries-aggregation"
	}
	runStarted := time.Now()

	timeSeriesAggregationMutex.Lock()
	lease, err := acquireTimeSeriesAggregationLease(ctx, db, dbms)
	if err != nil {
		timeSeriesAggregationMutex.Unlock()
		return result, err
	}
	defer func() {
		defer timeSeriesAggregationMutex.Unlock()
		err = releaseTimeSeriesAggregationLease(lease, err)
	}()

	metrics, err := ListTimeSeriesMetrics(
		db,
		TimeSeriesMetricFilter{
			Enabled:    boolPointer(true),
			Pagination: TimeSeriesPagination{Limit: 100000},
		},
	)
	if err != nil {
		return result, fmt.Errorf("list aggregation metrics: %w", err)
	}

	// Explicit rebuilds remain atomic. Their observation budget is per metric,
	// never shared across metrics.
	if options.Range != nil {
		affected := TimeSeriesRange{
			Start: options.Range.Start.UTC(),
			End:   options.Range.End.UTC(),
		}

		if affected.Start.IsZero() || !affected.Start.Before(affected.End) {
			return result, fmt.Errorf(
				"time-series aggregation range must satisfy start < end",
			)
		}

		filtered, skipped, eligible, keptEligible, filterErr := filterTimeSeriesMetricsForRetainedHistory(ctx, db, metrics, affected)
		if filterErr != nil {
			return result, filterErr
		}
		result.MetricsSkipped = skipped
		if eligible > 0 && keptEligible == 0 {
			err = fmt.Errorf("%w: every eligible metric range begins before its retention watermark", ErrTimeSeriesAggregationIncompleteHistory)
			// This is a validation refusal, not an operational failure. Do not
			// overwrite the caller's durable aggregation checkpoint with a NULL
			// failed-run row.
			return result, err
		}
		metrics = filtered

		windowResult, windowErr := aggregateTimeSeriesWindow(
			ctx,
			db,
			dbms,
			metrics,
			affected,
			options.BatchSize,
			options.BatchSize*options.MaxBatches,
			options.RunKey,
			affected.End,
		)
		windowResult.MetricsSkipped = skipped
		result = windowResult
		err = windowErr
		if err != nil {
			if stateErr := recordTimeSeriesAggregationFailure(
				db,
				dbms,
				options.RunKey,
				affected,
				time.Time{},
				err,
			); stateErr != nil {
				return result, fmt.Errorf(
					"%w; persist aggregation failure: %v",
					err,
					stateErr,
				)
			}
			return result, err
		}

		result.WindowsProcessed = 1
		return result, nil
	}

	checkpoint, err := timeSeriesAggregationCheckpointContext(ctx, db, options.RunKey)
	if err != nil {
		return result, err
	}

	if checkpoint.IsZero() {
		checkpoint, err = earliestTimeSeriesObservation(db)
		if err != nil {
			return result, err
		}
	}

	if checkpoint.IsZero() {
		result.Checkpoint = options.Now
		result.Range = TimeSeriesRange{
			Start: options.Now,
			End:   options.Now,
		}
		return result, nil
	}

	checkpoint = checkpoint.UTC()

	if !checkpoint.Before(options.Now) {
		result.Checkpoint = checkpoint
		result.Range = TimeSeriesRange{
			Start: checkpoint,
			End:   checkpoint,
		}
		return result, nil
	}

	// Apply late-data overlap once for the invocation. Subsequent catch-up
	// windows are contiguous and already belong to the same invocation.
	initialStart := checkpoint.Add(-options.Overlap)

	result.Range = TimeSeriesRange{
		Start: initialStart,
		End:   checkpoint,
	}
	result.Checkpoint = checkpoint

	for window := 0; checkpoint.Before(options.Now); window++ {

		windowEnd, boundaryErr := nextTimeSeriesAggregationWindowEnd(
			checkpoint,
			options.Now,
			metrics,
		)
		if boundaryErr != nil {
			return result, boundaryErr
		}

		if !checkpoint.Before(windowEnd) {
			return result, fmt.Errorf(
				"time-series aggregation window did not advance checkpoint %s",
				checkpoint.Format(time.RFC3339Nano),
			)
		}

		windowStart := checkpoint
		if window == 0 {
			windowStart = initialStart
		}

		affected := TimeSeriesRange{
			Start: windowStart,
			End:   windowEnd,
		}

		// Retention may have advanced a metric's watermark past the incremental
		// checkpoint (for example while aggregation was disabled). Never replace
		// a bucket whose raw history is incomplete; skip that metric for this
		// window and let the next window start at the safe boundary.
		windowMetrics, skippedMetrics, eligibleMetrics, safeMetrics, filterErr := filterTimeSeriesMetricsForRetainedHistory(ctx, db, metrics, affected)
		if filterErr != nil {
			return result, filterErr
		}
		if eligibleMetrics > 0 && safeMetrics == 0 {
			// All aggregate-eligible metrics are blocked. Advancing the checkpoint
			// without deleting anything keeps existing aggregate rows intact. A
			// bucket that straddles a watermark is not partially rebuilt; its
			// retained suffix remains available through raw queries while the next
			// bucket boundary resumes normal aggregation.
			timeSeriesAggregationSkippedWindows.Inc()
		}
		metricsForWindow := windowMetrics

		// Incremental aggregation deliberately has no observation-count cutoff.
		// The unit of atomic progress is the complete bucket-safe time window.
		partial, aggregateErr := aggregateTimeSeriesWindow(
			ctx,
			db,
			dbms,
			metricsForWindow,
			affected,
			options.BatchSize,
			0,
			options.RunKey,
			windowEnd,
		)
		partial.MetricsSkipped += skippedMetrics
		if aggregateErr != nil {
			if stateErr := recordTimeSeriesAggregationFailure(
				db,
				dbms,
				options.RunKey,
				affected,
				checkpoint,
				aggregateErr,
			); stateErr != nil {
				return result, fmt.Errorf(
					"%w; persist aggregation failure: %v",
					aggregateErr,
					stateErr,
				)
			}
			return result, aggregateErr
		}

		result.ObservationsProcessed += partial.ObservationsProcessed
		result.AggregatesReplaced += partial.AggregatesReplaced
		result.BatchesProcessed += partial.BatchesProcessed
		result.MetricsSkipped += partial.MetricsSkipped
		result.WindowsProcessed++

		checkpoint = windowEnd
		result.Checkpoint = checkpoint
		result.Range.End = checkpoint

		// Budgets are observed only after replaceTimeSeriesAggregates has atomically
		// published the entire affected window and its durable checkpoint. A large
		// window may therefore exceed either soft budget, but is never partially
		// materialized and the next invocation resumes at this checkpoint.
		batchBudgetReached := result.BatchesProcessed >= options.MaxBatches
		durationBudgetReached := options.MaxDuration > 0 && time.Since(runStarted) >= options.MaxDuration
		if checkpoint.Before(options.Now) && (batchBudgetReached || durationBudgetReached) {
			result.BudgetExhausted = true
			reason := "batches"
			if durationBudgetReached {
				reason = "duration"
			}
			timeSeriesAggregationBudgetStops.WithLabelValues(reason).Inc()
			break
		}
	}

	return result, nil
}

// filterTimeSeriesMetricsForRetainedHistory omits metrics whose requested
// explicit range begins before raw observations may have been physically
// deleted by retention. Replacing those aggregates from partial history would
// silently corrupt previously materialized buckets, so they are left untouched.
func filterTimeSeriesMetricsForRetainedHistory(ctx context.Context, db *Handler, metrics []TimeSeriesMetric, affected TimeSeriesRange) ([]TimeSeriesMetric, int, int, int, error) {
	dbms, err := validateTimeSeriesDB(db)
	if err != nil {
		return nil, 0, 0, 0, err
	}
	eligible := 0
	for i := range metrics {
		if metrics[i].Bucket != cfg.TimeSeriesBucketNone {
			eligible++
		}
	}
	p := newInformationSeedPlaceholders(dbms)
	var watermarkProbe int
	err = (*db).QueryRowContext(ctx, `SELECT 1 FROM TimeSeriesAggregationRuns WHERE run_key LIKE `+p.Next()+` LIMIT 1`, timeSeriesRetentionRunKeyPrefix+"%").Scan(&watermarkProbe)
	if errors.Is(err, sql.ErrNoRows) {
		return metrics, 0, eligible, eligible, nil
	}
	if err != nil {
		return nil, 0, eligible, 0, fmt.Errorf("probe time-series retention watermarks: %w", err)
	}
	filtered := make([]TimeSeriesMetric, 0, len(metrics))
	skipped := 0
	keptEligible := 0
	for i := range metrics {
		metric := metrics[i]
		if metric.Bucket == cfg.TimeSeriesBucketNone {
			filtered = append(filtered, metric)
			continue
		}
		watermark, watermarkErr := timeSeriesRetentionWatermark(ctx, db, metric.ID)
		if watermarkErr != nil {
			return nil, skipped, eligible, keptEligible, watermarkErr
		}
		bucketStart, _, boundsErr := TimeSeriesBucketBounds(affected.Start, metric.Bucket)
		if boundsErr != nil {
			return nil, skipped, eligible, keptEligible, boundsErr
		}
		if !watermark.IsZero() && bucketStart.Before(watermark) {
			skipped++
			timeSeriesAggregationSkippedMetrics.WithLabelValues("retention_watermark").Inc()
			continue
		}
		filtered = append(filtered, metric)
		keptEligible++
	}
	return filtered, skipped, eligible, keptEligible, nil
}

func nextTimeSeriesAggregationWindowEnd(
	checkpoint time.Time,
	now time.Time,
	metrics []TimeSeriesMetric,
) (time.Time, error) {
	checkpoint = checkpoint.UTC()
	end := now.UTC()

	for i := range metrics {
		metric := metrics[i]

		if metric.Bucket == cfg.TimeSeriesBucketNone {
			continue
		}

		_, bucketEnd, err := TimeSeriesBucketBounds(
			checkpoint,
			metric.Bucket,
		)
		if err != nil {
			return time.Time{}, fmt.Errorf(
				"resolve aggregation boundary for metric %d: %w",
				metric.ID,
				err,
			)
		}

		if bucketEnd.After(checkpoint) && bucketEnd.Before(end) {
			end = bucketEnd
		}
	}

	return end, nil
}

func aggregateTimeSeriesWindow(
	ctx context.Context,
	db *Handler,
	dbms string,
	metrics []TimeSeriesMetric,
	affected TimeSeriesRange,
	batchSize int,
	metricBudget int,
	runKey string,
	checkpoint time.Time,
) (result TimeSeriesAggregationResult, err error) {
	result.Range = affected

	aggregates := make(map[string]*timeSeriesAggregateAccumulator)
	metricRanges := make(map[uint64]TimeSeriesRange)

	for i := range metrics {
		metric := metrics[i]

		if metric.Bucket == cfg.TimeSeriesBucketNone {
			continue
		}

		start, _, boundsErr := TimeSeriesBucketBounds(
			affected.Start,
			metric.Bucket,
		)
		if boundsErr != nil {
			return result, boundsErr
		}

		_, end, boundsErr := TimeSeriesBucketBounds(
			affected.End.Add(-time.Nanosecond),
			metric.Bucket,
		)
		if boundsErr != nil {
			return result, boundsErr
		}

		metricRange := TimeSeriesRange{
			Start: start,
			End:   end,
		}
		metricRanges[metric.ID] = metricRange

		cursor := timeSeriesAggregationCursor{}
		remaining := metricBudget

		for {
			limit := batchSize

			if metricBudget > 0 && remaining < limit {
				limit = remaining
			}

			if limit <= 0 {
				return result, fmt.Errorf(
					"time-series aggregation batch budget exhausted "+
						"before metric %d range was complete",
					metric.ID,
				)
			}

			page, queryErr := queryTimeSeriesAggregationPage(ctx, db, dbms, metric.ID, metric.TimeBasis, metricRange, cursor, limit)
			if queryErr != nil {
				return result, fmt.Errorf(
					"query observations for metric %d: %w",
					metric.ID,
					queryErr,
				)
			}
			timeSeriesAggregationRowsScanned.Add(float64(page.Count))

			for j := range page.Observations {
				observation := page.Observations[j]

				basis, ok := timeSeriesObservationBasis(
					observation,
					metric.TimeBasis,
				)
				if !ok ||
					basis.Before(metricRange.Start) ||
					!basis.Before(metricRange.End) {
					continue
				}

				if aggregateErr := addTimeSeriesObservation(
					aggregates,
					metric,
					observation,
					basis,
				); aggregateErr != nil {
					return result, aggregateErr
				}

				result.ObservationsProcessed++
			}

			// Do not publish a continuation point until every row in the page
			// has been incorporated successfully.
			if page.Count > 0 {
				last := page.Observations[page.Count-1]
				basisTime, ok := timeSeriesObservationBasis(last, metric.TimeBasis)
				if !ok {
					return result, fmt.Errorf("metric %d aggregation page ended with an invalid %s timestamp", metric.ID, metric.TimeBasis)
				}
				cursor = timeSeriesAggregationCursor{timestamp: basisTime, observationID: last.ID, valid: true}
			}

			result.BatchesProcessed++

			if metricBudget > 0 {
				remaining -= page.Count
			}

			if !page.HasMore || page.Count == 0 {
				break
			}

			if metricBudget > 0 && remaining <= 0 {
				return result, fmt.Errorf(
					"time-series aggregation batch budget exhausted "+
						"before metric %d range was complete",
					metric.ID,
				)
			}

		}
	}

	computed := make([]TimeSeriesAggregate, 0, len(aggregates))

	for _, accumulator := range aggregates {
		finalizeTimeSeriesAggregate(accumulator)
		computed = append(computed, accumulator.aggregate)
	}

	sort.Slice(computed, func(i, j int) bool {
		return computed[i].AggregateHash < computed[j].AggregateHash
	})

	result.AggregatesReplaced = len(computed)
	result.Checkpoint = checkpoint.UTC()
	if err = replaceTimeSeriesAggregates(ctx, db, dbms, metricRanges, computed, runKey, affected, result.Checkpoint); err != nil {
		return result, err
	}
	timeSeriesAggregationWindowsCompleted.Inc()

	return result, nil
}

// replaceTimeSeriesAggregates retries the whole delete/insert/checkpoint unit.
// Although the aggregation lease excludes other aggregators, crawler writes and
// parent-row changes do not take that lease and can still participate in a
// PostgreSQL deadlock. Restrict retries to PostgreSQL's transaction-retry states;
// constraint violations and all other errors are returned unchanged.
func replaceTimeSeriesAggregates(ctx context.Context, db *Handler, dbms string, metricRanges map[uint64]TimeSeriesRange, computed []TimeSeriesAggregate, runKey string, affected TimeSeriesRange, checkpoint time.Time) error {
	attempts := 1
	if dbms == DBPostgresStr {
		attempts = timeSeriesReplacementMaxAttempts
	}

	return retryPostgresTransaction(ctx, attempts, timeSeriesReplacementRetryDelay, func() error {
		txOptions := &sql.TxOptions{}
		if dbms == DBPostgresStr {
			txOptions.Isolation = sql.LevelReadCommitted
		}
		tx, err := (*db).BeginTx(ctx, txOptions)
		if err != nil {
			return fmt.Errorf("begin aggregation replacement: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		metricIDs := make([]uint64, 0, len(metricRanges))
		for metricID := range metricRanges {
			metricIDs = append(metricIDs, metricID)
		}
		sort.Slice(metricIDs, func(i, j int) bool { return metricIDs[i] < metricIDs[j] })
		for _, metricID := range metricIDs {
			metricRange := metricRanges[metricID]
			p := newInformationSeedPlaceholders(dbms)
			if _, err = tx.ExecContext(ctx, `DELETE FROM TimeSeriesAggregates
				 WHERE metric_id = `+p.Next()+`
				   AND bucket_start < `+p.Next()+`
				   AND bucket_end > `+p.Next(), metricID, metricRange.End, metricRange.Start); err != nil {
				return fmt.Errorf("delete affected aggregates: %w", err)
			}
		}

		upsertBatchSize := timeSeriesAggregateUpsertBatchSize(dbms)
		for start := 0; start < len(computed); start += upsertBatchSize {
			end := min(start+upsertBatchSize, len(computed))
			query, args, buildErr := buildTimeSeriesAggregateBatchUpsert(dbms, computed[start:end])
			if buildErr != nil {
				return buildErr
			}
			if _, err = tx.ExecContext(ctx, query, args...); err != nil {
				return fmt.Errorf("replace aggregates %s through %s: %w", computed[start].AggregateHash, computed[end-1].AggregateHash, err)
			}
		}

		if err = recordTimeSeriesAggregationRun(ctx, tx, dbms, runKey, affected, checkpoint, "completed", ""); err != nil {
			return err
		}
		if err = tx.Commit(); err != nil {
			return fmt.Errorf("commit aggregation replacement: %w", err)
		}
		return nil
	})
}

type sqlStateError interface {
	SQLState() string
}

func retryPostgresTransaction(ctx context.Context, maxAttempts int, delay time.Duration, operation func() error) error {
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := operation()
		if err == nil || attempt == maxAttempts || !isRetryablePostgresTransactionError(err) {
			return err
		}
		timeSeriesAggregationRetries.Inc()
		timer := time.NewTimer(delay * time.Duration(attempt))
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func isRetryablePostgresTransactionError(err error) bool {
	var stateErr sqlStateError
	if !errors.As(err, &stateErr) {
		return false
	}
	state := stateErr.SQLState()
	return state == "40001" || state == "40P01"
}

func recordTimeSeriesAggregationFailure(
	db *Handler,
	dbms string,
	key string,
	affected TimeSeriesRange,
	checkpoint time.Time,
	runErr error,
) error {
	if runErr == nil || errors.Is(runErr, ErrTimeSeriesAggregationRunning) {
		return nil
	}

	var checkpointValue interface{}
	if !checkpoint.IsZero() {
		checkpointValue = checkpoint.UTC()
	}

	p := newInformationSeedPlaceholders(dbms)

	args := []interface{}{
		key,
		"failed",
		checkpointValue,
		affected.Start.UTC(),
		affected.End.UTC(),
		runErr.Error(),
	}

	values := make([]string, len(args))
	for i := range values {
		values[i] = p.Next()
	}

	query := `
		INSERT INTO TimeSeriesAggregationRuns (
			run_key,
			status,
			checkpoint_at,
			range_start,
			range_end,
			last_error
		) VALUES (` + strings.Join(values, ",") + `)`

	if dbms == DBMySQLStr {
		query += `
			ON DUPLICATE KEY UPDATE
				status = VALUES(status),
				range_start = VALUES(range_start),
				range_end = VALUES(range_end),
				last_error = VALUES(last_error),
				last_updated_at = CURRENT_TIMESTAMP`
	} else {
		query += `
			ON CONFLICT (run_key) DO UPDATE SET
				status = excluded.status,
				range_start = excluded.range_start,
				range_end = excluded.range_end,
				last_error = excluded.last_error,
				last_updated_at = CURRENT_TIMESTAMP`
	}

	// Do not reuse the aggregation context here. A timeout/cancellation is
	// precisely one of the failures that must still be recorded.
	stateCtx, cancel := context.WithTimeout(
		context.Background(),
		5*time.Second,
	)
	defer cancel()

	_, err := (*db).ExecContext(stateCtx, query, args...)
	return err
}

func addTimeSeriesObservation(groups map[string]*timeSeriesAggregateAccumulator, metric TimeSeriesMetric, observation TimeSeriesObservation, basis time.Time) error {
	bucketStart, bucketEnd, err := TimeSeriesBucketBounds(basis, metric.Bucket)
	if err != nil {
		return err
	}
	aggregate := TimeSeriesAggregate{MetricID: metric.ID, BucketStart: bucketStart, BucketEnd: bucketEnd, Scope: observation.Scope, Dimensions: observation.Dimensions}
	hash, err := TimeSeriesAggregateHash(aggregate)
	if err != nil {
		return err
	}
	accumulator := groups[hash]
	if accumulator == nil {
		aggregate.AggregateHash = hash
		accumulator = &timeSeriesAggregateAccumulator{aggregate: aggregate, distinct: make(map[string]struct{})}
		groups[hash] = accumulator
	}
	a := &accumulator.aggregate
	a.ValueCount++
	a.OccurrenceTotal += timeSeriesOccurrence(metric.ValueType, observation.Value)
	accumulator.distinct[observation.ValueHash] = struct{}{}
	if observation.IsChanged {
		a.ChangeCount++
	}
	if a.FirstSeenAt == nil || basis.Before(*a.FirstSeenAt) {
		t := basis
		a.FirstSeenAt = &t
	}
	if a.LastSeenAt == nil || basis.After(*a.LastSeenAt) {
		t := basis
		a.LastSeenAt = &t
	}
	if numeric, ok := timeSeriesNumericValue(metric.ValueType, observation.Value); ok {
		accumulator.values = append(accumulator.values, numeric)
		a.NumericCount++
		if a.NumericSum == nil {
			a.NumericSum, a.NumericMin, a.NumericMax = floatPointer(numeric), floatPointer(numeric), floatPointer(numeric)
		} else {
			*a.NumericSum += numeric
			if numeric < *a.NumericMin {
				*a.NumericMin = numeric
			}
			if numeric > *a.NumericMax {
				*a.NumericMax = numeric
			}
		}
	}
	if accumulator.firstTime.IsZero() || basis.Before(accumulator.firstTime) || (basis.Equal(accumulator.firstTime) && observation.ID < dereferenceUint(a.First.ObservationID)) {
		accumulator.firstTime = basis
		a.First = aggregateEdge(observation, basis, metric.ValueType)
	}
	if accumulator.lastTime.IsZero() || basis.After(accumulator.lastTime) || (basis.Equal(accumulator.lastTime) && observation.ID > dereferenceUint(a.Last.ObservationID)) {
		accumulator.lastTime = basis
		a.Last = aggregateEdge(observation, basis, metric.ValueType)
		a.LastValueBoolean = nil
		a.LastValueJSON = nil
		if metric.ValueType == cfg.TimeSeriesValueBoolean && observation.Value.Boolean != nil {
			v := *observation.Value.Boolean
			a.LastValueBoolean = &v
		}
		if metric.ValueType == cfg.TimeSeriesValueJSON && len(observation.Value.JSON) != 0 {
			a.LastValueJSON = append(json.RawMessage(nil), observation.Value.JSON...)
		}
	}
	return nil
}

func finalizeTimeSeriesAggregate(accumulator *timeSeriesAggregateAccumulator) {
	a := &accumulator.aggregate
	a.DistinctValueCount = int64(len(accumulator.distinct))
	if a.NumericCount == 0 {
		return
	}
	average := *a.NumericSum / float64(a.NumericCount)
	a.NumericAverage = &average
	sort.Float64s(accumulator.values)
	a.Percentile50 = floatPointer(TimeSeriesPercentile(accumulator.values, .50))
	a.Percentile75 = floatPointer(TimeSeriesPercentile(accumulator.values, .75))
	a.Percentile90 = floatPointer(TimeSeriesPercentile(accumulator.values, .90))
	a.Percentile95 = floatPointer(TimeSeriesPercentile(accumulator.values, .95))
	a.Percentile99 = floatPointer(TimeSeriesPercentile(accumulator.values, .99))
}

// TimeSeriesPercentile uses the inclusive linear interpolation method:
// rank=(n-1)*p, interpolating between floor(rank) and ceil(rank).
func TimeSeriesPercentile(sortedValues []float64, percentile float64) float64 {
	if len(sortedValues) == 0 || percentile < 0 || percentile > 1 {
		return math.NaN()
	}
	if len(sortedValues) == 1 {
		return sortedValues[0]
	}
	rank := float64(len(sortedValues)-1) * percentile
	lower := int(math.Floor(rank))
	upper := int(math.Ceil(rank))
	if lower == upper {
		return sortedValues[lower]
	}
	weight := rank - float64(lower)
	return sortedValues[lower] + (sortedValues[upper]-sortedValues[lower])*weight
}

func timeSeriesNumericValue(valueType cfg.TimeSeriesValueType, value TimeSeriesValue) (float64, bool) {
	switch valueType {
	case cfg.TimeSeriesValueDecimal, cfg.TimeSeriesValueDuration:
		if value.Numeric != nil {
			return *value.Numeric, true
		}
	case cfg.TimeSeriesValueInteger, cfg.TimeSeriesValueCount:
		if value.Integer != nil {
			return float64(*value.Integer), true
		}
	}
	return 0, false
}

func timeSeriesOccurrence(valueType cfg.TimeSeriesValueType, value TimeSeriesValue) float64 {
	if valueType == cfg.TimeSeriesValueCount {
		if value.Integer != nil {
			return float64(*value.Integer)
		}
		if value.Numeric != nil {
			return *value.Numeric
		}
	}
	return 1
}

func aggregateEdge(observation TimeSeriesObservation, at time.Time, valueType cfg.TimeSeriesValueType) TimeSeriesAggregateEdge {
	edge := TimeSeriesAggregateEdge{ObservationID: timeSeriesUint64Pointer(observation.ID), ObservedAt: timePointer(at), ValueHash: observation.ValueHash}
	if numeric, ok := timeSeriesNumericValue(valueType, observation.Value); ok {
		edge.ValueNumeric = floatPointer(numeric)
	}
	if valueType == cfg.TimeSeriesValueString && observation.Value.Text != nil {
		v := *observation.Value.Text
		edge.ValueText = &v
	}
	return edge
}

func timeSeriesObservationBasis(observation TimeSeriesObservation, basis cfg.TimeSeriesTimeBasis) (time.Time, bool) {
	switch basis {
	case cfg.TimeSeriesTimeObservedAt, "":
		return observation.ObservedAt.UTC(), !observation.ObservedAt.IsZero()
	case cfg.TimeSeriesTimeEventAt:
		if observation.EffectiveAt != nil {
			return observation.EffectiveAt.UTC(), true
		}
	case cfg.TimeSeriesTimeSourceTimestamp:
		if observation.SourceUpdatedAt != nil {
			return observation.SourceUpdatedAt.UTC(), true
		}
	}
	return time.Time{}, false
}

func recordTimeSeriesAggregationRun(ctx context.Context, tx *sql.Tx, dbms, key string, affected TimeSeriesRange, checkpoint time.Time, status, lastError string) error {
	p := newInformationSeedPlaceholders(dbms)
	args := []interface{}{key, status, checkpoint, affected.Start, affected.End, nullableString(lastError)}
	values := make([]string, len(args))
	for i := range values {
		values[i] = p.Next()
	}
	query := `INSERT INTO TimeSeriesAggregationRuns (run_key,status,checkpoint_at,range_start,range_end,last_error,completed_at) VALUES (` + strings.Join(values, ",") + `,CURRENT_TIMESTAMP)`
	if dbms == DBMySQLStr {
		query += `
			ON DUPLICATE KEY UPDATE
				status = VALUES(status),
				checkpoint_at = VALUES(checkpoint_at),
				range_start = VALUES(range_start),
				range_end = VALUES(range_end),
				last_error = VALUES(last_error),
				completed_at = CURRENT_TIMESTAMP,
				last_updated_at = CURRENT_TIMESTAMP`
	} else {
		query += `
			ON CONFLICT (run_key) DO UPDATE SET
				status = excluded.status,
				checkpoint_at = excluded.checkpoint_at,
				range_start = excluded.range_start,
				range_end = excluded.range_end,
				last_error = excluded.last_error,
				completed_at = CURRENT_TIMESTAMP,
				last_updated_at = CURRENT_TIMESTAMP`
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

func timeSeriesAggregationCheckpoint(db *Handler, key string) (time.Time, error) {
	return timeSeriesAggregationCheckpointContext(context.Background(), db, key)
}

func timeSeriesAggregationCheckpointContext(ctx context.Context, db *Handler, key string) (time.Time, error) {
	dbms, err := validateTimeSeriesDB(db)
	if err != nil {
		return time.Time{}, err
	}
	var checkpoint sql.NullTime
	err = (*db).QueryRowContext(ctx, `SELECT checkpoint_at FROM TimeSeriesAggregationRuns WHERE run_key = `+informationSeedPlaceholderForDBMS(dbms, 1), key).Scan(&checkpoint)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return checkpoint.Time.UTC(), nil
}

func earliestTimeSeriesObservation(db *Handler) (time.Time, error) {
	var earliest time.Time

	err := (*db).QueryRow(`
		SELECT observed_at
		FROM TimeSeriesObservations
		WHERE deleted_at IS NULL
		ORDER BY observed_at ASC
		LIMIT 1
	`).Scan(&earliest)

	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf(
			"query earliest time-series observation: %w",
			err,
		)
	}

	return earliest.UTC(), nil
}

func buildTimeSeriesAggregateUpsert(dbms string, a *TimeSeriesAggregate) (string, []interface{}, error) {
	if a.AggregateHash == "" {
		hash, err := TimeSeriesAggregateHash(*a)
		if err != nil {
			return "", nil, err
		}
		a.AggregateHash = hash
	}
	return buildTimeSeriesAggregateBatchUpsert(dbms, []TimeSeriesAggregate{*a})
}

func buildTimeSeriesAggregateBatchUpsert(dbms string, aggregates []TimeSeriesAggregate) (string, []interface{}, error) {
	if len(aggregates) == 0 || len(aggregates) > timeSeriesAggregateUpsertMaxBatchSize {
		return "", nil, fmt.Errorf("time-series aggregate upsert batch size must be between 1 and %d", timeSeriesAggregateUpsertMaxBatchSize)
	}
	const parametersPerAggregate = 48
	args := make([]interface{}, 0, len(aggregates)*parametersPerAggregate)
	p := newInformationSeedPlaceholders(dbms)
	rows := make([]string, 0, len(aggregates))
	for i := range aggregates {
		a := &aggregates[i]
		if a.AggregateHash == "" {
			hash, err := TimeSeriesAggregateHash(*a)
			if err != nil {
				return "", nil, err
			}
			a.AggregateHash = hash
		}
		dimensions, err := optionalCanonicalJSON(a.Dimensions)
		if err != nil {
			return "", nil, err
		}
		lastJSON := optionalRawJSONForAggregate(a.LastValueJSON)
		rowArgs := []interface{}{a.MetricID, a.BucketStart.UTC(), a.BucketEnd.UTC(), a.Scope.InformationSeedID, a.Scope.InformationSeedCandidateID, a.Scope.SourceID, a.Scope.SourceInformationSeedID, a.Scope.IndexID, a.Scope.EntityID, nullableString(a.Scope.SubjectType), a.Scope.SubjectID, nullableString(a.Scope.ObjectType), a.Scope.ObjectID, a.Scope.CorrelationRuleID, nullableString(a.Scope.CorrelationObjectType1), a.Scope.CorrelationObjectID1, nullableString(a.Scope.CorrelationObjectType2), a.Scope.CorrelationObjectID2, dimensions, a.ValueCount, a.OccurrenceTotal, a.DistinctValueCount, a.NumericCount, a.NumericSum, a.NumericMin, a.NumericMax, a.NumericAverage, a.Percentile50, a.Percentile75, a.Percentile90, a.Percentile95, a.Percentile99, a.First.ObservationID, a.First.ObservedAt, a.First.ValueNumeric, a.First.ValueText, nullableString(a.First.ValueHash), a.Last.ObservationID, a.Last.ObservedAt, a.Last.ValueNumeric, a.Last.ValueText, nullableString(a.Last.ValueHash), a.LastValueBoolean, lastJSON, a.FirstSeenAt, a.LastSeenAt, a.ChangeCount, a.AggregateHash}
		values := make([]string, len(rowArgs))
		for i := range values {
			values[i] = p.Next()
		}
		if dbms == DBPostgresStr {
			for _, i := range []int{18, 43} {
				if rowArgs[i] != nil {
					values[i] += "::jsonb"
				}
			}
		}
		args = append(args, rowArgs...)
		rows = append(rows, "("+strings.Join(values, ",")+")")
	}
	fields := []string{"metric_id", "bucket_start", "bucket_end", "information_seed_id", "information_seed_candidate_id", "source_id", "source_information_seed_id", "index_id", "entity_id", "subject_type", "subject_id", "object_type", "object_id", "correlation_rule_id", "correlation_object_type_1", "correlation_object_id_1", "correlation_object_type_2", "correlation_object_id_2", "dimensions", "value_count", "occurrence_total", "distinct_value_count", "numeric_count", "numeric_sum", "numeric_min", "numeric_max", "numeric_avg", "percentile_50", "percentile_75", "percentile_90", "percentile_95", "percentile_99", "first_observation_id", "first_observed_at", "first_value_numeric", "first_value_text", "first_value_hash", "last_observation_id", "last_observed_at", "last_value_numeric", "last_value_text", "last_value_hash", "last_value_boolean", "last_value_json", "first_seen_at", "last_seen_at", "change_count", "aggregate_hash"}
	query := `INSERT INTO TimeSeriesAggregates (` + strings.Join(fields, ",") + `) VALUES ` + strings.Join(rows, ",")
	updates := make([]string, 0, len(fields))
	for _, field := range fields[:len(fields)-1] {
		if dbms == DBMySQLStr {
			updates = append(updates, field+"=VALUES("+field+")")
		} else {
			updates = append(updates, field+"=excluded."+field)
		}
	}
	updates = append(updates, "deleted_at=NULL", "last_updated_at=CURRENT_TIMESTAMP")
	if dbms == DBMySQLStr {
		query += ` ON DUPLICATE KEY UPDATE ` + strings.Join(updates, ",")
	} else {
		query += ` ON CONFLICT (aggregate_hash) DO UPDATE SET ` + strings.Join(updates, ",")
	}
	return query, args, nil
}

func timeSeriesUint64Pointer(v uint64) *uint64 { return &v }
func boolPointer(v bool) *bool                 { return &v }
func floatPointer(v float64) *float64          { return &v }
func timePointer(v time.Time) *time.Time       { return &v }
func dereferenceUint(v *uint64) uint64 {
	if v == nil {
		return 0
	}
	return *v
}
