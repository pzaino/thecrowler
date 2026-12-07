-- ============================================================================
-- CROWler schema migration: 1.17 -> 1.18 (PostgreSQL)
-- ============================================================================
-- Target: schema 1.18, writer generation verified-ownership-v1.18.
-- Source: an existing 1.17 database, or 1.18 for a repeatable re-run.
-- Prerequisite: every earlier PostgreSQL migration, in order (v1.08 through
-- v1.17). This file alone does not upgrade an older database.
-- Engine: PostgreSQL (17 is the release primary).
-- Transaction: the whole file is one BEGIN ... COMMIT. Any error rolls the
-- whole migration back; nothing is half-applied.
--
-- 1.18 is the 2.3.2 release schema gate. The 2.3.2 integration contracts
-- (shared PostgreSQL bootstrap, structured source identity, bounded source
-- page results) use objects already present in 1.17, so this migration adds no
-- table, column or index. It advances the release markers so a 2.3.2 deployment
-- cannot silently share a database with an older writer.
--
-- Requires: a role that can update DBSchemaVersion and
-- DatabaseWriterCompatibility (normally the database owner or an
-- administrator). Take a backup first:
--   pg_dump --format=custom --file=crowler-before-1.18.dump "$PGDATABASE"
--
-- CLI (preferred):
--   PGOPTIONS='-c lock_timeout=5s' psql -X -v ON_ERROR_STOP=1 \
--     -f postgresql-migration-v1.18.pgsql
-- lock_timeout bounds each lock wait, not the total run time.
--
-- Postchecks:
--   SELECT version FROM DBSchemaVersion WHERE is_current;                    -- 1.18
--   SELECT writer_generation FROM DatabaseWriterCompatibility WHERE lock_id = 1;
--                                                               -- verified-ownership-v1.18
--
-- Rollback: on error the transaction rolls back. After a successful upgrade,
-- restore the backup and restart the previous writer; do not point a 1.17
-- writer at a database stamped 1.18.
--
-- Full guide: docs/database-migrations.md
-- ============================================================================
BEGIN;

LOCK TABLE DBSchemaVersion IN EXCLUSIVE MODE;
DO $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM DBSchemaVersion WHERE is_current AND version IN ('1.17', '1.18')) THEN
    RAISE EXCEPTION 'v1.18 requires schema version 1.17 (or 1.18 for a repeat run)';
  END IF;
  IF to_regclass('public.sourceownership') IS NULL
     OR to_regclass('public.crawlapprovals') IS NULL
     OR to_regclass('public.crawlproposals') IS NULL THEN
    RAISE EXCEPTION 'v1.18 requires the complete 1.17 ownership and crawl-approval objects; apply every earlier migration first';
  END IF;
END $$;

UPDATE DBSchemaVersion SET is_current = FALSE;
INSERT INTO DBSchemaVersion(version, description, is_current)
VALUES ('1.18', 'CROWler 2.3.2 integration release schema', TRUE)
ON CONFLICT (version) DO UPDATE
  SET description = EXCLUDED.description,
      is_current = TRUE;

INSERT INTO DatabaseWriterCompatibility(lock_id, writer_generation)
VALUES (1, 'verified-ownership-v1.18')
ON CONFLICT (lock_id) DO UPDATE
  SET writer_generation = EXCLUDED.writer_generation;

COMMIT;
