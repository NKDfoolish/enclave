# Components (inside each service)

C4 level 3: the building blocks inside each container from [architecture.md](architecture.md),
how they depend on each other, and the domain model they share. For the layering rule itself see
[ADR 0001](adr/0001-go-code-structure.md); for behaviour over time see [flows/](flows/README.md).

- [1. The layering rule](#1-the-layering-rule)
- [2. Core API](#2-core-api)
- [3. Shared Go platform](#3-shared-go-platform)
- [4. LLM Gateway](#4-llm-gateway)
- [5. RAG service](#5-rag-service)
- [5a. MCP server](#5a-mcp-server)
- [5b. Agent service](#5b-agent-service)
- [6. Domain model](#6-domain-model)
- [7. Contracts between services](#7-contracts-between-services)

---

## 1. The layering rule

Every service, in Go and in Python, splits each bounded context into the same four layers.
Dependencies point inward; `domain` imports nothing from the other layers.

```mermaid
flowchart LR
    transport["<b>transport</b><br/>HTTP / gRPC handlers:<br/>decode, call app, map errors"]
    app["<b>app</b><br/>use cases: permission checks,<br/>orchestration; declares the<br/>interfaces (ports) it needs"]
    domain["<b>domain</b><br/>types, rules, sentinel errors;<br/>pure, no I/O"]
    infra["<b>infra</b><br/>adapters: Postgres (sqlc), Redis,<br/>S3, gRPC/HTTP clients"]
    cmd["<b>cmd/ · main.py</b><br/>the only place that builds<br/>concrete types and wires them"]

    transport --> app --> domain
    infra --> domain
    infra -. "implements ports of" .-> app
    cmd -. "constructs" .-> transport
    cmd -. "constructs" .-> infra
```

| Layer | May import | Example |
|---|---|---|
| `domain` | standard library only | `document/domain`: `Visibility`, `IsVisibleTo(role)`, `ErrNotFound` |
| `app` | `domain`, other contexts' `app` (through a small interface it declares) | `document/app.Service.Update` checks the role, then calls `Repository.UpdateDetails` |
| `infra` | `domain`, generated `infra/db`, drivers | `document/infra.Repository` runs the sqlc queries and the outbox insert in one transaction |
| `transport` | `app`, `domain` | `document/transport.Handler.update` parses JSON, maps `ErrForbidden` → 403 |

Why it matters: a use case can be tested with small hand-written fakes for its ports, and swapping
an adapter (e.g. RustFS → S3) touches only `infra` and `cmd`.

## 2. Core API

`api/`. One process, six bounded contexts plus shared helpers. Wiring: `api/cmd/api/main.go`;
every route: `api/cmd/api/routes.go`.

```mermaid
flowchart TB
    subgraph http ["HTTP layer"]
        mw["httpserver middleware<br/>RequestID → AccessLog → Recover"]
        mux["ServeMux (routes.go)"]
        auth["identity.RequireAuth<br/>(middleware)"]
        webui["web.Handler<br/>embedded UI + CSP"]
    end

    subgraph identity ["identity"]
        idT["transport<br/>/v1/auth/*, /v1/me"]
        idA["app.Service<br/>register, login, refresh,<br/>logout, Authenticate"]
        idI["infra<br/>Postgres users · Redis revocations"]
    end
    subgraph workspace ["workspace"]
        wsT["transport<br/>workspaces, members,<br/>invitations, ai-settings"]
        wsA["app.Service<br/>MemberRole, Invite, Accept,<br/>ChangeRole, AISettings ..."]
        wsI["infra<br/>Postgres"]
    end
    subgraph document ["document"]
        docT["transport<br/>documents, download"]
        docA["app.Service<br/>CreateUpload, List, Update,<br/>Delete, Readable + job handlers"]
        docI["infra<br/>Postgres + outbox · SearchIndex (Redis)"]
    end
    subgraph chat ["chat"]
        chT["transport<br/>conversations, SSE ask"]
        chA["app.Service<br/>Start, Get, Ask"]
        chI["infra<br/>Postgres · Answerer (gRPC)"]
    end
    subgraph mcpaccess ["mcpaccess"]
        mcT["transport<br/>mcp-tokens (cookie),<br/>/v1/mcp/* (MCP token)"]
        mcA["app.Service<br/>CreateToken, ListTokens, RevokeToken,<br/>Authenticate, Search, ReadDocument"]
        mcI["infra<br/>Postgres tokens · Library (gRPC)"]
    end
    subgraph agentctx ["agent"]
        agT["transport<br/>agent/tasks, decision,<br/>resume, cancel"]
        agA["app.Service<br/>StartTask, GetTask, Decide,<br/>ResumeTask, CancelTask,<br/>ExecuteApprovedDraft"]
        agI["infra<br/>Postgres tasks, approvals ·<br/>Runner (HTTP to agent service)"]
    end

    bg["Background goroutines<br/>outbox.Worker · upload sweep ticker"]
    ragc["ragclient<br/>gRPC client + service token"]
    store["objectstore<br/>S3 client, presign"]

    mw --> mux
    mux --> webui
    mux --> idT
    mux --> auth
    auth --> wsT & docT & chT
    auth --> mcT
    auth --> agT
    agT --> agA --> agI
    agA -->|"Memberships.MemberRole"| wsA
    agA -->|"Tokens.CreateAgentToken,<br/>RevokeTaskTokens"| mcA
    agA -->|"Documents.SaveText"| docA
    mcA -->|"Drafts.ExecuteApprovedDraft<br/>(adapter in routes.go)"| agA
    mux -->|"/v1/mcp/* (own bearer check)"| mcT
    auth -->|"Authenticate"| idA
    idT --> idA --> idI
    wsT --> wsA --> wsI
    docT --> docA --> docI
    chT --> chA --> chI
    mcT --> mcA --> mcI
    mcA -->|"Memberships.MemberRole,<br/>Policies.MCPClientsAllowed"| wsA
    mcA -->|"Documents.GetDocument"| docA
    mcI --> ragc
    docA -->|"Memberships.MemberRole"| wsA
    chA -->|"Memberships.MemberRole"| wsA
    chA -->|"Documents.Readable"| docA
    docA --> store
    chI --> ragc
    bg -->|"validate_upload, delete_object,<br/>sync_search_index"| docA
```

| Context | Owns | Depends on | Key rules it enforces |
|---|---|---|---|
| `identity` | users, login tokens | — | argon2id, constant-time login, refresh rotation and reuse detection ([ADR 0002](adr/0002-jwt-authentication.md)), failed-login limits in Redis ([ADR 0016](adr/0016-login-throttling.md)) |
| `workspace` | workspaces, memberships, invitations, AI settings | — | roles, last admin, invitation lifecycle; **the** answer to "what is this caller's role here?" |
| `document` | documents, stored files, index sync | `workspace` (role) | who may see or change a document; status machine; outbox jobs ([ADR 0003](adr/0003-document-storage.md)) |
| `chat` | conversations, messages | `workspace` (role), `document` (readable now?), RAG (answers) | owner-only conversations, hiding answers whose sources became unreadable ([ADR 0005](adr/0005-rag-and-qa.md)) |
| `mcpaccess` | MCP tokens (client and agent kinds) | `workspace` (role, MCP policy), `document` (may this member read it?), RAG (search, document text), `agent` (execute an approved draft) | owner-only tokens; token → member's *current* role on every call; policy checked on every call for client tokens; `save_draft` only for an agent token of the same task ([ADR 0008](adr/0008-mcp-server.md), [ADR 0009](adr/0009-agent.md)) |
| `audit` | the audit trail (`audit_events`) | `workspace` (role) | only admins read it; rows come only from `audit.record` outbox jobs, inserted once per event ID ([ADR 0015](adr/0015-audit-trail.md)) |
| `agent` | agent tasks, approvals | `workspace` (membership), `mcpaccess` (mint and revoke task tokens), `document` (`SaveText`), the agent service (runs) | owner-only tasks; approval bound to the inputs hash; idempotent execution by a derived document ID; cancelled tasks accept nothing ([ADR 0009](adr/0009-agent.md)) |

`mcpaccess` and `agent` depend on each other in opposite directions (`agent` mints tokens;
`mcpaccess` forwards `save_draft` to `agent`). Each declares the small interface it needs, and
`routes.go` connects them (`newAgent`, `draftsAdapter`), so neither package imports the other's
`app` and there is no import cycle.

Contexts never read each other's tables. When `chat` needs to know whether a document is still
readable it calls `document/app.Readable` through its own one-method interface `Documents`.

Other packages in `api/internal/`:

| Package | Purpose |
|---|---|
| `auditlog` | `Event`, the audited `Action` names and `NewJob`, which turns an event into an `audit.record` outbox job. `workspace`, `document`, `mcpaccess` and `agent` build one per audited command and pass it to their repository, which enqueues it in the change's transaction ([ADR 0015](adr/0015-audit-trail.md)). |
| `authn` | The `Principal` (user ID, email) put in the request context by `RequireAuth`; shared by every context. |
| `config` | Reads and validates every `API_*` setting at startup, reporting all problems at once. |
| `diagnostics` | `/healthz` and the debug RAG ping. |
| `ragclient` | gRPC client for `rag.v1.RagService` with the service token and deadlines (`Answer` streams; `Search` and `DocumentText` get a 30 s deadline). `RetryDelay` reads the `RetryInfo` detail of a `RESOURCE_EXHAUSTED` status, so `chat` and `mcpaccess` can answer 429 with `Retry-After` ([ADR 0010](adr/0010-rate-limit-errors.md)). `IsQuestionBlocked` recognises the `ErrorInfo{QUESTION_BLOCKED}` of a question the safety check refused ([ADR 0012](adr/0012-guardrails.md)). |

## 3. Shared Go platform

`internal/platform/`: plumbing used by both Go services. A package moves here when a second
service needs it.

| Package | Purpose | Used by |
|---|---|---|
| `httpserver` | Middleware chain, `TrustedProxies` (client address behind a known proxy, [ADR 0018](adr/0018-local-https.md)), `ReadJSON`, `WriteJSON`, `WriteError`, graceful `Run` | Core API, gateway, MCP server |
| `postgres` | Opens the pgx pool; recognises Postgres errors (unique violation, ...) for infra to translate | Core API, gateway |
| `redis` | Opens the go-redis client for short-lived shared state | Core API, gateway |
| `outbox` | `Enqueue(tx, job)` and the leasing `Worker` ([flow 27](flows/outbox.md)); stores the enqueuing trace with the job and runs it in a child span; `RegisterMetrics` counts runs and reports the queue (pending, dead, oldest) on each scrape | Core API |
| `objectstore` | S3 client: presign PUT/GET, HEAD, GET, DELETE | Core API |
| `securetoken` | Random token + SHA-256 hash (invitation links, MCP tokens) | Core API |
| `email` | Normalise and validate an address | Core API |
| `env` | Reads environment variables and collects every problem, so startup reports all of them at once | every service's config |
| `telemetry` | `SetupTracing` (OTLP exporter + W3C propagator), `HTTPTracing` and `TracedTransport`/`ExternalTransport` (spans in and out), `HTTPMetrics` (RED metrics per route), `NewRegistry` and `ServeMetrics` (a private `/metrics` listener), `LogHandler` (adds `trace_id` to log lines). [ADR 0011](adr/0011-observability.md) | Core API, gateway, MCP server |
| `testenv` | Gives integration tests the real Postgres, Redis and storage from `TEST_*` variables; skips locally if missing, fails in CI | integration tests |

## 4. LLM Gateway

`gateway/`. One bounded context, `llm`. Wiring: `gateway/cmd/gateway/main.go`; aliases and
routes: `gateway/catalog.json`.

```mermaid
flowchart LR
    caller["RAG server / worker<br/>eval"]
    subgraph gw ["gateway"]
        t["<b>transport</b><br/>ServiceAuth (Bearer)<br/>/v1/chat/completions (SSE or JSON)<br/>/v1/embeddings · /v1/models"]
        a["<b>app.Service</b><br/>validate → resolve alias → filter routes by policy<br/>→ rate limit → attempt route 1, 2, ...<br/>first-token timeout · usage accounting"]
        d["<b>domain</b><br/>Catalog, Alias, Route, Provider, Price<br/>Policy, Chunk, Usage, ProviderError<br/>RedactPII"]
        subgraph infra ["infra"]
            oa["openai adapter<br/>net/http + SSE reader"]
            an["anthropic adapter<br/>official SDK"]
            pgI["Postgres<br/>Policy, RecordUsage"]
            rl["RateLimiter<br/>Redis Lua token bucket"]
        end
    end
    caller --> t --> a --> d
    a -->|"ChatProvider / Embedder"| oa & an
    a -->|"Policies, UsageRecorder"| pgI
    a -->|"RateLimiter"| rl
    oa --> ollama["Ollama · vLLM · NVIDIA · OpenAI"]
    an --> anth["Anthropic"]
```

The ports `app` declares (`app/service.go`): `ChatProvider`, `Embedder`, `Policies`,
`RateLimiter`, `UsageRecorder`, `ChatOutput`. `ChatOutput` is how streaming stays out of the
use case: `transport` passes an `sseOutput` (streams) or a `collectOutput` (one JSON body), and
`app` only calls `Begin(route)` and `Write(chunk)`. Calling `Begin` is the commit point after
which no fallback happens ([flows 29–33](flows/gateway.md)).

`app` also declares `Metrics` (`ObserveCall`, `ObserveFallback`, `ObserveRateLimited`), which
`infra/metrics.go` implements with Prometheus counters and histograms (calls by outcome, tokens,
cost, duration, time to first token, fallbacks, rate-limited requests; labels are aliases and
providers, never workspaces). Each provider attempt runs in a client span named after the
OpenTelemetry GenAI conventions (`chat llama3.2:3b`, attributes `gen_ai.*` and `enclave.*`).
Providers inside Enclave get the trace headers; external ones get none
(`telemetry.ExternalTransport`).

Monthly budget ([ADR 0014](adr/0014-workspace-budgets.md)): `infra.Policies` loads the cap and
the month's spend with the AI settings into `domain.Policy`; `allowedRoutes` keeps only routes
whose `Price.IsFree()` once `Policy.IsOverBudget()`, or returns `domain.ErrBudgetExceeded`
(402). In the RAG service it becomes `BudgetExceededError`, in the Core API
`ragclient.IsBudgetExceeded` → `chat` `ErrBudgetExceeded` (flow 71).

Embedding cache ([ADR 0013](adr/0013-exact-match-caches.md)): `app` declares `EmbeddingCache`
(`Vectors`, `Store`), implemented by `infra/embeddingcache.go` on Redis. `Embed` looks every
input up by `domain.EmbeddingCacheKey`, sends only the misses to the provider and takes a
rate-limit token only then ([flow 69](flows/operations.md#69-embedding-cache)).

Guardrails ([ADR 0012](adr/0012-guardrails.md)): `domain/redact.go` replaces e-mail addresses,
card, ID and phone numbers with placeholders; `app.Service` applies it to an external route's
copy of a chat or embedding request when `Policy.RedactsFor(provider)` (the workspace's
`redact_pii`), and counts replacements with `Metrics.ObserveRedactions`. `ChatRequest` carries
`Logprobs`/`TopLogprobs` and the `context` role, which the openai adapter passes through and
the anthropic adapter refuses; that is what lets the safety model (`guard-local`) be called like
any chat alias.

The same openai adapter serves every OpenAI-compatible server, including Enclave's own vLLM
servers (providers `vllm-chat`, `vllm-embed`). Their address comes from `base_url_env` when set
(`config.ProviderConfig.EffectiveBaseURL`), so the catalog does not change between a laptop, a
GPU host and AWS ([flow 48](flows/inference.md#48-self-hosted-model-call)).

### Inference benchmark (`inference/`, Part 5)

Not a running service: `compose.gpu.yaml` starts vLLM on a GPU host, and the `benchmark`
package measures any OpenAI-compatible server directly ([flow 50](flows/inference.md#50-benchmark-a-model-server)).

| Module | Job |
|---|---|
| `benchmark/workload.py` | The fixed RAG-shaped prompts and passages, so runs are comparable |
| `benchmark/client.py` | `ModelServer`: streamed chat with time to first token, embeddings, over plain `httpx` |
| `benchmark/stats.py` | Pure maths: percentiles, throughput, $/M tokens, break-even rate |
| `benchmark/report.py` | Markdown report and raw JSON |
| `benchmark/__main__.py` | CLI: concurrency levels in a thread pool |

## 5. RAG service

`rag/src/rag/`, two entry points sharing the same layers. `app` declares what it needs as
`typing.Protocol`s and never imports `infra`; `main.py` and `worker.py` wire concrete classes in.

```mermaid
flowchart TB
    subgraph entry ["Entry points"]
        main["main.py<br/>gRPC server"]
        worker["worker.py<br/>stream consumer loop"]
        reindex["reindex.py<br/>queue every ready document"]
    end
    subgraph transport ["transport"]
        grpc["grpc_server.RagService<br/>Ping, Answer (stream),<br/>Search, DocumentText<br/>service-token check"]
    end
    subgraph app ["app"]
        answerer["Answerer<br/>check question → retrieve → number sources<br/>→ stream answer → cited numbers → check support"]
        indexer["Indexer.sync<br/>reconcile one document"]
        retriever["Retriever.passages<br/>embed → search → threshold<br/>→ Postgres re-check"]
        library["Library<br/>search, document_text<br/>(MCP tools)"]
    end
    subgraph domain ["domain"]
        dAns["answer.py<br/>Passage, Source, Turn,<br/>build_messages, cited_numbers"]
        dChunk["chunks.py<br/>Section, Chunk, chunk_sections"]
        dDoc["documents.py<br/>DocumentRecord, IndexState,<br/>ParseError, GatewayError"]
        dSafe["safety.py, injection.py<br/>thresholds, QuestionBlockedError,<br/>looks_like_injection"]
    end
    subgraph infra ["infra"]
        gwc["gateway.Gateway<br/>OpenAI client → LLM Gateway"]
        vec["vectors.VectorStore<br/>Qdrant"]
        pgR["postgres.Documents<br/>read documents, access check,<br/>document_index, advisory lock"]
        st["storage.ObjectStore<br/>boto3 S3"]
        parse["parsing.parse_document<br/>PDF, DOCX, Markdown"]
        q["queue.IngestQueue<br/>Redis Stream, group, dead letter"]
    end

    main --> grpc --> answerer
    grpc --> library
    answerer --> retriever
    library --> retriever
    library -->|"DocumentRecords, FileSource, parse"| pgR & st
    worker --> q
    worker --> indexer
    reindex --> q
    answerer --> dAns & dSafe
    indexer --> dChunk & dDoc & dSafe
    answerer -->|"RiskScorer"| gwc
    answerer -->|"ChatModel"| gwc
    retriever -->|"Embedder"| gwc
    retriever -->|"PassageSearch"| vec
    retriever -->|"AccessCheck"| pgR
    indexer -->|"DocumentSource"| pgR
    indexer -->|"FileSource"| st
    indexer -->|"parse"| parse
    indexer -->|"Embedder"| gwc
    indexer -->|"ChunkIndex"| vec
```

Telemetry ([ADR 0011](adr/0011-observability.md)): `infra/telemetry.py` installs the tracer
provider, the httpx instrumentation (Qdrant calls) and the `trace_id` log filter, and serves
`/metrics` (server `:9104`, worker `:9105`). The gRPC server's interceptor continues the Core
API's trace; `Answerer` adds `retrieve` and `generate` spans; `infra/gateway.py` sends the
`traceparent` header itself, because openai 3 uses `httpx2`. `transport/metrics.py` counts
answers and searches by outcome; `worker.py` counts document syncs and starts each message's
span from the `traceparent` in the stream entry; `queue.BacklogCollector` reports the stream's
waiting, pending and dead-letter counts on each scrape.

Guardrails ([ADR 0012](adr/0012-guardrails.md)): `Answerer` takes an optional `RiskScorer`
(`infra/gateway.py` `risk_probability`: one `guard-local` call, P(yes) from the top logprobs).
`_check_question` raises `domain.safety.QuestionBlockedError`, which `grpc_server` turns into
`INVALID_ARGUMENT` + `ErrorInfo{QUESTION_BLOCKED}`; `_support` adds `supported` / `unsupported` /
`unchecked` to `AnswerDone`. A first question's answer is cached ([ADR 0013](adr/0013-exact-match-caches.md)):
`Answerer` takes an optional `AnswerCache` (`infra/answer_cache.py` `CachedAnswers`, Redis), looked
up by `domain.answer.answer_cache_key` after retrieval. `Indexer._chunks` sets `Chunk.suspected_injection` from
`domain.injection.looks_like_injection`, and `VectorStore.search` excludes those points.

## 5a. MCP server

`mcp/` (Part 6, [ADR 0008](adr/0008-mcp-server.md)). A thin Go process with no state and no
credentials: it speaks MCP to clients and forwards each call, with the client's own token, to the
Core API's `/v1/mcp/*` endpoints.

```mermaid
flowchart LR
    client["MCP client"]
    subgraph mcp ["mcp/ (Go)"]
        mw["httpserver middleware<br/>RequestID → forwardRequestID<br/>→ AccessLog → Recover"]
        bearer["auth.RequireBearerToken<br/>(MCP SDK)"]
        verifier["tools.Verifier<br/>GET /v1/mcp/session"]
        stream["mcp.StreamableHTTPHandler<br/>stateless"]
        server["mcp.Server<br/>search_documents, get_document<br/>(tools.toolset)"]
        core["coreapi.Client<br/>HTTP, forwards Bearer + X-Request-ID"]
    end
    api["Core API<br/>mcpaccess"]

    client -->|"POST /mcp"| mw --> bearer
    bearer --> verifier --> core
    bearer --> stream --> server --> core
    core --> api
```

| Package | Purpose |
|---|---|
| `mcp/cmd/mcp` | Config (`MCP_*`), routes (`/mcp`, `/healthz`), graceful shutdown. The composition root. |
| `mcp/internal/tools` | The MCP server: tool definitions with JSON schemas from Go structs, the token verifier, mapping Core API errors to tool errors (`isError`) the model can read, one log line per call without arguments. Declares the `Core` interface it needs. |
| `mcp/internal/coreapi` | HTTP client for `/v1/mcp/*`: one request per call, the caller's token, a size limit on responses, Core API error bodies turned into `APIError`. |

The verifier puts the token's kind in `TokenInfo.Extra`; the streamable handler then picks one of
two servers per request: client tokens get the two read-only tools, agent tokens also get
`save_draft` (`NewAgentServer`).

## 5b. Agent service

`agent/` (Part 7, [ADR 0009](adr/0009-agent.md)). Python, same layering as `rag/`: `domain` (pure),
`app` (graph and runs, with `Protocol`s for what they need), `infra` (adapters), `transport`
(HTTP); `main.py` wires them.

```mermaid
flowchart LR
    api["Core API<br/>agent context"]
    subgraph agent ["agent/ (Python)"]
        http["transport/http.py<br/>FastAPI, service token"]
        runs["app/runs.py · Runs<br/>start, resume, cancel, view,<br/>background tasks"]
        graph["app/graph.py<br/>LangGraph StateGraph<br/>plan → … → execute"]
        dom["domain/<br/>actions (policy, args_hash),<br/>run (statuses, limits, errors)"]
        cp["infra/checkpoints.py<br/>AsyncPostgresSaver"]
        tools["infra/mcp_tools.py<br/>McpTools (MCP client)"]
        gwc["infra/gateway.py<br/>Gateway (async openai)"]
    end
    mcp["MCP server"]
    gw["LLM Gateway"]
    pg[("Postgres<br/>agent_checkpoints")]

    api --> http --> runs --> graph
    graph --> dom
    graph --> cp --> pg
    graph -->|"DocumentTools"| tools --> mcp
    graph -->|"ChatModel"| gwc --> gw
```

| Module | Purpose |
|---|---|
| `domain/actions.py` | The approval policy (`requires_approval`; unknown actions need approval) and `args_hash`, identical to Go's `ArgsHash`. |
| `domain/safety.py` | The goal check's risks and thresholds (the same as the RAG service's). |
| `domain/run.py` | Run statuses, `Limits`, and the error kinds: `RunFailedError` (ends the run), `TransientError` (stops it, resumable) and its `RateLimitedError`, which the graph's `RetryPolicy` retries first. |
| `app/graph.py` | The graph: state schema, the nine steps, limit accounting, conditional edges to END. Declares `DocumentTools` and `ChatModel`. The MCP token lives in `RunContext` (runtime context, never checkpointed). |
| `app/prompts.py` | One narrow prompt per model step. |
| `app/runs.py` | One background `asyncio.Task` per executing run; derives a run's status from its checkpoint and from what this process knows (executing, cancelled). |
| `infra/mcp_tools.py` | MCP client over streamable HTTP with the task's token; maps 401/403 to `RunFailedError`, a tool error saying "rate limit" to `RateLimitedError`, outages to `TransientError`. |
| `infra/gateway.py` | Chat completions with the agent's gateway token; reads the cost header; 429 becomes `RateLimitedError`. `risk_probability` calls the safety model (`guard-local`) for the goal check in `plan` ([ADR 0012](adr/0012-guardrails.md)). |
| `infra/checkpoints.py` | Connection pool with `search_path=agent_checkpoints`; runs the library's `setup()`. |
| `transport/http.py` | `/runs` API for the Core API (`runner.go` is its client). |
| `app/metrics.py` | Prometheus counters: runs by the status they stopped in, steps by outcome, step duration. Every step runs in an `agent step <name>` span, every run in an `agent run` span. |
| `infra/telemetry.py` | Tracer provider, `trace_id` log filter, `/metrics` on `:9106`. The gateway and MCP clients add `traceparent` themselves (both use `httpx2`). |
| `eval/` | Sample policies, fixed cases, and the end-to-end runner (`make agent-eval`). |

## 6. Domain model

The concepts, independent of how they are stored (the tables are in
[database.md](database.md#relationships)). Names follow the Go domain packages.

```mermaid
classDiagram
    direction LR
    class User {
        id
        email
        displayName
    }
    class Workspace {
        id
        name
    }
    class Membership {
        role: Role
        joinedAt
    }
    class Role {
        <<enumeration>>
        admin
        staff
        client
        CanManageMembers()
        CanViewMembers()
        CanManageAISettings()
    }
    class Invitation {
        email
        role: Role
        expiresAt
        IsOpen(now)
    }
    class AISettings {
        externalProviders[]
        mcpClientsAllowed
        redactPII
        monthlyBudgetMicroUSD
        spentThisMonthMicroUSD
    }
    class MCPToken {
        name
        expiresAt
        revokedAt
        lastUsedAt
    }
    class Document {
        title
        filename
        contentType
        sizeBytes
        visibility: Visibility
        status: Status
        index: IndexStatus
        IsVisibleTo(role)
        IsDownloadable()
    }
    class Visibility {
        <<enumeration>>
        internal
        client_common
    }
    class Status {
        <<enumeration>>
        uploading
        processing
        ready
        failed
    }
    class Conversation {
        title
        updatedAt
    }
    class Message {
        role: user | assistant
        content
        grounded
        hidden
        sourceDocumentIDs[]
    }
    class Citation {
        number
        title
        page
        section
        snippet
    }
    class Chunk {
        index
        text
        page
        heading
    }

    User "1" -- "*" Membership
    Workspace "1" -- "*" Membership
    Membership --> Role
    Workspace "1" -- "*" Invitation
    Workspace "1" -- "0..1" AISettings
    Membership "1" -- "*" MCPToken : acts as (≤ 5 live)
    Workspace "1" -- "*" Document
    Document --> Visibility
    Document --> Status
    Document "1" -- "*" Chunk : indexed as (Qdrant)
    Workspace "1" -- "*" Conversation
    User "1" -- "*" Conversation : owns
    Conversation "1" -- "*" Message
    Message "1" -- "*" Citation
    Citation --> Document : cites
```

Invariants worth knowing:

- A workspace always has at least one admin.
- A user has at most one role per workspace, and at most one open invitation per email per workspace.
- A document is downloadable, searchable and citable only when `ready`; a client sees it only
  when it is also `client_common`.
- A conversation is visible to its owner only. An answer is `hidden` for a reader who cannot read
  every document in its `sourceDocumentIDs` now.
- A chunk belongs to exactly one embedding model's collection; chunks of two models are never mixed.
- An MCP token works only while it is live, its owner is still a member, and the workspace allows
  MCP clients; it carries no role of its own. An agent token belongs to one task, ignores the MCP
  policy, and dies with the task's cancellation or after 30 minutes.
- An agent task belongs to one member. Its proposed action runs only if an approval of exactly
  its inputs exists; one approved action creates at most one document.

## 7. Contracts between services

| From → to | Contract | Defined in |
|---|---|---|
| Browser → Core API | REST + JSON, cookies, SSE for answers | [README endpoint table](../README.md#core-api-endpoints), [conventions](conventions.md#http-api) |
| MCP client → MCP server | MCP over streamable HTTP at `/mcp`, `Authorization: Bearer enc_mcp_...`; tools `search_documents`, `get_document` (+ `save_draft` for agent tokens) | [ADR 0008](adr/0008-mcp-server.md), [mcp/README.md](../mcp/README.md) |
| MCP server → Core API | REST + JSON `/v1/mcp/session`, `/v1/mcp/search`, `/v1/mcp/documents/{id}`, `/v1/mcp/drafts` with the member's token | [MCP flows](flows/mcp.md), [agent flows](flows/agent.md) |
| Core API → agent service | REST + JSON `POST /runs`, `GET /runs/{task}`, `POST /runs/{task}/resume`, `POST /runs/{task}/cancel`; `Authorization: Bearer <AGENT_SERVICE_TOKEN>` | `agent/src/agent/transport/http.py`, `api/internal/agent/infra/runner.go` |
| Agent service → MCP server | MCP over streamable HTTP with the task-scoped token | [agent flows](flows/agent.md) |
| Core API → RAG server | gRPC `enclave.rag.v1.RagService` (`Ping`, `Answer` server stream, `Search`, `DocumentText`); a rate limit is `RESOURCE_EXHAUSTED` with a `google.rpc.RetryInfo` detail | [`proto/enclave/rag/v1/rag.proto`](../proto/enclave/rag/v1/rag.proto) (`make proto`), [ADR 0010](adr/0010-rate-limit-errors.md) |
| RAG, agent → Gateway | OpenAI-format HTTP: `/v1/chat/completions`, `/v1/embeddings`, `/v1/models`; headers `Authorization`, `X-Enclave-Workspace-ID`, `X-Request-ID`; non-streamed responses carry `X-Enclave-Cost-Microusd` | [ADR 0004](adr/0004-llm-gateway.md), [gateway flows](flows/gateway.md) |
| Core API → ingestion worker | Redis Stream `rag:ingest`, one field `document_id` | [database.md › Redis](database.md#redis) |
| Gateway → providers | OpenAI chat/embeddings wire format (Ollama, vLLM, NVIDIA); Anthropic Messages API via SDK | `gateway/internal/llm/infra/{openai,anthropic}` |
| Services → Postgres | Shared schema, one writer per table | [database.md](database.md#who-owns-which-table) |
