# ADR 0001: Cấu trúc code Go — bounded context ở ngoài, các tầng ở trong

- Trạng thái: accepted
- Ngày: 2026-10-11

## Bối cảnh

Core API sẽ đảm nhận nhiều mảng nghiệp vụ (identity, workspaces, documents) mà các quy tắc của chúng phải được dùng chung giữa web API (Phần 1–2) và MCP server (Phần 6). Dự án đồng thời cũng là một bài thực hành về Domain-Driven Design và Clean Architecture, sử dụng thư viện chuẩn của Go cho HTTP.

Hai cách tổ chức đã được cân nhắc:

1. Đặt các tầng (layer) ở cấp ngoài cùng: `internal/{handlers,services,repositories}`.
2. Đặt các bounded context ở cấp ngoài cùng, các tầng nằm bên trong từng context.

## Quyết định

Chọn phương án 2.

```text
api/                      Core API service
├── cmd/api/              composition root
└── internal/
    ├── <context>/        ví dụ: identity, workspace, document
    │   ├── domain/       entities, value objects, business rules, domain errors
    │   ├── app/          use cases + interface Repository mà chúng sử dụng
    │   ├── infra/        Postgres v.v.; implement Repository của app
    │   │   ├── queries.sql   SQL của context đó (ADR 0006)
    │   │   └── db/           code Go được sqlc sinh ra từ queries.sql
    │   └── transport/    HTTP handlers; đọc request -> gọi app -> ghi response
    └── config/ authn/ diagnostics/ ragclient/    hạ tầng phụ trợ chỉ Core API sử dụng
gateway/                  LLM Gateway service (Phần 3), cùng cấu trúc: cmd/gateway, internal/llm/...
internal/platform/        hạ tầng dùng chung giữa các service, không chứa business rules:
                          httpserver, postgres, redis, env, testenv, objectstore, outbox, ...
migrations/               một lịch sử schema duy nhất cho database dùng chung
```

Quy tắc phụ thuộc: `transport -> app -> domain <- infra`. Interface `Repository` được khai báo trong `app`, ngay cạnh đoạn code sử dụng nó (theo thông lệ của Go), còn `infra` implement interface đó một cách ngầm định; `app` không bao giờ import `infra`. `domain` không import bất cứ thứ gì từ các tầng khác.
Package `cmd/` của mỗi service là nơi duy nhất lắp ráp (wire) các implementation cụ thể lại với nhau.

HTTP sử dụng `net/http` kết hợp middleware tự viết (`internal/platform/httpserver`) thay vì dùng framework.

Quy tắc `internal/` của Go quyết định phần nào được chia sẻ: code dưới `api/internal` chỉ có Core API import được, còn code dưới `internal/` ở thư mục gốc có thể được mọi service trong module import. Một package sẽ được chuyển ra thư mục gốc khi có service thứ hai cần dùng đến nó (Phần 3 đã chuyển `httpserver`, `postgres`, `redis` và `testenv` ra đó cùng với các package dùng chung bên cạnh, đồng thời bổ sung `env`).

## Hệ quả

- Code của một context nằm gọn trong một thư mục; các context giao tiếp với nhau qua `app` API chứ không chọc thẳng vào bảng dữ liệu hay thành phần nội bộ của nhau. Ví dụ: `document/app` khai báo một interface `Memberships` chỉ có một method mà `workspace/app.Service.MemberRole` đáp ứng được, đồng thời dùng `workspace/domain.Role` làm từ vựng chung cho các vai trò (role).
- `infra` có thể import các kiểu dữ liệu từ `app` của chính context đó (ví dụ một struct truy vấn dùng trong interface `Repository`); tuy nhiên `app` vẫn không bao giờ import `infra`.
- Quy tắc phân quyền nằm ở `domain`/`app`, nhờ vậy web API và MCP server thực thi cùng một bộ quy tắc.
- Logic nghiệp vụ ở tầng `domain` có thể viết unit test mà không cần database hay HTTP server.
- Go cấm import vòng (import cycle), giúp quy tắc phụ thuộc luôn được đảm bảo chặt chẽ.
- Các context nhỏ có thể gộp nhiều tầng vào ít file hơn; không tạo trước các thư mục rỗng khi chưa cần dùng.
- Chưa áp dụng ở hiện tại: domain events, CQRS, event sourcing. Chỉ xem xét lại khi có bài toán cụ thể đòi hỏi.
