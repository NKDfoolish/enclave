# ADR 0007: Self-hosted inference với vLLM

- Trạng thái: accepted (code và runbook đã xong; đang chờ đo đạc trên GPU)
- Ngày: 2026-12-05

## Bối cảnh

Phần 5 triển khai phục vụ (serve) một embedding model và một chat model cỡ nhỏ trên phần cứng do Enclave kiểm soát, đứng sau LLM Gateway hiện có, và so sánh chất lượng, latency, throughput và chi phí với mốc đối chuẩn (baseline) dùng API. Mục tiêu:

- nội dung của workspace nằm hoàn toàn bên trong hạ tầng triển khai, do đó không cần admin phê duyệt external provider (ADR 0004);
- không có gì bên ngoài gateway phải thay đổi: RAG service chỉ cần đổi alias;
- phép so sánh phải trung thực: quá trình đo đạc không bao giờ được âm thầm fallback sang một model khác.

Ràng buộc: quá trình phát triển diễn ra trên máy Mac (không có NVIDIA GPU, 16 GB RAM), và GPU chỉ được thuê riêng cho các phiên đo đạc.

Các luồng liên quan: [inference](../flows/inference.md) (48–50), khởi động gateway (28). Khái niệm và số liệu: [Part 5 learnings](../../learnings/part-5-inference.md). Runbook: [inference/README.md](../../../inference/README.md).

## Quyết định

### Serving engine: vLLM

vLLM chạy các model trên NVIDIA GPU kèm một server tương thích chuẩn OpenAI (`inference/compose.gpu.yaml`). Công cụ này được chọn nhờ hỗ trợ continuous batching và PagedAttention (KV cache được chia thành từng block, giúp nhiều request dùng chung bộ nhớ GPU mà không bị phân mảnh), automatic prefix caching (system prompt của RAG giống hệt nhau ở mọi lời gọi), hỗ trợ rộng rãi nhiều model và định dạng quantization (AWQ, GPTQ, FP8), cùng với OpenAI API mà gateway vốn đã giao tiếp sẵn.

| Phương án | Lý do không chọn (cho phần này) |
|---|---|
| **Ollama / llama.cpp** | Rất xuất sắc trên laptop (trọng số quantized GGUF, Metal, CPU) và tiếp tục làm development server. Tuy nhiên nó được thiết kế cho một người dùng: các request phải xếp hàng hoặc chạy với mức độ song song cố định nhỏ, nên throughput dưới tải cao thấp hơn rất nhiều so với một batching server. |
| **Hugging Face TGI** | Có các tính năng tương tự (continuous batching, paged attention). Phía phát triển đã chuyển nó sang chế độ bảo trì (maintenance mode) từ năm 2025 và khuyến nghị dùng vLLM hoặc SGLang. |
| **SGLang** | Ngang bằng hoặc nhanh hơn ở một số workload (RadixAttention prefix cache, structured output). Là một lựa chọn thay thế tốt; nhưng vLLM có độ phủ model và tài liệu phong phú hơn cho một dự án serving đầu tiên. |
| **TensorRT-LLM / NVIDIA NIM** | Nhanh nhất trên phần cứng NVIDIA, nhưng model phải biên dịch riêng cho từng loại GPU và chuỗi công cụ (toolchain) rất nặng. Đáng đầu tư ở quy mô lớn, không phù hợp cho mục tiêu học tập. |
| **Managed endpoints** (Bedrock, SageMaker, Hugging Face Inference Endpoints) | Ít tốn công vận hành hơn, nhưng lại che giấu đúng những cơ chế serving mà phần này muốn tìm hiểu. Có thể xem xét lại ở Phần 8. |

### Các model và server

- Chat: `Qwen/Qwen2.5-3B-Instruct` (giấy phép Apache 2.0, đa ngôn ngữ bao gồm tiếng Việt, đủ nhỏ cho một GPU 24 GB và vẫn còn dư chỗ cho KV cache). Embeddings: `BAAI/bge-m3` (đa ngôn ngữ, 1024 chiều, không cần tiền tố query/passage) — khắc phục lỗi ở Phần 4 khi `nomic-embed-text` (thiên về tiếng Anh) bỏ sót một câu hỏi tiếng Anh về tài liệu tiếng Việt.
- Mỗi model chạy một vLLM server riêng (port 8000, 8001) trên cùng một GPU, chia bộ nhớ theo tỷ lệ 55% / 25%. vLLM phục vụ một model trên mỗi process; việc tách hai process cũng cho phép khởi động lại độc lập từng model.
- Cả hai đều được phục vụ dưới tên ổn định (`enclave-chat`, `enclave-embed`), nhờ đó catalog của gateway không cần thay đổi khi đổi bộ trọng số (weights) hoặc phương pháp quantization.

### Tích hợp với Gateway

- Hai internal provider là `vllm-chat` và `vllm-embed`, cùng hai alias là `chat-selfhosted` và `embed-selfhosted`, mỗi alias chỉ có **một route duy nhất**. Khi GPU host bị sập, lời gọi sẽ thất bại (502) thay vì fallback về Ollama, đảm bảo mọi số liệu đo được đều thực sự đến từ model mà nó công bố.
- Trường catalog mới `base_url_env`: biến môi trường được khai báo ở đây sẽ thay thế `base_url` khi được thiết lập. Nhờ vậy cùng một file catalog có thể chạy trên laptop (qua SSH tunnel tới `localhost:8000`), chạy với Ollama đóng vai thế thân, và chạy trên AWS (Phần 8) mà không phải sửa file cho từng môi trường.
- `api_key_env: VLLM_API_KEY`: vLLM được khởi chạy kèm `--api-key`, và hai provider này giữ trạng thái vô hiệu hoá khi chưa đặt key, nhờ đó gateway trên máy lập trình viên sẽ không bao giờ cố kết nối tới một GPU không tồn tại.

### Mạng (Network)

Các port của vLLM chỉ bind vào địa chỉ loopback của GPU host và được truy cập thông qua SSH tunnel. Không có gì bị phơi ra internet, và không cần chứng chỉ TLS cho một máy chủ thuê tạm thời.

### Đo đạc (Measurement)

`inference/benchmark` gọi trực tiếp tới model server (không đi qua gateway, vì rate limit của gateway sẽ bóp nghẹt throughput): đo thời gian tới token đầu tiên (time to first token), tốc độ decode trên mỗi request, tổng số output token mỗi giây ở nhiều mức concurrency khác nhau, throughput của embedding, và chi phí trên mỗi triệu token ứng với mức giá thuê GPU theo giờ, kèm theo mức tải hoà vốn (break-even rate) so với giá API. Chất lượng câu trả lời được đo xuyên suốt toàn hệ thống bằng `make rag-eval` (luồng 49).

Ở môi trường local, cùng bộ benchmark đó và đường dẫn qua gateway có thể chạy với Ollama phục vụ cùng tên model (`ollama cp`), giúp kiểm tra toàn bộ kết nối end-to-end mà không cần GPU.

## Hệ quả

- Self-hosting là một khoản chi phí cố định theo giờ. Nó chỉ rẻ hơn API tính theo token khi duy trì được mức độ sử dụng (utilisation) cao liên tục (benchmark sẽ in ra mức break-even rate); ở mức lưu lượng của một dự án học tập thì dùng API rẻ hơn, và lý do để self-host là khả năng kiểm soát dữ liệu và sự độc lập khỏi các provider, chứ không phải giá cả.
- Một embedding model mới đồng nghĩa với một Qdrant collection mới và phải re-index toàn bộ; `RAG_MIN_SCORE` bắt buộc phải đo lại cho `bge-m3` (các ngưỡng điểm không dùng chung giữa các model được, ADR 0005).
- Chi phí vận hành chuyển sang phía đội ngũ: driver GPU, phiên bản image, tải model, tinh chỉnh bộ nhớ và giám sát. Runbook sẽ ghi lại image tag và cấu hình của từng lần chạy.
- Phần chưa hoàn tất cho tới khi thuê GPU: các số liệu của vLLM trong tài liệu learnings được đánh dấu "not measured". Chưa thử nghiệm: tensor parallelism trên nhiều GPU, speculative decoding, LoRA adapter và autoscaling.
