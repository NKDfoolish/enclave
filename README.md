# Enclave

A private document workspace: businesses keep a document library, share selected documents with their clients, and ask questions answered with source citations under enforced permissions.

**New here? Start with [docs/architecture.md](docs/architecture.md)** (15 minutes, no code needed), then the documentation map in [docs/README.md](docs/README.md): components inside each service, every runtime flow as a sequence diagram, every stored field, and the decision records. The full plan is in [ENCLAVE_PLAN_EN.md](ENCLAVE_PLAN_EN.md).

## Repository layout

| Path | What it is | Status |
|---|---|---|
| `api/` | Core API (Go): accounts, JWT auth, workspaces, roles, document library, AI settings, conversations, MCP access tokens, agent tasks and approvals. Layout: [ADR 0001](docs/adr/0001-go-code-structure.md) | Part 7 |
| `gateway/` | LLM Gateway (Go): OpenAI-format chat and embeddings over Ollama, NVIDIA NIM and Anthropic, with fallback, rate limits and usage accounting. [ADR 0004](docs/adr/0004-llm-gateway.md) | Part 3 |
| `internal/platform/` | Go plumbing shared by the services (HTTP server, Postgres, Redis, config, ...) | |
| `migrations/` | SQL migrations for the shared Postgres database (goose) | |
| `rag/` | RAG service (Python): gRPC server that answers with citations, ingestion worker that indexes documents into Qdrant, evaluation in `rag/eval/`. [ADR 0005](docs/adr/0005-rag-and-qa.md) | Part 4 |
| `proto/` | Protobuf contracts between services | `rag.v1` |
| `gen/go/`, `rag/gen/` | Generated code (`make proto`, committed) | |
| `*/infra/db/` | Typed queries generated from `infra/queries.sql` (`make sqlc`, committed). [ADR 0006](docs/adr/0006-sqlc-for-data-access.md) | |
| `web/` | Browser UI (plain HTML/JS, embedded in the API binary) | Part 4 |
| `inference/` | Self-hosted models: vLLM compose file for a GPU host, and a benchmark for any OpenAI-compatible server. [ADR 0007](docs/adr/0007-self-hosted-inference.md), [runbook](inference/README.md) | Part 5 (GPU run pending) |
| `mcp/` | MCP server (Go, official SDK): `search_documents` and `get_document` for MCP clients, with a member's personal token; `save_draft` for the agent. [ADR 0008](docs/adr/0008-mcp-server.md), [README](mcp/README.md) | Part 6 |
| `agent/` | Agent service (Python, LangGraph): searches, compares and drafts through MCP, checkpoints every step in Postgres, saves only what the member approved. [ADR 0009](docs/adr/0009-agent.md), [README](agent/README.md) | Part 7 |
| `infra/` | Deployment (AWS) | Part 8, not started |

Go services share one module at the repo root (`go.mod`).

## Prerequisites

Go 1.25+, [uv](https://docs.astral.sh/uv/), Docker with Compose, [buf](https://buf.build/docs/installation).

## Getting started

```bash
cp .env.example .env   # first-time setup
# Generate a shared local service credential for the API and RAG processes.
printf 'RAG_SERVICE_TOKEN=%s\n' "$(openssl rand -hex 32)" >> .env
make up                # Postgres :5432, Redis :6380, Qdrant :6333/6334, object storage :9000 (RustFS)
make setup             # Python dependencies
make migrate-up
make test              # unit tests + Go integration tests against enclave_test
make smoke             # Go API -> Python RAG over gRPC; gateway starts with the real catalog
```

Operations: `make backup`, `make restore-drill`, `make dead-jobs ARGS=list`, `make agent-cleanup`
([runbooks](docs/runbooks/README.md)).

Run `make help` for all commands. Start the API with `make run-api` and open http://localhost:8080
to register, create a workspace, invite members, upload documents and choose which external AI
providers the workspace allows.

### Questions and answers

Five processes, each in its own terminal:

```bash
ollama serve           # local models (see below for the one-time setup)
make run-gateway       # LLM Gateway :8090
make run-api           # Core API :8080 and the web UI
make run-rag           # RAG gRPC server :50051 (answers)
make run-rag-worker    # RAG ingestion worker (indexes documents)
```

Upload a document, wait until its status says "searchable", then ask in "Ask the documents".
`make rag-eval` runs the 42-question evaluation against a sample corpus (add `ARGS=--ragas` for
Ragas scores); `make rag-reindex` re-queues every document after changing the embedding model.
`make inference-bench` measures a model server (vLLM on a GPU, or Ollama as a stand-in); see
[inference/README.md](inference/README.md).

### HTTPS (optional)

```bash
make https             # Caddy: https://localhost:8443 (UI and API), :9443 (object storage)
make https-trust       # copy Caddy's local root certificate and print the trust command
```

Then run the API in HTTPS mode: `make run-api API_SECURE_COOKIES=true
OBJECTSTORE_PUBLIC_ENDPOINT=https://localhost:9443 API_TRUSTED_PROXIES=127.0.0.1`.
[ADR 0018](docs/adr/0018-local-https.md).

### Observability

```bash
make observability     # OTel collector :4317, Jaeger :16686, Prometheus :9090, Grafana :3000
```

With it running, every service sends traces (the `make run-*` targets set
`OTEL_EXPORTER_OTLP_ENDPOINT`). Ask a question, then open Jaeger (http://localhost:16686,
service `api`) to see the request through the RAG server, the gateway and Ollama; Grafana
(http://localhost:3000, dashboard "Enclave overview") for request rates, answer outcomes, model
calls, cost and queues; Prometheus (http://localhost:9090/alerts) for alert rules. Each process
serves its metrics on a private port: API 9101, gateway 9102, MCP 9103, RAG 9104, worker 9105,
agent 9106. [ADR 0011](docs/adr/0011-observability.md).

### MCP clients

`make run-mcp` starts the MCP server on `:8070`. An admin ticks "Allow MCP clients" in the
workspace's AI settings, a member creates a token under "MCP access tokens", and any MCP client
connects to `http://localhost:8070/mcp` with `Authorization: Bearer <token>`. Setup for Claude
Code, Claude Desktop and MCP Inspector: [mcp/README.md](mcp/README.md).

### Agent

`make run-agent` starts the agent service on `:8060` (it needs `run-mcp`, `run-api` and the
gateway). In a workspace, **Agent tasks** takes a goal; the agent reads with your access, drafts a
response and waits for your approval before saving it. `make agent-eval` runs the fixed
evaluation and compares against `agent/eval/results/baseline.json`. Details:
[agent/README.md](agent/README.md).

### LLM Gateway

```bash
brew install ollama k6                                # once
ollama pull llama3.2:3b && ollama pull nomic-embed-text
ollama pull granite3-guardian:2b                      # safety model (guard-local, ADR 0012)
ollama serve                                          # in its own terminal, only while needed
make run-gateway                                      # :8090
make bench-gateway                                    # latency the gateway adds (k6, fake provider)
```

External providers need their key in `.env` (`NVIDIA_API_KEY`, `ANTHROPIC_API_KEY`); without
one, the provider is disabled and its routes are skipped. A call from a service:

```bash
curl -N localhost:8090/v1/chat/completions \
  -H "Authorization: Bearer enclave-dev-gateway-token" \
  -H "X-Enclave-Workspace-ID: <workspace id>" \
  -H "Content-Type: application/json" \
  -d '{"model": "chat-fast", "stream": true, "messages": [{"role": "user", "content": "Xin chào"}]}'
```

| Method | Path | Notes |
|---|---|---|
| `POST` | `/v1/chat/completions` | OpenAI format; `stream: true` for Server-Sent Events |
| `POST` | `/v1/embeddings` | `input` string or list, optional `input_type` (`query`/`passage`), `encoding_format` `float` or `base64` |
| `GET` | `/v1/models` | aliases from `gateway/catalog.json` |

The response headers `X-Enclave-Provider` and `X-Enclave-Provider-Model` say who answered.

## Core API endpoints

All `/v1` endpoints speak JSON. Requests with a body must send `Content-Type: application/json`.
Errors look like `{"error": {"code": "...", "message": "...", "request_id": "..."}}`.
`429 rate_limited` (the workspace asked the models too often) comes with a `Retry-After` header in
seconds; a streamed answer that is cut short ends with `event: error` carrying the same code and
`retry_after_s` ([ADR 0010](docs/adr/0010-rate-limit-errors.md)).

| Method | Path | Who |
|---|---|---|
| `POST` | `/v1/auth/register` | anyone |
| `POST` | `/v1/auth/login` | anyone; sets the `enclave_access` and `enclave_refresh` cookies |
| `POST` | `/v1/auth/refresh` | holder of a refresh cookie; rotates both tokens |
| `POST` | `/v1/auth/logout` | anyone; revokes the login |
| `GET` | `/v1/me` | logged in |
| `POST`, `GET` | `/v1/workspaces` | logged in (create; list own) |
| `GET` | `/v1/workspaces/{id}` | member |
| `GET` | `/v1/workspaces/{id}/members` | admin, staff |
| `PATCH`, `DELETE` | `/v1/workspaces/{id}/members/{userID}` | admin |
| `POST`, `GET` | `/v1/workspaces/{id}/invitations` | admin |
| `DELETE` | `/v1/workspaces/{id}/invitations/{invitationID}` | admin |
| `POST` | `/v1/invitations/accept` | logged in as the invited email |
| `POST` | `/v1/workspaces/{id}/documents` | admin, staff: register an upload, get a presigned PUT URL |
| `POST` | `/v1/workspaces/{id}/documents/{docID}/complete` | admin, staff: file uploaded, start the content check |
| `GET` | `/v1/workspaces/{id}/documents` | members (clients: shared and ready only); `?cursor=&limit=` |
| `GET` | `/v1/workspaces/{id}/documents/{docID}` | members who can see it |
| `GET` | `/v1/workspaces/{id}/documents/{docID}/download` | members who can see it; 302 to a 60 s presigned URL |
| `PATCH`, `DELETE` | `/v1/workspaces/{id}/documents/{docID}` | admin, staff (`title`, `visibility`) |
| `GET` | `/v1/workspaces/{id}/ai-settings` | admin, staff |
| `PUT` | `/v1/workspaces/{id}/ai-settings` | admin (`external_providers`: which providers outside Enclave may receive content; optional `mcp_clients_allowed`) |
| `POST`, `GET` | `/v1/workspaces/{id}/mcp-tokens` | members, while MCP clients are allowed (create: the secret is returned once; list own) |
| `DELETE` | `/v1/workspaces/{id}/mcp-tokens/{tokenID}` | the token's owner |
| `GET` | `/v1/mcp/session` | MCP token (`Authorization: Bearer enc_mcp_...`): who the token acts as |
| `POST` | `/v1/mcp/search` | MCP token: `{query, limit}` → passages the member may read |
| `GET` | `/v1/mcp/documents/{docID}` | MCP token: `?max_chars=` → the document's text, if the member may read it |
| `POST` | `/v1/mcp/drafts` | agent MCP token of the same task: `{task_id, action_id, title, content}` → `{document_id, replayed}`, only if the owner approved exactly these inputs |
| `POST`, `GET` | `/v1/workspaces/{id}/agent/tasks` | members (start `{goal}` → `{task, started}`; list own) |
| `GET` | `/v1/workspaces/{id}/agent/tasks/{taskID}` | the task's owner: task and run (status, steps, sources, draft, pending action, usage) |
| `POST` | `/v1/workspaces/{id}/agent/tasks/{taskID}/decision` | owner: `{action_id, decision: approve\|reject, title?, content?}` |
| `POST` | `/v1/workspaces/{id}/agent/tasks/{taskID}/resume`, `.../cancel` | owner |
| `POST`, `GET` | `/v1/workspaces/{id}/conversations` | members (start; list own) |
| `GET`, `DELETE` | `/v1/workspaces/{id}/conversations/{conversationID}` | the conversation's owner only |
| `POST` | `/v1/workspaces/{id}/conversations/{conversationID}/messages` | owner: ask; the answer streams as Server-Sent Events (`sources`, `delta`, `done`) |

Non-members get `404` for anything inside a workspace, so workspace IDs cannot be probed.
Authentication design: [ADR 0002](docs/adr/0002-jwt-authentication.md). Document storage: [ADR 0003](docs/adr/0003-document-storage.md). LLM Gateway: [ADR 0004](docs/adr/0004-llm-gateway.md). RAG and Q&A: [ADR 0005](docs/adr/0005-rag-and-qa.md). Data access with sqlc: [ADR 0006](docs/adr/0006-sqlc-for-data-access.md). Self-hosted inference: [ADR 0007](docs/adr/0007-self-hosted-inference.md). MCP server: [ADR 0008](docs/adr/0008-mcp-server.md). Agent: [ADR 0009](docs/adr/0009-agent.md).
