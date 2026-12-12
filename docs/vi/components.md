# Thành phần (bên trong từng service)

C4 level 3: các khối cấu thành bên trong từng container từ [architecture.md](architecture.md),
cách chúng phụ thuộc vào nhau, và domain model dùng chung. Để xem quy tắc phân tầng, tham khảo
[ADR 0001](adr/0001-go-code-structure.md); để xem hành vi theo thời gian, tham khảo [flows/](flows/README.md).

- [1. Quy tắc layering](#1-quy-tắc-layering)
- [2. Core API](#2-core-api)
- [3. Shared Go platform](#3-shared-go-platform)
- [4. LLM Gateway](#4-llm-gateway)
- [5. RAG service](#5-rag-service)
- [5a. MCP server](#5a-mcp-server)
- [5b. Agent service](#5b-agent-service)
- [6. Domain model](#6-domain-model)
- [7. Contracts giữa các service](#7-contracts-giữa-các-service)

---

## 1. Quy tắc layering

Mọi service, cả ở Go lẫn Python, đều chia mỗi bounded context thành cùng bốn tầng (layer).
Chiều phụ thuộc luôn hướng vào trong; `domain` không import bất cứ thứ gì từ các tầng khác.

```mermaid
flowchart LR
    transport["<b>transport</b><br/>HTTP / gRPC handlers:<br/>decode, gọi app, map lỗi"]
    app["<b>app</b><br/>use cases: kiểm tra quyền,<br/>điều phối; khai báo các<br/>interface (ports) cần dùng"]
    domain["<b>domain</b><br/>types, rules, sentinel errors;<br/>thuần túy, không I/O"]
    infra["<b>infra</b><br/>adapters: Postgres (sqlc), Redis,<br/>S3, gRPC/HTTP clients"]
    cmd["<b>cmd/ · main.py</b><br/>nơi duy nhất khởi tạo<br/>concrete types và nối chúng lại"]

    transport --> app --> domain
    infra --> domain
    infra -. "implement các port của" .-> app
    cmd -. "khởi tạo" .-> transport
    cmd -. "khởi tạo" .-> infra
```

| Layer | Được phép import | Ví dụ |
|---|---|---|
| `domain` | chỉ standard library | `document/domain`: `Visibility`, `IsVisibleTo(role)`, `ErrNotFound` |
| `app` | `domain`, `app` của context khác (thông qua một interface nhỏ do chính nó khai báo) | `document/app.Service.Update` kiểm tra role, sau đó gọi `Repository.UpdateDetails` |
| `infra` | `domain`, `infra/db` được sinh tự động, các driver | `document/infra.Repository` chạy các sqlc query và lệnh insert vào outbox trong cùng một transaction |
| `transport` | `app`, `domain` | `document/transport.Handler.update` parse JSON, map `ErrForbidden` → 403 |

Lý do quy tắc này quan trọng: một use case có thể được kiểm thử bằng các fake viết tay nhỏ gọn cho
các port của nó, và việc thay thế một adapter (ví dụ: RustFS → S3) chỉ cần đụng tới `infra` và `cmd`.

## 2. Core API

`api/`. Một process duy nhất, gồm sáu bounded context cùng các helper dùng chung. Phần khởi tạo và nối dây (wiring): `api/cmd/api/main.go`;
toàn bộ route: `api/cmd/api/routes.go`.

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
        agI["infra<br/>Postgres tasks, approvals ·<br/>Runner (HTTP tới agent service)"]
    end

    bg["Background goroutines<br/>outbox.Worker · ticker quét upload bỏ dở"]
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
    mcA -->|"Drafts.ExecuteApprovedDraft<br/>(adapter trong routes.go)"| agA
    mux -->|"/v1/mcp/* (kiểm tra bearer riêng)"| mcT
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

| Context | Sở hữu | Phụ thuộc vào | Các quy tắc chính mà context thực thi |
|---|---|---|---|
| `identity` | users, login tokens | — | argon2id, đăng nhập constant-time, refresh rotation và phát hiện tái sử dụng token ([ADR 0002](adr/0002-jwt-authentication.md)), giới hạn đăng nhập thất bại trong Redis ([ADR 0016](adr/0016-login-throttling.md)) |
| `workspace` | workspaces, memberships, invitations, AI settings | — | roles, giữ lại admin cuối cùng, vòng đời invitation; là nguồn trả lời **duy nhất** cho câu hỏi "role của caller này ở đây là gì?" |
| `document` | documents, file lưu trữ, đồng bộ index | `workspace` (role) | ai được xem hoặc sửa document; state machine trạng thái; outbox jobs ([ADR 0003](adr/0003-document-storage.md)) |
| `chat` | conversations, messages | `workspace` (role), `document` (hiện có đọc được không?), RAG (câu trả lời) | conversation chỉ chủ sở hữu mới thấy, ẩn các câu trả lời có nguồn không còn đọc được ([ADR 0005](adr/0005-rag-and-qa.md)) |
| `mcpaccess` | MCP tokens (loại client và agent) | `workspace` (role, chính sách MCP), `document` (thành viên này có được đọc không?), RAG (tìm kiếm, nội dung văn bản của document), `agent` (thực thi bản nháp đã được phê duyệt) | token chỉ chủ sở hữu mới thấy; ánh xạ token → role *hiện tại* của thành viên trên mỗi lệnh gọi; kiểm tra chính sách trên mỗi lệnh gọi đối với client token; `save_draft` chỉ dành cho agent token của cùng task đó ([ADR 0008](adr/0008-mcp-server.md), [ADR 0009](adr/0009-agent.md)) |
| `audit` | nhật ký kiểm toán (`audit_events`) | `workspace` (role) | chỉ admin mới được đọc; các dòng dữ liệu chỉ đến từ các outbox job `audit.record`, chỉ chèn đúng một lần cho mỗi event ID ([ADR 0015](adr/0015-audit-trail.md)) |
| `agent` | agent tasks, approvals | `workspace` (membership), `mcpaccess` (cấp và thu hồi token của task), `document` (`SaveText`), agent service (chạy các run) | task chỉ chủ sở hữu mới thấy; approval gắn chặt với hash của dữ liệu đầu vào; thực thi idempotent nhờ document ID được suy ra tất định; task đã hủy không chấp nhận bất kỳ thao tác nào nữa ([ADR 0009](adr/0009-agent.md)) |

`mcpaccess` và `agent` phụ thuộc lẫn nhau theo hai chiều ngược nhau (`agent` cấp token;
`mcpaccess` chuyển tiếp `save_draft` sang `agent`). Mỗi bên chỉ khai báo interface nhỏ gọn mà nó cần, và
`routes.go` kết nối chúng lại (`newAgent`, `draftsAdapter`), nhờ vậy không package nào phải import `app`
của bên kia và không phát sinh vòng lặp import (import cycle).

Các context không bao giờ đọc trực tiếp bảng của nhau. Khi `chat` cần biết một document hiện có còn
đọc được hay không, nó gọi `document/app.Readable` thông qua interface một phương thức `Documents` của chính nó.

Các package khác trong `api/internal/`:

| Package | Mục đích |
|---|---|
| `auditlog` | `Event`, các tên `Action` được ghi audit và `NewJob` dùng để biến một event thành outbox job `audit.record`. `workspace`, `document`, `mcpaccess` và `agent` tạo một event cho mỗi lệnh cần audit và truyền xuống repository của mình để enqueue ngay trong cùng transaction của thay đổi đó ([ADR 0015](adr/0015-audit-trail.md)). |
| `authn` | Kiểu `Principal` (user ID, email) được `RequireAuth` gắn vào request context; dùng chung cho mọi context. |
| `config` | Đọc và validate toàn bộ biến cấu hình `API_*` lúc khởi động, gom và báo cáo mọi lỗi cùng lúc. |
| `diagnostics` | `/healthz` và debug RAG ping. |
| `ragclient` | gRPC client cho `rag.v1.RagService` kèm service token và các deadline (`Answer` chạy dạng stream; `Search` và `DocumentText` có deadline 30 giây). `RetryDelay` đọc chi tiết `RetryInfo` của status `RESOURCE_EXHAUSTED`, để `chat` và `mcpaccess` trả về 429 kèm header `Retry-After` ([ADR 0010](adr/0010-rate-limit-errors.md)). `IsQuestionBlocked` nhận diện `ErrorInfo{QUESTION_BLOCKED}` đối với câu hỏi bị bước kiểm tra an toàn từ chối ([ADR 0012](adr/0012-guardrails.md)). |

## 3. Shared Go platform

`internal/platform/`: hạ tầng dùng chung cho các Go service. Một package sẽ được chuyển vào đây
khi service thứ hai cần dùng đến nó.

| Package | Mục đích | Được dùng bởi |
|---|---|---|
| `httpserver` | Chuỗi middleware, `TrustedProxies` (xác định địa chỉ client phía sau proxy đáng tin cậy, [ADR 0018](adr/0018-local-https.md)), `ReadJSON`, `WriteJSON`, `WriteError`, graceful `Run` | Core API, gateway, MCP server |
| `postgres` | Mở pgx pool; nhận diện lỗi Postgres (unique violation, ...) để tầng infra chuyển đổi | Core API, gateway |
| `redis` | Mở go-redis client cho trạng thái dùng chung ngắn hạn | Core API, gateway |
| `outbox` | `Enqueue(tx, job)` và `Worker` có cơ chế lease ([flow 27](flows/outbox.md)); lưu trace lúc enqueue cùng với job và chạy job trong một child span; `RegisterMetrics` đếm số lượt chạy và báo cáo trạng thái hàng đợi (pending, dead, cũ nhất) ở mỗi lần scrape | Core API |
| `objectstore` | S3 client: presign PUT/GET, HEAD, GET, DELETE | Core API |
| `securetoken` | Token ngẫu nhiên + SHA-256 hash (cho link invitation, MCP tokens) | Core API |
| `email` | Chuẩn hóa và validate địa chỉ email | Core API |
| `env` | Đọc biến môi trường và gom mọi lỗi lại, để lúc khởi động báo hết một lần | config của mọi service |
| `telemetry` | `SetupTracing` (OTLP exporter + W3C propagator), `HTTPTracing` và `TracedTransport`/`ExternalTransport` (span vào và ra), `HTTPMetrics` (chỉ số RED theo từng route), `NewRegistry` và `ServeMetrics` (listener `/metrics` nội bộ), `LogHandler` (gắn `trace_id` vào các dòng log). [ADR 0011](adr/0011-observability.md) | Core API, gateway, MCP server |
| `testenv` | Cung cấp Postgres, Redis và storage thật từ các biến `TEST_*` cho integration test; bỏ qua ở local nếu thiếu, fail trong CI | integration tests |

## 4. LLM Gateway

`gateway/`. Một bounded context duy nhất: `llm`. Phần wiring: `gateway/cmd/gateway/main.go`; danh sách alias và
route: `gateway/catalog.json`.

```mermaid
flowchart LR
    caller["RAG server / worker<br/>eval"]
    subgraph gw ["gateway"]
        t["<b>transport</b><br/>ServiceAuth (Bearer)<br/>/v1/chat/completions (SSE hoặc JSON)<br/>/v1/embeddings · /v1/models"]
        a["<b>app.Service</b><br/>validate → phân giải alias → lọc route theo policy<br/>→ rate limit → thử route 1, 2, ...<br/>first-token timeout · ghi nhận usage"]
        d["<b>domain</b><br/>Catalog, Alias, Route, Provider, Price<br/>Policy, Chunk, Usage, ProviderError<br/>RedactPII"]
        subgraph infra ["infra"]
            oa["openai adapter<br/>net/http + SSE reader"]
            an["anthropic adapter<br/>SDK chính thức"]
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

Các port mà `app` khai báo (`app/service.go`): `ChatProvider`, `Embedder`, `Policies`,
`RateLimiter`, `UsageRecorder`, `ChatOutput`. `ChatOutput` là cách tách chi tiết streaming ra khỏi
use case: `transport` truyền vào `sseOutput` (stream) hoặc `collectOutput` (gom thành một JSON body), còn
`app` chỉ cần gọi `Begin(route)` và `Write(chunk)`. Gọi `Begin` là điểm commit (commit point), sau đó
sẽ không còn fallback nữa ([flows 29–33](flows/gateway.md)).

`app` cũng khai báo `Metrics` (`ObserveCall`, `ObserveFallback`, `ObserveRateLimited`), được
`infra/metrics.go` hiện thực bằng các counter và histogram của Prometheus (số lượt gọi theo kết quả, số token,
chi phí, thời gian thực thi, time to first token, số lần fallback, số request bị rate-limit; các label là alias và
provider, không bao giờ gắn workspace). Mỗi lần thử gọi một provider chạy trong một client span đặt tên theo
quy ước OpenTelemetry GenAI (`chat llama3.2:3b`, các attribute `gen_ai.*` và `enclave.*`).
Các provider nằm bên trong Enclave nhận được trace header; các provider bên ngoài thì không
(`telemetry.ExternalTransport`).

Ngân sách hàng tháng ([ADR 0014](adr/0014-workspace-budgets.md)): `infra.Policies` tải hạn mức và
chi phí trong tháng cùng với AI settings vào `domain.Policy`; `allowedRoutes` chỉ giữ lại các route
có `Price.IsFree()` một khi `Policy.IsOverBudget()`, hoặc trả về `domain.ErrBudgetExceeded`
(402). Trong RAG service lỗi này trở thành `BudgetExceededError`, còn trong Core API
`ragclient.IsBudgetExceeded` → `chat` `ErrBudgetExceeded` (flow 71).

Embedding cache ([ADR 0013](adr/0013-exact-match-caches.md)): `app` khai báo `EmbeddingCache`
(`Vectors`, `Store`), được hiện thực bởi `infra/embeddingcache.go` trên Redis. `Embed` tra cứu từng
đầu vào bằng `domain.EmbeddingCacheKey`, chỉ gửi các mục bị miss sang provider và chỉ tiêu tốn
rate-limit token khi đó ([flow 69](flows/operations.md#69-embedding-cache)).

Guardrails ([ADR 0012](adr/0012-guardrails.md)): `domain/redact.go` thay thế địa chỉ email,
số thẻ, số định danh cá nhân và số điện thoại bằng các placeholder; `app.Service` áp dụng bước này lên bản sao
của chat hoặc embedding request gửi ra external route khi `Policy.RedactsFor(provider)` bật (`redact_pii`
của workspace), và đếm số lần thay thế qua `Metrics.ObserveRedactions`. `ChatRequest` mang theo
`Logprobs`/`TopLogprobs` và role `context`, được openai adapter chuyển thẳng sang provider còn
anthropic adapter từ chối; điều này cho phép model kiểm tra an toàn (`guard-local`) được gọi giống như
bất kỳ chat alias nào khác.

Cùng một openai adapter phục vụ mọi server tương thích chuẩn OpenAI, bao gồm cả các vLLM server
của riêng Enclave (các provider `vllm-chat`, `vllm-embed`). Địa chỉ của chúng được lấy từ `base_url_env` khi có thiết lập
(`config.ProviderConfig.EffectiveBaseURL`), nên file catalog không cần thay đổi giữa laptop,
GPU host và AWS ([flow 48](flows/inference.md#48-gọi-model-self-hosted)).

### Inference benchmark (`inference/`, Part 5)

Không phải là một service chạy thường trực: `compose.gpu.yaml` khởi chạy vLLM trên một GPU host, còn package
`benchmark` đo hiệu năng trực tiếp với bất kỳ server nào tương thích chuẩn OpenAI ([flow 50](flows/inference.md#50-benchmark-một-model-server)).

| Module | Nhiệm vụ |
|---|---|
| `benchmark/workload.py` | Tập prompt và đoạn trích cố định theo dạng RAG, giúp các lần chạy so sánh được với nhau |
| `benchmark/client.py` | `ModelServer`: gọi chat dạng stream kèm đo time to first token, gọi embeddings, trực tiếp qua `httpx` |
| `benchmark/stats.py` | Toán học thuần túy: các phân vị (percentile), throughput, $/M token, tỷ lệ hòa vốn (break-even rate) |
| `benchmark/report.py` | Xuất báo cáo Markdown và dữ liệu JSON thô |
| `benchmark/__main__.py` | CLI: chạy các mức concurrency khác nhau bằng thread pool |

## 5. RAG service

`rag/src/rag/`, gồm hai entry point chính dùng chung một kiến trúc phân tầng. `app` khai báo những gì nó cần bằng
`typing.Protocol` và không bao giờ import `infra`; `main.py` và `worker.py` sẽ nối các concrete class vào.

```mermaid
flowchart TB
    subgraph entry ["Entry points"]
        main["main.py<br/>gRPC server"]
        worker["worker.py<br/>vòng lặp stream consumer"]
        reindex["reindex.py<br/>đưa mọi document ready vào hàng đợi"]
    end
    subgraph transport ["transport"]
        grpc["grpc_server.RagService<br/>Ping, Answer (stream),<br/>Search, DocumentText<br/>kiểm tra service-token"]
    end
    subgraph app ["app"]
        answerer["Answerer<br/>kiểm tra câu hỏi → retrieve → đánh số nguồn<br/>→ stream câu trả lời → số trích dẫn → kiểm tra support"]
        indexer["Indexer.sync<br/>reconcile một document"]
        retriever["Retriever.passages<br/>embed → search → threshold<br/>→ kiểm tra lại trong Postgres"]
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
        pgR["postgres.Documents<br/>đọc documents, kiểm tra quyền truy cập,<br/>document_index, advisory lock"]
        st["storage.ObjectStore<br/>boto3 S3"]
        parse["parsing.parse_document<br/>PDF, DOCX, Markdown"]
        q["queue.IngestQueue<br/>Redis Stream, consumer group, dead letter"]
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

Telemetry ([ADR 0011](adr/0011-observability.md)): `infra/telemetry.py` cài đặt tracer
provider, instrumentation cho httpx (các lệnh gọi Qdrant) và bộ lọc log `trace_id`, đồng thời phục vụ
`/metrics` (server ở `:9104`, worker ở `:9105`). Interceptor của gRPC server nối tiếp trace từ Core
API; `Answerer` bổ sung hai span `retrieve` và `generate`; `infra/gateway.py` tự gửi
header `traceparent`, vì openai 3 dùng `httpx2`. `transport/metrics.py` đếm số lượng
câu trả lời và lệnh tìm kiếm theo kết quả; `worker.py` đếm số lượt sync document và khởi tạo span cho từng
message từ trường `traceparent` trong entry của stream; `queue.BacklogCollector` báo cáo số lượng message
đang chờ (waiting), đang xử lý (pending) và trong dead-letter ở mỗi lần scrape.

Guardrails ([ADR 0012](adr/0012-guardrails.md)): `Answerer` nhận một `RiskScorer` tùy chọn
(`infra/gateway.py` `risk_probability`: một lệnh gọi tới `guard-local`, tính P(yes) từ top logprobs).
`_check_question` ném ra `domain.safety.QuestionBlockedError`, được `grpc_server` chuyển thành
`INVALID_ARGUMENT` + `ErrorInfo{QUESTION_BLOCKED}`; `_support` gắn trạng thái `supported` / `unsupported` /
`unchecked` vào `AnswerDone`. Câu trả lời cho câu hỏi đầu tiên được cache ([ADR 0013](adr/0013-exact-match-caches.md)):
`Answerer` nhận một `AnswerCache` tùy chọn (`infra/answer_cache.py` `CachedAnswers`, dùng Redis), tra cứu
bằng `domain.answer.answer_cache_key` sau bước retrieval. `Indexer._chunks` thiết lập `Chunk.suspected_injection` dựa trên
`domain.injection.looks_like_injection`, và `VectorStore.search` loại trừ các point đó.

## 5a. MCP server

`mcp/` (Part 6, [ADR 0008](adr/0008-mcp-server.md)). Một Go process mỏng, không lưu trạng thái (stateless) và không giữ
credential: nó giao tiếp bằng giao thức MCP với client rồi chuyển tiếp từng lệnh gọi, kèm chính token của client đó, sang
các endpoint `/v1/mcp/*` của Core API.

```mermaid
flowchart LR
    client["MCP client"]
    subgraph mcp ["mcp/ (Go)"]
        mw["httpserver middleware<br/>RequestID → forwardRequestID<br/>→ AccessLog → Recover"]
        bearer["auth.RequireBearerToken<br/>(MCP SDK)"]
        verifier["tools.Verifier<br/>GET /v1/mcp/session"]
        stream["mcp.StreamableHTTPHandler<br/>stateless"]
        server["mcp.Server<br/>search_documents, get_document<br/>(tools.toolset)"]
        core["coreapi.Client<br/>HTTP, chuyển tiếp Bearer + X-Request-ID"]
    end
    api["Core API<br/>mcpaccess"]

    client -->|"POST /mcp"| mw --> bearer
    bearer --> verifier --> core
    bearer --> stream --> server --> core
    core --> api
```

| Package | Mục đích |
|---|---|
| `mcp/cmd/mcp` | Config (`MCP_*`), các route (`/mcp`, `/healthz`), graceful shutdown. Là composition root. |
| `mcp/internal/tools` | MCP server: định nghĩa các tool kèm JSON schema sinh từ Go struct, bộ xác thực token (verifier), ánh xạ lỗi từ Core API thành lỗi tool (`isError`) để model đọc được, ghi đúng một dòng log cho mỗi lệnh gọi mà không log đối số. Khai báo interface `Core` mà nó cần. |
| `mcp/internal/coreapi` | HTTP client cho `/v1/mcp/*`: một request cho mỗi lệnh gọi, gửi kèm token của caller, áp giới hạn kích thước cho response, chuyển body lỗi từ Core API thành `APIError`. |

Bộ verifier đặt loại token (kind) vào `TokenInfo.Extra`; sau đó streamable handler sẽ chọn một trong
hai server cho từng request: client token nhận hai tool chỉ đọc, còn agent token được cấp thêm
`save_draft` (`NewAgentServer`).

## 5b. Agent service

`agent/` (Part 7, [ADR 0009](adr/0009-agent.md)). Viết bằng Python, áp dụng cùng kiến trúc phân tầng như `rag/`: `domain` (thuần túy),
`app` (graph và các lượt chạy, dùng `Protocol` để khai báo phụ thuộc), `infra` (các adapter), `transport`
(HTTP); `main.py` nối chúng lại với nhau.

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

| Module | Mục đích |
|---|---|
| `domain/actions.py` | Chính sách phê duyệt (`requires_approval`; các hành động không xác định đều cần phê duyệt) và `args_hash`, giống hệt hàm `ArgsHash` bên Go. |
| `domain/safety.py` | Các mức rủi ro và ngưỡng cho bước kiểm tra mục tiêu (giống với RAG service). |
| `domain/run.py` | Các trạng thái run, `Limits`, và các loại lỗi: `RunFailedError` (kết thúc run), `TransientError` (dừng tạm, có thể resume) và lớp con `RateLimitedError`, vốn được `RetryPolicy` của graph thử lại trước. |
| `app/graph.py` | Đồ thị xử lý: state schema, chín bước, tính toán giới hạn (limit accounting), các cạnh điều kiện dẫn tới END. Khai báo `DocumentTools` và `ChatModel`. MCP token nằm trong `RunContext` (runtime context, không bao giờ bị ghi vào checkpoint). |
| `app/prompts.py` | Một prompt gọn hẹp riêng cho từng bước gọi model. |
| `app/runs.py` | Một background `asyncio.Task` cho mỗi run đang thực thi; suy ra trạng thái của một run từ checkpoint và từ những gì process này đang nắm giữ (đang chạy, đã hủy). |
| `infra/mcp_tools.py` | MCP client qua streamable HTTP dùng token của task; ánh xạ 401/403 thành `RunFailedError`, lỗi tool có thông báo "rate limit" thành `RateLimitedError`, lỗi gián đoạn dịch vụ thành `TransientError`. |
| `infra/gateway.py` | Gọi chat completions bằng gateway token của agent; đọc header chi phí; 429 trở thành `RateLimitedError`. `risk_probability` gọi model kiểm tra an toàn (`guard-local`) cho bước kiểm tra mục tiêu trong `plan` ([ADR 0012](adr/0012-guardrails.md)). |
| `infra/checkpoints.py` | Connection pool với `search_path=agent_checkpoints`; chạy `setup()` của thư viện. |
| `transport/http.py` | API `/runs` dành cho Core API (`runner.go` là client của nó). |
| `app/metrics.py` | Các counter Prometheus: số run theo trạng thái dừng, số bước theo kết quả, thời gian chạy từng bước. Mỗi bước chạy trong một span `agent step <name>`, mỗi run chạy trong một span `agent run`. |
| `infra/telemetry.py` | Tracer provider, bộ lọc log `trace_id`, `/metrics` tại `:9106`. Cả gateway client lẫn MCP client đều tự gắn `traceparent` (cả hai đều dùng `httpx2`). |
| `eval/` | Các tài liệu chính sách mẫu, các test case cố định, và trình chạy end-to-end (`make agent-eval`). |

## 6. Domain model

Các khái niệm nghiệp vụ, độc lập với cách lưu trữ (các bảng cơ sở dữ liệu nằm ở
[database.md](database.md#quan-hệ-giữa-các-bảng)). Tên gọi bám sát các Go domain package.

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
    Membership "1" -- "*" MCPToken : đại diện cho (≤ 5 live)
    Workspace "1" -- "*" Document
    Document --> Visibility
    Document --> Status
    Document "1" -- "*" Chunk : được index thành (Qdrant)
    Workspace "1" -- "*" Conversation
    User "1" -- "*" Conversation : sở hữu
    Conversation "1" -- "*" Message
    Message "1" -- "*" Citation
    Citation --> Document : trích dẫn
```

Các bất biến (invariant) quan trọng cần nắm:

- Một workspace luôn có ít nhất một `admin`.
- Một user có tối đa một role trong mỗi workspace, và có tối đa một invitation đang mở cho mỗi cặp email + workspace.
- Một document chỉ có thể tải xuống, tìm kiếm và trích dẫn khi ở trạng thái `ready`; `client` chỉ thấy document đó
  khi nó đồng thời có visibility là `client_common`.
- Một conversation chỉ hiển thị với chủ sở hữu của nó. Một câu trả lời bị đánh dấu `hidden` đối với người đọc nếu hiện tại họ không thể đọc
  toàn bộ các document nằm trong `sourceDocumentIDs` của câu trả lời đó.
- Một chunk thuộc về collection của đúng một embedding model; không bao giờ trộn lẫn chunk của hai model khác nhau.
- Một MCP token chỉ hoạt động khi nó còn hiệu lực (live), chủ sở hữu vẫn còn là thành viên, và workspace cho phép
  MCP client; bản thân token không mang theo role nào. Một agent token gắn với một task duy nhất, bỏ qua chính sách MCP
  dành cho client, và hết hiệu lực khi task bị hủy hoặc sau 30 phút.
- Một agent task thuộc về đúng một thành viên. Hành động mà nó đề xuất chỉ được thực thi khi tồn tại một approval khớp
  chính xác với dữ liệu đầu vào của nó; một hành động đã được phê duyệt tạo ra tối đa một document.

## 7. Contracts giữa các service

| Từ → đến | Contract | Định nghĩa tại |
|---|---|---|
| Browser → Core API | REST + JSON, cookies, SSE cho câu trả lời | [Bảng endpoint trong README](../../README.md#core-api-endpoints), [conventions](conventions.md#8-http-api) |
| MCP client → MCP server | MCP qua streamable HTTP tại `/mcp`, `Authorization: Bearer enc_mcp_...`; các tool `search_documents`, `get_document` (+ `save_draft` cho agent token) | [ADR 0008](adr/0008-mcp-server.md), [mcp/README.md](../../mcp/README.md) |
| MCP server → Core API | REST + JSON `/v1/mcp/session`, `/v1/mcp/search`, `/v1/mcp/documents/{id}`, `/v1/mcp/drafts` kèm token của thành viên | [MCP flows](flows/mcp.md), [agent flows](flows/agent.md) |
| Core API → agent service | REST + JSON `POST /runs`, `GET /runs/{task}`, `POST /runs/{task}/resume`, `POST /runs/{task}/cancel`; `Authorization: Bearer <AGENT_SERVICE_TOKEN>` | `agent/src/agent/transport/http.py`, `api/internal/agent/infra/runner.go` |
| Agent service → MCP server | MCP qua streamable HTTP kèm token phạm vi task | [agent flows](flows/agent.md) |
| Core API → RAG server | gRPC `enclave.rag.v1.RagService` (`Ping`, `Answer` server stream, `Search`, `DocumentText`); lỗi rate limit là `RESOURCE_EXHAUSTED` kèm chi tiết `google.rpc.RetryInfo` | [`proto/enclave/rag/v1/rag.proto`](../../proto/enclave/rag/v1/rag.proto) (`make proto`), [ADR 0010](adr/0010-rate-limit-errors.md) |
| RAG, agent → Gateway | HTTP định dạng OpenAI: `/v1/chat/completions`, `/v1/embeddings`, `/v1/models`; các header `Authorization`, `X-Enclave-Workspace-ID`, `X-Request-ID`; các response không stream mang theo `X-Enclave-Cost-Microusd` | [ADR 0004](adr/0004-llm-gateway.md), [gateway flows](flows/gateway.md) |
| Core API → ingestion worker | Redis Stream `rag:ingest`, một trường `document_id` | [database.md › Redis](database.md#redis) |
| Gateway → providers | Wire format OpenAI chat/embeddings (Ollama, vLLM, NVIDIA); Anthropic Messages API qua SDK | `gateway/internal/llm/infra/{openai,anthropic}` |
| Services → Postgres | Schema dùng chung, mỗi bảng một writer duy nhất | [database.md](database.md#quyền-sở-hữu-từng-bảng) |
