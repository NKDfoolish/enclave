# Architecture decision records

One file per significant decision: the context, the decision, the alternatives rejected and the
consequences ([Michael Nygard's format](https://cognitect.com/blog/2011/11/15/documenting-architecture-decisions)).
A decision is never edited away: a new ADR supersedes it and both stay.

| ADR | Decision | Status | Date |
|---|---|---|---|
| [0001](0001-go-code-structure.md) | Go layout: services with bounded contexts, layers `transport → app → domain ← infra`, shared `internal/platform` | accepted | 2026-10-11 |
| [0002](0002-jwt-authentication.md) | Ed25519 JWT access tokens, rotating refresh tokens, Redis revocation list by login family | accepted | 2026-11-07 |
| [0003](0003-document-storage.md) | Files in object storage via presigned URLs; background work through a transactional outbox | accepted | 2026-11-08 |
| [0004](0004-llm-gateway.md) | A separate LLM Gateway: OpenAI format, aliases and routes, per-workspace provider policy, fallback only before output | accepted | 2026-11-22 |
| [0005](0005-rag-and-qa.md) | RAG in Python: reconciling ingestion worker over a Redis Stream, Qdrant per model, Postgres re-check on retrieval | accepted | 2026-11-25 |
| [0006](0006-sqlc-for-data-access.md) | Hand-written SQL with sqlc-generated typed Go code instead of an ORM | accepted | 2026-11-29 |
| [0007](0007-self-hosted-inference.md) | Self-hosted chat and embedding models with vLLM on a rented GPU, behind the gateway as single-route aliases | accepted | 2026-12-05 |
| [0008](0008-mcp-server.md) | MCP server as a separate Go service holding no permissions; personal tokens per member and workspace; admin opt-in; two read-only tools | accepted | 2026-12-05 |
| [0009](0009-agent.md) | Approval-gated agent: LangGraph in Python for runs and checkpoints, Core API for tasks and approvals bound to an inputs hash; MCP with task-scoped tokens; idempotent writes | accepted | 2026-12-05 |
| [0010](0010-rate-limit-errors.md) | Rate limits reach the caller as 429 with the wait, through every hop: gRPC `RESOURCE_EXHAUSTED` with `RetryInfo`, `Retry-After` over HTTP; the agent retries steps on its own | accepted | 2026-12-05 |
| [0011](0011-observability.md) | Traces with OpenTelemetry (OTLP → collector → Jaeger), metrics with Prometheus on a private port per process, alert rules, Grafana provisioned from files | accepted | 2026-12-06 |
| [0012](0012-guardrails.md) | Guardrails: Granite Guardian (local, via the gateway, read through logprobs) checks questions, answers and agent goals; a pattern list flags injected instructions in documents; the gateway redacts PII for external providers | accepted | 2026-12-06 |
| [0013](0013-exact-match-caches.md) | Exact-match caches in Redis, scoped per workspace and failing open: embeddings per input in the gateway, first-question answers in the RAG service after retrieval and the access re-check | accepted | 2026-12-06 |
| [0014](0014-workspace-budgets.md) | A monthly AI budget per workspace: over it the gateway keeps only free routes, or refuses with 402 `budget_exceeded`; a soft cap summed from `llm_usage` | accepted | 2026-12-06 |
| [0015](0015-audit-trail.md) | An append-only `audit_events` table owned by an `audit` context; other contexts enqueue `audit.record` outbox jobs in the same transaction as each change; admins read it with keyset pagination | accepted | 2026-12-07 |
| [0016](0016-login-throttling.md) | Failed logins counted in Redis per (account, client) — 5 per 15 min — and per client — 50 per 15 min; over the limit `429 too_many_attempts` with `Retry-After`, before the password is checked | accepted | 2026-12-07 |
| [0017](0017-hybrid-search.md) | Hybrid search: a BM25 sparse vector per chunk next to the embedding, fused with RRF in Qdrant; a reranker was measured (Granite Guardian relevance) and not adopted | accepted | 2026-12-07 |
| [0018](0018-local-https.md) | Local HTTPS through Caddy (`local_certs`) for the UI and object storage; `API_TRUSTED_PROXIES` lists the only proxies whose `X-Forwarded-For` is believed | accepted | 2026-12-07 |

New ADR: copy the shape of the latest one, take the next number, add a row here.
