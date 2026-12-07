# TheCROWler DB architecture

The CROWler uses PostgreSQL as its primary production database. The 2.3.0
runtime supports PostgreSQL and SQLite. MySQL/MariaDB setup and migration SQL is
retained for reference and schema-contract work, but it is not an operational
2.3.0 backend: `pkg/database.NewHandler()` rejects `database.type: mysql` and the
MySQL handler is commented out. See [Database migrations](../database-migrations.md)
for the operator matrix and migration procedure.


## InformationSeed schema migration coverage

Information Seed schema changes are represented in both fresh-install setup SQL
and upgrade migration SQL for every backend with shipped SQL:

- PostgreSQL: `pkg/database/postgresql-setup.pgsql` and
  `pkg/database/db_migrations/postgresql-migration-v1.17.pgsql`.
- MySQL/MariaDB: `pkg/database/mysql-setup.mysql` and
  `pkg/database/db_migrations/mysql-migration-v1.17.mysql`.
- SQLite: `pkg/database/sqlite-setup.sqlite3`,
  `pkg/database/db_migrations/sqlite-migration-v1.17.sqlite3`, and the guarded
  runtime migrations in `pkg/database/sqlite_db.go` for SQLite versions that
  cannot run `ALTER TABLE ... ADD COLUMN IF NOT EXISTS`.

The v1.17 Information Seed inventory includes lifecycle fields on
`InformationSeed` (`status`, `priority`, `engine`, `last_processed_at`,
`last_error`, `last_error_at`, `disabled`, `attempts`, `claim_token`,
`fencing_token`, `lease_expires_at`, `heartbeat_at`, and `next_retry_at`),
durable candidate decision audit rows in `InformationSeedCandidate`, and
per-source/seed discovery provenance columns on `SourceInformationSeedIndex`.

Read-path indexes are maintained for common seed claiming/listing filters,
candidate audit lookups, and source/seed-link inspection. In particular,
`idx_informationseed_claim_queue` supports enabled/status/priority claim scans,
`idx_informationseed_engine_status` supports claimed-row follow-up lookups,
`idx_informationseedcandidate_seed_decision` and candidate host/provider/URL
indexes support candidate audit inspection, and
`idx_sourceinformationseedindex_seed_source` plus
`idx_sourceinformationseedindex_provider_rank` support accepted-source link
inspection by seed and provider rank.


## InformationSeed claiming semantics

For the full status lifecycle, finalization rules, and rerun idempotency contract, see [Information seed lifecycle](information_seed_lifecycle.md).

`ClaimInformationSeedsContext` is implemented in the database package with
explicit DBMS-specific branches selected by `Handler.DBMS()`. All branches skip
rows where `disabled = true`, claim seeds in `new` or `pending` ahead of retries,
reclaim `processing` seeds only after their lease expires (legacy rows fall back
to `processingTimeout`/`last_processed_at`), and retry `error` seeds only when
`next_retry_at` (or the legacy `last_error_at` delay) has elapsed. Every claim
writes a fresh claim token, increments the fencing generation, and sets a bounded
lease. A seed at `max_attempts` is not automatically reclaimed and terminal
failures are marked `exhausted`.

DBMS-specific behavior and limitations:

- **PostgreSQL** uses a single transactional `UPDATE ... FROM (SELECT ... FOR
  UPDATE SKIP LOCKED LIMIT ...) RETURNING ...` claim. Concurrent claimers skip
  locked eligible rows and receive only the rows they atomically changed.
- **MySQL** uses the project-supported MySQL 8 style `SELECT ... FOR UPDATE SKIP
  LOCKED` inside a transaction, followed by a guarded `UPDATE` of the locked
  primary keys and a select by the new claim token. This requires InnoDB row
  locks and MySQL versions that support `SKIP LOCKED`; older MySQL versions may
  block on locked rows or require a different guarded-update fallback. This
  branch is not reachable in the 2.3.0 runtime, which does not enable the MySQL
  backend.
- **SQLite** uses a transaction-safe bounded `UPDATE InformationSeed ... WHERE
  information_seed_id IN (SELECT ... LIMIT ...)` pattern, then selects rows by
  the unique claim token. SQLite does not provide row-level `SKIP LOCKED`, so
  concurrent writers are serialized by SQLite's database/page-level write
  locking rather than skipping locked rows.

Heartbeats, terminal status updates, and shutdown release use the
`(claim_token, fencing_token)` pair. A newer claim increments the fencing
generation, so a stale worker cannot overwrite the current owner. See
[Information Seed claim indexes](information_seed_claim_indexes.md) for the
index/plan verification recipe and [Information seed lifecycle](information_seed_lifecycle.md)
for the operator-facing state machine.


## Durable crawl approvals

`CrawlApprovals` stores operator approvals for the crawl-request authorization
path. It is an immutable approval record with a separate revocation state:

- `approval_id` (64-hex primary key), proposal fingerprint, request ID, run ID,
  agent ID, owner, principal user ID, source ID and operation type;
- issuer and approver user IDs, usernames and authentication issuers;
- approval fingerprint, proposal expiry, issuance time and expiry;
- `revoked_at`, revoking user ID/name and revocation reason;
- lifecycle timestamps.

The logical key is `(request_id, run_id, principal_user_id, source_id,
operation_type)`. It prevents a second approval from authorizing a modified
proposal or a new substitution for the same logical request. Indexes cover
source/expiry, principal/expiry and request lookup. The table intentionally does
not use foreign keys to `Sources` or `Users`: historical approvals must survive
source/user lifecycle changes, while issuance validates those references while
they are live.

Fresh-install PostgreSQL, SQLite and MySQL setup files include the v1.17
ownership-provenance table. PostgreSQL and SQLite also include `CrawlApprovals`;
the MySQL setup does not create that table. Because the 2.3.0 runtime does not
enable MySQL/MariaDB, durable approvals are not reachable on that backend at
all. The v1.17 migration files create
`SourceOwnership` on every backend and `CrawlApprovals` on PostgreSQL/SQLite,
then advance both `DBSchemaVersion` and `DatabaseWriterCompatibility`.

`RequiredSchemaVersion` is `1.18` and `WriterGeneration` is
`verified-ownership-v1.18`. The 1.18 migration is a release marker: it adds no
table, column or index and verifies the complete 1.17 contract before advancing
both markers. The upgrade procedure is: stop every old writer, apply migrations
through v1.18, verify the current version and writer generation, then start only
v1.18-compatible services. The v1.17 migration is additive: it
creates verified ownership/approval tables, adds Information Seed
claim/lease/retry columns and indexes, and installs the fenced claim function.
It does not bulk-verify historical `usr_id` values.

The operator procedure and the engine-specific caveats (PostgreSQL
`:CROWLER_DB_USER`, MySQL `DELIMITER`, SQLite runtime repair) are documented in
[Database migrations](../database-migrations.md).

Rollback is additive-only in practice: restore the previous writer and schema
version after draining workers, or leave the new nullable columns and indexes in
place for a later retry. Do not drop the claim columns while any worker may
still be running.

Do not apply schema migrations to an existing persistent deployment database
without maintainer authorization.

## Fenced source-crawl attempts

Schema 1.17 also carries the optional `SourceCrawlClaims`,
`SourceCrawlAttempts` and `SourceCrawlClaimPolicy` objects used by the internal
fenced claim API. A current claim stores one source's latest attempt ID,
claim-request ID, monotonic generation, engine and lease; the append-only
attempt table stores the immutable operation/approval binding when one
unambiguous scheduled operation exists. `SourceCrawlClaimPolicy.mode` defaults
to `legacy`; while it is `fenced`, the PostgreSQL `update_sources(...)` function
returns no rows so old workers cannot create an unfenced claim.

The optional objects are absent from MySQL. They are not required by ordinary
startup and are not applied automatically. Operators apply the same-version
development addon manually or use a fresh v1.18 install or the v1.16 -> v1.17 migration
migration. The capability marker is `source-crawl-attempt-v1`; no crawler or
agent caller uses the claim API in this phase.

A current claim references exactly one history row through the composite
`(source_id, generation, attempt_id)` foreign key. `SourceCrawlClaimPolicy` is
administrator-owned; the runtime role may read it but not update it. Operators
switch modes with `set_source_crawl_claim_mode('legacy'|'fenced')`, which takes
the exclusive advisory lock while claim paths take the shared lock.

## Verified source ownership

`Sources.usr_id` is the stored owner identifier, but only a matching
`SourceOwnership` row with a non-null verification timestamp makes that value
authoritative:

- `source_id` primary key;
- `user_id` must equal `Sources.usr_id` for the owner to be verified;
- `verified_at`, `verified_by_user_id`, `verified_by`,
  `verification_method` and `verification_reason` describe the explicit
  verification event;
- no row means legacy/unverified ownership, including a nonzero `usr_id`.

Authenticated source creation writes provenance with method
`authenticated_creation` in the same transaction as the source insert. Legacy
unauthenticated creation never claims verification. The administrative
ownership-verification endpoint locks the source row, updates `usr_id` and
upserts provenance, recording the verifier and reason. Ordinary authenticated
owner mutations and agent scheduling require verified provenance;
administrators may manage unverified sources but cannot silently mark them
verified through add/update.

## Source and information seed provenance

`Sources.config` stores the crawler configuration for a source itself: rulesets,
execution-plan settings, crawling restrictions, and other behavior that should
travel with the source no matter how many seeds discover it. It should not be
used for seed-specific discovery evidence because a single source can be
associated with many information seeds. Information Seed discovery supplies this
column from the seed default at `InformationSeed.config.source_config` or, for a
single candidate, from the plugin result at
`source_overrides.source_config`. The per-candidate object replaces the default
before the normal Source configuration validator and persistence policy run.

`SourceInformationSeedIndex` stores provenance that is specific to one
`(source_id, information_seed_id)` relationship. The unique pair remains the
identity of the relationship, while optional discovery columns record metadata
from the discovery pass that connected that source to that seed:

- `discovery_provider`: search engine, API, plugin, model, or other provider
  that returned the candidate.
- `discovery_query`: query, dork, prompt, or request used to produce the
  candidate.
- `discovery_rank`: provider rank or result position.
- `candidate_score`: normalized pre-crawl score assigned to the candidate.
- `candidate_reason`: concise explanation for why the candidate matched.
- `discovery_metadata`: JSON/JSONB object for provider-specific fields such as
  snippets, raw result IDs, query parameters, or scoring features.

`LinkSourceToInformationSeed` is intentionally idempotent and only creates the
relationship if it is missing. Callers that have discovery evidence should use
the richer metadata link helper, which upserts only the matching
`(source_id, information_seed_id)` row and leaves omitted metadata fields
unchanged. This keeps provenance for other seeds separate even when the same
source URL is discovered by multiple seeds.

`InformationSeedCandidate` stores the durable decision evidence for every
candidate considered by an information-seed run, including accepted and rejected
candidates. This is a deliberate product decision: rejected candidates are
persisted for auditability, debugging, and provider/plugin policy review, but
they are not promoted into `Sources` and therefore never enter the crawl
frontier. Accepted rows in `InformationSeedCandidate` record the per-run
decision evidence, while `SourceInformationSeedIndex` remains the accepted-source
provenance table for the actual source/seed relationship.

`InformationSeedCandidate` rows include the seed ID, normalized URL, host,
provider, query, rank, score, `accepted`/`rejected` decision status, rejection
reason, provider/plugin metadata, run attempt number, and timestamps. Listing is
provided by database helpers with seed-scoped pagination and by the
`/v1/information_seed/candidates` API endpoint. Console/API seed listing still
reports accepted source counts separately from candidate audit rows.

Here below is a diagram of the database architecture:

```mermaid
erDiagram
    InformationSeed {
        BIGSERIAL information_seed_id PK
        TIMESTAMP created_at
        TIMESTAMP deleted_at
        TIMESTAMP last_updated_at
        BIGINT category_id
        BIGINT usr_id
        VARCHAR information_seed
        VARCHAR status
        VARCHAR priority
        VARCHAR engine
        TIMESTAMP last_processed_at
        TEXT last_error
        TIMESTAMP last_error_at
        BOOLEAN disabled
        INTEGER attempts
        VARCHAR claim_token
        BIGINT fencing_token
        TIMESTAMP lease_expires_at
        TIMESTAMP heartbeat_at
        TIMESTAMP next_retry_at
        JSONB config
    }

    InformationSeedCandidate {
        BIGSERIAL information_seed_candidate_id PK
        BIGINT information_seed_id FK "REFERENCES InformationSeed(information_seed_id)"
        VARCHAR normalized_url
        VARCHAR host
        VARCHAR provider
        TEXT query
        INTEGER rank
        FLOAT score
        VARCHAR decision_status
        TEXT rejection_reason
        JSONB metadata
        INTEGER run_attempt
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    Sources {
        BIGSERIAL source_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        BIGINT usr_id
        BIGINT category_id
        TEXT url
        VARCHAR status
        VARCHAR engine
        TIMESTAMP last_crawled_at
        TEXT last_error
        TIMESTAMP last_error_at
        INTEGER restricted
        BOOLEAN disabled
        INTEGER flags
        JSONB config
    }

    Owners {
        BIGSERIAL owner_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        BIGINT usr_id
        VARCHAR details_hash
        JSONB details
    }

    SearchIndex {
        BIGSERIAL index_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        TEXT page_url
        VARCHAR title
        TEXT summary
        VARCHAR detected_type
        VARCHAR detected_lang
        TSVECTOR tsv
    }

    Categories {
        BIGSERIAL category_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        VARCHAR name
        TEXT description
        BIGINT parent_id FK "REFERENCES Categories(category_id)"
    }

    NetInfo {
        BIGSERIAL netinfo_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        VARCHAR details_hash
        JSONB details
    }

    HTTPInfo {
        BIGSERIAL httpinfo_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        VARCHAR details_hash
        JSONB details
    }

    Screenshots {
        BIGSERIAL screenshot_id PK
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        VARCHAR type
        TEXT screenshot_link
        INTEGER height
        INTEGER width
        INTEGER byte_size
        INTEGER thumbnail_height
        INTEGER thumbnail_width
        TEXT thumbnail_link
        VARCHAR format
    }

    WebObjects {
        BIGSERIAL object_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        TEXT object_link
        VARCHAR object_type
        VARCHAR object_hash
        TEXT object_content
        TEXT object_html
        JSONB details
    }

    MetaTags {
        BIGSERIAL metatag_id PK
        VARCHAR name
        TEXT content
    }

    Keywords {
        BIGSERIAL keyword_id PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        VARCHAR keyword
    }

    Events {
        CHAR event_sha256 PK
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        BIGINT source_id FK "REFERENCES Sources(source_id)"
        VARCHAR event_type
        VARCHAR event_severity
        TIMESTAMP event_timestamp
        JSONB details
    }

    SourceInformationSeedIndex {
        BIGSERIAL source_information_seed_id PK
        BIGINT source_id FK "REFERENCES Sources(source_id)"
        BIGINT information_seed_id FK "REFERENCES InformationSeed(information_seed_id)"
        VARCHAR discovery_provider
        TEXT discovery_query
        INTEGER discovery_rank
        FLOAT candidate_score
        TEXT candidate_reason
        JSONB discovery_metadata
        TIMESTAMP created_at
        TIMESTAMP deleted_at
        TIMESTAMP last_updated_at
    }

    SourceOwnerIndex {
        BIGSERIAL source_owner_id PK
        BIGINT source_id FK "REFERENCES Sources(source_id)"
        BIGINT owner_id FK "REFERENCES Owners(owner_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    SourceSearchIndex {
        BIGSERIAL ss_index_id PK
        BIGINT source_id FK "REFERENCES Sources(source_id)"
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    SourceCategoryIndex {
        BIGSERIAL source_category_id PK
        BIGINT source_id FK "REFERENCES Sources(source_id)"
        BIGINT category_id FK "REFERENCES Categories(category_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    WebObjectsIndex {
        BIGSERIAL page_object_id PK
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        BIGINT object_id FK "REFERENCES WebObjects(object_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    MetaTagsIndex {
        BIGSERIAL sim_id PK
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        BIGINT metatag_id FK "REFERENCES MetaTags(metatag_id)"
        TIMESTAMP created_at
    }

    KeywordIndex {
        BIGSERIAL keyword_index_id PK
        BIGINT keyword_id FK "REFERENCES Keywords(keyword_id)"
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
        INTEGER occurrences
    }

    NetInfoIndex {
        BIGSERIAL netinfo_index_id PK
        BIGINT netinfo_id FK "REFERENCES NetInfo(netinfo_id)"
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    HTTPInfoIndex {
        BIGSERIAL httpinfo_index_id PK
        BIGINT httpinfo_id FK "REFERENCES HTTPInfo(httpinfo_id)"
        BIGINT index_id FK "REFERENCES SearchIndex(index_id)"
        TIMESTAMP created_at
        TIMESTAMP last_updated_at
    }

    Categories ||--|{ Categories : "parent_id"
    InformationSeed ||--o{ Categories : "category_id"
    InformationSeed ||--o{ Sources : "usr_id"
    InformationSeedCandidate ||--|{ InformationSeed : "information_seed_id"
    Sources ||--o{ Categories : "category_id"
    Sources ||--o{ Owners : "usr_id"
    Owners ||--o{ Sources : "usr_id"
    Owners ||--o{ Owners : "usr_id"
    SourceInformationSeedIndex ||--|{ InformationSeed : "information_seed_id"
    SourceInformationSeedIndex ||--|{ Sources : "source_id"
    SourceOwnerIndex ||--|{ Sources : "source_id"
    SourceOwnerIndex ||--|{ Owners : "owner_id"
    SourceSearchIndex ||--|{ Sources : "source_id"
    SourceSearchIndex ||--|{ SearchIndex : "index_id"
    SourceCategoryIndex ||--|{ Sources : "source_id"
    SourceCategoryIndex ||--|{ Categories : "category_id"
    WebObjectsIndex ||--|{ WebObjects : "object_id"
    WebObjectsIndex ||--|{ SearchIndex : "index_id"
    MetaTagsIndex ||--|{ MetaTags : "metatag_id"
    MetaTagsIndex ||--|{ SearchIndex : "index_id"
    KeywordIndex ||--|{ Keywords : "keyword_id"
    KeywordIndex ||--|{ SearchIndex : "index_id"
    NetInfoIndex ||--|{ NetInfo : "netinfo_id"
    NetInfoIndex ||--|{ SearchIndex : "index_id"
    HTTPInfoIndex ||--|{ HTTPInfo : "httpinfo_id"
    HTTPInfoIndex ||--|{ SearchIndex : "index_id"
    Screenshots ||--|{ SearchIndex : "index_id"
```

## Entity observation backfill

Entity memberships may be assigned after extractors have already emitted observations. `BackfillObservationEntities` repairs raw observations by matching `TimeSeriesObservations.object_type/object_id` to `EntityMemberships`, filling only a missing `entity_id`, preserving an existing `dimensions.confidence`, and appending membership evidence to existing provenance. The helper is bounded by batch size and batch count and returns an observation-ID checkpoint. `RunEntityObservationBackfillJob` persists that checkpoint for a named job and resets it after a complete sweep, allowing a later delayed membership to revisit older unassigned observations.

The backfill deliberately does **not** update `TimeSeriesAggregates`. Its result reports `AffectedStart` and `AffectedEnd`, the minimum and maximum `observed_at` timestamps of rows actually changed during that run. The named checkpoint also accumulates this affected range. `ReaggregateTimeSeriesBackfill` uses that affected range for explicit aggregate repair; no aggregate grouping is silently rewritten by the backfill itself.

## Time-series storage

`TimeSeriesMetrics`, `TimeSeriesObservations`, `TimeSeriesAggregates`, `TimeSeriesAggregationRuns`, and `EntityObservationBackfillCheckpoints` implement the v1 analytical projection for PostgreSQL, MySQL and SQLite schemas (MySQL is reference-only in 2.3.0). Search and discovery tables remain authoritative; aggregate rows can be rebuilt from retained observations, and entity backfill updates raw scope before explicit reaggregation.

Scheduled retention is opt-in in 2.3.1 and remains inside schema 1.17; the 2.3.2 release gate advances the markers to 1.18 without changing these objects. Raw deletion uses the metric's selected time basis and the same transactional cardinality accounting as insertion. The existing `TimeSeriesAggregationRuns` table also stores per-metric `timeseries-retention:v1:<metric_id>` watermarks after the first physical raw deletion; an explicit aggregate rebuild that starts before a watermark is refused or omitted so aggregates are never replaced from incomplete history.

PostgreSQL cardinality admission does not lock `TimeSeriesMetrics`. Existing
series use lock-free active-accounting lookups; a potentially new series or
dimension value takes a transaction-scoped advisory lock derived from a
versioned SHA-256 digest of its metric ID and rechecks the exact active tables.
The lock lasts only for the owning observation transaction, separates unrelated
metrics, and cannot participate in the aggregate foreign-key parent-row lock
cycle. Observation insertion and active reference-count updates remain in that
same transaction.

### Aggregation coordination and atomicity

Time-series aggregation separates four concerns: a process-local mutex, a backend cluster-wide writer lease, short atomic replacement transactions, and durable checkpoints identified by `RunKey`. These are not interchangeable. In particular, `RunKey` names checkpoint/run state and is **not** the writer-lock identity; all run keys contend for the same backend writer lease.

On PostgreSQL, an invocation reserves one dedicated session and acquires a session-level advisory lock on the fixed aggregation lease identity before reading metrics, checkpoints, or observations. It holds that lock on the reserved session across every window, releases it explicitly on the same connection, and then closes the connection. PostgreSQL releases the session lock automatically if its owning connection disconnects. This is a session-scoped lease, not a transaction-scoped lock.

Window computation and observation reads occur outside the replacement transaction. PostgreSQL replacement transactions stay at `READ COMMITTED` and are intentionally short: affected aggregate deletes, replacement upserts, and checkpoint/run persistence commit atomically. Thus the lease serializes aggregation invocations while each transaction makes one computed window durable without keeping a transaction open during computation.

SQLite's backend lease is a no-op, so only the in-process mutex coordinates aggregation; separate SQLite-using processes are not mutually excluded and must not aggregate concurrently. MySQL has time-series schema and repository SQL, but the aggregation runner currently rejects it because a cluster-wide writer lease has not been implemented. MySQL aggregation coordination is therefore not supported or verified.

PostgreSQL partitioning configuration is optional and declarative in v1; automatic partition creation is not part of the shipped startup path. SQLite uses unpartitioned tables; the MySQL SQL is unpartitioned and reference-only in 2.3.0. See [Time-series observations and aggregates](timeseries.md#storage-portability-and-postgresql-partitioning).
