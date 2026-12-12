# ADR 0010: Rate limit đi tới bên gọi dưới dạng 429 kèm thời gian chờ, xuyên suốt mọi hop

- Trạng thái: accepted
- Ngày: 2026-12-05

## Bối cảnh

LLM Gateway giới hạn tần suất gọi model theo từng workspace (token bucket trong Redis, mặc định 60 request mỗi phút với burst tối đa 20) và trả về `429 rate_limited` kèm header `Retry-After` (luồng 36). Tuy nhiên, mọi thành phần đứng sau gateway đều không giữ lại thông tin này:

- RAG service biến mọi lỗi có thể retry từ gateway thành mã gRPC `UNAVAILABLE`;
- Core API biến `UNAVAILABLE` thành `503 answer_unavailable` ("answering is unavailable right now") cho chat, và `502 tool_unavailable` cho các MCP tool;
- agent đọc thấy "unavailable" và dừng lượt chạy ở trạng thái `interrupted`, bắt buộc phải bấm resume thủ công.

Một thành viên đặt câu hỏi liên tiếp sẽ thấy thông báo sập hệ thống chung chung, thay vì biết mình chỉ cần "chờ vài giây". Lần chạy end-to-end toàn bộ hệ thống đã phơi bày vấn đề này: bộ đánh giá Q&A gửi câu hỏi nối tiếp nhau, và 24 trên 42 câu hỏi bị lỗi theo cách này. Tự động retry một cách mù quáng cũng sai: phía client không thể phân biệt giữa một sự cố sập dịch vụ thực sự (chờ chưa chắc giải quyết được) với một giới hạn rate limit sẽ tự hết sau một số giây xác định.

## Quyết định

Rate limit là một loại lỗi riêng biệt ở mọi hop, và mang theo đúng khoảng thời gian chờ mà gateway yêu cầu.

| Hop | Biểu diễn rate limit | Cách truyền thời gian chờ |
|---|---|---|
| Gateway → RAG (HTTP) | `429 rate_limited` | header `Retry-After` (tính bằng giây), giữ nguyên |
| RAG (Python) | `RateLimitedError(GatewayError)`, vẫn mang cờ `retryable` cho ingestion worker | `retry_after_s` |
| RAG → Core API (gRPC) | status `RESOURCE_EXHAUSTED` | chi tiết `google.rpc.RetryInfo` (`retry_delay`) trong status theo mô hình gRPC rich error; Python tạo bằng `grpcio-status`, Go đọc bằng `errdetails` (`ragclient.RetryDelay`) |
| Core API, chat và MCP access | `domain.RateLimitedError{RetryAfter}` trong mỗi context | — |
| Core API → trình duyệt hoặc MCP server (HTTP) | `429 rate_limited`, kèm thông báo nêu rõ số giây cần chờ | header `Retry-After`; trong stream đã bắt đầu gửi, phát `event: error` kèm `retry_after_s` |
| MCP server → client của nó | một tool error chứa thông báo đó (các thông báo 4xx được chuyển nguyên vẹn) | nằm ngay trong nội dung văn bản |
| Agent | `RateLimitedError(TransientError)` từ gateway (429) hoặc từ một MCP tool error có chứa cụm từ "rate limit" | LangGraph `RetryPolicy` áp dụng trên mọi bước: tối đa thêm 3 lần thử sau khoảng 2, 4 và 8 giây; nếu vẫn bị giới hạn, lượt chạy chuyển sang `interrupted` và có thể resume như trước |

Web UI hiển thị thông báo đó ngay tại vị trí câu trả lời và đặt lại câu hỏi vào ô nhập liệu. Bộ đánh giá Q&A khi gặp `rate_limited` (hoặc `answer_unavailable`, mã vẫn dùng cho các sự cố sập dịch vụ thực sự) sẽ tạm dừng rồi hỏi lại, chọn khoảng chờ lớn hơn giữa `Retry-After` và backoff của chính nó, đồng thời báo cáo có bao nhiêu câu hỏi phải hỏi lại.

Các phương án đã cân nhắc:

- **Dùng trailing metadata (`retry-after: 3`) thay cho `RetryInfo`.** Không cần thêm thư viện Python mới, nhưng đây là quy ước nội bộ tự đặt; `RetryInfo` là chi tiết chuẩn mà mọi ngôn ngữ gRPC đều hiểu, đồng thời giữ thời gian chờ ở dạng có kiểu rõ ràng (`Duration`).
- **Retry ngay bên trong RAG service hoặc Core API.** Che giấu mất việc chạm rate limit, giữ request mở hàng giây và nhân thêm tải đúng lúc workspace đang vượt hạn mức. Phía bên gọi nên là nơi quyết định có chờ hay không; chỉ riêng agent chạy ở chế độ nền mới tự động chờ và thử lại.
- **Tăng giới hạn mặc định lên cao.** Chỉ che giấu vấn đề cho một lần chạy evaluation chứ không giải quyết cho một workspace bận rộn; giới hạn vẫn giữ nguyên là cấu hình của gateway (`GATEWAY_RATE_LIMIT_*`).

## Hệ quả

- Thành viên và các MCP client nhận được thông báo "thử lại sau N giây" thay vì báo sập hệ thống, và tình huống chạm rate limit không còn bị tính là lỗi hệ thống trong log của API.
- Agent tự vượt qua được các đợt chạm giới hạn ngắn; một lượt chạy chỉ bị `interrupted` khi giới hạn kéo dài hơn khoảng 15 giây.
- RAG service phụ thuộc thêm `grpcio-status` (và `googleapis-common-protos`); Go module dùng trực tiếp `genproto/googleapis/rpc/errdetails`.
- Agent nhận diện rate limit trong MCP tool error qua cụm từ `"rate limit"`, bởi giao thức MCP trả lỗi của tool dưới dạng văn bản thuần. Thông điệp từ Core API do đó trở thành một contract và được kiểm chứng bởi bộ test của `mcpaccess`.
- Các luồng liên quan: [63](../flows/chat.md#63-rate-limit-truyền-tới-caller); các kịch bản lỗi trong [architecture.md](../architecture.md#8-các-kịch-bản-lỗi-failure-modes).
