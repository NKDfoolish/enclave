# ADR 0006: Typed queries with sqlc

- Status: accepted
- Date: 2026-11-29

## Context

Parts 1–4 wrote every repository by hand with pgx: an SQL string, then `Scan` into local
variables in the right column order. About 830 lines across five repositories were mostly that
mapping. A renamed column, a wrong argument order or a NULL scanned into a non-pointer only
failed at run time, in an integration test at best.

We still want what the hand-written code gave us: plain SQL that is read and reviewed as SQL,
row locks, conditional updates, `LEFT JOIN`s and the outbox in the same transaction. That rules
out an ORM such as GORM, whose generated SQL we would have to work around for exactly those
queries.

## Decision

- Each context's SQL lives in `infra/queries.sql`, one named query per statement
  (`-- name: MarkReady :execrows`). [sqlc](https://sqlc.dev) reads the goose migrations as the
  schema, checks every query against it and generates typed Go in `infra/db`
  (`db.Queries`, a params struct and a row struct per query). Config: [`sqlc.yaml`](../../sqlc.yaml).
- Generated code is committed, like the protobuf code. `make sqlc` regenerates it; CI runs
  `sqlc diff` and fails if it is stale. The sqlc version is pinned in the Makefile and CI.
- The `infra` repository keeps its role from ADR 0001: it implements the `app` interface,
  groups queries into transactions (`queries.WithTx(tx)`), adds outbox jobs, maps generated rows
  to domain types and turns `pgx.ErrNoRows` or a unique violation into a domain error. Generated
  types never leave `infra`.
- Type mapping: `uuid` → `uuid.UUID`, `timestamptz` → `time.Time`, `int4` → `int`, and a
  nullable column → a pointer (`*string`, `*time.Time`). Text columns with a domain type
  (`role`, `status`, `visibility`) stay `string` in generated code and are converted in `infra`,
  so `db` does not import `domain`.
- `outbox.Enqueue` and the outbox worker keep their hand-written SQL: the package is shared
  platform code and its claim query (`FOR UPDATE SKIP LOCKED`) is the point of reading it.

## Consequences

- A query that does not match the schema fails `make sqlc`, before any test runs.
- The SQL of a context is in one file. Repositories are not much shorter: the column-by-column
  `Scan` is gone, but mapping generated rows to domain types is written out explicitly instead.
  What changed is that the mapping is checked by the compiler.
- sqlc has no SQL fragments, so the document queries repeat their `LEFT JOIN document_index`.
  `sqlc.embed(d)` keeps the result as one `db.Document` plus the index columns.
- Optional filters are written in SQL (`sqlc.narg(x) IS NULL OR ...`), not by building strings.
  A query whose shape must change at run time would need hand-written pgx again.
- Changing a migration means running `make sqlc` too.
