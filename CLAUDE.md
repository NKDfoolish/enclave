# Enclave

A learning project: a multi-tenant document Q&A platform built part by part from
[ENCLAVE_PLAN_EN.md](ENCLAVE_PLAN_EN.md) (read only the part being worked on). Services, ports and
commands: [README.md](README.md).
System overview: [docs/architecture.md](docs/architecture.md); map of all docs: [docs/README.md](docs/README.md).

## Rules that always apply

@docs/conventions.md

Go layout and layering (transport → app → domain ← infra): [ADR 0001](docs/adr/0001-go-code-structure.md).
Read the ADR for the area you change before changing it ([docs/adr/](docs/adr/)).

## Every change

- Data access: SQL goes in the context's `infra/queries.sql`; run `make sqlc` after changing a
  query or a migration, and commit the generated `infra/db/` ([ADR 0006](docs/adr/0006-sqlc-for-data-access.md)).
- Schema changes only through a new goose migration (`make migrate-new name=...`).
- A changed or new runtime flow gets its mermaid `sequenceDiagram` in the area's file under
  [docs/flows/](docs/flows/README.md), with a row in its index table.
- A new or changed table, column, index, Redis key or Qdrant payload field is described in
  [docs/database.md](docs/database.md), in the same change as its migration.
- A new container, service dependency or cross-cutting rule updates
  [docs/architecture.md](docs/architecture.md); a new package or context dependency updates
  [docs/components.md](docs/components.md). Map of all docs: [docs/README.md](docs/README.md).
- A new architectural decision gets an ADR in `docs/adr/` and a row in its README.
- Before calling work done: `make lint` and `make test` pass (Postgres, Redis, Qdrant and object
  storage from `make up`). Say what was not run.

## Decisions already made (do not reopen without being asked)

- HTTP stays on `net/http` with the stdlib `ServeMux`; no Gin, chi or other framework.
- No ORM. The transactional outbox (`internal/platform/outbox`) stays hand-written.
- Python (`rag/`) is formatted and linted with ruff; run its tests with `uv run pytest`.

## Never

- Read, print or edit `.env`: it holds real API keys. Use `.env.example`. (Also enforced by
  `.claude/settings.json`.)
- Commit, push or open a PR without being asked.
