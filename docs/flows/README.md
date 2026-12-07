# Runtime flows

Every runtime flow of the system as a Mermaid `sequenceDiagram` that matches the code. One file
per area; flows are numbered across all files so a number always means one flow. GitHub renders
the diagrams; locally, any Markdown preview with Mermaid support works.

The big picture (containers, how they interact) is in [docs/architecture.md](../architecture.md);
the building blocks inside each service in [docs/components.md](../components.md). The data these flows read and write (every table, column, Redis key, Qdrant point and storage
object) is described in [docs/database.md](../database.md).

## Files

| File | Area | Flows |
|---|---|---|
| [platform.md](platform.md) | Core API process: startup, middleware, web UI, health | 1–4 |
| [identity.md](identity.md) | Accounts, login, JWT cookies, refresh, logout | 5–10 |
| [workspaces.md](workspaces.md) | Workspaces, members, invitations, AI settings | 11–18 |
| [documents.md](documents.md) | Document library: upload, check, list, download, share, delete | 19–26 |
| [outbox.md](outbox.md) | Transactional outbox worker (background jobs of the Core API) | 27 |
| [gateway.md](gateway.md) | LLM Gateway: routing, streaming, fallback, rate limit | 28–36 |
| [indexing.md](indexing.md) | RAG ingestion: from a document change to vectors in Qdrant | 37–41 |
| [chat.md](chat.md) | Conversations, asking a question, retrieval, access after the fact | 42–47 |
| [inference.md](inference.md) | Self-hosted models: vLLM behind the gateway, switching, benchmark | 48–50 |
| [mcp.md](mcp.md) | MCP server: personal tokens, connecting a client, the two tools, access ending | 51–55 |
| [agent.md](agent.md) | Agent: tasks, a run's steps, approval, executing an action, resume, cancel, evaluation | 56–62 |
| [operations.md](operations.md) | Observability, safety, cost and recovery across services | 64– |

## Every flow

| # | Flow | Trigger | Entry point |
|---|---|---|---|
| 1 | [Core API startup and shutdown](platform.md#1-core-api-startup-and-shutdown) | process start, SIGTERM | `api/cmd/api/main.go` |
| 2 | [Request pipeline](platform.md#2-request-pipeline) | every HTTP request | `internal/platform/httpserver/middleware.go` |
| 3 | [Web UI and unknown routes](platform.md#3-web-ui-and-unknown-routes) | `GET /`, any unmatched path | `web/web.go`, `api/cmd/api/routes.go` |
| 4 | [Health check and RAG ping](platform.md#4-health-check-and-rag-ping) | `GET /healthz`, `GET /v1/debug/rag-ping` | `api/internal/diagnostics` |
| 5 | [Register](identity.md#5-register) | `POST /v1/auth/register` | `identity/app/service.go` `Register` |
| 6 | [Login](identity.md#6-login) | `POST /v1/auth/login` | `identity/app/service.go` `Login`, `identity/infra/throttle.go` |
| 7 | [Session on page load](identity.md#7-session-on-page-load) | UI start, `GET /v1/me` | `web/static/app.js` `start` |
| 8 | [Authenticated request](identity.md#8-authenticated-request) | every `/v1` route behind auth | `identity/transport/http.go` `RequireAuth` |
| 9 | [Refresh tokens](identity.md#9-refresh-tokens) | `POST /v1/auth/refresh` | `identity/app/service.go` `Refresh` |
| 10 | [Logout](identity.md#10-logout) | `POST /v1/auth/logout` | `identity/app/service.go` `Logout` |
| 11 | [Create workspace](workspaces.md#11-create-workspace) | `POST /v1/workspaces` | `workspace/app/service.go` `CreateWorkspace` |
| 12 | [List and open workspaces](workspaces.md#12-list-and-open-workspaces) | `GET /v1/workspaces[/{ws}]` | `ListWorkspaces`, `GetWorkspace` |
| 13 | [List members](workspaces.md#13-list-members) | `GET .../members` | `ListMembers` |
| 14 | [Invite a member](workspaces.md#14-invite-a-member) | `POST .../invitations` | `Invite` |
| 15 | [List and revoke invitations](workspaces.md#15-list-and-revoke-invitations) | `GET`, `DELETE .../invitations` | `ListInvitations`, `RevokeInvitation` |
| 16 | [Accept an invitation](workspaces.md#16-accept-an-invitation) | `POST /v1/invitations/accept` | `AcceptInvitation` |
| 17 | [Change role or remove a member](workspaces.md#17-change-role-or-remove-a-member) | `PATCH`, `DELETE .../members/{user}` | `ChangeRole`, `RemoveMember` |
| 18 | [View and change AI settings](workspaces.md#18-view-and-change-ai-settings) | `GET`, `PUT .../ai-settings` | `workspace/app/ai.go` |
| 19 | [Upload a document](documents.md#19-upload-a-document) | `POST .../documents`, `.../complete` | `CreateUpload`, `CompleteUpload` |
| 20 | [Content check](documents.md#20-content-check-background) | outbox job `document.validate_upload` | `document/app/jobs.go` `ValidateUpload` |
| 21 | [List documents](documents.md#21-list-documents) | `GET .../documents` | `document/app/service.go` `ListDocuments` |
| 22 | [View one document](documents.md#22-view-one-document) | `GET .../documents/{doc}` | `GetDocument` |
| 23 | [Download a document](documents.md#23-download-a-document) | `GET .../documents/{doc}/download` | `DownloadURL` |
| 24 | [Rename, share and unshare](documents.md#24-rename-share-and-unshare) | `PATCH .../documents/{doc}` | `UpdateDocument` |
| 25 | [Delete a document](documents.md#25-delete-a-document) | `DELETE .../documents/{doc}` | `DeleteDocument` |
| 26 | [Abandoned upload sweep](documents.md#26-abandoned-upload-sweep) | ticker, every 10 min | `CleanupAbandonedUploads` |
| 27 | [Outbox worker](outbox.md#27-outbox-worker) | poll loop, every second | `internal/platform/outbox/outbox.go` |
| 28 | [Gateway startup](gateway.md#28-gateway-startup) | process start | `gateway/cmd/gateway/main.go` |
| 29 | [Streamed chat completion](gateway.md#29-streamed-chat-completion) | `POST /v1/chat/completions` (stream) | `gateway/internal/llm/app/service.go` `Chat` |
| 30 | [Non-streamed chat completion](gateway.md#30-non-streamed-chat-completion) | `POST /v1/chat/completions` | `transport/http.go` `collectOutput` |
| 31 | [Fallback before output](gateway.md#31-fallback-before-output) | provider error before the first token | `chatAttempt` |
| 32 | [Failure after output began](gateway.md#32-failure-after-output-began) | stream cut mid-answer | `chatAttempt` |
| 33 | [Caller cancels](gateway.md#33-caller-cancels) | caller closes the connection | request context |
| 34 | [Embeddings](gateway.md#34-embeddings) | `POST /v1/embeddings` | `Embed` |
| 35 | [List models](gateway.md#35-list-models) | `GET /v1/models` | `transport/http.go` `models` |
| 36 | [Rate limit](gateway.md#36-rate-limit) | every chat or embedding call | `infra/ratelimit.go` |
| 37 | [RAG processes start and stop](indexing.md#37-rag-processes-start-and-stop) | `make run-rag`, `make run-rag-worker` | `rag/src/rag/main.py`, `worker.py` |
| 38 | [Document change reaches the index](indexing.md#38-document-change-reaches-the-index) | outbox job `document.sync_search_index` | `document/app/jobs.go` `SyncSearchIndex` |
| 39 | [Indexing a document](indexing.md#39-indexing-a-document) | message on `rag:ingest` | `rag/app/indexing.py` `Indexer.sync` |
| 40 | [Worker failures and retries](indexing.md#40-worker-failures-and-retries) | handler error, crash | `rag/worker.py` `handle` |
| 41 | [Re-index every document](indexing.md#41-re-index-every-document) | `make rag-reindex` | `rag/src/rag/reindex.py` |
| 42 | [Start, list and delete conversations](chat.md#42-start-list-and-delete-conversations) | `POST`, `GET`, `DELETE .../conversations` | `chat/app/service.go` |
| 43 | [Open a conversation](chat.md#43-open-a-conversation) | `GET .../conversations/{id}` | `GetConversation` |
| 44 | [Ask a question](chat.md#44-ask-a-question) | `POST .../conversations/{id}/messages` | `Ask` |
| 45 | [Retrieval and access check](chat.md#45-retrieval-and-access-check) | inside flow 44 | `rag/app/answering.py` `Answerer.retrieve` |
| 46 | [Earlier answers after access is lost](chat.md#46-earlier-answers-after-access-is-lost) | unshare, role change | `chat/domain` `HideUnreadable` |
| 47 | [Q&A evaluation](chat.md#47-qa-evaluation) | `make rag-eval` | `rag/eval/run.py` |
| 48 | [Self-hosted model call](inference.md#48-self-hosted-model-call) | alias `chat-selfhosted` / `embed-selfhosted` | `gateway/catalog.json`, `inference/compose.gpu.yaml` |
| 49 | [Switch the RAG service to self-hosted models](inference.md#49-switch-the-rag-service-to-self-hosted-models) | operator changes the settings | `make rag-reindex`, `make rag-eval` |
| 50 | [Benchmark a model server](inference.md#50-benchmark-a-model-server) | `make inference-bench` | `inference/benchmark/__main__.py` |
| 51 | [Create, list and revoke an MCP token](mcp.md#51-create-list-and-revoke-an-mcp-token) | `POST`, `GET`, `DELETE .../mcp-tokens` | `mcpaccess/app/service.go` `CreateToken` |
| 52 | [MCP client connects](mcp.md#52-mcp-client-connects) | every request to `/mcp` | `mcp/internal/tools/tools.go` `Verifier`, `Authenticate` |
| 53 | [search_documents](mcp.md#53-search_documents) | MCP `tools/call` | `tools.go` `search`, `mcpaccess` `Search`, `rag/app/library.py` |
| 54 | [get_document](mcp.md#54-get_document) | MCP `tools/call` | `tools.go` `getDocument`, `mcpaccess` `ReadDocument` |
| 55 | [Access ends](mcp.md#55-access-ends) | revoke, policy off, removal, demotion, unshare | `mcpaccess` `Authenticate` |
| 56 | [Start a task](agent.md#56-start-a-task) | `POST .../agent/tasks` | `agent/app/service.go` `StartTask` |
| 57 | [A run executes](agent.md#57-a-run-executes) | background run in the agent service | `agent/src/agent/app/graph.py` |
| 58 | [Approve, edit or reject the proposed action](agent.md#58-approve-edit-or-reject-the-proposed-action) | `POST .../agent/tasks/{task}/decision` | `Decide`, graph step `approval` |
| 59 | [Execute the approved action](agent.md#59-execute-the-approved-action) | MCP tool `save_draft` | `ExecuteApprovedDraft`, `SaveText` |
| 60 | [Resume after a crash or outage](agent.md#60-resume-after-a-crash-or-outage) | `POST .../agent/tasks/{task}/resume` | `ResumeTask`, `Runs.resume` |
| 61 | [Cancel a task](agent.md#61-cancel-a-task) | `POST .../agent/tasks/{task}/cancel` | `CancelTask` |
| 62 | [Agent evaluation](agent.md#62-agent-evaluation) | `make agent-eval` | `agent/eval/run.py` |
| 63 | [A rate limit reaches the caller](chat.md#63-a-rate-limit-reaches-the-caller) | gateway 429 during chat, MCP tools or an agent run | `RateLimitedError`, `ragclient.RetryDelay`, `RATE_LIMIT_RETRY` |
| 64 | [A question as one trace](operations.md#64-a-question-as-one-trace) | every traced request | `internal/platform/telemetry`, `rag/src/rag/infra/telemetry.py` |
| 65 | [Metrics scrape and alerts](operations.md#65-metrics-scrape-and-alerts) | Prometheus, every 10 s | `observability/prometheus.yaml`, `alerts.yaml` |
| 66 | [Question and answer safety checks](operations.md#66-question-and-answer-safety-checks) | every question, every agent goal | `rag/app/answering.py` `_check_question`, `_support` |
| 67 | [Flagging injected instructions at indexing](operations.md#67-flagging-injected-instructions-at-indexing) | every indexed chunk | `rag/domain/injection.py`, `Indexer._chunks` |
| 68 | [PII redaction before an external provider](operations.md#68-pii-redaction-before-an-external-provider) | chat or embedding call on an external route | `gateway/internal/llm/domain/redact.go` |
| 69 | [Embedding cache](operations.md#69-embedding-cache) | every embedding call | `gateway/internal/llm/app/service.go` `Embed` |
| 70 | [Answer cache](operations.md#70-answer-cache) | a first question in a conversation | `rag/app/answering.py` `answer`, `domain/answer.py` `answer_cache_key` |
| 71 | [Monthly budget](operations.md#71-monthly-budget) | every chat or embedding call | `gateway/internal/llm/app/service.go` `allowedRoutes` |
| 72 | [Audit trail](operations.md#72-audit-trail) | an audited change; `GET .../audit-events` | `api/internal/auditlog`, `api/internal/audit` |
| 73 | [Backup and restore drill](operations.md#73-backup-and-restore-drill) | `make backup`, `make restore-drill` | `scripts/backup.sh`, `scripts/restore-drill.sh` |
| 74 | [Agent checkpoint cleanup](operations.md#74-agent-checkpoint-cleanup) | `make agent-cleanup` | `agent/src/agent/cleanup.py` |
| 75 | [Dead jobs requeued](operations.md#75-dead-jobs-requeued) | `make dead-jobs` | `scripts/deadjobs` |
| 76 | [HTTPS through Caddy](platform.md#76-https-through-caddy) | any request to `https://localhost:8443` or `:9443` | `https/Caddyfile`, `internal/platform/httpserver/proxy.go` |

## Components

```mermaid
flowchart LR
    Browser["Browser<br/>web UI"]
    MCPClient["MCP client<br/>Claude Desktop, IDE, agent"]
    MCP["MCP server (Go)<br/>streamable HTTP /mcp"]
    subgraph API["Core API (Go)"]
        HTTP["HTTP handlers<br/>+ middleware"]
        Worker["Outbox worker<br/>+ upload sweep<br/>(goroutines)"]
    end
    RAG["RAG server<br/>(Python, gRPC)"]
    Ingest["RAG ingestion worker<br/>(Python)"]
    GW["LLM Gateway (Go)<br/>OpenAI-format API"]
    PG[("Postgres<br/>users, workspaces, documents,<br/>outbox, AI settings, LLM usage,<br/>search index state, conversations,<br/>MCP tokens")]
    Redis[("Redis<br/>token revocation list,<br/>gateway rate limits,<br/>ingestion stream")]
    Qdrant[("Qdrant<br/>chunk vectors")]
    S3[("Object storage<br/>RustFS / Amazon S3")]
    Local["Local models<br/>Ollama (laptop),<br/>vLLM (own GPU)"]
    External["External providers<br/>NVIDIA NIM, Anthropic"]

    Browser -->|"JSON over HTTPS + cookies"| HTTP
    MCPClient -->|"MCP + member's token"| MCP
    MCP -->|"/v1/mcp/*, same token"| HTTP
    Browser -->|"presigned PUT / GET"| S3
    HTTP --> PG
    HTTP --> Redis
    HTTP -->|"HEAD, presign"| S3
    HTTP -->|"gRPC"| RAG
    Worker --> PG
    Worker -->|"read, delete"| S3
    Worker -->|"XADD rag:ingest"| Redis
    Redis -->|"XREADGROUP"| Ingest
    Ingest -->|"read document, record index state"| PG
    Ingest -->|"read file"| S3
    Ingest -->|"embed passages"| GW
    Ingest -->|"upsert, delete"| Qdrant
    RAG -->|"embed question, stream answer"| GW
    RAG -->|"search"| Qdrant
    RAG -->|"access re-check"| PG
    GW -->|"AI settings, usage"| PG
    GW -->|"rate limit"| Redis
    GW --> Local
    GW -->|"only if the workspace allows"| External
```

## Adding or changing a flow

- Put it in the file of its area, with the next free number (never reuse or renumber one).
- Heading `### N. Name`, then one or two sentences naming the code (`path` and function), then
  the diagram. Use `autonumber`, short participant aliases, and `alt` for every error branch the
  handler returns.
- Add a row to the table above, and update [docs/database.md](../database.md) if the flow adds
  or changes stored data.
