# Outbox flow (background jobs of the Core API)

`internal/platform/outbox/outbox.go`. Work that must follow a database change (validate an
upload, delete a stored file, tell the search index) is written as a row in `outbox_jobs` in
the same transaction as the change, then run by this worker. A job can therefore never be lost,
even if the process crashes right after the commit. Table: [outbox_jobs](../database.md#outbox_jobs).
Index of all flows: [README.md](README.md).

| Job kind | Payload | Queued by | Handler |
|---|---|---|---|
| `document.validate_upload` | `{document_id}` | complete upload (flow 19) | `ValidateUpload` (flow 20) |
| `document.delete_object` | `{storage_key}` | failed check, delete, sweep (flows 20, 25, 26) | `DeleteObject` (flow 25) |
| `document.sync_search_index` | `{document_id}` | ready, rename, share, delete (flows 20, 24, 25) | `SyncSearchIndex` (flow 38) |

Handlers are registered in `api/cmd/api/main.go` (`worker.Handle`).

### 27. Outbox worker

One goroutine in the API process; several workers can share the table safely. Jobs are leased,
not held in a transaction, so no database connection is held while a handler runs.

```mermaid
sequenceDiagram
    autonumber
    participant W as Worker
    participant PG as Postgres
    participant H as Handler (validate_upload / delete_object / sync_search_index)

    loop until shutdown — poll every second, immediately again after a job
        W->>PG: claim in one statement: UPDATE job SET locked_until = now + 5 min, lease_token = new UUID, attempts + 1 WHERE id = (oldest due job of my kinds, not leased or lease expired, FOR UPDATE SKIP LOCKED) RETURNING
        Note right of PG: Committed at once. No connection is held from here on.
        alt no job
            W->>W: sleep 1 s
        else job leased
            par handler, cancelled after 2 min
                W->>H: run handler(payload)
            and heartbeat every 100 s
                W->>PG: UPDATE locked_until = now + 5 min WHERE id AND lease_token
                Note right of PG: 0 rows means the lease was lost: cancel the handler.
            end
            alt success
                W->>PG: DELETE job WHERE id AND lease_token
            else error and attempts < 10
                W->>PG: last_error, run_after = now + backoff (2^attempts s, half of it random, max 1 h), clear lease — WHERE id AND lease_token
            else error and attempts reached 10
                W->>PG: dead_at = now, clear lease — WHERE id AND lease_token
            end
            Note over W,PG: Every finishing statement checks lease_token (fencing). A worker whose lease expired and was taken over changes nothing.
        end
    end
    Note over W,PG: If a worker dies mid-job, nobody renews its lease. After 5 minutes the lease expires and another worker claims the job (at-least-once, so handlers are idempotent).
```

A dead job (`dead_at` set) waits for a human: fix the cause, then clear `dead_at` and
`attempts` to run it again.
