# Environment variables used to customize the CROWler Docker Images

**DOCKER_POSTGRES_DB_HOST** (default value: localhost) - The hostname of the
PostgreSQL server to use for the CROWler.

**DOCKER_POSTGRES_DB_PORT** (default value: 5432) - The port of the PostgreSQL
server to use for the CROWler.

**DOCKER_POSTGRES_DB_NAME** (default value: SitesIndex) - The name of the database
to use for the CROWler.

**DOCKER_POSTGRES_USER** (default value: postgres) - The username to use to admin
to the database.

**DOCKER_POSTGRES_PASSWORD** (default value: postgres) - The password to use to
connect to the database.

**DOCKER_CROWLER_DB_USER** (default value: crowler) - The username to use to
connect to the database with read/write/exec permissions only. This is the
username the CROWler will use to connect to the database.

**DOCKER_CROWLER_DB_PASSWORD** (default value: changeme) - The password to use to
connect to the database with read/write/exec permissions only. This is the
password the CROWler will use to connect to the database.

**CROWLER_DB_TUNING** (default value: `on`) - Controls the PostgreSQL tuning
performed by `pkg/database/postgresql-setup.sh`. `on` and `cluster` apply the
seven historical settings through `ALTER SYSTEM` and reload the server; this is
the dedicated CROWler database container path and keeps the previous
optimizations. `local` applies only `work_mem`, `maintenance_work_mem` and
`effective_cache_size` to the CROWler database through `ALTER DATABASE`, for a
CROWler-only database on a shared cluster. `off` performs no tuning. The other
four historical settings (`shared_buffers`, `autovacuum_work_mem`,
`max_wal_size`, `max_connections`) are PostgreSQL cluster-wide settings and
cannot be applied per database. Any value other than `on`, `cluster`, `local`
or `off` is rejected before `psql` runs.

**CROWLER_DB_REUSE_EXISTING_ROLE** (default value: `no`) - Shared modes
(`local` and `off`) only. When the runtime role already exists but does not yet
own the CROWler schema, refuse it by default rather than changing its password
or grants. Set this to `yes` only for a pre-provisioned, dedicated role whose
credentials you do not want the bootstrap to rotate. A role that already owns
the CROWler schema in the target database is reused automatically. Values are
`yes` or `no`; anything else is rejected before `psql` runs.

**CROWLER_DB_ROTATE_ROLE_PASSWORD** (default value: `no`) - Shared modes only.
Explicitly authorise the bootstrap to change an existing runtime role's
password. Without this option, shared mode never rotates an existing role's
credentials. Dedicated mode keeps its historical password-management behaviour.

**DOCKER_CROWLER_API_PORT** (default value: 8081) - The port the API will
listen on.

**DOCKER_SEARCH_API_PORT** (default value: 8080) - The port the Search API will
listen on.

**DOCKER_SELENIUM_IMAGE**
(default value: selenium/standalone-chromium:4.27.0-20241223) - This is for the
Selenium version to use in the VDI. Current version is 4.27.0 and the date is
the date you'll build the VDI image expressed as `yyyymmdd` (y = year, m =
month number, d = day number).

**DOCKER_DEFAULT_PLATFORM** (default value: linux/amd64) - The platform to use
to build the CROWler Docker images. This is useful if you are building the
CROWler on an architecture that is not `x86_64`.

For example:

```bash
DOCKER_DB_HOST='crowler-db'
DOCKER_POSTGRES_PASSWORD='your_postgres_password'
DOCKER_CROWLER_DB_USER='crowler'
DOCKER_CROWLER_DB_PASSWORD='your_crowler_password'

DOCKER_SELENIUM_IMAGE="selenium/standalone-chromium:4.27.0-20241223"

DOCKER_DEFAULT_PLATFORM="linux/arm64"
```

## Email connector deployment placeholders

Generated Compose files pass the following non-secret email connector metadata
through to each CROWler engine. Empty values leave email connector deployment
configuration unset; source configuration remains authoritative.

- `CROWLER_MAIL_CONNECTOR_HOST`, `CROWLER_MAIL_CONNECTOR_PORT`, and
  `CROWLER_MAIL_CONNECTOR_USERNAME` identify the remote connector endpoint and
  login identity without embedding authentication material.
- `CROWLER_MAIL_CREDENTIAL_REF` names an entry in the configured external secret
  mechanism. Set this to a secret reference, never to a password, access token,
  or client secret.
- `CROWLER_MAIL_PROVIDER_ACCOUNT_ID`, `CROWLER_MAIL_PROVIDER_PROJECT_ID`,
  `CROWLER_MAIL_PROVIDER_TENANT_ID`, `CROWLER_MAIL_PROVIDER_CLIENT_ID`, and
  `CROWLER_MAIL_PROVIDER_SUBSCRIPTION_ID` carry non-secret provider identifiers.
- `CROWLER_MAIL_LISTENER_ENABLED`, `CROWLER_MAIL_LISTENER_BUFFER_SIZE`,
  `CROWLER_MAIL_LISTENER_COALESCE_WINDOW`,
  `CROWLER_MAIL_LISTENER_RECONNECT_BACKOFF`,
  `CROWLER_MAIL_LISTENER_MAX_RECONNECT_BACKOFF`, and
  `CROWLER_MAIL_LISTENER_IDLE_REISSUE_INTERVAL` mirror the listener defaults in
  the mail source configuration.

The deployment generators intentionally do not expose variables for passwords,
OAuth access tokens, or client secrets. Those values must be resolved at runtime
through `CROWLER_MAIL_CREDENTIAL_REF`.
