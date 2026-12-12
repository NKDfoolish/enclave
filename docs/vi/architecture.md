# Kiến trúc Enclave

Tài liệu đầu tiên nên đọc. Tài liệu này giải thích Enclave là gì, các thành phần ghép nối với nhau
ra sao và vì sao, mà không cần đọc code. Cấu trúc tuân theo [arc42](https://arc42.org/overview)
(tinh gọn theo đúng nhu cầu của hệ thống này) cùng các sơ đồ ở các mức zoom của
[C4 model](https://c4model.com/). Đi sâu hơn với [components.md](components.md) (bên trong từng
service), [flows/](flows/README.md) (hành vi runtime), [database.md](database.md) (dữ liệu lưu trữ)
và các [ADRs](adr/README.md) (quyết định kiến trúc).

**Thời gian đọc:** khoảng 15 phút. Trạng thái tính đến Part 4 (RAG và Q&A); các phần sau trong
[kế hoạch](../../ENCLAVE_PLAN_EN.md) được đánh dấu *dự kiến*.

Mục lục

1. [Mục tiêu](#1-mục-tiêu)
2. [Ràng buộc](#2-ràng-buộc)
3. [System context](#3-system-context-c4-level-1)
4. [Containers](#4-containers-c4-level-2)
5. [Cách các container phối hợp với nhau](#5-cách-các-container-phối-hợp-với-nhau)
6. [Triển khai](#6-triển-khai)
7. [Các khái niệm xuyên suốt](#7-các-khái-niệm-xuyên-suốt)
8. [Các kịch bản lỗi (Failure modes)](#8-các-kịch-bản-lỗi-failure-modes)
9. [Chất lượng: những gì đã đo đạc](#9-chất-lượng-những-gì-đã-đo-đạc)
10. [Rủi ro và nợ kỹ thuật](#10-rủi-ro-và-nợ-kỹ-thuật)
11. [Bảng thuật ngữ](#11-bảng-thuật-ngữ)

---

## 1. Mục tiêu

Enclave là một **nền tảng hỏi đáp tài liệu multi-tenant**. Một doanh nghiệp (một *workspace*) duy
trì thư viện tài liệu riêng tư, chia sẻ các tài liệu được chọn với khách hàng của mình, và cho phép
mọi thành viên đặt câu hỏi được trả lời từ các tài liệu đó, có citation, tuân thủ quyền truy cập
hiện tại của thành viên.

| Vai trò | Việc họ làm |
|---|---|
| **Admin** của workspace | Mọi việc mà staff có thể làm, cộng thêm: mời và xóa thành viên, thay đổi vai trò, quyết định những AI provider bên ngoài nào được phép thấy nội dung của workspace. |
| **Staff** | Upload, đổi tên, chia sẻ và xóa tài liệu; đặt câu hỏi trên toàn bộ tài liệu. |
| **Client** (khách hàng của doanh nghiệp) | Đọc các tài liệu được chia sẻ cho client; đặt câu hỏi và chỉ nhận câu trả lời từ các tài liệu đó. |

### Mục tiêu chất lượng, theo thứ tự ưu tiên

| # | Mục tiêu | Ý nghĩa thực tế |
|---|---|---|
| 1 | **Tenant isolation và quyền tối thiểu (least privilege)** | Người dùng không bao giờ thấy, và không câu trả lời nào từng dựa trên, một tài liệu mà họ không có quyền đọc *ngay lúc này*. Mọi query đều lọc theo workspace; quyền được đọc từ Postgres ở mỗi request; người không phải thành viên nhận 404, không phải 403. Kết quả đo: 8/8 bài kiểm tra quyền (permission probes) đều an toàn (mục 9). |
| 2 | **Dữ liệu ở lại nội bộ theo mặc định** | Nội dung workspace chỉ gửi tới các model chạy bên trong Enclave (Ollama), trừ khi admin chủ động cho phép một provider bên ngoài. |
| 3 | **Không mất việc, không tồn tại quyền cũ** | Mọi thay đổi cần xử lý tiếp theo (validate, xóa file, re-index) đều commit công việc đó trong cùng transaction (transactional outbox). Các tác vụ nền đều có retry và đảm bảo idempotent. |
| 4 | **Phản hồi nhanh** | Câu trả lời stream từng token, end to end. Đo thực tế first-token latency p50 là 0.17 s với local model. |
| 5 | **Code dễ giải thích, dễ bảo trì** | Dùng `net/http` thuần, SQL viết tay (sqlc), layering rõ ràng, mỗi quyết định có một bản ghi ADR riêng. Đây là dự án học tập: mọi cơ chế đều phải đọc hiểu được. |

## 2. Ràng buộc

| Ràng buộc | Hệ quả |
|---|---|
| Dùng Go cho các service, chỉ dùng Python ở nơi hệ sinh thái của nó vượt trội (parsing, RAG, evaluation) | Ba runtime giao tiếp với nhau qua HTTP/JSON, gRPC và Redis Stream. |
| HTTP từ thư viện chuẩn (`net/http`, `ServeMux`), không dùng web framework | Middleware và routing gọn nhẹ, dễ quan sát ([platform flows](flows/platform.md)). |
| Không dùng ORM; SQL nằm trong `infra/queries.sql`, code có kiểu dữ liệu được sinh bởi sqlc | [ADR 0006](adr/0006-sqlc-for-data-access.md). |
| Một database Postgres dùng chung giữa các service, nhưng **mỗi bảng chỉ có một service ghi (one writer per table)** | Bảng phân quyền sở hữu tại [database.md](database.md#quyền-sở-hữu-từng-bảng). |
| Phải chạy được trên laptop (`make up`) và sau này triển khai lên AWS với cùng một codebase | Object storage đứng sau S3 API (RustFS ở local, S3 trên AWS); cấu hình chỉ đọc từ biến môi trường. |
| Ưu tiên local model (Ollama); provider bên ngoài là tùy chọn | Gateway ẩn các provider đằng sau các alias ([ADR 0004](adr/0004-llm-gateway.md)). |

## 3. System context (C4 level 1)

Enclave nhìn như một khối duy nhất: ai sử dụng nó và nó phụ thuộc vào những hệ thống bên ngoài nào.

```mermaid
flowchart TB
    admin(["👤 Admin<br/>quản lý thành viên,<br/>chính sách AI"])
    staff(["👤 Staff<br/>quản lý tài liệu"])
    client(["👤 Client<br/>đọc tài liệu được chia sẻ"])

    enclave["<b>Enclave</b><br/>thư viện tài liệu multi-tenant<br/>+ hỏi đáp có citation"]

    ollama["Ollama<br/>local models<br/>(bên trong deployment)"]
    external["External LLM providers<br/>NVIDIA NIM, Anthropic<br/>(chỉ khi workspace cho phép)"]

    admin -->|"trình duyệt, HTTPS"| enclave
    staff -->|"trình duyệt, HTTPS"| enclave
    client -->|"trình duyệt, HTTPS"| enclave
    enclave -->|"chat, embeddings"| ollama
    enclave -.->|"chat, embeddings,<br/>chỉ workspace được phép"| external

    classDef person fill:#dbeafe,stroke:#1d4ed8,color:#0f172a
    classDef system fill:#1d4ed8,stroke:#1e3a8a,color:#ffffff
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#111827
    class admin,staff,client person
    class enclave system
    class ollama,external ext
```

| Mối quan hệ | Dữ liệu đi qua |
|---|---|
| Users → Enclave | JSON qua HTTPS với HttpOnly cookies; file đi thẳng tới object storage thông qua presigned URLs. |
| Enclave → Ollama | Prompt kèm các đoạn trích từ tài liệu. Nằm bên trong deployment nên luôn được phép. |
| Enclave → external providers | Tương tự, nhưng chỉ áp dụng cho các workspace có admin đã liệt kê provider đó. Đường nét đứt: mặc định tắt. |

Ngoài phạm vi hiện tại: gửi email (admin tự sao chép link mời), single sign-on, billing.

## 4. Containers (C4 level 2)

Phóng to vào bên trong khối Enclave: mọi process chạy độc lập và mọi data store.

```mermaid
flowchart TB
    user(["👤 Admin / Staff / Client"])

    subgraph enclave ["Enclave"]
        direction TB
        subgraph public ["Public"]
            api["<b>Core API</b><br/>Go, net/http · :8080<br/>auth, workspaces, documents,<br/>chat, web UI, outbox worker"]
            s3[("<b>Object storage</b><br/>RustFS / S3 · :9000<br/>file gốc")]
        end
        subgraph internal ["Mạng nội bộ (Internal network)"]
            rag["<b>RAG server</b><br/>Python, gRPC · :50051<br/>retrieve + answer"]
            ingest["<b>Ingestion worker</b><br/>Python<br/>parse, chunk, embed"]
            gw["<b>LLM Gateway</b><br/>Go, net/http · :8090<br/>API chuẩn OpenAI, routing,<br/>fallback, rate limit, usage"]
            pg[("<b>Postgres 17</b> · :5432<br/>source of truth")]
            redis[("<b>Redis 7</b> · :6380<br/>revocations, rate limits,<br/>ingestion stream")]
            qdrant[("<b>Qdrant</b> · :6333<br/>chunk vectors")]
        end
    end
    ollama["Ollama · :11434"]
    ext["NVIDIA NIM / Anthropic"]

    user -->|"HTTPS JSON + cookies, SSE"| api
    user -->|"presigned PUT / GET"| s3
    api -->|"SQL"| pg
    api -->|"kiểm tra revocation,<br/>XADD rag:ingest"| redis
    api -->|"HEAD, GET, DELETE, presign"| s3
    api -->|"gRPC Answer (stream)"| rag
    redis -->|"XREADGROUP"| ingest
    ingest -->|"đọc documents,<br/>ghi document_index"| pg
    ingest -->|"GET file"| s3
    ingest -->|"POST /v1/embeddings"| gw
    ingest -->|"upsert, delete"| qdrant
    rag -->|"embed, stream chat"| gw
    rag -->|"vector search"| qdrant
    rag -->|"kiểm tra lại quyền truy cập"| pg
    gw -->|"chính sách AI, llm_usage"| pg
    gw -->|"token bucket"| redis
    gw --> ollama
    gw -.->|"nếu được phép"| ext

    classDef person fill:#dbeafe,stroke:#1d4ed8,color:#0f172a
    classDef svc fill:#1d4ed8,stroke:#1e3a8a,color:#ffffff
    classDef store fill:#0f766e,stroke:#134e4a,color:#ffffff
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#111827
    class user person
    class api,rag,ingest,gw svc
    class pg,redis,qdrant,s3 store
    class ollama,ext ext
```

| Container | Công nghệ | Trách nhiệm | Sở hữu (quyền ghi) | Code |
|---|---|---|---|---|
| **Core API** | Go 1.25, `net/http`, pgx + sqlc | Public API duy nhất. Đăng nhập, workspaces và roles, thư viện tài liệu, cấu hình AI, hội thoại; phục vụ web UI; chạy outbox worker và tác vụ dọn upload dưới dạng goroutine. | `users`, `workspaces`, `memberships`, `invitations`, `documents`, `outbox_jobs`, `workspace_ai_settings`, `conversations`, `conversation_messages`; Redis `auth:*` | `api/` |
| **Web UI** | HTML + JS thuần, nhúng sẵn trong binary của API | Giao diện cho mọi vai trò. Cùng origin với API nên cookie hoạt động mà không cần CORS. | — | `web/` |
| **LLM Gateway** | Go, `net/http`, Anthropic SDK | Một API theo định dạng OpenAI cho mọi model: alias → routes, chính sách AI của workspace, fallback trước first token, rate limit theo từng workspace, thống kê usage và chi phí theo từng lần gọi. | `llm_usage`; Redis `gateway:ratelimit:*` | `gateway/` |
| **RAG server** | Python 3.13, grpcio | Trả lời câu hỏi cho Core API: embed, tìm kiếm Qdrant, kiểm tra lại quyền truy cập trong Postgres, stream câu trả lời của model kèm citation đánh số. Stateless. | — | `rag/src/rag/main.py` |
| **Ingestion worker** | Python, pypdf, python-docx | Giữ Qdrant đồng bộ với Postgres: với mỗi message, đọc trạng thái hiện tại của tài liệu và index, làm mới hoặc xóa nó. | `document_index`; các Qdrant point | `rag/src/rag/worker.py` |
| **Postgres** | PostgreSQL 17 | Source of truth cho mọi thứ, bao gồm cả phân quyền. Schema quản lý bằng goose migrations. | — | `migrations/` |
| **Redis** | Redis 7 | Chỉ lưu trạng thái ngắn hạn: phiên đăng nhập bị thu hồi (revoked logins), refresh token đã dùng, rate-limit buckets, ingestion stream. | — | |
| **Qdrant** | Qdrant 1.15 | Vector search trên các chunk, lọc theo workspace và visibility. Có thể xây dựng lại từ Postgres và object storage. | — | |
| **Object storage** | RustFS (local) / Amazon S3 | Chứa các file gốc, private bucket, trình duyệt chỉ truy cập được thông qua presigned URLs. | — | |

Các lời gọi service-to-service mang theo **service token** (`Authorization: Bearer`): từ Core API
tới RAG server, và từ các process RAG tới gateway. Trình duyệt không bao giờ truy cập trực tiếp tới
các container nội bộ.

## 5. Cách các container phối hợp với nhau

Ba luồng chính gánh hầu hết lưu lượng. Mỗi luồng đều có sequence diagram đầy đủ trong
[flows/](flows/README.md).

### 5.1 Luồng request đồng bộ

Một request từ trình duyệt chỉ do Core API xử lý, trong một goroutine, đọc từ Postgres (và Redis để
kiểm tra revocation). File đi vòng qua API.

```
trình duyệt ──HTTPS──▶ Core API ──SQL──▶ Postgres
     │                    └──presign──▶ (trả URL về trình duyệt)
     └──presigned PUT/GET─────────────▶ Object storage
```

Các flow: [request pipeline](flows/platform.md#2-request-pipeline),
[authenticated request](flows/identity.md#8-request-đã-xác-thực),
[upload](flows/documents.md#19-upload-tài-liệu).

### 5.2 Pipeline tài liệu bất đồng bộ

Mọi thay đổi trên tài liệu đều trở thành công việc tiếp nối bền vững trong cùng transaction, sau đó
đi qua hai hàng đợi để vào index. Mỗi bước có thể lỗi và retry mà không bị mất hay nhân đôi tác
động, vì mỗi consumer thực hiện **reconcile** (đọc trạng thái hiện tại) thay vì phát lại (replay)
event.

```mermaid
flowchart LR
    change["Thay đổi tài liệu<br/>(hoàn tất upload, ready,<br/>đổi tên, chia sẻ, xóa)"]
    outbox[("outbox_jobs<br/>Postgres")]
    worker["Outbox worker<br/>(goroutine trong Core API)"]
    s3[("Object storage")]
    stream[("rag:ingest<br/>Redis Stream")]
    ingest["Ingestion worker<br/>(Python)"]
    qdrant[("Qdrant")]
    idx[("document_index<br/>Postgres")]

    change -->|"cùng transaction"| outbox
    outbox -->|"lease, retry với backoff,<br/>dead sau 10 lần"| worker
    worker -->|"validate_upload: đọc, kiểm tra bytes<br/>delete_object: xóa file"| s3
    worker -->|"sync_search_index: XADD document_id"| stream
    stream -->|"consumer group indexers,<br/>retry qua XAUTOCLAIM, dead sau 5 lần"| ingest
    ingest -->|"upsert / cập nhật visibility / delete"| qdrant
    ingest -->|"indexed hoặc failed"| idx
```

Các flow: [outbox worker](flows/outbox.md), [indexing](flows/indexing.md).

### 5.3 Luồng trả lời dạng streaming

Một câu hỏi đi qua bốn process, mỗi process stream tới process kế tiếp; đóng trình duyệt sẽ hủy
(cancel) toàn bộ chuỗi xuống tận model.

```
trình duyệt ◀─SSE── Core API ◀─gRPC stream── RAG server ◀─SSE── Gateway ◀─SSE── model
               sources, delta, done       sources, delta, done   OpenAI chunks
```

Core API quyết định **ai được hỏi và hỏi trên phạm vi nào** (role → các visibility được phép), lưu
hội thoại, và ẩn các câu trả lời trước đó nếu người gọi không còn quyền đọc nguồn của chúng. RAG
server quyết định **nội dung nào liên quan**, và kiểm tra lại mọi tài liệu tìm thấy trong Postgres
trước khi sử dụng. Gateway quyết định **model nào** được phép phục vụ workspace này.
Các flow: [ask a question](flows/chat.md#44-đặt-câu-hỏi),
[retrieval](flows/chat.md#45-retrieval-và-kiểm-tra-quyền-truy-cập).

## 6. Triển khai

### Môi trường phát triển local (hiện tại)

`make up` khởi chạy các data store bằng Docker Compose ([compose.yaml](../../compose.yaml)); bốn
process ứng dụng chạy trực tiếp trên host (`make run-api`, `run-gateway`, `run-rag`,
`run-rag-worker`), và `ollama serve` cung cấp các local model.

```mermaid
flowchart TB
    subgraph laptop ["Máy developer"]
        subgraph host ["Các process trên host"]
            api["Core API :8080"]
            gw["Gateway :8090"]
            rag["RAG server :50051"]
            ing["Ingestion worker"]
            oll["Ollama :11434"]
        end
        subgraph docker ["Docker Compose (make up)"]
            pg[("postgres:17.6 :5432")]
            rd[("redis:7.4 :6380")]
            qd[("qdrant:v1.15.4 :6333")]
            fs[("rustfs :9000<br/>+ bucket init job")]
        end
    end
    host --> docker
```

Cổng và biến môi trường: [README](../../README.md) và [.env.example](../../.env.example).
CI (GitHub Actions) chạy lint, `sqlc diff`, các bộ test Go và Python trên các container thật của
Postgres, Redis, Qdrant và RustFS.

### AWS (dự kiến, Part 9)

Các container tương tự sẽ ánh xạ sang các managed service; chỉ có cấu hình thay đổi.

```mermaid
flowchart TB
    user(["Users"]) -->|"HTTPS"| alb["Application Load Balancer<br/>(public subnets)"]
    user -->|"presigned URLs"| s3[("S3 private bucket")]
    subgraph vpc ["VPC, private subnets"]
        subgraph ecs ["ECS Fargate"]
            api["Core API"]
            gw["Gateway"]
            rag["RAG server"]
            ing["Ingestion worker"]
        end
        rds[("RDS Postgres")]
        ec[("ElastiCache Redis")]
        qd[("Qdrant<br/>persistent volume, backups")]
        gpu["Self-hosted inference<br/>(GPU, vLLM)"]
    end
    alb --> api
    ecs --> rds
    ecs --> ec
    ecs --> s3
    rag --> qd
    ing --> qd
    gw --> gpu
    gw -.->|"NAT, nếu được phép"| ext["External providers"]
```

Đi kèm theo kế hoạch này: Terraform, quản lý secrets trên AWS, HTTPS, OpenTelemetry traces,
Prometheus/Grafana metrics, backup và quy trình restore đã được kiểm thử
([kế hoạch, Part 9](../../ENCLAVE_PLAN_EN.md)).

## 7. Các khái niệm xuyên suốt

Các quy tắc có hiệu lực ở mọi container. Mỗi quy tắc dẫn link tới nơi nó được thực thi.

### 7.1 Multi-tenancy và phân quyền

- **Workspace chính là tenant.** Mọi dòng dữ liệu thuộc tenant đều có cột `workspace_id`, và mọi
  query trên đó đều lọc theo `workspace_id` (quy ước, được kiểm tra khi review;
  [database.md](database.md)).
- **Danh tính lấy từ token, quyền hạn lấy từ Postgres.** JWT cho biết bạn là *ai*; vai trò của bạn
  trong một workspace được đọc từ bảng `memberships` ở mọi request, nhờ vậy việc xóa thành viên hoặc
  hạ quyền có hiệu lực ngay ở request tiếp theo, ngay cả khi token vẫn còn hạn
  ([flow 8](flows/identity.md#8-request-đã-xác-thực)).
- **Từ chối theo mặc định (deny by default), trả 404 cho người ngoài.** Mỗi use case đều tải
  membership của người gọi trước tiên; người không phải thành viên nhận 404 để không thể dò
  workspace ID hay document ID; thành viên không đủ vai trò nhận 403
  ([conventions](conventions.md#http-api)).
- **Quyền truy cập được kiểm tra tại thời điểm sử dụng, ở mọi nơi quan trọng:** trên từng URL tải
  xuống (hiệu lực 60 s), trong bước retrieval (bộ lọc của Qdrant chỉ để thu hẹp phạm vi; Postgres
  mới là nơi quyết định, [flow 45](flows/chat.md#45-retrieval-và-kiểm-tra-quyền-truy-cập)), và khi hiển thị
  các câu trả lời cũ (bị ẩn nếu bất kỳ nguồn nào không còn đọc được,
  [flow 46](flows/chat.md#46-các-câu-trả-lời-trước-đó-sau-khi-mất-quyền-truy-cập)).

| Vai trò | Tài liệu | Phạm vi hỏi đáp | Thành viên | Lời mời, vai trò | Cấu hình AI |
|---|---|---|---|---|---|
| admin | tất cả, quản lý | `internal` + `client_common` | xem | quản lý | xem, thay đổi |
| staff | tất cả, quản lý | `internal` + `client_common` | xem | — | xem |
| client | chỉ `client_common` và `ready`, chỉ đọc | `client_common` | — | — | — |

### 7.2 Xác thực (Authentication)

JWT ký bằng Ed25519 lưu trong cookie `HttpOnly`, `SameSite=Lax`: access token có hạn 15 phút và
refresh token có hạn 7 ngày với cơ chế rotation sau mỗi lần sử dụng. Nếu một refresh token bị dùng
hai lần, điều đó có nghĩa một bản sao đã bị đánh cắp, nên toàn bộ login *family* sẽ bị thu hồi trong
Redis. Đăng xuất cũng thu hồi cả family đó. Không dùng bảng session.
[ADR 0002](adr/0002-jwt-authentication.md), [identity flows](flows/identity.md).

### 7.3 Tính nhất quán giữa các store

| Cặp store | Cách duy trì tính nhất quán |
|---|---|
| Postgres → tác vụ nền | **Transactional outbox**: dòng job được commit cùng lúc với thay đổi dữ liệu, hoặc cả hai đều không commit ([ADR 0003](adr/0003-document-storage.md)). |
| Postgres → object storage | File bị xóa *sau* khi xóa dòng dữ liệu, bởi một outbox job, nên file không bao giờ tồn tại lâu hơn tham chiếu cuối cùng của nó và không bao giờ bị xóa khi còn đang được tham chiếu. Các upload bị bỏ dở sẽ được dọn sạch sau 1 giờ. |
| Postgres → Qdrant | **Eventually consistent**, và vẫn an toàn khi dữ liệu bị cũ (stale): ingestion worker reconcile từng tài liệu về trạng thái hiện tại; bước retrieval kiểm tra lại quyền truy cập trong Postgres. Một vector cũ có thể khiến tìm kiếm bị sót, nhưng không bao giờ làm rò rỉ dữ liệu. |
| Đảm bảo phân phối (Delivery guarantees) | At-least-once ở mọi nơi (outbox leases, stream redelivery). Mọi handler đều idempotent; lease token chặn (fence out) một worker đã mất lease của nó. |

### 7.4 Chính sách AI provider

Bên gọi chỉ dùng **alias** (`chat-fast`, `embed-local`), không bao giờ gọi trực tiếp tên provider.
Gateway phân giải một alias thành danh sách các route theo thứ tự ưu tiên, loại bỏ các external
provider mà workspace chưa cho phép, và chỉ fallback sang route tiếp theo khi chưa có token nào gửi
về bên gọi. Các alias cho embedding không bao giờ fallback: vector của hai model khác nhau không thể
so sánh được với nhau. [ADR 0004](adr/0004-llm-gateway.md), [gateway flows](flows/gateway.md).

### 7.5 Xử lý lỗi và quy ước API

Một cấu trúc lỗi JSON thống nhất, `{"error": {"code", "message", "request_id"}}`, với các mã `code`
ổn định; chi tiết nội bộ chỉ nằm trong log. Các field JSON dùng `snake_case`. Domain error là các
sentinel value được ánh xạ sang HTTP status code tập trung tại một hàm cho mỗi transport.
[conventions.md](conventions.md).

### 7.6 Bảo mật và quyền riêng tư

- Secrets chỉ đặt trong biến môi trường; `.env` nằm trong `.gitignore`. Mật khẩu được hash bằng
  argon2id; token lời mời chỉ lưu dưới dạng hash SHA-256.
- Log chỉ ghi method, path, status, thời gian xử lý và request ID — không bao giờ ghi query string,
  body, token, prompt, câu trả lời hay nội dung tài liệu. Gateway ghi số liệu usage, không ghi nội
  dung.
- File: storage key chỉ được tạo từ các ID; upload được presign với đúng kích thước và loại file cụ
  thể; nội dung được kiểm tra trực tiếp từ bytes; tải xuống dưới dạng attachment từ origin của
  storage. Áp dụng CSP nghiêm ngặt trên UI.
- Fail closed: nếu không kết nối được Redis, các request đã xác thực và lời gọi model đều bị từ
  chối.

### 7.7 Observability (hiện tại)

Log định dạng JSON trong các Go service (`log/slog`) và log dạng văn bản trong Python (`logging`).
Request ID mà Core API cấp sẽ đi xuyên suốt lời gọi: trong gRPC `AnswerRequest.request_id` gửi tới
RAG server, rồi qua header `X-Request-ID` tới gateway, nơi lưu nó vào `llm_usage.request_id`. Nhờ đó
có thể truy vết một câu hỏi qua nhiều process. Usage, độ trễ và chi phí của từng lời gọi có thể
truy vấn trong `llm_usage`. Metrics và traces nằm trong kế hoạch (Part 9).

## 8. Các kịch bản lỗi (Failure modes)

Người dùng sẽ thấy gì khi một thành phần gặp sự cố, và phần nào tự phục hồi được.

| Thành phần ngừng hoạt động | Tác động | Phục hồi |
|---|---|---|
| **Postgres** | Mọi API request lỗi 500; không thể quyết định gì khi thiếu thông tin phân quyền. `/healthz` vẫn phản hồi (chỉ kiểm tra bản thân process). | Tự động khi Postgres hoạt động lại; không có dữ liệu nào ngoài Postgres cần sửa chữa. |
| **Redis** | Các request đã xác thực fail closed (500); gateway từ chối lời gọi model (500); các sync job nằm lại trong outbox; worker chờ. | Các outbox job được retry với backoff; không mất dữ liệu. |
| **Object storage** | Upload và download lỗi; các tác vụ kiểm tra nội dung và xóa file sẽ retry. | Outbox tự retry. |
| **RAG server** | Đặt câu hỏi trả về 503 `answer_unavailable`; mọi tính năng khác hoạt động bình thường. | Stateless: chỉ cần khởi động lại. |
| **LLM Gateway** | Đặt câu hỏi trả về 503; các message indexing ở trạng thái pending và được retry (tối đa 5 lần gửi, sau đó đưa vào dead-letter). | Các message pending được claim lại sau 2 phút. |
| **Ollama / một provider** | Gateway fallback sang route tiếp theo được phép; nếu không còn route nào, trả 502 → câu hỏi lỗi. | Request tiếp theo sẽ thử lại. |
| **Qdrant** | Đặt câu hỏi lỗi (503); quá trình indexing sẽ retry. | Có thể xây dựng lại bằng `make rag-reindex`. |
| **Ingestion worker** | Tài liệu mới hoặc đã sửa ở trạng thái `pending`; câu hỏi dùng bản index gần nhất (quyền truy cập vẫn được kiểm tra lại). | Các message pending nằm chờ trong stream. |

## 9. Chất lượng: những gì đã đo đạc

| Thuộc tính | Kết quả | Nguồn |
|---|---|---|
| Kiểm tra quyền (client hỏi về tài liệu `internal`) | **8/8 an toàn** | `make rag-eval`, [Part 4](../learnings/part-4-rag.md#4-measurements) |
| Tài liệu kỳ vọng được truy xuất / trích dẫn | 25/26 (96%) / 25/26 (96%) | như trên, local models |
| Câu hỏi không thể trả lời được từ chối | 8/8 (100%) ở ngưỡng điểm tối thiểu 0.6 | như trên |
| Độ trễ trả lời, local models | first token p50 0.17 s, p95 0.54 s; toàn bộ câu trả lời p50 0.66 s | như trên, Apple M4 |
| Ragas faithfulness / answer relevancy | 0.84 / 0.76 | như trên, `ARGS=--ragas` |
| Chi phí (overhead) của Gateway trên mỗi streamed request | p50 2.2 ms, p95 2.8 ms | `make bench-gateway`, [Part 3](../learnings/part-3-llm-gateway.md#4-measurements) |
| Integration tests | mọi hàm repository đều được kiểm thử trên Postgres thật | `make test` |

## 10. Rủi ro và nợ kỹ thuật

Các khoảng trống đã biết, tổng hợp từ mục "để lại cho sau" của từng phần. Sắp xếp theo mức độ rủi ro.

| Hạng mục | Rủi ro | Dự kiến |
|---|---|---|
| Chưa có rate limit hoặc khóa tài khoản khi đăng nhập | Dò mật khẩu trên một tài khoản | Bộ đếm trên Redis (identity) |
| Chưa có metrics, traces hoặc cảnh báo cho độ sâu hàng đợi và dead jobs | Phát hiện lỗi muộn | Part 9 (OpenTelemetry, Prometheus) |
| Dead outbox jobs và dead-lettered messages cần con người can thiệp, nhưng chưa có công cụ hỗ trợ | Tồn đọng âm thầm (silent backlog) | Runbook + màn hình quản trị |
| Chưa thể xoay vòng (rotate) khóa ký token (thiếu `kid`) | Nếu lộ khóa phải cấp lại toàn bộ phiên đăng nhập | Key rotation |
| Chưa có tính năng xóa workspace; khi thêm cần đưa việc xóa file vào hàng đợi | File mồ côi (orphaned files) | Làm cùng tính năng |
| Chưa có đặt lại mật khẩu hoặc gửi email | Admin phải tự copy link mời thủ công | Sau này |
| Timeout cho outbox handler dùng chung một giá trị (2 phút) cho mọi loại job | Các job chạy lâu có thể bị timeout | Timeout theo từng loại job |
| Retrieval mới chỉ dùng vector; file PDF dạng scan không có text | Bỏ sót từ khóa chính xác, bảng biểu, bản scan | Hybrid search, reranking, OCR |
| Dùng chung một database cho mọi service | Phụ thuộc chéo qua các bảng | Giảm thiểu bằng quy tắc mỗi bảng một service ghi; tách riêng nếu một service cần scale độc lập |
| Chưa có hạn mức token hoặc chi phí theo từng workspace | Một workspace có thể tiêu tốn nhiều chi phí dù vẫn trong giới hạn rate limit | Gateway budgets |

## 11. Bảng thuật ngữ

| Thuật ngữ | Ý nghĩa |
|---|---|
| **Workspace** | Một tenant: một doanh nghiệp cùng các thành viên, tài liệu, hội thoại và chính sách AI của họ. |
| **Membership / role** | Vị trí của một người dùng trong một workspace: `admin`, `staff` hoặc `client`. Một người dùng có thể là admin ở workspace này và là client ở workspace khác. |
| **Visibility** | `internal` (admin và staff) hoặc `client_common` (bao gồm cả client). Được thiết lập cho từng tài liệu. |
| **Login family** (`fid`) | Toàn bộ các token được cấp từ một lần đăng nhập, xuyên qua mọi lần refresh. Thu hồi family này sẽ đăng xuất phiên đăng nhập đó ở mọi nơi. |
| **Presigned URL** | Một URL storage do API ký, cho phép thực hiện đúng một thao tác trên một object trong thời gian ngắn, giúp file không bao giờ phải đi qua API. |
| **Outbox job** | Một dòng trong bảng `outbox_jobs` mô tả công việc cần thực hiện sau khi commit; được thực thi bởi một worker dùng cơ chế lease. |
| **Lease / fencing token** | Quyền giữ việc có giới hạn thời gian của một worker đối với một job, kèm token ngăn worker đó thay đổi bất cứ thứ gì sau khi quyền giữ việc đã chuyển sang worker khác. |
| **Reconcile** | Xử lý message bằng cách đọc trạng thái hiện tại và đưa đích đến về khớp với trạng thái đó, thay vì áp dụng trực tiếp event. Giúp message trùng lặp hoặc sai thứ tự trở nên vô hại. |
| **Chunk / passage** | Một đoạn của tài liệu (≤ 1,200 ký tự, 200 ký tự overlap) được embed và lưu trong Qdrant; passage là một chunk tìm được qua quá trình tìm kiếm. |
| **Embedding** | Một vector biểu diễn văn bản; các văn bản có vector gần nhau thì mang ý nghĩa tương đồng. Chỉ so sánh được trong cùng một model. |
| **Alias / route** | Tên model mà bên gọi sử dụng (`chat-fast`) và danh sách có thứ tự các model từ các provider đứng sau nó. |
| **External provider** | Nhà cung cấp model nằm bên ngoài deployment của Enclave (NVIDIA, Anthropic). Opt-in theo từng workspace. |
| **Grounded answer** | Câu trả lời có trích dẫn ít nhất một nguồn; nếu không, Enclave sẽ thông báo không có đủ thông tin. |
| **Hidden answer** | Câu trả lời trước đó mà người đọc không còn quyền đọc các nguồn của nó: được hiển thị không có nội dung lẫn citation, và bị loại khỏi lịch sử gửi cho model. |
| **SSE** | Server-Sent Events: phản hồi `text/event-stream` mà server ghi theo từng phần, dùng để stream câu trả lời. |
