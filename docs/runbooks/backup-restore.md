# Backup, restore drill and recovery

Tools: `make backup`, `make restore-drill` (`scripts/backup.sh`, `scripts/restore-drill.sh`).
Flow: [73](../flows/operations.md#73-backup-and-restore-drill). Deep dive:
[postgres.md](../learnings/infrastructure/postgres.md).

## What is backed up, and why only that

| Store | Backed up | Why |
|---|---|---|
| Postgres | yes, `pg_dump --format=custom` | the source of truth: users, documents, conversations, usage, audit |
| object storage (original files) | yes, `aws s3 sync` | cannot be recreated |
| Qdrant | no | derived: `make rag-reindex` rebuilds it from Postgres and the files |
| Redis | no | rate limits and caches rebuild themselves; revoked sessions expire within the refresh TTL; the ingest stream is refilled by the next sync |

Backing up derived data costs space and gives a second copy that can disagree with the source.

## Take a backup

```bash
make backup                      # → backups/<UTC time>/{postgres.dump, objects/, MANIFEST.sha256}
```

`pg_dump` reads one consistent snapshot while the API keeps running. Files are copied after the
dump, so every document the dump calls ready has its file. `backups/` is git-ignored: it holds
real data; in production it goes to another account or region, encrypted.

## Test it: the restore drill

```bash
make restore-drill               # new backup, then restore and check
make restore-drill ARGS=backups/20261207T011309Z   # an existing backup
```

The drill checks the manifest (no file changed in storage), restores into a scratch database
`enclave_restore_drill`, compares the schema version and row counts with the live database,
checks that every ready document's file is in the backup, prints how long the restore took, and
drops the scratch database. The live database is only read. Measured locally: 125 documents,
1.4 MB backup, database restored in about 1 s.

Run it on a schedule. A backup nobody has restored is not known to work.

## Recover after data loss (local)

1. Stop the services that write: `make down` is not needed; stop `run-api`, the gateway, the RAG
   worker and the agent.
2. Restore the database (this **replaces** it):

   ```bash
   docker compose exec -T postgres dropdb -U enclave enclave
   docker compose exec -T postgres createdb -U enclave enclave
   docker compose exec -T postgres pg_restore -U enclave -d enclave --no-owner < backups/<time>/postgres.dump
   ```

3. Restore the files: `aws --endpoint-url http://localhost:9000 s3 sync backups/<time>/objects s3://enclave-documents`.
4. Rebuild the search index: start the services, then `make rag-reindex`.
5. Everyone logs in again only if Redis was lost too (revocations are gone, sessions are not).

What is lost: everything written after the backup (the **RPO** is the time between backups).
Production narrows it with continuous archiving (WAL shipping, point-in-time recovery, e.g. RDS
automated backups) instead of nightly dumps.
