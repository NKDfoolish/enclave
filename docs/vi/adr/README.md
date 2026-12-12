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

Khi tạo ADR mới: sao chép cấu trúc của ADR mới nhất, lấy số thứ tự tiếp theo và thêm một dòng vào bảng này.
