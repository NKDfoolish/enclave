#!/usr/bin/env bash
# Restore drill: take a backup, restore it into a scratch database, check it, and time it.
# The live database is only read; the drill database is dropped at the end.
#
# A backup that has never been restored is a hope, not a backup. Run this regularly; the time it
# prints is the database part of the recovery time (RTO).
#
# Usage: scripts/restore-drill.sh [existing backup directory]
set -euo pipefail

cd "$(dirname "$0")/.."
COMPOSE="${COMPOSE:-docker compose}"
POSTGRES_USER="${POSTGRES_USER:-enclave}"
POSTGRES_DB="${POSTGRES_DB:-enclave}"
DRILL_DB="enclave_restore_drill"

psql_in() { # psql_in <database> <sql>: one value, no headers
  $COMPOSE exec -T postgres psql -U "$POSTGRES_USER" -d "$1" -XAtq -v ON_ERROR_STOP=1 -c "$2"
}

dir="${1:-}"
if [[ -z "$dir" ]]; then
  dir="backups/drill-$(date -u +%Y%m%dT%H%M%SZ)"
  ./scripts/backup.sh "$dir"
fi

echo "verifying the manifest"
(cd "$dir" && shasum -a 256 --check --quiet MANIFEST.sha256)

started=$(date +%s)
psql_in postgres "DROP DATABASE IF EXISTS $DRILL_DB"
psql_in postgres "CREATE DATABASE $DRILL_DB"
trap 'psql_in postgres "DROP DATABASE IF EXISTS $DRILL_DB" >/dev/null' EXIT
# --no-owner: the drill may run as another role than the one that owned the objects.
$COMPOSE exec -T postgres pg_restore -U "$POSTGRES_USER" -d "$DRILL_DB" --no-owner --exit-on-error <"$dir/postgres.dump"
restore_seconds=$(($(date +%s) - started))

failed=0
check() { # check <description> <condition as 0/1>
  if [[ "$2" == 1 ]]; then echo "  ok    $1"; else echo "  FAIL  $1"; failed=1; fi
}

echo "checking the restored database"
live_version=$(psql_in "$POSTGRES_DB" "SELECT max(version_id) FROM goose_db_version")
drill_version=$(psql_in "$DRILL_DB" "SELECT max(version_id) FROM goose_db_version")
check "schema version $drill_version (live $live_version)" "$([[ $drill_version == "$live_version" ]] && echo 1 || echo 0)"

for table in users workspaces memberships documents conversation_messages llm_usage audit_events; do
  live=$(psql_in "$POSTGRES_DB" "SELECT count(*) FROM $table")
  drill=$(psql_in "$DRILL_DB" "SELECT count(*) FROM $table")
  # The live database may have grown since the backup; it never shrinks in a drill.
  check "$table: $drill rows (live $live)" "$([[ $drill -le $live && $drill -gt 0 || $live -eq 0 ]] && echo 1 || echo 0)"
done

missing=0
while IFS= read -r key; do
  [[ -f "$dir/objects/$key" ]] || { echo "    missing file for $key"; missing=$((missing + 1)); }
done < <(psql_in "$DRILL_DB" "SELECT storage_key FROM documents WHERE status = 'ready'")
ready=$(psql_in "$DRILL_DB" "SELECT count(*) FROM documents WHERE status = 'ready'")
check "files of all $ready ready documents present ($missing missing)" "$([[ $missing -eq 0 ]] && echo 1 || echo 0)"

echo "database restored in ${restore_seconds}s from $(du -h "$dir/postgres.dump" | cut -f1)"
if [[ $failed -ne 0 ]]; then
  echo "RESTORE DRILL FAILED" >&2
  exit 1
fi
echo "restore drill passed"
