-- PostgreSQL setup script for the search engine database.
-- Adjusted for better performance and best practices.

-- To run this setup script manually from a PostgreSQL UI
-- Define the following variables in psql replacing their values
-- with your own and then run the script.
--\set POSTGRES_DB 'SitesIndex'
--\set CROWLER_DB_USER 'your_username'
--\set CROWLER_DB_PASSWORD 'your_password'

-- Tuning modes:
--   on / cluster  apply the historical dedicated-cluster settings (default);
--   local         apply only the settings PostgreSQL allows per database;
--   off           apply no tuning at all (shared cluster).
-- The shell wrapper exposes CROWLER_DB_TUNING. The conditional defaults to
-- "on", so a direct psql invocation that omits the variable keeps the
-- historical dedicated-container behaviour.
\if :{?DB_TUNING}
\else
\set DB_TUNING on
\endif

SELECT lower(:'DB_TUNING') IN ('on', 'cluster') AS db_tuning_cluster,
       lower(:'DB_TUNING') = 'local'           AS db_tuning_local,
       lower(:'DB_TUNING') = 'off'             AS db_tuning_off,
       lower(:'DB_TUNING') IN ('on', 'cluster', 'local', 'off') AS db_tuning_valid
\gset

\if :db_tuning_valid
\else
\echo 'CROWler database setup: invalid DB_TUNING value (expected on, cluster, local or off)'
SELECT 1 / 0;
\q
\endif

SELECT NOT :'db_tuning_cluster'::boolean AS db_shared_mode \gset

\if :{?DB_REUSE_EXISTING_ROLE}
\else
\set DB_REUSE_EXISTING_ROLE false
\endif

\if :{?DB_ROTATE_ROLE_PASSWORD}
\else
\set DB_ROTATE_ROLE_PASSWORD false
\endif

-- Shared mode is an explicit opt-in. Validate the actual connection target and
-- runtime role before any schema, role, grant or configuration mutation. The
-- shell wrapper performs the same checks, but direct psql callers must not be
-- able to bypass them.
\if :db_shared_mode
SELECT (current_database() = :'POSTGRES_DB' AND current_database() NOT IN ('postgres', 'template0', 'template1')) AS db_shared_target_ok,
       current_user <> :'CROWLER_DB_USER' AS db_shared_role_not_session_user,
       NOT COALESCE((
           SELECT rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls
           FROM pg_roles WHERE rolname = :'CROWLER_DB_USER'
       ), FALSE) AS db_shared_role_unprivileged,
       NOT EXISTS (
           SELECT 1
           FROM pg_auth_members m
           JOIN pg_roles member_role ON member_role.oid = m.member
           JOIN pg_roles granted_role ON granted_role.oid = m.roleid
           WHERE member_role.rolname = :'CROWLER_DB_USER'
             AND (granted_role.rolsuper OR granted_role.rolcreaterole)
       ) AS db_shared_role_no_admin_membership,
       (
           NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = :'CROWLER_DB_USER')
           OR EXISTS (
               SELECT 1
               FROM pg_class c
               JOIN pg_namespace n ON n.oid = c.relnamespace
               WHERE n.nspname = 'public'
                 AND c.relname IN ('sources', 'dbschemaversion')
                 AND pg_get_userbyid(c.relowner) = :'CROWLER_DB_USER'
           )
           OR :'DB_REUSE_EXISTING_ROLE'::boolean
           OR :'DB_ROTATE_ROLE_PASSWORD'::boolean
       ) AS db_shared_role_reusable
\gset

\if :db_shared_target_ok
\else
\echo 'CROWler database setup: shared mode target must match POSTGRES_DB and must not be an administrative database'
SELECT 1 / 0;
\q
\endif

\if :db_shared_role_not_session_user
\else
\echo 'CROWler database setup: shared mode requires an administrative setup session distinct from the CROWler runtime role'
SELECT 1 / 0;
\q
\endif

\if :db_shared_role_unprivileged
\else
\echo 'CROWler database setup: shared mode refuses a superuser, CREATEROLE, CREATEDB, replication or BYPASSRLS runtime role'
SELECT 1 / 0;
\q
\endif

\if :db_shared_role_no_admin_membership
\else
\echo 'CROWler database setup: shared mode refuses a runtime role that is a member of an administrative role'
SELECT 1 / 0;
\q
\endif

\if :db_shared_role_reusable
\else
\echo 'CROWler database setup: shared mode refuses an existing role that is not the CROWler owner; set CROWLER_DB_REUSE_EXISTING_ROLE=yes to reuse a pre-provisioned role'
SELECT 1 / 0;
\q
\endif
\endif

-- Serialize concurrent installers on the same database. A session advisory
-- lock is released automatically if this psql session exits or the
-- setup fails, so a crashed run cannot leave a permanent lock behind.
SELECT pg_advisory_lock(hashtext('thecrowler:postgresql-setup')::bigint);

CREATE OR REPLACE FUNCTION pg_temp.manage_user(
    crowler_db_user text,
    crowler_db_password text,
    shared_mode boolean,
    allow_existing boolean,
    rotate_password boolean
)
RETURNS void AS
$$
DECLARE
    role_exists boolean;
    owns_crowler_objects boolean;
BEGIN
    SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = crowler_db_user)
      INTO role_exists;

    IF NOT role_exists THEN
        -- Use identifier quoting so reserved words, case and spaces cannot
        -- change the role that is created.
        EXECUTE format('CREATE USER %I WITH ENCRYPTED PASSWORD %L',
                       crowler_db_user, crowler_db_password);
        RETURN;
    END IF;

    IF NOT shared_mode THEN
        -- Historical dedicated-container behaviour: an existing runtime role
        -- is managed by the bootstrap, including its password.
        EXECUTE format('ALTER USER %I WITH ENCRYPTED PASSWORD %L',
                       crowler_db_user, crowler_db_password);
        RETURN;
    END IF;

    IF rotate_password THEN
        EXECUTE format('ALTER USER %I WITH ENCRYPTED PASSWORD %L',
                       crowler_db_user, crowler_db_password);
        RETURN;
    END IF;

    SELECT EXISTS (
        SELECT 1
        FROM pg_class c
        JOIN pg_namespace n ON n.oid = c.relnamespace
        WHERE n.nspname = 'public'
          AND c.relname IN ('sources', 'dbschemaversion')
          AND pg_get_userbyid(c.relowner) = crowler_db_user
    ) INTO owns_crowler_objects;

    IF allow_existing OR owns_crowler_objects THEN
        -- Reuse a pre-provisioned dedicated role without changing its
        -- credentials. The caller explicitly selected shared mode.
        RETURN;
    END IF;

    RAISE EXCEPTION
        'shared mode refuses existing role % because it is not the CROWler owner; set CROWLER_DB_REUSE_EXISTING_ROLE=yes to reuse a pre-provisioned role',
        crowler_db_user;
END;
$$ LANGUAGE plpgsql;

-- This file is the clean-install bootstrap, not a general migration runner.
-- Refuse partial, older and newer CROWler databases before creating anything.
-- An existing current (1.18) schema may be replayed idempotently.
DO $$
DECLARE
    current_version text;
BEGIN
    IF to_regclass('public.dbschemaversion') IS NOT NULL THEN
        SELECT version INTO current_version
        FROM dbschemaversion
        WHERE is_current
        LIMIT 1;

        IF current_version IS NULL THEN
            RAISE EXCEPTION
                'CROWler bootstrap refused: DBSchemaVersion exists but has no current marker; run the supported migration/repair procedure';
        END IF;
        IF current_version <> '1.18' THEN
            RAISE EXCEPTION
                'CROWler bootstrap refused: database schema is %, expected 1.18. Stop the old writers and apply the supported migrations; do not replay the clean-install bootstrap.',
                current_version;
        END IF;
    ELSIF to_regclass('public.sources') IS NOT NULL THEN
        RAISE EXCEPTION
            'CROWler bootstrap refused: partial CROWler objects exist without a DBSchemaVersion marker; run the supported repair/migration procedure';
    END IF;
END $$;

\if :db_shared_mode
-- Shared mode must not run schema DDL before the runtime role is known to be
-- safe to create or reuse. pg_temp keeps this helper out of the persistent
-- schema even when the role policy rejects the install.
SELECT pg_temp.manage_user(
    :'CROWLER_DB_USER',
    :'CROWLER_DB_PASSWORD',
    :'db_shared_mode'::boolean,
    :'DB_REUSE_EXISTING_ROLE'::boolean,
    :'DB_ROTATE_ROLE_PASSWORD'::boolean
);
\endif

--------------------------------------------------------------------------------
-- Helper functions

-- Creates a function to update the last_updated_at column
CREATE OR REPLACE FUNCTION update_last_updated_at_column()
RETURNS TRIGGER AS $$
BEGIN
    NEW.last_updated_at = CURRENT_TIMESTAMP;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE EXTENSION IF NOT EXISTS pg_trgm;

--------------------------------------------------------------------------------
-- Authentication and authorization tables
-- CROWler authentication and authorization schema.
CREATE TABLE IF NOT EXISTS Users (
    user_id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    username TEXT NOT NULL UNIQUE,
    email TEXT UNIQUE,
    password_hash TEXT,
    external_subject TEXT,
    external_issuer TEXT,
    disabled BOOLEAN NOT NULL DEFAULT FALSE,
    credential_version BIGINT NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS AuthRoles (
    role_id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    description TEXT
);

CREATE TABLE IF NOT EXISTS AuthScopes (
    scope_id BIGSERIAL PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    description TEXT
);

CREATE TABLE IF NOT EXISTS UserRoles (
    user_id BIGINT NOT NULL REFERENCES Users(user_id) ON DELETE CASCADE,
    role_id BIGINT NOT NULL REFERENCES AuthRoles(role_id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, role_id)
);

CREATE TABLE IF NOT EXISTS UserScopes (
    user_id BIGINT NOT NULL REFERENCES Users(user_id) ON DELETE CASCADE,
    scope_id BIGINT NOT NULL REFERENCES AuthScopes(scope_id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, scope_id)
);

CREATE TABLE IF NOT EXISTS RoleScopes (
    role_id BIGINT NOT NULL REFERENCES AuthRoles(role_id) ON DELETE CASCADE,
    scope_id BIGINT NOT NULL REFERENCES AuthScopes(scope_id) ON DELETE CASCADE,
    PRIMARY KEY (role_id, scope_id)
);

CREATE TABLE IF NOT EXISTS AuthRevokedTokens (
    token_id TEXT PRIMARY KEY,
    user_id BIGINT REFERENCES Users(user_id) ON DELETE SET NULL,
    revoked_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at TIMESTAMPTZ NOT NULL,
    reason TEXT
);

CREATE INDEX IF NOT EXISTS idx_auth_revoked_tokens_expires_at ON AuthRevokedTokens(expires_at);
CREATE INDEX IF NOT EXISTS idx_users_external_identity ON Users(external_issuer, external_subject);

-- Default API authorization roles and scopes.
INSERT INTO AuthRoles (name, description) VALUES
    ('superadmin', 'Can administer all CROWler API, events, console, account, role, and scope endpoints.'),
    ('admin', 'Can access all services/events endpoints, all services/api endpoints, and console endpoints except account administration.'),
    ('superuser', 'Can access all services/events endpoints, all services/api non-console endpoints, and only the add-source console endpoint.'),
    ('user', 'Can access services/api non-console endpoints only.')
ON CONFLICT (name) DO UPDATE SET description = EXCLUDED.description;

INSERT INTO AuthScopes (name, description) VALUES
    ('api:*', 'Access all services/api endpoints.'),
    ('api:read', 'Access non-console services/api endpoints.'),
    ('api:console', 'Access services/api console endpoints.'),
    ('api:console:source:add', 'Add new sources through the services/api console.'),
    ('api:console:accounts', 'Administer local authentication and authorization records.'),
    ('events:*', 'Access all services/events endpoints.')
ON CONFLICT (name) DO UPDATE SET description = EXCLUDED.description;

INSERT INTO RoleScopes (role_id, scope_id)
SELECT r.role_id, s.scope_id
FROM AuthRoles r
JOIN AuthScopes s ON (
    (r.name = 'superadmin' AND s.name IN ('api:*', 'api:console', 'api:console:accounts', 'api:console:source:add', 'events:*')) OR
    (r.name = 'admin' AND s.name IN ('api:*', 'api:console', 'api:console:source:add', 'events:*')) OR
    (r.name = 'superuser' AND s.name IN ('api:read', 'api:console:source:add', 'events:*')) OR
    (r.name = 'user' AND s.name IN ('api:read'))
)
ON CONFLICT DO NOTHING;

--------------------------------------------------------------------------------
-- Database Tables setup

-- Database Schema Versioning table to keep track of the schema versions and changes
CREATE TABLE IF NOT EXISTS DBSchemaVersion (
    schema_version_id BIGSERIAL PRIMARY KEY,

    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,

    version TEXT NOT NULL UNIQUE,          -- e.g. "1.5", "1.6", "1.8"
    description TEXT,

    is_current BOOLEAN NOT NULL DEFAULT TRUE
);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM DBSchemaVersion WHERE version = '1.18'
    ) THEN
        INSERT INTO DBSchemaVersion (version, description)
        VALUES ('1.18', 'CROWler DB schema version 1.18');
    END IF;
END
$$;
UPDATE DBSchemaVersion SET is_current = (version = '1.18');
CREATE UNIQUE INDEX IF NOT EXISTS uq_dbschemaversion_one_current
    ON DBSchemaVersion (is_current) WHERE is_current = TRUE;
----------------------------------------------------------------


----------------------------------------------------------------
-- System Status Operations table to keep track of the system status and operations
-- Status table to track the runtime status of agents and operations
CREATE TABLE IF NOT EXISTS Status (
    status_sha256 CHAR(64) PRIMARY KEY,     -- SHA256 identifier of this status entry

    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,

    parent_status_sha256 CHAR(64),          -- previous status in the chain (optional)

    agent_id TEXT,                          -- identifier of the agent/engine
    source_id BIGINT,                       -- optional relation to a source
    operation_type TEXT,                    -- e.g. crawl, scrape, detect, plugin

    status TEXT NOT NULL,                   -- e.g. "thinking", "processing", "waiting"
    progress NUMERIC CHECK (progress IS NULL OR (progress >= 0 AND progress <= 1)),

    details JSONB NOT NULL                  -- arbitrary runtime information
);

-- Add foreign key constraint to link parent_status_sha256 to status_sha256 in the same table
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'fk_status_parent'
          AND conrelid = 'status'::regclass
    ) THEN
        ALTER TABLE Status
        ADD CONSTRAINT fk_status_parent
        FOREIGN KEY (parent_status_sha256)
        REFERENCES Status(status_sha256)
        ON DELETE SET NULL;
    END IF;
END
$$;

-- System Status Operations table indexes for better performance
CREATE INDEX IF NOT EXISTS idx_status_agent
ON Status(agent_id);

CREATE INDEX IF NOT EXISTS idx_status_source
ON Status(source_id);

CREATE INDEX IF NOT EXISTS idx_status_created
ON Status(created_at DESC);

CREATE INDEX IF NOT EXISTS idx_status_details
ON Status USING gin(details jsonb_path_ops);

-- update timestamp trigger
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_status_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_status_last_updated_before_update
        BEFORE UPDATE ON Status
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;
----------------------------------------------------------------


----------------------------------------------------------------

----------------------------------------------------------------
-- Durable operator approvals for the crawl-request authorization path.
-- The table is an immutable audit record plus a revocation state. It is
-- intentionally not foreign-keyed to Sources/Users so historical approvals
-- survive source/user lifecycle changes; issuance validates those references
-- while they are live.
CREATE TABLE IF NOT EXISTS CrawlApprovals (
    approval_id CHAR(64) PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,

    proposal_sha256 CHAR(64) NOT NULL,
    request_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    principal_user_id BIGINT NOT NULL,
    source_id BIGINT NOT NULL,
    operation_type TEXT NOT NULL,

    issuer TEXT NOT NULL,
    issued_by_user_id BIGINT NOT NULL,
    issued_by TEXT NOT NULL,
    issued_by_issuer TEXT NOT NULL,
    approved_by_user_id BIGINT NOT NULL,
    approved_by TEXT NOT NULL,
    approved_by_issuer TEXT NOT NULL,
    approval_sha256 CHAR(64) NOT NULL,

    proposal_expires_at TIMESTAMPTZ NOT NULL,
    approved_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,

    revoked_at TIMESTAMPTZ,
    revoked_by_user_id BIGINT,
    revoked_by TEXT,
    revocation_reason TEXT,

    CONSTRAINT uq_crawlapprovals_logical UNIQUE
        (request_id, run_id, principal_user_id, source_id, operation_type),
    CONSTRAINT chk_crawlapprovals_hashes CHECK (
        approval_id ~ '^[0-9a-f]{64}$' AND
        proposal_sha256 ~ '^[0-9a-f]{64}$' AND
        approval_sha256 ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_crawlapprovals_lifetime CHECK (expires_at > approved_at),
    CONSTRAINT chk_crawlapprovals_max_lifetime
        CHECK (expires_at <= approved_at + INTERVAL '24 hours')
);

CREATE INDEX IF NOT EXISTS idx_crawlapprovals_source
ON CrawlApprovals(source_id, expires_at);

CREATE INDEX IF NOT EXISTS idx_crawlapprovals_principal
ON CrawlApprovals(principal_user_id, expires_at);

CREATE INDEX IF NOT EXISTS idx_crawlapprovals_request
ON CrawlApprovals(run_id, request_id);

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_crawlapprovals_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_crawlapprovals_last_updated_before_update
        BEFORE UPDATE ON CrawlApprovals
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;


----------------------------------------------------------------
-- Durable crawl proposals. A proposal is created by the trusted agent
-- runtime before any scheduling mutation and is the restart-safe anchor used
-- by operator approval and submission. Approval state remains in
-- CrawlApprovals; this table records proposal provenance and lifecycle.
CREATE TABLE IF NOT EXISTS CrawlProposals (
    request_id CHAR(64) PRIMARY KEY,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,

    run_id TEXT NOT NULL,
    tool_call_id TEXT NOT NULL,
    agent_id TEXT NOT NULL,
    owner TEXT NOT NULL,
    principal_user_id BIGINT NOT NULL,
    source_id BIGINT NOT NULL,
    operation_type TEXT NOT NULL,
    proposal_sha256 CHAR(64) NOT NULL,
    trace_id TEXT NOT NULL DEFAULT '',
    max_requests INTEGER NOT NULL,
    budget_window_seconds BIGINT NOT NULL,
    policy_json TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending',
    expires_at TIMESTAMPTZ NOT NULL,
    submitted_at TIMESTAMPTZ,
    operation_id TEXT,

    CONSTRAINT uq_crawlproposals_logical UNIQUE
        (run_id, tool_call_id, source_id, operation_type),
    CONSTRAINT chk_crawlproposals_hashes CHECK (
        request_id ~ '^[0-9a-f]{64}$' AND proposal_sha256 ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_crawlproposals_state CHECK (
        state IN ('pending', 'submitted', 'expired', 'denied')
    )
);

CREATE INDEX IF NOT EXISTS idx_crawlproposals_run_request
ON CrawlProposals(run_id, request_id);

CREATE INDEX IF NOT EXISTS idx_crawlproposals_principal
ON CrawlProposals(principal_user_id, expires_at);

CREATE INDEX IF NOT EXISTS idx_crawlproposals_source
ON CrawlProposals(source_id, expires_at);

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_crawlproposals_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_crawlproposals_last_updated_before_update
        BEFORE UPDATE ON CrawlProposals
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- InformationSeeds table stores the seed information for the crawler
CREATE TABLE IF NOT EXISTS InformationSeed (
    information_seed_id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    category_id BIGINT DEFAULT 0 NOT NULL,      -- The category of the information seed.
    usr_id BIGINT DEFAULT 0 NOT NULL,           -- The user that created the information seed
    information_seed VARCHAR(256) NOT NULL,     -- The size of an information seed is limited to 256
                                                -- characters due to the fact that it's used to dork
                                                -- search engines for sources that may be related to
                                                -- the information seed.
    config JSONB                                -- Stores JSON document with all details about
                                                -- the information seed configuration for the crawler
);

-- Lifecycle columns are added with guarded ALTER statements so existing
-- InformationSeed tables are upgraded in place without dropping seed data.
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS status VARCHAR(50) DEFAULT 'new' NOT NULL;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS priority VARCHAR(64) DEFAULT '' NOT NULL;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS engine VARCHAR(256) DEFAULT '' NOT NULL;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS last_processed_at TIMESTAMPTZ;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS last_error TEXT;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS last_error_at TIMESTAMPTZ;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS disabled BOOLEAN DEFAULT FALSE;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS attempts INTEGER DEFAULT 0 NOT NULL;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS claim_token VARCHAR(64);
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS fencing_token BIGINT DEFAULT 0 NOT NULL;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS lease_expires_at TIMESTAMPTZ;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS heartbeat_at TIMESTAMPTZ;
ALTER TABLE InformationSeed ADD COLUMN IF NOT EXISTS next_retry_at TIMESTAMPTZ;

-- InformationSeedCandidate stores durable audit evidence for every accepted or
-- rejected candidate decision. Rejected rows are intentionally persisted here
-- instead of Sources so rejected candidates never enter the crawl frontier.
CREATE TABLE IF NOT EXISTS InformationSeedCandidate (
    information_seed_candidate_id BIGSERIAL PRIMARY KEY,
    information_seed_id BIGINT NOT NULL REFERENCES InformationSeed(information_seed_id) ON DELETE CASCADE,
    normalized_url VARCHAR(2048) NOT NULL,
    host VARCHAR(255),
    provider VARCHAR(255),
    query TEXT,
    rank INTEGER DEFAULT 0 NOT NULL,
    score DOUBLE PRECISION DEFAULT 0 NOT NULL,
    decision_status VARCHAR(32) NOT NULL CHECK (decision_status IN ('accepted', 'rejected')),
    rejection_reason TEXT DEFAULT '' NOT NULL,
    metadata JSONB,
    run_attempt INTEGER DEFAULT 0 NOT NULL,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (information_seed_id, normalized_url, provider, query, rank, run_attempt)
);
CREATE INDEX IF NOT EXISTS idx_informationseedcandidate_seed
ON InformationSeedCandidate(information_seed_id, run_attempt DESC, last_updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_informationseedcandidate_decision
ON InformationSeedCandidate(decision_status);
CREATE INDEX IF NOT EXISTS idx_informationseedcandidate_seed_decision
ON InformationSeedCandidate(information_seed_id, decision_status, run_attempt DESC);
CREATE INDEX IF NOT EXISTS idx_informationseedcandidate_host
ON InformationSeedCandidate(host);
CREATE INDEX IF NOT EXISTS idx_informationseedcandidate_provider
ON InformationSeedCandidate(provider);
CREATE INDEX IF NOT EXISTS idx_informationseedcandidate_normalized_url
ON InformationSeedCandidate(normalized_url);
----------------------------------------------------------------


----------------------------------------------------------------
-- Sources table stores the URLs or the information's seed to be crawled
CREATE TABLE IF NOT EXISTS Sources (
    source_id BIGSERIAL PRIMARY KEY,
    source_uid VARCHAR(64) NOT NULL,            -- SHA-256 identifier derived from source name and URL.
    name VARCHAR(255),                          -- The name of the source.
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ,
    usr_id BIGINT DEFAULT 0 NOT NULL,           -- The user that created the source.
    category_id BIGINT DEFAULT 0 NOT NULL,      -- The category of the source.
    url TEXT NOT NULL UNIQUE,                   -- The Source URL.
    priority VARCHAR(64) DEFAULT '' NOT NULL,   -- The priority of the source (e.g., 'low', 'medium', 'high', or even custom strings).
    sub_priority INTEGER DEFAULT 0 NOT NULL,    -- The sub-priority of the source, used for finer-grained prioritization within the update_source function.
    status VARCHAR(50) DEFAULT 'new' NOT NULL,  -- All new sources are set to 'new' by default.
    engine VARCHAR(256) DEFAULT '' NOT NULL,    -- The engine crawling the source.
    last_crawled_at TIMESTAMPTZ,                -- The last time the source was crawled.
    last_error TEXT,                            -- Last error message that occurred during crawling.
    last_error_at TIMESTAMPTZ,                  -- The date/time of the last error occurred.
    restricted INTEGER DEFAULT 0 NOT NULL,      -- 0 = fully restricted (just this URL - default)
                                                -- 1 = l3 domain restricted (everything within this
                                                --     URL l3 domain)
                                                -- 2 = l2 domain restricted
                                                -- 3 = l1 domain restricted
                                                -- 4 = no restrictions
    disabled BOOLEAN DEFAULT FALSE,             -- If the automatic re-crawling/re-scanning of the
                                                -- source is disabled.
    flags INTEGER DEFAULT 0 NOT NULL,           -- Bitwise flags for the source (used for various
                                                -- purposes, included but not limited to the Rules).
    config JSONB,                               -- Source config payload, stores JSON document with
                                                -- all details about the source configuration for
                                                -- the crawling process.
    details JSONB                               -- Source payload, stores JSON document with
                                                -- all details about the source state.
                                                -- This is different than the config!
                                                -- For instance, in here the CROWler itself stores
                                                -- data like the stage of the crawling for
                                                -- multi-stage crawls etc.
);

CREATE INDEX IF NOT EXISTS idx_sources_priority_sub_priority
ON Sources(priority, sub_priority DESC, source_id ASC);

----------------------------------------------------------------
-- SourceOwnership records verified, authoritative source ownership.
-- Sources.usr_id remains the persisted owner identifier, but a source is only
-- eligible for authenticated owner mutations and agent scheduling when this
-- table contains a matching verified row. Historical rows without a provenance
-- record remain legacy/unverified until an administrator verifies them.
CREATE TABLE IF NOT EXISTS SourceOwnership (
    source_id BIGINT PRIMARY KEY,
    user_id BIGINT NOT NULL,
    verified_at TIMESTAMPTZ NOT NULL,
    verified_by_user_id BIGINT NOT NULL,
    verified_by TEXT NOT NULL,
    verification_method TEXT NOT NULL,
    verification_reason TEXT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT chk_sourceownership_user CHECK (user_id > 0),
    CONSTRAINT chk_sourceownership_verifier CHECK (verified_by_user_id > 0)
);

CREATE INDEX IF NOT EXISTS idx_sourceownership_user
ON SourceOwnership(user_id);

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_sourceownership_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_sourceownership_last_updated_before_update
        BEFORE UPDATE ON SourceOwnership
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

--------------------------------------------------------------------------------

--------------------------------------------------------------------------------
-- Durable email ingestion checkpoints and bounded message reconciliation state.
CREATE TABLE IF NOT EXISTS EmailMailboxState (
    source_id BIGINT NOT NULL,
    provider VARCHAR(64) NOT NULL,
    account_key VARCHAR(191) NOT NULL,
    mailbox_key VARCHAR(191) NOT NULL,
    cursor_token TEXT NOT NULL DEFAULT '',
    cursor_history_id VARCHAR(20) NOT NULL DEFAULT '0',
    cursor_uid BIGINT NOT NULL DEFAULT 0 CHECK (cursor_uid BETWEEN 0 AND 4294967295),
    cursor_uid_validity BIGINT NOT NULL DEFAULT 0 CHECK (cursor_uid_validity BETWEEN 0 AND 4294967295),
    checkpoint_schema_version INTEGER NOT NULL DEFAULT 1 CHECK (checkpoint_schema_version > 0),
    config_fingerprint VARCHAR(128) NOT NULL DEFAULT '',
    message_status VARCHAR(32) CHECK (message_status IS NULL OR message_status IN ('discovered', 'fetched', 'parsed', 'normalized', 'attachments_processed', 'links_enqueued', 'completed', 'retryable_failure', 'permanent_failure')),
    content_hash VARCHAR(255) NOT NULL DEFAULT '',
    error_count BIGINT NOT NULL DEFAULT 0 CHECK (error_count >= 0),
    last_error VARCHAR(2048) NOT NULL DEFAULT '',
    watch_subscription_id VARCHAR(191) NOT NULL DEFAULT '',
    watch_resource_path VARCHAR(2048) NOT NULL DEFAULT '',
    watch_renewal_status VARCHAR(16) NOT NULL DEFAULT '' CHECK (watch_renewal_status IN ('', 'healthy', 'due', 'expired', 'failed')),
    watch_last_renewed_at TIMESTAMPTZ,
    watch_expires_at TIMESTAMPTZ,
    watch_last_attempt_at TIMESTAMPTZ,
    watch_renewal_failure_count BIGINT NOT NULL DEFAULT 0 CHECK (watch_renewal_failure_count >= 0),
    watch_renewal_last_error VARCHAR(2048) NOT NULL DEFAULT '',
    version BIGINT NOT NULL DEFAULT 0 CHECK (version >= 0),
    lease_owner VARCHAR(191),
    lease_expires_at TIMESTAMPTZ,
    fencing_token BIGINT NOT NULL DEFAULT 0 CHECK (fencing_token >= 0),
    last_reconciled_at TIMESTAMPTZ,
    listener_healthy_at TIMESTAMPTZ,
    reset_reason VARCHAR(255),
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (source_id, provider, account_key, mailbox_key),
    CONSTRAINT fk_emailmailboxstate_source FOREIGN KEY (source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
    CONSTRAINT chk_emailmailboxstate_lease CHECK ((lease_owner IS NULL AND lease_expires_at IS NULL) OR (lease_owner IS NOT NULL AND lease_expires_at IS NOT NULL))
);

CREATE TABLE IF NOT EXISTS EmailMessageState (
    source_id BIGINT NOT NULL,
    provider VARCHAR(64) NOT NULL,
    account_key VARCHAR(191) NOT NULL,
    mailbox_key VARCHAR(191) NOT NULL,
    provider_message_key VARCHAR(191) NOT NULL,
    document_id VARCHAR(191) NOT NULL UNIQUE,
    provider_version VARCHAR(255) NOT NULL DEFAULT '',
    content_hash VARCHAR(255) NOT NULL DEFAULT '',
    disposition VARCHAR(16) NOT NULL CHECK (disposition IN ('indexed', 'deleted', 'skipped', 'quarantined')),
    failure_count BIGINT NOT NULL DEFAULT 0 CHECK (failure_count >= 0),
    last_error VARCHAR(2048) NOT NULL DEFAULT '',
    last_observed_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    quarantined_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (source_id, provider, account_key, mailbox_key, provider_message_key),
    CONSTRAINT fk_emailmessagestate_mailbox FOREIGN KEY (source_id, provider, account_key, mailbox_key)
        REFERENCES EmailMailboxState(source_id, provider, account_key, mailbox_key) ON DELETE CASCADE,
    CONSTRAINT chk_emailmessagestate_deleted CHECK (disposition <> 'deleted' OR deleted_at IS NOT NULL),
    CONSTRAINT chk_emailmessagestate_quarantined CHECK (disposition <> 'quarantined' OR quarantined_at IS NOT NULL)
);

CREATE INDEX IF NOT EXISTS idx_emailmailboxstate_lease ON EmailMailboxState(lease_expires_at, lease_owner);
CREATE INDEX IF NOT EXISTS idx_emailmailboxstate_active ON EmailMailboxState(source_id, active);
CREATE INDEX IF NOT EXISTS idx_emailmailboxstate_watch_expiration ON EmailMailboxState(watch_expires_at);
CREATE INDEX IF NOT EXISTS idx_emailmessagestate_observed ON EmailMessageState(source_id, last_observed_at);
CREATE INDEX IF NOT EXISTS idx_emailmessagestate_disposition ON EmailMessageState(source_id, disposition, last_observed_at);

----------------------------------------------------------------


----------------------------------------------------------------
-- Owners table stores the information about the owners of the sources
CREATE TABLE IF NOT EXISTS Owners (
    owner_id BIGSERIAL PRIMARY KEY,
    --owner_uid VARCHAR(64) UNIQUE NOT NULL,      -- Unique identifier for the owner
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    usr_id BIGINT NOT NULL,                     -- The user that created the owner
    details_hash VARCHAR(64) UNIQUE NOT NULL,   -- SHA256 hash of the details for fast comparison
                                                -- and uniqueness.
    details JSONB NOT NULL                      -- Stores JSON document with all details about
                                                -- the owner.
);
----------------------------------------------------------------


----------------------------------------------------------------
-- Sessions table stores all collected web sessions information to be reused for future crawling
CREATE TABLE IF NOT EXISTS Sessions (
    session_id BIGSERIAL PRIMARY KEY,
    --session_uid VARCHAR(64) UNIQUE NOT NULL,    -- Unique identifier for the session
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    hash VARCHAR(64) UNIQUE NOT NULL,           -- SHA256 hash of the session for fast comparison
                                                -- and uniqueness.
    user_agent VARCHAR(255) NOT NULL,           -- The user agent used for the session.
    valid BOOLEAN DEFAULT TRUE NOT NULL,        -- If the session is still valid.
    details JSONB NOT NULL                      -- Stores JSON document with all details about
                                                -- the session.
);
----------------------------------------------------------------


----------------------------------------------------------------
-- SearchIndex table stores the indexed information from the sources
CREATE TABLE IF NOT EXISTS SearchIndex (
    index_id BIGSERIAL PRIMARY KEY,
    --index_uid VARCHAR(64) UNIQUE NOT NULL,      -- Unique identifier for the index
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    page_url TEXT NOT NULL UNIQUE,              -- Using TEXT for long URLs
    title VARCHAR(255),                         -- Page title might be NULL
    summary TEXT NOT NULL,                      -- Assuming summary is always required
    detected_type VARCHAR(255),                 -- (content type) denormalized for fast searches
    detected_lang VARCHAR(16)                   -- (URI language) denormalized for fast searches
);

CREATE INDEX IF NOT EXISTS idx_searchindex_title_trgm
ON SearchIndex
USING gin(title gin_trgm_ops);

----------------------------------------------------------------


----------------------------------------------------------------
-- Categories table stores the categories (and subcategories) for the sources
CREATE TABLE IF NOT EXISTS Categories (
    category_id BIGSERIAL PRIMARY KEY,
    --category_uid VARCHAR(64) UNIQUE NOT NULL,   -- Unique identifier for the category
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    name VARCHAR(255) UNIQUE NOT NULL,
    description TEXT,
    parent_id BIGINT,
    details JSONB,
    CONSTRAINT fk_parent
        FOREIGN KEY(parent_id)
        REFERENCES Categories(category_id)
        ON DELETE SET NULL
);
----------------------------------------------------------------


----------------------------------------------------------------
-- NetInfo table stores the network information retrieved from the sources
CREATE TABLE IF NOT EXISTS NetInfo (
    netinfo_id BIGSERIAL PRIMARY KEY,
    --netinfo_uid VARCHAR(64) UNIQUE NOT NULL,    -- Unique identifier for the network information
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    details_hash VARCHAR(64) UNIQUE NOT NULL,   -- SHA256 hash of the details for fast comparison
                                                -- and uniqueness.
    details JSONB NOT NULL
);
----------------------------------------------------------------


----------------------------------------------------------------
-- HTTPInfo table stores the HTTP header information retrieved from the sources
CREATE TABLE IF NOT EXISTS HTTPInfo (
    httpinfo_id BIGSERIAL PRIMARY KEY,
    --httpinfo_uid VARCHAR(64) UNIQUE NOT NULL,   -- Unique identifier for the HTTP information
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    details_hash VARCHAR(64) UNIQUE NOT NULL,   -- SHA256 hash of the details for fast comparison
                                                -- and uniqueness
    details JSONB NOT NULL
);
----------------------------------------------------------------


----------------------------------------------------------------
-- Screenshots table stores the screenshots details of the indexed pages
CREATE TABLE IF NOT EXISTS Screenshots (
    screenshot_id BIGSERIAL PRIMARY KEY,
    --screenshot_uid VARCHAR(64) UNIQUE NOT NULL, -- Unique identifier for the screenshot
    index_id BIGINT REFERENCES SearchIndex(index_id),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    type VARCHAR(10) NOT NULL DEFAULT 'desktop',
    screenshot_link TEXT NOT NULL,
    height INTEGER NOT NULL DEFAULT 0,
    width INTEGER NOT NULL DEFAULT 0,
    byte_size INTEGER NOT NULL DEFAULT 0,
    thumbnail_height INTEGER NOT NULL DEFAULT 0,
    thumbnail_width INTEGER NOT NULL DEFAULT 0,
    thumbnail_link TEXT NOT NULL DEFAULT '',
    format VARCHAR(10) NOT NULL DEFAULT 'png',
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE
);
----------------------------------------------------------------


----------------------------------------------------------------
-- WebObjects table stores all types of web objects found in the indexed pages
-- This includes scripts, styles, images, iframes, HTML etc.
CREATE TABLE IF NOT EXISTS WebObjects (
    object_id BIGSERIAL PRIMARY KEY,
    --object_uid VARCHAR(64) UNIQUE NOT NULL,    -- Unique identifier for the object
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    object_link TEXT NOT NULL DEFAULT 'db',     -- The link to where the object is stored if not
                                                -- in the DB.
    object_type VARCHAR(255) NOT NULL DEFAULT 'text/html', -- The type of the object, for fast searches
    object_hash VARCHAR(64) UNIQUE NOT NULL,    -- SHA256 hash of the object for fast comparison
                                                -- and uniqueness.
    object_content TEXT,                        -- The actual content of the object, nullable if
                                                -- stored externally.
    object_html TEXT,                           -- The HTML content of the object, nullable if
                                                -- stored externally.
    details JSONB NOT NULL                      -- Stores JSON document with all details about
                                                -- the object.
);

-- These two indexes should help boosting JSONB full-text search performance on
-- the scraped_data field, which is expected to be the most commonly searched
-- field in the details JSONB document.
CREATE INDEX IF NOT EXISTS idx_webobjects_last_updated_object
ON WebObjects (last_updated_at DESC, object_id);

CREATE INDEX IF NOT EXISTS idx_webobjects_scraped_data_trgm
ON WebObjects
USING gin (
    left((details->'scraped_data')::text, 400000) gin_trgm_ops
)
WHERE details ? 'scraped_data';

-- ObjectAttributes table stores the attributes of the web objects found in the indexed pages
-- For example:
-- | object_id | object_type | attribute_key | attribute_value |
-- | --------- | ----------- | ------------- | --------------- |
-- | 200       | netinfo.    | ip_address    | 8.8.8.8         |
-- | 200       | webobject   | domain        | example.com     |
-- | 200       | httpinfo    | server        | nginx.          |
CREATE TABLE IF NOT EXISTS ObjectAttributes (
    attribute_id BIGSERIAL PRIMARY KEY,
    object_id BIGINT NOT NULL,
    object_type TEXT NOT NULL DEFAULT 'webobject',
    attribute_key TEXT NOT NULL,
    attribute_value TEXT NOT NULL,
    normalized_value TEXT NOT NULL,
    value_hash VARCHAR(64) NOT NULL,    -- SHA256 hash of the attribute value for fast comparison and uniqueness.
    attribute_type TEXT,
    source_path TEXT,
    context_path TEXT,
    context_ref VARCHAR(64),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    fts tsvector,
    CONSTRAINT chk_objattr_value_hash_hex
        CHECK (value_hash IS NULL OR value_hash ~ '^[0-9a-fA-F]{64}$'),
    CONSTRAINT chk_object_type CHECK (object_type IN ('webobject','netinfo','httpinfo'))
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_objattr_unscoped ON ObjectAttributes(object_type, object_id, attribute_key, value_hash) WHERE context_ref IS NULL;
CREATE UNIQUE INDEX IF NOT EXISTS uq_objattr_scoped ON ObjectAttributes(object_type, object_id, attribute_key, value_hash, context_ref) WHERE context_ref IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_objattr_context ON ObjectAttributes(object_type, object_id, context_ref) WHERE context_ref IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_objattr_fts
    ON ObjectAttributes
    USING gin (fts);

-- fast filtering by key
CREATE INDEX IF NOT EXISTS idx_objattr_key
ON ObjectAttributes(attribute_key);

-- fast filtering by type
CREATE INDEX IF NOT EXISTS idx_objattr_type
ON ObjectAttributes(object_type);

CREATE INDEX IF NOT EXISTS idx_objattr_hash
    ON ObjectAttributes(value_hash)
    WHERE value_hash IS NOT NULL;

CREATE INDEX IF NOT EXISTS idx_objattr_key_hash
ON ObjectAttributes(attribute_key, value_hash);

CREATE INDEX IF NOT EXISTS idx_objattr_object
    ON ObjectAttributes(object_type, object_id);

CREATE INDEX IF NOT EXISTS idx_objattr_norm_trgm
    ON ObjectAttributes
    USING gin (normalized_value gin_trgm_ops);

-- High-churn refresh_content workloads continuously replace WebObject
-- attribute rows, so ObjectAttributes accumulates dead tuples far faster than
-- a typical table.  Lower scale factors keep those dead tuples (and the MVCC
-- snapshot horizon they pin) short-lived.  The toast.* parameters are set
-- explicitly so aggressive vacuuming of the large TOASTed attribute values
-- does not depend on default propagation from the main table; PostgreSQL has
-- no toast.autovacuum_analyze_* variants (analyze settings always propagate).
ALTER TABLE ObjectAttributes SET (
    autovacuum_vacuum_scale_factor = 0.005,
    autovacuum_vacuum_threshold = 25000,
    autovacuum_analyze_scale_factor = 0.002,
    autovacuum_analyze_threshold = 5000,
    toast.autovacuum_vacuum_scale_factor = 0.005,
    toast.autovacuum_vacuum_threshold = 10000
);

-- Entities type is generic (and it has to be in the CROWler) because we want to be able
-- to link any type of entity to the indexed pages and the sources.
CREATE TABLE IF NOT EXISTS Entities (
    entity_id BIGSERIAL PRIMARY KEY,
    entity_type TEXT,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- EntityMemberships table stores the relationship between the entities
-- and the web objects found in the indexed pages, so what Entity represents
-- is determined by correlation, not a predefined schema.
-- For exact value match:
--   SELECT a1.object_id, a2.object_id
--     FROM ObjectAttributes a1
--     JOIN ObjectAttributes a2
--       ON a1.attribute_key = a2.attribute_key
--      AND a1.normalized_value = a2.normalized_value
--    WHERE a1.object_id != a2.object_id;
-- While for fuzzy match:
--    WHERE similarity(a1.normalized_value, a2.normalized_value) > 0.9;
CREATE TABLE IF NOT EXISTS EntityMemberships (
    entity_id BIGINT REFERENCES Entities(entity_id) ON DELETE CASCADE,
    object_id BIGINT NOT NULL,
    object_type TEXT NOT NULL DEFAULT 'webobject',
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    confidence NUMERIC CHECK (confidence IS NULL OR (confidence >= 0 AND confidence <= 1)),
    membership_role TEXT,
    membership_type TEXT,
    evidence JSONB,
    CONSTRAINT chk_entitymembership_object_type
        CHECK (object_type IN ('webobject','netinfo','httpinfo')),
    PRIMARY KEY(entity_id, object_type, object_id)
);

CREATE INDEX IF NOT EXISTS idx_entitymemberships_object
ON EntityMemberships(object_type, object_id);

ALTER TABLE EntityMemberships ADD COLUMN IF NOT EXISTS membership_role TEXT;
ALTER TABLE EntityMemberships ADD COLUMN IF NOT EXISTS membership_type TEXT;

-- CorrelationRules table stores the correlation rules that are applied to
-- the indexed pages and the web objects to find relationships between them
-- and to create entities.
-- Example of rule definition:
-- {
--   "attributes": [
--     { "key": "title", "weight": 0.5, "match": "fuzzy" },
--     { "key": "duration", "weight": 0.3, "match": "numeric_delta", "threshold": 3 },
--     { "key": "author", "weight": 0.2, "match": "exact" }
--   ],
--   "threshold": 0.85
-- }
CREATE TABLE IF NOT EXISTS CorrelationRules (
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    version INTEGER NOT NULL DEFAULT 1,
    rule_id BIGSERIAL PRIMARY KEY,
    rule_name TEXT,
    rule_definition JSONB
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_correlationrules_name
    ON CorrelationRules(rule_name);

-- ObjectsCorrelations stores the pre-computed correlations between objects
-- based on the applied correlation rules. This allows for fast retrieval of
-- related objects and entities without having to compute correlations on the fly.
CREATE TABLE IF NOT EXISTS ObjectCorrelations (
    object_type_1 TEXT NOT NULL,
    object_type_2 TEXT NOT NULL,
    object_id_1 BIGINT NOT NULL,
    object_id_2 BIGINT NOT NULL,
    rule_id BIGINT NOT NULL REFERENCES CorrelationRules(rule_id) ON DELETE CASCADE,
    entity_id BIGINT REFERENCES Entities(entity_id) ON DELETE SET NULL,
    score NUMERIC CHECK (score IS NULL OR (score >= 0 AND score <= 1)),
    confidence NUMERIC CHECK (confidence IS NULL OR (confidence >= 0 AND confidence <= 1)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT chk_objectcorrelations_order
        CHECK (
            (object_type_1, object_id_1) <
            (object_type_2, object_id_2)
        ), -- Ensure consistent ordering to avoid duplicate correlations in reverse order
    CONSTRAINT chk_objectcorrelations_object_type
        CHECK (
            object_type_1 IN ('webobject','netinfo','httpinfo')
            AND object_type_2 IN ('webobject','netinfo','httpinfo')
        ), -- Ensure that object types are valid
    PRIMARY KEY(
        object_type_1,
        object_id_1,
        object_type_2,
        object_id_2,
        rule_id
    )
);

ALTER TABLE ObjectCorrelations ADD COLUMN IF NOT EXISTS entity_id BIGINT REFERENCES Entities(entity_id) ON DELETE SET NULL;
ALTER TABLE ObjectCorrelations ADD COLUMN IF NOT EXISTS confidence NUMERIC CHECK (confidence IS NULL OR (confidence >= 0 AND confidence <= 1));

CREATE INDEX IF NOT EXISTS idx_objectcorrelations_obj1
    ON ObjectCorrelations(object_type_1, object_id_1);

CREATE INDEX IF NOT EXISTS idx_objectcorrelations_obj2
    ON ObjectCorrelations(object_type_2, object_id_2);

CREATE INDEX IF NOT EXISTS idx_objectcorrelations_rule_score
    ON ObjectCorrelations(rule_id, score DESC);

CREATE INDEX IF NOT EXISTS idx_objectcorrelations_entity
    ON ObjectCorrelations(entity_id);

-- refresh_content removes whole artifact sets (WebObjects, NetInfo, HTTPInfo)
-- in bulk.  The legacy per-row cleanup trigger forced one cleanup round-trip
-- per deleted row; these statement-level triggers process the whole deleted
-- set once per DELETE statement through a transition table, keeping trigger
-- overhead constant and index-friendly regardless of batch size.  Every
-- trigger invoking this function must alias the OLD TABLE as
-- 'deleted_artifacts' (the transition table name is resolved per trigger).
-- SQLite and MySQL keep per-row triggers: they do not support transition
-- tables.
CREATE OR REPLACE FUNCTION cleanup_artifact_data_set()
RETURNS trigger AS $$
DECLARE
    artifact_type TEXT := TG_ARGV[0];
    id_column TEXT;
BEGIN
    IF artifact_type NOT IN ('webobject', 'netinfo', 'httpinfo') THEN
        RAISE EXCEPTION
            'cleanup_artifact_data_set(): unsupported artifact type %',
            artifact_type;
    END IF;

    -- The transition table exposes only the source table's own columns, so a
    -- static CASE over d.netinfo_id would fail to parse when the trigger fires
    -- on WebObjects.  Resolve the identifier column per artifact type and let
    -- dynamic SQL bind it, keeping one shared function body for all three
    -- triggers.  Four EXECUTEs per DELETE statement (not per row) keep the
    -- parse cost negligible for bulk refresh_content deletions.
    id_column := CASE artifact_type
        WHEN 'webobject' THEN 'object_id'
        WHEN 'netinfo'   THEN 'netinfo_id'
        ELSE 'httpinfo_id'
    END;

    EXECUTE format(
        'DELETE FROM ObjectAttributes oa USING deleted_artifacts d' ||
        ' WHERE oa.object_type = $1 AND oa.object_id = d.%I',
        id_column)
        USING artifact_type;

    EXECUTE format(
        'DELETE FROM EntityMemberships em USING deleted_artifacts d' ||
        ' WHERE em.object_type = $1 AND em.object_id = d.%I',
        id_column)
        USING artifact_type;

    -- One statement per correlation side so each can use its own composite
    -- index (idx_objectcorrelations_obj1 / idx_objectcorrelations_obj2)
    -- instead of fighting over an OR predicate.
    EXECUTE format(
        'DELETE FROM ObjectCorrelations oc USING deleted_artifacts d' ||
        ' WHERE oc.object_type_1 = $1 AND oc.object_id_1 = d.%I',
        id_column)
        USING artifact_type;

    EXECUTE format(
        'DELETE FROM ObjectCorrelations oc USING deleted_artifacts d' ||
        ' WHERE oc.object_type_2 = $1 AND oc.object_id_2 = d.%I',
        id_column)
        USING artifact_type;

    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

-- Converge older installs (per-row triggers + cleanup_artifact_data) onto the
-- statement-level design; DROP IF EXISTS keeps re-runs of this setup safe.
DROP TRIGGER IF EXISTS trg_cleanup_webobject ON WebObjects;
DROP TRIGGER IF EXISTS trg_cleanup_netinfo ON NetInfo;
DROP TRIGGER IF EXISTS trg_cleanup_httpinfo ON HTTPInfo;
DROP FUNCTION IF EXISTS cleanup_artifact_data();

CREATE TRIGGER trg_cleanup_webobject
AFTER DELETE ON WebObjects
REFERENCING OLD TABLE AS deleted_artifacts
FOR EACH STATEMENT
EXECUTE FUNCTION cleanup_artifact_data_set('webobject');

CREATE INDEX IF NOT EXISTS idx_sources_source_uid ON Sources(source_uid);

CREATE TRIGGER trg_cleanup_netinfo
AFTER DELETE ON NetInfo
REFERENCING OLD TABLE AS deleted_artifacts
FOR EACH STATEMENT
EXECUTE FUNCTION cleanup_artifact_data_set('netinfo');

CREATE TRIGGER trg_cleanup_httpinfo
AFTER DELETE ON HTTPInfo
REFERENCING OLD TABLE AS deleted_artifacts
FOR EACH STATEMENT
EXECUTE FUNCTION cleanup_artifact_data_set('httpinfo');
----------------------------------------------------------------


----------------------------------------------------------------
-- MetaTags table stores the meta tags from the SearchIndex
CREATE TABLE IF NOT EXISTS MetaTags (
    metatag_id BIGSERIAL PRIMARY KEY,
    --metatag_uid VARCHAR(64) UNIQUE NOT NULL,    -- Unique identifier for the meta tag
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    name VARCHAR(255) NOT NULL,
    content TEXT NOT NULL,
    UNIQUE(name, content)                       -- Ensure that each name-content pair is unique
);

CREATE INDEX IF NOT EXISTS idx_metatags_content_trgm
ON MetaTags
USING gin(content gin_trgm_ops);

----------------------------------------------------------------


----------------------------------------------------------------
-- Keywords table stores all the found keywords during an indexing
CREATE TABLE IF NOT EXISTS Keywords (
    keyword_id BIGSERIAL PRIMARY KEY,
    --keyword_uid VARCHAR(64) UNIQUE NOT NULL,    -- Unique identifier for the keyword
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    keyword TEXT NOT NULL UNIQUE      -- The keyword found in the indexed page
);

-- Trigram index for the keywords
CREATE INDEX IF NOT EXISTS idx_keywords_keyword_trgm
ON Keywords
USING gin (keyword gin_trgm_ops);
----------------------------------------------------------------


----------------------------------------------------------------
-- Events table stores the events generated by the system
CREATE TABLE IF NOT EXISTS Events (
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    source_id BIGINT,
    event_sha256 CHAR(64) PRIMARY KEY,
    event_counter BIGINT DEFAULT 1,
    event_name VARCHAR(128),
    event_type VARCHAR(255) NOT NULL,
    event_severity VARCHAR(50) NOT NULL,
    event_timestamp TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    event_recurrence VARCHAR(64),
    expires_at TIMESTAMPTZ,
    details JSONB NOT NULL -- Events payload (data-model agnostic), for everything, from system events to agent observations, decisions, errors, email events, crawl events, etc.
);

-- EventSchedules table stores the schedules for the events
CREATE TABLE IF NOT EXISTS EventSchedules (
    schedule_id CHAR(64) PRIMARY KEY,

    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,

    -- Stable scheduler identity (idempotent scheduling)
    event_sched_uid VARCHAR(64) UNIQUE NOT NULL,

    -- Logical event identity (NOT owned by Events lifecycle)
    -- NOTE: Logical event identity; not a foreign key. Scheduler survives event cleanup.
    --       This is because we can delete Events from
    event_id CHAR(64) UNIQUE NOT NULL,

    recurrence_interval VARCHAR(50),
    next_run TIMESTAMPTZ NOT NULL,
    last_run TIMESTAMPTZ,

    active BOOLEAN NOT NULL DEFAULT TRUE,

    details JSONB NOT NULL
);
----------------------------------------------------------------


----------------------------------------------------------------
-- Memory table stores the short-term and long-term memories of agents and other components
CREATE TABLE IF NOT EXISTS Memory (
    memory_id CHAR(64) PRIMARY KEY,           -- SHA256 ID

    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,

    owner_name TEXT NOT NULL,                 -- which component or agent owns the memory
    agent_name TEXT NOT NULL,                 -- which agent owns the memory
    component TEXT,                           -- crowler_engine, plugin, ai_agent, etc.

    memory_type TEXT NOT NULL,                -- short_term | long_term | episodic | semantic
    event_type TEXT,                          -- observation | decision | crawl_result | error

    name TEXT,                                -- optional human-readable name

    importance NUMERIC CHECK (importance IS NULL OR (importance >= 0 AND importance <= 1)),

    expires_at TIMESTAMPTZ,                   -- optional TTL

    details JSONB NOT NULL                    -- actual memory payload
);

CREATE INDEX IF NOT EXISTS idx_memory_agent
ON Memory(agent_name);

CREATE INDEX IF NOT EXISTS idx_memory_event
ON Memory(event_type);

CREATE INDEX IF NOT EXISTS idx_memory_type
ON Memory(memory_type);

CREATE INDEX IF NOT EXISTS idx_memory_details
ON Memory USING gin(details jsonb_path_ops);

CREATE INDEX IF NOT EXISTS idx_memory_created
ON Memory(created_at DESC);
----------------------------------------------------------------


----------------------------------------------------------------
-- Relationship tables

-- SourceInformationSeedIndex table stores the relationship between sources and their information seeds
CREATE TABLE IF NOT EXISTS SourceInformationSeedIndex (
    source_information_seed_id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL REFERENCES Sources(source_id) ON DELETE CASCADE,
    information_seed_id BIGINT NOT NULL REFERENCES InformationSeed(information_seed_id) ON DELETE CASCADE,
    discovery_provider VARCHAR(255),          -- Provider that discovered this source for this seed.
    discovery_query TEXT,                     -- Query/dork/prompt used for this discovery.
    discovery_rank INTEGER,                   -- Rank returned by the discovery provider.
    candidate_score DOUBLE PRECISION,         -- Score assigned before promotion to Sources.
    candidate_reason TEXT,                    -- Human/model-readable reason for the candidate.
    discovery_metadata JSONB,                 -- Additional per-discovery metadata for this source/seed pair.
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (source_id, information_seed_id)
);

-- Add per-discovery provenance columns to existing relationship tables without dropping data.
ALTER TABLE SourceInformationSeedIndex ADD COLUMN IF NOT EXISTS discovery_provider VARCHAR(255);
ALTER TABLE SourceInformationSeedIndex ADD COLUMN IF NOT EXISTS discovery_query TEXT;
ALTER TABLE SourceInformationSeedIndex ADD COLUMN IF NOT EXISTS discovery_rank INTEGER;
ALTER TABLE SourceInformationSeedIndex ADD COLUMN IF NOT EXISTS candidate_score DOUBLE PRECISION;
ALTER TABLE SourceInformationSeedIndex ADD COLUMN IF NOT EXISTS candidate_reason TEXT;
ALTER TABLE SourceInformationSeedIndex ADD COLUMN IF NOT EXISTS discovery_metadata JSONB;

-- SourceOwnerIndex table stores the relationship between sources and their owners
CREATE TABLE IF NOT EXISTS SourceOwnerIndex (
    source_owner_id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL,
    owner_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT fk_source
        FOREIGN KEY(source_id)
        REFERENCES Sources(source_id)
        ON DELETE CASCADE,
    CONSTRAINT fk_owner
        FOREIGN KEY(owner_id)
        REFERENCES Owners(owner_id)
        ON DELETE CASCADE,
    UNIQUE(source_id, owner_id),                -- Ensures unique combinations of source_id and
                                                -- owner_id
    FOREIGN KEY (source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
    FOREIGN KEY (owner_id) REFERENCES Owners(owner_id) ON DELETE CASCADE
);

-- OwnerRelationships table stores the relationship between owners
CREATE TABLE IF NOT EXISTS OwnerRelationships (
    owner_relationship_id BIGSERIAL PRIMARY KEY,
    parent_owner_id BIGINT NOT NULL,
    child_owner_id BIGINT NOT NULL,
    relationship_type VARCHAR(255) NOT NULL DEFAULT 'ownership', -- To define types of relationships
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT fk_parent_owner
        FOREIGN KEY(parent_owner_id)
        REFERENCES Owners(owner_id)
        ON DELETE CASCADE,
    CONSTRAINT fk_child_owner
        FOREIGN KEY(child_owner_id)
        REFERENCES Owners(owner_id)
        ON DELETE CASCADE,
    UNIQUE(parent_owner_id, child_owner_id) -- Ensure unique relationships
);

-- Create SourceSessionIndex table to store the relationship between sources and their sessions
CREATE TABLE IF NOT EXISTS SourceSessionIndex (
    source_session_id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL REFERENCES Sources(source_id) ON DELETE CASCADE,
    session_id BIGINT NOT NULL REFERENCES Sessions(session_id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (source_id, session_id),
    FOREIGN KEY (source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
    FOREIGN KEY (session_id) REFERENCES Sessions(session_id) ON DELETE CASCADE
);

-- SourceSearchIndex table stores the relationship between sources and the indexed pages
CREATE TABLE IF NOT EXISTS SourceSearchIndex (
    ss_index_id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL,
    index_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT fk_source
        FOREIGN KEY(source_id)
        REFERENCES Sources(source_id)
        ON DELETE CASCADE,
    CONSTRAINT fk_search_index
        FOREIGN KEY(index_id)
        REFERENCES SearchIndex(index_id)
        ON DELETE CASCADE,
    UNIQUE(source_id, index_id),                -- Ensures unique combinations of source_id
                                                -- and index_id
    FOREIGN KEY (source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE
);

-- SourceCategoryIndex table stores the relationship between sources and their categories
CREATE TABLE IF NOT EXISTS SourceCategoryIndex (
    source_category_id BIGSERIAL PRIMARY KEY,
    source_id BIGINT NOT NULL,
    category_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT fk_source
        FOREIGN KEY(source_id)
        REFERENCES Sources(source_id)
        ON DELETE CASCADE,
    CONSTRAINT fk_category
        FOREIGN KEY(category_id)
        REFERENCES Categories(category_id)
        ON DELETE CASCADE,
    UNIQUE(source_id, category_id)
);

-- WebObjectsIndex table stores the relationship between indexed pages and the objects found in them
CREATE TABLE IF NOT EXISTS WebObjectsIndex (
    page_object_id BIGSERIAL PRIMARY KEY,
    index_id BIGINT NOT NULL REFERENCES SearchIndex(index_id),
    object_id BIGINT NOT NULL REFERENCES WebObjects(object_id),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(index_id, object_id),                -- Ensures that the same object is not linked
                                                -- multiple times to the same page.
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE,
    FOREIGN KEY (object_id) REFERENCES WebObjects(object_id) ON DELETE CASCADE
);

-------------------------------------------------------------------------------

-- Relationship table between SearchIndex and MetaTags
CREATE TABLE IF NOT EXISTS MetaTagsIndex (
    sim_id BIGSERIAL PRIMARY KEY,
    index_id BIGINT NOT NULL REFERENCES SearchIndex(index_id),
    metatag_id BIGINT NOT NULL REFERENCES MetaTags(metatag_id),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(index_id, metatag_id),               -- Prevents duplicate associations
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE,
    FOREIGN KEY (metatag_id) REFERENCES MetaTags(metatag_id) ON DELETE CASCADE
);

-- KeywordIndex table stores the relationship between keywords and the indexed pages
CREATE TABLE IF NOT EXISTS KeywordIndex (
    keyword_index_id BIGSERIAL PRIMARY KEY,
    keyword_id BIGINT REFERENCES Keywords(keyword_id),
    index_id BIGINT REFERENCES SearchIndex(index_id),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    occurrences INTEGER,
    UNIQUE(keyword_id, index_id),               -- Ensures unique combinations of keyword_id
                                                -- and index_id
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE,
    FOREIGN KEY (keyword_id) REFERENCES Keywords(keyword_id) ON DELETE CASCADE
);

-- NetInfoIndex table stores the relationship between network information and the indexed pages
CREATE TABLE IF NOT EXISTS NetInfoIndex (
    netinfo_index_id BIGSERIAL PRIMARY KEY,
    netinfo_id BIGINT REFERENCES NetInfo(netinfo_id),
    index_id BIGINT REFERENCES SearchIndex(index_id),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(netinfo_id, index_id),               -- Ensures unique combinations of netinfo_id
                                                -- and index_id
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE,
    FOREIGN KEY (netinfo_id) REFERENCES NetInfo(netinfo_id) ON DELETE CASCADE
);

-- HTTPInfoIndex table stores the relationship between HTTP information and the indexed pages
CREATE TABLE IF NOT EXISTS HTTPInfoIndex (
    httpinfo_index_id BIGSERIAL PRIMARY KEY,
    httpinfo_id BIGINT REFERENCES HTTPInfo(httpinfo_id),
    index_id BIGINT REFERENCES SearchIndex(index_id),
    created_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP NOT NULL,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ DEFAULT CURRENT_TIMESTAMP,
    UNIQUE(httpinfo_id, index_id),              -- Ensures unique combinations of httpinfo_id
                                                -- and index_id
    FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE,
    FOREIGN KEY (httpinfo_id) REFERENCES HTTPInfo(httpinfo_id) ON DELETE CASCADE
);

--------------------------------------------------------------------------------
-- Indexes and triggers setup

-- Indexes for the InformationSeed table ---------------------------------------
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_informationseed_category_id') THEN
        CREATE INDEX idx_informationseed_category_id ON InformationSeed(category_id);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_informationseed_usr_id') THEN
        CREATE INDEX idx_informationseed_usr_id ON InformationSeed(usr_id);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_informationseed_information_seed') THEN
        CREATE INDEX idx_informationseed_information_seed ON InformationSeed(information_seed);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_informationseed_created_at') THEN
        CREATE INDEX idx_informationseed_created_at ON InformationSeed(created_at);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_informationseed_last_updated_at') THEN
        CREATE INDEX idx_informationseed_last_updated_at ON InformationSeed(last_updated_at);
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS idx_informationseed_status ON InformationSeed(status);
CREATE INDEX IF NOT EXISTS idx_informationseed_priority ON InformationSeed(priority);
CREATE INDEX IF NOT EXISTS idx_informationseed_disabled ON InformationSeed(disabled);
CREATE INDEX IF NOT EXISTS idx_informationseed_last_processed_at ON InformationSeed(last_processed_at);
CREATE INDEX IF NOT EXISTS idx_informationseed_last_error_at ON InformationSeed(last_error_at);
CREATE INDEX IF NOT EXISTS idx_informationseed_processing_stale
    ON InformationSeed(status, disabled, last_processed_at)
    WHERE status = 'processing' AND disabled = FALSE;
CREATE INDEX IF NOT EXISTS idx_informationseed_claim_queue
    ON InformationSeed(disabled, status, priority, created_at, information_seed_id);
CREATE INDEX IF NOT EXISTS idx_informationseed_engine_status
    ON InformationSeed(engine, status, last_processed_at);
CREATE INDEX IF NOT EXISTS idx_informationseed_lease_expiry
    ON InformationSeed(status, disabled, lease_expires_at);
CREATE INDEX IF NOT EXISTS idx_informationseed_next_retry
    ON InformationSeed(status, disabled, next_retry_at);
CREATE INDEX IF NOT EXISTS idx_informationseed_claim_token
    ON InformationSeed(claim_token);


-- Indexes for the Sources table -----------------------------------------------

-- Creates an index for the Sources url column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_url') THEN
        CREATE INDEX idx_sources_url ON Sources(url text_pattern_ops);
    END IF;
END
$$;

-- Creates an index for the Sources category_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_category_id') THEN
        CREATE INDEX idx_sources_category_id ON Sources(category_id);
    END IF;
END
$$;

-- Creates an index for the Sources usr_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_usr_id') THEN
        CREATE INDEX idx_sources_usr_id ON Sources(usr_id);
    END IF;
END
$$;

-- Creates an index for the Sources priority column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_priority') THEN
        CREATE INDEX idx_sources_priority ON Sources(priority);
    END IF;
END
$$;

-- Creates an index for the Sources status column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_status') THEN
        CREATE INDEX idx_sources_status ON Sources(status);
    END IF;
END
$$;

-- Creates an index for the Sources engine column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_engine') THEN
        CREATE INDEX idx_sources_engine ON Sources(engine);
    END IF;
END
$$;

-- Creates an index for the Sources last_crawled_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_last_crawled_at') THEN
        CREATE INDEX idx_sources_last_crawled_at ON Sources(last_crawled_at);
    END IF;
END
$$;

-- Creates an index for the Sources last_error_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_last_error_at') THEN
        CREATE INDEX idx_sources_last_error_at ON Sources(last_error_at);
    END IF;
END
$$;

-- Creates a gin index for the Source config column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sources_config') THEN
        CREATE INDEX idx_sources_config ON Sources USING gin(config jsonb_path_ops);
    END IF;
END
$$;


-- Indexes for the Sessions table ----------------------------------------------
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sessions_hash') THEN
        CREATE INDEX idx_sessions_hash ON Sessions(hash);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sessions_user_agent') THEN
        CREATE INDEX idx_sessions_user_agent ON Sessions(user_agent);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sessions_valid') THEN
        CREATE INDEX idx_sessions_valid ON Sessions(valid);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sessions_created_at') THEN
        CREATE INDEX idx_sessions_created_at ON Sessions(created_at);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sessions_last_updated_at') THEN
        CREATE INDEX idx_sessions_last_updated_at ON Sessions(last_updated_at);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sessions_details') THEN
        CREATE INDEX idx_sessions_details ON Sessions USING gin(details jsonb_path_ops);
    END IF;
END
$$;

-- Indexes for SourceSessionIndex table ----------------------------------------
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourcesessionindex_session_id') THEN
        CREATE INDEX idx_sourcesessionindex_session_id ON SourceSessionIndex(session_id);
    END IF;
END
$$;


-- Indexes for the SourceInformationSeedIndex table ----------------------------
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourceinformationseedindex_information_seed_id') THEN
        CREATE INDEX idx_sourceinformationseedindex_information_seed_id ON SourceInformationSeedIndex(information_seed_id);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourceinformationseedindex_source_id') THEN
        CREATE INDEX idx_sourceinformationseedindex_source_id ON SourceInformationSeedIndex(source_id);
    END IF;
END
$$;

CREATE INDEX IF NOT EXISTS idx_sourceinformationseedindex_seed_source
ON SourceInformationSeedIndex(information_seed_id, source_id);
CREATE INDEX IF NOT EXISTS idx_sourceinformationseedindex_provider_rank
ON SourceInformationSeedIndex(information_seed_id, discovery_provider, discovery_rank);

-- Indexes for SourceCategoryIndex table ---------------------------------------
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourcecategoryindex_category_id') THEN
        CREATE INDEX idx_sourcecategoryindex_category_id ON SourceCategoryIndex(category_id);
    END IF;
END
$$;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourcecategoryindex_source_id') THEN
        CREATE INDEX idx_sourcecategoryindex_source_id ON SourceCategoryIndex(source_id);
    END IF;
END
$$;

-- Indexes for the Owners table ------------------------------------------------

-- Creates an index for the Owners usr_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_owners_usr_id') THEN
        CREATE INDEX idx_owners_usr_id ON Owners(usr_id);
    END IF;
END
$$;

-- Creates an index for the Owners details_hash column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_owners_details_hash') THEN
        CREATE INDEX idx_owners_details_hash ON Owners(details_hash);
    END IF;
END
$$;

-- Creates an index for the Owners details column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_owners_details') THEN
        CREATE INDEX idx_owners_details ON Owners USING gin(details jsonb_path_ops);
    END IF;
END
$$;

-- Creates an index for the Owners last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_owners_last_updated_at') THEN
        CREATE INDEX idx_owners_last_updated_at ON Owners(last_updated_at);
    END IF;
END
$$;

-- Creates an index for the Owners created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_owners_created_at') THEN
        CREATE INDEX idx_owners_created_at ON Owners(created_at);
    END IF;
END
$$;

-- Indexes for OwnerRelationships table ----------------------------------------
CREATE INDEX IF NOT EXISTS idx_ownerrelationships_parent_owner_id
    ON OwnerRelationships(parent_owner_id);

CREATE INDEX IF NOT EXISTS idx_ownerrelationships_child_owner_id
    ON OwnerRelationships(child_owner_id);

CREATE OR REPLACE FUNCTION update_last_updated_at_owner_relationships()
RETURNS TRIGGER AS $$
BEGIN
    NEW.last_updated_at = CURRENT_TIMESTAMP;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER trg_update_owner_relationships_last_updated_before_update
BEFORE UPDATE ON OwnerRelationships
FOR EACH ROW
EXECUTE FUNCTION update_last_updated_at_owner_relationships();


-- Indexes for the SearchIndex table -------------------------------------------

-- Creates an index for the SearchIndex page_url column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_searchindex_page_url') THEN
        CREATE INDEX idx_searchindex_page_url ON SearchIndex(page_url) WHERE page_url != '' AND page_url IS NOT NULL;
    END IF;
END
$$;

-- Creates an index for the SearchIndex title column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_searchindex_title') THEN
        CREATE INDEX idx_searchindex_title ON SearchIndex(title);
    END IF;
END
$$;

-- Creates an index for the SearchIndex summary column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_searchindex_summary') THEN
        CREATE INDEX idx_searchindex_summary ON SearchIndex(summary);
    END IF;
END
$$;

-- Creates an index for the SearchIndex detected_type column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_searchindex_detected_type') THEN
        CREATE INDEX idx_searchindex_detected_type ON SearchIndex(detected_type);
    END IF;
END
$$;

-- Creates an index for the SearchIndex detected_lang column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_searchindex_detected_lang') THEN
        CREATE INDEX idx_searchindex_detected_lang ON SearchIndex(detected_lang);
    END IF;
END
$$;


-- Indexes for the Categories table --------------------------------------------
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_categories_parent_id') THEN
        CREATE INDEX idx_categories_parent_id ON Categories(parent_id);
    END IF;
END
$$;


-- Indexes for the NetInfo table -----------------------------------------------

-- Creates an index for the NetInfo details_hash column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfo_details_hash') THEN
        CREATE INDEX idx_netinfo_details_hash ON NetInfo(details_hash);
    END IF;
END
$$;

-- Creates a gin index for the NetInfo details column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfo_details') THEN
        CREATE INDEX idx_netinfo_details ON NetInfo USING gin(details jsonb_path_ops);
    END IF;
END
$$;

-- Creates an index for the NetInfo created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfo_created_at') THEN
        CREATE INDEX idx_netinfo_created_at ON NetInfo(created_at);
    END IF;
END
$$;

-- Optimize for 'whois' key in NetInfo details
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfo_whois') THEN
        CREATE INDEX idx_netinfo_whois ON NetInfo USING gin ((details -> 'whois') jsonb_path_ops);
    END IF;
END
$$;


-- Indexes for the Screenshots table -------------------------------------------

-- Creates an index for the Screenshots index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_screenshots_index_id') THEN
        CREATE INDEX idx_screenshots_index_id ON Screenshots(index_id);
    END IF;
END
$$;

-- Creates an index for the Screenshots screenshot_link column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_screenshots_screenshot_link') THEN
        CREATE INDEX idx_screenshots_screenshot_link ON Screenshots(screenshot_link);
    END IF;
END
$$;

-- Creates an index for the Screenshots last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_screenshots_last_updated_at') THEN
        CREATE INDEX idx_screenshots_last_updated_at ON Screenshots(last_updated_at);
    END IF;
END
$$;

-- Creates an index for the Screenshots created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_screenshots_created_at') THEN
        CREATE INDEX idx_screenshots_created_at ON Screenshots(created_at);
    END IF;
END
$$;


-- Indexes for the WebObjects table --------------------------------------------

-- Creates an index for the WebObjects object_link column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_object_link') THEN
        CREATE INDEX idx_webobjects_object_link ON WebObjects(object_link text_pattern_ops);
    END IF;
END
$$;

-- Creates an index for the WebObjects object_type column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_object_type') THEN
        CREATE INDEX idx_webobjects_object_type ON WebObjects(object_type);
    END IF;
END
$$;

-- Creates an index for the WebObjects object_hash column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_object_hash') THEN
        CREATE INDEX idx_webobjects_object_hash ON WebObjects(object_hash);
    END IF;
END
$$;

-- Creates an index for the WebObjects object_content column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_object_content') THEN
        CREATE INDEX idx_webobjects_object_content ON WebObjects(left(object_content, 1024) text_pattern_ops) WHERE object_content IS NOT NULL AND object_link = 'db';
    END IF;
END
$$;

-- Creates an index for the WebObjects created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_created_at') THEN
        CREATE INDEX idx_webobjects_created_at ON WebObjects(created_at DESC);
    END IF;
END
$$;

-- Creates an index for the WebObjects last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_last_updated_at') THEN
        CREATE INDEX idx_webobjects_last_updated_at ON WebObjects(last_updated_at DESC);
    END IF;
END
$$;

-- Creates an index for the WebObjects  last_updated_at, object_id columns (for fast cleanup)
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjects_last_updated_at_object_id') THEN
        CREATE INDEX idx_webobjects_last_updated_at_object_id ON WebObjects(last_updated_at, object_id);
    END IF;
END
$$;

-- Creates an index for the details column in the WebObjects table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_json_webobjects_details') THEN
        CREATE INDEX idx_json_webobjects_details ON WebObjects USING gin (details jsonb_path_ops);
    END IF;
END
$$;


-- Indexes for the WebObjectsIndex Table -------------------------------------------

-- Creates an index for the WebObjectsIndex table on the object_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjectsindex_object_id') THEN
        CREATE INDEX idx_webobjectsindex_object_id ON WebObjectsIndex (object_id);
    END IF;
END
$$;

-- Creates an index for the WebObjectsIndex table on the index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjectsindex_index_id') THEN
        CREATE INDEX idx_webobjectsindex_index_id ON WebObjectsIndex (index_id);
    END IF;
END
$$;

-- Creates an index for the WebObjectsIndex table on the created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjectsindex_created_at') THEN
        CREATE INDEX idx_webobjectsindex_created_at ON WebObjectsIndex (created_at);
    END IF;
END
$$;

-- Creates an index for the WebObjectsIndex table on the last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_webobjectsindex_last_updated_at') THEN
        CREATE INDEX idx_webobjectsindex_last_updated_at ON WebObjectsIndex (last_updated_at);
    END IF;
END
$$;

-- Indexes for the Keywords table ----------------------------------------------

-- Creates an index for the Keywords table on the keyword column (for lower-cased searches)
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_keywords_keyword_lower_unique') THEN
        CREATE UNIQUE INDEX idx_keywords_keyword_lower_unique ON Keywords (LOWER(keyword));
    END IF;
END
$$;


-- Indexes for the KeywordIndex table ------------------------------------------

-- Creates an index for the KeywordIndex table on the keyword_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_keywordindex_keyword_id') THEN
        CREATE INDEX idx_keywordindex_keyword_id ON KeywordIndex (keyword_id);
    END IF;
END
$$;

-- Creates an index for the KeywordIndex table on the index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_keywordindex_index_id') THEN
        CREATE INDEX idx_keywordindex_index_id ON KeywordIndex (index_id);
    END IF;
END
$$;

-- Creates an index for the KeywordIndex table on the occurrences column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_keywordindex_occurrences') THEN
        CREATE INDEX idx_keywordindex_occurrences ON KeywordIndex(occurrences);
    END IF;
END
$$;


-- Indexes for MetaTags table --------------------------------------------------

-- Creates an index for the MetaTags table on the name column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_metatags_name') THEN
        CREATE INDEX idx_metatags_name ON MetaTags (name);
    END IF;
END
$$;

-- Creates an index for the MetaTags table on the content column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_metatags_content') THEN
        CREATE INDEX idx_metatags_content ON MetaTags (content);
    END IF;
END
$$;

-- Indexes for the MetaTagsIndex table -----------------------------------------

-- Creates an index for the MetaTagsIndex table on the index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_metatagsindex_index_id') THEN
        CREATE INDEX idx_metatagsindex_index_id ON MetaTagsIndex (index_id);
    END IF;
END
$$;

-- Creates an index for the MetaTagsIndex table on the metatag_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_metatagsindex_metatag_id') THEN
        CREATE INDEX idx_metatagsindex_metatag_id ON MetaTagsIndex (metatag_id);
    END IF;
END
$$;

-- Indexes for the HTTPInfo table ----------------------------------------------

-- Creates an index for the HTTPInfo details column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_json_httpinfo_details') THEN
        CREATE INDEX idx_json_httpinfo_details ON HTTPInfo USING gin (details jsonb_path_ops);
    END IF;
END
$$;

-- Creates an index for the HTTPInfo last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfo_last_updated_at') THEN
        CREATE INDEX idx_httpinfo_last_updated_at ON HTTPInfo(last_updated_at DESC);
    END IF;
END
$$;

-- Creates an index for the HTTPInfo created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfo_created_at') THEN
        CREATE INDEX idx_httpinfo_created_at ON HTTPInfo(created_at DESC);
    END IF;
END
$$;

-- Creates a Composite index for HTTPInfo between details_hash and created_at
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfo_combined') THEN
        CREATE INDEX idx_httpinfo_combined ON HTTPInfo(details_hash, created_at DESC);
    END IF;
END
$$;

-- Optimize for 'ssl_info' key in HTTPInfo details
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfo_ssl_info') THEN
        CREATE INDEX idx_httpinfo_ssl_info ON HTTPInfo USING gin ((details -> 'ssl_info') jsonb_path_ops);
    END IF;
END
$$;

-- Indexes for the HTTPInfoIndex table -----------------------------------------

-- Creates an index for the HTTPInfoIndex table on the httpinfo_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfoindex_httpinfo_id') THEN
        CREATE INDEX idx_httpinfoindex_httpinfo_id ON HTTPInfoIndex(httpinfo_id);
    END IF;
END
$$;

-- Creates an index for the HTTPInfoIndex table on the index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfoindex_index_id') THEN
        CREATE INDEX idx_httpinfoindex_index_id ON HTTPInfoIndex(index_id);
    END IF;
END
$$;

-- Composite index for HTTPInfoIndex
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_httpinfoindex_combined') THEN
        CREATE INDEX idx_httpinfoindex_combined ON HTTPInfoIndex(httpinfo_id, index_id);
    END IF;
END
$$;

-- Indexes for NetInfo table ---------------------------------------------------



-- Creates an index for the NetInfo details column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_json_netinfo_details') THEN
        CREATE INDEX idx_json_netinfo_details ON NetInfo USING gin (details jsonb_path_ops);
    END IF;
END
$$;

-- Creates an index for the NetInfo last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfo_last_updated_at') THEN
        CREATE INDEX idx_netinfo_last_updated_at ON NetInfo(last_updated_at DESC);
    END IF;
END
$$;

-- Indexes for the NetInfoIndex table ------------------------------------------

-- Creates an index for the NetInfoIndex table on the netinfo_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfoindex_netinfo_id') THEN
        CREATE INDEX idx_netinfoindex_netinfo_id ON NetInfoIndex(netinfo_id);
    END IF;
END
$$;

-- Creates an index for the NetInfoIndex table on the index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfoindex_index_id') THEN
        CREATE INDEX idx_netinfoindex_index_id ON NetInfoIndex(index_id);
    END IF;
END
$$;

-- Composite index for NetInfoIndex
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_netinfoindex_combined') THEN
        CREATE INDEX idx_netinfoindex_combined ON NetInfoIndex(netinfo_id, index_id);
    END IF;
END
$$;


-- Indexes for the Events table ------------------------------------------------

-- Creates an index for the Events source_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_source_id') THEN
        CREATE INDEX idx_events_source_id ON Events(source_id);
    END IF;
END
$$;

-- Creates an index for the Events expires_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_expires_at') THEN
        CREATE INDEX idx_events_expires_at
        ON Events (expires_at)
        WHERE expires_at IS NOT NULL;
    END IF;
END
$$;

-- Creates an index for the Events event_type column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_event_type') THEN
        CREATE INDEX idx_events_event_type ON Events(event_type);
    END IF;
END
$$;

-- Creates an index for the Events event_severity column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_event_severity') THEN
        CREATE INDEX idx_events_event_severity ON Events(event_severity);
    END IF;
END
$$;

-- Creates an index for the Events event_timestamp column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_event_timestamp') THEN
        CREATE INDEX idx_events_event_timestamp ON Events(event_timestamp);
    END IF;
END
$$;

-- Creates an index for the Events details column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_details') THEN
        CREATE INDEX idx_events_details ON Events USING gin(details jsonb_path_ops);
    END IF;
END
$$;

-- Creates an index for the Events last_updated_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_last_updated_at') THEN
        CREATE INDEX idx_events_last_updated_at ON Events(last_updated_at);
    END IF;
END
$$;

-- Creates an index for the Events created_at column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_created_at') THEN
        CREATE INDEX idx_events_created_at ON Events(created_at);
    END IF;
END
$$;

-- Creates a Composite index for the Events table between source_id and event_timestamp
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_events_combined') THEN
        CREATE INDEX idx_events_combined ON Events(source_id, event_timestamp);
    END IF;
END
$$;

-- Indexes for the SourceOwnerIndex table ---------------------------------------

-- Creates an index for SourceOwnerIndex source_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourceownerindex_source_id') THEN
        CREATE INDEX idx_sourceownerindex_source_id ON SourceOwnerIndex(source_id);
    END IF;
END
$$;

-- Creates an index for SourceOwnerIndex owner_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_sourceownerindex_owner_id') THEN
        CREATE INDEX idx_sourceownerindex_owner_id ON SourceOwnerIndex(owner_id);
    END IF;
END
$$;


-- Indexes for the SourceSearchIndex table ---------------------------------------

-- Creates an index for the SourceSearchIndex source_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_ssi_source_id') THEN
        CREATE INDEX idx_ssi_source_id ON SourceSearchIndex(source_id);
    END IF;
END
$$;

-- Creates an index for the SourceSearchIndex index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_ssi_index_id') THEN
        CREATE INDEX idx_ssi_index_id ON SourceSearchIndex(index_id);
    END IF;
END
$$;

-- Indexes for WebObjectsIndex table -----------------------------------------

-- Creates an index for the WebObjectsIndex index_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_woi_index_id') THEN
        CREATE INDEX idx_woi_index_id ON WebObjectsIndex(index_id);
    END IF;
END
$$;

-- Creates an index for the WebObjectsIndex object_id column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_woi_object_id') THEN
        CREATE INDEX idx_woi_object_id ON WebObjectsIndex(object_id);
    END IF;
END
$$;

--------------------------------------------------------------------------------
-- Full Text Search setup

-- SearchIndex Full Text Search (FTS)
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_name = 'searchindex'
        AND column_name = 'tsv'
    ) THEN
        ALTER TABLE SearchIndex ADD COLUMN tsv tsvector;
    END IF;
END
$$;

-- Update the tsvector column
UPDATE SearchIndex SET tsv = to_tsvector('english', coalesce(page_url, '') || ' ' || coalesce(title, '') || ' ' || coalesce(summary, ''));

-- Create a trigger to update the tsvector column
CREATE OR REPLACE FUNCTION searchindex_tsv_trigger() RETURNS trigger AS $$
BEGIN
    NEW.tsv := to_tsvector('english', coalesce(NEW.page_url, '') || ' ' || coalesce(NEW.title, '') || ' ' || coalesce(NEW.summary, ''));
    RETURN NEW;
END
$$ LANGUAGE plpgsql;

--  Creates a trigger to update the tsvector column on insert or update of SearchIndex
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_trigger
        WHERE tgname = 'trg_searchindex_tsv'
          AND tgrelid = 'searchindex'::regclass
    ) THEN
        CREATE TRIGGER trg_searchindex_tsv
        BEFORE INSERT OR UPDATE ON SearchIndex
        FOR EACH ROW
        EXECUTE FUNCTION searchindex_tsv_trigger();
    END IF;
END
$$;

-- Creates an index for the SearchIndex tsv column
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_indexes WHERE indexname = 'idx_searchindex_tsv') THEN
        CREATE INDEX idx_searchindex_tsv ON SearchIndex USING gin(tsv);
    END IF;
END
$$;

-- WebObjects Full Text Search (FTS)
DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM information_schema.columns
        WHERE table_name  = 'webobjects'
        AND   column_name = 'object_content_fts'
    ) THEN
        ALTER TABLE WebObjects ADD COLUMN object_content_fts tsvector;
    END IF;
END
$$;

UPDATE WebObjects
SET object_content_fts = to_tsvector('english', coalesce(object_content, ''))
WHERE object_content_fts IS NULL;

CREATE INDEX IF NOT EXISTS idx_webobjects_object_content_fts
ON WebObjects
USING gin(object_content_fts);

-- Create a trigger to update the tsvector column for WebObjects
CREATE OR REPLACE FUNCTION webobjects_content_trigger() RETURNS trigger AS $$
BEGIN
  NEW.object_content_fts := to_tsvector('english', coalesce(NEW.object_content, ''));
  RETURN NEW;
END
$$ LANGUAGE plpgsql;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_webobjects_content') THEN
        CREATE TRIGGER trg_webobjects_content BEFORE INSERT OR UPDATE
        ON WebObjects FOR EACH ROW EXECUTE FUNCTION webobjects_content_trigger();
    END IF;
END
$$;

--------------------------------------------------------------------------------
-- Foundational time-series schema (v1.9).
-- Metric definitions are configuration only; observations are append-only facts.
CREATE TABLE IF NOT EXISTS TimeSeriesMetrics (
    metric_id BIGSERIAL PRIMARY KEY,
    metric_key VARCHAR(255) NOT NULL UNIQUE,
    display_name VARCHAR(255) NOT NULL,
    description TEXT,
    source_kind VARCHAR(64) NOT NULL,
    value_type VARCHAR(32) NOT NULL,
    aggregate VARCHAR(32) NOT NULL,
    bucket VARCHAR(32) NOT NULL,
    time_basis VARCHAR(32) NOT NULL,
    dedupe_scope VARCHAR(64) NOT NULL,
    object_type VARCHAR(64) NOT NULL,
    failure_policy VARCHAR(64) NOT NULL,
    selector JSONB NOT NULL,
    dimensions JSONB,
    retention_policy JSONB,
    cardinality_policy JSONB,
    unit VARCHAR(64),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    store_value_text BOOLEAN NOT NULL DEFAULT FALSE,
    hash_only BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- Time-series rows are owned by their Source. Other optional operational
-- references are nulled when those records are removed so history survives.
CREATE TABLE IF NOT EXISTS TimeSeriesObservations (
    observation_id BIGSERIAL PRIMARY KEY,
    metric_id BIGINT NOT NULL REFERENCES TimeSeriesMetrics(metric_id) ON DELETE RESTRICT,
    observed_at TIMESTAMPTZ NOT NULL,
    effective_at TIMESTAMPTZ,
    collected_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    source_updated_at TIMESTAMPTZ,
    bucket_start TIMESTAMPTZ NOT NULL,
    bucket_end TIMESTAMPTZ NOT NULL,
    information_seed_id BIGINT REFERENCES InformationSeed(information_seed_id) ON DELETE SET NULL,
    information_seed_candidate_id BIGINT REFERENCES InformationSeedCandidate(information_seed_candidate_id) ON DELETE SET NULL,
    source_id BIGINT REFERENCES Sources(source_id) ON DELETE CASCADE,
    source_information_seed_id BIGINT REFERENCES SourceInformationSeedIndex(source_information_seed_id) ON DELETE SET NULL,
    index_id BIGINT REFERENCES SearchIndex(index_id) ON DELETE SET NULL,
    entity_id BIGINT REFERENCES Entities(entity_id) ON DELETE SET NULL,
    subject_type VARCHAR(64),
    subject_id BIGINT,
    object_type VARCHAR(64),
    object_id BIGINT,
    correlation_rule_id BIGINT REFERENCES CorrelationRules(rule_id) ON DELETE SET NULL,
    correlation_object_type_1 VARCHAR(64),
    correlation_object_id_1 BIGINT,
    correlation_object_type_2 VARCHAR(64),
    correlation_object_id_2 BIGINT,
    value_numeric NUMERIC,
    value_integer BIGINT,
    value_boolean BOOLEAN,
    value_text TEXT,
    value_json JSONB,
    value_timestamp TIMESTAMPTZ,
    value_hash VARCHAR(64) NOT NULL,
    series_hash VARCHAR(64) NOT NULL,
    previous_observation_id BIGINT REFERENCES TimeSeriesObservations(observation_id) ON DELETE SET NULL,
    previous_value_hash VARCHAR(64),
    is_changed BOOLEAN NOT NULL DEFAULT FALSE,
    change_type VARCHAR(32),
    change_delta_numeric NUMERIC,
    change_detected_at TIMESTAMPTZ,
    dedupe_key VARCHAR(64) NOT NULL UNIQUE,
    dimensions JSONB,
    provenance JSONB,
    provenance_hash VARCHAR(64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS TimeSeriesActiveSeries (
    metric_id BIGINT NOT NULL REFERENCES TimeSeriesMetrics(metric_id) ON DELETE RESTRICT,
    series_hash VARCHAR(64) NOT NULL, series_identity TEXT NOT NULL, reference_count BIGINT NOT NULL DEFAULT 1 CHECK (reference_count > 0),
    PRIMARY KEY (metric_id, series_hash)
);
CREATE TABLE IF NOT EXISTS TimeSeriesActiveDimensionValues (
    metric_id BIGINT NOT NULL REFERENCES TimeSeriesMetrics(metric_id) ON DELETE RESTRICT,
    dimension_key TEXT NOT NULL, value_hash VARCHAR(64) NOT NULL, canonical_value TEXT NOT NULL, reference_count BIGINT NOT NULL DEFAULT 1 CHECK(reference_count > 0),
    PRIMARY KEY (metric_id, dimension_key, value_hash)
);
CREATE TABLE IF NOT EXISTS TimeSeriesObservationSeries (
    observation_id BIGINT NOT NULL REFERENCES TimeSeriesObservations(observation_id) ON DELETE CASCADE,
    metric_id BIGINT NOT NULL, series_hash VARCHAR(64) NOT NULL,
    PRIMARY KEY (observation_id, metric_id, series_hash),
    FOREIGN KEY (metric_id, series_hash) REFERENCES TimeSeriesActiveSeries(metric_id, series_hash) ON DELETE RESTRICT
);
CREATE INDEX IF NOT EXISTS idx_ts_observation_series_identity ON TimeSeriesObservationSeries(metric_id, series_hash);
CREATE TABLE IF NOT EXISTS TimeSeriesObservationDimensions (
    observation_id BIGINT NOT NULL REFERENCES TimeSeriesObservations(observation_id) ON DELETE CASCADE,
    metric_id BIGINT NOT NULL, dimension_key TEXT NOT NULL, value_hash VARCHAR(64) NOT NULL,
    PRIMARY KEY (observation_id, metric_id, dimension_key, value_hash),
    FOREIGN KEY (metric_id, dimension_key, value_hash) REFERENCES TimeSeriesActiveDimensionValues(metric_id, dimension_key, value_hash) ON DELETE RESTRICT
);
CREATE INDEX IF NOT EXISTS idx_ts_observation_dimensions_identity ON TimeSeriesObservationDimensions(metric_id, dimension_key, value_hash);

CREATE TABLE IF NOT EXISTS TimeSeriesSeriesSlots (
    metric_id BIGINT NOT NULL REFERENCES TimeSeriesMetrics(metric_id) ON DELETE RESTRICT,
    slot_number BIGINT NOT NULL, series_hash VARCHAR(64) NOT NULL, identity_value TEXT NOT NULL,
    PRIMARY KEY (metric_id, slot_number), UNIQUE (metric_id, series_hash)
);
CREATE TABLE IF NOT EXISTS TimeSeriesCardinalityTokens (
    token_number BIGINT PRIMARY KEY CHECK (token_number >= 0)
);
INSERT INTO TimeSeriesCardinalityTokens(token_number)
SELECT generate_series(0, 99999) ON CONFLICT DO NOTHING;
CREATE TABLE IF NOT EXISTS TimeSeriesDimensionSlots (
    metric_id BIGINT NOT NULL REFERENCES TimeSeriesMetrics(metric_id) ON DELETE RESTRICT,
    dimension_key TEXT NOT NULL, slot_number BIGINT NOT NULL, value_hash VARCHAR(64) NOT NULL, identity_value TEXT NOT NULL,
    PRIMARY KEY (metric_id, dimension_key, slot_number), UNIQUE (metric_id, dimension_key, value_hash)
);
CREATE TABLE IF NOT EXISTS DatabaseWriterCompatibility (
    lock_id INTEGER PRIMARY KEY CHECK(lock_id = 1), writer_generation TEXT NOT NULL
);
INSERT INTO DatabaseWriterCompatibility(lock_id,writer_generation) VALUES (1,'verified-ownership-v1.18')
ON CONFLICT (lock_id) DO UPDATE SET writer_generation=EXCLUDED.writer_generation;

CREATE TABLE IF NOT EXISTS TimeSeriesAggregates (
    aggregate_id BIGSERIAL PRIMARY KEY,
    metric_id BIGINT NOT NULL REFERENCES TimeSeriesMetrics(metric_id) ON DELETE RESTRICT,
    bucket_start TIMESTAMPTZ NOT NULL,
    bucket_end TIMESTAMPTZ NOT NULL,
    information_seed_id BIGINT REFERENCES InformationSeed(information_seed_id) ON DELETE SET NULL,
    information_seed_candidate_id BIGINT REFERENCES InformationSeedCandidate(information_seed_candidate_id) ON DELETE SET NULL,
    source_id BIGINT REFERENCES Sources(source_id) ON DELETE CASCADE,
    source_information_seed_id BIGINT REFERENCES SourceInformationSeedIndex(source_information_seed_id) ON DELETE SET NULL,
    index_id BIGINT REFERENCES SearchIndex(index_id) ON DELETE SET NULL,
    entity_id BIGINT REFERENCES Entities(entity_id) ON DELETE SET NULL,
    subject_type VARCHAR(64),
    subject_id BIGINT,
    object_type VARCHAR(64),
    object_id BIGINT,
    correlation_rule_id BIGINT REFERENCES CorrelationRules(rule_id) ON DELETE SET NULL,
    correlation_object_type_1 VARCHAR(64),
    correlation_object_id_1 BIGINT,
    correlation_object_type_2 VARCHAR(64),
    correlation_object_id_2 BIGINT,
    dimensions JSONB,
    value_count BIGINT NOT NULL DEFAULT 0,
    occurrence_total NUMERIC NOT NULL DEFAULT 0,
    distinct_value_count BIGINT NOT NULL DEFAULT 0,
    numeric_count BIGINT NOT NULL DEFAULT 0,
    numeric_sum NUMERIC,
    numeric_min NUMERIC,
    numeric_max NUMERIC,
    numeric_avg NUMERIC,
    percentile_50 NUMERIC,
    percentile_75 NUMERIC,
    percentile_90 NUMERIC,
    percentile_95 NUMERIC,
    percentile_99 NUMERIC,
    first_observation_id BIGINT REFERENCES TimeSeriesObservations(observation_id) ON DELETE SET NULL,
    first_observed_at TIMESTAMPTZ,
    first_value_numeric NUMERIC,
    first_value_text TEXT,
    first_value_hash VARCHAR(64),
    last_observation_id BIGINT REFERENCES TimeSeriesObservations(observation_id) ON DELETE SET NULL,
    last_observed_at TIMESTAMPTZ,
    last_value_numeric NUMERIC,
    last_value_text TEXT,
    last_value_hash VARCHAR(64),
    last_value_boolean BOOLEAN,
    last_value_json JSONB,
    first_seen_at TIMESTAMPTZ,
    last_seen_at TIMESTAMPTZ,
    change_count BIGINT NOT NULL DEFAULT 0,
    aggregate_hash VARCHAR(64) NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    deleted_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS TimeSeriesAggregationRuns (
    run_key VARCHAR(255) PRIMARY KEY,
    status VARCHAR(32) NOT NULL,
    checkpoint_at TIMESTAMPTZ,
    range_start TIMESTAMPTZ,
    range_end TIMESTAMPTZ,
    started_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    completed_at TIMESTAMPTZ,
    last_error TEXT,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS EntityObservationBackfillCheckpoints (
    job_name VARCHAR(255) PRIMARY KEY,
    last_observation_id BIGINT NOT NULL DEFAULT 0,
    affected_start TIMESTAMPTZ,
    affected_end TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_timeseriesmetrics_enabled ON TimeSeriesMetrics(enabled, deleted_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesmetrics_dimensions_gin ON TimeSeriesMetrics USING GIN(dimensions);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_metric_bucket ON TimeSeriesObservations(metric_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_seed ON TimeSeriesObservations(information_seed_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_seed_candidate ON TimeSeriesObservations(information_seed_candidate_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_source ON TimeSeriesObservations(source_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_index ON TimeSeriesObservations(index_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_entity ON TimeSeriesObservations(entity_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_subject ON TimeSeriesObservations(subject_type, subject_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_object ON TimeSeriesObservations(object_type, object_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_correlation_rule ON TimeSeriesObservations(correlation_rule_id, observed_at);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_dedupe_key ON TimeSeriesObservations(dedupe_key);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_dimensions_gin ON TimeSeriesObservations USING GIN(dimensions);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_series_history ON TimeSeriesObservations(series_hash, observed_at, observation_id);
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_active_metric_observed ON TimeSeriesObservations(metric_id, observed_at, observation_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_active_metric_effective ON TimeSeriesObservations(metric_id, effective_at, observation_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_timeseriesobservations_active_metric_source_updated ON TimeSeriesObservations(metric_id, source_updated_at, observation_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_active_metric_bucket ON TimeSeriesAggregates(metric_id, bucket_start, aggregate_id) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_seed ON TimeSeriesAggregates(information_seed_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_seed_candidate ON TimeSeriesAggregates(information_seed_candidate_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_source ON TimeSeriesAggregates(source_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_index ON TimeSeriesAggregates(index_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_entity ON TimeSeriesAggregates(entity_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_subject ON TimeSeriesAggregates(subject_type, subject_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_object ON TimeSeriesAggregates(object_type, object_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_correlation_rule ON TimeSeriesAggregates(correlation_rule_id, bucket_start);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_aggregate_hash ON TimeSeriesAggregates(aggregate_hash);
CREATE INDEX IF NOT EXISTS idx_timeseriesaggregates_dimensions_gin ON TimeSeriesAggregates USING GIN(dimensions);
--------------------------------------------------------------------------------

--------------------------------------------------------------------------------
-- Functions and Triggers setup

-- Trigger function to send notifications for new events
CREATE OR REPLACE FUNCTION notify_new_event()
RETURNS TRIGGER AS $$
BEGIN
    PERFORM pg_notify(
        'new_event',
        json_build_object(
            'event_sha256', NEW.event_sha256,
            'event_type', NEW.event_type,
            'source_id', NEW.source_id,
            'event_timestamp', NEW.event_timestamp
        )::text
    );
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;


-- Create a trigger to call the function on INSERT
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_notify_new_event') THEN
        CREATE TRIGGER trg_notify_new_event
        AFTER INSERT ON Events
        FOR EACH ROW
        EXECUTE FUNCTION notify_new_event();
    END IF;
END
$$;



-- Creates a trigger to update the last_updated_at column on Sources table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_sources_last_updated_before_update') THEN
		CREATE TRIGGER trg_update_sources_last_updated_before_update
		BEFORE UPDATE ON Sources
		FOR EACH ROW
		EXECUTE FUNCTION update_last_updated_at_column();
	END IF;
END
$$;

-- Create a trigger to update the last_updated_at column for InformationSeed table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_information_seed_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_information_seed_last_updated_before_update
        BEFORE UPDATE ON InformationSeed
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Create a trigger to update the last_updated_at column for SourceInformationSeedIndex table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_sourceinformationseedidx_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_sourceinformationseedidx_last_updated_before_update
        BEFORE UPDATE ON SourceInformationSeedIndex
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on SearchIndex table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_searchindex_last_updated_before_update') THEN
		CREATE TRIGGER trg_update_searchindex_last_updated_before_update
		BEFORE UPDATE ON SearchIndex
		FOR EACH ROW
		EXECUTE FUNCTION update_last_updated_at_column();
	END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on Owners table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_owners_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_owners_last_updated_before_update
        BEFORE UPDATE ON Owners
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on NetInfo table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_netinfo_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_netinfo_last_updated_before_update
        BEFORE UPDATE ON NetInfo
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on HTTPInfo table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_httpinfo_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_httpinfo_last_updated_before_update
        BEFORE UPDATE ON HTTPInfo
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on WebObjects table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_webobjects_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_webobjects_last_updated_before_update
        BEFORE UPDATE ON WebObjects
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on MetaTags table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_metatags_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_metatags_last_updated_before_update
        BEFORE UPDATE ON MetaTags
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on Keywords table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_keywords_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_keywords_last_updated_before_update
        BEFORE UPDATE ON Keywords
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on SourceOwnerIndex table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_sourceowner_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_sourceowner_last_updated_before_update
        BEFORE UPDATE ON SourceOwnerIndex
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on SourceSearchIndex table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_ssi_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_ssi_last_updated_before_update
        BEFORE UPDATE ON SourceSearchIndex
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Creates a trigger to update the last_updated_at column on KeywordIndex table
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_update_keywordindex_last_updated_before_update') THEN
        CREATE TRIGGER trg_update_keywordindex_last_updated_before_update
        BEFORE UPDATE ON KeywordIndex
        FOR EACH ROW
        EXECUTE FUNCTION update_last_updated_at_column();
    END IF;
END
$$;

-- Function to handle orphaned records in the HTTPInfo and NetInfo tables
CREATE OR REPLACE FUNCTION cleanup_orphaned_httpinfo()
RETURNS void AS $$
BEGIN
    DELETE FROM HTTPInfo
    WHERE NOT EXISTS (
        SELECT 1 FROM HTTPInfoIndex
        WHERE HTTPInfo.httpinfo_id = HTTPInfoIndex.httpinfo_id
    );
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION cleanup_orphaned_netinfo()
RETURNS void AS $$
BEGIN
    DELETE FROM NetInfo
    WHERE NOT EXISTS (
        SELECT 1 FROM NetInfoIndex
        WHERE NetInfo.netinfo_id = NetInfoIndex.netinfo_id
    );
END;
$$ LANGUAGE plpgsql;

-- Function to handle the deletion of shared entities when no longer linked to any Source.
--
-- Concurrency contract (WP-REL230-RC2 / RC2-A), unchanged by RC5: the parent
-- artifact row is locked FOR UPDATE before the remaining links are counted.
-- Without that lock, READ COMMITTED hides an uncommitted link from the count,
-- the DELETE waits on the inserter's foreign-key row lock and then proceeds
-- once it commits; because the link tables cascade from the parent, the other
-- page's just-committed link would silently disappear.
--
-- The trigger runs once per DELETE statement. For every distinct parent
-- referenced by the deleted rows it takes the same FOR UPDATE row lock the RC2
-- integrity fix introduced, re-counts the remaining links and deletes the
-- parent only when none remain. FOR UPDATE conflicts with the KEY SHARE lock a
-- concurrent link INSERT needs for its foreign key, so a reference committed
-- while the statement was running is always seen by the re-count.
--
-- Parents are processed in ascending ID order. Two concurrent multi-parent
-- deletions therefore acquire the same locks in the same order and cannot form
-- a lock cycle, and one statement locks each parent once instead of once per
-- deleted link.
CREATE OR REPLACE FUNCTION handle_shared_entity_deletion()
RETURNS TRIGGER AS $$
DECLARE
    target_id BIGINT;
BEGIN
    IF TG_TABLE_NAME = 'metatagsindex' THEN
        FOR target_id IN SELECT DISTINCT metatag_id FROM deleted_links ORDER BY metatag_id LOOP
            PERFORM 1 FROM MetaTags WHERE metatag_id = target_id FOR UPDATE;
            IF FOUND THEN
                IF NOT EXISTS (SELECT 1 FROM MetaTagsIndex WHERE metatag_id = target_id) THEN
                    DELETE FROM MetaTags WHERE metatag_id = target_id;
                END IF;
            END IF;
        END LOOP;
    ELSIF TG_TABLE_NAME = 'webobjectsindex' THEN
        FOR target_id IN SELECT DISTINCT object_id FROM deleted_links ORDER BY object_id LOOP
            PERFORM 1 FROM WebObjects WHERE object_id = target_id FOR UPDATE;
            IF FOUND THEN
                IF NOT EXISTS (SELECT 1 FROM WebObjectsIndex WHERE object_id = target_id) THEN
                    DELETE FROM WebObjects WHERE object_id = target_id;
                END IF;
            END IF;
        END LOOP;
    ELSIF TG_TABLE_NAME = 'keywordindex' THEN
        FOR target_id IN SELECT DISTINCT keyword_id FROM deleted_links ORDER BY keyword_id LOOP
            PERFORM 1 FROM Keywords WHERE keyword_id = target_id FOR UPDATE;
            IF FOUND THEN
                IF NOT EXISTS (SELECT 1 FROM KeywordIndex WHERE keyword_id = target_id) THEN
                    DELETE FROM Keywords WHERE keyword_id = target_id;
                END IF;
            END IF;
        END LOOP;
    ELSIF TG_TABLE_NAME = 'netinfoindex' THEN
        FOR target_id IN SELECT DISTINCT netinfo_id FROM deleted_links ORDER BY netinfo_id LOOP
            PERFORM 1 FROM NetInfo WHERE netinfo_id = target_id FOR UPDATE;
            IF FOUND THEN
                IF NOT EXISTS (SELECT 1 FROM NetInfoIndex WHERE netinfo_id = target_id) THEN
                    DELETE FROM NetInfo WHERE netinfo_id = target_id;
                END IF;
            END IF;
        END LOOP;
    ELSIF TG_TABLE_NAME = 'httpinfoindex' THEN
        FOR target_id IN SELECT DISTINCT httpinfo_id FROM deleted_links ORDER BY httpinfo_id LOOP
            PERFORM 1 FROM HTTPInfo WHERE httpinfo_id = target_id FOR UPDATE;
            IF FOUND THEN
                IF NOT EXISTS (SELECT 1 FROM HTTPInfoIndex WHERE httpinfo_id = target_id) THEN
                    DELETE FROM HTTPInfo WHERE httpinfo_id = target_id;
                END IF;
            END IF;
        END LOOP;
    END IF;
    RETURN NULL;
END;
$$ LANGUAGE plpgsql;

-- Triggers to handle the deletion of shared entities.
--
-- One AFTER DELETE FOR EACH STATEMENT trigger per link table. The transition
-- table exposes the deleted links so the function can deduplicate parent IDs
-- and lock each parent once. DROP + CREATE keeps fresh installs and repeated
-- migrations converging on the same definition.

DROP TRIGGER IF EXISTS trg_after_delete_metatagsindex ON MetaTagsIndex;
CREATE TRIGGER trg_after_delete_metatagsindex
AFTER DELETE ON MetaTagsIndex
REFERENCING OLD TABLE AS deleted_links
FOR EACH STATEMENT
EXECUTE FUNCTION handle_shared_entity_deletion();

DROP TRIGGER IF EXISTS trg_after_delete_webobjectsindex ON WebObjectsIndex;
CREATE TRIGGER trg_after_delete_webobjectsindex
AFTER DELETE ON WebObjectsIndex
REFERENCING OLD TABLE AS deleted_links
FOR EACH STATEMENT
EXECUTE FUNCTION handle_shared_entity_deletion();

DROP TRIGGER IF EXISTS trg_after_delete_keywordindex ON KeywordIndex;
CREATE TRIGGER trg_after_delete_keywordindex
AFTER DELETE ON KeywordIndex
REFERENCING OLD TABLE AS deleted_links
FOR EACH STATEMENT
EXECUTE FUNCTION handle_shared_entity_deletion();

DROP TRIGGER IF EXISTS trg_after_delete_netinfoindex ON NetInfoIndex;
CREATE TRIGGER trg_after_delete_netinfoindex
AFTER DELETE ON NetInfoIndex
REFERENCING OLD TABLE AS deleted_links
FOR EACH STATEMENT
EXECUTE FUNCTION handle_shared_entity_deletion();

DROP TRIGGER IF EXISTS trg_after_delete_httpinfoindex ON HTTPInfoIndex;
CREATE TRIGGER trg_after_delete_httpinfoindex
AFTER DELETE ON HTTPInfoIndex
REFERENCING OLD TABLE AS deleted_links
FOR EACH STATEMENT
EXECUTE FUNCTION handle_shared_entity_deletion();

-- Function to handle the deletion of SearchIndex entries when no longer linked to any Source.
CREATE OR REPLACE FUNCTION handle_searchindex_deletion()
RETURNS TRIGGER AS $$
BEGIN
    -- Check if there are no more links in SourceSearchIndex for the index_id of the deleted row
    IF (SELECT COUNT(*) FROM SourceSearchIndex WHERE index_id = OLD.index_id) = 0 THEN
        -- If no more links exist, delete the SearchIndex entry
        DELETE FROM SearchIndex WHERE index_id = OLD.index_id;
    END IF;
    RETURN OLD;
END;
$$ LANGUAGE plpgsql;

-- Creates a trigger to handle the deletion of SearchIndex entries when no longer linked to any Source.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'trg_after_delete_source_searchindex') THEN
        CREATE TRIGGER trg_after_delete_source_searchindex
        AFTER DELETE ON SourceSearchIndex
        FOR EACH ROW EXECUTE FUNCTION handle_searchindex_deletion();
    END IF;
END
$$;

-- Ensure that the ON CASCADE DELETE is defined correctly:
ALTER TABLE Screenshots DROP CONSTRAINT IF EXISTS screenshots_index_id_fkey;
ALTER TABLE Screenshots ADD CONSTRAINT screenshots_index_id_fkey FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE;

ALTER TABLE webobjectsindex
DROP CONSTRAINT IF EXISTS webobjectsindex_object_id_fkey;
ALTER TABLE webobjectsindex
DROP CONSTRAINT IF EXISTS webobjectsindex_object_id_fkey1;
ALTER TABLE webobjectsindex
DROP CONSTRAINT IF EXISTS webobjectsindex_index_id_fkey;
ALTER TABLE webobjectsindex
DROP CONSTRAINT IF EXISTS webobjectsindex_index_id_fkey1;
ALTER TABLE webobjectsindex
ADD CONSTRAINT webobjectsindex_object_id_fkey
FOREIGN KEY (object_id)
REFERENCES webobjects(object_id)
ON DELETE CASCADE;

ALTER TABLE webobjectsindex
ADD CONSTRAINT webobjectsindex_index_id_fkey
FOREIGN KEY (index_id)
REFERENCES searchindex(index_id)
ON DELETE CASCADE;


ALTER TABLE metatagsindex DROP CONSTRAINT IF EXISTS metatagsindex_index_id_fkey;
ALTER TABLE metatagsindex ADD CONSTRAINT metatagsindex_index_id_fkey FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE;
ALTER TABLE keywordindex DROP CONSTRAINT IF EXISTS keywordindex_index_id_fkey;
ALTER TABLE keywordindex ADD CONSTRAINT keywordindex_index_id_fkey FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE;
ALTER TABLE netinfoindex DROP CONSTRAINT IF EXISTS netinfoindex_index_id_fkey;
ALTER TABLE netinfoindex ADD CONSTRAINT netinfoindex_index_id_fkey FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE;
ALTER TABLE httpinfoindex DROP CONSTRAINT IF EXISTS httpinfoindex_index_id_fkey;
ALTER TABLE httpinfoindex ADD CONSTRAINT httpinfoindex_index_id_fkey FOREIGN KEY (index_id) REFERENCES SearchIndex(index_id) ON DELETE CASCADE;

-- Atomically claims InformationSeed work for one crowler-engine replica. The
-- row locks and lifecycle update happen in the same statement so concurrent
-- engines cannot receive the same seed. Remove the legacy five-argument
-- signature so old writers cannot claim without token/lease/fencing semantics.
DROP FUNCTION IF EXISTS update_informationseed(integer, varchar, varchar, varchar, varchar);

CREATE OR REPLACE FUNCTION update_informationseed(
    limit_val INTEGER,
    p_priority VARCHAR,
    p_engineID VARCHAR,
    p_processing_timeout VARCHAR,
    p_retry_after VARCHAR,
    p_lease_duration VARCHAR,
    p_max_attempts INTEGER,
    p_claim_token VARCHAR
)
RETURNS TABLE(
    information_seed_id BIGINT,
    created_at TIMESTAMPTZ,
    last_updated_at TIMESTAMPTZ,
    category_id BIGINT,
    usr_id BIGINT,
    information_seed VARCHAR,
    status VARCHAR,
    priority VARCHAR,
    engine VARCHAR,
    last_processed_at TIMESTAMPTZ,
    last_error TEXT,
    last_error_at TIMESTAMPTZ,
    disabled BOOLEAN,
    attempts INTEGER,
    claim_token VARCHAR,
    fencing_token BIGINT,
    lease_expires_at TIMESTAMPTZ,
    heartbeat_at TIMESTAMPTZ,
    next_retry_at TIMESTAMPTZ,
    config JSONB
) AS
$$
DECLARE
    priority_list TEXT[];
    use_priority_filter BOOLEAN := FALSE;
BEGIN
    limit_val := GREATEST(COALESCE(limit_val, 0), 0);
    p_priority := COALESCE(TRIM(p_priority), '');
    p_engineID := COALESCE(TRIM(p_engineID), '');
    p_processing_timeout := COALESCE(TRIM(p_processing_timeout), '');
    p_retry_after := COALESCE(TRIM(p_retry_after), '');
    p_lease_duration := COALESCE(TRIM(p_lease_duration), '');
    p_claim_token := COALESCE(TRIM(p_claim_token), '');

    IF p_engineID = '' THEN
        RAISE EXCEPTION 'engine ID is required to claim information seeds';
    END IF;
    IF p_claim_token = '' THEN
        RAISE EXCEPTION 'claim token is required to claim information seeds';
    END IF;
    IF p_processing_timeout = '' THEN
        p_processing_timeout := '30 minutes';
    END IF;
    IF p_retry_after = '' THEN
        p_retry_after := '1 minute';
    END IF;
    IF p_lease_duration = '' THEN
        p_lease_duration := p_processing_timeout;
    END IF;

    IF p_priority <> '' THEN
        priority_list := ARRAY(
            SELECT TRIM(LOWER(value))
            FROM unnest(string_to_array(p_priority, ',')) AS value
            WHERE TRIM(value) <> ''
        );
        use_priority_filter := COALESCE(array_length(priority_list, 1), 0) > 0;
    END IF;

    RETURN QUERY
    WITH selected_seeds AS (
        SELECT seed.information_seed_id
        FROM InformationSeed AS seed
        WHERE COALESCE(seed.disabled, FALSE) = FALSE
          AND (COALESCE(p_max_attempts, 0) = 0 OR COALESCE(seed.attempts, 0) < p_max_attempts)
          AND (
                NOT use_priority_filter
                OR LOWER(TRIM(seed.priority)) = ANY(priority_list)
              )
          AND (
                LOWER(TRIM(seed.status)) IN ('new', 'pending')
                OR (
                    LOWER(TRIM(seed.status)) = 'processing'
                    AND (
                        (seed.lease_expires_at IS NOT NULL AND seed.lease_expires_at < NOW())
                        OR (
                            seed.lease_expires_at IS NULL
                            AND (
                                seed.last_processed_at IS NULL
                                OR seed.last_processed_at < NOW() - p_processing_timeout::INTERVAL
                            )
                        )
                    )
                )
                OR (
                    LOWER(TRIM(seed.status)) = 'error'
                    AND (
                        (seed.next_retry_at IS NOT NULL AND seed.next_retry_at <= NOW())
                        OR (
                            seed.next_retry_at IS NULL
                            AND (
                                seed.last_error_at IS NULL
                                OR seed.last_error_at < NOW() - p_retry_after::INTERVAL
                            )
                        )
                    )
                )
              )
        ORDER BY CASE
                WHEN LOWER(TRIM(seed.status)) IN ('new', 'pending') THEN 0
                WHEN LOWER(TRIM(seed.status)) = 'processing' THEN 1
                ELSE 2
            END ASC,
            CASE
                WHEN LOWER(TRIM(seed.status)) = 'error' THEN seed.next_retry_at
                ELSE seed.created_at
            END ASC,
            seed.created_at ASC,
            seed.information_seed_id ASC
        FOR UPDATE SKIP LOCKED
        LIMIT limit_val
    )
    UPDATE InformationSeed AS claimed_seed
    SET status = 'processing',
        engine = p_engineID,
        last_processed_at = NOW(),
        attempts = COALESCE(claimed_seed.attempts, 0) + 1,
        claim_token = p_claim_token,
        fencing_token = COALESCE(claimed_seed.fencing_token, 0) + 1,
        lease_expires_at = NOW() + p_lease_duration::INTERVAL,
        heartbeat_at = NOW(),
        next_retry_at = NULL
    FROM selected_seeds
    WHERE claimed_seed.information_seed_id = selected_seeds.information_seed_id
    RETURNING claimed_seed.information_seed_id,
              claimed_seed.created_at,
              claimed_seed.last_updated_at,
              claimed_seed.category_id,
              claimed_seed.usr_id,
              claimed_seed.information_seed,
              claimed_seed.status,
              claimed_seed.priority,
              claimed_seed.engine,
              claimed_seed.last_processed_at,
              claimed_seed.last_error,
              claimed_seed.last_error_at,
              claimed_seed.disabled,
              claimed_seed.attempts,
              claimed_seed.claim_token,
              claimed_seed.fencing_token,
              claimed_seed.lease_expires_at,
              claimed_seed.heartbeat_at,
              claimed_seed.next_retry_at,
              claimed_seed.config;
END;
$$
LANGUAGE plpgsql;

-- Creates a function to fetch and update the sources as an atomic operation
-- this is required to be able to deploy multiple crawlers without the risk of
-- fetching the same source multiple times
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_proc WHERE proname = 'update_sources') THEN
        DROP FUNCTION IF EXISTS update_sources(
                                                INTEGER,
                                                VARCHAR,
                                                VARCHAR,
                                                VARCHAR,
                                                VARCHAR,
                                                VARCHAR,
                                                VARCHAR
                                            );
    END IF;
END
$$;

CREATE OR REPLACE FUNCTION update_sources(
    limit_val INTEGER,
    p_priority VARCHAR,
    p_engineID VARCHAR,
    p_last_ok_update VARCHAR,
    p_last_error VARCHAR,
    p_regular_crawling VARCHAR,
    p_processing_timeout VARCHAR
)
RETURNS TABLE(source_id BIGINT, source_uid TEXT, url TEXT, restricted INT, flags INT, config JSONB, last_updated_at TIMESTAMPTZ, sub_priority INT) AS
$$
DECLARE
    priority_list TEXT[];
    use_priority_filter BOOLEAN := FALSE;
    policy_mode TEXT;
BEGIN
    -- Fenced mode belongs to the operator-owned attempt cutover. Take the
    -- shared advisory lock so an operator mode change waits for in-flight
    -- legacy claims, while legacy claimers do not serialize each other.
    PERFORM pg_advisory_xact_lock_shared(hashtext('crowler:source-crawl-claim-policy'));
    SELECT mode INTO policy_mode
      FROM SourceCrawlClaimPolicy
     WHERE policy_id = 1;
    IF policy_mode = 'fenced' THEN
        RETURN;
    END IF;

    -- Handle nulls and defaults
    p_priority := COALESCE(TRIM(p_priority), '');
    p_last_ok_update := COALESCE(TRIM(p_last_ok_update));
    p_regular_crawling := COALESCE(TRIM(p_regular_crawling));
    p_last_error := COALESCE(TRIM(p_last_error));
    p_processing_timeout := COALESCE(TRIM(p_processing_timeout));

    IF p_last_error = '' THEN
        p_last_error := '15 minutes';
    END IF;
    IF p_processing_timeout = '' THEN
        p_processing_timeout := '1 day';
    END IF;

    -- Parse priority list
    IF p_priority <> '' THEN
        priority_list := ARRAY(
            SELECT TRIM(LOWER(value))
            FROM unnest(string_to_array(p_priority, ',')) AS value
        );
        use_priority_filter := TRUE;
    END IF;

    RETURN QUERY
    WITH SelectedSources AS (
        SELECT s.source_id
        FROM Sources AS s
        WHERE s.disabled = FALSE
          AND (
                -- Priority clause only if priorities provided
                (NOT use_priority_filter OR LOWER(TRIM(s.priority)) = ANY(priority_list))
                AND (
                    -- last_ok_update filter
                    (p_last_ok_update <> '' AND (s.last_updated_at IS NULL OR s.last_updated_at < NOW() - p_last_ok_update::INTERVAL))
                    OR
                    -- regular_crawling filter
                    (p_regular_crawling <> '' AND LOWER(TRIM(s.status)) = 'completed' AND s.last_updated_at < NOW() - p_regular_crawling::INTERVAL)
                    OR
                    -- error fallback
                    (LOWER(TRIM(s.status)) = 'error' AND s.last_updated_at < NOW() - p_last_error::INTERVAL)
                    OR LOWER(TRIM(s.status)) = 'pending'
                    OR LOWER(TRIM(s.status)) = 'new'
                    OR (LOWER(TRIM(s.status)) = 'processing' AND s.last_updated_at < NOW() - p_processing_timeout::INTERVAL)
                    OR s.status IS NULL
                )
              )
        ORDER BY s.sub_priority DESC, s.source_id ASC
        FOR UPDATE SKIP LOCKED
        LIMIT limit_val
    )
    UPDATE Sources
    SET status = 'processing',
        engine = p_engineID
    WHERE Sources.source_id IN (SELECT SelectedSources.source_id FROM SelectedSources)
    RETURNING Sources.source_id, Sources.source_uid::TEXT, Sources.url, Sources.restricted, Sources.flags, Sources.config, Sources.last_updated_at, Sources.sub_priority;
END;
$$
LANGUAGE plpgsql;

--------------------------------------------------------------------------------
-- Special function for data correlation

-- Allows searching for correlated sources based on a specific domain appearing in the details of NetInfo, HTTPInfo, or WebObjects, returning the source_id and url of the correlated sources.
-- SELECT *
-- FROM find_correlated_sources_by_domain('example.com');
DROP FUNCTION IF EXISTS find_correlated_sources_by_domain(TEXT);
CREATE OR REPLACE FUNCTION find_correlated_sources_by_domain(domain TEXT)
RETURNS TABLE (
    source_id BIGINT,
    source_uid TEXT,
    url TEXT
) AS $$
BEGIN
    RETURN QUERY
    WITH PartnerSourcesFromNetInfo AS (
        SELECT DISTINCT ssi.source_id
        FROM NetInfo ni
        JOIN NetInfoIndex nii ON ni.netinfo_id = nii.netinfo_id
        JOIN SourceSearchIndex ssi ON nii.index_id = ssi.index_id
        WHERE ni.details::text LIKE '%' || domain || '%'
    ),
    PartnerSourcesFromHTTPInfo AS (
        SELECT DISTINCT ssi.source_id
        FROM HTTPInfo hi
        JOIN HTTPInfoIndex hii ON hi.httpinfo_id = hii.httpinfo_id
        JOIN SourceSearchIndex ssi ON hii.index_id = ssi.index_id
        WHERE hi.details::text LIKE '%' || domain || '%'
    ),
    PartnerSourcesFromWebObjects AS (
        SELECT DISTINCT ssi.source_id
        FROM WebObjects wo
        JOIN WebObjectsIndex woi ON wo.object_id = woi.object_id
        JOIN SourceSearchIndex ssi ON woi.index_id = ssi.index_id
        WHERE wo.details::text LIKE '%' || domain || '%'
    ),
    AllPartnerSources AS (
        SELECT psni.source_id FROM PartnerSourcesFromNetInfo psni
        UNION
        SELECT pshi.source_id FROM PartnerSourcesFromHTTPInfo pshi
        UNION
        SELECT pswo.source_id FROM PartnerSourcesFromWebObjects pswo
    )

    SELECT DISTINCT s.source_id, COALESCE(s.source_uid, '')::TEXT AS source_uid, s.url
    FROM Sources s
    JOIN AllPartnerSources aps ON s.source_id = aps.source_id;
END;
$$ LANGUAGE plpgsql;

-- Allows searching for a specific query string across the page_url, title, summary, keywords, and metatags of the SearchIndex, returning results that match the query in any of those fields, along with a relevance ranking based on the full-text search score and similarity.
-- SELECT *
-- FROM search_pages('nginx', 'english');
DROP FUNCTION IF EXISTS search_pages(TEXT, TEXT);
CREATE OR REPLACE FUNCTION search_pages(q TEXT, lang TEXT)
RETURNS TABLE(
    index_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    title TEXT,
    snippet TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
SELECT
    si.index_id,
    COALESCE(s.source_uid, '')::TEXT AS source_uid,
    si.page_url::TEXT,
    si.title::TEXT,

    ts_headline(
        lang::regconfig,
        si.summary,
        plainto_tsquery(lang::regconfig, q)
    )::TEXT AS snippet,

    si.created_at,
    si.last_updated_at,

    (
        COALESCE(ts_rank(si.tsv, plainto_tsquery(lang::regconfig, q)),0) * 1.0
        +
        COALESCE(MAX(similarity(si.title, q)),0) * 1.8
        +
        COALESCE(MAX(similarity(k.keyword, q)),0) * 0.6
        +
        COALESCE(MAX(similarity(mt.content, q)),0) * 0.5
    )::REAL AS rank

FROM SearchIndex si

LEFT JOIN KeywordIndex ki
    ON si.index_id = ki.index_id

LEFT JOIN Keywords k
    ON ki.keyword_id = k.keyword_id

LEFT JOIN MetaTagsIndex mti
    ON si.index_id = mti.index_id

LEFT JOIN MetaTags mt
    ON mti.metatag_id = mt.metatag_id

LEFT JOIN SourceSearchIndex ssi
    ON si.index_id = ssi.index_id

LEFT JOIN Sources s
    ON ssi.source_id = s.source_id

WHERE
    si.tsv @@ plainto_tsquery(lang::regconfig, q)
    OR similarity(si.title, q) > 0.3
    OR similarity(k.keyword, q) > 0.4
    OR similarity(mt.content, q) > 0.4

GROUP BY
    si.index_id,
    s.source_uid,
    si.page_url,
    si.title,
    si.summary,
    si.tsv,
    si.created_at,
    si.last_updated_at

ORDER BY rank DESC
--LIMIT 50;
$$;

-- This view aggregates all the relevant details from WebObjects, NetInfo, and HTTPInfo into a single unified view that can be easily queried for correlation and search purposes.
DROP VIEW IF EXISTS Artifacts CASCADE;
CREATE OR REPLACE VIEW Artifacts
AS
SELECT
    'webobject'::text AS object_type,
    wo.object_id AS object_id,
    si.index_id,
    COALESCE(s.source_uid, '')::TEXT AS source_uid,
    si.page_url,
    wo.created_at,
    wo.last_updated_at
FROM WebObjects wo
JOIN WebObjectsIndex woi
    ON wo.object_id = woi.object_id
JOIN SearchIndex si
    ON woi.index_id = si.index_id
LEFT JOIN SourceSearchIndex ssi
    ON si.index_id = ssi.index_id
LEFT JOIN Sources s
    ON ssi.source_id = s.source_id

UNION ALL

SELECT
    'netinfo',
    ni.netinfo_id,
    NULL,
    COALESCE(s.source_uid, '')::TEXT,
    NULL,
    ni.created_at,
    ni.last_updated_at
FROM NetInfo ni
LEFT JOIN NetInfoIndex nii
    ON ni.netinfo_id = nii.netinfo_id
LEFT JOIN SourceSearchIndex ssi
    ON nii.index_id = ssi.index_id
LEFT JOIN Sources s
    ON ssi.source_id = s.source_id

UNION ALL

SELECT
    'httpinfo',
    hi.httpinfo_id,
    NULL,
    COALESCE(s.source_uid, '')::TEXT,
    NULL,
    hi.created_at,
    hi.last_updated_at
FROM HTTPInfo hi
LEFT JOIN HTTPInfoIndex hii
    ON hi.httpinfo_id = hii.httpinfo_id
LEFT JOIN SourceSearchIndex ssi
    ON hii.index_id = ssi.index_id
LEFT JOIN Sources s
    ON ssi.source_id = s.source_id;

-- Allows searching for a specific query string across all the scraped_data JSON fields, returning results that match the query in any of the field values.
-- SELECT *
-- FROM search_scraped_data('nginx');
DROP FUNCTION IF EXISTS search_scraped_data(TEXT);
CREATE OR REPLACE FUNCTION search_scraped_data(q TEXT)
RETURNS TABLE(
    index_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    json_field TEXT,
    json_val TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
SELECT
    ar.index_id,
    ar.source_uid,
    ar.page_url,
    oa.attribute_key,
    oa.attribute_value,
    ar.created_at,
    ar.last_updated_at,

    ts_rank(
        to_tsvector('simple', oa.normalized_value),
        plainto_tsquery('simple', q)
    ) AS rank

FROM ObjectAttributes oa

JOIN Artifacts ar
  ON ar.object_type = oa.object_type
 AND ar.object_id = oa.object_id

WHERE
    to_tsvector('simple', oa.normalized_value)
    @@ plainto_tsquery('simple', q)

ORDER BY rank DESC;
$$;

-- Allows searching for a specific field and value within the scraped_data JSON, returning results that match the field name and have a value similar to the provided field_value.
-- SELECT *
-- FROM search_scraped_data_field('server', 'nginx');
DROP FUNCTION IF EXISTS search_scraped_data_field(TEXT, TEXT);
CREATE OR REPLACE FUNCTION search_scraped_data_field(
    field_name TEXT,
    field_value TEXT
)
RETURNS TABLE(
    index_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    json_field TEXT,
    json_val TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
SELECT
    ar.index_id,
    ar.source_uid,
    ar.page_url,
    oa.attribute_key,
    oa.attribute_value,
    ar.created_at,
    ar.last_updated_at,

    similarity(oa.normalized_value, field_value) AS rank

FROM ObjectAttributes oa

JOIN Artifacts ar
  ON ar.object_type = oa.object_type
 AND ar.object_id = oa.object_id

WHERE
    oa.attribute_key = field_name
    AND oa.normalized_value ILIKE '%' || field_value || '%'

ORDER BY rank DESC;
$$;

-- This function allows searching across all artifacts (WebObjects, NetInfo, HTTPInfo) for a given query string, returning the relevant details and a relevance rank based on the content of the JSON fields.
-- SELECT *
-- FROM search_artifacts('nginx');
DROP FUNCTION IF EXISTS search_artifacts(TEXT);
CREATE OR REPLACE FUNCTION search_artifacts(q TEXT)
RETURNS TABLE(
    source_type TEXT,
    artifact_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    json_field TEXT,
    json_val TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
SELECT
    oa.object_type AS source_type,
    oa.object_id AS artifact_id,
    ar.source_uid,
    ar.page_url,
    oa.attribute_key AS json_field,
    oa.attribute_value AS json_val,
    ar.created_at,
    ar.last_updated_at,

    ts_rank(
        to_tsvector('simple', oa.normalized_value),
        plainto_tsquery('simple', q)
    ) AS rank

FROM ObjectAttributes oa
JOIN Artifacts ar
  ON ar.object_type = oa.object_type
 AND ar.object_id = oa.object_id

WHERE
    to_tsvector('simple', oa.normalized_value)
    @@ plainto_tsquery('simple', q)

ORDER BY rank DESC;
$$;

DROP FUNCTION IF EXISTS search_artifacts_field(TEXT, TEXT);
CREATE OR REPLACE FUNCTION search_artifacts_field(
    field_name TEXT,
    field_value TEXT
)
RETURNS TABLE(
    source_type TEXT,
    artifact_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    json_field TEXT,
    json_val TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
SELECT
    oa.object_type AS source_type,
    oa.object_id AS artifact_id,
    ar.source_uid,
    ar.page_url,
    oa.attribute_key AS json_field,
    oa.attribute_value AS json_val,
    ar.created_at,
    ar.last_updated_at,

    similarity(oa.normalized_value, field_value) AS rank

FROM ObjectAttributes oa
JOIN Artifacts ar
  ON ar.object_type = oa.object_type
 AND ar.object_id = oa.object_id

WHERE
    oa.attribute_key = field_name
    AND oa.normalized_value ILIKE '%' || field_value || '%'

ORDER BY rank DESC;
$$;

-- Allow searching for multiple fields at once, returning only results that match all provided fields
-- SELECT *
-- FROM search_artifacts_fields(
--  '{"server":"nginx","status":"200"}'
-- );
DROP FUNCTION IF EXISTS search_artifacts_fields(JSONB);
CREATE OR REPLACE FUNCTION search_artifacts_fields(filters JSONB)
RETURNS TABLE(
    source_type TEXT,
    artifact_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    matched_fields JSONB,
    rank REAL
)
LANGUAGE SQL
AS $$
WITH filter_pairs AS (
    SELECT key, value
    FROM jsonb_each_text(filters)
),

matches AS (
    SELECT
        oa.object_type,
        oa.object_id,
        ar.source_uid,
        ar.page_url,
        ar.created_at,
        ar.last_updated_at,
        oa.attribute_key,
        oa.attribute_value,
        similarity(oa.normalized_value, f.value) AS similarity_score
    FROM ObjectAttributes oa

    JOIN Artifacts ar
      ON ar.object_type = oa.object_type
     AND ar.object_id = oa.object_id

    JOIN filter_pairs f
      ON oa.attribute_key = f.key
     AND oa.normalized_value ILIKE '%' || f.value || '%'
)

SELECT
    object_type AS source_type,
    object_id AS artifact_id,
    source_uid,
    page_url,
    created_at,
    last_updated_at,
    jsonb_object_agg(attribute_key, attribute_value) AS matched_fields,
    AVG(similarity_score)::REAL AS rank

FROM matches

GROUP BY
    object_type,
    object_id,
    source_uid,
    page_url,
    created_at,
    last_updated_at

HAVING COUNT(*) = (
    SELECT COUNT(*) FROM filter_pairs
)

ORDER BY rank DESC;
$$;

DROP FUNCTION IF EXISTS search_artifacts_by_attribute(TEXT, TEXT);
CREATE OR REPLACE FUNCTION search_artifacts_by_attribute(
    field_name TEXT,
    field_value TEXT
)
RETURNS TABLE(
    source_type TEXT,
    artifact_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    attribute_key TEXT,
    attribute_value TEXT,
    attribute_type TEXT,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
WITH matched_objects AS (
    SELECT
        oa.object_type,
        oa.object_id,
        MAX(similarity(oa.normalized_value, field_value)) AS rank
    FROM ObjectAttributes oa
    WHERE
        oa.attribute_key = field_name
        AND oa.normalized_value ILIKE '%' || field_value || '%'
    GROUP BY oa.object_type, oa.object_id
)

SELECT
    oa.object_type AS source_type,
    oa.object_id AS artifact_id,
    ar.source_uid,
    ar.page_url,
    oa.attribute_key,
    oa.attribute_value,
    oa.attribute_type,
    ar.created_at,
    ar.last_updated_at,
    mo.rank

FROM matched_objects mo

JOIN ObjectAttributes oa
  ON oa.object_type = mo.object_type
 AND oa.object_id = mo.object_id

JOIN Artifacts ar
  ON ar.object_type = oa.object_type
 AND ar.object_id = oa.object_id

ORDER BY mo.rank DESC, oa.attribute_key;
$$;

DROP FUNCTION IF EXISTS search_objects_by_attribute(TEXT, TEXT);
CREATE OR REPLACE FUNCTION search_objects_by_attribute(
    field_name TEXT,
    field_value TEXT
)
RETURNS TABLE(
    source_type TEXT,
    object_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    details JSONB,
    attributes JSONB,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    rank REAL
)
LANGUAGE SQL
AS $$
WITH matched_objects AS (
    SELECT
        oa.object_type,
        oa.object_id,
        MAX(similarity(oa.normalized_value, field_value)) AS rank
    FROM ObjectAttributes oa
    WHERE
        oa.attribute_key = field_name
        AND oa.normalized_value ILIKE '%' || field_value || '%'
    GROUP BY oa.object_type, oa.object_id
)

SELECT
    mo.object_type AS source_type,
    mo.object_id,
    ar.source_uid,
    ar.page_url,

    -- pick correct JSON source
    CASE
        WHEN mo.object_type = 'webobject' THEN wo.details
        WHEN mo.object_type = 'netinfo' THEN ni.details
        WHEN mo.object_type = 'httpinfo' THEN hi.details
        ELSE NULL
    END AS details,

    jsonb_agg(
        jsonb_build_object(
            'key', oa.attribute_key,
            'value', oa.attribute_value,
            'type', oa.attribute_type
        )
    ) AS attributes,

    ar.created_at,
    ar.last_updated_at,
    mo.rank

FROM matched_objects mo

JOIN ObjectAttributes oa
  ON oa.object_type = mo.object_type
 AND oa.object_id = mo.object_id

JOIN Artifacts ar
  ON ar.object_type = mo.object_type
 AND ar.object_id = mo.object_id

-- polymorphic joins
LEFT JOIN WebObjects wo
  ON mo.object_type = 'webobject'
 AND wo.object_id = mo.object_id

LEFT JOIN NetInfo ni
  ON mo.object_type = 'netinfo'
 AND ni.netinfo_id = mo.object_id

LEFT JOIN HTTPInfo hi
  ON mo.object_type = 'httpinfo'
 AND hi.httpinfo_id = mo.object_id

GROUP BY
    mo.object_type,
    mo.object_id,
    ar.source_uid,
    ar.page_url,
    wo.details,
    ni.details,
    hi.details,
    ar.created_at,
    ar.last_updated_at,
    mo.rank

ORDER BY mo.rank DESC;
$$;


DROP FUNCTION IF EXISTS search_objects_by_attributes(JSONB);
CREATE OR REPLACE FUNCTION search_objects_by_attributes(filters JSONB)
RETURNS TABLE(
    source_type TEXT,
    object_id BIGINT,
    source_uid TEXT,
    page_url TEXT,
    details JSONB,
    attributes JSONB,
    created_at TIMESTAMP,
    last_updated_at TIMESTAMP,
    matched_fields JSONB,
    rank REAL
)
LANGUAGE SQL
AS $$
WITH filter_pairs AS (
    SELECT key, value
    FROM jsonb_each_text(filters)
),

matches AS (
    SELECT
        oa.object_type,
        oa.object_id,
        ar.source_uid,
        ar.page_url,
        ar.created_at,
        ar.last_updated_at,
        oa.attribute_key,
        oa.attribute_value,
        oa.attribute_type,
        similarity(oa.normalized_value, f.value) AS similarity_score
    FROM ObjectAttributes oa

    JOIN Artifacts ar
      ON ar.object_type = oa.object_type
     AND ar.object_id = oa.object_id

    JOIN filter_pairs f
      ON oa.attribute_key = f.key
     AND oa.normalized_value ILIKE '%' || f.value || '%'
),

matched_objects AS (
    SELECT
        object_type,
        object_id,
        source_uid,
        page_url,
        created_at,
        last_updated_at,
        jsonb_object_agg(attribute_key, attribute_value) AS matched_fields,
        AVG(similarity_score)::REAL AS rank,
        COUNT(*) AS match_count
    FROM matches
    GROUP BY
        object_type,
        object_id,
        source_uid,
        page_url,
        created_at,
        last_updated_at
    HAVING COUNT(*) = (SELECT COUNT(*) FROM filter_pairs)
)

SELECT
    mo.object_type AS source_type,
    mo.object_id,
    mo.source_uid,
    mo.page_url,

    -- polymorphic details selection
    CASE
        WHEN mo.object_type = 'webobject' THEN wo.details
        WHEN mo.object_type = 'netinfo' THEN ni.details
        WHEN mo.object_type = 'httpinfo' THEN hi.details
        ELSE NULL
    END AS details,

    jsonb_agg(
        jsonb_build_object(
            'key', oa.attribute_key,
            'value', oa.attribute_value,
            'type', oa.attribute_type
        )
    ) AS attributes,

    mo.created_at,
    mo.last_updated_at,
    mo.matched_fields,
    mo.rank

FROM matched_objects mo

JOIN ObjectAttributes oa
  ON oa.object_type = mo.object_type
 AND oa.object_id = mo.object_id

JOIN Artifacts ar
  ON ar.object_type = mo.object_type
 AND ar.object_id = mo.object_id

-- polymorphic joins
LEFT JOIN WebObjects wo
  ON mo.object_type = 'webobject'
 AND wo.object_id = mo.object_id

LEFT JOIN NetInfo ni
  ON mo.object_type = 'netinfo'
 AND ni.netinfo_id = mo.object_id

LEFT JOIN HTTPInfo hi
  ON mo.object_type = 'httpinfo'
 AND hi.httpinfo_id = mo.object_id

GROUP BY
    mo.object_type,
    mo.object_id,
    mo.source_uid,
    mo.page_url,
    wo.details,
    ni.details,
    hi.details,
    mo.created_at,
    mo.last_updated_at,
    mo.matched_fields,
    mo.rank

ORDER BY mo.rank DESC;
$$;

--------------------------------------------------------------------------------
--------------------------------------------------------------------------------
-- User and permissions setup

-- Helper functions:

CREATE OR REPLACE FUNCTION grant_sequence_permissions(schema_name text, target_user text)
RETURNS void AS
$$
DECLARE
    sequence_record record;
BEGIN
    FOR sequence_record IN SELECT sequence_name FROM information_schema.sequences WHERE sequence_schema = schema_name
    LOOP
        EXECUTE format('GRANT USAGE, SELECT, UPDATE ON SEQUENCE %I.%I TO %I', schema_name, sequence_record.sequence_name, target_user);
    END LOOP;
END;
$$
LANGUAGE plpgsql;

-- Dedicated mode keeps its historical role-management order.
\if :db_tuning_cluster
-- Dedicated mode preserves the historical order: schema first, then role
-- password management. Shared mode provisions or validates the role before
-- schema DDL so a role collision cannot leave a partial schema.
SELECT pg_temp.manage_user(
    :'CROWLER_DB_USER',
    :'CROWLER_DB_PASSWORD',
    :'db_shared_mode'::boolean,
    :'DB_REUSE_EXISTING_ROLE'::boolean,
    :'DB_ROTATE_ROLE_PASSWORD'::boolean
);
\endif

-- Grants permissions to the user on the :"POSTGRES_DB" database
GRANT CONNECT ON DATABASE :"POSTGRES_DB" TO :"CROWLER_DB_USER";
GRANT USAGE ON SCHEMA public TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO :"CROWLER_DB_USER";
GRANT EXECUTE ON ALL FUNCTIONS IN SCHEMA public TO :"CROWLER_DB_USER";
\if :db_tuning_cluster
ALTER ROLE :"CROWLER_DB_USER" SET search_path TO public;
\else
ALTER ROLE :"CROWLER_DB_USER" IN DATABASE :"POSTGRES_DB" SET search_path TO public;
\endif
ALTER TABLE searchindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE keywordindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sourceownerindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sourceinformationseedindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE informationseed OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sourcesearchindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE webobjectsindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE metatagsindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE netinfoindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE httpinfoindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE netinfo OWNER TO :"CROWLER_DB_USER";
ALTER TABLE httpinfo OWNER TO :"CROWLER_DB_USER";
ALTER TABLE webobjects OWNER TO :"CROWLER_DB_USER";
ALTER TABLE metatags OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sources OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sourceownership OWNER TO :"CROWLER_DB_USER";
ALTER TABLE crawlapprovals OWNER TO :"CROWLER_DB_USER";
ALTER TABLE crawlproposals OWNER TO :"CROWLER_DB_USER";
ALTER TABLE owners OWNER TO :"CROWLER_DB_USER";
ALTER TABLE screenshots OWNER TO :"CROWLER_DB_USER";
ALTER TABLE keywords OWNER TO :"CROWLER_DB_USER";
ALTER TABLE events OWNER TO :"CROWLER_DB_USER";
ALTER TABLE categories OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sessions OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sourcesessionindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE sourcecategoryindex OWNER TO :"CROWLER_DB_USER";
ALTER TABLE ownerrelationships OWNER TO :"CROWLER_DB_USER";
ALTER TABLE dbschemaversion OWNER TO :"CROWLER_DB_USER";
ALTER TABLE status OWNER TO :"CROWLER_DB_USER";
ALTER TABLE memory OWNER TO :"CROWLER_DB_USER";
ALTER TABLE objectattributes OWNER TO :"CROWLER_DB_USER";
ALTER TABLE entities OWNER TO :"CROWLER_DB_USER";
ALTER TABLE entitymemberships OWNER TO :"CROWLER_DB_USER";
ALTER TABLE correlationrules OWNER TO :"CROWLER_DB_USER";
ALTER TABLE objectcorrelations OWNER TO :"CROWLER_DB_USER";
ALTER TABLE eventschedules OWNER TO :"CROWLER_DB_USER";
ALTER TABLE timeseriesmetrics OWNER TO :"CROWLER_DB_USER";
ALTER TABLE timeseriesobservations OWNER TO :"CROWLER_DB_USER";
ALTER TABLE timeseriesaggregates OWNER TO :"CROWLER_DB_USER";
ALTER TABLE entityobservationbackfillcheckpoints OWNER TO :"CROWLER_DB_USER";
ALTER TABLE emailmailboxstate OWNER TO :"CROWLER_DB_USER";
ALTER TABLE emailmessagestate OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesMetrics OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesObservations OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesActiveSeries OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesActiveDimensionValues OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesSeriesSlots OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesDimensionSlots OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesCardinalityTokens OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesObservationSeries OWNER TO :"CROWLER_DB_USER";
ALTER TABLE TimeSeriesObservationDimensions OWNER TO :"CROWLER_DB_USER";

-- Grants permissions to the user on the :"POSTGRES_DB" database
SELECT grant_sequence_permissions('public', :'CROWLER_DB_USER');

-- Grant permissions to the user on the pg_notify table
GRANT USAGE ON SCHEMA public TO :"CROWLER_DB_USER";
--GRANT SELECT ON pg_notify TO :"CROWLER_DB_USER";
-- Ensure the user can execute the notify function
GRANT EXECUTE ON FUNCTION notify_new_event() TO :"CROWLER_DB_USER";

-- Grant permissions on the schema and events table
GRANT USAGE ON SCHEMA public TO :"CROWLER_DB_USER";
GRANT INSERT, SELECT ON events TO :"CROWLER_DB_USER";

--------------------------------------------------------------------------------
-- DB Parameters tuning
-- Three explicit modes:
--   on / cluster: apply all seven historical dedicated-cluster settings and
--                 reload the server configuration;
--   local:        apply only the settings PostgreSQL accepts per database.
--                 shared_buffers, autovacuum_work_mem, max_wal_size and
--                 max_connections have postmaster/sighup scope and cannot be
--                 set for one database, so they are left untouched;
--   off:          skip every tuning statement (shared cluster).
-- Schema, roles and grants are installed in all modes.

\if :db_tuning_cluster
ALTER SYSTEM SET shared_buffers = :'DB_SHARED_BUFFERS';
ALTER SYSTEM SET work_mem = :'DB_WORK_MEM';
ALTER SYSTEM SET maintenance_work_mem = :'DB_MAINTENANCE_WORK_MEM';
ALTER SYSTEM SET effective_cache_size = :'DB_EFFECTIVE_CACHE_SIZE';
ALTER SYSTEM SET autovacuum_work_mem = :'DB_AUTOVACUUM_WORK_MEM';
ALTER SYSTEM SET max_wal_size = :'DB_MAX_WAL_SIZE';
ALTER SYSTEM SET max_connections = :'DB_MAX_CONNECTIONS';

SELECT pg_reload_conf();
\endif

\if :db_tuning_local
ALTER DATABASE :"POSTGRES_DB" SET work_mem = :'DB_WORK_MEM';
ALTER DATABASE :"POSTGRES_DB" SET maintenance_work_mem = :'DB_MAINTENANCE_WORK_MEM';
ALTER DATABASE :"POSTGRES_DB" SET effective_cache_size = :'DB_EFFECTIVE_CACHE_SIZE';
\echo 'CROWler database setup: database-local tuning applied (work_mem, maintenance_work_mem, effective_cache_size)'
\endif

\if :db_tuning_off
\echo 'CROWler database setup: database tuning skipped (DB_TUNING=off)'
\endif

--------------------------------------------------------------------------------
-- BEGIN SOURCE CRAWL ATTEMPT (schema 1.17)
-- Fenced source-crawl attempt ownership. Internal state only; no prompts,
-- cookies, secrets, HTML, model text or unbounded errors are stored here.

CREATE TABLE IF NOT EXISTS SchemaCapabilities (
    capability              TEXT PRIMARY KEY,
    applied_at              TIMESTAMPTZ NOT NULL,
    applied_by              TEXT NOT NULL,
    checksum                CHAR(64) NOT NULL,
    details                 JSONB NOT NULL DEFAULT '{}',
    CONSTRAINT chk_schema_capabilities_checksum
        CHECK (checksum ~ '^[0-9a-f]{64}$')
);

CREATE TABLE IF NOT EXISTS SourceCrawlAttempts (
    attempt_id       CHAR(64) PRIMARY KEY,
    claim_request_id CHAR(64) NOT NULL,
    source_id        BIGINT NOT NULL,
    generation       BIGINT NOT NULL CHECK (generation > 0),
    engine_id        TEXT NOT NULL CHECK (length(engine_id) BETWEEN 1 AND 256),
    state            TEXT NOT NULL CHECK (state IN (
                         'claimed','superseded','expired','abandoned',
                         'completed','failed','cancelled')),
    claimed_at       TIMESTAMPTZ(6) NOT NULL,
    lease_expires_at TIMESTAMPTZ(6) NOT NULL,
    superseded_by_generation BIGINT,
    terminal_at      TIMESTAMPTZ(6),
    reason_code      VARCHAR(64),
    operation_id     CHAR(64),
    request_id       CHAR(64),
    run_id           TEXT,
    agent_id         TEXT,
    owner            TEXT,
    principal_user_id BIGINT,
    approval_id      CHAR(64),
    approval_sha256  CHAR(64),
    created_at       TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    last_updated_at  TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT uq_source_crawl_attempt_generation UNIQUE (source_id, generation),
    CONSTRAINT uq_source_crawl_attempt_exact_identity UNIQUE (source_id, generation, attempt_id),
    CONSTRAINT uq_source_crawl_attempt_request_source UNIQUE (claim_request_id, source_id),
    CONSTRAINT chk_source_crawl_attempt_request CHECK (claim_request_id ~ '^[a-f0-9]{64}$'),
    CONSTRAINT chk_source_crawl_attempt_id CHECK (attempt_id ~ '^[a-f0-9]{64}$'),
    CONSTRAINT chk_source_crawl_attempt_lease CHECK (lease_expires_at > claimed_at),
    CONSTRAINT chk_source_crawl_attempt_binding CHECK (
        (operation_id IS NULL AND request_id IS NULL AND run_id IS NULL AND
         agent_id IS NULL AND owner IS NULL AND principal_user_id IS NULL AND
         approval_id IS NULL AND approval_sha256 IS NULL)
        OR
        (operation_id IS NOT NULL AND request_id IS NOT NULL AND run_id IS NOT NULL AND
         agent_id IS NOT NULL AND owner IS NOT NULL AND principal_user_id > 0 AND
         approval_id IS NOT NULL AND approval_sha256 IS NOT NULL)
    ),
    CONSTRAINT chk_source_crawl_attempt_state CHECK (
        (state = 'claimed' AND superseded_by_generation IS NULL AND terminal_at IS NULL)
        OR (state = 'superseded' AND superseded_by_generation IS NOT NULL AND
            superseded_by_generation > generation AND terminal_at IS NOT NULL)
        OR (state IN ('expired','abandoned','completed','failed','cancelled') AND terminal_at IS NOT NULL)
    ),
    CONSTRAINT chk_source_crawl_attempt_reason CHECK (
        reason_code IS NULL OR reason_code ~ '^[a-z][a-z0-9_]{0,63}$'
    )
);
CREATE INDEX IF NOT EXISTS idx_source_crawl_attempts_source
    ON SourceCrawlAttempts (source_id, generation DESC);
CREATE INDEX IF NOT EXISTS idx_source_crawl_attempts_request
    ON SourceCrawlAttempts (claim_request_id, source_id);
CREATE INDEX IF NOT EXISTS idx_source_crawl_attempts_lease
    ON SourceCrawlAttempts (state, lease_expires_at);
CREATE UNIQUE INDEX IF NOT EXISTS uq_source_crawl_attempts_active_operation
    ON SourceCrawlAttempts (operation_id)
    WHERE operation_id IS NOT NULL AND state = 'claimed';

CREATE TABLE IF NOT EXISTS SourceCrawlClaims (
    source_id        BIGINT PRIMARY KEY,
    attempt_id       CHAR(64) NOT NULL UNIQUE,
    claim_request_id CHAR(64) NOT NULL,
    generation       BIGINT NOT NULL CHECK (generation > 0),
    engine_id        TEXT NOT NULL CHECK (length(engine_id) BETWEEN 1 AND 256),
    claimed_at       TIMESTAMPTZ(6) NOT NULL,
    lease_expires_at TIMESTAMPTZ(6) NOT NULL,
    last_updated_at  TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT uq_source_crawl_claim_generation UNIQUE (source_id, generation),
    CONSTRAINT fk_source_crawl_claim_source
        FOREIGN KEY (source_id) REFERENCES Sources(source_id) ON DELETE CASCADE,
    CONSTRAINT fk_source_crawl_claim_exact_attempt
        FOREIGN KEY (source_id, generation, attempt_id)
        REFERENCES SourceCrawlAttempts(source_id, generation, attempt_id)
        DEFERRABLE INITIALLY DEFERRED,
    CONSTRAINT chk_source_crawl_claim_request CHECK (claim_request_id ~ '^[a-f0-9]{64}$'),
    CONSTRAINT chk_source_crawl_claim_lease CHECK (lease_expires_at > claimed_at)
);
CREATE INDEX IF NOT EXISTS idx_source_crawl_claims_attempt
    ON SourceCrawlClaims (attempt_id);
CREATE INDEX IF NOT EXISTS idx_source_crawl_claims_request
    ON SourceCrawlClaims (claim_request_id);

CREATE TABLE IF NOT EXISTS SourceCrawlClaimPolicy (
    policy_id  SMALLINT PRIMARY KEY CHECK (policy_id = 1),
    mode       TEXT NOT NULL CHECK (mode IN ('legacy','fenced')),
    updated_at TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP
);
INSERT INTO SourceCrawlClaimPolicy(policy_id, mode)
VALUES (1, 'legacy') ON CONFLICT (policy_id) DO NOTHING;

-- Operator-only mode switch. Runtime claimers take the shared advisory lock;
-- this function takes the exclusive lock and therefore waits for in-flight
-- legacy or fenced claims. Use this function instead of a direct table UPDATE.
CREATE OR REPLACE FUNCTION set_source_crawl_claim_mode(new_mode TEXT)
RETURNS TEXT AS $$
BEGIN
    IF new_mode NOT IN ('legacy', 'fenced') THEN
        RAISE EXCEPTION 'source crawl claim mode must be legacy or fenced';
    END IF;
    PERFORM pg_advisory_xact_lock(hashtext('crowler:source-crawl-claim-policy'));
    UPDATE SourceCrawlClaimPolicy
       SET mode = new_mode, updated_at = CURRENT_TIMESTAMP
     WHERE policy_id = 1;
    RETURN new_mode;
END;
$$ LANGUAGE plpgsql;
ALTER FUNCTION set_source_crawl_claim_mode(TEXT) OWNER TO CURRENT_USER;
REVOKE ALL ON FUNCTION set_source_crawl_claim_mode(TEXT) FROM PUBLIC;
REVOKE ALL ON FUNCTION set_source_crawl_claim_mode(TEXT) FROM :"CROWLER_DB_USER";


INSERT INTO SchemaCapabilities (capability, applied_at, applied_by, checksum, details)
VALUES ('source-crawl-attempt-v1', CURRENT_TIMESTAMP, 'migration',
        'f545b987f0d77fcaac8219deefb70a9c00a354cf90ceef3aca4d3949c830206e',
        '{"schema_version":"1.17"}'::jsonb)
ON CONFLICT (capability) DO UPDATE
    SET applied_at = EXCLUDED.applied_at,
        applied_by = EXCLUDED.applied_by,
        checksum = EXCLUDED.checksum,
        details = EXCLUDED.details;
-- END SOURCE CRAWL ATTEMPT (schema 1.17)
GRANT SELECT, INSERT, UPDATE ON SourceCrawlAttempts TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON SourceCrawlClaims TO :"CROWLER_DB_USER";
GRANT SELECT ON SourceCrawlClaimPolicy TO :"CROWLER_DB_USER";
REVOKE INSERT, UPDATE, DELETE ON SourceCrawlClaimPolicy FROM :"CROWLER_DB_USER";
REVOKE DELETE ON SourceCrawlAttempts, SourceCrawlClaims FROM :"CROWLER_DB_USER";


-- WP-04C2-B additive MCP mutation persistence capability (schema 1.17).
-- This block is idempotent and does not change the schema version.
--------------------------------------------------------------------------------

CREATE TABLE IF NOT EXISTS MCPMutationProposals (
    proposal_id             CHAR(64) PRIMARY KEY,
    proposal_sha256         CHAR(64) NOT NULL UNIQUE,
    identity_version        INTEGER NOT NULL CHECK (identity_version >= 1),

    run_id                  TEXT NOT NULL,
    trace_id                TEXT NOT NULL DEFAULT '',
    effective_call_id       TEXT NOT NULL,
    agent_id                TEXT NOT NULL,
    owner                   TEXT NOT NULL,

    principal_user_id       BIGINT NOT NULL CHECK (principal_user_id > 0),
    principal_username      TEXT NOT NULL,
    principal_issuer        TEXT NOT NULL,

    server_id               TEXT NOT NULL,
    raw_tool_name           TEXT NOT NULL,
    tool_alias              TEXT NOT NULL,
    transport               TEXT NOT NULL CHECK (transport IN ('stdio', 'streamable_http')),
    transport_identity      TEXT NOT NULL,
    schema_sha256           CHAR(64) NOT NULL,

    canonical_arguments     BYTEA NOT NULL,
    arguments_sha256        CHAR(64) NOT NULL,
    policy_id               TEXT NOT NULL,
    policy_version          TEXT NOT NULL,
    policy_sha256           CHAR(64) NOT NULL,
    policy_snapshot         JSONB NOT NULL,

    source_ids              BIGINT[] NOT NULL DEFAULT '{}',
    external_resource       TEXT,
    destructive             BOOLEAN NOT NULL DEFAULT FALSE,
    approval_required       BOOLEAN NOT NULL DEFAULT TRUE,
    execution_backend       TEXT NOT NULL DEFAULT 'none'
                            CHECK (execution_backend IN ('none', 'single_submission')),

    state                   TEXT NOT NULL CHECK (state IN (
        'proposed', 'approval_required', 'approved', 'denied', 'expired',
        'dispatching', 'succeeded', 'failed', 'uncertain',
        'reconciliation_required')),

    created_at              TIMESTAMPTZ NOT NULL,
    last_updated_at         TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    expires_at              TIMESTAMPTZ NOT NULL,
    approved_at             TIMESTAMPTZ,
    terminal_at             TIMESTAMPTZ,
    terminal_reason         TEXT,

    CONSTRAINT uq_mcp_proposal_logical_call UNIQUE (run_id, effective_call_id),
    CONSTRAINT chk_mcp_proposal_hashes CHECK (
        proposal_id ~ '^[0-9a-f]{64}$' AND
        proposal_sha256 ~ '^[0-9a-f]{64}$' AND
        schema_sha256 ~ '^[0-9a-f]{64}$' AND
        arguments_sha256 ~ '^[0-9a-f]{64}$' AND
        policy_sha256 ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_mcp_proposal_canonical_bytes CHECK (
        octet_length(canonical_arguments) BETWEEN 2 AND 1048576
    ),
    CONSTRAINT chk_mcp_proposal_policy_snapshot CHECK (
        jsonb_typeof(policy_snapshot) = 'object'
    ),
    CONSTRAINT chk_mcp_proposal_scope CHECK (
        (cardinality(source_ids) > 0 AND external_resource IS NULL) OR
        (cardinality(source_ids) = 0 AND external_resource IS NOT NULL)
    ),
    CONSTRAINT chk_mcp_proposal_source_ids CHECK (0 <> ALL (source_ids)),
    CONSTRAINT chk_mcp_proposal_expiry CHECK (expires_at > created_at),
    CONSTRAINT chk_mcp_proposal_approval_time CHECK (
        approved_at IS NULL OR approved_at >= created_at
    ),
    CONSTRAINT chk_mcp_proposal_terminal_time CHECK (
        (state IN ('denied', 'expired', 'succeeded', 'failed') AND terminal_at IS NOT NULL) OR
        (state NOT IN ('denied', 'expired', 'succeeded', 'failed') AND terminal_at IS NULL)
    )
);

CREATE INDEX IF NOT EXISTS idx_mcp_proposals_pending
    ON MCPMutationProposals (state, expires_at);
CREATE INDEX IF NOT EXISTS idx_mcp_proposals_principal
    ON MCPMutationProposals (principal_user_id, state, created_at);
CREATE INDEX IF NOT EXISTS idx_mcp_proposals_run
    ON MCPMutationProposals (run_id, state);
CREATE INDEX IF NOT EXISTS idx_mcp_proposals_expiry
    ON MCPMutationProposals (expires_at)
    WHERE state IN ('proposed', 'approval_required', 'approved', 'dispatching',
                    'uncertain', 'reconciliation_required');

CREATE TABLE IF NOT EXISTS MCPMutationApprovals (
    approval_id             CHAR(64) PRIMARY KEY,
    proposal_id             CHAR(64) NOT NULL
                            REFERENCES MCPMutationProposals (proposal_id)
                            ON DELETE RESTRICT,
    proposal_sha256         CHAR(64) NOT NULL
                            REFERENCES MCPMutationProposals (proposal_sha256)
                            ON DELETE RESTRICT,

    run_id                  TEXT NOT NULL,
    agent_id                TEXT NOT NULL,
    server_id               TEXT NOT NULL,
    tool_alias              TEXT NOT NULL,
    arguments_sha256        CHAR(64) NOT NULL,
    policy_sha256           CHAR(64) NOT NULL,

    approved_by_user_id     BIGINT NOT NULL CHECK (approved_by_user_id > 0),
    approved_by             TEXT NOT NULL,
    approved_by_issuer      TEXT NOT NULL,

    approved_at             TIMESTAMPTZ NOT NULL,
    expires_at              TIMESTAMPTZ NOT NULL,
    state                   TEXT NOT NULL DEFAULT 'active'
                            CHECK (state IN ('active', 'revoked', 'expired', 'exhausted')),

    revoked_at              TIMESTAMPTZ,
    revoked_by_user_id      BIGINT,
    revoked_by              TEXT,
    revocation_reason       TEXT,

    max_executions          INTEGER NOT NULL CHECK (max_executions > 0),
    executions_started      INTEGER NOT NULL DEFAULT 0 CHECK (executions_started >= 0),
    last_updated_at         TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT chk_mcp_approval_hashes CHECK (
        approval_id ~ '^[0-9a-f]{64}$' AND
        proposal_sha256 ~ '^[0-9a-f]{64}$' AND
        arguments_sha256 ~ '^[0-9a-f]{64}$' AND
        policy_sha256 ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_mcp_approval_expiry CHECK (expires_at > approved_at),
    CONSTRAINT chk_mcp_approval_executions CHECK (executions_started <= max_executions),
    CONSTRAINT chk_mcp_approval_revocation CHECK (
        (state = 'revoked' AND revoked_at IS NOT NULL AND revoked_by_user_id IS NOT NULL) OR
        (state <> 'revoked' AND revoked_at IS NULL)
    ),
    CONSTRAINT chk_mcp_approval_exhausted CHECK (
        state <> 'exhausted' OR executions_started = max_executions
    )
);

CREATE INDEX IF NOT EXISTS idx_mcp_approvals_pending
    ON MCPMutationApprovals (state, expires_at);
CREATE INDEX IF NOT EXISTS idx_mcp_approvals_proposal
    ON MCPMutationApprovals (proposal_sha256, approved_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS uq_mcp_approvals_one_active
    ON MCPMutationApprovals (proposal_sha256)
    WHERE state = 'active';

CREATE TABLE IF NOT EXISTS MCPMutationDispatchAttempts (
    attempt_id              CHAR(64) PRIMARY KEY,
    proposal_id             CHAR(64) NOT NULL
                            REFERENCES MCPMutationProposals (proposal_id)
                            ON DELETE RESTRICT,
    proposal_sha256         CHAR(64) NOT NULL
                            REFERENCES MCPMutationProposals (proposal_sha256)
                            ON DELETE RESTRICT,
    approval_id             CHAR(64) NOT NULL
                            REFERENCES MCPMutationApprovals (approval_id)
                            ON DELETE RESTRICT,

    submission_identity     CHAR(64) NOT NULL,
    claimed_by              TEXT NOT NULL,
    claimed_at              TIMESTAMPTZ NOT NULL,
    lease_expires_at        TIMESTAMPTZ NOT NULL,
    backend_identity        TEXT NOT NULL,
    external_operation_id   TEXT,
    reconciliation_key      TEXT,

    state                   TEXT NOT NULL CHECK (state IN (
        'dispatching', 'succeeded', 'failed', 'uncertain',
        'reconciliation_required')),
    response_digest         CHAR(64),
    reason_code             TEXT,
    terminal_at             TIMESTAMPTZ,
    last_updated_at         TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT uq_mcp_attempt_submission UNIQUE (proposal_sha256, submission_identity),
    CONSTRAINT chk_mcp_attempt_hashes CHECK (
        attempt_id ~ '^[0-9a-f]{64}$' AND
        proposal_sha256 ~ '^[0-9a-f]{64}$' AND
        submission_identity ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_mcp_attempt_lease CHECK (lease_expires_at > claimed_at),
    CONSTRAINT chk_mcp_attempt_terminal_time CHECK (
        (state IN ('succeeded', 'failed') AND terminal_at IS NOT NULL) OR
        (state NOT IN ('succeeded', 'failed') AND terminal_at IS NULL)
    )
);

CREATE INDEX IF NOT EXISTS idx_mcp_attempts_reconciliation
    ON MCPMutationDispatchAttempts (state, lease_expires_at);
CREATE INDEX IF NOT EXISTS idx_mcp_attempts_proposal
    ON MCPMutationDispatchAttempts (proposal_sha256, claimed_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS uq_mcp_attempts_one_unresolved
    ON MCPMutationDispatchAttempts (proposal_sha256)
    WHERE state IN ('dispatching', 'uncertain', 'reconciliation_required');

CREATE TABLE IF NOT EXISTS MCPMutationAudit (
    event_id                BIGSERIAL PRIMARY KEY,
    occurred_at             TIMESTAMPTZ NOT NULL,
    event_type              TEXT NOT NULL,
    actor_type              TEXT NOT NULL CHECK (actor_type IN ('agent', 'operator', 'system')),
    actor_id                TEXT NOT NULL,
    actor_issuer            TEXT,
    proposal_id             CHAR(64),
    proposal_sha256         CHAR(64),
    approval_id             CHAR(64),
    attempt_id              CHAR(64),
    run_id                  TEXT,
    trace_id                TEXT,
    agent_id                TEXT,
    principal_user_id       BIGINT,
    server_id               TEXT,
    tool_alias              TEXT,
    reason_code             TEXT,
    redacted_detail         JSONB NOT NULL DEFAULT '{}',
    CONSTRAINT chk_mcp_audit_detail CHECK (jsonb_typeof(redacted_detail) = 'object')
);

CREATE INDEX IF NOT EXISTS idx_mcp_audit_proposal
    ON MCPMutationAudit (proposal_id, occurred_at);
CREATE INDEX IF NOT EXISTS idx_mcp_audit_type
    ON MCPMutationAudit (event_type, occurred_at);
CREATE INDEX IF NOT EXISTS idx_mcp_audit_actor
    ON MCPMutationAudit (actor_id, occurred_at);
CREATE INDEX IF NOT EXISTS idx_mcp_audit_run
    ON MCPMutationAudit (run_id, occurred_at);

CREATE TABLE IF NOT EXISTS MCPMutationRunQuota (
    run_id                  TEXT PRIMARY KEY,
    active_count            INTEGER NOT NULL DEFAULT 0 CHECK (active_count >= 0),
    last_updated_at         TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE TABLE IF NOT EXISTS MCPMutationPrincipalQuota (
    principal_user_id       BIGINT PRIMARY KEY CHECK (principal_user_id > 0),
    pending_count           INTEGER NOT NULL DEFAULT 0 CHECK (pending_count >= 0),
    last_updated_at         TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

-- BEGIN AGENT GOAL PERSISTENCE (schema 1.17)
-- Asynchronous goal checkpoint persistence. This is internal agent state; it
-- never stores prompts, model messages, raw tool arguments/results, evidence
-- payloads or credentials. The schema contract is goal-async-v2.

CREATE TABLE IF NOT EXISTS AgentGoalRuns (
    goal_run_id                 TEXT PRIMARY KEY,
    checkpoint_version          SMALLINT NOT NULL,
    contract_version            TEXT NOT NULL,
    revision                    BIGINT NOT NULL,
    trace_id                    TEXT NOT NULL,
    correlation_id              TEXT,
    agent_id                    TEXT NOT NULL,
    owner                       TEXT NOT NULL,
    principal_kind              TEXT NOT NULL,
    principal_user_id           BIGINT NOT NULL DEFAULT 0,
    principal_username          TEXT NOT NULL DEFAULT '',
    principal_issuer            TEXT NOT NULL DEFAULT '',
    goal_id                     TEXT NOT NULL,
    goal_spec_hash              CHAR(64) NOT NULL,
    policy_sha256               CHAR(64) NOT NULL,
    state                       TEXT NOT NULL,
    slices                      INTEGER NOT NULL DEFAULT 0,
    created_at                  TIMESTAMPTZ(6) NOT NULL,
    updated_at                  TIMESTAMPTZ(6) NOT NULL,
    deadline                    TIMESTAMPTZ(6) NOT NULL,
    reason_code                 TEXT NOT NULL,
    ledger_id                   TEXT NOT NULL,
    run_nonce_hash              CHAR(64) NOT NULL,
    last_transition_id          TEXT,
    last_transition_hash        CHAR(64),
    verification_verifier       TEXT,
    verification_sha256         CHAR(64),
    verified_at                 TIMESTAMPTZ(6),
    cancel_requested_at         TIMESTAMPTZ(6),
    cancel_requested_by_user_id BIGINT,
    max_slices                  INTEGER NOT NULL,
    max_model_rounds            INTEGER NOT NULL,
    max_tool_attempts           INTEGER NOT NULL,
    max_result_bytes            BIGINT NOT NULL,
    max_evidence_records        INTEGER NOT NULL,
    max_evidence_bytes          BIGINT NOT NULL,
    max_retries                 INTEGER NOT NULL,
    max_scheduled_work_requests INTEGER NOT NULL,
    max_consecutive_denials     INTEGER NOT NULL,
    max_slice_elapsed_ns        BIGINT NOT NULL,
    used_model_rounds           INTEGER NOT NULL DEFAULT 0,
    used_tool_attempts          INTEGER NOT NULL DEFAULT 0,
    used_result_bytes           BIGINT NOT NULL DEFAULT 0,
    used_evidence_records       INTEGER NOT NULL DEFAULT 0,
    used_evidence_bytes         BIGINT NOT NULL DEFAULT 0,
    used_retries                INTEGER NOT NULL DEFAULT 0,
    used_scheduled_work_requests INTEGER NOT NULL DEFAULT 0,
    used_consecutive_denials    INTEGER NOT NULL DEFAULT 0,
    CONSTRAINT chk_agent_goal_versions CHECK (
        checkpoint_version = 2 AND contract_version = 'goal-async-v2'
    ),
    CONSTRAINT chk_agent_goal_revision CHECK (revision > 0),
    CONSTRAINT chk_agent_goal_state CHECK (state IN (
        'created', 'running', 'awaiting_approval', 'awaiting_external_work',
        'criteria_met', 'incomplete', 'budget_exhausted', 'cancelled',
        'denied', 'failed'
    )),
    CONSTRAINT chk_agent_goal_principal CHECK (
        (principal_kind = 'user' AND principal_user_id > 0
            AND length(btrim(principal_username)) BETWEEN 1 AND 256
            AND length(btrim(principal_issuer)) BETWEEN 1 AND 512)
        OR
        (principal_kind = 'system' AND principal_user_id = 0
            AND principal_username = '' AND principal_issuer = '')
    ),
    CONSTRAINT chk_agent_goal_identity CHECK (
        length(btrim(goal_run_id)) BETWEEN 1 AND 128
        AND length(btrim(trace_id)) BETWEEN 1 AND 128
        AND length(btrim(agent_id)) BETWEEN 1 AND 128
        AND length(btrim(owner)) BETWEEN 1 AND 256
        AND length(btrim(goal_id)) BETWEEN 1 AND 128
        AND length(btrim(ledger_id)) BETWEEN 1 AND 128
        AND (correlation_id IS NULL
             OR length(btrim(correlation_id)) BETWEEN 1 AND 128)
    ),
    CONSTRAINT chk_agent_goal_hashes CHECK (
        goal_spec_hash ~ '^[0-9a-f]{64}$'
        AND policy_sha256 ~ '^[0-9a-f]{64}$'
        AND run_nonce_hash ~ '^[0-9a-f]{64}$'
        AND (last_transition_hash IS NULL OR last_transition_hash ~ '^[0-9a-f]{64}$')
        AND (verification_sha256 IS NULL OR verification_sha256 ~ '^[0-9a-f]{64}$')
    ),
    CONSTRAINT chk_agent_goal_timestamps CHECK (
        updated_at >= created_at
        AND deadline > created_at
        AND deadline <= created_at + INTERVAL '24 hours'
    ),
    CONSTRAINT chk_agent_goal_active_deadline CHECK (
        state NOT IN ('created', 'running', 'awaiting_approval',
                      'awaiting_external_work', 'criteria_met', 'incomplete')
        OR updated_at < deadline
    ),
    CONSTRAINT chk_agent_goal_ceilings CHECK (
        max_slices BETWEEN 1 AND 64
        AND max_model_rounds BETWEEN 1 AND 8
        AND max_tool_attempts BETWEEN 1 AND 16
        AND max_result_bytes BETWEEN 1024 AND 65536
        AND max_evidence_records BETWEEN 1 AND 32
        AND max_evidence_bytes BETWEEN 1024 AND 65536
        AND max_retries BETWEEN 0 AND 16
        AND max_scheduled_work_requests BETWEEN 0 AND 32
        AND max_consecutive_denials BETWEEN 1 AND 5
        AND max_slice_elapsed_ns BETWEEN 1000000000 AND 120000000000
    ),
    CONSTRAINT chk_agent_goal_used CHECK (
        slices BETWEEN 0 AND max_slices
        AND used_model_rounds BETWEEN 0 AND max_model_rounds
        AND used_tool_attempts BETWEEN 0 AND max_tool_attempts
        AND used_result_bytes BETWEEN 0 AND max_result_bytes
        AND used_evidence_records BETWEEN 0 AND max_evidence_records
        AND used_evidence_bytes BETWEEN 0 AND max_evidence_bytes
        AND used_retries BETWEEN 0 AND max_retries
        AND used_scheduled_work_requests BETWEEN 0 AND max_scheduled_work_requests
        AND used_consecutive_denials BETWEEN 0 AND max_consecutive_denials
    ),
    CONSTRAINT chk_agent_goal_verification CHECK (
        (state = 'criteria_met'
            AND verification_verifier = 'deterministic_verifier'
            AND verification_sha256 IS NOT NULL AND verified_at IS NOT NULL)
        OR
        (state <> 'criteria_met'
            AND verification_verifier IS NULL
            AND verification_sha256 IS NULL AND verified_at IS NULL)
    ),
    CONSTRAINT chk_agent_goal_last_transition CHECK (
        (revision = 1 AND last_transition_id IS NULL AND last_transition_hash IS NULL)
        OR
        (revision > 1 AND length(btrim(last_transition_id)) BETWEEN 1 AND 128
            AND last_transition_hash IS NOT NULL)
    ),
    CONSTRAINT chk_agent_goal_cancel CHECK (
        (cancel_requested_at IS NULL AND cancel_requested_by_user_id IS NULL)
        OR
        (cancel_requested_at IS NOT NULL AND cancel_requested_by_user_id > 0)
    ),
    CONSTRAINT chk_agent_goal_reason CHECK (
        length(btrim(reason_code)) BETWEEN 1 AND 64
        AND (state <> 'criteria_met'
             OR reason_code IN ('criteria_all_met', 'criteria_any_met'))
    )
);

CREATE TABLE IF NOT EXISTS AgentGoalRunTools (
    goal_run_id TEXT NOT NULL,
    tool_name   TEXT NOT NULL,
    PRIMARY KEY (goal_run_id, tool_name),
    CONSTRAINT fk_agent_goal_tool_run FOREIGN KEY (goal_run_id)
        REFERENCES AgentGoalRuns (goal_run_id) ON DELETE CASCADE,
    CONSTRAINT chk_agent_goal_tool_name CHECK (length(btrim(tool_name)) BETWEEN 1 AND 64)
);

CREATE TABLE IF NOT EXISTS AgentGoalRunSources (
    goal_run_id TEXT NOT NULL,
    source_id   BIGINT NOT NULL CONSTRAINT chk_agent_goal_source_id CHECK (source_id > 0),
    PRIMARY KEY (goal_run_id, source_id),
    CONSTRAINT fk_agent_goal_source_run FOREIGN KEY (goal_run_id)
        REFERENCES AgentGoalRuns (goal_run_id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS AgentGoalRunWork (
    goal_run_id          TEXT NOT NULL,
    request_id           CHAR(64) NOT NULL,
    kind                 TEXT NOT NULL,
    state                TEXT NOT NULL,
    proposal_sha256      CHAR(64) NOT NULL,
    approval_id          CHAR(64),
    approval_sha256      CHAR(64),
    operation_id         CHAR(64),
    source_id            BIGINT NOT NULL,
    proposal_expires_at  TIMESTAMPTZ(6) NOT NULL,
    approval_expires_at  TIMESTAMPTZ(6),
    submit_by            TIMESTAMPTZ(6),
    accepted_at          TIMESTAMPTZ(6),
    observed_at          TIMESTAMPTZ(6),
    created_at           TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at           TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (goal_run_id, request_id),
    CONSTRAINT fk_agent_goal_work_run FOREIGN KEY (goal_run_id)
        REFERENCES AgentGoalRuns (goal_run_id) ON DELETE CASCADE,
    CONSTRAINT fk_agent_goal_work_source FOREIGN KEY (goal_run_id, source_id)
        REFERENCES AgentGoalRunSources (goal_run_id, source_id) ON DELETE CASCADE,
    CONSTRAINT chk_agent_goal_work_ids CHECK (
        request_id ~ '^[0-9a-f]{64}$'
        AND proposal_sha256 ~ '^[0-9a-f]{64}$'
        AND (approval_id IS NULL OR approval_id ~ '^[0-9a-f]{64}$')
        AND (approval_sha256 IS NULL OR approval_sha256 ~ '^[0-9a-f]{64}$')
        AND (operation_id IS NULL OR operation_id ~ '^[0-9a-f]{64}$')
        AND source_id > 0
    ),
    CONSTRAINT chk_agent_goal_work_state CHECK (
        (kind = 'crawl_proposal' AND state = 'awaiting_approval'
            AND approval_id IS NULL AND approval_sha256 IS NULL
            AND operation_id IS NULL AND approval_expires_at IS NULL
            AND submit_by IS NULL AND accepted_at IS NULL AND observed_at IS NULL)
        OR
        (kind = 'crawl_operation' AND state IN ('scheduled', 'processing', 'completed')
            AND approval_id IS NOT NULL AND approval_sha256 IS NOT NULL
            AND operation_id IS NOT NULL AND approval_expires_at IS NOT NULL
            AND submit_by IS NOT NULL AND accepted_at IS NOT NULL
            AND ((state = 'completed' AND observed_at IS NOT NULL)
                 OR (state <> 'completed' AND observed_at IS NULL)))
    ),
    CONSTRAINT chk_agent_goal_work_times CHECK (
        updated_at >= created_at
        AND (kind = 'crawl_proposal'
            OR (accepted_at <= updated_at
                AND accepted_at < submit_by
                AND submit_by <= proposal_expires_at
                AND submit_by <= approval_expires_at
                AND accepted_at < proposal_expires_at
                AND accepted_at < approval_expires_at
                AND (observed_at IS NULL
                    OR (observed_at >= accepted_at AND observed_at <= updated_at))))
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_goal_work_operation
    ON AgentGoalRunWork (goal_run_id, operation_id);
CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_goal_work_approval
    ON AgentGoalRunWork (goal_run_id, approval_id);
CREATE INDEX IF NOT EXISTS idx_agent_goal_work_state
    ON AgentGoalRunWork (goal_run_id, kind, state);

CREATE TABLE IF NOT EXISTS AgentGoalRunEvidence (
    goal_run_id      TEXT NOT NULL,
    evidence_id      TEXT NOT NULL,
    kind             TEXT NOT NULL,
    trust_class      TEXT NOT NULL,
    producer         TEXT NOT NULL,
    source_ids       JSONB NOT NULL DEFAULT '[]'::jsonb,
    observed_at      TIMESTAMPTZ(6) NOT NULL,
    expires_at       TIMESTAMPTZ(6) NOT NULL,
    payload_sha256   CHAR(64) NOT NULL,
    record_sha256    CHAR(64) NOT NULL,
    size_bytes       INTEGER NOT NULL,
    created_at       TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (goal_run_id, evidence_id),
    CONSTRAINT fk_agent_goal_evidence_run FOREIGN KEY (goal_run_id)
        REFERENCES AgentGoalRuns (goal_run_id) ON DELETE CASCADE,
    CONSTRAINT chk_agent_goal_evidence_ids CHECK (
        evidence_id ~ '^ev_[0-9a-f]{32}$'
        AND payload_sha256 ~ '^[0-9a-f]{64}$'
        AND record_sha256 ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_agent_goal_evidence_kind CHECK (
        kind IN ('source_status', 'source_metadata', 'indexed_page',
                 'scraped_field', 'artifact', 'tool_observation')
        AND trust_class IN ('system_verified', 'tool_observation')
        AND length(btrim(producer)) BETWEEN 1 AND 256
    ),
    CONSTRAINT chk_agent_goal_evidence_sources CHECK (
        jsonb_typeof(source_ids) = 'array'
        AND jsonb_array_length(source_ids) <= 32
    ),
    CONSTRAINT chk_agent_goal_evidence_times CHECK (expires_at > observed_at),
    CONSTRAINT chk_agent_goal_evidence_size CHECK (size_bytes BETWEEN 1 AND 16384)
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_goal_evidence_record
    ON AgentGoalRunEvidence (goal_run_id, record_sha256);
CREATE INDEX IF NOT EXISTS idx_agent_goal_evidence_observed
    ON AgentGoalRunEvidence (goal_run_id, observed_at);

CREATE TABLE IF NOT EXISTS AgentGoalRunVerificationEvidence (
    goal_run_id TEXT NOT NULL,
    evidence_id TEXT NOT NULL,
    created_at  TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (goal_run_id, evidence_id),
    CONSTRAINT fk_agent_goal_verification_evidence FOREIGN KEY (goal_run_id, evidence_id)
        REFERENCES AgentGoalRunEvidence (goal_run_id, evidence_id) ON DELETE CASCADE,
    CONSTRAINT chk_agent_goal_verification_evidence_time CHECK (created_at IS NOT NULL)
);

CREATE TABLE IF NOT EXISTS AgentGoalRunAuditRefs (
    goal_run_id TEXT NOT NULL,
    audit_ref   TEXT NOT NULL,
    created_at  TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (goal_run_id, audit_ref),
    CONSTRAINT fk_agent_goal_audit_run FOREIGN KEY (goal_run_id)
        REFERENCES AgentGoalRuns (goal_run_id) ON DELETE CASCADE,
    CONSTRAINT chk_agent_goal_audit_ref CHECK (length(btrim(audit_ref)) BETWEEN 1 AND 128)
);

CREATE TABLE IF NOT EXISTS AgentGoalRunTransitions (
    goal_run_id     TEXT NOT NULL,
    revision        BIGINT NOT NULL,
    operation_id    TEXT NOT NULL,
    transition_hash CHAR(64) NOT NULL,
    from_state      TEXT NOT NULL,
    to_state        TEXT NOT NULL,
    reason_code     TEXT NOT NULL,
    created_at      TIMESTAMPTZ(6) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (goal_run_id, revision),
    CONSTRAINT fk_agent_goal_transition_run FOREIGN KEY (goal_run_id)
        REFERENCES AgentGoalRuns (goal_run_id) ON DELETE CASCADE,
    CONSTRAINT chk_agent_goal_transition_ids CHECK (
        revision > 0
        AND length(btrim(operation_id)) BETWEEN 1 AND 128
        AND transition_hash ~ '^[0-9a-f]{64}$'
    ),
    CONSTRAINT chk_agent_goal_transition_states CHECK (
        from_state IN ('created', 'running', 'awaiting_approval',
                       'awaiting_external_work', 'criteria_met', 'incomplete',
                       'budget_exhausted', 'cancelled', 'denied', 'failed')
        AND to_state IN ('running', 'awaiting_approval',
                         'awaiting_external_work', 'criteria_met', 'incomplete',
                         'budget_exhausted', 'cancelled', 'denied', 'failed')
        AND from_state <> to_state
    ),
    CONSTRAINT chk_agent_goal_transition_reason CHECK (
        length(btrim(reason_code)) BETWEEN 1 AND 64
    )
);

CREATE UNIQUE INDEX IF NOT EXISTS uq_agent_goal_transition_operation
    ON AgentGoalRunTransitions (goal_run_id, operation_id);
CREATE INDEX IF NOT EXISTS idx_agent_goal_transitions_created
    ON AgentGoalRunTransitions (goal_run_id, created_at);

CREATE INDEX IF NOT EXISTS idx_agent_goal_runs_state_deadline
    ON AgentGoalRuns (state, deadline);
CREATE INDEX IF NOT EXISTS idx_agent_goal_runs_principal
    ON AgentGoalRuns (principal_user_id, state);
CREATE INDEX IF NOT EXISTS idx_agent_goal_runs_agent
    ON AgentGoalRuns (agent_id, state);
CREATE INDEX IF NOT EXISTS idx_agent_goal_runs_owner
    ON AgentGoalRuns (owner, state);
-- END AGENT GOAL PERSISTENCE (schema 1.17)

CREATE TABLE IF NOT EXISTS SchemaCapabilities (
    capability              TEXT PRIMARY KEY,
    applied_at              TIMESTAMPTZ NOT NULL,
    applied_by              TEXT NOT NULL,
    checksum                CHAR(64) NOT NULL,
    details                 JSONB NOT NULL DEFAULT '{}',
    CONSTRAINT chk_schema_capabilities_checksum
        CHECK (checksum ~ '^[0-9a-f]{64}$')
);

ALTER TABLE MCPMutationProposals OWNER TO :"CROWLER_DB_USER";
ALTER TABLE MCPMutationApprovals OWNER TO :"CROWLER_DB_USER";
ALTER TABLE MCPMutationDispatchAttempts OWNER TO :"CROWLER_DB_USER";
ALTER TABLE MCPMutationAudit OWNER TO :"CROWLER_DB_USER";
ALTER TABLE MCPMutationRunQuota OWNER TO :"CROWLER_DB_USER";
ALTER TABLE MCPMutationPrincipalQuota OWNER TO :"CROWLER_DB_USER";
ALTER TABLE SchemaCapabilities OWNER TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON MCPMutationProposals TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON MCPMutationApprovals TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON MCPMutationDispatchAttempts TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON MCPMutationAudit TO :"CROWLER_DB_USER";
GRANT USAGE, SELECT ON SEQUENCE MCPMutationAudit_event_id_seq TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON MCPMutationRunQuota TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON MCPMutationPrincipalQuota TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON SchemaCapabilities TO :"CROWLER_DB_USER";

ALTER TABLE AgentGoalRuns OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunTools OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunSources OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunWork OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunEvidence OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunVerificationEvidence OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunAuditRefs OWNER TO :"CROWLER_DB_USER";
ALTER TABLE AgentGoalRunTransitions OWNER TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE ON AgentGoalRuns TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON AgentGoalRunTools TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON AgentGoalRunSources TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT, UPDATE, DELETE ON AgentGoalRunWork TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON AgentGoalRunEvidence TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON AgentGoalRunVerificationEvidence TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON AgentGoalRunAuditRefs TO :"CROWLER_DB_USER";
GRANT SELECT, INSERT ON AgentGoalRunTransitions TO :"CROWLER_DB_USER";

INSERT INTO SchemaCapabilities (capability, applied_at, applied_by, checksum, details)
VALUES ('mcp-mutation-authorization-v1', CURRENT_TIMESTAMP, 'migration',
        '00cb16b3efc2a3a619335c4e3bc2b1c470bb34b2378d249a81e746cddc704eed',
        '{"schema_version":"1.17"}'::jsonb)
ON CONFLICT (capability) DO UPDATE
    SET applied_at = EXCLUDED.applied_at,
        applied_by = EXCLUDED.applied_by,
        checksum = EXCLUDED.checksum,
        details = EXCLUDED.details;

SELECT pg_advisory_unlock(hashtext('thecrowler:postgresql-setup')::bigint);
