# ADR 0004: LLM Gateway

- Trạng thái: accepted
- Ngày: 2026-11-22

## Bối cảnh

Từ Phần 4 trở đi, RAG service và về sau là agent sẽ gọi các mô hình ngôn ngữ (language model) để tạo embedding và sinh câu trả lời. Nếu không có một đầu mối tập trung cho các lời gọi này:

- API key của các provider sẽ bị rải rác ở nhiều service;
- từng service sẽ phải tự xử lý định dạng, mã lỗi và giới hạn riêng của mỗi provider;
- không ai biết được chi phí sử dụng AI của từng workspace là bao nhiêu, hay ngăn một workspace dùng cạn tài nguyên của toàn hệ thống;
- câu hỏi và các đoạn trích tài liệu của một workspace có thể lọt ra một provider bên ngoài Enclave mà workspace admin chưa từng đồng ý.

Các luồng liên quan: [gateway](../flows/gateway.md) (28–36) và [AI settings](../flows/workspaces.md#18-xem-và-thay-đổi-cài-đặt-ai) (18). Các bảng dữ liệu: [llm_usage](../database.md#llm_usage), [workspace_ai_settings](../database.md#workspace_ai_settings).

## Quyết định

**Một Go service tách biệt với API theo định dạng OpenAI.** Gồm `POST /v1/chat/completions` (hỗ trợ stream qua Server-Sent Events hoặc trả lời một lần), `POST /v1/embeddings` và `GET /v1/models`. Các Python service chỉ cần dùng thư viện `openai` tiêu chuẩn trỏ tới URL của gateway. Bên gọi xác thực bằng bearer token riêng cho từng service (so sánh theo constant time) và khai báo workspace qua header `X-Enclave-Workspace-ID`; phía gọi đã tự kiểm tra quyền của người dùng trước đó. Gateway chỉ chạy nội bộ (internal only).

**Dùng alias thay vì tên model của provider.** Bên gọi yêu cầu các tên như `chat-fast`, `chat-smart`, `embed-local`. File `gateway/catalog.json` ánh xạ từng alias sang danh sách các route có thứ tự ưu tiên (provider + model của provider + đơn giá trên mỗi triệu token). Việc đổi hoặc ngừng dùng một model chỉ cần sửa catalog, không phải sửa từng service gọi đến. Các provider chưa được cấu hình API key sẽ bị vô hiệu hoá lúc khởi động và các route của chúng được bỏ qua.

**Hai adapter.** Ollama, NVIDIA NIM và OpenAI đều nói chung wire format của OpenAI; một adapter tự viết bằng `net/http` bao phủ cả ba, có tuỳ chọn cho các điểm khác biệt (như `input_type` của NVIDIA cho embeddings). Messages API của Anthropic có khác biệt (trường system tách riêng, bắt buộc `max_tokens`, stream event có kiểu rõ ràng, không hỗ trợ tham số sampling ở các model hiện tại) nên dùng Go SDK chính thức, đồng thời tắt cấu hình mặc định từ biến môi trường và tắt cơ chế retry của SDK để chỉ có catalog cấu hình nó và chỉ có gateway quyết định việc retry.

**Workspace AI settings quyết định nơi nội dung được phép đi qua.** Các provider được phân loại là local (bên trong Enclave) hoặc external (bên ngoài). Một workspace mới tạo mặc định không cho phép bất kỳ external provider nào. Admin liệt kê các provider được phép thông qua Core API (`/v1/workspaces/{ws}/ai-settings`, bảng `workspace_ai_settings`). Gateway đọc thiết lập này ở mỗi lời gọi và loại bỏ các route trỏ đến provider không được duyệt, đảm bảo nội dung không bao giờ chạm tới provider chưa được cho phép, kể cả khi fallback.

**Chỉ fallback trước khi bắt đầu phát output.** Các route được thử lần lượt theo thứ tự. Một lỗi chỉ chuyển sang route kế tiếp nếu chưa có dữ liệu nào gửi về cho bên gọi và một provider khác có khả năng xử lý thành công: không kết nối được, timeout, 429, 5xx, và 401/403/404 (key hỏng hoặc model đã bị ngừng ở provider đó). Các lỗi 400, 413 và 422 là lỗi do request nên được trả về ngay lập tức. Một khi event đầu tiên đã được chuyển tiếp, gateway đã cam kết với route đó: lỗi xảy ra về sau sẽ được báo ngay trong stream dưới dạng error event, không kèm `[DONE]`.

**First-token timeout.** Mỗi lần thử (attempt) có một bộ đếm thời gian (mặc định 30 giây) để huỷ request nếu provider không gửi về bất kỳ event nào, nhờ đó khi một provider bị treo vẫn còn thời gian fallback sang provider khác. Bất kỳ event nào cũng được tính, kể cả phần thinking của reasoning model, vì nó chứng tỏ provider đang hoạt động. Toàn bộ request, bao gồm cả các bước fallback, bị giới hạn bởi một request timeout tổng (5 phút).

**Huỷ bỏ (Cancellation).** Lời gọi provider chạy dưới `context` của request; khi bên gọi ngắt kết nối, request tới provider sẽ bị huỷ và model dừng việc sinh nội dung.

**Embeddings không bao giờ fallback.** Vector sinh ra từ các model khác nhau nằm trong các không gian khác nhau; trộn lẫn chúng sẽ âm thầm làm hỏng kết quả tìm kiếm. Catalog sẽ từ chối mọi embedding alias có nhiều hơn một route.

**Rate limit: token bucket theo từng workspace trên Redis**, thực hiện bằng một Lua script duy nhất (nạp thêm, lấy token, lưu, đặt thời hạn hết hạn) để các request đồng thời qua bao nhiêu instance gateway đi nữa vẫn nhất quán; đồng hồ sử dụng chính thời gian của Redis. Trả về 429 kèm `Retry-After` khi hết token. Nếu không kết nối được Redis, gateway sẽ từ chối request (fail closed) thay vì chạy không có giới hạn.

**Ghi nhận sử dụng (Accounting): một dòng `llm_usage` cho mỗi provider attempt**, được ghi kể cả khi bên gọi đã ngắt kết nối: workspace, caller, request ID, alias, provider và model, số thứ tự attempt, trạng thái (`ok`, `failed`, `interrupted`, `cancelled`), số token, chi phí tính bằng integer micro-dollars, latency, thời gian tới token đầu tiên (time to first token). Số token do provider báo về sẽ được dùng nếu có; khi stream bị ngắt giữa chừng sau khi đã có output, số token được ước lượng từ văn bản (khoảng bốn ký tự trên một token) và gắn cờ `tokens_estimated`. Một attempt không sinh ra gì sẽ ghi nhận 0 token.

**Không ghi nội dung vào log.** Log và các dòng usage không bao giờ chứa prompt hay câu trả lời. Dòng usage lưu một mã lỗi ổn định; thông báo lỗi gốc của provider (cắt ngắn còn 200 ký tự) chỉ xuất hiện trong log của gateway, còn bên gọi chỉ nhận về một mã lỗi ổn định như `provider_error`.

## Hệ quả

- Có một đầu mối duy nhất để thay đổi provider, key, bảng giá và hạn mức. Chi phí đo được cho bước trung gian này chỉ khoảng 2 ms ở p50 và 3 ms ở p95 (đo bằng k6 với 236k streamed request gọi tới fake provider: `make bench-gateway`), rất nhỏ so với latency của model (từ 0.3 giây đến vài phút).
- **Mức độ gắn kết được chấp nhận (Accepted coupling):** gateway đọc trực tiếp hai bảng của Core API (`workspaces`, `workspace_ai_settings`) thay vì gọi qua Core API. Đây chỉ là thao tác đọc một dòng theo khoá chính trên mỗi lời gọi, giúp thay đổi chính sách có hiệu lực tức thì mà không cần cache hay thêm internal API mới. Trên production, database role của gateway chỉ được cấp quyền `SELECT` trên đúng hai bảng đó. Sẽ xem xét lại nếu gateway có database riêng.
- Thư mục migration đã được chuyển từ `api/migrations` ra `migrations/`: hai service dùng chung một database và một lịch sử migration.
- Chi phí từ các endpoint miễn phí (NVIDIA NIM, local Ollama) được ghi là 0; cái giá thực sự của chúng là năng lực xử lý (capacity) và rate limit. Các reasoning model tiêu tốn output token cho phần suy luận (thinking) mà bên gọi không bao giờ nhìn thấy (972 output token cho một câu trả lời dài ba câu trong bài test thực tế), nên `max_tokens` phải chừa đủ dư địa cho phần này.
- Gateway không sử dụng tính năng server-side refusal fallback của Anthropic: khi bị từ chối, gateway báo cho bên gọi qua `finish_reason: content_filter`, và quyền chuyển model vẫn thuộc về gateway để sổ sách accounting luôn ghi đúng tên model đã trả lời.
- Chưa thực hiện: tool calling và multimodal messages (cần cho agent ở Phần 7), hạn mức token hoặc chi phí theo từng workspace, circuit breakers, caching, OpenTelemetry metrics (Phần 9). Khi shutdown, gateway chờ tối đa đến hết shutdown timeout cho các stream đang mở rồi mới cắt.
