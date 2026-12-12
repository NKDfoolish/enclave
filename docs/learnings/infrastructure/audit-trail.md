# Audit trails: recording who changed what, without losing or faking a record

Decision: [ADR 0015](../../adr/0015-audit-trail.md). Flow:
[72](../../flows/operations.md#72-audit-trail). Builds on the transactional outbox
([postgres.md](postgres.md)).

## 1. What it is

An audit trail answers *who did what, to what, when* after the fact: "who shared the price list
with clients?", "who allowed NVIDIA?". It differs from logs (for operators, short-lived, any
format) and from metrics (counts, no identities). Three properties make it trustworthy:

1. **Complete**: every audited change has a record.
2. **Accurate**: no record of a change that did not happen.
3. **Immutable**: records cannot be edited afterwards.

## 2. How it works inside

### 2.1 The dual-write problem

Writing the change and the record are two writes. If they go to two places (the database and a
log, or two services), a crash between them breaks property 1 or 2. Writing both **in one
database transaction** makes them atomic: both commit, or neither.

### 2.2 Why through the outbox here

Inserting into `audit_events` from every context's transaction would be atomic, but every
context would then write a table it does not own. The outbox keeps atomicity *and* ownership:

```
BEGIN
  UPDATE memberships SET role = 'client' ...        -- the change (workspace context)
  INSERT INTO outbox_jobs (kind 'audit.record', ...) -- the intent to record it
COMMIT
...a second later, the worker...
  INSERT INTO audit_events ... ON CONFLICT (id) DO NOTHING   -- audit context
```

The price is **eventual consistency**: the record exists about a second after the change. The
job cannot be lost (it committed with the change) and is retried until it succeeds or goes dead
(alerted).

### 2.3 Idempotency by a client-generated ID

The outbox delivers **at least once**: a worker can insert the row and crash before deleting the
job, and another worker runs it again. The event ID is created *before* the job is enqueued, so
the second insert hits the primary key and does nothing. Generating IDs at the source is the
standard way to make retried writes safe (idempotency keys in payment APIs work the same way).

### 2.4 Append-only in the database

```sql
CREATE TRIGGER audit_events_no_update BEFORE UPDATE ON audit_events
  FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();   -- RAISE EXCEPTION
```

A trigger is checked by Postgres itself, whatever code runs. `DELETE` is left possible so a
deleted workspace takes its trail with it (`ON DELETE CASCADE`). Real tamper resistance needs
more: a database role for the API with `INSERT, SELECT` only on the table, a copy outside the
database (S3 Object Lock, a SIEM), or a **hash chain** where each row stores the hash of the
previous one, so a removed row breaks the chain.

### 2.5 Keyset pagination

`OFFSET 1000` reads and throws away 1000 rows, and a page shifts when new events arrive.
Keyset pagination remembers the last row of the page and asks for rows *before* it:
`WHERE (occurred_at, id) < ($t, $id) ORDER BY occurred_at DESC, id DESC`. The row comparison
uses the index `(workspace_id, occurred_at DESC, id DESC)` directly, every page costs the same,
and `id` breaks ties between events of the same microsecond. Asking for `limit + 1` rows tells
whether a next page exists without a `count(*)`.

### 2.6 What to put in a record

The actor, the action as a stable name, the target, the time, and **small** facts needed to
understand the change (old and new visibility). Not the content: the trail is read by admins
and kept for years, so document text, questions or tokens there would be a leak with a long
life.

## 3. How Enclave uses it

| Piece | Code |
|---|---|
| event, action names, job | `api/internal/auditlog` |
| writers | `workspace` (roles, members, invitations, AI settings), `document` (update, delete), `mcpaccess` (personal tokens), `agent` (approvals): `app` builds the job, `infra` enqueues it in the transaction |
| table and trigger | `migrations/00013_audit_events.sql` |
| handler, listing | `api/internal/audit/app`, `infra`, `transport` (`GET .../audit-events`) |
| UI | admin panel, "Audit log", with "Older events" |

## 4. Other features (not used yet)

- Logins and failed logins (security events), with IP and user agent.
- Export for compliance (CSV, or streaming to a SIEM).
- Retention: keep N years, then delete or archive by partition (`PARTITION BY RANGE
  (occurred_at)` makes dropping a month instant).
- Filtering by action, actor or target in the API.

## 5. Alternatives

| Option | Why not here |
|---|---|
| Direct insert in each context's transaction | every context writes a table it does not own |
| Application logs | not queryable per tenant, may describe rolled-back changes |
| Triggers on audited tables (CDC) | do not know the acting user; the API uses one database role |
| Event sourcing (the log *is* the state) | a different architecture for the whole system |

## 6. Looking inside

```sql
SELECT occurred_at, action, actor_id, target_type, target_id, details
FROM audit_events WHERE workspace_id = '...' ORDER BY occurred_at DESC LIMIT 20;

SELECT kind, count(*), max(attempts) FROM outbox_jobs WHERE kind = 'audit.record' GROUP BY 1;
```

## 7. Pitfalls

- **Recording before checking**: build the event after the permission check, so refused
  attempts do not appear as changes (the test checks a refused role change leaves nothing).
- **Recording outside the transaction**: a crash leaves a change without a record.
- **Timestamps from several clocks**: `occurred_at` comes from the API host; with several
  hosts, order within a second can differ from commit order.
- **Personal data in details**: e-mail addresses of invitees are there on purpose (they are the
  target); keep everything else to IDs.

## 8. Questions to test yourself

1. What breaks if the audit row is written after the transaction commits, in a second step?
2. Why is the event ID generated before the job is enqueued, not by the database?
3. What can the trigger not protect against, and what would?
4. Why does keyset pagination stay correct while new events arrive, and OFFSET not?
5. Why might a member see their role change take effect before it appears in the audit log?
