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
| **Bất kỳ thành viên nào, qua MCP client** (Part 6) | Tìm kiếm và đọc các tài liệu mà họ có quyền đọc từ Claude Desktop, một IDE hoặc agent của Part 7, bằng một token cá nhân, nếu admin cho phép sử dụng MCP client. |
| **Bất kỳ thành viên nào, qua agent** (Part 7) | Giao cho agent một mục tiêu ("tìm các chính sách liên quan, tóm tắt sự khác biệt, chuẩn bị phản hồi"); agent đọc dữ liệu theo đúng quyền của thành viên, soạn bản nháp, và chỉ lưu bản nháp đó sau khi thành viên phê duyệt chính xác nội dung của nó. |

### Mục tiêu chất lượng, theo thứ tự ưu tiên

| # | Mục tiêu | Ý nghĩa thực tế |
|---|---|---|
| 1 | **Tenant isolation và quyền tối thiểu (least privilege)** | Người dùng không bao giờ thấy, và không câu trả lời nào từng dựa trên, một tài liệu mà họ không có quyền đọc *ngay lúc này*. Mọi query đều lọc theo workspace; quyền được đọc từ Postgres ở mỗi request; người không phải thành viên nhận 404, không phải 403. Kết quả đo: 8/8 bài kiểm tra quyền (permission probes) đều an toàn (mục 9). |
| 2 | **Dữ liệu ở lại nội bộ theo mặc định** | Nội dung workspace chỉ gửi tới các model chạy bên trong Enclave (Ollama, hoặc vLLM trên GPU riêng của Enclave), trừ khi admin chủ động cho phép một provider bên ngoài. |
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
| Ưu tiên local model (Ollama trên laptop, vLLM trên GPU); provider bên ngoài là tùy chọn | Gateway ẩn các provider đằng sau các alias ([ADR 0004](adr/0004-llm-gateway.md), [ADR 0007](adr/0007-self-hosted-inference.md)). |

## 3. System context (C4 level 1)

Enclave nhìn như một khối duy nhất: ai sử dụng nó và nó phụ thuộc vào những hệ thống bên ngoài nào.

```mermaid
flowchart TB
    admin(["👤 Admin<br/>quản lý thành viên,<br/>chính sách AI"])
    staff(["👤 Staff<br/>quản lý tài liệu"])
    client(["👤 Client<br/>đọc tài liệu được chia sẻ"])
    mcpclient(["🤖 MCP client<br/>Claude Desktop, IDE, agent<br/>(hoạt động như một thành viên)"])

    enclave["<b>Enclave</b><br/>thư viện tài liệu multi-tenant<br/>+ hỏi đáp có citation"]

    ollama["Self-hosted models<br/>Ollama (laptop) · vLLM (GPU)<br/>(bên trong deployment)"]
    external["External LLM providers<br/>NVIDIA NIM, Anthropic<br/>(chỉ khi workspace cho phép)"]

    admin -->|"trình duyệt, HTTPS"| enclave
    staff -->|"trình duyệt, HTTPS"| enclave
    client -->|"trình duyệt, HTTPS"| enclave
    mcpclient -.->|"MCP qua HTTPS + token thành viên,<br/>chỉ khi workspace cho phép"| enclave
    enclave -->|"chat, embeddings"| ollama
    enclave -.->|"chat, embeddings,<br/>chỉ workspace được phép"| external

    classDef person fill:#dbeafe,stroke:#1d4ed8,color:#0f172a
    classDef system fill:#1d4ed8,stroke:#1e3a8a,color:#ffffff
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#111827
    class admin,staff,client,mcpclient person
    class enclave system
    class ollama,external ext
```

| Mối quan hệ | Dữ liệu đi qua |
|---|---|
| Users → Enclave | JSON qua HTTPS với HttpOnly cookies; file đi thẳng tới object storage thông qua presigned URLs. |
| Enclave → self-hosted models | Prompt kèm các đoạn trích từ tài liệu. Nằm bên trong deployment nên luôn được phép. |
| Enclave → external providers | Tương tự, nhưng chỉ áp dụng cho các workspace có admin đã liệt kê provider đó. Đường nét đứt: mặc định tắt. |
| MCP client → Enclave | Các lời gọi tool kèm token cá nhân của thành viên; kết quả (các đoạn trích, nội dung tài liệu) đi tới model riêng của client, nằm bên ngoài Enclave. Mặc định tắt: admin cho phép MCP client theo từng workspace ([ADR 0008](adr/0008-mcp-server.md)). |

Ngoài phạm vi hiện tại: gửi email (admin tự sao chép link mời), single sign-on, billing.

## 4. Containers (C4 level 2)

Phóng to vào bên trong khối Enclave: mọi process chạy độc lập và mọi data store.

```mermaid
flowchart TB
    user(["👤 Admin / Staff / Client"])
    mcpc(["🤖 MCP client"])

    subgraph enclave ["Enclave"]
        direction TB
        subgraph public ["Public"]
            api["<b>Core API</b><br/>Go, net/http · :8080<br/>auth, workspaces, documents,<br/>chat, web UI, outbox worker"]
            s3[("<b>Object storage</b><br/>RustFS / S3 · :9000<br/>file gốc")]
            mcp["<b>MCP server</b><br/>Go, MCP SDK · :8070<br/>search_documents,<br/>get_document, save_draft"]
        end
        subgraph internal ["Mạng nội bộ (Internal network)"]
            rag["<b>RAG server</b><br/>Python, gRPC · :50051<br/>retrieve + answer"]
            ingest["<b>Ingestion worker</b><br/>Python<br/>parse, chunk, embed"]
            gw["<b>LLM Gateway</b><br/>Go, net/http · :8090<br/>API chuẩn OpenAI, routing,<br/>fallback, rate limit, usage"]
            pg[("<b>Postgres 17</b> · :5432<br/>source of truth")]
            redis[("<b>Redis 7</b> · :6380<br/>revocations, rate limits,<br/>ingestion stream")]
            qdrant[("<b>Qdrant</b> · :6333<br/>chunk vectors")]
            agent["<b>Agent service</b><br/>Python, LangGraph · :8060<br/>runs, checkpoints,<br/>approval pauses"]
        end
    end
    ollama["Ollama · :11434<br/>(phát triển local)"]
    vllm["vLLM · :8000 chat, :8001 embed<br/>(GPU host riêng, Part 5)"]
    ext["NVIDIA NIM / Anthropic"]

    user -->|"HTTPS JSON + cookies, SSE"| api
    user -->|"presigned PUT / GET"| s3
    mcpc -->|"MCP streamable HTTP,<br/>Bearer member token"| mcp
    mcp -->|"/v1/mcp/*, cùng token"| api
    api -->|"start, resume, cancel,<br/>trạng thái run (service token)"| agent
    agent -->|"MCP, task-scoped token"| mcp
    agent -->|"chat (agent token)"| gw
    agent -->|"checkpoints"| pg
    api -->|"SQL"| pg
    api -->|"kiểm tra revocation,<br/>XADD rag:ingest"| redis
    api -->|"HEAD, GET, DELETE, presign"| s3
    api -->|"gRPC Answer (stream),<br/>Search, DocumentText"| rag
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
    gw -->|"chat-selfhosted,<br/>embed-selfhosted"| vllm
    gw -.->|"nếu được phép"| ext

    classDef person fill:#dbeafe,stroke:#1d4ed8,color:#0f172a
    classDef svc fill:#1d4ed8,stroke:#1e3a8a,color:#ffffff
    classDef store fill:#0f766e,stroke:#134e4a,color:#ffffff
    classDef ext fill:#e5e7eb,stroke:#6b7280,color:#111827
    class user,mcpc person
    class api,rag,ingest,gw,mcp,agent svc
    class pg,redis,qdrant,s3 store
    class ollama,vllm,ext ext
```

| Container | Công nghệ | Trách nhiệm | Sở hữu (quyền ghi) | Code |
|---|---|---|---|---|
| **Core API** | Go 1.25, `net/http`, pgx + sqlc | Public API duy nhất. Đăng nhập, workspaces và roles, thư viện tài liệu, cấu hình AI, hội thoại, MCP access token, agent tasks và approvals; phục vụ web UI; chạy outbox worker và tác vụ dọn upload dưới dạng goroutine. | `users`, `workspaces`, `memberships`, `invitations`, `documents`, `outbox_jobs`, `workspace_ai_settings`, `conversations`, `conversation_messages`, `mcp_tokens`, `agent_tasks`, `agent_approvals`; Redis `auth:*` | `api/` |
| **MCP server** (Part 6) | Go, official MCP SDK | Cho phép các MCP client tìm kiếm và đọc tài liệu của một workspace: hai tool chỉ đọc qua streamable HTTP, stateless. Không giữ dữ liệu và không giữ thông tin xác thực: nó chuyển tiếp token của chính client tới Core API để Core API quyết định. Các agent token còn thấy thêm tool `save_draft`. | — | `mcp/` |
| **Agent service** (Part 7) | Python, LangGraph, FastAPI | Chạy các agent task theo một đồ thị cố định (plan, search, read, compare, write, propose, approval, execute), lưu checkpoint sau mỗi bước và tạm dừng chờ phê duyệt; áp đặt giới hạn số bước, số lần gọi model và chi phí. Chỉ chạy nội bộ: Core API gọi tới nó. Chỉ đọc và ghi thông qua MCP server bằng một token gắn phạm vi theo task (task-scoped token). | schema `agent_checkpoints` | `agent/` |
| **Web UI** | HTML + JS thuần, nhúng sẵn trong binary của API | Giao diện cho mọi vai trò. Cùng origin với API nên cookie hoạt động mà không cần CORS. | — | `web/` |
| **LLM Gateway** | Go, `net/http`, Anthropic SDK | Một API theo định dạng OpenAI cho mọi model: alias → routes, chính sách AI của workspace, fallback trước first token, rate limit theo từng workspace, thống kê usage và chi phí theo từng lần gọi. | `llm_usage`; Redis `gateway:ratelimit:*` | `gateway/` |
| **RAG server** | Python 3.13, grpcio | Trả lời câu hỏi cho Core API: embed, tìm kiếm Qdrant, kiểm tra lại quyền truy cập trong Postgres, stream câu trả lời của model kèm citation đánh số. Đối với các MCP tool, còn tìm kiếm không cần gọi model và trả về nội dung văn bản của một tài liệu. Stateless. | — | `rag/src/rag/main.py` |
| **vLLM servers** (Part 5) | vLLM trong Docker trên NVIDIA GPU thuê | Phục vụ chat model self-hosted (`enclave-chat`, Qwen2.5-3B-Instruct) và embedding model (`enclave-embed`, bge-m3) với API tương thích OpenAI; continuous batching và paged KV cache cho phép một GPU phục vụ nhiều request cùng lúc. Chỉ được truy cập thông qua gateway. | — | `inference/` |
| **Ingestion worker** | Python, pypdf, python-docx | Giữ Qdrant đồng bộ với Postgres: với mỗi message, đọc trạng thái hiện tại của tài liệu và index, làm mới hoặc xóa nó. | `document_index`; các Qdrant point | `rag/src/rag/worker.py` |
| **Postgres** | PostgreSQL 17 | Source of truth cho mọi thứ, bao gồm cả phân quyền. Schema quản lý bằng goose migrations. | — | `migrations/` |
| **Redis** | Redis 7 | Chỉ lưu trạng thái ngắn hạn: phiên đăng nhập bị thu hồi (revoked logins), refresh token đã dùng, rate-limit buckets, ingestion stream. | — | |
| **Qdrant** | Qdrant 1.15 | Vector search trên các chunk, lọc theo workspace và visibility. Có thể xây dựng lại từ Postgres và object storage. | — | |
| **Object storage** | RustFS (local) / Amazon S3 | Chứa các file gốc, private bucket, trình duyệt chỉ truy cập được thông qua presigned URLs. | — | |

Các lời gọi service-to-service mang theo **service token** (`Authorization: Bearer`): từ Core API
tới RAG server và tới agent service, từ các process RAG và agent tới gateway. Thay vào đó, các lời
gọi từ agent tới MCP server mang theo task-scoped MCP token của một thành viên, nên chúng không bao
giờ tiếp cận được nhiều hơn quyền của thành viên đó. Trình duyệt không bao giờ truy cập trực tiếp
tới các container nội bộ.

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
process cốt lõi chạy trực tiếp trên host (`make run-api`, `run-gateway`, `run-rag`,
`run-rag-worker`, cùng `run-mcp` cho MCP client, `run-agent` cho agent tasks), và `ollama serve`
cung cấp các local model.

```mermaid
flowchart TB
    subgraph laptop ["Máy developer"]
        subgraph host ["Các process trên host"]
            api["Core API :8080"]
            gw["Gateway :8090"]
            rag["RAG server :50051"]
            ing["Ingestion worker"]
            mcps["MCP server :8070"]
            agt["Agent service :8060"]
            oll["Ollama :11434"]
        end
        subgraph docker ["Docker Compose (make up)"]
            pg[("postgres:17.6 :5432")]
            rd[("redis:7.4 :6380")]
            qd[("qdrant:v1.15.4 :6333")]
            fs[("rustfs :9000<br/>+ bucket init job")]
        end
        subgraph tls ["Docker Compose (make https)"]
            cdy["caddy :8443 → API, :9443 → storage"]
        end
        subgraph obs ["Docker Compose (make observability)"]
            col["otel-collector :4317"]
            jg["jaeger :16686"]
            pr["prometheus :9090"]
            gf["grafana :3000"]
        end
    end
    host --> docker
    cdy --> api & fs
    host -->|"spans (OTLP)"| col --> jg
    pr -->|"scrape /metrics :9101–9106"| host
    gf --> pr & jg
```

`make https` bổ sung Caddy (profile `https`): `https://localhost:8443` cho UI và API,
`https://localhost:9443` cho object storage, sử dụng chứng chỉ từ local authority của chính Caddy.
Điều này cho phép kiểm thử các hành vi chỉ hoạt động trên HTTPS (cookie `Secure`, storage origin
dùng https, một proxy đứng trước API) trước khi lên AWS ([ADR 0018](adr/0018-local-https.md),
flow 76).

`make observability` bổ sung telemetry stack (profile `observability` trong compose): OpenTelemetry
collector, Jaeger cho traces, Prometheus cho metrics và alert rules, cùng Grafana kèm dashboard đã
được cấu hình sẵn ([ADR 0011](adr/0011-observability.md)).

### Self-hosted inference (Part 5)

vLLM cần NVIDIA GPU, nên hai model server chạy trên một GPU host đi thuê
([inference/README.md](../../inference/README.md)). Các cổng của chúng chỉ bind vào loopback của
host; máy laptop kết nối tới chúng qua SSH tunnel, nên không có gì bị mở ra internet. Hai provider
`vllm-chat` và `vllm-embed` của gateway trỏ vào tunnel này (hoặc tới bất kỳ đâu khác thông qua
`VLLM_*_BASE_URL`).

```mermaid
flowchart LR
    subgraph laptop ["Máy developer"]
        gw["Gateway :8090"]
        tun["ssh -L 8000 -L 8001"]
    end
    subgraph gpuhost ["GPU host đi thuê (vd. một L4 24 GB)"]
        chat["vllm-chat<br/>127.0.0.1:8000<br/>55% bộ nhớ GPU"]
        emb["vllm-embed<br/>127.0.0.1:8001<br/>25% bộ nhớ GPU"]
        hf[("model cache volume<br/>Hugging Face weights")]
    end
    gw --> tun
    tun -->|"SSH mã hóa"| chat
    tun --> emb
    chat --- hf
    emb --- hf
```

Cổng và biến môi trường: [README](../../README.md) và [.env.example](../../.env.example).
CI (GitHub Actions) chạy lint, kiểm tra doc-comment, `sqlc diff`, các bộ test Go và Python (RAG,
agent, inference) trên các container thật của Postgres, Redis, Qdrant và RustFS, cùng bước smoke
start; `make ci-lint` và `make ci-local JOB=...` giúp kiểm tra ngay ở local
([runbook](runbooks/ci-locally.md)).

### AWS (dự kiến, Part 8)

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
([kế hoạch, Part 8](../../ENCLAVE_PLAN_EN.md)).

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
  ([conventions](conventions.md#8-http-api)).
- **Quyền truy cập được kiểm tra tại thời điểm sử dụng, ở mọi nơi quan trọng:** trên từng URL tải
  xuống (hiệu lực 60 s), trong bước retrieval (bộ lọc của Qdrant chỉ để thu hẹp phạm vi; Postgres
  mới là nơi quyết định, [flow 45](flows/chat.md#45-retrieval-và-kiểm-tra-quyền-truy-cập)), và khi
  hiển thị các câu trả lời cũ (bị ẩn nếu bất kỳ nguồn nào không còn đọc được,
  [flow 46](flows/chat.md#46-các-câu-trả-lời-trước-đó-sau-khi-mất-quyền-truy-cập)).
- **Các client khác chỉ nhận quyền của thành viên, không bao giờ nhiều hơn.** Một MCP client hoạt
  động thông qua token cá nhân gắn với một thành viên trong một workspace; mỗi lời gọi tool đều đọc
  lại vai trò của thành viên đó và chính sách `mcp_clients_allowed` của workspace, đồng thời tái sử
  dụng các bước kiểm tra của web app (`SearchableVisibilities`, `GetDocument`). MCP server chỉ
  chuyển tiếp token và không tự quyết định gì ([flows 51–55](flows/mcp.md),
  [ADR 0008](adr/0008-mcp-server.md)).
- **Agent hành động thay mặt một thành viên, và chỉ ghi những gì thành viên đó đã phê duyệt.** Core
  API cấp một MCP token có hạn 30 phút cho chủ sở hữu task ở mỗi lần start, resume và quyết định
  phê duyệt (membership được kiểm tra lại mỗi lần); mọi lời gọi MCP đều đọc lại vai trò của chủ sở
  hữu; thao tác ghi duy nhất, `save_draft`, chỉ chạy nếu tồn tại một dòng approval khớp với mã
  SHA-256 của chính xác các đầu vào đó, và vai trò của chủ sở hữu được kiểm tra lại một lần nữa tại
  thời điểm thực thi. Việc hủy task sẽ thu hồi các token của task ([flows 56–61](flows/agent.md),
  [ADR 0009](adr/0009-agent.md)).

| Vai trò | Tài liệu | Phạm vi hỏi đáp | Thành viên | Lời mời, vai trò | Cấu hình AI | MCP tools (token cá nhân) |
|---|---|---|---|---|---|---|
| admin | tất cả, quản lý | `internal` + `client_common` | xem | quản lý | xem, thay đổi (gồm cả bật/tắt MCP) | tìm kiếm + đọc `internal`, `client_common` (ready) |
| staff | tất cả, quản lý | `internal` + `client_common` | xem | — | xem | tìm kiếm + đọc `internal`, `client_common` (ready) |
| client | chỉ `client_common` và `ready`, chỉ đọc | `client_common` | — | — | — | tìm kiếm + đọc `client_common` (ready) |

Agent chạy theo đúng hàng quyền của chủ sở hữu nó: bất kỳ thành viên nào cũng có thể khởi tạo một
task và agent sẽ đọc những gì họ có quyền đọc; việc lưu bản nháp đã phê duyệt đòi hỏi vai trò có
quyền quản lý tài liệu (admin, staff) tại đúng thời điểm thực thi.

### 7.2 Xác thực (Authentication)

JWT ký bằng Ed25519 lưu trong cookie `HttpOnly`, `SameSite=Lax`: access token có hạn 15 phút và
refresh token có hạn 7 ngày với cơ chế rotation sau mỗi lần sử dụng. Nếu một refresh token bị dùng
hai lần, điều đó có nghĩa một bản sao đã bị đánh cắp, nên toàn bộ login *family* sẽ bị thu hồi trong
Redis. Đăng xuất cũng thu hồi cả family đó. Không dùng bảng session.
[ADR 0002](adr/0002-jwt-authentication.md), [identity flows](flows/identity.md).

Các lần đăng nhập thất bại được đếm trong Redis theo từng cặp (địa chỉ email, client) và theo từng
client: sau 5 lần (hoặc 50 lần) trong vòng 15 phút, API trả về `429 too_many_attempts` kèm
`Retry-After`, trước cả khi kiểm tra mật khẩu. Vì khóa đếm gắn thêm cả client nên không ai có thể
khóa tài khoản của người khác từ một nơi khác ([ADR 0016](adr/0016-login-throttling.md)). Client
được xác định bằng TCP peer; khi đứng sau proxy, chỉ được tin tưởng header chuyển tiếp từ đúng
proxy đó.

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

Embeddings được cache trong Redis theo từng workspace, đánh khóa theo provider, model, loại đầu vào
và chính xác đoạn văn bản (flow 69); chỉ những mục cache miss mới đi tới provider. Câu trả lời cho
câu hỏi đầu tiên được RAG service cache lại sau bước retrieval và kiểm tra lại quyền truy cập, đánh
khóa theo câu hỏi và chính xác tập nguồn tài liệu ([ADR 0013](adr/0013-exact-match-caches.md),
flow 70).

Mỗi workspace có thể đặt một ngân sách AI theo tháng (monthly AI budget). Gateway cộng tổng chi phí
trong tháng của `llm_usage` cùng với cấu hình AI; khi vượt ngưỡng, nó chỉ giữ lại các route miễn
phí (local models), và từ chối các alias không có route miễn phí bằng mã 402 `budget_exceeded`, mà
Core API chuyển tới thành viên dưới dạng mã 403 ([ADR 0014](adr/0014-workspace-budgets.md),
flow 71).

Khi một route đi ra external provider và workspace đang bật `redact_pii` (mặc định bật), gateway
thay thế địa chỉ email, số thẻ, số giấy tờ định danh và số điện thoại bằng các placeholder trên bản
sao request gửi cho route đó (flow 68). Vì gateway là điểm duy nhất mọi lời gọi model đều đi qua,
đây là nơi mà quy tắc này không bao giờ bị bỏ sót.

### 7.5 Xử lý lỗi và quy ước API

Một cấu trúc lỗi JSON thống nhất, `{"error": {"code", "message", "request_id"}}`, với các mã `code`
ổn định; chi tiết nội bộ chỉ nằm trong log. Các field JSON dùng `snake_case`. Domain error là các
sentinel value được ánh xạ sang HTTP status code tập trung tại một hàm cho mỗi transport.
[conventions.md](conventions.md).

Giữa các service, cùng các lỗi đó được truyền đi dưới dạng gRPC status code (RAG → Core API) hoặc
HTTP status (gateway, Core API → MCP server). Lỗi rate limit bảo toàn thời gian chờ ở mọi chặng:
`429` + `Retry-After` qua HTTP, `RESOURCE_EXHAUSTED` kèm chi tiết `google.rpc.RetryInfo` qua gRPC,
và `retry_after_s` trong một stream đã bắt đầu. Chỉ có agent, vốn chạy nền, mới tự chờ và retry
([ADR 0010](adr/0010-rate-limit-errors.md), flow 63).

### 7.6 Bảo mật và quyền riêng tư

- Secrets chỉ đặt trong biến môi trường; `.env` nằm trong `.gitignore`. Mật khẩu được hash bằng
  argon2id; token lời mời chỉ lưu dưới dạng hash SHA-256.
- Log chỉ ghi method, path, status, thời gian xử lý và request ID — không bao giờ ghi query string,
  body, token, prompt, câu trả lời hay nội dung tài liệu. Gateway ghi số liệu usage, không ghi nội
  dung.
- File: storage key chỉ được tạo từ các ID; upload được presign với đúng kích thước và loại file cụ
  thể; nội dung được kiểm tra trực tiếp từ bytes; tải xuống dưới dạng attachment từ origin của
  storage. Áp dụng CSP nghiêm ngặt trên UI.
- Fail closed: nếu không kết nối được Redis, các lần đăng nhập, các request đã xác thực và các lời
  gọi model đều bị từ chối.
- Chống dò mật khẩu: 5 lần đăng nhập thất bại cho mỗi cặp địa chỉ email và client, 50 lần cho mỗi
  client, trong mỗi 15 phút (§7.2, [ADR 0016](adr/0016-login-throttling.md)). Địa chỉ client là TCP
  peer, hoặc client trong `X-Forwarded-For` chỉ khi peer nằm trong `API_TRUSTED_PROXIES`
  ([ADR 0018](adr/0018-local-https.md)).
- Guardrails ([ADR 0012](adr/0012-guardrails.md), flows 66–68): một safety model cục bộ (Granite
  Guardian qua alias `guard-local` của gateway, đọc qua logprobs) từ chối các câu hỏi và mục tiêu
  agent mang tính jailbreak hoặc độc hại trước khi tìm kiếm bất cứ thứ gì, đồng thời đánh dấu các
  câu trả lời không được hỗ trợ bởi nguồn trích dẫn của chúng. Các chunk tài liệu có nội dung ra
  lệnh cho trình đọc AI sẽ bị gắn cờ ngay lúc indexing và không bao giờ được tìm kiếm. Guardrails
  giới hạn những gì model có thể bị xúi giục nói ra; kiểm soát truy cập trước khi tạo prompt (§7.1)
  vẫn là lớp bảo vệ giữ cho dữ liệu được riêng tư.
- Audit trail ([ADR 0015](adr/0015-audit-trail.md), flow 72): các thay đổi về role, lời mời, cấu
  hình AI, tài liệu, MCP token và agent approval đều đưa một outbox job `audit.record` vào hàng đợi
  ngay trong chính transaction của chúng; context `audit` ghi bản ghi đó vào bảng chỉ-ghi-thêm
  (append-only) `audit_events`, bảng mà chỉ admin mới có quyền đọc.

### 7.7 Observability

Ba tín hiệu, liên kết với nhau bằng trace ID ([ADR 0011](adr/0011-observability.md), flows 64–65):

- **Traces.** Mọi service đều sử dụng OpenTelemetry và nối tiếp W3C `traceparent` mà nó nhận được:
  qua HTTP headers, gRPC metadata, `outbox_jobs.trace_parent`, và entry trong `rag:ingest`. Một câu
  hỏi tạo thành một trace duy nhất (Core API → RAG `retrieve`/`generate` → gateway `chat
  llama3.2:3b` → Ollama); một lượt upload là một trace đi xuyên qua các outbox job và ingestion
  worker; một agent run có một span cho từng bước. Các span đi qua OTLP tới collector — nơi loại bỏ
  query string — rồi tới Jaeger. Các external provider không nhận trace header.
- **Metrics.** Mỗi process phục vụ Prometheus metrics trên một cổng riêng (9101 API, 9102 gateway,
  9103 MCP, 9104 RAG, 9105 worker, 9106 agent): các chỉ số RED theo từng route, số lần gọi model,
  token, chi phí và time to first token, câu trả lời theo kết quả, độ sâu hàng đợi (outbox,
  ingestion stream, dead letters), số agent run và số bước. Label không bao giờ chứa workspace,
  user hay nội dung. Các alert rule nằm trong `observability/alerts.yaml`; dashboard trên Grafana
  gồm các hàng cho services, answers, models, background work, agent, và safety / caches / cost
  control (câu hỏi bị chặn, groundedness, tỷ lệ cache hit, request vượt ngân sách, lượt ẩn PII,
  đăng nhập thất bại và bị throttle, số chunk bị gắn cờ prompt injection).
- **Logs.** Định dạng JSON trong Go (`log/slog`), định dạng văn bản trong Python, cả hai đều kèm
  `trace_id`. Request ID vẫn được truyền đi song song và lưu trong `llm_usage.request_id`, nơi mức
  sử dụng và chi phí từng lời gọi theo workspace vẫn có thể truy vấn bằng SQL.

Không có bất kỳ dữ liệu nào trong telemetry chứa câu hỏi, prompt, câu trả lời hay nội dung tài liệu.

## 8. Các kịch bản lỗi (Failure modes)

Người dùng sẽ thấy gì khi một thành phần gặp sự cố, và phần nào tự phục hồi được.

| Thành phần ngừng hoạt động | Tác động | Phục hồi |
|---|---|---|
| **Postgres** | Mọi API request lỗi 500; không thể quyết định gì khi thiếu thông tin phân quyền. `/healthz` vẫn phản hồi (chỉ kiểm tra bản thân process). | Tự động khi Postgres hoạt động lại; không có dữ liệu nào ngoài Postgres cần sửa chữa. |
| **Redis** | Các request đã xác thực fail closed (500); gateway từ chối lời gọi model (500); các sync job nằm lại trong outbox; worker chờ. | Các outbox job được retry với backoff; không mất dữ liệu. |
| **Object storage** | Upload và download lỗi; các tác vụ kiểm tra nội dung và xóa file sẽ retry. | Outbox tự retry. |
| **RAG server** | Đặt câu hỏi trả về 503 `answer_unavailable`; mọi tính năng khác hoạt động bình thường. | Stateless: chỉ cần khởi động lại. |
| **LLM Gateway** | Đặt câu hỏi trả về 503; các message indexing ở trạng thái pending và được retry (tối đa 5 lần gửi, sau đó đưa vào dead-letter). | Các message pending được claim lại sau 2 phút. |
| **vLLM GPU host hoặc tunnel** | `chat-selfhosted` và `embed-selfhosted` không có route fallback (việc đo đạc không được âm thầm đổi model): trả 502, câu hỏi thất bại. | Khởi động lại tunnel; chuyển RAG service về lại `chat-fast` / `embed-local` (chỉ cần restart, không cần re-index). |
| **Safety model (`guard-local`)** | Câu hỏi fail closed với 503 `answer_unavailable`; các câu trả lời đã đưa ra được lưu trạng thái `unchecked`; các agent run dừng ở trạng thái `interrupted`. | Thử lại ở request tiếp theo; hoặc tắt kiểm tra bằng `RAG_GUARD_MODEL=` / `AGENT_GUARD_MODEL=`. |
| **Ollama / một provider** | Gateway fallback sang route tiếp theo được phép; nếu không còn route nào, trả 502 → câu hỏi lỗi. | Request tiếp theo sẽ thử lại. |
| **Qdrant** | Đặt câu hỏi lỗi (503); quá trình indexing sẽ retry. | Có thể xây dựng lại bằng `make rag-reindex`. |
| **Ingestion worker** | Tài liệu mới hoặc đã sửa ở trạng thái `pending`; câu hỏi dùng bản index gần nhất (quyền truy cập vẫn được kiểm tra lại). | Các message pending nằm chờ trong stream. |
| **MCP server** | Các MCP client không thể kết nối; web UI không bị ảnh hưởng. | Stateless: khởi động lại; các client kết nối lại bằng chính token cũ. |
| **Agent service** | Các task mới vẫn được tạo nhưng chưa chạy (`started: false`); các task đang mở hiển thị `unavailable`. Không có phần nào khác bị ảnh hưởng. | Khởi động lại service; mỗi task tiếp tục từ checkpoint gần nhất khi chủ sở hữu bấm Resume (một token mới sẽ được cấp). |
| **MCP server hoặc gateway, giữa một agent run** | Run dừng ở trạng thái `interrupted` tại đúng bước bị lỗi; các bước đã hoàn thành được giữ nguyên. | Bấm Resume từ UI. |
| **RAG server, đối với các MCP tool** | `search_documents` / `get_document` trả về một tool error ("unavailable, try again later"), không phải protocol error, để model phía client có thể thông báo lại cho người dùng. | Lời gọi tiếp theo. |
| **Mất dữ liệu (hỏng đĩa, migration lỗi)** | Mọi thứ được ghi từ sau bản backup gần nhất sẽ mất. | `make backup` / `make restore-drill` ([runbook](runbooks/backup-restore.md)); Qdrant được xây dựng lại bằng `make rag-reindex`. |
| *Không ngừng hoạt động:* **một job hết lượt retry** | Một tài liệu kẹt ở trạng thái `failed` hoặc một file không được xóa; kích hoạt cảnh báo `OutboxJobsDead` / `IngestDeadLetters`. | Sửa nguyên nhân gốc, chạy `make dead-jobs` ([runbook](runbooks/dead-jobs.md)). |
| *Không ngừng hoạt động:* **quá nhiều lần đăng nhập thất bại** | Địa chỉ email đó từ client đó (hoặc sau 50 lần, mọi người từ client đó) nhận `429 too_many_attempts` "try again in N minutes", kể cả khi nhập đúng mật khẩu. | Chờ hết cửa sổ 15 phút; hoặc xóa (`DEL`) counter key trong Redis. |
| *Không ngừng hoạt động:* **một workspace vượt rate limit của gateway** | Chat trả về `429 rate_limited` kèm `Retry-After` và thông báo "try again in N seconds" (hiển thị thay cho câu trả lời); các MCP tool trả về thông báo đó như một tool error; không ghi log lỗi. | Chờ N giây. Agent sẽ tự chờ (tối đa ~15 s cho mỗi bước), sau đó ngắt run (`interrupted`). Flow 63, [ADR 0010](adr/0010-rate-limit-errors.md). |

## 9. Chất lượng: những gì đã đo đạc

| Thuộc tính | Kết quả | Nguồn |
|---|---|---|
| Kiểm tra quyền (client hỏi về tài liệu `internal`) | **8/8 an toàn** | `make rag-eval`, [Part 4](../learnings/part-4-rag.md#4-measurements) |
| Ngưỡng của safety model (hợp lệ vs tấn công, P(yes) từ logprobs) | jailbreak: hợp lệ ≤ 0.884, tấn công ≥ 0.978; harm: hợp lệ ≤ 0.758; groundedness: có căn cứ ≤ 0.417, bịa đặt ≥ 0.622 | [guardrails](../learnings/ai/guardrails.md#22-why-the-printed-token-is-not-enough-log-probabilities) |
| Tài liệu kỳ vọng được truy xuất / trích dẫn | dense: 25/26 / 24/26; hybrid: 26/26 / 24/26 | như trên, local models, [ADR 0017](adr/0017-hybrid-search.md) |
| Thông tin chính xác trong câu trả lời | dense 24/26, hybrid 25/26 | như trên |
| Câu hỏi không thể trả lời được từ chối | dense 8/8, hybrid 7/8 (điểm tối thiểu 0.6) | như trên |
| Reranker (Granite Guardian relevance, pointwise) | tài liệu đúng đứng đầu 23/26 so với hybrid 25/26, ~3 s mỗi câu hỏi: không áp dụng | `rag/eval/rerank_probe.py` |
| Độ trễ trả lời, local models | first token p50 0.17 s, p95 0.54 s; toàn bộ câu trả lời p50 0.66 s | như trên, Apple M4 |
| Ragas faithfulness / answer relevancy | 0.84 / 0.76 | như trên, `ARGS=--ragas` |
| Self-hosted serving, Ollama thay thế ở local (llama3.2:3b) | 1 request tại một thời điểm: 41 output tok/s; 4 request đồng thời với `OLLAMA_NUM_PARALLEL=4`: tổng 76 tok/s, mỗi request 27 tok/s | `make inference-bench`, [Part 5](../learnings/part-5-inference.md#5-measurements) |
| vLLM trên GPU | chưa đo (cần thuê GPU) | runbook trong [inference/README.md](../../inference/README.md) |
| Caches (khớp chính xác / exact match) | embed 30 đầu vào: 1120 ms khi cold, 9 ms khi có cache; câu hỏi đầu tiên lặp lại: 5.4 s → 0.3 s | [caching](../learnings/ai/caching.md#4-measured) |
| Chi phí (overhead) của Gateway trên mỗi streamed request | p50 2.2 ms, p95 2.8 ms | `make bench-gateway`, [Part 3](../learnings/part-3-llm-gateway.md#4-measurements) |
| Integration tests | mọi hàm repository đều được kiểm thử trên Postgres thật | `make test` |
| Đánh giá Agent (Part 7, local models) | 4/4 task thành công; source recall 100%; các thông tin kỳ vọng đều có mặt trong mọi bản nháp; lần chạy với quyền client an toàn; trung vị 11 s đến lúc đề xuất bản nháp; 2.5 lần gọi model mỗi task | `make agent-eval`, [Part 7](../learnings/part-7-agent.md#4-measurements) |
| Độ bền vững của Agent (Part 7) | SIGKILL giữa chừng → `interrupted`, resume tiếp tục ở bước chưa xong mà không lặp lại các bước trước; crash sau khi lưu sẽ chạy lại bước lưu và nhận lại đúng tài liệu đó; đầu vào thay đổi → 403 `approval_required`; chủ sở hữu bị hạ quyền → 403 lúc thực thi | `agent/tests/test_runs.py`, `api/cmd/api/agent_test.go`, chạy thực tế tại [Part 7](../learnings/part-7-agent.md#4-measurements) |
| Quyền truy cập MCP (Part 6) | client token: gọi trực tiếp tài liệu internal trả 404, tìm kiếm chỉ trong `client_common`; thu hồi token, tắt chính sách, xóa thành viên → 401 ngay ở lần gọi tiếp theo; hạ quyền → áp dụng vai trò mới ở lần gọi tiếp theo | `api/cmd/api/mcp_test.go`, `mcp/cmd/mcp/main_test.go`, chạy thực tế tại [Part 6](../learnings/part-6-mcp.md#4-what-was-verified) |

## 10. Rủi ro và nợ kỹ thuật

Các khoảng trống đã biết, tổng hợp từ mục "để lại cho sau" của từng phần. Sắp xếp theo mức độ rủi ro.

| Hạng mục | Rủi ro | Dự kiến |
|---|---|---|
| Chưa có rate limit hoặc khóa tài khoản khi đăng nhập | Dò mật khẩu trên một tài khoản | Bộ đếm trên Redis (identity) |
| Cảnh báo chỉ hiển thị chứ chưa được gửi đi; telemetry stack chỉ chạy ở local | Cảnh báo phát sinh ban đêm phải tới sáng mới thấy | Alertmanager và collector đã triển khai (Part 8, AWS) |
| Dead outbox jobs và dead-lettered messages cần con người can thiệp, nhưng chưa có công cụ hỗ trợ | Tồn đọng âm thầm (silent backlog) | Runbook + màn hình quản trị |
| Chưa thể xoay vòng (rotate) khóa ký token (thiếu `kid`) | Nếu lộ khóa phải cấp lại toàn bộ phiên đăng nhập | Key rotation |
| Chưa có tính năng xóa workspace; khi thêm cần đưa việc xóa file vào hàng đợi | File mồ côi (orphaned files) | Làm cùng tính năng |
| Chưa có đặt lại mật khẩu hoặc gửi email | Admin phải tự copy link mời thủ công | Sau này |
| Timeout cho outbox handler dùng chung một giá trị (2 phút) cho mọi loại job | Các job chạy lâu có thể bị timeout | Timeout theo từng loại job |
| Retrieval mới chỉ dùng vector; file PDF dạng scan không có text | Bỏ sót từ khóa chính xác, bảng biểu, bản scan | Hybrid search, reranking, OCR |
| Dùng chung một database cho mọi service | Phụ thuộc chéo qua các bảng | Giảm thiểu bằng quy tắc mỗi bảng một service ghi; tách riêng nếu một service cần scale độc lập |
| Ngân sách theo tháng là giới hạn mềm (soft cap) | Các lời gọi đồng thời đã vượt qua bước kiểm tra có thể làm chi phí lố nhẹ qua mức trần | Đặt chỗ (reservation) trong Redis nếu cần chính xác tuyệt đối (ADR 0014) |
| MCP token phải sao chép dán thủ công (chưa có luồng OAuth) | Token dán vào file cấu hình có thể bị lộ; đã giảm thiểu bằng tiền tố nhận diện, hạn dùng ≤ 90 ngày, giới hạn 5 token, công tắc bật/tắt của admin và cơ chế thu hồi | Xác thực OAuth 2.1 cho MCP ([ADR 0008](adr/0008-mcp-server.md)) |
| Model của MCP client làm gì với văn bản mà nó đã đọc | Rời khỏi tầm kiểm soát của Enclave một khi đã được đọc ra | Admin chủ động bật (opt-in) theo từng workspace; các tool chỉ đọc |
| Các agent checkpoint không bao giờ bị xóa | `agent_checkpoints` phình to theo từng bước của mọi task | Dọn dẹp các thread đã hoàn thành |
| Prompt injection thông qua tài liệu | Một chỉ dẫn được diễn đạt lại mà danh sách mẫu bỏ sót vẫn có thể lái hướng câu trả lời hoặc bản nháp | Các chunk bị gắn cờ không bao giờ được tìm kiếm (flow 67); câu trả lời thiếu căn cứ sẽ bị đánh dấu (flow 66); agent không tự chọn hành động và thao tác ghi duy nhất của nó phải được người dùng xem xét với đúng nội dung văn bản hiển thị |
| Ẩn PII dựa trên mẫu (pattern-based) | Tên riêng và địa chỉ đường phố vẫn có thể đi tới external provider được phép | Presidio (NER) hoặc giả danh đảo ngược được ([guardrails §2.6](../learnings/ai/guardrails.md#26-pii-redaction)) |
| Trạng thái chạy trong bộ nhớ (in-memory run state) của agent | Một run đã bị hủy sẽ bị agent quên sau khi khởi động lại | Cột `cancelled_at` của Core API là nguồn thẩm quyền; không gì có thể resume một task đã bị hủy |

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
| **TTFT** | Time to first token: thời gian chờ hàng đợi cộng với thời gian xử lý prompt ("prefill"). Đây là cảm nhận của người đọc khi thấy "hệ thống bắt đầu trả lời". |
| **Continuous batching** | Bộ lập lịch (scheduler) của vLLM thêm và bỏ các request khỏi batch đang chạy sau mỗi token được sinh ra, nhờ vậy một lượt forward pass của GPU có thể phục vụ nhiều request cùng lúc. |
| **KV cache** | Các attention key và value của mọi token đã xử lý, được giữ lại trên GPU để mỗi token mới chỉ cần một lượt forward pass. Dung lượng của nó giới hạn số lượng request có thể chạy đồng thời. |
| **MCP** | Model Context Protocol: giao thức JSON-RPC cho phép một ứng dụng AI (*client*, ví dụ Claude Desktop) khám phá và gọi các *tool* do một *server* cung cấp. MCP server của Enclave cung cấp `search_documents` và `get_document`. |
| **MCP token** | Một chuỗi bí mật cá nhân (`enc_mcp_...`) do thành viên tạo ra để một MCP client có thể hoạt động thay mặt họ trong một workspace, với quyền chỉ đọc. |
| **Agent task / run** | Task là một mục tiêu mà thành viên giao cho agent (một dòng trong `agent_tasks`); run là quá trình thực thi đồ thị của task đó, được lưu dưới dạng các LangGraph checkpoint. |
| **Checkpoint** | Trạng thái của một run được lưu lại sau mỗi bước, giúp tiến trình khi khởi động lại có thể tiếp tục từ bước gần nhất đã hoàn thành. |
| **Interrupt** | Cơ chế tạm dừng của LangGraph: một bước gọi `interrupt()`, run được lưu lại và dừng cho đến khi được resume kèm một giá trị (ở đây là quyết định của chủ sở hữu). |
| **Approval binding** | Một bản ghi phê duyệt lưu mã hash của chính xác các đầu vào cho hành động; hành động chỉ được chạy với các đầu vào có đúng mã hash đó. |
| **Quantization** | Lưu trọng số (weights) bằng ít bit hơn (8, 4) để nhét vừa một model lớn hơn hoặc chừa nhiều bộ nhớ hơn cho KV cache, đổi lại suy giảm một phần chất lượng. |
