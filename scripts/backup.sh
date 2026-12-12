#!/usr/bin/env bash
# Back up what Enclave cannot rebuild: the Postgres database and the original document files.
#
# Not backed up, on purpose: Qdrant (rebuilt from Postgres and the files with
# `make rag-reindex`), Redis (rate limits, caches, revoked sessions that expire, and the ingest
# stream, which the Core API refills on the next sync). See docs/runbooks/backup-restore.md.
#
# Usage: scripts/backup.sh [directory]   (default backups/<UTC timestamp>)
set -euo pipefail

cd "$(dirname "$0")/.."
COMPOSE="${COMPOSE:-docker compose}"
POSTGRES_USER="${POSTGRES_USER:-enclave}"
POSTGRES_DB="${POSTGRES_DB:-enclave}"
BUCKET="${OBJECTSTORE_BUCKET:-enclave-documents}"

dir="${1:-backups/$(date -u +%Y%m%dT%H%M%SZ)}"
mkdir -p "$dir/objects"
dir="$(cd "$dir" && pwd)"

# Custom format: compressed, and pg_restore can restore it in parallel or pick tables.
# pg_dump reads one consistent snapshot, so the dump is consistent while the API keeps writing.
echo "postgres → $dir/postgres.dump"
$COMPOSE exec -T postgres pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" --format=custom >"$dir/postgres.dump"

# Files after the database: a file uploaded in between is in the bucket but not in the dump
# (harmless, cleaned as abandoned), never the reverse for documents that were ready before.
echo "objects  → $dir/objects"
$COMPOSE run --rm --no-deps -v "$dir/objects:/backup" --entrypoint aws objectstore-init \
  --endpoint-url http://objectstore:9000 s3 sync "s3://$BUCKET" /backup --only-show-errors

# A manifest lets a restore check that nothing was lost or corrupted in storage.
(cd "$dir" && find . -type f ! -name MANIFEST.sha256 -print0 | sort -z | xargs -0 shasum -a 256 >MANIFEST.sha256)
echo "backup done: $(du -sh "$dir" | cut -f1) in $dir"
