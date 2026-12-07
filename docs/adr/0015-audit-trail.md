# ADR 0015: An append-only audit trail, written through the outbox

- Status: accepted
- Date: 2026-12-07

## Context

Enclave changes who can read what: roles, invitations, AI settings (which providers see the
content, the budget), document visibility, MCP tokens, agent approvals. Until now the only trace
was the current state (`updated_by` on AI settings, `decided_by` on approvals). An admin could
not answer "who made this document visible to clients, and when?" or "who allowed NVIDIA?".

## Decision

1. **One table, `audit_events`** (migration 00013), owned by a new Core API context `audit`:
   id, workspace, actor, action (`member.role_changed`, `document.updated`, ...), target type
   and id, small `details` (roles, visibilities, provider lists; never document text,
   questions or secrets), `occurred_at`.
2. **Written through the transactional outbox.** The context that makes a change builds an
   `auditlog.Event` and enqueues an `audit.record` job **in the same transaction** as the change.
   The `audit` context's handler inserts the row. So:
   - a change without its record (or a record of a change that rolled back) cannot happen;
   - no context writes another's table: `audit` stays the only writer of `audit_events`;
   - the record appears after the worker's next poll (about a second), not instantly.
3. **Idempotent**: the event ID is generated when the job is enqueued; `INSERT ... ON CONFLICT
   (id) DO NOTHING` turns a retried job into one row.
4. **Append-only**: a trigger refuses every `UPDATE`. Rows leave only with their workspace
   (`ON DELETE CASCADE`), when the tenant's data is deleted as a whole.
5. **Read by admins only**: `GET /v1/workspaces/{id}/audit-events` with keyset pagination
   (`cursor` = time + id of the last row), shown in the admin panel.

Audited actions: role changed, member removed, member joined (invitation accepted), invitation
created and revoked, AI settings changed, document updated (title, visibility) and deleted,
personal MCP token created and revoked, agent action approved or rejected. Agent task tokens are
not audited (one per run); logins are a different concern (rate limit and lockout, later).

Alternatives considered:

- **Insert the audit row directly in the same transaction.** Simplest and immediate, but every
  context would write the `audit` context's table, which the layering rule forbids, and each
  would need to know its schema. The outbox adds a second of delay for clean ownership.
- **Log lines only** (`slog` at the transport). Not queryable per workspace, kept only as long
  as logs are, and a log line can be written for a change that then rolls back.
- **Database triggers on every audited table** (change data capture). Catches everything, but
  does not know *who* did it (the API connects as one database user) or *why*.
- **An external audit service or a WORM store** (S3 Object Lock). Stronger tamper resistance,
  needed for compliance regimes; later, by streaming the table out.

## Consequences

- Each audited command enqueues one more outbox row; commands that were a single statement
  (revoke invitation, save AI settings, MCP tokens, approvals) now run in a transaction.
- `outbox_jobs_total{kind="audit.record"}` shows the trail is being written; a dead job means
  a missing record and is alerted like any other dead job.
- The database user can still `DELETE` rows; real tamper-proofing needs a separate role or an
  external copy.
- Flow: [72](../flows/operations.md#72-audit-trail).
