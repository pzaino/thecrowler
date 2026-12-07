//go:build integration

package database

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"
)

func sharedBootstrapSuffix() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

func sharedBootstrapAdminDSN(t *testing.T, databaseName string) string {
	t.Helper()
	user := os.Getenv("POSTGRES_USER")
	password := os.Getenv("POSTGRES_PASSWORD")
	if user == "" {
		t.Skip("POSTGRES_USER is not set; shared bootstrap rehearsal is unavailable")
	}
	port, err := strconv.Atoi(envOrDefault("DOCKER_POSTGRES_DB_PORT", "5432"))
	if err != nil {
		t.Fatalf("invalid DOCKER_POSTGRES_DB_PORT: %v", err)
	}
	dsn := &url.URL{
		Scheme: "postgres",
		Host:   fmt.Sprintf("%s:%d", envOrDefault("DOCKER_POSTGRES_DB_HOST", "127.0.0.1"), port),
		Path:   databaseName,
		User:   url.UserPassword(user, password),
	}
	query := dsn.Query()
	query.Set("sslmode", envOrDefault("DOCKER_POSTGRES_SSL_MODE", "disable"))
	dsn.RawQuery = query.Encode()
	return dsn.String()
}

func envOrDefault(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func openSharedBootstrapDB(t *testing.T, databaseName string) *sql.DB {
	t.Helper()
	db, err := sql.Open(DBPostgresStr, sharedBootstrapAdminDSN(t, databaseName))
	if err != nil {
		t.Fatalf("open %s: %v", databaseName, err)
	}
	db.SetMaxOpenConns(2)
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("administrative PostgreSQL connection is unavailable: %v", err)
	}
	return db
}

func createSharedBootstrapDatabase(t *testing.T, admin *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `DROP DATABASE IF EXISTS `+pq.QuoteIdentifier(name)+` WITH (FORCE)`); err != nil {
		t.Fatalf("drop database %s: %v", name, err)
	}
	if _, err := admin.ExecContext(ctx, `CREATE DATABASE `+pq.QuoteIdentifier(name)); err != nil {
		t.Fatalf("create database %s: %v", name, err)
	}
}

func dropSharedBootstrapDatabase(t *testing.T, admin *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `DROP DATABASE IF EXISTS `+pq.QuoteIdentifier(name)+` WITH (FORCE)`); err != nil {
		t.Errorf("drop database %s: %v", name, err)
	}
}

func createSharedBootstrapRole(t *testing.T, admin *sql.DB, role, password string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `DROP ROLE IF EXISTS `+pq.QuoteIdentifier(role)); err != nil {
		t.Fatalf("drop role %s: %v", role, err)
	}
	if _, err := admin.ExecContext(ctx,
		`CREATE ROLE `+pq.QuoteIdentifier(role)+` LOGIN PASSWORD `+pq.QuoteLiteral(password)); err != nil {
		t.Fatalf("create role %s: %v", role, err)
	}
}

func dropSharedBootstrapRole(t *testing.T, admin *sql.DB, role string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `DROP ROLE IF EXISTS `+pq.QuoteIdentifier(role)); err != nil {
		t.Errorf("drop role %s: %v", role, err)
	}
}

func rolePasswordHash(t *testing.T, admin *sql.DB, role string) string {
	t.Helper()
	var hash sql.NullString
	if err := admin.QueryRow(`SELECT rolpassword FROM pg_authid WHERE rolname = $1`, role).Scan(&hash); err != nil {
		t.Fatalf("read password verifier for %s: %v", role, err)
	}
	if !hash.Valid {
		return ""
	}
	return hash.String
}

func setupEnvironment(t *testing.T, databaseName, role, rolePassword, tuning string, extra map[string]string) []string {
	t.Helper()
	env := make([]string, 0, len(os.Environ())+16)
	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "CROWLER_DB_TUNING=") ||
			strings.HasPrefix(item, "CROWLER_DB_REUSE_EXISTING_ROLE=") ||
			strings.HasPrefix(item, "CROWLER_DB_ROTATE_ROLE_PASSWORD=") {
			continue
		}
		env = append(env, item)
	}
	env = append(env,
		"POSTGRES_USER="+os.Getenv("POSTGRES_USER"),
		"POSTGRES_PASSWORD="+os.Getenv("POSTGRES_PASSWORD"),
		"POSTGRES_DB="+databaseName,
		"CROWLER_DB_USER="+role,
		"CROWLER_DB_PASSWORD="+rolePassword,
		"PGHOST="+envOrDefault("DOCKER_POSTGRES_DB_HOST", "127.0.0.1"),
		"PGPORT="+envOrDefault("DOCKER_POSTGRES_DB_PORT", "5432"),
		"CROWLER_DB_SHARED_BUFFERS=128MB",
		"CROWLER_DB_WORK_MEM=4MB",
		"CROWLER_DB_MAINTENANCE_WORK_MEM=64MB",
		"CROWLER_DB_EFFECTIVE_CACHE_SIZE=1GB",
		"CROWLER_DB_AUTOVACUUM_WORK_MEM=-1",
		"CROWLER_DB_MAX_WAL_SIZE=1GB",
		"CROWLER_DB_MAX_CONNECTIONS=100",
	)
	if tuning != "" {
		env = append(env, "CROWLER_DB_TUNING="+tuning)
	}
	for key, value := range extra {
		env = append(env, key+"="+value)
	}
	return env
}

func runSharedBootstrap(t *testing.T, env []string) (string, error) {
	t.Helper()
	cmd := exec.Command("bash", "postgresql-setup.sh")
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func assertSharedBootstrapSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	var version, generation string
	if err := db.QueryRow(`SELECT version FROM DBSchemaVersion WHERE is_current`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if err := db.QueryRow(`SELECT writer_generation FROM DatabaseWriterCompatibility WHERE lock_id=1`).Scan(&generation); err != nil {
		t.Fatalf("read writer generation: %v", err)
	}
	if version != RequiredSchemaVersion || generation != WriterGeneration {
		t.Fatalf("markers = %q/%q, want %q/%q", version, generation, RequiredSchemaVersion, WriterGeneration)
	}
}

func TestPostgresSharedBootstrapRejectsArbitraryRole(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_reject_" + suffix
	role := "crowler_shared_reject_role_" + suffix
	password := "shared-reject-password"
	createSharedBootstrapDatabase(t, admin, databaseName)
	createSharedBootstrapRole(t, admin, role, password)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})
	before := rolePasswordHash(t, admin, role)

	output, err := runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "different-password", "off", nil))
	if err == nil {
		t.Fatalf("shared bootstrap accepted an arbitrary existing role: %s", output)
	}
	if !strings.Contains(output, "refuses an existing role") {
		t.Fatalf("unexpected bootstrap failure: %s", output)
	}
	if after := rolePasswordHash(t, admin, role); before != after {
		t.Fatal("refused shared bootstrap changed the existing role password")
	}
	target := openSharedBootstrapDB(t, databaseName)
	var tables int
	if err := target.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public'`).Scan(&tables); err != nil {
		t.Fatalf("count target tables: %v", err)
	}
	if tables != 0 {
		t.Fatalf("refused shared bootstrap created %d public tables", tables)
	}
}

func TestPostgresSharedBootstrapReusesOwnedRole(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_reuse_" + suffix
	role := "crowler_shared_reuse_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})

	output, err := runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "first-password", "off", nil))
	if err != nil {
		t.Fatalf("initial shared bootstrap: %v\n%s", err, output)
	}
	target := openSharedBootstrapDB(t, databaseName)
	assertSharedBootstrapSchema(t, target)
	before := rolePasswordHash(t, admin, role)

	// The role now owns the CROWler schema. A repeat with a different supplied
	// password must reuse it without silently rotating credentials.
	output, err = runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "second-password", "off", nil))
	if err != nil {
		t.Fatalf("repeat shared bootstrap: %v\n%s", err, output)
	}
	if after := rolePasswordHash(t, admin, role); before != after {
		t.Fatal("repeat shared bootstrap rotated the owned role password without explicit authorization")
	}
	var setDatabase int64
	var setConfig string
	if err := admin.QueryRow(`SELECT s.setdatabase, s.setconfig::text
		FROM pg_db_role_setting s
		JOIN pg_database d ON d.oid=s.setdatabase
		JOIN pg_roles r ON r.oid=s.setrole
		WHERE d.datname=$1 AND r.rolname=$2`, databaseName, role).Scan(&setDatabase, &setConfig); err != nil {
		t.Fatalf("read role database settings: %v", err)
	}
	if setDatabase == 0 || !strings.Contains(setConfig, "search_path=public") {
		t.Fatalf("shared role search_path is not database-scoped: database=%d config=%s", setDatabase, setConfig)
	}
}

func TestPostgresSharedBootstrapRotatesOnlyWhenExplicit(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_rotate_" + suffix
	role := "crowler_shared_rotate_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	createSharedBootstrapRole(t, admin, role, "old-password")
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})
	before := rolePasswordHash(t, admin, role)

	output, err := runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "new-password", "off",
		map[string]string{"CROWLER_DB_ROTATE_ROLE_PASSWORD": "yes"}))
	if err != nil {
		t.Fatalf("explicit rotation bootstrap: %v\n%s", err, output)
	}
	if after := rolePasswordHash(t, admin, role); before == after {
		t.Fatal("explicit rotation did not change the role password")
	}
	runtimeDB, err := sql.Open(DBPostgresStr, sharedBootstrapAdminDSN(t, databaseName))
	if err != nil {
		t.Fatalf("open runtime DSN template: %v", err)
	}
	_ = runtimeDB.Close()
	dsn, err := url.Parse(sharedBootstrapAdminDSN(t, databaseName))
	if err != nil {
		t.Fatalf("parse runtime DSN: %v", err)
	}
	dsn.User = url.UserPassword(role, "new-password")
	rotated, err := sql.Open(DBPostgresStr, dsn.String())
	if err != nil {
		t.Fatalf("open rotated role connection: %v", err)
	}
	t.Cleanup(func() { _ = rotated.Close() })
	if err := rotated.PingContext(context.Background()); err != nil {
		t.Fatalf("rotated role could not log in: %v", err)
	}
}

func TestPostgresSharedBootstrapRejectsWrongTargetDirectPSQL(t *testing.T) {
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql is not available")
	}
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_target_" + suffix
	role := "crowler_shared_target_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})

	args := []string{
		"-h", envOrDefault("DOCKER_POSTGRES_DB_HOST", "127.0.0.1"),
		"-p", envOrDefault("DOCKER_POSTGRES_DB_PORT", "5432"),
		"-U", os.Getenv("POSTGRES_USER"),
		"-d", envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"),
		"-v", "ON_ERROR_STOP=1",
		"-v", "POSTGRES_DB=" + databaseName,
		"-v", "CROWLER_DB_USER=" + role,
		"-v", "CROWLER_DB_PASSWORD=unused-password",
		"-v", "DB_TUNING=off",
		"-v", "DB_SHARED_BUFFERS=128MB",
		"-v", "DB_WORK_MEM=4MB",
		"-v", "DB_MAINTENANCE_WORK_MEM=64MB",
		"-v", "DB_EFFECTIVE_CACHE_SIZE=1GB",
		"-v", "DB_AUTOVACUUM_WORK_MEM=-1",
		"-v", "DB_MAX_WAL_SIZE=1GB",
		"-v", "DB_MAX_CONNECTIONS=100",
		"-f", "postgresql-setup.pgsql",
	}
	cmd := exec.Command("psql", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+os.Getenv("POSTGRES_PASSWORD"))
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("direct psql accepted a mismatched target database: %s", output)
	}
	if !strings.Contains(string(output), "target must match POSTGRES_DB") {
		t.Fatalf("unexpected direct psql failure: %s", output)
	}
	target := openSharedBootstrapDB(t, databaseName)
	var tables int
	if err := target.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public'`).Scan(&tables); err != nil {
		t.Fatalf("count target tables: %v", err)
	}
	if tables != 0 {
		t.Fatalf("mismatched direct psql created %d public tables", tables)
	}
}

func TestPostgresSharedBootstrapLocalTuning(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_local_" + suffix
	role := "crowler_shared_local_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})

	clusterNames := []string{"shared_buffers", "autovacuum_work_mem", "max_wal_size", "max_connections"}
	before := make(map[string]string, len(clusterNames))
	for _, name := range clusterNames {
		var value string
		if err := admin.QueryRow(`SELECT setting FROM pg_settings WHERE name=$1`, name).Scan(&value); err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		before[name] = value
	}
	output, err := runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "local-password", "local", nil))
	if err != nil {
		t.Fatalf("local shared bootstrap: %v\n%s", err, output)
	}
	target := openSharedBootstrapDB(t, databaseName)
	assertSharedBootstrapSchema(t, target)
	for _, name := range clusterNames {
		var value string
		if err := admin.QueryRow(`SELECT setting FROM pg_settings WHERE name=$1`, name).Scan(&value); err != nil {
			t.Fatalf("read %s after local setup: %v", name, err)
		}
		if value != before[name] {
			t.Fatalf("local setup changed cluster setting %s from %s to %s", name, before[name], value)
		}
	}
	var config string
	if err := admin.QueryRow(`SELECT string_agg(s.setconfig::text, ' ')
		FROM pg_db_role_setting s
		JOIN pg_database d ON d.oid=s.setdatabase
		WHERE d.datname=$1`, databaseName).Scan(&config); err != nil {
		t.Fatalf("read database-local settings: %v", err)
	}
	for _, want := range []string{"work_mem=4MB", "maintenance_work_mem=64MB", "effective_cache_size=1GB"} {
		if !strings.Contains(config, want) {
			t.Fatalf("database-local settings %q missing %q", config, want)
		}
	}
}

func TestPostgresDedicatedBootstrapKeepsTuning(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_dedicated_tuning_" + suffix
	role := "crowler_dedicated_tuning_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})

	output, err := runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "dedicated-password", "", nil))
	if err != nil {
		t.Fatalf("dedicated bootstrap: %v\n%s", err, output)
	}
	target := openSharedBootstrapDB(t, databaseName)
	assertSharedBootstrapSchema(t, target)

	var sharedBuffers, workMem, maintenanceWorkMem, effectiveCacheSize string
	var autovacuumWorkMem, maxWalSize, maxConnections string
	if err := admin.QueryRow(`SELECT
		current_setting('shared_buffers'),
		current_setting('work_mem'),
		current_setting('maintenance_work_mem'),
		current_setting('effective_cache_size'),
		current_setting('autovacuum_work_mem'),
		current_setting('max_wal_size'),
		current_setting('max_connections')`).Scan(
		&sharedBuffers, &workMem, &maintenanceWorkMem, &effectiveCacheSize,
		&autovacuumWorkMem, &maxWalSize, &maxConnections,
	); err != nil {
		t.Fatalf("read dedicated tuning: %v", err)
	}
	want := map[string]string{
		"shared_buffers":       "128MB",
		"work_mem":             "4MB",
		"maintenance_work_mem": "64MB",
		"effective_cache_size": "1GB",
		"autovacuum_work_mem":  "-1",
		"max_wal_size":         "1GB",
		"max_connections":      "100",
	}
	got := map[string]string{
		"shared_buffers":       sharedBuffers,
		"work_mem":             workMem,
		"maintenance_work_mem": maintenanceWorkMem,
		"effective_cache_size": effectiveCacheSize,
		"autovacuum_work_mem":  autovacuumWorkMem,
		"max_wal_size":         maxWalSize,
		"max_connections":      maxConnections,
	}
	for key, wantValue := range want {
		if got[key] != wantValue {
			t.Fatalf("dedicated tuning %s = %q, want %q", key, got[key], wantValue)
		}
	}
	var setDatabase int64
	var setConfig string
	if err := admin.QueryRow(`SELECT s.setdatabase, s.setconfig::text
		FROM pg_db_role_setting s
		JOIN pg_roles r ON r.oid=s.setrole
		WHERE r.rolname=$1`, role).Scan(&setDatabase, &setConfig); err != nil {
		t.Fatalf("read dedicated role settings: %v", err)
	}
	if setDatabase != 0 || !strings.Contains(setConfig, "search_path=public") {
		t.Fatalf("dedicated role search_path is not global: database=%d config=%s", setDatabase, setConfig)
	}
}

func runSharedBootstrapAsync(env []string) (string, error) {
	cmd := exec.Command("bash", "postgresql-setup.sh")
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	return string(output), err
}

func TestPostgresSharedBootstrapConcurrentSameDatabase(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_concurrent_" + suffix
	role := "crowler_shared_concurrent_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
	})

	type result struct {
		output string
		err    error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			output, err := runSharedBootstrapAsync(setupEnvironment(t, databaseName, role, "concurrent-password", "off", nil))
			results <- result{output: output, err: err}
		}()
	}
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err != nil {
			t.Fatalf("concurrent shared bootstrap %d failed: %v\n%s", i+1, got.err, got.output)
		}
	}
	target := openSharedBootstrapDB(t, databaseName)
	assertSharedBootstrapSchema(t, target)
	var tables int
	if err := target.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public'`).Scan(&tables); err != nil {
		t.Fatalf("count target tables: %v", err)
	}
	if tables == 0 {
		t.Fatal("concurrent shared bootstrap left the target without schema")
	}
}

func TestPostgresSharedBootstrapConcurrentRoleCollision(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseA := "crowler_shared_collision_a_" + suffix
	databaseB := "crowler_shared_collision_b_" + suffix
	role := "crowler_shared_collision_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseA)
	createSharedBootstrapDatabase(t, admin, databaseB)
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseA)
		dropSharedBootstrapDatabase(t, admin, databaseB)
		dropSharedBootstrapRole(t, admin, role)
	})

	type result struct {
		output string
		err    error
	}
	results := make(chan result, 2)
	go func() {
		output, err := runSharedBootstrapAsync(setupEnvironment(t, databaseA, role, "collision-password-a", "off", nil))
		results <- result{output: output, err: err}
	}()
	go func() {
		output, err := runSharedBootstrapAsync(setupEnvironment(t, databaseB, role, "collision-password-b", "off", nil))
		results <- result{output: output, err: err}
	}()
	successes, failures := 0, 0
	for i := 0; i < 2; i++ {
		got := <-results
		if got.err == nil {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 || failures != 1 {
		t.Fatalf("concurrent role collision outcomes = %d success/%d failure, want one each", successes, failures)
	}
	// Exactly one target must have a CROWler schema; the loser must not be
	// partially initialized.
	for _, name := range []string{databaseA, databaseB} {
		db := openSharedBootstrapDB(t, name)
		var tables int
		if err := db.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public'`).Scan(&tables); err != nil {
			t.Fatalf("count %s tables: %v", name, err)
		}
		if tables != 0 && tables < 70 {
			t.Fatalf("target %s has a partial schema: %d tables", name, tables)
		}
	}
}

func TestPostgresSharedBootstrapRejectsAdministrativeTargetDirectPSQL(t *testing.T) {
	if _, err := exec.LookPath("psql"); err != nil {
		t.Skip("psql is not available")
	}
	suffix := sharedBootstrapSuffix()
	role := "crowler_shared_admin_target_role_" + suffix
	createSharedBootstrapRole(t, openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex")), role, "unused-password")
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	t.Cleanup(func() { dropSharedBootstrapRole(t, admin, role) })

	args := []string{
		"-h", envOrDefault("DOCKER_POSTGRES_DB_HOST", "127.0.0.1"),
		"-p", envOrDefault("DOCKER_POSTGRES_DB_PORT", "5432"),
		"-U", os.Getenv("POSTGRES_USER"),
		"-d", "postgres",
		"-v", "ON_ERROR_STOP=1",
		"-v", "POSTGRES_DB=postgres",
		"-v", "CROWLER_DB_USER=" + role,
		"-v", "CROWLER_DB_PASSWORD=unused-password",
		"-v", "DB_TUNING=off",
		"-v", "DB_SHARED_BUFFERS=128MB",
		"-v", "DB_WORK_MEM=4MB",
		"-v", "DB_MAINTENANCE_WORK_MEM=64MB",
		"-v", "DB_EFFECTIVE_CACHE_SIZE=1GB",
		"-v", "DB_AUTOVACUUM_WORK_MEM=-1",
		"-v", "DB_MAX_WAL_SIZE=1GB",
		"-v", "DB_MAX_CONNECTIONS=100",
		"-f", "postgresql-setup.pgsql",
	}
	cmd := exec.Command("psql", args...)
	cmd.Env = append(os.Environ(), "PGPASSWORD="+os.Getenv("POSTGRES_PASSWORD"))
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("direct psql accepted the administrative postgres target: %s", output)
	}
	if !strings.Contains(string(output), "must not be an administrative database") {
		t.Fatalf("unexpected administrative-target failure: %s", output)
	}
}

func TestPostgresSharedBootstrapRejectsAdministrativeMembership(t *testing.T) {
	admin := openSharedBootstrapDB(t, envOrDefault("DOCKER_POSTGRES_DB_NAME", "SitesIndex"))
	suffix := sharedBootstrapSuffix()
	databaseName := "crowler_shared_member_" + suffix
	parentRole := "crowler_shared_admin_parent_" + suffix
	role := "crowler_shared_member_role_" + suffix
	createSharedBootstrapDatabase(t, admin, databaseName)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := admin.ExecContext(ctx, `CREATE ROLE `+pq.QuoteIdentifier(parentRole)+` CREATEROLE`); err != nil {
		t.Fatalf("create administrative parent role: %v", err)
	}
	if _, err := admin.ExecContext(ctx, `CREATE ROLE `+pq.QuoteIdentifier(role)+` LOGIN PASSWORD 'member-password'`); err != nil {
		t.Fatalf("create member role: %v", err)
	}
	if _, err := admin.ExecContext(ctx, `GRANT `+pq.QuoteIdentifier(parentRole)+` TO `+pq.QuoteIdentifier(role)); err != nil {
		t.Fatalf("grant administrative membership: %v", err)
	}
	t.Cleanup(func() {
		dropSharedBootstrapDatabase(t, admin, databaseName)
		dropSharedBootstrapRole(t, admin, role)
		dropSharedBootstrapRole(t, admin, parentRole)
	})
	output, err := runSharedBootstrap(t, setupEnvironment(t, databaseName, role, "member-password", "off", nil))
	if err == nil {
		t.Fatalf("shared bootstrap accepted a role with administrative membership: %s", output)
	}
	if !strings.Contains(output, "member of an administrative role") {
		t.Fatalf("unexpected membership rejection: %s", output)
	}
	target := openSharedBootstrapDB(t, databaseName)
	var tables int
	if err := target.QueryRow(`SELECT count(*) FROM pg_tables WHERE schemaname='public'`).Scan(&tables); err != nil {
		t.Fatalf("count target tables: %v", err)
	}
	if tables != 0 {
		t.Fatalf("membership refusal created %d public tables", tables)
	}
}
