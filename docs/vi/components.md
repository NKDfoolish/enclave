# Thành phần (bên trong từng service)

C4 level 3: các khối cấu thành bên trong từng container từ [architecture.md](architecture.md),
cách chúng phụ thuộc vào nhau, và domain model dùng chung. Để xem quy tắc phân tầng, tham khảo
[ADR 0001](adr/0001-go-code-structure.md); để xem hành vi theo thời gian, tham khảo [flows/](flows/README.md).

- [1. Quy tắc layering](#1-quy-tắc-layering)
- [2. Core API](#2-core-api)
- [3. Shared Go platform](#3-shared-go-platform)
- [4. LLM Gateway](#4-llm-gateway)
- [5. RAG service](#5-rag-service)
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

`api/`. Một process duy nhất, gồm bốn bounded context cùng các helper dùng chung. Phần khởi tạo và nối dây (wiring): `api/cmd/api/main.go`;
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

    bg["Background goroutines<br/>outbox.Worker · ticker quét upload bỏ dở"]
    ragc["ragclient<br/>gRPC client + service token"]
    store["objectstore<br/>S3 client, presign"]

    mw --> mux
    mux --> webui
    mux --> idT
    mux --> auth
    auth --> wsT & docT & chT
    auth -->|"Authenticate"| idA
    idT --> idA --> idI
    wsT --> wsA --> wsI
    docT --> docA --> docI
    chT --> chA --> chI
    docA -->|"Memberships.MemberRole"| wsA
    chA -->|"Memberships.MemberRole"| wsA
    chA -->|"Documents.Readable"| docA
    docA --> store
    chI --> ragc
    bg -->|"validate_upload, delete_object,<br/>sync_search_index"| docA
```

| Context | Sở hữu | Phụ thuộc vào | Các quy tắc chính mà context thực thi |
|---|---|---|---|
| `identity` | users, login tokens | — | argon2id, đăng nhập constant-time, refresh rotation và phát hiện tái sử dụng token ([ADR 0002](adr/0002-jwt-authentication.md)) |
| `workspace` | workspaces, memberships, invitations, AI settings | — | roles, giữ lại admin cuối cùng, vòng đời invitation; là nguồn trả lời **duy nhất** cho câu hỏi "role của caller này ở đây là gì?" |
| `document` | documents, file lưu trữ, đồng bộ index | `workspace` (role) | ai được xem hoặc sửa document; state machine trạng thái; outbox jobs ([ADR 0003](adr/0003-document-storage.md)) |
| `chat` | conversations, messages | `workspace` (role), `document` (hiện có đọc được không?), RAG (câu trả lời) | conversation chỉ chủ sở hữu mới thấy, ẩn các câu trả lời có nguồn không còn đọc được ([ADR 0005](adr/0005-rag-and-qa.md)) |

Các context không bao giờ đọc trực tiếp bảng của nhau. Khi `chat` cần biết một document hiện có còn
đọc được hay không, nó gọi `document/app.Readable` thông qua interface một phương thức `Documents` của chính nó.

Các package khác trong `api/internal/`:

| Package | Mục đích |
|---|---|
| `authn` | Kiểu `Principal` (user ID, email) được `RequireAuth` gắn vào request context; dùng chung cho mọi context. |
| `config` | Đọc và validate toàn bộ biến cấu hình `API_*` lúc khởi động, gom và báo cáo mọi lỗi cùng lúc. |
| `diagnostics` | `/healthz` và debug RAG ping. |
| `ragclient` | gRPC client cho `rag.v1.RagService` kèm service token và deadline. |

## 3. Shared Go platform

`internal/platform/`: hạ tầng dùng chung cho cả hai Go service. Một package sẽ được chuyển vào đây
khi service thứ hai cần dùng đến nó.

| Package | Mục đích | Được dùng bởi |
|---|---|---|
| `httpserver` | Chuỗi middleware, `ReadJSON`, `WriteJSON`, `WriteError`, graceful `Run` | Core API, gateway |
| `postgres` | Mở pgx pool; nhận diện lỗi Postgres (unique violation, ...) để tầng infra chuyển đổi | Core API, gateway |
| `redis` | Mở go-redis client cho trạng thái dùng chung ngắn hạn | Core API, gateway |
| `outbox` | `Enqueue(tx, job)` và `Worker` có cơ chế lease ([flow 27](flows/outbox.md)) | Core API |
| `objectstore` | S3 client: presign PUT/GET, HEAD, GET, DELETE | Core API |
| `securetoken` | Token ngẫu nhiên + SHA-256 hash (cho link invitation) | Core API |
| `email` | Chuẩn hóa và validate địa chỉ email | Core API |
| `env` | Đọc biến môi trường và gom mọi lỗi lại, để lúc khởi động báo hết một lần | cả hai phần config |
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
        d["<b>domain</b><br/>Catalog, Alias, Route, Provider, Price<br/>Policy, Chunk, Usage, ProviderError"]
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
    oa --> ollama["Ollama · NVIDIA · OpenAI"]
    an --> anth["Anthropic"]
```

Các port mà `app` khai báo (`app/service.go`): `ChatProvider`, `Embedder`, `Policies`,
`RateLimiter`, `UsageRecorder`, `ChatOutput`. `ChatOutput` là cách tách chi tiết streaming ra khỏi
use case: `transport` truyền vào `sseOutput` (stream) hoặc `collectOutput` (gom thành một JSON body), còn
`app` chỉ cần gọi `Begin(route)` và `Write(chunk)`. Gọi `Begin` là điểm commit (commit point), sau đó
sẽ không còn fallback nữa ([flows 29–33](flows/gateway.md)).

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
        grpc["grpc_server.RagService<br/>Ping, Answer (stream)<br/>kiểm tra service-token"]
    end
    subgraph app ["app"]
        answerer["Answerer<br/>retrieve → đánh số nguồn<br/>→ stream câu trả lời → số trích dẫn"]
        indexer["Indexer.sync<br/>reconcile một document"]
    end
    subgraph domain ["domain"]
        dAns["answer.py<br/>Passage, Source, Turn,<br/>build_messages, cited_numbers"]
        dChunk["chunks.py<br/>Section, Chunk, chunk_sections"]
        dDoc["documents.py<br/>DocumentRecord, IndexState,<br/>ParseError, GatewayError"]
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
    worker --> q
    worker --> indexer
    reindex --> q
    answerer --> dAns
    indexer --> dChunk & dDoc
    answerer -->|"Embedder, ChatModel"| gwc
    answerer -->|"PassageSearch"| vec
    answerer -->|"AccessCheck"| pgR
    indexer -->|"DocumentSource"| pgR
    indexer -->|"FileSource"| st
    indexer -->|"parse"| parse
    indexer -->|"Embedder"| gwc
    indexer -->|"ChunkIndex"| vec
```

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

## 7. Contracts giữa các service

| Từ → đến | Contract | Định nghĩa tại |
|---|---|---|
| Browser → Core API | REST + JSON, cookies, SSE cho câu trả lời | [Bảng endpoint trong README](../../README.md#core-api-endpoints), [conventions](conventions.md#http-api) |
| Core API → RAG server | gRPC `enclave.rag.v1.RagService` (`Ping`, `Answer` server stream) | [`proto/enclave/rag/v1/rag.proto`](../../proto/enclave/rag/v1/rag.proto) (`make proto`) |
| RAG → Gateway | HTTP định dạng OpenAI: `/v1/chat/completions`, `/v1/embeddings`, `/v1/models`; các header `Authorization`, `X-Enclave-Workspace-ID`, `X-Request-ID` | [ADR 0004](adr/0004-llm-gateway.md), [gateway flows](flows/gateway.md) |
| Core API → ingestion worker | Redis Stream `rag:ingest`, một trường duy nhất `document_id` | [database.md › Redis](database.md#redis) |
| Gateway → providers | Wire format OpenAI chat/embeddings; Anthropic Messages API qua SDK | `gateway/internal/llm/infra/{openai,anthropic}` |
| Services → Postgres | Schema dùng chung, mỗi bảng một writer duy nhất | [database.md](database.md#quyền-sở-hữu-từng-bảng) |
