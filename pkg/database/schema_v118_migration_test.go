package database

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

// TestSchemaV118ReleaseGateFiles pins the 1.18 contract: every engine's file
// advances both markers after verifying a complete 1.17 schema, and none of
// them changes a table, column, index, trigger or function.
func TestSchemaV118ReleaseGateFiles(t *testing.T) {
	t.Parallel()

	files := []string{
		"db_migrations/postgresql-migration-v1.18.pgsql",
		"db_migrations/sqlite-migration-v1.18.sqlite3",
		"db_migrations/mysql-migration-v1.18.mysql",
	}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		text := string(content)
		// The SQLite prerequisite guard uses a transaction-local temporary
		// table. It is not a persistent schema object; ignore its setup and
		// cleanup statements when asserting that the release gate is
		// marker-only.
		scanText := strings.Join(filterTempGuardLines(strings.Split(text, "\n")), "\n")
		for _, want := range []string{
			"1.18",
			"1.17",
			"verified-ownership-v1.18",
			"DatabaseWriterCompatibility",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s missing %q", file, want)
			}
		}
		for _, forbidden := range []string{
			"CREATE TABLE",
			"ALTER TABLE",
			"DROP TABLE",
			"CREATE TRIGGER",
			"DROP TRIGGER",
			"CREATE OR REPLACE FUNCTION",
			"CREATE INDEX ",
			"CREATE UNIQUE INDEX ",
		} {
			if strings.Contains(scanText, forbidden) {
				t.Errorf("%s must be a marker-only release gate but contains %q", file, forbidden)
			}
		}
	}
}

// TestSQLiteV118MigrationGate applies the real SQLite 1.18 file to a 1.17
// marker state, proves idempotency, and proves that an older schema is refused
// before either marker changes.
func TestSQLiteV118MigrationGate(t *testing.T) {
	setup, err := os.ReadFile("sqlite-setup.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	release, err := os.ReadFile("db_migrations/sqlite-migration-v1.18.sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open(DBSQLiteStr, filepath.Join(t.TempDir(), "v118-migration.db"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(string(setup)); err != nil {
		t.Fatalf("apply clean-install schema: %v", err)
	}
	if _, err := db.Exec(`UPDATE DBSchemaVersion SET version='1.17', is_current=1 WHERE is_current=1;
		UPDATE DatabaseWriterCompatibility SET writer_generation='verified-ownership-v1.17' WHERE lock_id=1;`); err != nil {
		t.Fatalf("prepare 1.17 markers: %v", err)
	}
	if _, err := db.Exec(string(release)); err != nil {
		t.Fatalf("apply v1.18 release gate: %v", err)
	}
	assertSQLiteMarkers(t, db, "1.18", "verified-ownership-v1.18")
	if _, err := db.Exec(string(release)); err != nil {
		t.Fatalf("repeat v1.18 release gate: %v", err)
	}
	assertSQLiteMarkers(t, db, "1.18", "verified-ownership-v1.18")

	if _, err := db.Exec(`UPDATE DBSchemaVersion SET version='1.16', is_current=1 WHERE is_current=1;
		UPDATE DatabaseWriterCompatibility SET writer_generation='verified-ownership-v1.17' WHERE lock_id=1;`); err != nil {
		t.Fatalf("simulate 1.16 marker: %v", err)
	}
	if _, err := db.Exec(string(release)); err == nil {
		t.Fatal("v1.18 accepted a 1.16 schema")
	}
	assertSQLiteMarkers(t, db, "1.16", "verified-ownership-v1.17")
}

func assertSQLiteMarkers(t *testing.T, db *sql.DB, wantVersion, wantGeneration string) {
	t.Helper()
	var version, generation string
	if err := db.QueryRow(`SELECT version FROM DBSchemaVersion WHERE is_current=1`).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if err := db.QueryRow(`SELECT writer_generation FROM DatabaseWriterCompatibility WHERE lock_id=1`).Scan(&generation); err != nil {
		t.Fatalf("read writer generation: %v", err)
	}
	if version != wantVersion || generation != wantGeneration {
		t.Fatalf("markers = %q/%q, want %q/%q", version, generation, wantVersion, wantGeneration)
	}
}

func filterTempGuardLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.Contains(line, "_crowler_v118_guard") {
			continue
		}
		out = append(out, line)
	}
	return out
}
