# Data model

Every place Enclave stores data, what each table, column and key means, and which service owns
it. Read it together with the [runtime flows](flows/README.md), which show when each row is
written.

| Store | Holds | Source of truth for |
|---|---|---|
| [Postgres](#postgres) | users, workspaces, documents, outbox, AI settings, LLM usage, index state, conversations, MCP tokens, agent tasks and approvals; agent run checkpoints in their own schema | everything, including access |
| [Redis](#redis) | revoked logins, used refresh tokens, rate-limit buckets, ingestion stream | nothing durable: losing it logs nobody in and loses no job |
| [Qdrant](#qdrant) | chunk vectors with a copy of the document's workspace and visibility | nothing: rebuilt from Postgres + storage (flow 41) |
| [Object storage](#object-storage) | the uploaded files | file bytes |

## Postgres

Schema changes only through goose migrations in [`migrations/`](../migrations/)
(`make migrate-new name=...`); never edit a pushed migration. Go code reads and writes through
sqlc-generated queries in each context's `infra/queries.sql` ([ADR 0006](adr/0006-sqlc-for-data-access.md)).
Every query on a tenant-owned table filters by `workspace_id`.

Conventions used by every table:

- IDs are `uuid` (`gen_random_uuid()`), except append-only logs (`outbox_jobs`, `llm_usage`,
  `conversation_messages`), which use `bigint GENERATED ALWAYS AS IDENTITY` because order matters
  and nobody outside the database refers to them.
- Times are `timestamptz` in UTC, default `now()`.
- Enumerations are `text` with a `CHECK (... IN (...))`, not Postgres enums, so adding a value is
  a plain migration.
- Deleting a workspace deletes everything in it (`ON DELETE CASCADE`). Deleting a user deletes
  their memberships and conversations, and sets "who did this" columns to NULL
  (`ON DELETE SET NULL`) so shared records stay.

### Who owns which table

A table has one writer. Other services may read it, never write it.

| Table | Written by | Also read by | Migration |
|---|---|---|---|
| [users](#users) | Core API `identity` | Core API `workspace` (members, invitations) | 00002 |
| [workspaces](#workspaces) | Core API `workspace` | gateway (does the workspace exist?) | 00002 |
| [memberships](#memberships) | Core API `workspace` | every Core API context, through `workspace/app` | 00002 |
| [invitations](#invitations) | Core API `workspace` | — | 00002 |
| [documents](#documents) | Core API `document` | RAG worker, RAG server (access re-check), `reindex.py` | 00003 |
| [audit_events](#audit_events) | Core API `audit` (from `audit.record` outbox jobs) | — | 00013 |
| [outbox_jobs](#outbox_jobs) | Core API (any context, through `platform/outbox`) | — | 00003 |
| [workspace_ai_settings](#workspace_ai_settings) | Core API `workspace` | gateway (every call), Core API `mcpaccess` (every MCP call) | 00004, 00007, 00011, 00012 |
| [mcp_tokens](#mcp_tokens) | Core API `mcpaccess` | — | 00007, 00008 |
| [agent_tasks](#agent_tasks) | Core API `agent` | — | 00008 |
| [agent_approvals](#agent_approvals) | Core API `agent` | — | 00008 |
| [schema `agent_checkpoints`](#schema-agent_checkpoints) | agent service (LangGraph's checkpointer) | — | 00008 (schema), tables by the library |
| [llm_usage](#llm_usage) | gateway | gateway (month's spend against the budget, every call), Core API `workspace` (spend shown in AI settings) | 00004 |
| [document_index](#document_index) | RAG worker | Core API `document` (shows indexing progress) | 00005, 00006 |
| [conversations](#conversations) | Core API `chat` | — | 00005 |
| [conversation_messages](#conversation_messages) | Core API `chat` | — | 00005, 00006 |
| `goose_db_version` | goose | — | created by goose |

### Relationships

```mermaid
erDiagram
    users ||--o{ memberships : "belongs through"
    workspaces ||--o{ memberships : "has"
    workspaces ||--o{ invitations : "has"
    users |o--o{ invitations : "invited_by"
    workspaces ||--o{ documents : "owns"
    users |o--o{ documents : "uploaded_by"
    documents ||--o| document_index : "index state"
    workspaces ||--o| workspace_ai_settings : "AI policy"
    users |o--o{ workspace_ai_settings : "updated_by"
    workspaces ||--o{ mcp_tokens : "scoped to"
    users ||--o{ mcp_tokens : "acts as"
    agent_tasks |o--o{ mcp_tokens : "minted for"
    workspaces ||--o{ agent_tasks : "contains"
    users ||--o{ agent_tasks : "owns"
    agent_tasks ||--o{ agent_approvals : "decisions"
    workspaces ||--o{ llm_usage : "billed to"
    workspaces ||--o{ audit_events : "trail"
    users |o--o{ audit_events : "actor"
    workspaces ||--o{ conversations : "contains"
    users ||--o{ conversations : "owns"
    conversations ||--o{ conversation_messages : "has"

    users {
        uuid id PK
        citext email UK
        text display_name
        text password_hash
        timestamptz created_at
    }
    workspaces {
        uuid id PK
        text name
        timestamptz created_at
    }
    memberships {
        uuid workspace_id PK,FK
        uuid user_id PK,FK
        text role
        timestamptz created_at
    }
    invitations {
        uuid id PK
        uuid workspace_id FK
        citext email
        text role
        bytea token_hash UK
        uuid invited_by FK
        timestamptz expires_at
        timestamptz accepted_at
        timestamptz revoked_at
    }
    documents {
        uuid id PK
        uuid workspace_id FK
        text title
        text filename
        text content_type
        bigint size_bytes
        bytea sha256
        text storage_key UK
        text visibility
        text status
        uuid uploaded_by FK
    }
    document_index {
        uuid document_id PK,FK
        text status
        text embedding_model
        bytea content_sha256
        text indexed_title
        int chunk_count
    }
    outbox_jobs {
        bigint id PK
        text kind
        jsonb payload
        int attempts
        timestamptz run_after
        timestamptz locked_until
        uuid lease_token
        timestamptz dead_at
        text trace_parent
    }
    workspace_ai_settings {
        uuid workspace_id PK,FK
        text_array external_providers
        boolean mcp_clients_allowed
        boolean redact_pii
        uuid updated_by FK
    }
    mcp_tokens {
        uuid id PK
        uuid workspace_id FK
        uuid user_id FK
        text name
        bytea token_hash UK
        timestamptz expires_at
        timestamptz revoked_at
        timestamptz last_used_at
        text kind
        uuid task_id FK
    }
    agent_tasks {
        uuid id PK
        uuid workspace_id FK
        uuid user_id FK
        text goal
        timestamptz cancelled_at
    }
    agent_approvals {
        uuid id PK
        uuid task_id FK
        text action_id
        text action
        bytea args_hash
        text decision
        timestamptz executed_at
        uuid document_id
    }
    audit_events {
        uuid id PK
        uuid workspace_id FK
        uuid actor_id FK
        text action
        text target_type
        text target_id
        jsonb details
        timestamptz occurred_at
    }
    llm_usage {
        bigint id PK
        uuid workspace_id FK
        text kind
        text model_alias
        text provider
        int attempt
        text status
        bigint cost_microusd
    }
    conversations {
        uuid id PK
        uuid workspace_id FK
        uuid user_id FK
        text title
        timestamptz updated_at
    }
    conversation_messages {
        bigint id PK
        uuid conversation_id FK
        text role
        text content
        jsonb citations
        boolean grounded
        uuid_array source_document_ids
        text support
    }
```

`outbox_jobs` has no foreign key: a job's payload names a document that may already be deleted
(that is the point of `document.delete_object`).

---

### users

A person who can log in. Identity only: what a user may do lives in [memberships](#memberships).
Queries: `api/internal/identity/infra/queries.sql`. Flows: 5, 6.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key; the `sub` claim of the user's JWTs. |
| `email` | citext | no | | Login name. `citext` compares case-insensitively, so `A@x.com` and `a@x.com` are one account. Stored normalised (trimmed). Unique. |
| `display_name` | text | no | | Name shown to other members. 1–100 characters (`CHECK`). |
| `password_hash` | text | no | | argon2id hash in PHC format (`$argon2id$v=19$m=...,t=...,p=...$salt$hash`): the parameters and salt travel with the hash, so they can change later. The password itself is never stored or logged. |
| `created_at` | timestamptz | no | `now()` | When the account was registered. |

Constraints: `UNIQUE (email)` — a second registration gets `409 email_taken`.

### workspaces

The tenant. Every document, conversation, AI setting and model call belongs to one.
Queries: `api/internal/workspace/infra/queries.sql`. Flows: 11, 12.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key; the `{workspaceID}` in every `/v1/workspaces/...` URL and the `X-Enclave-Workspace-ID` header sent to the gateway. |
| `name` | text | no | | Shown in the UI. 1–100 characters. Not unique: two companies may share a name. |
| `created_at` | timestamptz | no | `now()` | |

A workspace is always created together with its first admin membership, in one transaction.

### memberships

Who belongs to which workspace, with which role. Read on **every** authenticated request
(flow 8), so a change applies to the very next request.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. |
| `user_id` | uuid | no | | FK → `users`, cascade. |
| `role` | text | no | | `admin` (manages members and AI settings), `staff` (manages documents), `client` (reads shared documents, asks). See the role tables in [workspaces flows](flows/workspaces.md) and [documents flows](flows/documents.md). |
| `created_at` | timestamptz | no | `now()` | When the user joined; shown as "joined" in the member list. |

Constraints and indexes:

- `PRIMARY KEY (workspace_id, user_id)` — one role per user per workspace; also serves "members of
  this workspace".
- `memberships_user_id_idx (user_id)` — "which workspaces does this user belong to?" (flow 12).
- The application keeps at least one admin per workspace (`CheckAdminRemains`, flow 17); the
  workspace row is locked `FOR UPDATE` while checking, so two concurrent demotions cannot both pass.

### invitations

An offer to join a workspace with a role, sent to an email address. Flows: 14, 15, 16.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key; used to revoke. |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. |
| `email` | citext | no | | Who may accept: the accepting user must be logged in with this address (else 403). |
| `role` | text | no | | Role granted on accept: `admin`, `staff` or `client`. |
| `token_hash` | bytea | no | | SHA-256 of the random 128-bit token in the invite link. The token itself is returned once to the admin and never stored, so a database leak does not leak usable links. Unique. |
| `invited_by` | uuid | yes | | FK → `users`, set NULL if that admin's account is deleted. |
| `created_at` | timestamptz | no | `now()` | |
| `expires_at` | timestamptz | no | | `created_at` + 7 days. |
| `accepted_at` | timestamptz | yes | | Set once, by the accept transaction (`WHERE` still open, so two concurrent accepts cannot both win). |
| `revoked_at` | timestamptz | yes | | Set when an admin revokes it. |

An invitation is **open** while `accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now()`.

Indexes:

- `UNIQUE (token_hash)` — lookup on accept.
- `invitations_open_email_idx UNIQUE (workspace_id, email) WHERE accepted_at IS NULL AND revoked_at IS NULL`
  — at most one pending invitation per email per workspace (`409 invitation_pending`). Expired
  ones still count, so creating a new invitation first closes expired ones in the same transaction.

### documents

A file in a workspace's library: metadata here, bytes in [object storage](#object-storage).
Queries: `api/internal/document/infra/queries.sql`. Flows: 19–26. State diagram:
[documents flows](flows/documents.md). An approved agent draft (flow 59) is a document too:
filename `draft.md`, markdown, `internal`, uploaded by the task's owner, with an ID derived from
the task and action (UUIDv5) so saving it twice finds the same row.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | | Primary key, generated by the API **before** the insert, because the storage key is built from it. |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. |
| `title` | text | no | | Display name, editable (flow 24). 1–200 characters. Also embedded with every chunk, so a rename re-indexes the document. |
| `filename` | text | no | | The uploaded file's name, cleaned (last path element, no control characters). Used only for display and the download's `Content-Disposition`; never part of a storage path. 1–255 characters. |
| `content_type` | text | no | | `application/pdf`, `text/markdown` or the DOCX type. Decided from the extension at upload, then confirmed from the bytes by the content check (flow 20). |
| `size_bytes` | bigint | no | | Size the browser declared. The presigned PUT enforces it, and the content check compares the stored size. `> 0`. |
| `sha256` | bytea | yes | | SHA-256 of the stored bytes, set when the document becomes `ready`. The RAG worker compares it with `document_index.content_sha256` to skip unchanged files. |
| `storage_key` | text | no | | Object key in the bucket: `workspaces/{workspace_id}/documents/{id}`. Built from IDs only, so no user input reaches a path. Unique. |
| `visibility` | text | no | `'internal'` | `internal`: admin and staff only. `client_common`: also clients. New documents are internal; sharing is an explicit action. |
| `status` | text | no | `'uploading'` | `uploading` → `processing` → `ready` or `failed` (see the state diagram). Only `ready` documents can be downloaded, searched or cited. |
| `failure_reason` | text | yes | | Why the content check failed, shown in the UI. NULL unless `status = 'failed'`. |
| `uploaded_by` | uuid | yes | | FK → `users`, set NULL if that account is deleted. |
| `created_at` | timestamptz | no | `now()` | Sort key of the library (newest first). |
| `updated_at` | timestamptz | no | `now()` | Last change of title, visibility or status. |

Indexes:

- `UNIQUE (storage_key)`.
- `documents_workspace_page_idx (workspace_id, created_at DESC, id DESC)` — keyset pagination
  (flow 21): `WHERE (created_at, id) < cursor ORDER BY created_at DESC, id DESC` reads the index in
  order, and `id` breaks ties between rows created in the same microsecond.
- `documents_uploading_idx (created_at) WHERE status = 'uploading'` — partial index for the
  abandoned-upload sweep (flow 26); it only contains the few rows still uploading.

### outbox_jobs

Work to do after a transaction commits, written in that same transaction (transactional outbox,
flow 27). Code: `internal/platform/outbox/outbox.go` (hand-written SQL, not sqlc). Job kinds and
payloads: [outbox flows](flows/outbox.md).

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | bigint | no | identity | Primary key; increasing, so "oldest first" is cheap. |
| `kind` | text | no | | Which handler runs it, e.g. `document.validate_upload`. A worker only claims kinds it has a handler for. |
| `payload` | jsonb | no | | Handler input, e.g. `{"document_id": "..."}` or `{"storage_key": "..."}`. Only IDs, never document text. |
| `attempts` | integer | no | `0` | Incremented on every claim. At 10 failures the job is dead. |
| `run_after` | timestamptz | no | `now()` | Not before this time. Set to now + backoff (2^attempts s with jitter, max 1 h) after a failure. |
| `locked_until` | timestamptz | yes | | Lease deadline: a claimed job belongs to its worker until then (now + 5 min, renewed every 100 s). An expired lease means the worker died; another may claim the job. |
| `lease_token` | uuid | yes | | Random token written by the claim. Every finishing statement says `WHERE id AND lease_token = $token`, so a worker that lost its lease changes nothing (fencing). |
| `last_error` | text | yes | | The handler's last error, for whoever investigates. |
| `dead_at` | timestamptz | yes | | Set after 10 failed attempts: the job stops retrying and waits for a human. |
| `created_at` | timestamptz | no | `now()` | When the change that needed the job committed. |
| `trace_parent` | text | yes | | W3C `traceparent` of the request that enqueued the job (`00-<trace id>-<span id>-01`). The worker starts the job's span as its child, so an upload and its content check, indexing and retries are one trace (flow 64). NULL when nothing was traced. An ID only, no content. |

A finished job is **deleted**, so the table holds only pending, running and dead jobs.

Index: `outbox_jobs_due_idx (run_after) WHERE dead_at IS NULL` — the claim query's "oldest due
job", skipping dead ones.

### workspace_ai_settings

Which **external** AI providers (hosted outside Enclave) may receive the workspace's content.
Owned by the Core API (admins edit it, flow 18); the gateway reads it on every call (flow 29).
Queries: `api/internal/workspace/infra/queries.sql`, `gateway/internal/llm/infra/queries.sql`.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `workspace_id` | uuid | no | | Primary key and FK → `workspaces`, cascade. One row per workspace at most. |
| `external_providers` | text[] | no | `'{}'` | Provider names from the gateway catalog with `"external": true`, e.g. `{nvidia}`. Sorted, no duplicates. Local providers (Ollama) are always allowed and never listed. |
| `mcp_clients_allowed` | boolean | no | `false` | Whether members may connect MCP clients (Part 6). An MCP client sends what it reads to its own model, outside the gateway, so this is an admin's data-sharing decision. Checked on every MCP call (flows 52–55); turning it off stops every token at its next call. A PUT without the field keeps the current value. |
| `redact_pii` | boolean | no | `true` | Whether the gateway replaces e-mail addresses, card numbers (Luhn-checked), SSN/CCCD numbers and phone numbers with placeholders (`[EMAIL]`, ...) before content goes to an **external** provider (flow 68, added in 00011). Providers inside Enclave always get the original. A PUT without the field keeps the current value. The gateway reads it with `coalesce(..., true)`, so a workspace without a row redacts too. |
| `monthly_budget_microusd` | bigint | yes | | Cap on the workspace's model cost per calendar month (UTC), in millionths of a US dollar like `llm_usage.cost_microusd`; `CHECK (>= 0)`, at most 10¹² from the API. NULL = no cap (added in 00012, [ADR 0014](adr/0014-workspace-budgets.md)). Once the month's `llm_usage` costs reach it, the gateway uses only free routes, or refuses with 402 (flow 71). A PUT without the field keeps it; `null` removes it. |
| `updated_by` | uuid | yes | | FK → `users`: the admin who saved it last; NULL if that account is gone. |
| `updated_at` | timestamptz | no | `now()` | |

No row means the default: no external provider, no MCP clients, PII redacted, no budget. Saving is an upsert
(`INSERT ... ON CONFLICT (workspace_id) DO UPDATE`).

### mcp_tokens

Personal tokens that let an MCP client act as one member in one workspace, read-only (Part 6,
[ADR 0008](adr/0008-mcp-server.md)). Owned by the Core API `mcpaccess` context. Flows: 51 (create,
list, revoke), 52–55 (every MCP call). Queries: `api/internal/mcpaccess/infra/queries.sql`.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key; used to revoke, and logged as `token_id`. |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. The only workspace the token reaches. |
| `user_id` | uuid | no | | FK → `users`, cascade. The member the client acts as. The token carries no role: the member's current role is looked up on every call, so a demotion or removal applies at once. |
| `name` | text | no | | 1–100 characters, chosen by the member ("Claude Desktop on laptop"). |
| `token_hash` | bytea | no | | SHA-256 of the whole secret `enc_mcp_<26 base32 chars>` (128 random bits). The secret is returned once at creation and never stored. Unique: the lookup key on every call. |
| `created_at` | timestamptz | no | `now()` | |
| `expires_at` | timestamptz | no | | `created_at` + 1–90 days (default 30). `CHECK (expires_at > created_at)`. |
| `revoked_at` | timestamptz | yes | | Set when the member revokes it. |
| `last_used_at` | timestamptz | yes | | Last successful authentication, written at most once a minute per token (the `UPDATE` skips fresher rows), so a busy client does not write on every call. |
| `kind` | text | no | `'client'` | `client`: a member's own MCP client (Part 6). `agent`: minted by the Core API for one agent task run (Part 7, flows 56, 58, 60); lives 30 minutes, works even when `mcp_clients_allowed` is off, and alone may call `save_draft`. |
| `task_id` | uuid | yes | | FK → `agent_tasks`, cascade. Set exactly for `kind = 'agent'` (`CHECK ((kind = 'agent') = (task_id IS NOT NULL))`). Cancelling the task revokes every token with this ID. |

A token is **live** while `revoked_at IS NULL AND expires_at > now()`. A member holds at most 5
live **client** tokens per workspace (checked by the application, `409 too_many_tokens`); the
token list, the limit and member-initiated revocation only see `kind = 'client'`, so agent tokens
are invisible to the member and do not use up their five.

Indexes:

- `UNIQUE (token_hash)` — authentication: find the token behind a presented secret. This is the
  one query on a tenant table that does not filter by `workspace_id`: the secret is the
  credential and names its workspace.
- `mcp_tokens_workspace_user_idx (workspace_id, user_id)` — a member's tokens, for the web UI and
  the 5-token limit. Every other query filters by both columns, so one member can never list or
  revoke another's token, admins included.
- `mcp_tokens_task_idx (task_id) WHERE task_id IS NOT NULL` — revoke a task's tokens on cancel.
  Partial: client tokens, the majority, are not in it.

### agent_tasks

A goal a member gives the agent (Part 7, [ADR 0009](adr/0009-agent.md)). Owned by the Core API
`agent` context; only the owner sees or steers it, like conversations. The run itself (steps,
sources, draft) is in the agent's checkpoints, not here. Flows: 56–61. Queries:
`api/internal/agent/infra/queries.sql`.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key; also the LangGraph thread ID of the run. |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. |
| `user_id` | uuid | no | | FK → `users`, cascade. The owner: the only member who sees the task, and whose permissions the agent runs with. |
| `goal` | text | no | | 1–2000 characters. Sent to the agent and its model; never logged. |
| `created_at` | timestamptz | no | `now()` | |
| `cancelled_at` | timestamptz | yes | | Set once by cancel (flow 61). Overrides whatever the agent reports: a cancelled task always shows `cancelled`, and no decision or execution is accepted. |

Index: `agent_tasks_workspace_user_idx (workspace_id, user_id, created_at DESC)` — the owner's
tasks, newest first (the list shows the latest 50).

### agent_approvals

A human decision on one proposed action of a task, bound to exactly one set of inputs. Flows 58
(record), 59 (check and execute).

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key. |
| `task_id` | uuid | no | | FK → `agent_tasks`, cascade. |
| `action_id` | text | no | | The agent's ID for the proposal (`save_draft-1`). Also an input of the saved document's ID (UUIDv5 of task and action), which makes the action idempotent. |
| `action` | text | no | | The action's name (`save_draft`). |
| `args_hash` | bytea | no | | SHA-256 of `action ‖ 0x00 ‖ title ‖ 0x00 ‖ content`, the inputs the owner approved (edited or not). Go (`agent/domain.ArgsHash`) and Python (`agent.domain.actions.args_hash`) compute it the same way; tests in both pin one value. |
| `decision` | text | no | | `approved` or `rejected`. Only an `approved` row with a matching hash lets the action run. |
| `decided_by` | uuid | yes | | FK → `users`, `ON DELETE SET NULL`. Who decided (the owner). |
| `decided_at` | timestamptz | no | `now()` | |
| `executed_at` | timestamptz | yes | | Set by the first successful execution. A second call returns `document_id` with `replayed: true` and saves nothing. |
| `document_id` | uuid | yes | | The document the action created. No foreign key: the document may be deleted later, and the record of what was approved stays. |

`UNIQUE (task_id, action_id, args_hash)`: deciding the same inputs twice updates nothing (the
insert's `ON CONFLICT` returns the existing row); deciding different inputs adds a row, so the
history shows every version that was approved or rejected.

### schema `agent_checkpoints`

LangGraph's Postgres checkpointer (`langgraph-checkpoint-postgres`, `AsyncPostgresSaver`) keeps
every agent run here: `checkpoints` (one row per step: the state's channel versions and
metadata), `checkpoint_blobs` (the state values, serialized), `checkpoint_writes` (pending writes
of a step, including interrupts) and `checkpoint_migrations` (the library's own schema version).
Migration 00008 creates only the empty schema; the agent service's `setup()` creates and upgrades
the tables at startup (`agent/src/agent/infra/checkpoints.py`), because their layout belongs to the
library and changes with it. `thread_id` is the task ID.

What the state holds: goal, workspace ID, search queries, sources (document IDs and titles), the
read documents' text (up to 12,000 characters each), the comparison, the draft, the pending or
approved action, usage counters and step log. Never the MCP token: it travels in LangGraph's
runtime context, which is not saved (tested in `agent/tests/test_runs.py`).

Retention (`make agent-cleanup`, flow 74): a thread idle more than 10 minutes keeps only its
latest checkpoint; a thread idle longer than 30 days is deleted, and its task can no longer be
resumed ([runbook](runbooks/agent-checkpoints.md)).

### audit_events

Who changed what in a workspace ([ADR 0015](adr/0015-audit-trail.md), flow 72). Owned by the Core
API `audit` context, which inserts rows from `audit.record` outbox jobs; other contexts enqueue
those jobs in the transaction of the change. Append-only: the trigger `audit_events_no_update`
(function `audit_events_append_only()`) refuses every UPDATE. Queries:
`api/internal/audit/infra/queries.sql`.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | | Primary key, generated when the job is enqueued, so a job run twice inserts once (`ON CONFLICT (id) DO NOTHING`). |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade: the trail goes with the workspace. |
| `actor_id` | uuid | yes | | FK → `users`, `ON DELETE SET NULL`: who made the change; NULL once the account is gone. |
| `action` | text | no | | `member.role_changed`, `member.removed`, `member.joined`, `invitation.created`, `invitation.revoked`, `ai_settings.changed`, `document.updated`, `document.deleted`, `mcp_token.created`, `mcp_token.revoked`, `agent_action.decided` (`api/internal/auditlog`). |
| `target_type` | text | no | | `user`, `email`, `invitation`, `workspace`, `document`, `mcp_token`, `agent_task`. |
| `target_id` | text | no | | The target's ID; an e-mail address for a new invitation, the name for a new MCP token. |
| `details` | jsonb | no | `'{}'` | Small string facts: new role, title and visibility before and after, provider list, budget, decision. Never document text, questions or secrets. |
| `occurred_at` | timestamptz | no | | When the change was made (set when the job is enqueued). |
| `recorded_at` | timestamptz | no | `now()` | When the worker wrote the row; usually about a second later. |

Index: `audit_events_workspace_time_idx (workspace_id, occurred_at DESC, id DESC)` — one page of
the trail by keyset: `WHERE workspace_id = $1 AND (occurred_at, id) < ($2, $3) ORDER BY
occurred_at DESC, id DESC LIMIT n`.

### llm_usage

One row per **provider call** made by the gateway, including failed attempts and fallbacks, so
cost and reliability can be measured per workspace. Written only by the gateway (flows 29–34).

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | bigint | no | identity | Primary key. |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. The workspace billed. |
| `caller` | text | no | | Name of the service token used, from `GATEWAY_SERVICE_TOKENS` (`name=token`): `rag` for the RAG server and worker, `dev` for local tools such as the eval judge. |
| `request_id` | text | no | | The caller's request ID, to join with logs. Two rows share it when the gateway fell back. |
| `kind` | text | no | | `chat` or `embedding`. |
| `model_alias` | text | no | | Alias the caller asked for, e.g. `chat-fast`. |
| `provider` | text | no | | Provider that was called, e.g. `ollama`, `nvidia`. |
| `provider_model` | text | no | | The provider's own model name, e.g. `llama3.2:3b`. |
| `attempt` | integer | no | | 1 for the first route tried, 2 for the first fallback, ... `>= 1`. |
| `status` | text | no | | `ok` (answered in full), `failed` (failed before any output; the gateway may fall back), `interrupted` (failed after output began), `cancelled` (the caller left). |
| `error_code` | text | yes | | Stable error code when not `ok`: `first_token_timeout`, `request_timeout`, `cancelled`, `provider_unreachable`, `provider_status_{code}` (e.g. `provider_status_503`) or `error` (`app/attempt.go`). |
| `input_tokens` | integer | no | `0` | Prompt tokens as reported by the provider. |
| `output_tokens` | integer | no | `0` | Completion tokens. |
| `tokens_estimated` | boolean | no | `false` | True when the provider never reported usage (stream cut short) and the gateway estimated it from the text. |
| `cost_microusd` | bigint | no | `0` | Cost in millionths of a US dollar, from the catalog's per-million-token prices, so sums stay exact integers. Local models cost 0. |
| `latency_ms` | integer | no | | Whole call duration. |
| `first_token_ms` | integer | yes | | Time to the first token; NULL when none arrived. |
| `created_at` | timestamptz | no | `now()` | |

Index: `llm_usage_workspace_time_idx (workspace_id, created_at DESC)` — "usage of this workspace
over time". The budget check (flow 71) is a range scan on it: `workspace_id = $1 AND created_at
>= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`.

### document_index

The search index's state per document, written by the RAG worker after each sync (flow 39) and
read by the Core API to show `index_status` (`LEFT JOIN` in the document queries).

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `document_id` | uuid | no | | Primary key and FK → `documents`, cascade: deleting a document deletes its row. |
| `status` | text | no | | `indexed` (its chunks are in Qdrant) or `failed` (permanent problem, e.g. a scanned PDF with no text). |
| `embedding_model` | text | no | | Gateway alias that produced the vectors, e.g. `embed-local`. If the configured model differs, the document must be embedded again: vectors of two models cannot be compared. |
| `content_sha256` | bytea | yes | | `documents.sha256` of the file that was indexed. |
| `indexed_title` | text | yes | | Title embedded with the chunks (added in 00006). With the same file, model and title, a sync only refreshes the visibility payload. |
| `index_version` | smallint | no | `1` | Layout of the points written (00014): 1 = one unnamed dense vector; 2 = named `dense` + `bm25` vectors in `chunks_{alias}_hybrid` (ADR 0017). A row with an older version is embedded again on its next sync (`make rag-reindex`). |
| `chunk_count` | integer | no | `0` | Number of chunks written; used to delete leftover chunks when a new version is shorter. |
| `error` | text | yes | | Why indexing failed, shown in the UI. |
| `updated_at` | timestamptz | no | `now()` | |

How the API reads it: a `ready` document with **no row** is `pending` (indexing not finished);
a non-ready document has no index status at all.

### conversations

A private Q&A thread of one user in one workspace (flow 42). Queries:
`api/internal/chat/infra/queries.sql`.

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | uuid | no | `gen_random_uuid()` | Primary key. |
| `workspace_id` | uuid | no | | FK → `workspaces`, cascade. |
| `user_id` | uuid | no | | FK → `users`, cascade. The only user who can see it; every query filters by it. |
| `title` | text | no | `''` | Set from the first question (`TitleFrom`), then kept. At most 200 characters. |
| `created_at` | timestamptz | no | `now()` | |
| `updated_at` | timestamptz | no | `now()` | Bumped on every question; the list is ordered by it. |

Index: `conversations_owner_idx (workspace_id, user_id, updated_at DESC)` — "my conversations in
this workspace, most recent first".

### conversation_messages

Questions and answers in a conversation, in order (flows 43–46).

| Column | Type | Null | Default | Meaning |
|---|---|---|---|---|
| `id` | bigint | no | identity | Primary key; also the order of messages. |
| `conversation_id` | uuid | no | | FK → `conversations`, cascade. |
| `role` | text | no | | `user` (a question) or `assistant` (an answer). |
| `content` | text | no | | The question, or the full answer text. An answer is stored only once it finished. |
| `citations` | jsonb | no | `'[]'` | Sources the answer cites: `[{number, document_id, title, page, section, snippet}]`. `number` matches the `[1]` markers in the text. |
| `grounded` | boolean | no | `false` | True when the answer cites at least one source; false for "not enough information". |
| `source_document_ids` | uuid[] | yes | | Every document the answer's model context depended on: the retrieved sources plus the documents behind the history it was given (added in 00006). If the reader can no longer read any of them, the answer is hidden. An answer citing nothing stores `{}`. NULL on an answer marks one stored before this column existed; it is hidden for safety, since its context cannot be reconstructed. Questions store NULL and are never hidden. |
| `support` | text | no | `''` | The safety model's verdict on an answer (flow 66, added in 00010): `supported` (its cited sources back it), `unsupported` (they do not; the UI warns), `unchecked` (nothing cited, no safety model, or it could not be reached). `''` for questions and for answers stored before the check existed. A CHECK constraint allows only these four values. |
| `created_at` | timestamptz | no | `now()` | |

Index: `conversation_messages_conversation_idx (conversation_id, id)` — load a conversation in order.

### Migrations

| File | Adds |
|---|---|
| `00001_init.sql` | `citext` extension |
| `00002_identity_and_workspaces.sql` | `users`, `workspaces`, `memberships`, `invitations` |
| `00003_documents_and_outbox.sql` | `documents`, `outbox_jobs` |
| `00004_ai_settings_and_llm_usage.sql` | `workspace_ai_settings`, `llm_usage` |
| `00005_search_index_and_conversations.sql` | `document_index`, `conversations`, `conversation_messages` |
| `00006_rag_provenance_and_backfill.sql` | `conversation_messages.source_document_ids`, `document_index.indexed_title`; queues a `document.sync_search_index` job for every ready document (data migration) |
| `00007_mcp_access.sql` | `workspace_ai_settings.mcp_clients_allowed`, `mcp_tokens` |
| `00008_agent.sql` | `agent_tasks`, `agent_approvals`, `mcp_tokens.kind` and `task_id`, schema `agent_checkpoints` |
| `00009_outbox_trace_context.sql` | `outbox_jobs.trace_parent` |
| `00010_answer_support.sql` | `conversation_messages.support` |
| `00011_redact_pii.sql` | `workspace_ai_settings.redact_pii` |

---

## Redis

Short-lived state only; no key is the only copy of anything that matters. Flows that use each
key are linked.

| Key | Type | Value | TTL | Written by | Purpose |
|---|---|---|---|---|---|
| `auth:revoked-family:{fid}` | string | `"1"` | 7 days (the refresh token's lifetime) | Core API `identity` | The login family `fid` is logged out or was stolen: every access and refresh token carrying it is rejected (flows 8–10). Redis down → requests fail closed (500). |
| `auth:used-refresh:{jti}` | string | Unix ms of the first use | remaining life of that refresh token | Core API `identity` | Detects refresh-token reuse with `SET NX GET`: a second use within 10 s is a race between tabs (409); later, a stolen copy (flow 9). |
| `auth:login-failures:account:{hash}` | string | failure count | 15 min from the first failure (`EXPIRE NX`) | Core API `identity` (`infra/throttle.go`) | Failed logins for one e-mail address from one client; `hash` = first 16 bytes of SHA-256(email, NUL, client IP) in hex, so no address is stored. At 5 the login is refused with 429 until the key expires; deleted on a successful login (flow 6, [ADR 0016](adr/0016-login-throttling.md)). |
| `auth:login-failures:client:{ip}` | string | failure count | 15 min from the first failure | Core API `identity` | Failed logins from one client address across all accounts; at 50 every login from it is refused until expiry. Not cleared by a success (flow 6). |
| `gateway:ratelimit:{workspace_id}` | hash | `tokens` (float), `at` (Redis ms) | until a full refill, then the default state | gateway Lua script | Token bucket, capacity 20, refill 1/s, per workspace (flow 36). |
| `gateway:embcache:{workspace_id}:{sha256}` | string | the vector as little-endian float32 bytes (3 KB for 768 dimensions) | `GATEWAY_EMBEDDING_CACHE_TTL`, default 7 days | gateway (`infra/embeddingcache.go`) | Embedding cache (flow 69). The hash covers provider, provider model, input type and the exact text the provider receives (prefix and redaction included); the text itself is not stored. A miss, a corrupt value or Redis down means the provider is called. |
| `rag:answer:{workspace_id}:{sha256}` | string | JSON `{text, cited, support}` | `RAG_ANSWER_CACHE_TTL_S`, default 1 day | RAG server (`infra/answer_cache.py`) | Answer cache for a first question (flow 70). The hash covers the normalized question, every retrieved source as the model sees it, the chat alias and the prompt version, so a changed document is a new key. Unsupported answers are not stored. Holds answer text derived from documents: the same sensitivity as `conversation_messages.content`, scoped to the workspace. |
| `rag:ingest` | stream | entries `{document_id, traceparent?}` | entries are `XDEL`ed once handled | Core API outbox worker (`XADD`), RAG worker (`XACK`/`XDEL`) | Which documents to sync into the index (flows 38–40). Consumer group `indexers`, created at offset 0 so earlier entries are processed. `traceparent` (present when the change was traced) lets the worker continue the same trace (flow 64). |
| `rag:ingest:dead` | stream | `{document_id, message_id, error}` | `MAXLEN ~100000` | RAG worker | Messages that failed 5 deliveries, kept for a human (flow 40). |

## Qdrant

Written only by the RAG worker (flow 39), searched by the RAG server (flow 45). Code:
`rag/src/rag/infra/vectors.py`.

- **One collection per embedding model and layout**: `chunks_{alias}_hybrid`, e.g.
  `chunks_embed-local_hybrid`. Vectors of two models cannot be compared, so changing
  `RAG_EMBEDDING_MODEL` writes a new collection (flow 41). Collections without the suffix are the
  dense-only layout of `index_version` 1 and can be deleted after `make rag-reindex`.
- **Two named vectors per point** ([ADR 0017](adr/0017-hybrid-search.md)): `dense`, the
  embedding (size from the first batch, 768 for `nomic-embed-text`; cosine; an existing
  collection with another size is an error), and `bm25`, a sparse vector of term id (CRC-32 of
  the term) → BM25 term-frequency weight, with `modifier: idf` so Qdrant applies inverse document
  frequency at query time.
- **One point per chunk.** Point ID = `uuid5(namespace, "{document_id}:{chunk_index}")`, so
  re-indexing overwrites points instead of adding duplicates.

| Payload field | Indexed | Meaning |
|---|---|---|
| `workspace_id` | keyword | Copy of `documents.workspace_id`; every search filters on it. |
| `document_id` | keyword | Copy of `documents.id`; used to delete or update a document's points. |
| `visibility` | keyword | Copy of `documents.visibility`; search filters on the caller's allowed visibilities. Updated in place on share/unshare. |
| `chunk_index` | integer | Position of the chunk in the document (0-based); deleting `chunk_index >= new count` removes leftovers. |
| `text` | no | The chunk text (≤ 1200 characters, 200 overlap), returned as the passage. |
| `page` | no | PDF page number (1-based), 0 when not applicable. |
| `heading` | no | Section heading from DOCX/Markdown, shown as the citation's section. |
| `suspected_injection` | bool | `true` when the chunk text addresses an AI reader with instructions (`rag/domain/injection.py`, flow 67). Search excludes such points with `must_not`; they stay stored so a re-index is cheap and the count is visible. Points written before the field existed have none and still match. The bool index is created with a new collection; on an older one the filter works unindexed. |

The payload copies are only a **pre-filter**: after every search, the RAG server re-checks the
found documents in Postgres (`status = 'ready'`, visibility allowed) and drops the rest (flow 45).

## Object storage

RustFS locally, Amazon S3 in AWS ([ADR 0003](adr/0003-document-storage.md)). One private bucket
(`OBJECTSTORE_BUCKET`).

| Key | Content | Written by | Read by | Deleted by |
|---|---|---|---|---|
| `workspaces/{workspace_id}/documents/{document_id}` | The uploaded file, byte for byte | the browser, through a presigned PUT (15 min, exact size and type); for an agent draft the Core API itself (`SaveText`, flow 59) | content check (flow 20), RAG worker (flow 39), the browser through a presigned GET (60 s) | outbox job `document.delete_object` (flows 20, 25, 26) |

The key is built from IDs only (`document/domain.StorageKey`), and stored in
`documents.storage_key`. The bucket allows CORS only from the app's origin.
