package database

import (
	"os"
	"strings"
	"testing"
)

// TestPostgresSetupTuningModes pins the PostgreSQL bootstrap tuning contract:
// cluster mode keeps the historical dedicated-container settings, local mode
// applies only the settings PostgreSQL permits per database, and off skips
// tuning entirely. The SQL must default to cluster mode when a direct psql
// caller omits DB_TUNING.
func TestPostgresSetupTuningModes(t *testing.T) {
	shell, err := os.ReadFile("postgresql-setup.sh")
	if err != nil {
		t.Fatal(err)
	}
	sql, err := os.ReadFile("postgresql-setup.pgsql")
	if err != nil {
		t.Fatal(err)
	}

	shellText := string(shell)
	for _, want := range []string{
		`CROWLER_DB_TUNING:-on`,
		`on|cluster) CROWLER_DB_TUNING="cluster"`,
		`local) ;;`,
		`off) ;;`,
		`expected 'on', 'cluster', 'local' or 'off'`,
		`-v DB_TUNING="$CROWLER_DB_TUNING"`,
		`if [ "$CROWLER_DB_TUNING" != "cluster" ]; then`,
	} {
		if !strings.Contains(shellText, want) {
			t.Fatalf("postgresql-setup.sh is missing %q", want)
		}
	}

	sqlText := string(sql)
	if !strings.Contains(sqlText, `\if :{?DB_TUNING}`) {
		t.Fatal("SQL must default DB_TUNING when a direct psql caller omits it")
	}
	if !strings.Contains(sqlText, "\\set DB_TUNING on") {
		t.Fatal("SQL must preserve the dedicated tuning default")
	}
	for _, want := range []string{
		"AS db_tuning_cluster",
		"AS db_tuning_local",
		"AS db_tuning_off",
		"AS db_tuning_valid",
	} {
		if !strings.Contains(sqlText, want) {
			t.Fatalf("SQL tuning mode derivation is missing %q", want)
		}
	}

	clusterStart := strings.Index(sqlText, `\if :db_tuning_cluster`)
	if clusterStart < 0 {
		t.Fatal("SQL cluster tuning branch is missing")
	}
	clusterEnd := strings.Index(sqlText[clusterStart:], `\endif`)
	if clusterEnd < 0 {
		t.Fatal("SQL cluster tuning branch has no endif")
	}
	clusterBlock := sqlText[clusterStart : clusterStart+clusterEnd]
	for _, want := range []string{
		"ALTER SYSTEM SET shared_buffers",
		"ALTER SYSTEM SET work_mem",
		"ALTER SYSTEM SET maintenance_work_mem",
		"ALTER SYSTEM SET effective_cache_size",
		"ALTER SYSTEM SET autovacuum_work_mem",
		"ALTER SYSTEM SET max_wal_size",
		"ALTER SYSTEM SET max_connections",
		"SELECT pg_reload_conf()",
	} {
		if !strings.Contains(clusterBlock, want) {
			t.Fatalf("SQL cluster tuning block is missing %q", want)
		}
	}
	if strings.Count(sqlText, "ALTER SYSTEM SET") != 7 {
		t.Fatalf("unexpected ALTER SYSTEM count: %d", strings.Count(sqlText, "ALTER SYSTEM SET"))
	}

	localStart := strings.Index(sqlText, `\if :db_tuning_local`)
	if localStart < 0 {
		t.Fatal("SQL local tuning branch is missing")
	}
	localEnd := strings.Index(sqlText[localStart:], `\endif`)
	if localEnd < 0 {
		t.Fatal("SQL local tuning branch has no endif")
	}
	localBlock := sqlText[localStart : localStart+localEnd]
	for _, want := range []string{
		`ALTER DATABASE :"POSTGRES_DB" SET work_mem`,
		`ALTER DATABASE :"POSTGRES_DB" SET maintenance_work_mem`,
		`ALTER DATABASE :"POSTGRES_DB" SET effective_cache_size`,
		"database-local tuning applied",
	} {
		if !strings.Contains(localBlock, want) {
			t.Fatalf("SQL local tuning block is missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"shared_buffers",
		"autovacuum_work_mem",
		"max_wal_size",
		"max_connections",
		"pg_reload_conf",
	} {
		if strings.Contains(localBlock, forbidden) {
			t.Fatalf("SQL local tuning block must not contain cluster-only setting %q", forbidden)
		}
	}

	if !strings.Contains(sqlText, "database tuning skipped (DB_TUNING=off)") {
		t.Fatal("SQL off branch is missing its diagnostic")
	}
	if !strings.Contains(sqlText, "invalid DB_TUNING value") || !strings.Contains(sqlText, "SELECT 1 / 0;") {
		t.Fatal("SQL invalid-mode branch is missing its fail-closed guard")
	}
	for _, want := range []string{
		"pg_advisory_lock(hashtext('thecrowler:postgresql-setup')::bigint)",
		"pg_advisory_unlock(hashtext('thecrowler:postgresql-setup')::bigint)",
		"database schema is %, expected 1.18",
		"partial CROWler objects exist without a DBSchemaVersion marker",
	} {
		if !strings.Contains(sqlText, want) {
			t.Fatalf("SQL bootstrap guard is missing %q", want)
		}
	}
}
