# ADR 0017: Hybrid search (embeddings + BM25, trộn bằng RRF); chưa dùng reranker

- Trạng thái: accepted
- Ngày: 2026-12-07

## Bối cảnh

Trước đây bước retrieval chỉ dùng một dense embedding cho mỗi chunk (`nomic-embed-text` qua `embed-local`) cùng ngưỡng cosine (`RAG_MIN_SCORE` 0.6). Quá trình đánh giá đã bộc lộ điểm yếu cố hữu của embedding: câu hỏi "How often do Pro customers get free machine cleaning?" (tiếng Anh) không bao giờ tìm ra mục bảo hành bằng tiếng Việt chứa câu trả lời ("Khách hàng gói Pro được vệ sinh máy miễn phí mỗi 6 tháng"): từ chung duy nhất là tên gói "Pro", và một embedding model nhỏ không giữ được mối liên hệ đó xuyên ngôn ngữ. Các thuật ngữ chính xác — tên gói, mã số, con số, tên người — chính là thế mạnh của tìm kiếm từ khóa (keyword search).

Kế hoạch ban đầu cũng đề xuất thêm một reranker: một model đọc từng cặp (câu hỏi, đoạn văn) rồi sắp xếp lại thứ tự các ứng viên.

## Quyết định

1. **Mỗi chunk có thêm một sparse vector thứ hai** chứa trọng số từ khóa BM25 (`rag/domain/sparse.py`): các từ (term) được tách theo chuỗi `\w+`, chuyển về chữ thường và chuẩn hóa NFC (để giữ nguyên dấu tiếng Việt), loại bỏ danh sách stop-word ngắn cho tiếng Anh và tiếng Việt; id của từ là mã băm CRC-32; trọng số là phần term-frequency của BM25 với K1 = 1.2, B = 0.75. Qdrant sẽ nhân thêm IDF của từng từ tại thời điểm truy vấn (`Modifier.IDF`), được tính từ các vector đang lưu trữ.
2. **Một câu truy vấn, hai lần tìm kiếm, trộn ngay trong Qdrant**: một dense prefetch (cosine ≥ `RAG_MIN_SCORE`) và một sparse prefetch, cả hai đều áp dụng bộ lọc workspace / visibility / injection, sau đó gộp kết quả bằng reciprocal rank fusion (RRF, k = 60). RRF chỉ dùng thứ hạng nên không cần quy đổi hai thang điểm về cùng đơn vị. Postgres vẫn thực hiện bước kiểm tra lại quyền truy cập sau đó (luồng 45).
3. **Bố cục collection mới**: dùng named vectors `dense` và `bm25` trong collection `chunks_{alias}_hybrid`; cột `document_index.index_version` (migration 00014) ghi nhận phiên bản bố cục này để `make rag-reindex` tự động re-embed các tài liệu từng được ghi ở phiên bản 1. Collection cũ `chunks_{alias}` có thể xóa sau khi quá trình re-index hoàn tất.
4. **Biến `RAG_SEARCH_MODE=hybrid|dense`** (mặc định là `hybrid`) giữ lại nhánh chỉ dùng dense để tiện đo đạc so sánh.
5. **Không đưa reranker vào đường đi của request.** Đã đo đạc thực nghiệm và quyết định chưa áp dụng (chi tiết bên dưới).

### Kết quả đo đạc (rag-eval, 26 câu hỏi trả lời được + 8 câu không thể trả lời, chạy local models)

| | chỉ dùng dense | hybrid, không bỏ stop words | hybrid (được chọn) |
|---|---|---|---|
| tài liệu kỳ vọng có mặt trong nguồn | 25/26 | 26/26 | 26/26 |
| tài liệu kỳ vọng đứng hạng nhất | 25/26 | — | 25/26 |
| thông tin đúng xuất hiện trong câu trả lời | 24/26 | 25/26 | 25/26 |
| từ chối đúng các câu không thể trả lời | 8/8 | 7/8 | 7/8 |
| số nguồn đưa cho model (trung bình) | 1.9 | ~6 | 3.2 |
| first-token latency, p50 | 0.54 s | 0.93 s | 0.69 s |

- Hybrid xử lý được câu hỏi xuyên ngôn ngữ (c16 nay đã trích dẫn đúng tài liệu bảo hành).
- Khi không lọc stop words, mọi chunk chứa "you" hay "do" đều khớp từ khóa, và vì RRF xếp hạng theo vị trí nên các chunk nhiễu này đều lọt tới model: trung bình 6 nguồn mỗi lượt và độ trễ token đầu tiên chậm đi rõ rệt. Danh sách stop-word đã giải quyết triệt để vấn đề này.
- Một câu không thể trả lời duy nhất bị hệ thống trả lời là "What payment methods do you accept?", do khớp từ "payment" trong mục hoàn tiền; model đáp rằng tiền hoàn sẽ quay về phương thức thanh toán ban đầu. Thông tin đúng sự thật và có trích dẫn, nhưng không đúng ý người hỏi: đó là cái giá của việc tăng độ phủ từ khóa (keyword recall).
- Sai khác 1 câu hỏi nằm trong biên độ nhiễu giữa các lần chạy của một chat model 3B (c07 và c14 bị mất dấu citation ở lần chạy này nhưng lại có ở lần chạy khác). Tập tài liệu thử nghiệm mới có 19 chunk; hybrid search sẽ phát huy hiệu quả rõ rệt hơn khi có nhiều tài liệu và nhiều mã định danh chính xác.

**Thử nghiệm reranker** (`rag/eval/rerank_probe.py`): Granite Guardian — vốn đã được chạy sẵn cho lớp guardrails — được dùng để chấm điểm câu hỏi "đoạn ngữ cảnh này có liên quan đến câu hỏi không?" bằng log probabilities. Khi chạy trên toàn bộ các chunk có thể tìm kiếm cho mọi câu hỏi, nó đưa tài liệu kỳ vọng lên hạng nhất ở 23/26 câu (hybrid đạt 25/26), tốn khoảng 3.2 giây mỗi câu hỏi cho 18 chunk với 4 lời gọi song song (khoảng 170 ms mỗi cặp), và điểm số của nó không tách bạch được câu hỏi trả lời được với câu không thể trả lời (chunk tốt nhất đạt 0.71 cho một câu không trả lời được, nhưng chỉ đạt 0.49 cho một câu trả lời được). Nếu đi qua gateway, nó còn tiêu tốn một rate-limit token cho từng đoạn văn bản. Reranker chỉ xứng đáng với chi phí bỏ ra trên các tập ứng viên lớn cùng một cross-encoder chuyên dụng (ví dụ `bge-reranker-v2-m3`), chạy song song bên cạnh vLLM (Phần 5) sau một endpoint `/v1/rerank` của gateway chỉ tính một request cho mỗi câu hỏi; đó sẽ là bước tiếp theo nếu chất lượng retrieval trở thành nút thắt cổ chai.

Các phương án đã cân nhắc:

- **Postgres full-text search (`tsvector`) song song với Qdrant**: tìm kiếm từ khóa ngay tại nơi đang kiểm tra quyền truy cập, nhưng phải chạy hai truy vấn trên hai kho dữ liệu khác nhau rồi tự gộp kết quả ở Python; ngoài ra Postgres không có cấu hình text-search cho tiếng Việt.
- **Một learned sparse model (SPLADE, BGE-M3 sparse)**: tốt hơn BM25 (nhờ khả năng mở rộng từ khóa), nhưng lại phải vận hành thêm một model; trong khi BM25 không cần.
- **Gộp điểm chuẩn hóa có trọng số (weighted fusion)** (ví dụ 0.7 dense + 0.3 BM25): đòi hỏi chuẩn hóa điểm theo từng câu truy vấn và tinh chỉnh hệ số; RRF không cần tham số cân chỉnh và ổn định hơn.
- **`Qdrant/bm25` của fastembed**: cùng ý tưởng nhưng đóng gói sẵn kèm Snowball stemmer, bù lại kéo theo onnxruntime và phải tải thêm model; khoảng hai mươi dòng code ở đây làm được điều tương tự.

## Hệ quả

- Mỗi chunk lưu thêm vài chục cặp (term, weight); mỗi lượt tìm kiếm chạy hai bước prefetch.
- Giá trị `score` tìm kiếm trả về cho MCP client ở chế độ hybrid là điểm RRF (khoảng 0.016 đến 0.033): chỉ thứ tự xếp hạng mới mang ý nghĩa.
- Chưa có stemming: "methods" sẽ không khớp với "method". Chấp nhận được ở hiện tại; một bộ stemmer sau này sẽ cần hỗ trợ cả hai ngôn ngữ.
- Khi thay đổi tokenizer hoặc danh sách stop words, các term id đã lưu cũng thay đổi theo: cần tăng `INDEX_VERSION` trong `rag/infra/vectors.py` và chạy `make rag-reindex`.
- Các luồng liên quan: [39](../flows/indexing.md#39-index-một-tài-liệu), [41](../flows/indexing.md#41-re-index-toàn-bộ-tài-liệu), [45](../flows/chat.md#45-retrieval-và-kiểm-tra-quyền-truy-cập).
