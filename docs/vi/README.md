# Tài liệu Enclave

> **Ngôn ngữ:** Tiếng Việt | [English](../README.md)

Nơi tìm mọi thông tin bạn cần. Tài liệu được tổ chức theo nhu cầu của người đọc
([Diátaxis](https://diataxis.fr/): giải thích, tra cứu, hướng dẫn), kèm lộ trình đọc cho các nhóm
người đọc phổ biến nhất.

## Lộ trình đọc

**10 phút: nắm tổng quan hệ thống** (reviewer, người phỏng vấn)

1. [architecture.md](architecture.md) §1 Mục tiêu, §3 System context, §4 Containers.
2. [architecture.md](architecture.md) §5 Cách các container phối hợp với nhau.
3. Một flow end-to-end: [Đặt câu hỏi](flows/chat.md#44-đặt-câu-hỏi).

**1 giờ: sẵn sàng sửa code** (developer mới)

1. Toàn bộ [architecture.md](architecture.md), bao gồm các khái niệm xuyên suốt và các kịch bản lỗi.
2. [components.md](components.md): quy tắc layering và service bạn sẽ làm việc cùng.
3. [conventions.md](conventions.md): quy ước viết code trong dự án.
4. Các [flows](flows/README.md) và [ADRs](adr/README.md) của khu vực đó, cùng các bảng liên quan
   trong [database.md](database.md).
5. [README](../../README.md#getting-started): chạy toàn bộ hệ thống ở local.

## Bản đồ tài liệu

| Tài liệu | Loại | Trả lời câu hỏi |
|---|---|---|
| [architecture.md](architecture.md) | giải thích | Enclave là gì, dành cho ai, gồm những process và store nào, chúng tương tác ra sao, triển khai, bảo mật, consistency, failure modes, chất lượng đã đo đạc, rủi ro, bảng thuật ngữ |
| [components.md](components.md) | giải thích + tra cứu | Bên trong mỗi service có gì, layer nào phụ thuộc layer nào, domain model, các contract giữa các service |
| [flows/](flows/README.md) | tra cứu | Chính xác điều gì xảy ra, từng bước một, cho từng runtime flow (sequence diagram, được đánh số liên tục qua các file) |
| [database.md](database.md) | tra cứu | Mọi bảng và cột trong Postgres, Redis key, Qdrant payload field và storage object: ý nghĩa và service sở hữu |
| [adr/](adr/README.md) | giải thích | Vì sao mỗi quyết định quan trọng được đưa ra, và phương án nào đã bị loại bỏ |
| [conventions.md](conventions.md) | tra cứu | Quy ước đặt tên (động từ hay danh từ, interfaces), bố cục, doc comments, API, xử lý lỗi, test và commit; được kiểm tra bằng `make lint` |
| [inference/README.md](../../inference/README.md) | hướng dẫn | Chạy các model self-hosted: Ollama thay thế ở local, thuê GPU, vLLM, tunnel, benchmark |
| [mcp/README.md](../../mcp/README.md) | hướng dẫn | Chạy MCP server, tạo token, kết nối Claude Code, Claude Desktop hoặc MCP Inspector |
| [agent/README.md](../../agent/README.md) | hướng dẫn | Chạy agent service, ý nghĩa của từng trạng thái task, các đảm bảo (guarantees), evaluation |
| [README](../../README.md) | hướng dẫn + tra cứu | Yêu cầu cài đặt, chạy local, các target `make`, danh sách endpoint |
| [runbooks/](runbooks/README.md) | hướng dẫn | Cách xử lý khi có cảnh báo (dead jobs), cách backup, kiểm thử restore và khôi phục, cách dọn dẹp trạng thái chạy của agent |
| [learnings/](../learnings/) | nhật ký | Ghi chú theo từng phần: đã xây dựng gì, khái niệm, bug gặp phải, kết quả đo đạc, câu hỏi phỏng vấn |
| [learnings/ai/](../learnings/ai/README.md) | giải thích | Phân tích chuyên sâu từng kỹ thuật AI xung quanh các model (guardrails: safety classifiers, logprobs, prompt injection, groundedness, PII redaction): cách hoạt động, cách Enclave sử dụng, phương án thay thế, các bẫy thường gặp |
| [learnings/infrastructure/](../learnings/infrastructure/README.md) | giải thích | Phân tích chuyên sâu từng công cụ (Postgres, Redis, Qdrant, object storage, gRPC, Docker, sqlc và goose): cơ chế bên trong, cách Enclave sử dụng, các tính năng khác, phương án thay thế, câu lệnh, các bẫy thường gặp |
| [ENCLAVE_PLAN_EN.md](../../ENCLAVE_PLAN_EN.md) | kế hoạch | Lộ trình phát triển, từng phần một |

## Giữ tài liệu luôn chính xác

Tài liệu thay đổi trong cùng commit với phần code mà nó mô tả ([CLAUDE.md](../../CLAUDE.md)):

| Khi bạn thay đổi... | Hãy cập nhật |
|---|---|
| một runtime flow (route, job, bước xử lý hoặc nhánh lỗi mới) | file tương ứng trong [flows/](flows/README.md) và bảng mục lục |
| một migration, Redis key hoặc Qdrant payload | [database.md](database.md) |
| một container, dependency giữa các service, hoặc một quy tắc xuyên suốt | [architecture.md](architecture.md) |
| một package hoặc dependency giữa các context | [components.md](components.md) |
| một quyết định quan trọng | một [ADR](adr/README.md) mới |
