# sqlc and goose

## 1. What they are

- **goose** applies **schema migrations**: numbered SQL files that move the database from one
  version to the next, recorded in a table so each runs exactly once.
- **sqlc** is a code generator. You write plain SQL queries; it reads the schema (from the
  migrations) and generates **type-safe Go functions and structs** for them. The SQL stays SQL,
  and the compiler catches a renamed column.

Together they replace an ORM: hand-written SQL, compile-time checked, with no runtime magic
([ADR 0006](../../adr/0006-sqlc-for-data-access.md)).

## 2. How they work inside

### 2.1 goose

- Files in `migrations/` are named `NNNNN_description.sql`. Each has an `-- +goose Up` section
  and a `-- +goose Down` section.
- goose keeps a table, **`goose_db_version`** (`version_id`, `is_applied`, `tstamp`). `goose up`
  reads the current version and applies every newer file in order.
- **Each migration runs in a transaction** by default. Postgres has transactional DDL, so a
  failing migration leaves no half-applied schema. That is a big advantage over MySQL.
  Statements that cannot run in a transaction (`CREATE INDEX CONCURRENTLY`, some `ALTER TYPE`)
  need `-- +goose NO TRANSACTION`.
- Multi-statement bodies (functions, `DO` blocks) are wrapped in `-- +goose StatementBegin` /
  `StatementEnd`, so goose does not split them on semicolons.
- Migrations can also be Go functions, and can be embedded in a binary (`embed.FS`) to migrate at
  startup. Enclave runs them as a separate step (`make migrate-up`), which keeps "deploy schema"
  and "deploy code" apart.

Rules this repository follows:

- **Never edit a migration that has been pushed.** Someone's database already ran the old
  version; write a new migration instead.
- **Schema changes only through migrations**, never by hand. The schema is the migrations.
- **Down sections exist** for local rollbacks; in production you roll **forward**.

### 2.2 sqlc

1. **Parse.** sqlc uses the *real Postgres parser* (`pg_query`, extracted from the Postgres
   source), so it understands the same SQL Postgres does. It builds a catalog of tables, columns
   and types by replaying the migrations' Up sections.
2. **Analyze each query.** It reads the annotation `-- name: TaskByID :one` and resolves every
   column and parameter type against the catalog. `$1` compared with `agent_tasks.id` becomes
   `uuid.UUID`.
3. **Generate.** It writes `db.go` (a `Queries` struct over a `DBTX` interface, which a pool,
   connection or transaction all satisfy), `models.go` (one struct per table or row shape) and
   `queries.sql.go` (one method per query).

Query kinds:

| Annotation | Generated method returns |
|---|---|
| `:one` | one row struct (error `pgx.ErrNoRows` if none) |
| `:many` | a slice of rows |
| `:exec` | only an error |
| `:execrows` | the number of affected rows (how `CancelTask` knows it changed something) |
| `:execresult` | the command tag |
| `:copyfrom` | bulk insert with Postgres `COPY` |

Useful extras:

- `sqlc.arg(name)` names a parameter.
- `sqlc.narg(name)` makes it nullable, for optional filters (`WHERE (sqlc.narg(status)::text
  IS NULL OR status = sqlc.narg(status))`).
- `sqlc.slice` expands a list parameter.
- Type `overrides` in `sqlc.yaml` (`uuid` → `github.com/google/uuid.UUID`, nullable → pointer).

### 2.3 How they fit together

```text
migrations/0000N_x.sql ──goose──▶ the real database
        │
        └──sqlc (schema)──┐
<context>/infra/queries.sql ──sqlc──▶ <context>/infra/db/*.go ──used by──▶ <context>/infra/postgres.go
```

`postgres.go` (the repository) calls the generated methods and converts `db` rows into
`domain` types. That keeps generated types out of the domain and the app layer (ADR 0001).

## 3. How Enclave uses them

- `sqlc.yaml`: one entry per bounded context (`identity`, `workspace`, `document`, `chat`,
  `mcpaccess`, `agent`), each with its own `queries.sql` and generated `db` package. A context
  cannot accidentally use another's queries.
- After changing a query or a migration: `make sqlc`, and commit the generated code. CI fails
  if it is stale.
- Exceptions written by hand: the outbox claim (`internal/platform/outbox`, shared plumbing with
  its own small SQL) and the RAG service's Python queries.
- Migrations so far: [database.md › Migrations](../../database.md#migrations). `make migrate-new
  name=...` creates the next file; `make test-db` migrates the separate `enclave_test` database
  used by integration tests.

## 4. Other features

| Feature | When |
|---|---|
| `sqlc vet` with rules (CEL expressions, or `EXPLAIN` against a live DB) | forbid `SELECT *`, catch sequential scans in CI |
| `sqlc verify` / managed databases | check that schema changes do not break existing queries |
| Embedded structs (`sqlc.embed(table)`) | join results that contain whole row structs |
| goose `--allow-missing` (out-of-order) | merging branches that both added migrations; better avoided |
| goose `fix` | rename timestamp-named migrations to sequential numbers |

## 5. Alternatives

| Option | Trade-off |
|---|---|
| ORM (GORM, ent, SQLAlchemy ORM) | less SQL to write; hidden queries, N+1 problems, runtime reflection; ruled out by the project's conventions |
| Query builders (squirrel, Jet, sqlx) | dynamic queries are easier; weaker or no compile-time checking (Jet does generate types) |
| Atlas (declarative schema) | describe the desired schema and let it compute migrations; powerful diffing, but less explicit history |
| golang-migrate, Flyway, Liquibase | other migration runners; same versioned-file idea |
| pgx by hand | full control; every row scan written and maintained by hand |

## 6. Operating it

```bash
make migrate-status
```

```bash
make migrate-new name=add_something
```

```bash
make migrate-up
```

```bash
make sqlc
```

```bash
git diff --stat -- '*/infra/db/'
```

## 7. Pitfalls

- **Editing an applied migration**: databases that ran the old version diverge silently.
- **Forgetting `make sqlc`**: the generated code no longer matches the SQL (CI catches it).
- **Locking migrations on big tables**: `ALTER TABLE ... ADD COLUMN ... DEFAULT now()` (a
  volatile default) rewrites the table, and a plain `CREATE INDEX` blocks writes. Use the
  expand/contract pattern: add nullable, backfill in batches, then add the constraint.
- **Deploy order**: new code that reads a column must ship *after* the migration that adds it;
  code that stops writing a column must ship *before* the migration that drops it.
- **Dynamic queries**: sqlc needs static SQL. Use `sqlc.narg` tricks for optional filters, or a
  hand-written query for truly dynamic ones.

## 8. Questions to test yourself

1. Why does a failed migration leave no half-applied schema in Postgres, and when is that not
   true?
2. How does sqlc know that `$2` in a query is a `time.Time`?
3. Why do repositories convert `db.Row` structs into `domain` types instead of returning them?
4. You need to rename a column used by a running service with zero downtime. List the steps.
5. What would go wrong if two branches each added `00009_*.sql`?
