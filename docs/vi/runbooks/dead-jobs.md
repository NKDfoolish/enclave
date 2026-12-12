# Dead jobs: các tác vụ đã hết số lần retry

Cảnh báo: `OutboxJobsDead` (tác vụ nền của Core API), `IngestDeadLetters` (indexing tài liệu). Công cụ: `make dead-jobs ARGS="..."` (`scripts/deadjobs`). Luồng liên quan: [75](../flows/operations.md#75-đưa-dead-jobs-vào-lại-hàng-đợi).

Cả hai hàng đợi đều tự retry kèm backoff: outbox retry 10 lần (giãn cách tối đa một giờ), còn ingestion worker thử tối đa 5 lượt giao (delivery). Tác vụ nào vẫn thất bại sẽ dừng lại để chờ con người xử lý, vì retry vô hạn sẽ che giấu sự cố và lãng phí tài nguyên. Một dead job chỉ là **triệu chứng**: hãy tìm ra nguyên nhân gốc trước, nếu không job đưa lại vào hàng đợi sẽ lại tiếp tục chết.

## 1. Xem các job đang chết

```bash
make dead-jobs ARGS=list
```

Các loại outbox job: `document.validate_upload`, `document.delete_object`, `document.sync_search_index`, `audit.record`. Cột `LAST ERROR` hiển thị lỗi của handler. Các bản ghi ingest đi kèm document ID và lỗi của worker.

## 2. Tìm nguyên nhân

| Triệu chứng | Nguyên nhân khả dĩ | Cách kiểm tra |
|---|---|---|
| mọi job cùng một loại chết hàng loạt tại cùng thời điểm | một dependency bị sập (object storage, Redis, Postgres) | `make ps`; Grafana "Enclave"; log của API quanh thời điểm `DEAD AT` |
| `document.delete_object` chết | không kết nối được object storage hoặc credentials đã thay đổi | `curl localhost:9000/health` |
| `audit.record` chết | sự kiện tham chiếu đến một workspace đã bị xóa trong lúc đó (lỗi FK) | đọc nội dung lỗi; loại job này có thể drop bỏ |
| ingest: lỗi parse | file bị hỏng hoặc thuộc định dạng parser không hỗ trợ | mở tài liệu trên UI; trạng thái sẽ hiển thị `failed` |
| ingest: lỗi gateway | embedding model bị ngừng lâu hơn tổng thời gian retry | `ollama ps`, log của gateway |
| ingest: budget exceeded | workspace đã vượt ngân sách tháng và embedding đang dùng route trả phí | kiểm tra AI settings của workspace đó (ADR 0014) |

Traces: mỗi job đều lưu trace của request đã đưa nó vào hàng đợi, nên Jaeger sẽ hiển thị cả request ban đầu lẫn từng lần thực thi thất bại (tìm theo service `api`, operation `outbox ...`).

## 3. Sửa nguyên nhân, rồi requeue

```bash
make dead-jobs ARGS="requeue-outbox 346"   # một job cụ thể
make dead-jobs ARGS="requeue-outbox all"   # sau khi đã khắc phục một nguyên nhân chung
make dead-jobs ARGS="requeue-ingest all"   # đưa các tài liệu trở lại ingestion stream
```

Một outbox job được requeue sẽ bắt đầu lại từ lần thử thứ 1. Các handler đều có tính idempotent (outbox đảm bảo giao ít nhất một lần — at-least-once), nên việc chạy lại một job từng thành công nửa chừng là hoàn toàn an toàn.

Chỉ drop bỏ một job khi công việc của nó không còn ý nghĩa nữa (tài liệu hoặc workspace liên quan đã bị xóa):

```bash
make dead-jobs ARGS="drop-outbox 346"
```

## 4. Xác nhận

- `make dead-jobs ARGS=list` trả về rỗng, và cảnh báo tự tắt trong vòng vài phút (`outbox_jobs_dead`, `rag_ingest_dead_letters` quay về 0).
- Với ingestion: tài liệu hiển thị trạng thái `indexed` trên UI.
