# Infrastructure deep dives

One page per tool Enclave runs on. Each page has the same parts:

1. **What it is**: the problem it solves, in two sentences.
2. **How it works inside**: the core mechanism, enough to predict its behaviour.
3. **How Enclave uses it**: links to the exact code, tables and flows.
4. **Other features**: what it can do that we do not use yet, and when you would.
5. **Alternatives**: what else does the job, and why this one was chosen.
6. **Operating it**: the commands to look inside it locally.
7. **Pitfalls**, then **questions to test yourself**.

| Page | Tool | Used for |
|---|---|---|
| [postgres.md](postgres.md) | PostgreSQL 17 | source of truth: every table, permissions, the outbox, agent checkpoints |
| [redis.md](redis.md) | Redis 7.4 | revoked logins, refresh-token reuse, failed-login limits, rate limits, the ingestion stream |
| [qdrant.md](qdrant.md) | Qdrant 1.15 | vector search over document chunks |
| [object-storage.md](object-storage.md) | S3 API (RustFS locally, Amazon S3 in AWS) | original files, presigned uploads and downloads |
| [grpc.md](grpc.md) | gRPC + Protocol Buffers, buf | Core API ↔ RAG service |
| [docker.md](docker.md) | Docker, Docker Compose | running the data stores locally; vLLM on a GPU host |
| [sqlc-and-goose.md](sqlc-and-goose.md) | sqlc, goose | typed SQL in Go; schema migrations |
| [tls-and-caddy.md](tls-and-caddy.md) | Caddy 2.10 | local HTTPS for the UI and object storage, certificate authorities, trusted proxies and `X-Forwarded-For` |
| [audit-trail.md](audit-trail.md) | Postgres + the transactional outbox | who changed what in a workspace: append-only, idempotent, keyset-paginated |
| [observability.md](observability.md) | OpenTelemetry, Jaeger, Prometheus, Grafana | traces across services, metrics, alerts, dashboards |

Two tools have their deep dive in the part that introduced them:

- **MCP** (Model Context Protocol): [Part 6 learnings §3](../part-6-mcp.md#3-concepts-worth-knowing). Covers the
  protocol, JSON-RPC lifecycle, transports, authorization, identity propagation and the Go SDK.
- **LangGraph**: [Part 7 learnings §3](../part-7-agent.md#3-concepts-worth-knowing). Covers Pregel
  supersteps, channels and reducers, checkpoints and durability modes, interrupts, runtime context,
  and the features not used.

Model serving (vLLM, KV cache, continuous batching) is in
[Part 5 learnings](../part-5-inference.md); the LLM Gateway's own design in
[Part 3](../part-3-llm-gateway.md).

**How to read these:** pick the store behind the flow you are changing
([flows/](../../flows/README.md) names it), read "How it works inside" and "Pitfalls", and keep
"Operating it" open in a terminal.
