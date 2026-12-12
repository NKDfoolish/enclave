# PostgreSQL

## 1. What it is

A relational database: tables with a fixed schema, SQL to query them, and transactions that
make several changes happen all together or not at all, even when many clients write at once and
the machine crashes halfway. In Enclave it is the **source of truth**: if Postgres says a member
may not read a document, nothing else overrides it.

## 2. How it works inside

### 2.1 Processes and memory

Every client connection gets its **own operating-system process** (a *backend*), forked by the
`postmaster`. That is why connections are expensive (several MB each, plus a fork) and why
applications use a **connection pool** (`pgxpool` in Go, `psycopg_pool` in Python) instead of
opening one per request.

Backends share a memory area, **shared buffers**: 8 KB pages of tables and indexes cached from
disk. Background processes do the housekeeping:

- the **WAL writer** writes the log;
- the **checkpointer** flushes dirty pages to disk;
- **autovacuum** workers clean up old row versions;
- the **background writer** spreads page writes out over time.

### 2.2 The write-ahead log (WAL): how a commit survives a crash

Postgres never changes a data file first. Every change is first appended to the **WAL**, a
sequential log of "page X changed like this". `COMMIT` returns once that log record is flushed
to disk (`fsync`). Data pages are written later, lazily.

After a crash, Postgres replays the WAL from the last **checkpoint** and reaches exactly the
committed state. Sequential appends are fast, which is why commits are cheap.

The same log drives **replication**: a standby that receives the WAL stream is a copy of the
primary (*physical streaming replication*). It also drives **point-in-time recovery**: a base
backup plus archived WAL restores the database to any second.

### 2.3 MVCC: readers never block writers

Postgres keeps **several versions of a row**. An `UPDATE` does not overwrite: it marks the old
version dead (its `xmax` = the updating transaction's ID) and writes a new one (its `xmin` = that
ID). Each transaction reads through a **snapshot**: the set of transactions that had committed
when the snapshot was taken. A row version is visible if its `xmin` committed before the
snapshot and its `xmax` did not.

Consequences you will meet:

- **Reads never wait for writes, and writes never wait for reads.** Two writers of the *same row*
  do wait: the second blocks until the first commits or rolls back.
- **Dead versions pile up** and must be removed by `VACUUM`, which autovacuum runs automatically.
  A long-open transaction holds back vacuum for everything newer than its snapshot. Never leave a
  transaction open while calling a slow service; that is why the outbox *leases* jobs and commits
  instead of holding a transaction during the work (`internal/platform/outbox`).
- **HOT updates** (heap-only tuples): if an update changes no indexed column and the page has
  room, the new version stays on the same page and no index needs updating. Fewer indexes means
  cheaper updates.
- Transaction IDs are 32-bit and wrap around. Vacuum "freezes" old rows to prevent it, one more
  reason autovacuum must never be switched off.

### 2.4 Isolation levels

| Level | What a transaction sees | Anomalies still possible |
|---|---|---|
| **Read Committed** (default) | a new snapshot **per statement** | a value read twice can change in between; lost updates if you read, then write without a lock |
| **Repeatable Read** | one snapshot for the whole transaction (snapshot isolation) | write skew; a concurrent update of the same row fails with a serialization error you must retry |
| **Serializable** | as if transactions ran one after another (SSI: Postgres tracks read/write dependencies) | none; some transactions fail and must be retried |

Enclave uses Read Committed and makes each critical rule a **single statement** or a **row
lock**:

- "the last admin cannot leave" locks the workspace row (`SELECT ... FOR UPDATE` in
  `workspace/infra/queries.sql`), so two concurrent demotions cannot both pass the check.
- The outbox claims a job with one `UPDATE ... WHERE id = (SELECT ... FOR UPDATE SKIP LOCKED)`.
  `SKIP LOCKED` lets concurrent workers pass over a row someone else is claiming instead of
  queueing behind it, which turns a table into a work queue.
- `INSERT ... ON CONFLICT ... DO UPDATE/NOTHING` (upsert) makes "create if missing" atomic:
  AI settings, agent approvals (`agent/infra/queries.sql`).

### 2.5 Indexes and the planner

- **B-tree** (the default): sorted keys; serves `=`, `<`, `>`, `BETWEEN`, `ORDER BY`, and
  prefixes of multi-column indexes. Column order matters: `(workspace_id, user_id, created_at
  DESC)` (`agent_tasks`) serves "this member's tasks in this workspace, newest first" with no sort.
- **Partial index**: only rows matching a `WHERE`. `mcp_tokens_task_idx ... WHERE task_id IS NOT
  NULL` indexes only agent tokens.
- **Unique index**: also a constraint (`mcp_tokens.token_hash`).
- Others: **GIN** (inverted index: JSONB keys, arrays, full-text search), **GiST** (geometric,
  ranges, nearest-neighbour), **BRIN** (tiny summaries for naturally ordered huge tables, e.g.
  logs by time), **hash**.
- The **planner** estimates the cost of each possible plan from table statistics (`ANALYZE`,
  which autovacuum runs) and picks the cheapest. `EXPLAIN (ANALYZE, BUFFERS) <query>` shows the
  chosen plan with real timings. A sequential scan on a small table is often the right choice.

### 2.6 Schemas, roles, extensions

- A **schema** is a namespace inside a database. Enclave's tables are in `public`. LangGraph's
  checkpoint tables are in `agent_checkpoints`, selected with `search_path`, so a library's
  tables never collide with ours.
- **Roles** are users and groups; `GRANT` controls access per table and even per column.
- **Extensions** add types and functions: `citext` (case-insensitive text, used for emails),
  `pgvector` (vectors in Postgres), `pg_stat_statements` (per-query statistics).

## 3. How Enclave uses it

- **Every table**: [database.md](../../database.md), with owner, columns, indexes and the flows that
  write each row. One writer per table, even though services share the database.
- **Multi-tenancy by convention**: every tenant table has `workspace_id`, and every query
  filters on it ([conventions §6](../../conventions.md)).
- **Outbox**: a job row is written in the same transaction as the change that needs it, so
  "change committed but job lost" cannot happen (ADR 0003).
- **Access re-check at use time**: the RAG server re-reads `documents` after every vector search
  (flow 45). Qdrant's filter only narrows the results; Postgres decides.
- **Agent checkpoints**: LangGraph's tables in schema `agent_checkpoints`. The pool uses
  `prepare_threshold=None`, because server-side prepared statements break behind transaction-mode
  poolers such as PgBouncer.
- **Drivers**: `pgx/v5` with `pgxpool` (Go); `psycopg` 3 with `psycopg_pool` (Python).

## 4. Other features

| Feature | What | When you would use it here |
|---|---|---|
| **Row-level security (RLS)** | `CREATE POLICY ... USING (workspace_id = current_setting('app.workspace')::uuid)`: the database itself filters every query | defence in depth for multi-tenancy, so a forgotten `WHERE` cannot leak; costs a `SET` per transaction |
| **LISTEN/NOTIFY** | lightweight pub/sub on a connection | wake the outbox worker instantly instead of polling every second |
| **JSONB** | binary JSON with GIN indexes and operators | flexible metadata; already used for message citations |
| **Full-text search** | `tsvector`, `tsquery`, ranking | hybrid search (keywords plus vectors) without another system |
| **pgvector** | vector type with HNSW/IVFFlat indexes | could replace Qdrant at this scale ([qdrant.md](qdrant.md#5-alternatives)) |
| **Partitioning** | one logical table split by range/list/hash | `llm_usage` by month once it grows; dropping a month is instant |
| **Logical replication / CDC** | stream row changes (Debezium) | feed search or analytics without an outbox |
| **Generated columns, `CHECK`, exclusion constraints** | rules the database enforces | already used: `CHECK` on every enum-like column |
| **Advisory locks** | application-defined locks by number | "only one sweeper runs at a time" across replicas |

## 5. Alternatives

| Option | Why not here |
|---|---|
| MySQL | Comparable for this use; Postgres has richer types (`uuid`, arrays, `citext`, JSONB), `SKIP LOCKED` and `RETURNING`, and is the default in the Go and Python ecosystems used |
| A document database (MongoDB) | Permissions and memberships are relational, and multi-row transactions are central (outbox) |
| CockroachDB / Spanner-style distributed SQL | Horizontal writes and geo-distribution are not needed; higher latency and cost per transaction |
| SQLite | One writer at a time, one machine; fine for a single-user app, not a multi-service backend |

## 6. Operating it

```bash
docker-compose exec postgres psql -U enclave -d enclave
```

Inside `psql`:

```sql
\dt                                -- tables in search_path
\d+ agent_approvals                -- columns, indexes, constraints
\dt agent_checkpoints.*            -- LangGraph's tables
SELECT * FROM goose_db_version ORDER BY id DESC LIMIT 3;
EXPLAIN (ANALYZE, BUFFERS) SELECT * FROM agent_tasks WHERE workspace_id = '...' AND user_id = '...' ORDER BY created_at DESC;
SELECT pid, state, wait_event, now() - xact_start AS open_for, left(query, 60) FROM pg_stat_activity WHERE datname = 'enclave';
SELECT relname, n_live_tup, n_dead_tup, last_autovacuum FROM pg_stat_user_tables ORDER BY n_dead_tup DESC;
```

## 7. Pitfalls

- **Holding a transaction during slow work** (an HTTP call, a model call) holds locks and blocks
  vacuum. Commit first, then work (the outbox lease, the agent's short transactions).
- **Check-then-act without a lock** in Read Committed. Two requests both see "one admin left" and
  both demote. Lock the row or make it one statement.
- **`NOT NULL` with a default on a huge table, or a new index, in one migration.** Postgres 11+
  adds a constant default instantly, but `CREATE INDEX` blocks writes. Use `CREATE INDEX
  CONCURRENTLY` (outside a transaction) on big tables.
- **Too many connections.** Each is a process; keep pool sizes small and sum them across replicas.
- **`timestamp` instead of `timestamptz`.** Store instants as `timestamptz`, which is UTC
  internally.
- **Parameter type inference**: `$2` compared with `now() - interval` was inferred as an
  interval; casting `$2::timestamptz` fixed it (Part 6).

## 8. Questions to test yourself

1. A transaction updated a row and is still open. What does a concurrent `SELECT` of that row
   see, and does it wait?
2. Why does a long-running transaction make tables grow even if it only reads?
3. Two outbox workers run the claim query at the same instant. Walk through what `FOR UPDATE SKIP
   LOCKED` does for each.
4. Which index serves `WHERE workspace_id = $1 AND user_id = $2 ORDER BY created_at DESC LIMIT
   50`, and why does column order matter?
5. What would row-level security add on top of "every query filters by `workspace_id`"?
6. What exactly is on disk when `COMMIT` returns?
