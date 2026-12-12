# ADR 0008: MCP server với personal workspace token

- Trạng thái: accepted
- Ngày: 2026-12-05

## Bối cảnh

Phần 6 cho phép các MCP client (Claude Desktop, Claude Code, IDE và agent ở Phần 7) tìm kiếm và đọc tài liệu của một workspace thông qua [Model Context Protocol](https://modelcontextprotocol.io). Các yêu cầu từ kế hoạch:

- hai tool là `search_documents` và `get_document`, được xây dựng bằng Go SDK chính thức;
- mọi bên gọi đều được xác thực, và danh tính đã xác minh của họ được truyền tới các tool;
- áp dụng đúng quyền truy cập workspace và tài liệu như trên ứng dụng web; tài khoản `client` không bao giờ chạm được tới tài liệu `internal`, kể cả khi gọi trực tiếp một tool với document ID đã biết sẵn;
- xử lý đầy đủ trường hợp bị thu hồi quyền truy cập và lỗi phát sinh từ tool;
- chỉ cho phép các external MCP client hoạt động khi chính sách chia sẻ dữ liệu của workspace cho phép.

Một MCP client khác với web UI ở một điểm rất quan trọng: nó gửi những gì nó đọc được tới *model riêng của nó* (Claude Desktop gửi kết quả tool cho Anthropic), nằm ngoài LLM Gateway và chính sách provider theo workspace (ADR 0004). Do đó, cho phép MCP client kết nối là một quyết định về chia sẻ dữ liệu.

Các luồng liên quan: [mcp](../flows/mcp.md) (51–55). Khái niệm: [Part 6 learnings](../../learnings/part-6-mcp.md). Cách chạy và kết nối client: [mcp/README.md](../../../mcp/README.md).

## Quyết định

### 1. Một MCP service tách biệt và không nắm giữ quyền hạn

`mcp/` là một Go service nhỏ (`mcp/cmd/mcp`, `mcp/internal/tools`, `mcp/internal/coreapi`). Nó không có database, không có Redis và không có service credential. Mỗi lần gọi tool đều chuyển tiếp chính token của client tới các endpoint mới của Core API (`/v1/mcp/session`, `/v1/mcp/search`, `/v1/mcp/documents/{id}`), và bounded context mới `mcpaccess` trong Core API là nơi quyết định mọi thứ.

| Phương án | Lý do không chọn |
|---|---|
| **Đặt MCP endpoint ngay trong Core API** | Giảm được một hop. Nhưng MCP SDK, các session và tầng transport của nó sẽ nằm chung trong process đang giữ database credential và khoá ký JWT; đồng thời một MCP edge có thể phơi ra internet sẽ dùng chung hạ tầng triển khai với web API. Tách thành một process riêng cho phép scale, expose và khởi động lại độc lập, và nếu có lỗi trong nó thì cũng không thể đọc vượt quá quyền của token. |
| **MCP server dùng service token, tự khai báo danh tính người dùng** ("on behalf of") | MCP server sẽ nắm giữ một credential có thể hành động thay mặt cho *bất kỳ* thành viên nào. Một lỗi lập trình hoặc tham số bị prompt injection khi đó có thể đọc tài liệu của thành viên khác hoặc workspace khác (lỗi confused deputy). Chuyển tiếp chính token của thành viên làm cho rủi ro này bất khả thi ngay từ thiết kế. |
| **Python MCP server (FastMCP) đặt cạnh RAG service** | Kế hoạch yêu cầu dùng Go; Core API — nơi quản lý quyền truy cập — được viết bằng Go; và Go SDK chính thức hiện đã ổn định. |

Các quy tắc phân quyền không bị sao chép lại: `mcpaccess` gọi thẳng vào cùng phần code của ứng dụng web. Tìm kiếm dùng `documentdomain.SearchableVisibilities(role)` (giống như chat); đọc tài liệu đi qua `document.Service.GetDocument` và `IsDownloadable` (giống như tải file trên web). Sau đó RAG service lại kiểm tra thêm một lần nữa về workspace, visibility và trạng thái trên Postgres (như khi trả lời câu hỏi, ADR 0005), nên một lỗi đơn lẻ ở một service không đủ để làm rò rỉ tài liệu.

### 2. Xác thực: personal token gắn với một thành viên trong một workspace

Thành viên tạo token trên web UI (`POST /v1/workspaces/{ws}/mcp-tokens`) rồi dán vào cấu hình của client dưới dạng `Authorization: Bearer enc_mcp_...`.

- **Gắn chặt với một thành viên trong một workspace.** Dòng token lưu `workspace_id` và `user_id` nhưng không lưu role: role *hiện tại* của thành viên được tra cứu ở mỗi lời gọi, nhờ đó việc hạ quyền (demotion) có hiệu lực ngay ở lần gọi kế tiếp và việc bị xoá khỏi workspace khiến token mất hiệu lực ngay (401).
- **Lưu dưới dạng SHA-256 hash**, chỉ hiển thị một lần duy nhất (giống link mời tham gia, ADR 0003). 128 bit ngẫu nhiên khiến việc dùng thuật toán hash chậm là không cần thiết. Tiền tố `enc_mcp_` giúp các công cụ quét bí mật (secret scanner) và con người nhận diện token bị rò rỉ, đồng thời giúp server từ chối các bearer token loại khác mà không cần truy vấn database.
- **Thời hạn ngắn và giới hạn số lượng**: 1–90 ngày (mặc định 30 ngày), tối đa 5 token đang hoạt động cho mỗi thành viên trên mỗi workspace.
- **Chỉ chủ sở hữu tự quản lý token của mình.** Thành viên chỉ được xem và thu hồi token của chính họ; admin kiểm soát quyền truy cập thông qua chính sách workspace và tư cách thành viên.

| Phương án | Lý do không chọn (cho phần này) |
|---|---|
| **Ủy quyền OAuth 2.1 (phương thức chuẩn của đặc tả MCP cho remote server)** | Là lời giải dài hạn đúng đắn: client tự khám phá authorization server qua protected resource metadata (RFC 9728), tự đăng ký, và người dùng đăng nhập kèm chấp thuận trên trình duyệt (PKCE); không cần dán secret vào đâu cả. Tuy nhiên nó đòi hỏi một authorization server (Core API sẽ phải gánh thêm authorize/token endpoint, client registration, màn hình consent). Token gắn với một workspace và một thành viên đi theo cùng mô hình nhưng có bước cấp phát đơn giản hơn; phần xác minh và các tool sẽ không phải thay đổi. Sẽ làm ở bước sau. |
| **Dùng lại web session (JWT cookie)** | Chỉ sống 15 phút, gia hạn qua cookie mà chỉ trình duyệt nắm giữ, và cấp quyền trên mọi workspace cùng mọi hành động của người dùng, thay vì chỉ đọc một workspace. |
| **Một token mỗi người dùng cho tất cả workspace** | Một token bị lộ sẽ làm phơi bày mọi workspace; kiểm tra chính sách sẽ phải thêm tham số workspace vào mọi tool. Một workspace cho mỗi token tuân thủ nguyên tắc quyền tối thiểu (least privilege) và khiến mỗi lời gọi tool trở nên rõ ràng, không nhập nhằng. |

### 3. Chính sách workspace: `mcp_clients_allowed`, mặc định tắt

Một cột mới trên `workspace_ai_settings`, được admin chỉnh sửa ngay cạnh danh sách external provider. Khi tắt, không ai có thể tạo token mới và mọi token hiện có đều bị từ chối ở lần gọi tiếp theo (403 từ Core API, 401 `invalid_token` từ MCP server để client dừng lại). Cờ này được kiểm tra ở mỗi request, không cache.

Đây là một công tắc đơn thay vì danh sách các ứng dụng client được phép: server không thể xác minh thực sự ứng dụng nào đang gửi token (bất kỳ chương trình nào cũng có thể gửi bất kỳ header nào), nên danh sách theo từng client sẽ chỉ tạo cảm giác kiểm soát giả tạo mà không thực sự có tác dụng.

### 4. Tools: hai read-only tool trên các RAG RPC mới

- `search_documents {query, limit≤20}`: RPC mới `RagService.Search`: thực hiện embed, tìm kiếm trên Qdrant theo các mức visibility được truyền vào, lọc ngưỡng độ liên quan (relevance threshold) và kiểm tra lại trên Postgres — chính là nửa retrieval của `Answer` (nay tách thành class `Retriever` dùng chung), **không gọi chat model**: client đã có model riêng của nó.
- `get_document {document_id, max_chars≤200000}`: RPC mới `RagService.DocumentText`: parse lại file đang lưu thành từng section (theo trang hoặc heading). Văn bản không được lưu riêng một bản nữa; parse theo yêu cầu đã đủ nhanh ở kích thước này và tránh phải đồng bộ bản sao thứ hai.

Cả hai đều được gắn annotation `readOnlyHint`, `idempotentHint` và `openWorldHint: false`. Không có write tool: giữ quyền tối thiểu cho một client hành động dựa trên output của model. Các lỗi ở mức tool (không tìm thấy, dữ liệu đầu vào sai, service gặp sự cố) được trả về dưới dạng kết quả tool có `isError` để model đọc được và tự thích ứng; lỗi giao thức (protocol error) chỉ dành riêng cho sự cố ở tầng giao thức.

### 5. Transport: streamable HTTP, stateless

Server giao tiếp bằng MCP streamable HTTP transport tại `/mcp`, được bọc bởi `auth.RequireBearerToken` của SDK với bộ xác minh gọi tới `GET /v1/mcp/session`. Server chạy hoàn toàn **stateless**: không lưu MCP session nào giữa các HTTP request, nên bất kỳ replica nào cũng xử lý được mọi request và không cache bất cứ thông tin gì về bên gọi; mỗi request đều phải chứng minh lại token của mình.

| Phương án | Lý do không chọn |
|---|---|
| **stdio** (client khởi chạy server như một subprocess) | Chỉ dành cho local server; mỗi người dùng phải tự chạy binary kèm token trong biến môi trường, và server không thể dùng chung hay triển khai tập trung. Có thể làm thêm một lớp wrapper tiện ích về sau. |
| **HTTP + SSE** (transport bản 2024) | Đã bị đặc tả MCP loại bỏ (deprecated) để chuyển sang streamable HTTP. |
| **Stateful sessions** | Chỉ cần cho các request từ server gửi về client (sampling, elicitation) và resumable stream — những thứ mà hai tool này không dùng; nó sẽ trói chặt một client vào một replica duy nhất. |

## Hệ quả

- Mỗi lời gọi tool khiến MCP server tốn hai lời gọi tới Core API (một lần xác minh, sau đó là endpoint của tool; mỗi lần đều xác thực lại token qua tra cứu hash, tra cứu tư cách thành viên và kiểm tra chính sách), và Core API tốn một lời gọi gRPC tới RAG service. Thời gian chỉ tính bằng mili-giây so với bước embedding và tìm kiếm; đây là đánh đổi được chấp nhận để kiểm tra lại quyền truy cập ở mọi lời gọi.
- Token đi từ MCP server sang Core API. Cả hai đều thuộc Enclave và token do Enclave cấp cho chính Enclave, nên đây không phải là anti-pattern "token passthrough" mà hướng dẫn bảo mật MCP cảnh báo (chuyển tiếp token tới một API *bên thứ ba* mà token không được cấp cho nó). Nếu về sau MCP server có gọi API của một tổ chức khác, nó bắt buộc phải xin token riêng cho API đó (OAuth token exchange, RFC 8693), tuyệt đối không chuyển tiếp token này.
- Việc MCP client làm gì với văn bản sau khi đọc xong nằm ngoài tầm kiểm soát của Enclave. Công tắc của admin, thời hạn ngắn của token và các tool chỉ đọc giúp giới hạn những gì có thể rời khỏi hệ thống. MCP server log lại mọi lời gọi tool (tên tool, request ID, thời lượng, kết quả) và Core API log lại request tương ứng dưới cùng request ID đó; cả hai đều không ghi log câu truy vấn hay nội dung tài liệu.
- Người dùng `client` nhìn thấy đúng các tài liệu giống như trên web UI. Prompt injection ẩn trong một tài liệu được chia sẻ có thể lái hướng model của client, nhưng không thể mở rộng quyền truy cập: mọi lời gọi đều được kiểm tra theo đúng quyền hiện tại của thành viên đó.
