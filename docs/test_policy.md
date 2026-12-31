# Test Policy for TheCROWler

## Introduction

This document outlines the testing policy for "TheCROWler" project. The
objective is to maintain high code quality, functionality, and reliability
of the application.

## Testing Tools

- Go Test: Primary tool for running tests.
- Selenium WebDriver: For browser-based tests.

## Test Types

- Unit Testing: To test individual components in isolation.
- Integration Testing: To ensure modules work together as expected.
- Functional Testing: To verify the software performs its intended
 functions.
- Regression Testing: To confirm that a recent program change has not
 adversely affected existing features.
- Browser Compatibility Testing: Using Selenium WebDriver to ensure
 compatibility across different web browsers.

## Test Coverage

Strive for >80% test coverage.
Include both positive and negative test scenarios.

## Test Data

- Use a combination of real and synthetic data.
- Ensure data privacy and compliance with relevant regulations.

## Code Review and Merge Policy

- All new code must include relevant tests.
- Pull requests must pass all tests before merging.
- Regular code reviews to ensure adherence to testing standards.

## Continuous Integration

- Integrate with a CI tool (e.g., GitHub Actions) for automated testing.
- Tests should run on every commit to the main branch and all pull requests.

## Reporting and Documentation

Document all tests and update regularly.
Use tools for clear reporting of test results.
Track bugs and fixes in a dedicated system (e.g., GitHub Issues).

## Responsibility

All contributors are responsible for writing and maintaining tests for their
code. Project maintainers will oversee adherence to this policy.

## Policy Review

This policy will be reviewed and updated regularly to adapt to project needs
 and technological advancements.

## Hermetic information-seed browser discovery

The default information-seed browser-discovery tests use an in-memory fake
WebDriver with the production action executor and scraper. They do not require
network access and never contact a public search engine:

```bash
go test ./pkg/infoseed/... ./pkg/browser/... ./pkg/scraper/...
```

A real Selenium/Chrome check is separately compiled with the `integration`
build tag and must also be explicitly enabled. It serves
`pkg/infoseed/testdata/browser_search/` fixture pages from a loopback HTTP server,
so the browser still uses only a repository-owned fixture:

```bash
THECROWLER_E2E_WEBDRIVER=1 go test -tags=integration ./pkg/infoseed -run BrowserSearch
```

The test expects Selenium at `http://127.0.0.1:4444/wd/hub` by default. Set
`THECROWLER_E2E_WEBDRIVER_URL` to use another WebDriver endpoint. Selenium must
run where it can reach the loopback fixture server created by the Go test (for
example, as a local process or with compatible host networking). When the
environment variable is absent, or Selenium/Chrome cannot create a session,
the optional test skips and reports the exact prerequisite that is missing.

## PostgreSQL integration tests

Tests that exercise PostgreSQL session semantics are compiled behind the
`integration` build tag and require an explicitly enabled, already initialized
TheCROWler PostgreSQL database:

```bash
THECROWLER_POSTGRES_INTEGRATION=1 go test -tags=integration ./pkg/database -run PostgresTimeSeriesAggregation
```

The harness uses the repository's `DOCKER_POSTGRES_DB_HOST`,
`DOCKER_POSTGRES_DB_PORT`, `DOCKER_POSTGRES_DB_NAME`,
`DOCKER_POSTGRES_DB_USER` (or `DOCKER_POSTGRES_USER`),
`DOCKER_POSTGRES_PASSWORD`, and `DOCKER_POSTGRES_SSL_MODE` conventions. Defaults
match the local PostgreSQL container (`127.0.0.1:5432`, database `SitesIndex`,
user/password `postgres`, and disabled SSL). The database must have been
initialized with `pkg/database/postgresql-setup.pgsql`.

Shared-bootstrap regression tests create disposable databases and roles. They
must prove that dedicated tuning is preserved by default and with `cluster`,
that `local` changes only the three database-scoped settings, that `off` changes
nothing, that an arbitrary existing shared role is refused without a password
change, that an owned role is reused without rotation, and that explicit
`CROWLER_DB_ROTATE_ROLE_PASSWORD=yes` is required to rotate credentials. They
also cover same-database concurrency and cross-database role collisions without
partial schemas:

```bash
THECROWLER_POSTGRES_INTEGRATION=1 \
POSTGRES_USER=postgres POSTGRES_PASSWORD=... \
go test -tags=integration ./pkg/database \
  -run '^TestPostgres(SharedBootstrap|DedicatedBootstrap)' -count=1 -v
```

Source-identity and page-result integration tests must use a real PostgreSQL
database and actual API handlers. A console resubmission of an existing named
source must report the stored UID, not a UID derived from the console's empty
name. Page results must tolerate SQL NULL, JSON null, scalar, object and mixed
historical `details.links`/`details.detected_tech` shapes without failing, and
must expose only the documented string links and object/array technology
observations.


## MCP and goal-evidence tests

Read-only stdio MCP tests use deterministic fixture servers and do not require
an external MCP service. Changes to MCP execution must verify all of the
following:

- an MCP `tools/call` response with `IsError=true` is reported as a failed tool
  call, preserves bounded diagnostics, and never creates successful
  `tool_observation` evidence;
- the SDK envelope, not a remote text or structured field named `is_error`,
  determines execution success;
- MCP startup, protocol negotiation, discovery, model calls, tool calls and
  cleanup share one authoritative run deadline; a short multi-server
  initialization budget must stop before provider execution, start no further
  server, and clean up every process already started;
- denied, failed, timed-out, malformed and unsupported MCP calls cannot satisfy
  `PredicateEvidenceExists`, while a successful MCP call still can;
- native read-only tools and WP-03 proposal/approval/scheduling behaviour
  remain unchanged.

For Streamable HTTP MCP, tests must also verify exact endpoint binding, HTTPS,
TLS hostname/certificate verification, optional operator CA trust, DNS
resolution and SSRF filtering at the dial boundary, mixed DNS answers failing
closed, no ambient proxy inheritance, redirect rejection for all 3xx codes,
bearer-token isolation and absence from audit/model output, JSON and bounded SSE
responses, response/event limits, cancellation, connection cleanup and protocol
negotiation. IPv4-mapped IPv6 must be normalized before policy evaluation, and
standard translation/transition prefixes (`64:ff9b::/96`, `64:ff9b:1::/48`,
6to4, Teredo and discard-only ranges) must fail closed unless a future explicit
policy is designed. Tests must prove denied destinations invoke no underlying
dialer and that a new connection revalidates DNS.

Body-limit tests must cover empty, under-limit, exact-limit, one-byte-over and
substantially oversized bodies with known, unknown and chunked content lengths;
a body exactly equal to the allowance is valid. SSE event limits must be tested
across arbitrary read boundaries and both LF and CRLF line endings.

Local fixtures use a TLS `httptest` server and an explicit loopback network
exception; the exception must never be enabled in production defaults.

The live Ollama and MCP tests are opt-in and independently reported. They must
use a real configured Ollama endpoint and model, and must not be treated as
passing because the package compiled or a test was skipped.


## MCP mutation proposal tests

WP-04C1 mutation tests must prove inertness: the mutating fixture counter must
remain zero for every proposal, denial, replay, approval verification and
concurrency case. Test trusted effect classification, unknown/contradictory
effects, read-only registration rejection, missing or forged approvals,
proposal fingerprint stability, run/agent/principal/server/tool/source/resource
binding, expiry/revocation, store failures, cancellation and proposal limits.
Production proposal/approval persistence and public approval APIs are not
enabled until the schema 1.17 design and operator permission model are reviewed.

## WP-04C2-A canonicalization and admission tests

Mutation proposal tests must prove that JSON numbers and JSON strings never
share a canonical fingerprint (`1.25` vs `"1.25"`), while declared numeric
equivalence (`1`, `1.0`, `1e0`, exponent-equivalent decimals) is deterministic.
Large exact numbers must use `json.Number`; inexact float64 integers beyond the
safe range, non-finite values, invalid UTF-8, excessive precision/exponents and
ambiguous JSON numbers must be rejected. The stored canonical bytes must hash to
`ArgumentsSHA256` and must be the exact bytes intended for future dispatch.

Admission tests must use `MCPMutationProposalStore.Admit` under concurrency:
distinct calls at quota 1 may admit only one; identical fingerprints must return
the same proposal; same run/effective-call with changed arguments or principal
must conflict; expired replay must not refresh expiry; cancellation/store
failure must fail closed; a proposal ID reused for different content and
canonical bytes that do not hash to `ArgumentsSHA256` must be rejected. Run
these tests with `-race`.

Approval-verifier tests must cover forged argument/policy bindings, changed
scope, wrong approver, revocation, approval expiry, proposal expiry,
future-dated approval and approval predating the proposal. They must not claim
that the verifier checks current account status or a durable execution counter;
those belong to the future atomic dispatch claim.

## WP-04C2-B durable persistence and approval API tests

Durable MCP mutation tests must apply the additive 1.17 capability to a current
schema-1.18 disposable SQLite database, verify the capability marker/checksum
and prove:
fingerprint replay is immutable; a changed fingerprint for the same run/call is
a conflict; per-run and pending-per-principal quotas are atomic; denial and
expiry decrement counters; approval issuance/revocation/denial are durable and
audited; an active approval is revoked when its proposal is denied; and a
missing schema capability fails closed.

PostgreSQL coverage must run only against an explicitly supplied disposable
instance. Require `CROWLER_MCP_POSTGRES_TEST_DISPOSABLE=1` plus
`CROWLER_MCP_POSTGRES_DSN` and the `integration` build tag. The test creates and
drops its own uniquely named database; it must never truncate or delete rows in
the caller-selected database. Never point it at a shared or production
database.

Operator API tests must cover authenticated approve/deny/revoke/list/detail,
fingerprint and identity-version preconditions, source-owner versus
cross-tenant authorization, external-resource administrator authorization,
disabled authentication, missing schema (`503`), bounded pagination, and the
absence of raw argument values in responses. The attempts route must remain an
empty, explicitly dispatch-disabled response. No test may dispatch an external
mutation.

## WP-04C2-C durable authorization stabilization tests

PostgreSQL integration tests must require an explicit disposable opt-in and must
create a unique throwaway database; `TRUNCATE ... CASCADE` must not be used
against a caller-selected database. Preserve any sentinel/pre-existing rows
inside that disposable test database and verify they survive; never create or
drop sentinel objects in the maintenance or caller-selected database.

Approval tests must use a controllable clock and cover: expired approval before
proposal, reapproval/expiry transition, new approval after expiry, revocation
reopening the proposal, denial with an expired approval, duplicate valid
approval, concurrent issue/revoke across separate PostgreSQL connections, and
counter/audit consistency.

Durable reads must reject truncated, noncanonical, trailing, duplicate-key,
tampered-hash, tampered-policy or malformed-scope proposals. The API must refuse
approval of corrupt rows and return bounded errors.

Operator listing tests must mix tenants before, within and after a page, include
external-resource proposals, revoke source ownership, verify admin observation,
and reject malformed/oversized cursors. Quota tests must compare counters with
live state after denial/expiry and verify restart persistence.

## WP-04C2D preflight and gate tests

The VDI legacy AudioBuffer negative control must use a sample baseline where the
legacy sub-1e-7 mutation is representable in float32; run the control repeatedly
(`-count=20`) and keep the assertion intact. The focused regression
`TestCamouflageLegacyAudioControlIsDeterministic` guards this.

PostgreSQL MCP mutation integration tests must create a uniquely named
disposable database and place any sentinel rows inside that database. They must
not create/drop sentinel objects in the maintenance or caller-selected
database, and cleanup failures must be visible test errors.

SQLite foreign-key tests must distinguish declared constraints from runtime
enforcement. The current handler's pooled connections default to FK-off; do not
change the global DSN without the maintainer decision recorded in
`WP-04C2D_MAINTAINER_DECISIONS.md`.

B1 operator-policy loading is implemented. Production proposal registration,
principal provenance (B2), independent MCP authority (B3), approval-time
revalidation (B4), denied-admission audit (B5) and schema/SQLite deployment
(G3) remain blocked until their decisions are recorded.

## WP-04C2E alias, parser and CI tests

Documented mutation inventory examples must pass the real
`normalizeMCPOperatorConfig` path, not only `MCPMutationPolicy.Validate`. Server
IDs use `^[a-z][a-z0-9-]{0,31}$`; the documented example is `approved-server`
with alias `mcp_approved-server_approved_tool`. `approved_server` must be
rejected at the production normalization boundary and by internal policy
validation.

Config parser tests must record actual behavior. WP-04C2E proved that the
pre-B1 legacy parser ignored unknown nested `mcp.mutation_policy` keys, typos,
invalid durations and duplicate mapping keys (last value wins). WP-04C2F now
implements a dedicated strict subtree decoder for local file, include-expanded,
remote, YAML and JSON load paths. Unrelated legacy sections stay permissive; do
not silently make the global parser strict.

The PostgreSQL integration workflow must include a dedicated verbose step for
`TestPostgresMCPMutationDurableStore` that asserts `=== RUN` and `--- PASS` and
fails on `--- SKIP`. It must use only the workflow's disposable PostgreSQL
service and the explicit test opt-in. A local pass is not GitHub evidence.


## WP-04C2F operator mutation-policy tests

The B1 policy is disabled by default and must remain disconnected from
production proposal registration. Tests must cover absent and disabled policy,
a valid enabled example through `ParseConfig`, `getConfigFile`,
`LoadRemoteConfig`, include expansion and JSON, plus unknown keys, duplicate
outer/nested keys, duplicate JSON keys, invalid durations, nulls, wrong scalar
types, unknown transports, non-`none` backends, false `require_approval` or
`audit_required`, mixed source/resource scope, invalid server IDs, missing or
disabled inventory entries, wrong effects, missing mutation-proposal opt-in,
agent/capability/scope mismatches, duplicate operations, aliases and
truncation.

Snapshot tests must prove `SetMCPOperatorConfig` is atomic, caller and getter
slices cannot mutate the global policy, concurrent getters are race-free, and
`MCPMutationPolicyFromConfig` produces the same normalized SHA-256 identity.
The strict policy must not register a production proposal tool. Existing
read-only MCP, native crawl, goal evidence and Information Seed tests must
remain green.


## WP-04C2G B2 trusted principal tests

Manual agent runs must require authentication, a current active account and the
`events:*`/`events:agent:run` operator scope. Tests must prove that disabled or
deleted accounts, missing authentication, forged top-level principal fields and
non-manual agents fail closed.

The typed `MCPMutationPrincipal` must be derived only from
`auth.ResolveActiveIdentity`, carried through `AgentExecutionContext`,
`applyExecutionContext`, tool-loop and goal configurations, and visible to a
tool through `ToolRuntime.Principal`. Manifest, event, model and params values
must not create or replace it.

Event/background runs must not receive a principal. A requested MCP mutation
alias without a trusted principal must be denied by the tool loop and goal
action even before B3 registers a production proposal adapter.

Only an agent's manual-trigger jobs may execute through `/v1/agent/run`;
event-triggered jobs must not be invoked out of band. Live Compose testing must
exercise the endpoint against a controlled manual agent and verify the returned
principal fields, agent scope, logs and readiness.

## WP-04C2H B3 proposal-only registration tests

B3 tests must prove that native crawl `MutationAllowed`/`AllowedOperations`
cannot authorize an MCP proposal tool and that MCP authority cannot authorize a
native crawl mutation. The proposal adapter marker must survive the frozen tool
registry wrapper.

Registration tests must cover:

- exact multi-operation aliases, no first-match selection and ambiguous
  constructor rejection;
- missing principal, missing owner audit label, wrong agent, missing
  capability, insufficient trust, forbidden contract and wrong transport;
- inventory and run source-scope mismatch, resource/source conflict and
  unrelated allowlists;
- missing durable 1.17 MCP capability on a 1.18 base with no in-memory fallback;
- tool-loop and goal registration using the database store;
- proposal responses containing only IDs/fingerprints/expiry and list/detail
  responses exposing argument keys but not raw values.

Live Docker acceptance must use a controlled MCP fixture with a mutation counter,
a fake deterministic model and a disposable PostgreSQL 1.18 database. Assert
one `approval_required` proposal, an inert approval/revocation, zero
`MCPMutationDispatchAttempts`, an absent mutation counter and no remote mutation
tool call.

## WP-04C2I B5 denied-admission audit tests

B5 tests must prove that denied MCP proposal admissions and denied production
proposal-tool registrations write durable `MCPMutationAudit` rows without
creating a proposal, approval or dispatch attempt.

- Proposal, tool-loop and goal denials must produce
  `mcp_mutation_admission_denied`; registration denials must produce
  `mcp_mutation_registration_denied`.
- Rows must carry the agent actor, validated principal user/issuer, run, trace,
  agent, server, tool alias, a stable bounded reason code and a flat
  `redacted_detail` object.
- Reason-code tests must cover existing tool-denial codes, B5 admission codes,
  context errors and unknown errors. Unknown values must normalize to
  `admission_denied`; raw error text must never become a reason.
- Redaction tests must prove that raw arguments, URLs, tokens and secrets are
  absent from every audit field. Unsafe call IDs must be hashed.
- Database-layer tests must reject unsafe event types, actor types, missing
  actors, raw-error reasons, malformed hashes, array/nested/uppercase/oversized
  detail and oversized fields.
- Audit-write failure and a closed database must preserve the original denial,
  must not attempt admission, and must not turn the denial into success.
- Registration database outage must return the existing store-unavailable
  denial with no in-memory fallback.
- An unregistered but operator-known MCP alias must keep the `unknown_tool`
  denial and still produce a bounded tool-loop or goal audit row.
- Retention tests must cover the 90-day default, the 24-hour floor, bounded
  batches, known event types only, unknown event retention, recent-row
  retention and the missing-cutoff error.
- A PostgreSQL integration test must exercise the standalone audit insert and
  bounded cleanup against a disposable database.
- Live Docker acceptance must use a controlled MCP fixture and fake model to
  produce one proposal denial and one registration denial, then assert the two
  durable audit rows, zero proposals/approvals/dispatch attempts, an absent
  mutation counter and no secret in the audit table or Events logs.

## WP-04C2J G3 schema deployment and SQLite foreign-key tests

G3 tests must prove that the additive MCP capability can be applied to an
existing schema-1.18 database without changing the schema version or writer
generation, and that SQLite enforces declared foreign keys on every runtime
connection.

- SQLite tests must open the handler through `SQLiteHandler.Connect`, prove two
  pooled connections both report `PRAGMA foreign_keys=1`, and prove orphan
  inserts fail on both connections.
- Startup compatibility tests must reject foreign keys disabled and existing
  `PRAGMA foreign_key_check` violations.
- Deployment tests must apply the embedded migration to a SQLite database,
  verify the capability marker/checksum and object probes, disable only the
  marker, and prove proposal/approval/audit row counts are unchanged.
- Deployment tests must reject a non-1.18 schema and a missing backup directory.
- A PostgreSQL integration test must apply the migration twice, verify
  privileges, insert history, disable the marker, verify history survives, and
  re-apply the capability on a disposable database.
- Live Docker tests must run `dbDeploy -check`, `-apply -backup-dir` and
  `-disable` against disposable PostgreSQL and SQLite databases, verify the
  backup files, and prove the container includes `dbDeploy`, the CGO SQLite
  driver and `pg_dump`.
- The schema version must remain `1.18` and the writer generation must remain
  `verified-ownership-v1.18` after every deployment and rollback step.

## Refresh-content tests (WP-05B3C3B2F1, unified by WP-REL230-RC2)

`refresh_content` has one implementation for both claim modes: the legacy path
and the fenced path share the page lock, the cross-source refusal, the
page-scoped link replacement and the orphan-only object deletion, and the whole
replacement runs inside the main indexing transaction.

Both modes must prove, on SQLite (portable link and orphan logic) and a
disposable PostgreSQL 17 database (transaction, lock and trigger behaviour),
that:

- the page's `WebObjectsIndex` links are replaced and the replacement object is
  kept;
- an object still referenced by another page is never deleted, including its
  `ObjectAttributes`;
- a failure after link deletion but before commit restores the old links,
  object and attributes, including a failure injected in a later batching
  iteration;
- a page linked to another source is refused with zero writes, in both modes;
- a new page performs no cleanup;
- an expired/superseded fenced claim cannot commit a replacement;
- fenced `null:` quarantine is unchanged.

The bounded batching loop (`fencedRefreshObjectBatch`, 128 rows) must be
exercised with more than one batch on both backends, and the PostgreSQL suite
must record the wall time of a large replacement so the cost stays comparable
with `database.transaction_timeout`.

PostgreSQL lock behaviour is part of the contract, not an optional extra:

- the `SearchIndex` page row `FOR UPDATE` lock must block a concurrent
  `SourceSearchIndex` insert, which is what makes the cross-source decision
  sound;
- the `WebObjects` orphan `FOR UPDATE` lock must wait for an in-flight
  reference and then preserve the object;
- two fenced refreshes plus one ordinary indexer sharing a content hash must
  complete without deadlock or lock timeout, and every page must keep exactly
  one link;
- a concurrent refresh and `VacuumSource` must leave the database consistent:
  the object exists exactly when at least one link references it.

Two schema-level behaviours must be asserted explicitly:

- `TestPostgresFencedRefreshOrphanCleanupTriggerCharacterization` records that
  `trg_after_delete_webobjectsindex` performs the orphan deletion on PostgreSQL
  and that SQLite has no equivalent trigger.
- `TestPostgresSharedEntityDeletionConcurrencyContract` (static) pins that
  `handle_shared_entity_deletion()` locks every parent artifact row `FOR UPDATE`
  before counting links, that fresh installs and the v1.17 migration ship the
  identical body, and that SQLite keeps its documented omission.

## Shared-artifact cleanup trigger tests (RC5)

`handle_shared_entity_deletion()` is a correctness boundary, not only a
performance detail. Any change to it must ship with the following evidence.

**Integrity, per family (`keyword`, `metatag`, `webobject`, `netinfo`,
`httpinfo`), on the real schema.** The family-generic tests live in
`pkg/database/shared_artifact_integrity_postgres_integration_test.go`:

- a link insert held open in one transaction must survive the removal of the
  parent's last visible link in another (the RC2 race);
- two concurrent last-link removals must leave either a referenced parent or no
  parent, never a parent with zero links;
- a non-last removal on a widely shared parent must not disturb concurrent
  inserts;
- the final removal must delete the parent in the same transaction (no delayed
  orphan cleanup);
- random-order contention must preserve the exact link count;
- vacuum-shaped and cascade-shaped removals must preserve other pages' links.

**Rejected simplifications must stay characterised.** Two shapes are known to
lose data and are pinned so they are not proposed again:

- `TestPostgresSharedArtifactLegacyBodyLosesConcurrentLink` — the pre-RC2 body
  (count, then delete, no parent lock);
- `TestPostgresSharedArtifactSingleStatementDeleteIsUnsafe` — folding the lock
  and the re-check into one `DELETE … AND NOT EXISTS`. PostgreSQL evaluates the
  qualification before the row lock and does not re-evaluate it after waiting on
  a foreign-key `KEY SHARE` holder.

Do not convert either characterization into a passing expectation; a change that
makes them pass means the protection was removed.

**Shape and convergence.** `TestPostgresSharedEntityDeletionConcurrencyContract`
(static) must pin: `FOR UPDATE` before the re-check, one statement-level trigger
per link table with an `OLD TABLE` transition relation, ascending parent-id
order, identical function bodies in `postgresql-setup.pgsql` and the v1.17
migration, `DROP` + `CREATE` for every trigger, and the documented SQLite
omission. `TestPostgresSharedArtifactTriggerDefinitionConverges` must prove that
a database carrying the previous row-level definition converges when the
migration is re-applied.

**Measurement.** `TestPostgresSharedArtifactContentionBenchmark` is opt-in
(`CROWLER_RC5_BENCH=1`, `CROWLER_RC5_POSTGRES_TEST_DISPOSABLE=1`,
`CROWLER_RC5_POSTGRES_DSN`) and writes CSV. It compares the shipped body with the
frozen RC4F body and with the pre-RC2 characterization body on identical
fixtures. Requirements:

- never treat the pre-RC2 body as an acceptable candidate, only as a
  characterization of historical throughput;
- the `current` variant must be read from `postgresql-setup.pgsql` so the
  benchmark cannot measure a stale copy;
- report throughput, p95/p99 latency, failures by SQLSTATE, deadlocks and the
  sampled lock-wait fraction; a single throughput number is not evidence;
- record that `lock_wait_ratio` is a `pg_stat_activity` sample, not exact lock
  wait time, and that `pg_stat_statements`/`log_lock_waits` are usually
  unavailable.

The RC2-A concurrency regression is
`TestPostgresSharedObjectTriggerPreservesConcurrentReference`: an uncommitted
concurrent link must make the trigger wait, and after the linker commits the
object, its attributes and the other page's link must all survive. It is
complemented by `TestPostgresSharedObjectTriggerStress` (25 iterations) and
`TestPostgresSharedObjectTriggerDeletesZeroReferenceObject`.

The RC2-B legacy regressions are
`TestPostgresLegacyRefreshPreservesSharedObject`,
`TestPostgresLegacyRefreshRefusesCrossSourcePage`,
`TestPostgresLegacyRefreshRollbackRestoresOldGeneration` and
`TestPostgresLegacyRefreshReplacesPageGeneration`. Do not reintroduce a
characterization test that asserts shared-object loss; that behaviour is fixed.

`TestPostgresFencedRefresh*`, the shared-object trigger tests and the legacy
refresh tests are mandatory CI gates in
`.github/workflows/postgresql-integration.yml`; the steps fail on `--- SKIP`.

## Keyword suppression window tests

The PostgreSQL keyword upsert refreshes `Keywords.last_updated_at` only when the
row is older than 30 seconds (`Keywords.last_updated_at < CURRENT_TIMESTAMP -
INTERVAL '30 seconds'`). Tests must not depend on how long the test body takes:

- `TestPostgresKeywordSuppressionWindowBranches` pins both branches with inputs
  that cannot flip under load (a future-dated row and an hour-old row) and pins
  the exact boundary at 29.999999 s, 30 s and 30.000001 s,
- by running the baseline insert and the production upsert inside one
  transaction. PostgreSQL evaluates `CURRENT_TIMESTAMP` once per transaction,
  which is the only way to probe the boundary without waiting or racing the
  clock.
- `upsertPostgresKeywordRowsTx` exists so that test can execute the real
  production statement. `upsertPostgresKeywords` wraps it in the normal
  transaction and is unchanged in behaviour.
- Do not "fix" a slow run by raising the window or adding sleeps. A failure to
  hold the window indicates either test nondeterminism (fixed here) or a real
  indexing slowdown, and those require different responses.

## Per-source crawl option tests (WP-REL230-RC4)

`crawling_config.incognito` and `crawling_config.follow_redirects` are
source-scoped overrides. Tests must prove the override reaches the real browser
and navigation paths, not only the parsed configuration.

Required coverage:

- **Precedence.** An omitted value preserves the historical default; explicit
  `true` and explicit `false` are both distinguishable from absent. The redirect
  matrix is exactly: global `false`/omitted → `false`; global `false`/`true` →
  `true`; global `true`/`false` → `false`; global `true`/omitted → `true`.
- **Global immutability.** A source override must never rewrite the process
  global configuration. Assert on the base `Config` value after the merge.
- **Isolation.** Two sources merged from the same base must not share a mutable
  flag or pointer, including under concurrent use.
- **Strict types.** `"false"`, `0`, `{}` and `[]` must be rejected. JSON `null`
  is treated as absent and must preserve the default; it must never be read as
  an explicit `false`.
- **Real launch arguments.** Assert `--incognito` is present exactly once by
  default and for explicit `true`, absent for explicit `false`, and never
  present for Firefox. Assert the remaining Chrome hardening flags survive when
  the flag is removed.
- **Real navigation policy.** Cover same-URL, fragment, trailing-slash and
  root-slash equivalence (not redirects), and same-origin, cross-origin and
  scheme-change redirects (refused when the policy is off).
- **Live browser.** The Docker acceptance run must assert observed browser
  behaviour (session capabilities and cookie/localStorage isolation between two
  sessions), not only log lines. A source with `incognito: false` must still be
  isolated from a previous session on the same VDI.

Do not weaken the MCP Streamable HTTP rule while testing source redirects: MCP
endpoints never follow redirects and that behaviour must stay covered.

## Final-URL scope tests

`crawling_config.enforce_final_url_scope` is an opt-in, source-only acceptance
check. The default must remain disabled so existing deployments keep their
historical redirect behaviour. Required coverage:

- **Level 1 host boundary.** A lookalike host (`example.test.other.test`) and
  a userinfo authority (`example.test@other.test`) are external; same-host
  path/subtree behaviour is unchanged.
- **Strict type and round trip.** Omitted is `nil`/disabled; `true` and `false`
  are preserved through the API and stored-document decoder; `null`, strings,
  numbers, arrays and objects are rejected.
- **Disabled behaviour.** A cross-origin redirect is still accepted and indexed
  exactly as before when the opt-in is absent or `false`.
- **Enabled level 0.** A standards-equivalent source spelling (default port,
  origin-root slash, fragment) is accepted; a child path or another host is
  refused.
- **Enabled levels 1–3.** A final document outside the numeric scope is
  refused; an in-scope same-host page is accepted.
- **Enabled level 4.** `url_patterns` and `unwanted_urls` govern the final URL;
  an anchored positive host pattern rejects a lookalike or another host.
- **Browser paths.** Cover a cross-origin redirect, a same-origin path redirect,
  a configured alternative link, a right-click `<base>` destination and an
  Action Rules navigation. The refusal happens before collection/indexing but
  after the browser request; tests must assert both the refusal and the observed
  request count.
- **Positive control.** A same-host navigation with the opt-in enabled must
  still succeed, and the opt-out cross-origin case must still be accepted.
- **Real browser.** The opt-in integration test must use controlled `.test`
  fixtures and an explicitly enabled Selenium endpoint. A skipped run is not a
  release pass.

## Browser URL, validation and outcome tests

The 2.3.3 browser-correctness work requires deterministic local coverage for:

- `crawling_config.load_validation` round trips through `SourceConfig`, API
  create/update, CLI ingestion and stored-document readback. A validation-only
  `crawling_config` is not empty.
- DOM validation result semantics: a missing required element, nonmatching
  text/attribute or out-of-range count is `false, nil`; a lookup/session error
  is `false, error`. A normal assertion failure must not use the legacy
  all-broken fail-open path. AND/OR checks, `any_validation_satisfies`, group
  scope, retry budgets and every `on_fail` action are covered.
- Raw href versus resolved destination versus effective document URL. Cover
  root-, document- and parent-relative links, query-only references,
  scheme-relative references, `<base href>`, absolute-spelling preservation,
  malformed references and out-of-scope bases.
- Human and right-click redirect policy parity with recursive mode; a permitted
  redirect is accepted and indexed under the effective absolute URL, while a
  forbidden redirect is rejected.
- Right-click selector escaping for quotes, backslashes and control
  characters; a lookup failure is not reported as success.
- Bounded document outcomes: main-document 2xx/3xx/4xx/5xx, redirect chains,
  iframe documents, secondary-resource failures, transport failures, missing
  telemetry, and a previous page's response never being attached to the next
  navigation.
- Collection parity across modes for validation, readiness, cookies, keywords,
  metrics/page-event/XHR flags and indexing-error propagation.
- Crawl-fence checks before click/right-click side effects, Action Rules,
  indexing and deferred history navigation.
- Browser request timeout/cancellation uncertainty, no overlapping commands on
  the same session, verified history restoration, and VDI release only after
  termination or an already-ended session is proven. An ambiguous termination
  withholds the slot rather than returning it to the pool.

These tests must use controlled local fixtures and existing test doubles. A
skipped Selenium integration test is not evidence that the corresponding
browser path passed.

## Browser navigation validation and certificate policy tests (2.3.4)

The 2.3.4 navigation-safety and transport-classification work requires
deterministic local coverage for:

- **Realistic CDP fixtures.** Main-document `Network.requestWillBeSent` events
  carry frame and loader identifiers; `Network.loadingFailed` carries
  `requestId` and no frame/loader fields. Cover request IDs differing from loader
  IDs, TLS certificate failures, DNS and connection failures, failed
  subresources, failed iframe documents, stale/unrelated events, redirect
  followed by certificate failure, genuine HTTP response followed by an
  unrelated subresource failure, missing performance logs and incomplete event
  correlation. At least one regression test must fail against the original
  classifier.
- **Navigation error documents.** Cover `Get()` returning no error and
  `CurrentURL()` returning the requested URL while `document.URL` is
  `chrome-error://chromewebdata/`; a legitimate page titled `Privacy error`;
  Firefox `about:neterror`/`about:certerror`; direct navigation, click
  navigation, right-click navigation and Action Rule navigation reaching an
  error document; a redirect leading to a certificate error; a failed child page
  not terminating unrelated eligible pages; error documents never reaching
  indexing; failed navigation preserving previously indexed content; disabled
  event/HTML/XHR collection still rejecting error documents; a failed or empty
  `document.URL` probe without confirmed HTTP telemetry rejecting the
  navigation fail-closed as `document_identity`; non-HTML download navigation
  rejecting a browser error document; robots.txt retrieval failures remaining
  non-fatal and not emitting page `navigation_failed` events; and
  quarantined/uncertain sessions receiving no additional WebDriver or CDP
  commands.
- **Document outcome and diagnostics.** Confirmed certificate failures report
  `transport_failure: tls`, `http_status_known: false` and bounded
  `transport_error`; genuine HTTP 401/403/404/429/500/503 remain known HTTP
  responses; missing telemetry is never inferred as HTTP 200, success or a
  specific transport failure; confirmed error documents with unknown cause are
  rejected without inventing a cause. Failed navigations without web objects
  retain `PageFailureError` diagnostics and emit bounded source-associated
  `navigation_failed` events containing `document_outcome`.
- **Certificate policy configuration.** `crawling_config.accept_insecure_certs`
  omitted, explicit `false` and explicit `true` must round-trip through
  `SourceConfig`, `CrawlingConfig`, database source structures, API source
  create/update/readback and CLI ingestion. Invalid values (`null`, strings,
  numbers, arrays, objects) must be rejected. A certificate-only crawling
  configuration is not empty.
- **Certificate browser capability and isolation.** Assert the standard
  `acceptInsecureCerts` session capability is constructed for Chrome, Chromium
  and Firefox, unsupported browsers produce a clear diagnostic, driver
  rejection is reported immediately, reset/reconnection preserves the policy,
  conflicting policies terminate/recreate the session, consecutive and
  concurrent sources on the same VDI do not leak acceptance, and a successful
  trusted-certificate collection works in both policy modes.
- **Real browser integration.** Use controlled local HTTPS/HTTP fixtures and an
  explicitly enabled CROWler-compatible VDI/Selenium endpoint for a locally
  trusted certificate, an untrusted self-signed certificate, an expired
  certificate, a redirect to a certificate error, genuine HTTP errors, an
  unreachable destination and a legitimate page with a failed subresource.
  With enforcement enabled, verify the error document is not indexed, the
  navigation fails with `transport_failure: tls`, and diagnostics identify the
  failure without browser-generated HTML/screenshot attribution. With
  acceptance enabled, verify the real target title/HTML is collected, HTTP
  status comes from actual response evidence, and a subsequent strict source on
  the same VDI still rejects the untrusted certificate. Test an officially
  matched browser/driver combination and record the browser, driver, VDI and
  Selenium versions. A skipped integration run is not a release pass.

## Concurrent pipeline status ownership tests (2.3.4)

The 2.3.4 pipeline status ownership fix requires deterministic local coverage
for:

- **Cached slot collision.** Reproduce the scheduler A complete / scheduler B
  acquire / scheduler A next-source sequence and verify each active attempt has
  an independent status object and exclusive ownership; the original cached
  index behaviour must fail the check.
- **Independent collection completion.** Overlap two collections against local
  fixtures with multiple eligible links; completing or failing collection A
  must not terminate collection B's workers or alter B's counters, and B must
  process every expected link.
- **Registry expansion and stability.** Retain a collection's status pointer
  while forcing registry growth; updates through the original pointer must
  appear in reports and active objects must not be copied or replaced.
- **Concurrent reporting.** Exercise concurrent allocation, updates,
  `logStatus()`, `pipelineStatusJSON()`, release and retention, including
  terminal-but-not-yet-finalized attempts. Reporting must never reset, cancel
  or overwrite active execution state.
- **Stale ownership and quarantine isolation.** Reuse a numerical pipeline ID
  after completion and apply delayed updates/releases from the old owner;
  verify the new attempt is unaffected. Verify quarantined attempts retain
  their original status object, remain visible in bounded reporting, and that
  status ID reuse does not release VDI pool quarantine.
- **Failure paths and repeated batches.** Cover VDI acquisition failure and
  timeout, superseded claims, context cancellation, browser startup/crawl
  failure, recovered panic and missing completion disposition. Exercise
  consecutive high-concurrency batches and verify bounded registry growth,
  unchanged scheduler/VDI concurrency limits and correct source/counter/metric
  association.

Unit and regression tests must remain hermetic: no external network access and
no dependency on optional JavaScript plugins or user-defined rulesets.


## JSON numerical precision tests (2.3.4)

Numerical compatibility tests must be table-driven and cover `0`, `-0`, `42`,
`-42`, `0.1`, `12.5`, `9007199254740991` through `9007199254740994`,
`-9007199254740993`, `18119920003820391`, `18119920003820392`,
`1000000000000000128`, `18446744073709549568`, `3399890918314978290`,
`1000000000000000100`, `9007199254740993e0`, `18119920003820391.0`,
`0.123456789012345678901`, `1e400`, `1e-400`, `0e9999999999`, `0e-20000`,
long fractional zero tokens, canceling scale/exponent representations,
PostgreSQL boundary scale/integral/zero-exponent values, an 18,000-digit token,
extremely large positive and negative exponents, leading-zero numeric strings,
quoted large identifiers, nested arrays/objects, typed Go integers and
`json.Number`, and invalid tokens. Every value converted to text must match the
exact original token; ordinary representable numbers must remain JSON numbers.
Integral acceptance must prove both exact binary64 equality and decimal
serialization equivalence. Safe canceling-exponent boundary values (including
negative and non-integral combinations) must remain JSON numbers through
runtime/plugin and scraper/API/event paths and must be emitted in canonical wire
spelling when their original integer coefficient exceeds the portable decoding
window so ordinary JSON decoding produces the correct mathematical value;
compatible long fraction and zero scale-boundary tokens must retain their
original spelling.

Integration and regression tests must cover complete `scraper.ExecuteRule`
execution, structured array scalar string preservation, rule and rule-group
post-processing, legacy raw JSON-in-string expansion, XHR decoding, WebObject
insertion and index association, actual PostgreSQL JSONB persistence and
readback (SQL mock alone is insufficient), attribute indexing of large
identifiers, collected-data API responses, distinct large identifiers
remaining distinct, plugin/Otto runtime boundaries (`params`, API plugin input,
`fetch().json()`, `runQuery`, `externalDBQuery`, nested `callPlugin`, KVStore
and VM exports), Event details precision across create/schedule/update/query,
existing Unicode/UTF-8/NUL cleanup and JSON repair, unregistered sensitive
paths, allowlisted sensitive-path plugins, concurrent independent-process
uploads, reserved-event update/delete/bulk authorization on SQLite and
PostgreSQL including literal-underscore lookalikes, and oversized event bodies
including trailing content.

## Concurrency follow-up and HTTP security hardening tests (2.3.4)

The 2.3.4 concurrency and API/Events hardening changes require deterministic
coverage for:

- **Visited-link synchronization.** Concurrent workers claiming and marking
  the same normalized links must produce exactly one successful admission,
  rollback must release in-flight claims without marking URLs visited, and
  map reads/writes must pass the Go race detector. Run the concurrency tests
  with `go test -race` and at least 100 iterations.
- **Metric lifecycle.** Releasing an attempt removes only its local GaugeVec
  series, delayed cleanup for an old attempt must not delete series belonging
  to a newer active attempt with reused `(pipeline_id, source)` labels, last
  active release deletes the engine's Pushgateway group, pushes use the
  `engine_id` grouping label, and metrics network I/O never blocks status
  acquisition.
- **Sensitive paths and HTTP boundaries.** Test unregistered `/.env`,
  `/v1/.env`, `/v1/api/.env` and `/v1/event/.env` plus
  encoded/normalized/dot-segment variants across HTTP methods, docs/console
  settings and `api.return_404`; all must return generic 404 before protected
  middleware runs. Separately prove that explicitly configured, enabled and
  allowlisted API plugins can register exact synthetic sensitive-looking
  endpoints and remain subject to authentication, authorization, CIDR,
  rate-limit, method and recovery middleware; unknown paths stay 404, and
  health/readiness descendants return 404 while trailing-slash aliases remain
  valid. Test 405 method guards and `Allow` headers, bounded bodies, event list
  pagination default/maximum, deprecated GET mutation headers, CORS preflight
  ordering, rate-limiter retention bounds, WebSocket origin rejection and
  generic 5xx error redaction.
- **Authentication and authorization.** Test startup rejection of missing,
  short or placeholder signing secrets, disabled-auth compatibility, HS256
  algorithm enforcement, mandatory claims, issuer/audience matching, expiry
  and issued-at bounds, revocation fail-closed behavior with missing or
  unavailable storage, current-account/grant reloads, administrative role
  requirements for console/configuration routes, source-status owner/admin
  scoping, Events `events:*`/`events:agent:run` scopes and reserved
  control-plane event restrictions. Reserved-event coverage must include updates
  authorized against both existing and submitted event types, deletion of
  existing reserved events, atomic mixed bulk removal, internal generation
  remaining functional, and oversized event bodies with trailing content
  consistently returning HTTP 413.
- **Uploads.** Test valid uploads, oversize 413 responses, extension and
  hidden/traversal filename rejection, invalid ruleset/plugin/agent content,
  symlink and destination collision safeguards, concurrent upload collision
  across independent processes, atomic no-replace installation (including
  fail-safe behavior when hard links are unavailable), rollback on
  registration/announcement failure, and absence of full file content from
  announcement events.
- **Validation tooling.** Run targeted tests and race tests, `go vet`,
  `go test ./...`, `govulncheck ./...`, a static security analyzer such as
  `gosec`, and a local dynamic HTTP security assessment against disposable
  service instances. Record unavailable tools or environment constraints
  explicitly rather than treating skipped checks as passes.


## Plugin parameter isolation and diagnostic logging tests (2.3.4)

Plugin security regression tests must exercise the real scraping
post-processing/plugin pipeline and cover:

- **Collected-data isolation.** Assert that collected strings containing
  apostrophes, double quotes, backslashes, `{{key}}` and `${ENV_VAR}`
  references, nested objects, arrays, scalar/object/mixed-case XHR values and
  collected fields named `plugin_name`, `parameters` and `json_data` remain
  literal data inside `json_data` or the `xhr` slice and never trigger
  automatic interpolation. Direct `scraperRuntimeAdapter.paramsWithPageInfo`
  tests must pin map/slice encapsulation and case-insensitive XHR separation.
- **Explicit interpolation compatibility.** Verify KVStore and environment
  references, surrounding whitespace, missing references, apostrophe-bearing
  KVStore keys, single-pass non-recursive resolution, ordinary strings, nested
  JSON/XHR preservation and valid JSON-document plugin results through the
  actual plugin pipeline. KVStore lookup/error compatibility for
  apostrophe-bearing keys must be covered directly.
- **Diagnostic log hardening.** Capture logs at debug levels including the
  maximum supported level and verify that synthetic KVStore/environment
  secrets, direct parameter values, complete `json_data`, `xhr`, source
  metadata and nested strings are absent while useful counts and safely escaped
  names remain. Verify newline, carriage return, tab and terminal control
  characters cannot forge log records in modified plugin, custom-action,
  rule-call and scraper-failure diagnostics, verify values delivered to plugins
  remain unmodified, restore global debug/log state, and check debug-level
  filtering. Existing JSON numerical precision tests must continue passing
  unchanged.

## KVStore diagnostic quoting tests (2.3.4)

Table-driven KVStore regression tests must cover keys, context identifiers and
source identifiers containing ordinary strings, single and double quotes,
backslashes, newlines and control characters, Unicode characters, JSON-like
strings and combinations of those values. Coverage must exercise the
`getProperties`, `Get`, `GetBySource`, `GetWithCtx` and `Delete` diagnostic
paths, verifying:

- valid keys can still be stored and retrieved unchanged through every read
  path;
- missing-key diagnostics use consistent Go `%q` quoting for context and
  source forms, contain no raw newline or control characters, and retain
  `KVSErrorIsKeyNotFound` classification;
- JSON round-trip fidelity and existing numerical precision regression tests
  remain unchanged.

Do not fix diagnostic quoting by altering JSON serialization, removing
apostrophes from stored values, changing key/context/source normalization or
suppressing CodeQL findings.
