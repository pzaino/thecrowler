package database

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInformationSeedSchemaSQLContainsFreshInstallAndUpgradeCoverage(t *testing.T) {
	t.Parallel()

	commonFragments := []string{
		"status VARCHAR(50)",
		"priority VARCHAR(64)",
		"engine VARCHAR(256)",
		"last_processed_at",
		"last_error_at",
		"attempts",
		"claim_token",
		"fencing_token",
		"lease_expires_at",
		"heartbeat_at",
		"next_retry_at",
		"CREATE TABLE IF NOT EXISTS InformationSeedCandidate",
		"normalized_url",
		"decision_status",
		"run_attempt",
		"discovery_provider",
		"discovery_query",
		"discovery_rank",
		"candidate_score",
		"candidate_reason",
		"discovery_metadata",
		"idx_informationseed_claim_queue",
		"idx_informationseed_engine_status",
		"idx_informationseed_lease_expiry",
		"idx_informationseed_next_retry",
		"idx_informationseed_claim_token",
		"idx_informationseedcandidate_seed_decision",
		"idx_informationseedcandidate_normalized_url",
		"idx_sourceinformationseedindex_seed_source",
		"idx_sourceinformationseedindex_provider_rank",
	}

	files := []string{
		"postgresql-setup.pgsql",
		"mysql-setup.mysql",
		"sqlite-setup.sqlite3",
	}

	for _, file := range files {
		file := file
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			upperContent := strings.ToUpper(string(content))
			for _, fragment := range commonFragments {
				if !strings.Contains(upperContent, strings.ToUpper(fragment)) {
					t.Fatalf("%s missing schema fragment %q", file, fragment)
				}
			}
			for _, table := range []string{"TimeSeriesObservations", "TimeSeriesAggregates"} {
				start := strings.Index(upperContent, "CREATE TABLE IF NOT EXISTS "+strings.ToUpper(table))
				if start < 0 {
					t.Fatalf("%s missing %s", file, table)
				}
				end := strings.Index(upperContent[start:], ");")
				if end < 0 || !strings.Contains(upperContent[start:start+end], "SOURCE_ID") ||
					!strings.Contains(upperContent[start:start+end], "REFERENCES SOURCES(SOURCE_ID) ON DELETE CASCADE") {
					t.Fatalf("%s %s source_id is not owned with ON DELETE CASCADE", file, table)
				}
			}
		})
	}
}

func TestTimeSeriesRelease113MigrationsReplaceSourceOwnership(t *testing.T) {
	t.Parallel()
	files := []string{
		"db_migrations/postgresql-migration-v1.13.pgsql",
		"db_migrations/mysql-migration-v1.13.mysql",
		"db_migrations/sqlite-migration-v1.13.sqlite3",
	}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		upper := strings.ToUpper(string(content))
		for _, table := range []string{"TIMESERIESOBSERVATIONS", "TIMESERIESAGGREGATES"} {
			if !strings.Contains(upper, table) || !strings.Contains(upper, "REFERENCES SOURCES(SOURCE_ID) ON DELETE CASCADE") {
				t.Fatalf("%s does not migrate %s source ownership", file, table)
			}
		}
	}
}

func TestTimeSeriesRelease114CardinalityState(t *testing.T) {
	t.Parallel()
	files := []string{"postgresql-setup.pgsql", "mysql-setup.mysql", "sqlite-setup.sqlite3", "db_migrations/postgresql-migration-v1.14.pgsql", "db_migrations/mysql-migration-v1.14.mysql", "db_migrations/sqlite-migration-v1.14.sqlite3"}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		upper := strings.ToUpper(string(content))
		for _, fragment := range []string{"TIMESERIESACTIVESERIES", "TIMESERIESACTIVEDIMENSIONVALUES", "REFERENCE_COUNT", "PRIMARY KEY"} {
			if !strings.Contains(upper, fragment) {
				t.Errorf("%s missing exact cardinality state fragment %q", file, fragment)
			}
		}
	}
}

func TestTimeSeriesRelease115NormalizedMembership(t *testing.T) {
	t.Parallel()
	files := []string{"postgresql-setup.pgsql", "mysql-setup.mysql", "sqlite-setup.sqlite3", "db_migrations/postgresql-migration-v1.15.pgsql", "db_migrations/mysql-migration-v1.15.mysql", "db_migrations/sqlite-migration-v1.15.sqlite3"}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		upper := strings.ToUpper(string(content))
		for _, fragment := range []string{"TIMESERIESOBSERVATIONSERIES", "TIMESERIESOBSERVATIONDIMENSIONS", "OBSERVATION_ID", "IDX_TS_OBSERVATION_SERIES_IDENTITY", "IDX_TS_OBSERVATION_DIMENSIONS_IDENTITY"} {
			if !strings.Contains(upper, fragment) {
				t.Errorf("%s missing normalized membership fragment %q", file, fragment)
			}
		}
	}
}

func TestPostgresTimeSeriesRelease114Indexes(t *testing.T) {
	t.Parallel()

	files := []string{"postgresql-setup.pgsql", "db_migrations/postgresql-migration-v1.14.pgsql"}
	wanted := []string{
		"idx_timeseriesobservations_active_metric_observed",
		"ON TimeSeriesObservations(metric_id, observed_at, observation_id)",
		"idx_timeseriesobservations_active_metric_effective",
		"ON TimeSeriesObservations(metric_id, effective_at, observation_id)",
		"idx_timeseriesobservations_active_metric_source_updated",
		"ON TimeSeriesObservations(metric_id, source_updated_at, observation_id)",
		"idx_timeseriesaggregates_active_metric_bucket",
		"ON TimeSeriesAggregates(metric_id, bucket_start, aggregate_id)",
		"WHERE deleted_at IS NULL",
	}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for _, fragment := range wanted {
			if !strings.Contains(strings.ToUpper(string(content)), strings.ToUpper(fragment)) {
				t.Errorf("%s missing index fragment %q", file, fragment)
			}
		}
	}

	migration, err := os.ReadFile("db_migrations/postgresql-migration-v1.14.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	upper := strings.ToUpper(string(migration))
	if !strings.Contains(upper, "DROP INDEX IF EXISTS IDX_TIMESERIESAGGREGATES_METRIC_BUCKET") {
		t.Error("migration must replace the aggregate index whose prefix is equivalent")
	}
	if strings.Contains(upper, "CREATE INDEX CONCURRENTLY") {
		t.Error("transactional migration must not contain CREATE INDEX CONCURRENTLY")
	}
}

func TestPostgresTimeSeriesRelease114SeriesHashRollout(t *testing.T) {
	t.Parallel()
	setup, err := os.ReadFile("postgresql-setup.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToUpper(string(setup)), "SERIES_HASH VARCHAR(64) NOT NULL") {
		t.Fatal("fresh schema does not enforce the derived series hash")
	}
	migration, err := os.ReadFile("db_migrations/postgresql-migration-v1.14.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	upper := strings.ToUpper(string(migration))
	ordered := []string{
		"ADD COLUMN IF NOT EXISTS SERIES_HASH VARCHAR(64)",
		"UPDATE TIMESERIESOBSERVATIONS O SET SERIES_HASH",
		"CHECK (SERIES_HASH IS NOT NULL) NOT VALID",
		"VALIDATE CONSTRAINT TIMESERIESOBSERVATIONS_SERIES_HASH_PRESENT",
		"ALTER COLUMN SERIES_HASH SET NOT NULL",
		"IDX_TIMESERIESOBSERVATIONS_SERIES_HISTORY",
		"ON TIMESERIESOBSERVATIONS(SERIES_HASH, OBSERVED_AT, OBSERVATION_ID)",
	}
	position := -1
	for _, fragment := range ordered {
		next := strings.Index(upper, fragment)
		if next < 0 {
			t.Fatalf("migration missing rollout fragment %q", fragment)
		}
		if next <= position {
			t.Fatalf("migration rollout fragment %q is out of order", fragment)
		}
		position = next
	}
	if strings.Contains(upper, "UNIQUE INDEX") || strings.Contains(upper, "UNIQUE (SERIES_HASH") {
		t.Fatal("series_hash must not redefine grouping or uniqueness")
	}
}

func TestSourceSubPriorityFreshInstallAndUpgradeCoverage(t *testing.T) {
	t.Parallel()
	files := []string{
		"postgresql-setup.pgsql", "mysql-setup.mysql", "sqlite-setup.sqlite3",
		"db_migrations/postgresql-migration-v1.13.pgsql",
		"db_migrations/mysql-migration-v1.13.mysql",
		"db_migrations/sqlite-migration-v1.13.sqlite3",
	}
	for _, file := range files {
		file := file
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			upper := strings.ToUpper(string(content))
			for _, fragment := range []string{"SUB_PRIORITY", "IDX_SOURCES_PRIORITY_SUB_PRIORITY"} {
				if !strings.Contains(upper, fragment) {
					t.Fatalf("%s missing schema fragment %q", file, fragment)
				}
			}
		})
	}
}

func TestPostgresInformationSeedClaimFunctionIsAtomicAndUpgradeSafe(t *testing.T) {
	t.Parallel()

	files := []string{"postgresql-setup.pgsql", "db_migrations/postgresql-migration-v1.17.pgsql"}
	fragments := []string{
		"DROP FUNCTION IF EXISTS update_informationseed(integer, varchar, varchar, varchar, varchar)",
		"CREATE OR REPLACE FUNCTION update_informationseed(",
		"FOR UPDATE SKIP LOCKED",
		"UPDATE InformationSeed AS claimed_seed",
		"SET status = 'processing'",
		"engine = p_engineID",
		"last_processed_at = NOW()",
		"attempts = COALESCE(claimed_seed.attempts, 0) + 1",
		"claim_token = p_claim_token",
		"fencing_token = COALESCE(claimed_seed.fencing_token, 0) + 1",
		"lease_expires_at = NOW() + p_lease_duration::INTERVAL",
		"RETURNING claimed_seed.information_seed_id",
	}

	for _, file := range files {
		file := file
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			upperContent := strings.ToUpper(string(content))
			for _, fragment := range fragments {
				if !strings.Contains(upperContent, strings.ToUpper(fragment)) {
					t.Fatalf("%s missing atomic Information Seed claim fragment %q", file, fragment)
				}
			}
		})
	}
}

func TestTimeSeriesSchemaSQLContainsFreshInstallAndUpgradeCoverage(t *testing.T) {
	t.Parallel()

	commonFragments := []string{
		"CREATE TABLE IF NOT EXISTS TimeSeriesMetrics",
		"metric_key",
		"display_name",
		"source_kind",
		"value_type",
		"aggregate",
		"bucket",
		"time_basis",
		"dedupe_scope",
		"failure_policy",
		"retention_policy",
		"cardinality_policy",
		"store_value_text",
		"hash_only",
		"CREATE TABLE IF NOT EXISTS TimeSeriesObservations",
		"observed_at",
		"effective_at",
		"collected_at",
		"source_updated_at",
		"information_seed_candidate_id",
		"source_information_seed_id",
		"subject_type",
		"correlation_rule_id",
		"value_numeric",
		"value_integer",
		"value_boolean",
		"value_text",
		"value_json",
		"value_timestamp",
		"previous_value_hash",
		"is_changed",
		"change_delta_numeric",
		"dedupe_key",
		"provenance",
		"CREATE TABLE IF NOT EXISTS TimeSeriesAggregates",
		"numeric_sum",
		"numeric_avg",
		"percentile_50",
		"percentile_90",
		"percentile_95",
		"percentile_99",
		"first_observation_id",
		"last_observation_id",
		"change_count",
		"aggregate_hash",
		"idx_timeseriesobservations_metric_bucket",
		"idx_timeseriesobservations_seed_candidate",
		"idx_timeseriesobservations_subject",
		"idx_timeseriesobservations_correlation_rule",
		"idx_timeseriesaggregates_aggregate_hash",
		"ON DELETE SET NULL",
	}

	files := []string{
		"postgresql-setup.pgsql",
		"mysql-setup.mysql",
		"sqlite-setup.sqlite3",
	}

	for _, file := range files {
		file := file
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			upperContent := strings.ToUpper(string(content))
			for _, fragment := range commonFragments {
				if !strings.Contains(upperContent, strings.ToUpper(fragment)) {
					t.Fatalf("%s missing time-series schema fragment %q", file, fragment)
				}
			}
		})
	}
}

func TestTimeSeriesSchemaSQLUsesDialectAppropriateJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		file      string
		fragments []string
	}{
		{
			file: "db_migrations/postgresql-migration-v1.09.pgsql",
			fragments: []string{
				"selector JSONB NOT NULL",
				"dimensions JSONB",
				"USING GIN(dimensions)",
			},
		},
		{
			file: "db_migrations/mysql-migration-v1.09.mysql",
			fragments: []string{
				"selector JSON NOT NULL",
				"dimensions JSON",
				"KEY idx_timeseriesobservations_metric_bucket",
			},
		},
		{
			file: "db_migrations/sqlite-migration-v1.09.sqlite3",
			fragments: []string{
				"canonical JSON encoded in TEXT",
				"selector TEXT NOT NULL",
				"dimensions TEXT",
			},
		},
	}

	for _, test := range tests {
		test := test
		t.Run(test.file, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(test.file)
			if err != nil {
				t.Fatalf("read %s: %v", test.file, err)
			}
			upperContent := strings.ToUpper(string(content))
			for _, fragment := range test.fragments {
				if !strings.Contains(upperContent, strings.ToUpper(fragment)) {
					t.Fatalf("%s missing dialect fragment %q", test.file, fragment)
				}
			}
		})
	}
}

func TestEmailStateSchemaSQLContainsFreshInstallAndUpgradeCoverage(t *testing.T) {
	t.Parallel()

	commonFragments := []string{
		"CREATE TABLE IF NOT EXISTS EmailMailboxState",
		"source_id",
		"provider",
		"account_key",
		"mailbox_key",
		"cursor_token",
		"cursor_history_id",
		"cursor_uid",
		"cursor_uid_validity",
		"checkpoint_schema_version",
		"config_fingerprint",
		"message_status",
		"version",
		"lease_owner",
		"lease_expires_at",
		"fencing_token",
		"last_reconciled_at",
		"listener_healthy_at",
		"reset_reason",
		"watch_subscription_id",
		"watch_resource_path",
		"watch_renewal_status",
		"watch_last_renewed_at",
		"watch_expires_at",
		"watch_last_attempt_at",
		"watch_renewal_failure_count",
		"watch_renewal_last_error",
		"idx_emailmailboxstate_watch_expiration",
		"CREATE TABLE IF NOT EXISTS EmailMessageState",
		"provider_message_key",
		"document_id",
		"provider_version",
		"content_hash",
		"disposition",
		"failure_count",
		"last_observed_at",
		"deleted_at",
		"quarantined_at",
		"ON DELETE CASCADE",
		"idx_emailmailboxstate_lease",
		"idx_emailmessagestate_observed",
		"idx_emailmessagestate_disposition",
	}

	files := []string{
		"postgresql-setup.pgsql",
		"mysql-setup.mysql",
		"sqlite-setup.sqlite3",
		"db_migrations/postgresql-migration-v1.11.pgsql",
		"db_migrations/mysql-migration-v1.11.mysql",
		"db_migrations/sqlite-migration-v1.11.sqlite3",
	}

	for _, file := range files {
		file := file
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			content, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			upperContent := strings.ToUpper(string(content))
			for _, fragment := range commonFragments {
				if !strings.Contains(upperContent, strings.ToUpper(fragment)) {
					t.Fatalf("%s missing email state schema fragment %q", file, fragment)
				}
			}
		})
	}
}

func TestPostgresSourceClaimFunctionIsAtomic(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile("postgresql-setup.pgsql")
	if err != nil {
		t.Fatalf("read PostgreSQL setup: %v", err)
	}
	upperContent := strings.ToUpper(string(content))
	for _, fragment := range []string{
		"CREATE OR REPLACE FUNCTION update_sources(",
		"LOWER(TRIM(s.status)) = 'pending'",
		"FOR UPDATE SKIP LOCKED",
		"SET status = 'processing'",
		"engine = p_engineID",
		"RETURNING Sources.source_id",
	} {
		if !strings.Contains(upperContent, strings.ToUpper(fragment)) {
			t.Fatalf("PostgreSQL source claim function missing atomic fragment %q", fragment)
		}
	}
}

func TestPostgresSourceClaimUsesSubPriorityOrdering(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"postgresql-setup.pgsql", "db_migrations/postgresql-migration-v1.13.pgsql"} {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		upper := strings.ToUpper(string(content))
		for _, fragment := range []string{
			"CREATE OR REPLACE FUNCTION UPDATE_SOURCES(",
			"ORDER BY S.SUB_PRIORITY DESC, S.SOURCE_ID ASC",
			"FOR UPDATE SKIP LOCKED",
			"RETURNING",
			"SOURCES.SUB_PRIORITY",
		} {
			if !strings.Contains(upper, fragment) {
				t.Fatalf("%s source scheduling missing %q", file, fragment)
			}
		}
	}
}

// TestPostgresStatementLevelCleanupTriggerContract pins the v1.16 artifact
// cleanup design: fresh installs and upgrades must ship the identical shared
// statement-level function, the legacy per-row function must be gone from the
// setup file (the migration drops it explicitly), and dialects without
// transition tables must keep their per-row triggers.
func TestPostgresStatementLevelCleanupTriggerContract(t *testing.T) {
	t.Parallel()

	setup, err := os.ReadFile("postgresql-setup.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	migration, err := os.ReadFile("db_migrations/postgresql-migration-v1.16.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	setupStr, migrationStr := string(setup), string(migration)

	const fnName = "cleanup_artifact_data_set()"
	extractBody := func(s string) string {
		start := strings.Index(s, "CREATE OR REPLACE FUNCTION "+fnName)
		if start < 0 {
			return ""
		}
		end := strings.Index(s[start:], "$$ LANGUAGE plpgsql;")
		if end < 0 {
			return ""
		}
		return s[start : start+end]
	}
	setupBody := extractBody(setupStr)
	migrationBody := extractBody(migrationStr)
	if setupBody == "" {
		t.Fatal("postgresql-setup.pgsql missing cleanup_artifact_data_set()")
	}
	if migrationBody == "" {
		t.Fatal("postgresql-migration-v1.16.pgsql missing cleanup_artifact_data_set()")
	}
	if setupBody != migrationBody {
		t.Fatal("cleanup_artifact_data_set() body differs between setup and migration (fresh installs must equal upgrades)")
	}

	for _, fragment := range []string{
		"REFERENCING OLD TABLE AS deleted_artifacts",
		"FOR EACH STATEMENT",
		"EXECUTE format(",
	} {
		if !strings.Contains(setupStr, fragment) {
			t.Errorf("postgresql-setup.pgsql missing %q", fragment)
		}
		if !strings.Contains(migrationStr, fragment) {
			t.Errorf("postgresql-migration-v1.16.pgsql missing %q", fragment)
		}
	}
	if strings.Contains(setupStr, "EXECUTE FUNCTION cleanup_artifact_data(") {
		t.Error("postgresql-setup.pgsql still attaches the legacy per-row cleanup_artifact_data()")
	}
	if !strings.Contains(setupStr, "DROP FUNCTION IF EXISTS cleanup_artifact_data()") {
		t.Error("postgresql-setup.pgsql must drop the legacy cleanup_artifact_data() on re-runs")
	}
	for _, fragment := range []string{
		"DROP TRIGGER IF EXISTS trg_cleanup_webobject",
		"DROP FUNCTION IF EXISTS cleanup_artifact_data()",
	} {
		if !strings.Contains(migrationStr, fragment) {
			t.Errorf("postgresql-migration-v1.16.pgsql missing legacy cleanup %q", fragment)
		}
	}

	// SQLite has no transition tables and must keep the per-row equivalents.
	sqlite, err := os.ReadFile("sqlite-setup.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	for _, trigger := range []string{"trg_cleanup_webobject", "trg_cleanup_netinfo", "trg_cleanup_httpinfo"} {
		if !strings.Contains(string(sqlite), trigger) {
			t.Errorf("sqlite-setup.sqlite3 missing %s", trigger)
		}
	}
	if strings.Contains(string(sqlite), "REFERENCING OLD TABLE") {
		t.Error("sqlite-setup.sqlite3 must not use PostgreSQL transition tables")
	}
}

// TestSchemaVersionLedgerCoverage keeps every base setup and current
// migration file advertising the schema version the writer requires, while the
// historical 1.17 migration remains frozen on its own release.
func TestSchemaVersionLedgerCoverage(t *testing.T) {
	t.Parallel()

	currentFiles := []string{
		"postgresql-setup.pgsql", "mysql-setup.mysql", "sqlite-setup.sqlite3",
		"db_migrations/postgresql-migration-v1.18.pgsql",
		"db_migrations/mysql-migration-v1.18.mysql",
		"db_migrations/sqlite-migration-v1.18.sqlite3",
	}
	for _, file := range currentFiles {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), "'1.18'") && !strings.Contains(string(content), "\"1.18\"") {
			t.Errorf("%s missing schema version 1.18 stamp", file)
		}
	}
	for _, file := range []string{
		"db_migrations/postgresql-migration-v1.17.pgsql",
		"db_migrations/mysql-migration-v1.17.mysql",
		"db_migrations/sqlite-migration-v1.17.sqlite3",
	} {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(content), "'1.17'") && !strings.Contains(string(content), "\"1.17\"") {
			t.Errorf("%s no longer stamps its historical 1.17 release", file)
		}
	}
	if RequiredSchemaVersion != "1.18" {
		t.Fatalf("RequiredSchemaVersion = %q, want 1.18", RequiredSchemaVersion)
	}
	if WriterGeneration != "verified-ownership-v1.18" {
		t.Fatalf("WriterGeneration = %q, want verified-ownership-v1.18", WriterGeneration)
	}
}

// TestNoSchemaVersionAfter118 prevents accidental schema releases beyond the
// current target while allowing historical migration files to remain.
func TestNoSchemaVersionAfter118(t *testing.T) {
	t.Parallel()

	matches, err := filepath.Glob("db_migrations/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range matches {
		name := filepath.Base(file)
		if strings.Contains(name, "v1.19") || strings.Contains(name, "v2.") {
			t.Errorf("unexpected schema migration beyond 1.18: %s", name)
		}
	}
	setupFiles := []string{"postgresql-setup.pgsql", "mysql-setup.mysql", "sqlite-setup.sqlite3"}
	for _, file := range setupFiles {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{"'1.19'", "\"1.19\"", "'2.", "\"2."} {
			if strings.Contains(string(content), forbidden) {
				t.Errorf("%s advertises schema version beyond 1.18: %s", file, forbidden)
			}
		}
	}
}

func TestMCPMutationSchemaCapabilityCoverage(t *testing.T) {
	t.Parallel()
	files := []string{
		"postgresql-setup.pgsql",
		"sqlite-setup.sqlite3",
		"db_migrations/postgresql-mcp-mutation-v1.17.pgsql",
		"db_migrations/sqlite-mcp-mutation-v1.17.sqlite3",
	}
	fragments := []string{
		"MCPMutationProposals",
		"MCPMutationApprovals",
		"MCPMutationDispatchAttempts",
		"MCPMutationAudit",
		"MCPMutationRunQuota",
		"MCPMutationPrincipalQuota",
		"SchemaCapabilities",
		"mcp-mutation-authorization-v1",
		MCPMutationCapabilityChecksum,
	}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		for _, fragment := range fragments {
			if !strings.Contains(string(content), fragment) {
				t.Errorf("%s missing MCP mutation capability fragment %q", file, fragment)
			}
		}
	}
}

func TestMySQLV117MigrationUsesClientDelimiterAndRepeatableProcedures(t *testing.T) {
	t.Parallel()
	content, err := os.ReadFile("db_migrations/mysql-migration-v1.17.mysql")
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{
		"DELIMITER //",
		"DELIMITER ;",
		"DROP PROCEDURE IF EXISTS add_informationseed_v117_column_if_missing",
		"DROP PROCEDURE IF EXISTS add_informationseed_v117_index_if_missing",
		"CALL add_informationseed_v117_column_if_missing",
		"CALL add_informationseed_v117_index_if_missing",
	} {
		if !strings.Contains(string(content), fragment) {
			t.Errorf("mysql v1.17 migration missing %q", fragment)
		}
	}
}

// TestPostgresSharedEntityDeletionConcurrencyContract pins the RC2 integrity
// fix and the RC5 locking shape.
//
// Integrity (RC2): the trigger must lock the parent artifact row FOR UPDATE
// before it counts remaining links. A concurrent link INSERT holds a KEY SHARE
// foreign-key lock on that row, which conflicts with FOR UPDATE, so a reference
// committed while the statement is running cannot be missed by the count and
// then silently removed by ON DELETE CASCADE.
//
// Shape (RC5): one AFTER DELETE FOR EACH STATEMENT trigger per link table with
// an `OLD TABLE` transition relation, so a multi-link delete locks each parent
// once instead of once per deleted row, and parents are processed in ascending
// ID order so two concurrent multi-parent deletes cannot form a lock cycle.
//
// Fresh installs and the v1.16 -> v1.17 upgrade must ship the identical
// function body and the identical trigger definitions; the upgrade drops and
// recreates the triggers so a database migrated with the previous row-level
// definition converges. SQLite omits the stored function by design and must not
// grow a divergent implementation.
func TestPostgresSharedEntityDeletionConcurrencyContract(t *testing.T) {
	t.Parallel()

	const fnName = "handle_shared_entity_deletion()"
	extractBody := func(s string) string {
		start := strings.Index(s, "CREATE OR REPLACE FUNCTION "+fnName)
		if start < 0 {
			return ""
		}
		end := strings.Index(s[start:], "$$ LANGUAGE plpgsql;")
		if end < 0 {
			return ""
		}
		return s[start : start+end]
	}

	setupBytes, err := os.ReadFile("postgresql-setup.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	migrationBytes, err := os.ReadFile("db_migrations/postgresql-migration-v1.17.pgsql")
	if err != nil {
		t.Fatal(err)
	}
	setupSQL := string(setupBytes)
	migrationSQL := string(migrationBytes)
	setupBody := extractBody(setupSQL)
	migrationBody := extractBody(migrationSQL)
	if setupBody == "" {
		t.Fatal("postgresql-setup.pgsql missing handle_shared_entity_deletion()")
	}
	if migrationBody == "" {
		t.Fatal("postgresql-migration-v1.17.pgsql missing handle_shared_entity_deletion()")
	}
	if setupBody != migrationBody {
		t.Fatal("handle_shared_entity_deletion() body differs between setup and v1.17 migration (fresh installs must equal upgrades)")
	}

	// RC2: every family must lock its parent before counting links, and must
	// re-count through NOT EXISTS.
	families := [][3]string{
		{"MetaTags", "MetaTagsIndex", "metatag_id"},
		{"WebObjects", "WebObjectsIndex", "object_id"},
		{"Keywords", "KeywordIndex", "keyword_id"},
		{"NetInfo", "NetInfoIndex", "netinfo_id"},
		{"HTTPInfo", "HTTPInfoIndex", "httpinfo_id"},
	}
	for _, f := range families {
		parent, link, id := f[0], f[1], f[2]
		if !strings.Contains(setupBody, "FROM "+parent+" WHERE "+id+" = target_id FOR UPDATE;") {
			t.Errorf("body does not lock %s FOR UPDATE before counting %s links", parent, link)
		}
		if !strings.Contains(setupBody, "NOT EXISTS (SELECT 1 FROM "+link+" WHERE "+id+" = target_id)") {
			t.Errorf("body does not re-check %s links", link)
		}
		// RC5: one lock per distinct parent, deterministic ascending order.
		ordered := "SELECT DISTINCT " + id + " FROM deleted_links ORDER BY " + id
		if !strings.Contains(setupBody, ordered) {
			t.Errorf("body does not process %s parents once in ascending order (%q)", parent, ordered)
		}
	}

	// RC5: the function is a statement-level trigger body.
	if strings.Contains(setupBody, "OLD.") {
		t.Error("statement-level body must use the deleted_links transition relation, not OLD.<column>")
	}
	if !strings.Contains(setupBody, "RETURN NULL;") {
		t.Error("statement-level AFTER trigger must RETURN NULL")
	}

	// RC5: both files replace the triggers, so a repeatable migration converges
	// from the previous row-level definition.
	for label, sql := range map[string]string{"setup": setupSQL, "migration": migrationSQL} {
		if got := strings.Count(sql, "REFERENCING OLD TABLE AS deleted_links"); got != 5 {
			t.Errorf("%s: %d triggers use an OLD TABLE transition relation, want 5", label, got)
		}
		if got := strings.Count(sql, "FOR EACH STATEMENT\nEXECUTE FUNCTION handle_shared_entity_deletion();"); got != 5 {
			t.Errorf("%s: %d statement-level cleanup triggers, want 5", label, got)
		}
		if got := strings.Count(sql, "FOR EACH ROW\nEXECUTE FUNCTION handle_shared_entity_deletion();"); got != 0 {
			t.Errorf("%s: %d row-level cleanup triggers remain, want 0", label, got)
		}
		if got := strings.Count(sql, "DROP TRIGGER IF EXISTS trg_after_delete_"); got != 5 {
			t.Errorf("%s: %d trigger replacements, want 5 (drop before create)", label, got)
		}
		for _, f := range families {
			trigger := "trg_after_delete_" + strings.ToLower(f[1])
			if !strings.Contains(sql, "DROP TRIGGER IF EXISTS "+trigger+" ON "+f[1]+";") {
				t.Errorf("%s: missing DROP for %s", label, trigger)
			}
			if !strings.Contains(sql, "CREATE TRIGGER "+trigger+"\nAFTER DELETE ON "+f[1]+"\nREFERENCING OLD TABLE AS deleted_links") {
				t.Errorf("%s: %s is not an AFTER DELETE statement trigger with a transition table", label, trigger)
			}
		}
	}

	sqliteBytes, err := os.ReadFile("sqlite-setup.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	sqliteStr := string(sqliteBytes)
	if !strings.Contains(sqliteStr, "-- handle_shared_entity_deletion(): PostgreSQL stored function omitted") {
		t.Error("sqlite-setup.sqlite3 must document that handle_shared_entity_deletion() is PostgreSQL-only")
	}
	if strings.Contains(sqliteStr, "CREATE OR REPLACE FUNCTION handle_shared_entity_deletion") {
		t.Error("sqlite-setup.sqlite3 must not define a PostgreSQL stored function")
	}
}
