# Dead jobs: work that ran out of retries

Alerts: `OutboxJobsDead` (Core API background work), `IngestDeadLetters` (document indexing).
Tool: `make dead-jobs ARGS="..."` (`scripts/deadjobs`). Flow:
[75](../flows/operations.md#75-dead-jobs-requeued).

Both queues retry on their own with backoff: the outbox 10 times (up to an hour apart), the
ingestion worker 5 deliveries. Work that still fails stops and waits for a human, because
retrying forever hides the problem and wastes resources. A dead job is a **symptom**: find the
cause first, or the requeued job dies again.

## 1. See what is dead

```bash
make dead-jobs ARGS=list
```

Outbox kinds: `document.validate_upload`, `document.delete_object`,
`document.sync_search_index`, `audit.record`. The `LAST ERROR` column is the handler's error.
Ingest entries carry the document ID and the worker's error.

## 2. Find the cause

| Symptom | Likely cause | Check |
|---|---|---|
| every job of one kind dead at the same time | a dependency was down (object storage, Redis, Postgres) | `make ps`; Grafana "Enclave"; the API logs around `DEAD AT` |
| `document.delete_object` dead | object storage unreachable or credentials changed | `curl localhost:9000/health` |
| `audit.record` dead | the event refers to a workspace deleted meanwhile (FK error) | the error text; such a job can be dropped |
| ingest: parse error | the file is corrupt or a format the parser does not handle | open the document in the UI; it shows `failed` |
| ingest: gateway error | the embedding model was down for longer than the retries | `ollama ps`, the gateway logs |
| ingest: budget exceeded | the workspace is over its monthly budget and embeddings are paid | AI settings of that workspace (ADR 0014) |

Traces: every job keeps the trace of the request that queued it, so Jaeger shows the original
request and each failed attempt (search by the service `api`, operation `outbox ...`).

## 3. Fix, then requeue

```bash
make dead-jobs ARGS="requeue-outbox 346"   # one job
make dead-jobs ARGS="requeue-outbox all"   # after fixing a shared cause
make dead-jobs ARGS="requeue-ingest all"   # documents back on the ingestion stream
```

A requeued outbox job starts again from attempt 1. Handlers are idempotent (the outbox delivers
at least once), so running a job that half-succeeded before is safe.

Drop a job only when its work no longer makes sense (its document or workspace is gone):

```bash
make dead-jobs ARGS="drop-outbox 346"
```

## 4. Confirm

- `make dead-jobs ARGS=list` is empty, and the alert resolves within a few minutes
  (`outbox_jobs_dead`, `rag_ingest_dead_letters` back to 0).
- For ingestion: the document shows `indexed` in the UI.
