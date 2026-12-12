# Các luồng runtime (Runtime flows)

Mọi luồng runtime của hệ thống dưới dạng biểu đồ Mermaid `sequenceDiagram` bám sát code thực tế. Mỗi mảng chức năng một file; các flow được đánh số liên tục trên toàn bộ các file để mỗi con số luôn ứng với đúng một flow. GitHub render trực tiếp các biểu đồ này; ở local, mọi trình xem Markdown có hỗ trợ Mermaid đều hiển thị được.

Bức tranh tổng quan (các container và cách chúng tương tác) nằm ở [docs/vi/architecture.md](../architecture.md); các thành phần bên trong từng service nằm ở [docs/vi/components.md](../components.md). Dữ liệu mà các flow này đọc và ghi (từng bảng, cột, Redis key, Qdrant point và storage object) được mô tả trong [docs/vi/database.md](../database.md).

## Danh sách file

| File | Mảng chức năng | Các flow |
|---|---|---|
| [platform.md](platform.md) | Process Core API: khởi động, middleware, web UI, health, HTTPS qua Caddy | 1–4, 76 |
| [identity.md](identity.md) | Tài khoản, đăng nhập, JWT cookie, refresh, đăng xuất | 5–10 |
| [workspaces.md](workspaces.md) | Workspace, thành viên, lời mời, cài đặt AI | 11–18 |
| [documents.md](documents.md) | Thư viện tài liệu: upload, kiểm tra, liệt kê, download, chia sẻ, xóa | 19–26 |
| [outbox.md](outbox.md) | Transactional outbox worker (các background job của Core API) | 27 |
| [gateway.md](gateway.md) | LLM Gateway: routing, streaming, fallback, rate limit | 28–36 |
| [indexing.md](indexing.md) | RAG ingestion: từ thay đổi tài liệu đến vector trong Qdrant | 37–41 |
| [chat.md](chat.md) | Hội thoại, đặt câu hỏi, retrieval, kiểm soát quyền sau khi có thay đổi, rate limit | 42–47, 63 |
| [inference.md](inference.md) | Model self-hosted: vLLM phía sau gateway, chuyển đổi, benchmark | 48–50 |
| [mcp.md](mcp.md) | MCP server: personal token, kết nối client, hai tool, kết thúc quyền truy cập | 51–55 |
| [agent.md](agent.md) | Agent: task, các bước của một run, phê duyệt, thực thi hành động, tiếp tục, hủy, đánh giá | 56–62 |
| [operations.md](operations.md) | Observability, an toàn (guardrails), chi phí và khôi phục xuyên suốt các service | 64–75 |

## Toàn bộ 76 flow

| # | Flow | Trigger | Entry point |
|---|---|---|---|
| 1 | [Khởi động và tắt Core API](platform.md#1-khởi-động-và-tắt-core-api) | khởi động process, SIGTERM | `api/cmd/api/main.go` |
| 2 | [Request pipeline](platform.md#2-request-pipeline) | mọi HTTP request | `internal/platform/httpserver/middleware.go` |
| 3 | [Web UI và các route không xác định](platform.md#3-web-ui-và-các-route-không-xác-định) | `GET /`, mọi path không khớp | `web/web.go`, `api/cmd/api/routes.go` |
| 4 | [Health check và RAG ping](platform.md#4-health-check-và-rag-ping) | `GET /healthz`, `GET /v1/debug/rag-ping` | `api/internal/diagnostics` |
| 5 | [Đăng ký tài khoản](identity.md#5-đăng-ký-tài-khoản) | `POST /v1/auth/register` | `identity/app/service.go` `Register` |
| 6 | [Đăng nhập](identity.md#6-đăng-nhập) | `POST /v1/auth/login` | `identity/app/service.go` `Login`, `identity/infra/throttle.go` |
| 7 | [Khôi phục phiên khi tải trang](identity.md#7-khôi-phục-phiên-khi-tải-trang) | khởi chạy UI, `GET /v1/me` | `web/static/app.js` `start` |
| 8 | [Request đã xác thực](identity.md#8-request-đã-xác-thực) | mọi route `/v1` sau lớp auth | `identity/transport/http.go` `RequireAuth` |
| 9 | [Refresh token](identity.md#9-refresh-token) | `POST /v1/auth/refresh` | `identity/app/service.go` `Refresh` |
| 10 | [Đăng xuất](identity.md#10-đăng-xuất) | `POST /v1/auth/logout` | `identity/app/service.go` `Logout` |
| 11 | [Tạo workspace](workspaces.md#11-tạo-workspace) | `POST /v1/workspaces` | `workspace/app/service.go` `CreateWorkspace` |
| 12 | [Liệt kê và mở workspace](workspaces.md#12-liệt-kê-và-mở-workspace) | `GET /v1/workspaces[/{ws}]` | `ListWorkspaces`, `GetWorkspace` |
| 13 | [Liệt kê thành viên](workspaces.md#13-liệt-kê-thành-viên) | `GET .../members` | `ListMembers` |
| 14 | [Mời thành viên](workspaces.md#14-mời-thành-viên) | `POST .../invitations` | `Invite` |
| 15 | [Liệt kê và thu hồi lời mời](workspaces.md#15-liệt-kê-và-thu-hồi-lời-mời) | `GET`, `DELETE .../invitations` | `ListInvitations`, `RevokeInvitation` |
| 16 | [Chấp nhận lời mời](workspaces.md#16-chấp-nhận-lời-mời) | `POST /v1/invitations/accept` | `AcceptInvitation` |
| 17 | [Đổi vai trò hoặc xoá thành viên](workspaces.md#17-đổi-vai-trò-hoặc-xoá-thành-viên) | `PATCH`, `DELETE .../members/{user}` | `ChangeRole`, `RemoveMember` |
| 18 | [Xem và thay đổi cài đặt AI](workspaces.md#18-xem-và-thay-đổi-cài-đặt-ai) | `GET`, `PUT .../ai-settings` | `workspace/app/ai.go` |
| 19 | [Upload tài liệu](documents.md#19-upload-tài-liệu) | `POST .../documents`, `.../complete` | `CreateUpload`, `CompleteUpload` |
| 20 | [Kiểm tra nội dung (chạy nền)](documents.md#20-kiểm-tra-nội-dung-chạy-nền) | outbox job `document.validate_upload` | `document/app/jobs.go` `ValidateUpload` |
| 21 | [Liệt kê tài liệu](documents.md#21-liệt-kê-tài-liệu) | `GET .../documents` | `document/app/service.go` `ListDocuments` |
| 22 | [Xem một tài liệu](documents.md#22-xem-một-tài-liệu) | `GET .../documents/{doc}` | `GetDocument` |
| 23 | [Download tài liệu](documents.md#23-download-tài-liệu) | `GET .../documents/{doc}/download` | `DownloadURL` |
| 24 | [Đổi tên, chia sẻ và hủy chia sẻ](documents.md#24-đổi-tên-chia-sẻ-và-hủy-chia-sẻ) | `PATCH .../documents/{doc}` | `UpdateDocument` |
| 25 | [Xóa tài liệu](documents.md#25-xóa-tài-liệu) | `DELETE .../documents/{doc}` | `DeleteDocument` |
| 26 | [Dọn dẹp các lượt upload bị bỏ dở](documents.md#26-dọn-dẹp-các-lượt-upload-bị-bỏ-dở) | ticker, mỗi 10 phút | `CleanupAbandonedUploads` |
| 27 | [Outbox worker](outbox.md#27-outbox-worker) | vòng lặp poll, mỗi giây | `internal/platform/outbox/outbox.go` |
| 28 | [Khởi động Gateway](gateway.md#28-khởi-động-gateway) | khởi động process | `gateway/cmd/gateway/main.go` |
| 29 | [Chat completion dạng stream](gateway.md#29-chat-completion-dạng-stream) | `POST /v1/chat/completions` (stream) | `gateway/internal/llm/app/service.go` `Chat` |
| 30 | [Chat completion không stream](gateway.md#30-chat-completion-không-stream) | `POST /v1/chat/completions` | `transport/http.go` `collectOutput` |
| 31 | [Fallback trước khi có output](gateway.md#31-fallback-trước-khi-có-output) | lỗi provider trước token đầu tiên | `chatAttempt` |
| 32 | [Lỗi sau khi output đã bắt đầu](gateway.md#32-lỗi-sau-khi-output-đã-bắt-đầu) | stream bị ngắt giữa câu trả lời | `chatAttempt` |
| 33 | [Caller hủy request](gateway.md#33-caller-hủy-request) | caller đóng kết nối | request context |
| 34 | [Embeddings](gateway.md#34-embeddings) | `POST /v1/embeddings` | `Embed` |
| 35 | [Liệt kê các model](gateway.md#35-liệt-kê-các-model) | `GET /v1/models` | `transport/http.go` `models` |
| 36 | [Rate limit](gateway.md#36-rate-limit) | mọi lời gọi chat hoặc embedding | `infra/ratelimit.go` |
| 37 | [Khởi động và dừng các process RAG](indexing.md#37-khởi-động-và-dừng-các-process-rag) | `make run-rag`, `make run-rag-worker` | `rag/src/rag/main.py`, `worker.py` |
| 38 | [Thay đổi tài liệu đi tới index](indexing.md#38-thay-đổi-tài-liệu-đi-tới-index) | outbox job `document.sync_search_index` | `document/app/jobs.go` `SyncSearchIndex` |
| 39 | [Index một tài liệu](indexing.md#39-index-một-tài-liệu) | message trên `rag:ingest` | `rag/app/indexing.py` `Indexer.sync` |
| 40 | [Lỗi worker và cơ chế retry](indexing.md#40-lỗi-worker-và-cơ-chế-retry) | lỗi handler, crash | `rag/worker.py` `handle` |
| 41 | [Re-index toàn bộ tài liệu](indexing.md#41-re-index-toàn-bộ-tài-liệu) | `make rag-reindex` | `rag/src/rag/reindex.py` |
| 42 | [Tạo, liệt kê và xóa hội thoại](chat.md#42-tạo-liệt-kê-và-xóa-hội-thoại) | `POST`, `GET`, `DELETE .../conversations` | `chat/app/service.go` |
| 43 | [Mở một hội thoại](chat.md#43-mở-một-hội-thoại) | `GET .../conversations/{id}` | `GetConversation` |
| 44 | [Đặt câu hỏi](chat.md#44-đặt-câu-hỏi) | `POST .../conversations/{id}/messages` | `Ask` |
| 45 | [Retrieval và kiểm tra quyền truy cập](chat.md#45-retrieval-và-kiểm-tra-quyền-truy-cập) | bên trong flow 44 | `rag/app/answering.py` `Answerer.retrieve` |
| 46 | [Các câu trả lời trước đó sau khi mất quyền truy cập](chat.md#46-các-câu-trả-lời-trước-đó-sau-khi-mất-quyền-truy-cập) | unshare, đổi role | `chat/domain` `HideUnreadable` |
| 47 | [Đánh giá Q&A](chat.md#47-đánh-giá-qa) | `make rag-eval` | `rag/eval/run.py` |
| 48 | [Gọi model self-hosted](inference.md#48-gọi-model-self-hosted) | alias `chat-selfhosted` / `embed-selfhosted` | `gateway/catalog.json`, `inference/compose.gpu.yaml` |
| 49 | [Chuyển RAG service sang dùng các model self-hosted](inference.md#49-chuyển-rag-service-sang-dùng-các-model-self-hosted) | người vận hành thay đổi cấu hình | `make rag-reindex`, `make rag-eval` |
| 50 | [Benchmark một model server](inference.md#50-benchmark-một-model-server) | `make inference-bench` | `inference/benchmark/__main__.py` |
| 51 | [Tạo, liệt kê và thu hồi MCP token](mcp.md#51-tạo-liệt-kê-và-thu-hồi-mcp-token) | `POST`, `GET`, `DELETE .../mcp-tokens` | `mcpaccess/app/service.go` `CreateToken` |
| 52 | [MCP client kết nối](mcp.md#52-mcp-client-kết-nối) | mọi request tới `/mcp` | `mcp/internal/tools/tools.go` `Verifier`, `Authenticate` |
| 53 | [search_documents](mcp.md#53-search_documents) | MCP `tools/call` | `tools.go` `search`, `mcpaccess` `Search`, `rag/app/library.py` |
| 54 | [get_document](mcp.md#54-get_document) | MCP `tools/call` | `tools.go` `getDocument`, `mcpaccess` `ReadDocument` |
| 55 | [Kết thúc quyền truy cập](mcp.md#55-kết-thúc-quyền-truy-cập) | thu hồi token, tắt policy, xóa thành viên, hạ quyền, unshare | `mcpaccess` `Authenticate` |
| 56 | [Khởi tạo một task](agent.md#56-khởi-tạo-một-task) | `POST .../agent/tasks` | `agent/app/service.go` `StartTask` |
| 57 | [Một run thực thi](agent.md#57-một-run-thực-thi) | background run trong agent service | `agent/src/agent/app/graph.py` |
| 58 | [Phê duyệt, chỉnh sửa hoặc từ chối hành động được đề xuất](agent.md#58-phê-duyệt-chỉnh-sửa-hoặc-từ-chối-hành-động-được-đề-xuất) | `POST .../agent/tasks/{task}/decision` | `Decide`, bước graph `approval` |
| 59 | [Thực thi hành động đã được phê duyệt](agent.md#59-thực-thi-hành-động-đã-được-phê-duyệt) | MCP tool `save_draft` | `ExecuteApprovedDraft`, `SaveText` |
| 60 | [Tiếp tục sau crash hoặc sự cố gián đoạn](agent.md#60-tiếp-tục-sau-crash-hoặc-sự-cố-gián-đoạn) | `POST .../agent/tasks/{task}/resume` | `ResumeTask`, `Runs.resume` |
| 61 | [Hủy một task](agent.md#61-hủy-một-task) | `POST .../agent/tasks/{task}/cancel` | `CancelTask` |
| 62 | [Đánh giá agent](agent.md#62-đánh-giá-agent) | `make agent-eval` | `agent/eval/run.py` |
| 63 | [Rate limit truyền tới caller](chat.md#63-rate-limit-truyền-tới-caller) | gateway trả 429 khi chat, gọi MCP tool hoặc chạy agent | `RateLimitedError`, `ragclient.RetryDelay`, `RATE_LIMIT_RETRY` |
| 64 | [Một câu hỏi dưới dạng một trace duy nhất](operations.md#64-một-câu-hỏi-dưới-dạng-một-trace-duy-nhất) | mọi request được trace | `internal/platform/telemetry`, `rag/src/rag/infra/telemetry.py` |
| 65 | [Scrape metrics và alerts](operations.md#65-scrape-metrics-và-alerts) | Prometheus, mỗi 10 giây | `observability/prometheus.yaml`, `alerts.yaml` |
| 66 | [Kiểm tra an toàn câu hỏi và câu trả lời](operations.md#66-kiểm-tra-an-toàn-câu-hỏi-và-câu-trả-lời) | mọi câu hỏi, mọi mục tiêu của agent | `rag/app/answering.py` `_check_question`, `_support` |
| 67 | [Gắn cờ chỉ thị tiêm nhiễm khi index](operations.md#67-gắn-cờ-chỉ-thị-tiêm-nhiễm-khi-index) | mọi chunk được index | `rag/domain/injection.py`, `Indexer._chunks` |
| 68 | [Che giấu PII trước khi gửi sang external provider](operations.md#68-che-giấu-pii-trước-khi-gửi-sang-external-provider) | lời gọi chat hoặc embedding qua external route | `gateway/internal/llm/domain/redact.go` |
| 69 | [Embedding cache](operations.md#69-embedding-cache) | mọi lời gọi embedding | `gateway/internal/llm/app/service.go` `Embed` |
| 70 | [Answer cache](operations.md#70-answer-cache) | câu hỏi đầu tiên trong một hội thoại | `rag/app/answering.py` `answer`, `domain/answer.py` `answer_cache_key` |
| 71 | [Ngân sách hàng tháng](operations.md#71-ngân-sách-hàng-tháng) | mọi lời gọi chat hoặc embedding | `gateway/internal/llm/app/service.go` `allowedRoutes` |
| 72 | [Audit trail](operations.md#72-audit-trail) | thay đổi cần ghi nhận audit; `GET .../audit-events` | `api/internal/auditlog`, `api/internal/audit` |
| 73 | [Diễn tập backup và restore](operations.md#73-diễn-tập-backup-và-restore) | `make backup`, `make restore-drill` | `scripts/backup.sh`, `scripts/restore-drill.sh` |
| 74 | [Dọn dẹp checkpoint của agent](operations.md#74-dọn-dẹp-checkpoint-của-agent) | `make agent-cleanup` | `agent/src/agent/cleanup.py` |
| 75 | [Đưa dead jobs vào lại hàng đợi](operations.md#75-đưa-dead-jobs-vào-lại-hàng-đợi) | `make dead-jobs` | `scripts/deadjobs` |
| 76 | [HTTPS qua Caddy](platform.md#76-https-qua-caddy) | mọi request tới `https://localhost:8443` hoặc `:9443` | `https/Caddyfile`, `internal/platform/httpserver/proxy.go` |

## Các thành phần (Components)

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
    GW["LLM Gateway (Go)<br/>API chuẩn OpenAI"]
    PG[("Postgres<br/>users, workspaces, documents,<br/>outbox, AI settings, LLM usage,<br/>search index state, conversations,<br/>MCP tokens")]
    Redis[("Redis<br/>token revocation list,<br/>gateway rate limits,<br/>ingestion stream")]
    Qdrant[("Qdrant<br/>chunk vectors")]
    S3[("Object storage<br/>RustFS / Amazon S3")]
    Local["Local models<br/>Ollama (laptop),<br/>vLLM (GPU riêng)"]
    External["External providers<br/>NVIDIA NIM, Anthropic"]

    Browser -->|"JSON over HTTPS + cookies"| HTTP
    MCPClient -->|"MCP + token của thành viên"| MCP
    MCP -->|"/v1/mcp/*, cùng token"| HTTP
    Browser -->|"presigned PUT / GET"| S3
    HTTP --> PG
    HTTP --> Redis
    HTTP -->|"HEAD, presign"| S3
    HTTP -->|"gRPC"| RAG
    Worker --> PG
    Worker -->|"đọc, xóa"| S3
    Worker -->|"XADD rag:ingest"| Redis
    Redis -->|"XREADGROUP"| Ingest
    Ingest -->|"đọc document, ghi index state"| PG
    Ingest -->|"đọc file"| S3
    Ingest -->|"embed passages"| GW
    Ingest -->|"upsert, delete"| Qdrant
    RAG -->|"embed câu hỏi, stream câu trả lời"| GW
    RAG -->|"search"| Qdrant
    RAG -->|"kiểm tra lại quyền"| PG
    GW -->|"AI settings, usage"| PG
    GW -->|"rate limit"| Redis
    GW --> Local
    GW -->|"chỉ khi workspace cho phép"| External
```

## Khi thêm mới hoặc thay đổi một flow

- Đặt flow vào đúng file theo mảng chức năng với số thứ tự tiếp theo chưa dùng (không bao giờ tái sử dụng hoặc đánh số lại flow cũ).
- Dùng heading `### N. Tên flow`, tiếp theo là 1–2 câu nêu rõ vị trí code (`path` và tên hàm), rồi đến biểu đồ. Dùng `autonumber`, đặt alias ngắn cho các participant, và dùng `alt` cho mọi nhánh lỗi mà handler trả về.
- Thêm một dòng vào bảng tổng hợp ở trên, và cập nhật [docs/vi/database.md](../database.md) nếu flow thêm mới hoặc thay đổi dữ liệu lưu trữ.
