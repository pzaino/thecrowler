#!/bin/bash
set -e

export PGPASSWORD="$POSTGRES_PASSWORD"

# Tuning modes:
#   on / cluster  dedicated CROWler PostgreSQL container (default): apply the
#                 seven historical cluster settings;
#   local        apply only settings PostgreSQL accepts per database
#                 (work_mem, maintenance_work_mem, effective_cache_size);
#   off          do not tune the server at all (shared cluster).
# An invalid value is a hard error rather than an accidental tuning request.
CROWLER_DB_TUNING="$(printf '%s' "${CROWLER_DB_TUNING:-on}" | tr '[:upper:]' '[:lower:]')"
case "$CROWLER_DB_TUNING" in
    on|cluster) CROWLER_DB_TUNING="cluster" ;;
    local) ;;
    off) ;;
    *)
        echo "Invalid CROWLER_DB_TUNING='${CROWLER_DB_TUNING}': expected 'on', 'cluster', 'local' or 'off'" >&2
        exit 2
        ;;
esac

# Existing shared roles are not proof of CROWler ownership. By default a
# shared-mode install refuses an existing role that is not already the owner of
# the CROWler schema. Reuse and rotation are explicit operator decisions.
normalize_yes_no() {
    local name="$1" value="$2"
    value="$(printf '%s' "${value:-no}" | tr '[:upper:]' '[:lower:]')"
    case "$value" in
        yes) printf 'true' ;;
        no) printf 'false' ;;
        *)
            echo "Invalid ${name}='${value}': expected 'yes' or 'no'" >&2
            exit 2
            ;;
    esac
}
CROWLER_DB_REUSE_EXISTING_ROLE="$(normalize_yes_no CROWLER_DB_REUSE_EXISTING_ROLE "${CROWLER_DB_REUSE_EXISTING_ROLE:-no}")"
CROWLER_DB_ROTATE_ROLE_PASSWORD="$(normalize_yes_no CROWLER_DB_ROTATE_ROLE_PASSWORD "${CROWLER_DB_ROTATE_ROLE_PASSWORD:-no}")"

# Non-cluster modes still install the schema, role and grants, but they must
# not reuse an administrative role. Reject ambiguous target identities before
# psql can mutate anything. Dedicated mode keeps its historical permissive
# inputs.
if [ "$CROWLER_DB_TUNING" != "cluster" ]; then
    case "${POSTGRES_DB:-}" in
        ""|postgres|template0|template1)
            echo "Non-cluster mode requires an explicit CROWler database name (POSTGRES_DB); got '${POSTGRES_DB:-}'" >&2
            exit 2
            ;;
    esac
    if ! [[ "${CROWLER_DB_USER:-}" =~ ^[A-Za-z_][A-Za-z0-9_]{0,62}$ ]]; then
        echo "Non-cluster mode requires a safe, explicit runtime role name (CROWLER_DB_USER)" >&2
        exit 2
    fi
    if [ "${CROWLER_DB_USER}" = "postgres" ] || [ "${CROWLER_DB_USER}" = "${POSTGRES_USER:-}" ]; then
        echo "Non-cluster mode requires a runtime role distinct from the administrative POSTGRES_USER" >&2
        exit 2
    fi
    if [ -z "${CROWLER_DB_PASSWORD:-}" ]; then
        echo "Non-cluster mode requires CROWLER_DB_PASSWORD for the runtime role" >&2
        exit 2
    fi
fi

if [ -z "${CROWLER_DB_MAX_WAL_SIZE:-}" ]; then
    CROWLER_DB_MAX_WAL_SIZE="1GB"
fi
if [ -z "${CROWLER_DB_SHARED_BUFFERS:-}" ]; then
    CROWLER_DB_SHARED_BUFFERS="128MB"
fi
if [ -z "${CROWLER_DB_WORK_MEM:-}" ]; then
    CROWLER_DB_WORK_MEM="4MB"
fi
if [ -z "${CROWLER_DB_MAINTENANCE_WORK_MEM:-}" ]; then
    CROWLER_DB_MAINTENANCE_WORK_MEM="64MB"
fi
if [ -z "${CROWLER_DB_EFFECTIVE_CACHE_SIZE:-}" ]; then
    CROWLER_DB_EFFECTIVE_CACHE_SIZE="4GB"
fi
if [ -z "${CROWLER_DB_AUTOVACUUM_WORK_MEM:-}" ]; then
    CROWLER_DB_AUTOVACUUM_WORK_MEM="-1"
fi
if [ -z "${CROWLER_DB_MAX_CONNECTIONS:-}" ]; then
    CROWLER_DB_MAX_CONNECTIONS="100"
fi

PSQL_BASE_ARGS=(
     -v ON_ERROR_STOP=1
     --username "$POSTGRES_USER"
     --dbname "$POSTGRES_DB"
     -v POSTGRES_DB="$POSTGRES_DB"
     -v CROWLER_DB_USER="$CROWLER_DB_USER"
     -v CROWLER_DB_PASSWORD="$CROWLER_DB_PASSWORD"
     -v DB_TUNING="$CROWLER_DB_TUNING"
     -v DB_REUSE_EXISTING_ROLE="$CROWLER_DB_REUSE_EXISTING_ROLE"
     -v DB_ROTATE_ROLE_PASSWORD="$CROWLER_DB_ROTATE_ROLE_PASSWORD"
     -v DB_SHARED_BUFFERS="$CROWLER_DB_SHARED_BUFFERS"
     -v DB_WORK_MEM="$CROWLER_DB_WORK_MEM"
     -v DB_MAINTENANCE_WORK_MEM="$CROWLER_DB_MAINTENANCE_WORK_MEM"
     -v DB_EFFECTIVE_CACHE_SIZE="$CROWLER_DB_EFFECTIVE_CACHE_SIZE"
     -v DB_AUTOVACUUM_WORK_MEM="$CROWLER_DB_AUTOVACUUM_WORK_MEM"
     -v DB_MAX_WAL_SIZE="$CROWLER_DB_MAX_WAL_SIZE"
     -v DB_MAX_CONNECTIONS="$CROWLER_DB_MAX_CONNECTIONS"
)

# Read extra arguments from CROWLER_DB_EXTRA_ARGS environment variable
# This allow users to pass extra arguments to psql initialization command if needed
PSQL_EXTRA_ARGS=()
if [ -n "${CROWLER_DB_EXTRA_ARGS:-}" ]; then
    read -r -a PSQL_EXTRA_ARGS <<< "$CROWLER_DB_EXTRA_ARGS"
fi

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

psql \
    "${PSQL_BASE_ARGS[@]}" \
    "${PSQL_EXTRA_ARGS[@]}" \
    -f "${SCRIPT_DIR}/postgresql-setup.pgsql"

exit $?
