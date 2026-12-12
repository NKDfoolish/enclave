# ADR 0013: Exact-match cache cho embeddings (gateway) và câu trả lời câu hỏi đầu tiên (RAG), lưu trong Redis

- Trạng thái: accepted
- Ngày: 2026-12-06

## Bối cảnh

Trước đây, mọi embedding và mọi câu trả lời đều được tính toán lại từ đầu. Có hai dạng lặp lại rất phổ biến:

- **Embeddings.** Khi chạy `make rag-reindex`, upload lại cùng một file, đổi tiêu đề tài liệu (khiến mọi chunk phải re-embed vì tiêu đề là một phần của văn bản đầu vào cho embedding), hoặc khi provider gặp sự cố khiến worker phải retry: phần lớn nội dung chunk đã từng được embed trước đó. Các câu hỏi cũng thường lặp lại.
- **Câu trả lời (Answers).** Trong workspace của một công ty, nhiều người thường đặt cùng một câu hỏi đầu tiên ("bao nhiêu ngày thì được đổi trả sản phẩm?") trên cùng tập tài liệu.

Trên laptop, chi phí là thời gian và pin; với external provider là tiền; còn với GPU là năng lực xử lý (capacity).

## Quyết định

**Chỉ dùng exact-match cache, key bao gồm mọi yếu tố ảnh hưởng đến kết quả, lưu trong Redis kèm TTL.**

1. **Embedding cache trong gateway** (`gateway:embcache:{workspace}:{sha256}`). Hash bao gồm provider, provider model, input type và đúng chuỗi văn bản mà provider nhận được (sau bước redaction và prefix của route). Các input được tra cứu từng cái một: chỉ các cache miss mới đi tới provider, và chỉ những request có ít nhất một miss mới tiêu tốn rate-limit token (một request trúng cache hoàn toàn không tốn chi phí cần bảo vệ). Các vector được lưu dưới dạng byte float32. TTL là 7 ngày (`GATEWAY_EMBEDDING_CACHE_TTL`, đặt `0` để tắt).
2. **Answer cache trong RAG service** (`rag:answer:{workspace}:{sha256}`), áp dụng cho câu hỏi chưa có lịch sử hội thoại. Hash bao gồm câu hỏi đã chuẩn hóa (chữ hoa/thường, khoảng trắng, dấu câu cuối câu), mọi nguồn tài liệu truy xuất được đúng như cách model nhìn thấy, chat alias và phiên bản của system prompt. Bước safety check và retrieval kèm kiểm tra lại quyền truy cập vẫn chạy trước khi tra cache trong mọi lần. Các câu trả lời bị đánh dấu là unsupported sẽ không được lưu. TTL là 1 ngày (`RAG_ANSWER_CACHE_TTL_S`).
3. **Cả hai cache đều được giới hạn theo workspace** và **fail open**: nếu không đọc được Redis thì cứ tính toán như thể không có cache.

Vì key đã chứa toàn bộ đầu vào, hệ thống không bao giờ cần chủ động invalidate: một tài liệu bị chỉnh sửa sẽ tạo ra nội dung chunk mới, dẫn đến key mới; các entry cũ sẽ tự hết hạn theo TTL.

Các phương án đã cân nhắc:

- **Semantic cache** (embed câu hỏi, tái sử dụng câu trả lời của một câu hỏi trước đó *tương tự* vượt ngưỡng similarity; ví dụ GPTCache, Redis LangCache). Tỷ lệ hit cao hơn nhiều, nhưng "đổi trả trong bao nhiêu ngày" và "đổi trả *hàng giảm giá* trong bao nhiêu ngày" rất gần nhau trong không gian embedding dù có câu trả lời khác nhau. Một câu trả lời sai lấy từ cache còn tệ hơn một câu trả lời đúng nhưng chậm; ưu tiên exact match trước.
- **Cache ở Core API** (theo văn bản câu hỏi). Cách này sẽ bỏ qua bước retrieval và kéo theo bỏ qua luôn bước kiểm tra lại quyền truy cập: một client có thể nhận được câu trả lời được tạo từ tài liệu internal mà một staff từng hỏi. Đó là lý do cache phải nằm sau bước retrieval.
- **Prompt caching phía provider** (Anthropic `cache_control`, OpenAI automatic prefix caching). Cơ chế này tái sử dụng phép tính của model cho phần prefix dùng chung (system prompt) và giúp giảm chi phí chứ không giảm số lần gọi; đồng thời cần API key của các provider đó nên để dành về sau. Automatic prefix caching của vLLM cũng làm điều tương tự cho route self-hosted.
- **Dùng chung cache giữa các workspace** (cùng văn bản, cùng vector). Tiết kiệm hơn, nhưng một lần cache hit có thể làm lộ cho tenant này biết tenant khác đã embed cùng nội dung đó (một dạng timing side channel), nên các key vẫn tách riêng theo từng workspace.
- **Postgres hoặc in-process LRU.** Postgres là source of truth và không nên chứa dữ liệu tạm có thể bỏ đi; còn in-process cache sẽ mất khi khởi động lại và không chia sẻ được giữa nhiều instance.

## Hệ quả

- Việc re-index các tài liệu không đổi và lặp lại các câu hỏi đầu tiên không tốn lần gọi model nào; số liệu đo đạc nằm trong [tài liệu caching learnings](../../learnings/ai/caching.md#4-measured).
- Redis phải lưu trữ nhiều hơn: khoảng 3 KB cho mỗi chunk và model riêng biệt trong 7 ngày, cùng văn bản các câu trả lời được cache trong 1 ngày. Các câu trả lời trong cache nhạy cảm không kém gì tin nhắn hội thoại lưu trong DB và nằm trong không gian key của workspace; Redis phải được xem là hệ thống đang lưu giữ dữ liệu khách hàng.
- Bảng `llm_usage` sẽ không còn bản ghi cho các embedding request trúng cache hoàn toàn; số lần cache hit thay vào đó được đếm bằng metric `gateway_embedding_cache_inputs_total` và `rag_answer_cache_total`.
- Câu trả lời lấy từ cache được trả về nguyên khối một lần (không stream từng token).
- Các luồng liên quan: [69](../flows/operations.md#69-embedding-cache), [70](../flows/operations.md#70-answer-cache).
