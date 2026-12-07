package database

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func startupFixtureStatements(version string, complete bool, generation string) []string {
	statements := []string{
		`CREATE TABLE DBSchemaVersion(version TEXT PRIMARY KEY,is_current INTEGER)`,
		`INSERT INTO DBSchemaVersion VALUES('` + version + `',1)`,
		`CREATE TABLE TimeSeriesMetrics(metric_id INTEGER PRIMARY KEY,cardinality_policy TEXT)`,
		`CREATE TABLE TimeSeriesActiveSeries(metric_id INTEGER REFERENCES TimeSeriesMetrics(metric_id),series_hash TEXT,series_identity TEXT,reference_count INTEGER,PRIMARY KEY(metric_id,series_hash))`,
		`CREATE TABLE TimeSeriesActiveDimensionValues(metric_id INTEGER REFERENCES TimeSeriesMetrics(metric_id),dimension_key TEXT,value_hash TEXT,canonical_value TEXT,reference_count INTEGER,PRIMARY KEY(metric_id,dimension_key,value_hash))`,
		`CREATE TABLE TimeSeriesObservations(observation_id INTEGER PRIMARY KEY,metric_id INTEGER,series_hash TEXT,dimensions TEXT,deleted_at TIMESTAMP)`,
		`CREATE TABLE TimeSeriesObservationSeries(observation_id INTEGER REFERENCES TimeSeriesObservations(observation_id),metric_id INTEGER,series_hash TEXT,PRIMARY KEY(observation_id,metric_id,series_hash),FOREIGN KEY(metric_id,series_hash) REFERENCES TimeSeriesActiveSeries(metric_id,series_hash))`,
		`CREATE TABLE TimeSeriesObservationDimensions(observation_id INTEGER REFERENCES TimeSeriesObservations(observation_id),metric_id INTEGER,dimension_key TEXT,value_hash TEXT,PRIMARY KEY(observation_id,metric_id,dimension_key,value_hash),FOREIGN KEY(metric_id,dimension_key,value_hash) REFERENCES TimeSeriesActiveDimensionValues(metric_id,dimension_key,value_hash))`,
		`CREATE TABLE TimeSeriesCardinalityMaintenanceLock(lock_id INTEGER PRIMARY KEY)`,
		`CREATE TABLE InformationSeed(information_seed_id INTEGER PRIMARY KEY,claim_token TEXT,fencing_token INTEGER,lease_expires_at TIMESTAMP,heartbeat_at TIMESTAMP,next_retry_at TIMESTAMP)`,
		`CREATE TABLE SourceOwnership(source_id INTEGER PRIMARY KEY,user_id INTEGER NOT NULL,verified_at TIMESTAMP NOT NULL,verified_by_user_id INTEGER NOT NULL,verified_by TEXT NOT NULL,verification_method TEXT NOT NULL)`,
		`CREATE TABLE CrawlApprovals(approval_id TEXT PRIMARY KEY,proposal_sha256 TEXT,request_id TEXT,run_id TEXT,agent_id TEXT,owner TEXT,principal_user_id INTEGER,source_id INTEGER,operation_type TEXT,approval_sha256 TEXT,expires_at TIMESTAMP,revoked_at TIMESTAMP)`,
		`CREATE TABLE CrawlProposals(request_id TEXT PRIMARY KEY,run_id TEXT,tool_call_id TEXT,agent_id TEXT,owner TEXT,principal_user_id INTEGER,source_id INTEGER,operation_type TEXT,proposal_sha256 TEXT,trace_id TEXT,max_requests INTEGER,budget_window_seconds INTEGER,policy_json TEXT,state TEXT,expires_at TIMESTAMP)`,
		`CREATE TABLE DatabaseWriterCompatibility(lock_id INTEGER PRIMARY KEY,writer_generation TEXT NOT NULL)`,
		`INSERT INTO DatabaseWriterCompatibility VALUES(1,'` + generation + `')`,
		`CREATE INDEX idx_ts_observation_series_identity ON TimeSeriesObservationSeries(metric_id,series_hash)`,
	}
	if complete {
		statements = append(statements, `CREATE INDEX idx_ts_observation_dimensions_identity ON TimeSeriesObservationDimensions(metric_id,dimension_key,value_hash)`)
	}
	return statements
}

func startupFixture(t *testing.T, version string, complete bool, generation string) Handler {
	t.Helper()
	return startupFixtureWithForeignKeys(t, version, complete, generation, true)
}

func startupFixtureWithForeignKeys(t *testing.T, version string, complete bool, generation string, foreignKeys bool) Handler {
	t.Helper()
	path := filepath.Join(t.TempDir(), "startup.db")
	dsn := path
	if foreignKeys {
		dsn += "?_foreign_keys=on"
	}
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	for _, statement := range startupFixtureStatements(version, complete, generation) {
		if _, err = db.Exec(statement); err != nil {
			t.Fatalf("fixture statement %q: %v", statement, err)
		}
	}
	return &SQLiteHandler{db: db, dbms: DBSQLiteStr}
}

func TestStartupCompatibilityRejectsOldSchema(t *testing.T) {
	err := CheckStartupCompatibility(context.Background(), startupFixture(t, "1.17", true, WriterGeneration))
	if err == nil || !strings.Contains(err.Error(), "required schema="+RequiredSchemaVersion) || !strings.Contains(err.Error(), "detected schema=1.17") || !strings.Contains(err.Error(), "stop all old writers") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}

func TestStartupCompatibilityRejectsFalselyLabeledIncompleteCurrentSchema(t *testing.T) {
	err := CheckStartupCompatibility(context.Background(), startupFixture(t, RequiredSchemaVersion, false, WriterGeneration))
	if err == nil || !strings.Contains(err.Error(), "idx_ts_observation_dimensions_identity") {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}

func TestStartupCompatibilityAcceptsValidCurrentSchema(t *testing.T) {
	if err := CheckStartupCompatibility(context.Background(), startupFixture(t, RequiredSchemaVersion, true, WriterGeneration)); err != nil {
		t.Fatalf("valid schema rejected: %v", err)
	}
}

func TestStartupCompatibilityRejectsIncompatibleActiveWriterGeneration(t *testing.T) {
	err := CheckStartupCompatibility(context.Background(), startupFixture(t, RequiredSchemaVersion, true, "reservation-v1.14"))
	if err == nil || !strings.Contains(err.Error(), `incompatible active writer generation "reservation-v1.14"`) {
		t.Fatalf("unexpected diagnostic: %v", err)
	}
}

func TestStartupCompatibilityRejectsDisabledSQLiteForeignKeys(t *testing.T) {
	err := CheckStartupCompatibility(context.Background(), startupFixtureWithForeignKeys(t, RequiredSchemaVersion, true, WriterGeneration, false))
	if err == nil || !strings.Contains(err.Error(), "foreign_keys is disabled") {
		t.Fatalf("disabled foreign_keys diagnostic: %v", err)
	}
}

func TestStartupCompatibilityRejectsSQLiteForeignKeyViolations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "startup-orphan.db")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	for _, statement := range startupFixtureStatements(RequiredSchemaVersion, true, WriterGeneration) {
		if _, err := raw.Exec(statement); err != nil {
			_ = raw.Close()
			t.Fatalf("fixture statement %q: %v", statement, err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO TimeSeriesObservationSeries(observation_id,metric_id,series_hash) VALUES(1,7,'orphan')`); err != nil {
		_ = raw.Close()
		t.Fatalf("insert orphan with foreign_keys off: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path+"?_foreign_keys=on")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	err = CheckStartupCompatibility(context.Background(), &SQLiteHandler{db: db, dbms: DBSQLiteStr})
	if err == nil || !strings.Contains(err.Error(), "foreign key violations") {
		t.Fatalf("orphan FK diagnostic: %v", err)
	}
}
