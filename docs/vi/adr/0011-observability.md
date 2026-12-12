# ADR 0011: Trace bằng OpenTelemetry tới Jaeger, metric bằng Prometheus, dashboard trên Grafana

- Trạng thái: accepted
- Ngày: 2026-12-06

## Bối cảnh

Cho đến trước đây, mỗi process tự ghi log riêng, và request ID (`X-Request-ID`, được lưu trong `llm_usage.request_id`) là sợi dây liên kết duy nhất giữa chúng. Muốn tìm hiểu vì sao một câu trả lời bị chậm, ta phải đọc bốn file log khác nhau rồi tự đối chiếu mốc thời gian. Hệ thống cũng chưa đếm bất kỳ chỉ số nào: một outbox queue bị tắc, một tài liệu bị đẩy vào dead-letter, hay một provider cứ 5 lần gọi lại lỗi 1 lần chỉ được phát hiện khi có người phàn nàn. Phần 8 của kế hoạch yêu cầu OpenTelemetry traces, Prometheus metrics và Grafana; những hạng mục không phụ thuộc hạ tầng cloud được triển khai ngay bây giờ.

## Quyết định

**Traces: OpenTelemetry trong mọi service, export qua OTLP tới collector, lưu trữ trong Jaeger.**

- Go sử dụng OpenTelemetry SDK (`internal/platform/telemetry`), Python sử dụng OpenTelemetry SDK (`infra/telemetry.py` trong `rag/` và `agent/`). Context được truyền theo chuẩn W3C `traceparent`: qua HTTP header (`otelhttp` trong Go; gán thủ công trong Python vì `openai` 3 và MCP client dùng `httpx2` mà bộ instrumentation của httpx chưa patch được), qua gRPC metadata (`otelgrpc` / `opentelemetry-instrumentation-grpc`), qua dòng dữ liệu outbox (`outbox_jobs.trace_parent`) và qua entry trên Redis Stream (trường `traceparent`). Nhờ đó, một thao tác upload cùng toàn bộ quá trình indexing kéo theo sau, hay một câu hỏi cùng mọi lời gọi model đằng sau nó, đều gom lại thành đúng một trace duy nhất.
- Span được đặt tên theo route pattern hoặc tên thao tác, tuyệt đối không dùng raw path và không chứa nội dung dữ liệu. Các lời gọi model tuân theo GenAI semantic conventions (`chat llama3.2:3b`, `gen_ai.usage.*`). Collector xoá `url.query` cùng phần query string trong `url.full` như lớp phòng vệ thứ hai.
- Các lời gọi tới external provider vẫn có client span ở phía hệ thống nhưng không gửi kèm trace header ra ngoài (`telemetry.ExternalTransport`).
- Khi không cấu hình `OTEL_EXPORTER_OTLP_ENDPOINT`, không có trace nào được export ra ngoài; bộ propagator vẫn tiếp tục truyền trace context đi tiếp. `make` tự động trỏ biến này tới collector chạy local.

**Metrics: thư viện Prometheus client, mỗi process mở một `/metrics` listener tách biệt để Prometheus scrape.** Dùng các port 9101–9106 trên `127.0.0.1`, tách hẳn khỏi các API port để metrics không bao giờ bị phơi ra công khai. Mọi HTTP service đều có bộ RED metrics theo từng route pattern; từng service bổ sung thêm các metric đặc thù của mình (lời gọi gateway, số token, chi phí, time to first token; câu trả lời theo kết quả; đồng bộ tài liệu; lượt chạy và từng bước của agent). Các queue gauge được đọc từ Postgres và Redis **ngay tại thời điểm scrape**, nhờ đó luôn chính xác bất kể số lượng process đang chạy. Label chỉ nhận các tập giá trị hữu hạn (route, alias, provider, kết quả); tuyệt đối không đưa workspace ID, user ID hay document ID vào label.

**Alerts: Prometheus rules** (`observability/alerts.yaml`) cảnh báo cho dead job, outbox job tồn đọng lâu, tồn đọng ingestion backlog, dead letter, tỷ lệ lỗi 5xx, câu trả lời chậm, provider liên tục lỗi và target bị sập. Ở môi trường local, các cảnh báo này chỉ hiển thị trong Prometheus và Grafana; khi triển khai thực tế sẽ gắn thêm Alertmanager.

**Grafana** được provision hoàn toàn từ file (data sources và một dashboard tổng quan), để lệnh `make observability` mang lại cùng một bộ màn hình giống hệt nhau cho mọi người.

Các phương án đã cân nhắc:

- **Dùng Tempo thay cho Jaeger.** Nhận cùng đầu vào OTLP, lưu trữ rẻ hơn ở quy mô lớn (dùng object storage, không cần index) và liên kết tự nhiên với Grafana. Tuy nhiên Jaeger chỉ cần một container kèm sẵn UI tìm kiếm, quá đủ cho môi trường local; việc chuyển đổi về sau chỉ cần sửa duy nhất file `otel-collector.yaml` vì các service chỉ nói chuyện với collector chứ không gọi trực tiếp tới backend.
- **Dùng OpenTelemetry metrics thay cho Prometheus client.** Dùng một SDK duy nhất cho cả hai loại tín hiệu, đẩy qua OTLP. Nhưng thư viện Prometheus client đơn giản, dễ đọc hơn, không cần collector cho metrics, và mô hình pull tự động tặng miễn phí metric kiểm tra tình trạng sống/chết (`up`). Chuyển đổi về sau cũng chỉ là thao tác cơ học.
- **Đẩy thêm log vào Loki.** Rất hữu ích, nhưng log hiện tại vốn đã mang `trace_id`, nên từ một trace ta có thể tìm ra ngay các dòng log tương ứng bằng một lệnh tìm kiếm; một hệ thống lưu log tập trung sẽ chờ tới giai đoạn triển khai.
- **Dùng dịch vụ quản lý bên ngoài (Datadog, Honeycomb, Grafana Cloud).** Tốn chi phí và gửi dữ liệu telemetry ra khỏi máy; dùng chuẩn OTLP vẫn giữ cánh cửa mở cho lựa chọn này về sau.

## Hệ quả

- Một câu hỏi trở thành một trace xuyên suốt năm process: nhìn thoáng qua là thấy ngay bước nào đang chậm.
- Bảng outbox có thêm một cột mới (migration 00009); các entry trên stream có thêm một trường tuỳ chọn. Các entry cũ không có trường này vẫn được xử lý bình thường như trước.
- Mỗi process có thêm một port thứ hai. Quyền truy cập các port này bắt buộc phải được quy định khi triển khai (chỉ mở trong mạng nội bộ).
- Metrics phía Python sử dụng default registry của `prometheus_client` (theo đúng quy ước của thư viện); phía Go sử dụng một registry tường minh khởi tạo trong `cmd/`.
- Chế độ sampling hiện là "always" (đổi được qua `OTEL_TRACES_SAMPLER`). Ở lưu lượng production, cần áp dụng parent-based ratio sampling hoặc tail sampling tại collector.
- Các luồng liên quan: [64](../flows/operations.md#64-một-câu-hỏi-dưới-dạng-một-trace-duy-nhất), [65](../flows/operations.md#65-scrape-metrics-và-alerts).
