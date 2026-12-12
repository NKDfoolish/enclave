# Các bản ghi quyết định kiến trúc (Architecture Decision Records)

Mỗi quyết định quan trọng được ghi trong một file riêng: bối cảnh, quyết định, các phương án bị loại bỏ và hệ quả ([theo định dạng của Michael Nygard](https://cognitect.com/blog/2011/11/15/documenting-architecture-decisions)).
Một quyết định đã ghi sẽ không bao giờ bị sửa xoá mất: khi thay đổi, ta tạo một ADR mới để thay thế (supersede) và giữ lại cả hai.

| ADR | Quyết định | Trạng thái | Ngày |
|---|---|---|---|
| [0001](0001-go-code-structure.md) | Cấu trúc Go: các service theo bounded context, các tầng `transport → app → domain ← infra`, dùng chung `internal/platform` | accepted | 2026-10-11 |
| [0002](0002-jwt-authentication.md) | Ed25519 JWT access token, rotating refresh token, Redis revocation list theo login family | accepted | 2026-11-07 |
| [0003](0003-document-storage.md) | Lưu file trong object storage qua presigned URL; tác vụ nền qua transactional outbox | accepted | 2026-11-08 |
| [0004](0004-llm-gateway.md) | Tách riêng LLM Gateway: định dạng OpenAI, alias và route, chính sách provider theo workspace, chỉ fallback trước khi có output | accepted | 2026-11-22 |
| [0005](0005-rag-and-qa.md) | RAG bằng Python: reconciling ingestion worker trên Redis Stream, tách Qdrant theo model, kiểm tra lại trên Postgres khi retrieval | accepted | 2026-11-25 |
| [0006](0006-sqlc-for-data-access.md) | Viết SQL thủ công kết hợp sqlc để sinh Go code có kiểu tĩnh thay vì dùng ORM | accepted | 2026-11-29 |
| [0007](0007-self-hosted-inference.md) | Self-hosted chat và embedding model bằng vLLM trên GPU thuê ngoài, đứng sau gateway dưới dạng các alias chỉ có một route | accepted | 2026-12-05 |
| [0008](0008-mcp-server.md) | MCP server là một Go service tách biệt không nắm giữ quyền truy cập; personal token theo từng thành viên và workspace; admin phải chủ động bật (opt-in); hai read-only tool | accepted | 2026-12-05 |
| [0009](0009-agent.md) | Agent có bước duyệt (approval-gated): LangGraph bằng Python quản lý run và checkpoint, Core API quản lý task và approval gắn với hash của inputs; MCP dùng task-scoped token; ghi idempotent | accepted | 2026-12-05 |
| [0010](0010-rate-limit-errors.md) | Rate limit truyền xuyên suốt mọi hop về tới bên gọi dưới dạng 429 kèm thời gian chờ: gRPC `RESOURCE_EXHAUSTED` kèm `RetryInfo`, `Retry-After` qua HTTP; agent tự động retry từng bước | accepted | 2026-12-05 |
| [0011](0011-observability.md) | Trace bằng OpenTelemetry (OTLP → collector → Jaeger), metric bằng Prometheus trên port riêng cho từng process, bộ alert rule, Grafana được provision từ file | accepted | 2026-12-06 |
| [0012](0012-guardrails.md) | Guardrails: Granite Guardian (chạy local, qua gateway, đọc bằng logprobs) kiểm tra câu hỏi, câu trả lời và mục tiêu của agent; danh sách pattern gắn cờ chỉ thị chèn lậu (injected instructions) trong tài liệu; gateway ẩn danh (redact) PII trước khi gửi ra external provider | accepted | 2026-12-06 |
| [0013](0013-exact-match-caches.md) | Exact-match cache trong Redis, phân tách theo workspace và theo cơ chế fail open: cache embedding theo input ở gateway, cache câu trả lời cho câu hỏi đầu tiên ở RAG service sau bước retrieval và kiểm tra lại quyền truy cập | accepted | 2026-12-06 |
| [0014](0014-workspace-budgets.md) | Ngân sách AI hàng tháng cho mỗi workspace: khi vượt mức, gateway chỉ giữ lại các free route hoặc từ chối với mã 402 `budget_exceeded`; giới hạn mềm (soft cap) tính tổng từ `llm_usage` | accepted | 2026-12-06 |
| [0015](0015-audit-trail.md) | Bảng `audit_events` dạng append-only thuộc sở hữu của `audit` context; các context khác đưa job `audit.record` vào outbox trong cùng transaction với mỗi thay đổi; admin xem lại bằng keyset pagination | accepted | 2026-12-07 |
| [0016](0016-login-throttling.md) | Đếm số lần đăng nhập thất bại trong Redis theo `(account, client)` — 5 lần mỗi 15 phút — và theo `client` — 50 lần mỗi 15 phút; vượt ngưỡng trả về `429 too_many_attempts` kèm `Retry-After`, trước khi kiểm tra mật khẩu | accepted | 2026-12-07 |
| [0017](0017-hybrid-search.md) | Hybrid search: lưu thêm một BM25 sparse vector cho mỗi chunk bên cạnh embedding, gộp bằng RRF trong Qdrant; đã đo đạc một reranker (Granite Guardian relevance) nhưng không áp dụng | accepted | 2026-12-07 |
| [0018](0018-local-https.md) | Local HTTPS thông qua Caddy (`local_certs`) cho UI và object storage; `API_TRUSTED_PROXIES` liệt kê các proxy duy nhất mà header `X-Forwarded-For` được tin cậy | accepted | 2026-12-07 |

Khi tạo ADR mới: sao chép cấu trúc của ADR mới nhất, lấy số thứ tự tiếp theo và thêm một dòng vào bảng này.
