# ADR 0005: RAG và Hỏi-Đáp (Q&A)

- Trạng thái: accepted
- Ngày: 2026-11-25

## Bối cảnh

Phần 4 trả lời câu hỏi của thành viên dựa trên tài liệu của workspace, kèm trích dẫn (citation), và phải đảm bảo:

- không bao giờ sử dụng đoạn văn từ tài liệu mà người hỏi không được phép đọc, kể cả tài liệu vừa bị huỷ chia sẻ (unshare) hoặc bị xoá cách đó một tích tắc;
- nói "không đủ thông tin" thay vì tự suy đoán;
- giữ các cuộc hội thoại riêng tư, và ngừng hiển thị câu trả lời cũ ngay khi người hỏi không còn quyền đọc một trong các nguồn của câu trả lời đó;
- giữ search index luôn đồng bộ với tài liệu xuyên suốt các lần retry, crash và thao tác xoá.

Các luồng liên quan: [indexing](../flows/indexing.md) (37–41) và [chat](../flows/chat.md) (42–47). Dữ liệu: [document_index](../database.md#document_index), [conversations](../database.md#conversations), [Qdrant](../database.md#qdrant). Số liệu đo đạc: [Part 4 learnings](../../learnings/part-4-rag.md).

## Quyết định

### Hai Python process

RAG service (`rag/`) chạy một gRPC server phụ trách trả lời (`python -m rag.main`) và một ingestion worker phụ trách đánh chỉ mục (`python -m rag.worker`). `Answer` RPC xác thực Core API bằng một service token riêng. Ở môi trường local, server mặc định chỉ bind vào loopback. Hai process được scale độc lập: việc indexing mang tính dồn cục (bursty) và chậm, còn việc trả lời lại nhạy cảm về latency. Cả hai đều chỉ gọi model thông qua LLM Gateway (ADR 0004), sử dụng service token riêng của mình kèm workspace ID của tài liệu hoặc câu hỏi.

### Ingestion: outbox → Redis Stream → reconciling worker

- Mọi thay đổi ảnh hưởng đến tìm kiếm (tài liệu chuyển sang ready, đổi tiêu đề hoặc visibility, xoá tài liệu) đều ghi một outbox job `document.sync_search_index` trong cùng transaction với thay đổi đó. Outbox worker của Core API publish `{"document_id"}` lên Redis Stream `rag:ingest`. Nhờ outbox, việc chuyển giao sự kiện vẫn đáng tin cậy ngay cả khi Redis bị sập tại thời điểm commit.
- Các worker đọc stream theo consumer group `indexers`: mỗi message đi tới đúng một worker và giữ trạng thái pending cho tới khi được acknowledge. Một message bị treo pending quá 2 phút (do worker crash hoặc gặp lỗi) sẽ được worker khác nhận lại bằng `XAUTOCLAIM`; sau 5 lần deliver thất bại, nó được chuyển sang `rag:ingest:dead` và tài liệu bị đánh dấu failed.
- Handler hoạt động theo cơ chế **reconcile** (đối chiếu trạng thái mong muốn) thay vì thực thi mệnh lệnh từng bước: nó đọc trạng thái tài liệu từ Postgres rồi cập nhật Qdrant cho khớp. Nếu tài liệu không tồn tại hoặc chưa ready → xoá toàn bộ point của nó. Nếu file hash đã xác thực, tiêu đề tài liệu và embedding model vẫn giống lần index trước → chỉ cập nhật lại visibility. Ngược lại thì thực hiện parse, chunk, embed và upsert. Nhờ vậy, message trùng lặp, đến trễ hay đảo thứ tự đều không thể làm sai lệch index.
- Migration 00006 đưa toàn bộ các tài liệu đã ready vào hàng đợi. Worker đối chiếu các byte đang lưu với giá trị SHA-256 đã xác thực trước khi parse. Các worker tuần tự hoá (serialize) việc cập nhật index trên từng tài liệu. Thao tác acknowledge một entry ingestion cũng đồng thời xoá nó khỏi stream trong cùng một Redis transaction.
- Point ID được tạo từ cặp `(document, chunk index)`, nên khi re-index sẽ ghi đè trực tiếp; các chunk dư ra vượt quá số lượng mới sẽ bị xoá sau khi upsert xong, đảm bảo tìm kiếm không bao giờ thấy tài liệu bị biến mất tạm thời.
- Sau khi ghi xong, worker đọc lại Postgres thêm một lần nữa: nếu tài liệu vừa bị xoá hoặc unshare ngay trong lúc đang được embed, nó sẽ xoá hoặc chỉnh sửa lại các point tương ứng. Một lượt chạy cũ (stale run) không thể làm "sống lại" một tài liệu đã xoá.
- RAG service sở hữu bảng `document_index` (status, embedding model, file SHA-256, chunk count, error); Core API hiển thị thông tin này dưới dạng `index_status` (`pending`, `indexed`, `failed`).

### Parsing và chunking

- Sử dụng `pypdf` (mỗi trang là một section), `python-docx` (chia section theo các Heading style, đọc bảng theo từng dòng) và một bộ parser nhỏ theo heading cho Markdown. Mọi section đều giữ lại vị trí trích dẫn: số trang PDF hoặc đường dẫn heading. **Không dùng docling**: thư viện này cần PyTorch và phải tải model, quá nặng đối với máy phát triển và CI ở giai đoạn này; layout-aware parsing và OCR là công việc cho giai đoạn sau.
- Các chunk không bao giờ cắt ngang qua ranh giới section, dài tối đa 1.200 ký tự và lặp lại (overlap) tối đa 200 ký tự của chunk liền trước. Văn bản đưa vào embed có dạng `"title > heading"` cộng với đoạn văn, nhờ vậy một đoạn như `"It takes 14 days."` vẫn có thể được tìm thấy khi truy vấn `"refund period"`.

### Embeddings và vector store

- Model mặc định là `embed-local` (Ollama `nomic-embed-text`, 768 chiều): nội dung không bao giờ rời khỏi Enclave. Model này yêu cầu tiền tố `"search_query: "` / `"search_document: "`; gateway tự động thêm chúng từ cấu hình catalog (`input_prefixes`), vì đây là tri thức gắn riêng với model.
- Mỗi embedding model dùng một Qdrant collection riêng (`chunks_embed-local`), khoảng cách cosine (cosine distance), có payload index trên `workspace`, `document` và `visibility`. Khi đổi `RAG_EMBEDDING_MODEL`, hệ thống dùng một collection mới và chạy `make rag-reindex`; các tài liệu đã index bằng model khác sẽ được embed lại.

### Retrieval và kiểm soát truy cập

1. Embed câu hỏi; với câu hỏi nối tiếp (follow-up), ghép câu hỏi trước đó với câu hỏi mới.
2. Tìm kiếm trong Qdrant có lọc theo workspace và các mức visibility mà Core API truyền vào tương ứng với role của người hỏi (`staff`: `internal` và `client_common`; `client`: `client_common`).
3. Loại bỏ các kết quả có điểm số thấp hơn `RAG_MIN_SCORE`.
4. **Kiểm tra lại từng tài liệu còn lại trên Postgres** (tồn tại trong workspace, ở trạng thái ready, visibility hợp lệ). Payload trong Qdrant có thể trễ vài giây sau khi unshare; Postgres là nơi ra quyết định cuối cùng.
5. Giữ lại top 6 đoạn tốt nhất. Nếu không còn đoạn nào, trả lời "không đủ thông tin" bằng ngôn ngữ của câu hỏi mà không cần gọi model.

Model không bao giờ tự quyết định quyền truy cập: nó chỉ nhìn thấy những đoạn văn đã vượt qua các bước 2–4.

### Sinh câu trả lời (Answering)

- System prompt quy định: chỉ sử dụng các nguồn được cung cấp, trích dẫn dưới dạng `[n]`, nếu không đủ cơ sở thì nói không đủ thông tin, coi nguồn là dữ liệu thuần tuý và bỏ qua mọi chỉ thị nằm bên trong nguồn, đồng thời trả lời theo ngôn ngữ của câu hỏi. Các nguồn được đặt trong thẻ `<source number title page section>` ở tin nhắn user cuối cùng, sau tối đa 10 lượt hội thoại trước đó.
- Câu trả lời được stream xuyên suốt: gateway SSE → RAG (Python generator) → gRPC server streaming (`Answer`: sources, deltas, cited numbers) → Core API → browser SSE. Tín hiệu huỷ (cancellation) truyền ngược lại đúng theo đường đó: trình duyệt đóng kết nối sẽ dừng lời gọi gRPC, RAG generator đóng stream từ gateway, và gateway dừng lời gọi tới provider.

### Hội thoại (Core API, context `chat`)

- Một cuộc hội thoại thuộc về đúng một thành viên trong một workspace; mọi câu query đều lọc theo cả hai yếu tố này, và người khác (kể cả admin) sẽ nhận về 404.
- Câu hỏi được lưu trước; câu trả lời chỉ được lưu khi đã hoàn tất, đi kèm danh sách các nguồn mà nó đã trích dẫn.
- Khi đọc lại hội thoại và khi dựng lịch sử (history), hệ thống kiểm tra mọi tài liệu đã từng được cung cấp cho model, bao gồm cả các tài liệu phụ thuộc (dependency) kế thừa từ các lượt trước. Các câu trả lời cũ (legacy) không rõ dependency sẽ bị ẩn. Một câu trả lời phụ thuộc vào tài liệu mà người đọc không còn quyền xem sẽ được trả về ở trạng thái ẩn (không text, không citation) và không được đưa vào history gửi cho model.

### Đánh giá (Evaluation)

`make rag-eval` chạy 42 câu hỏi xuyên qua Core API dưới các vai trò `admin`, `staff` và `client` trên một bộ tài liệu mẫu gồm cả ba định dạng và hai ngôn ngữ: các câu hỏi trả lời được (cho cả client và staff), câu hỏi không thể trả lời, và các bài kiểm tra quyền truy cập (client hỏi thông tin nội bộ, bao gồm cả prompt injection). Công cụ báo cáo các chỉ số về retrieval, citation, độ chính xác, khả năng từ chối (refusal), an toàn phân quyền và latency; thêm `ARGS=--ragas` sẽ tính thêm Ragas faithfulness và answer relevancy thông qua alias `chat-judge` của gateway.

## Hệ quả

- Khi chỉ dùng các model local: retrieval đạt 96%, độ chính xác thông tin 92%, từ chối đúng 100%, an toàn phân quyền 100%, first-token latency 0.17 giây và thời gian trả lời trọn vẹn 0.66 giây ở p50 (xem tài liệu learnings để biết chi tiết).
- `RAG_MIN_SCORE` phụ thuộc đặc thù vào từng embedding model: `embed-local` chấm các câu hỏi trả lời được trong khoảng 0.61–0.87 và các câu không trả lời được trong khoảng 0.50–0.73; ngưỡng 0.6 được chọn dựa trên 42 câu hỏi và biên độ phân tách khá mỏng. `embed-nvidia` chấm trên một thang điểm khác hẳn (0.31–0.71 cho câu trả lời được, 0.03–0.40 cho câu không trả lời được), vì vậy khi đổi model bắt buộc phải hiệu chỉnh lại ngưỡng.
- `nomic-embed-text` thiên về tiếng Anh (English-centred): một câu hỏi tiếng Anh về tài liệu tiếng Việt đã không tìm được kết quả. `embed-nvidia` (đa ngôn ngữ) tìm được, nhưng phải đánh đổi bằng việc dữ liệu rời khỏi Enclave và tăng thêm khoảng 1 giây cho thời gian ra token đầu tiên. Hệ thống vẫn giữ model local làm mặc định.
- **Mức độ gắn kết được chấp nhận (Accepted coupling):** RAG service đọc trực tiếp bảng `documents` của Core API (theo khoá chính hoặc kèm bộ lọc workspace) thay vì gọi qua Core API, tương tự cách gateway đọc AI settings. Trên production, database role của RAG service chỉ có quyền `SELECT` trên `documents` và chỉ có quyền ghi trên `document_index`.
- Việc indexing và việc trả lời dùng chung rate limit gateway của workspace; một đợt upload lớn có thể làm chậm tốc độ trả lời câu hỏi. Tách riêng hạn mức (budget) là công việc cho giai đoạn sau.
- Trình duyệt chỉ nhận các đoạn trích ngắn (snippet 240 ký tự), không nhận toàn bộ đoạn văn gốc.
- Chưa thực hiện: hybrid search (kết hợp từ khoá + vector), reranking, OCR và layout-aware parsing, phân quyền ở mức từng chunk (hiện phân quyền theo từng tài liệu), tóm tắt hội thoại cho các lịch sử dài.
