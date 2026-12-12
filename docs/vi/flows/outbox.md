# Luồng Outbox (background job của Core API)

`internal/platform/outbox/outbox.go`. Các tác vụ phải chạy sau một thay đổi trong database (kiểm tra tệp upload, xoá tệp đã lưu trữ, thông báo cho search index) được ghi thành một dòng trong bảng `outbox_jobs` trong cùng transaction với thay đổi đó, sau đó được worker này thực thi. Nhờ vậy, một job không bao giờ có thể bị mất, ngay cả khi tiến trình gặp sự cố ngay sau khi commit. Bảng dữ liệu: [outbox_jobs](../database.md#outbox_jobs).
Danh mục tất cả các luồng: [README.md](README.md).

| Loại job | Payload | Được đưa vào hàng đợi bởi | Handler |
|---|---|---|---|
| `document.validate_upload` | `{document_id}` | hoàn tất upload (luồng 19) | `ValidateUpload` (luồng 20) |
| `document.delete_object` | `{storage_key}` | kiểm tra thất bại, xoá tài liệu, quét dọn (luồng 20, 25, 26) | `DeleteObject` (luồng 25) |
| `document.sync_search_index` | `{document_id}` | sẵn sàng, đổi tên, chia sẻ, xoá (luồng 20, 24, 25) | `SyncSearchIndex` (luồng 38) |

Các handler được đăng ký trong `api/cmd/api/main.go` (`worker.Handle`).

### 27. Outbox worker

Một goroutine bên trong tiến trình API; nhiều worker có thể dùng chung bảng một cách an toàn. Job được cấp lease chứ không bị giữ trong một transaction, nên không có kết nối database nào bị chiếm giữ trong lúc handler đang chạy.

```mermaid
sequenceDiagram
    autonumber
    participant W as Worker
    participant PG as Postgres
    participant H as Handler (validate_upload / delete_object / sync_search_index)

    loop cho đến khi shutdown — poll mỗi giây, chạy tiếp ngay lập tức sau khi xong một job
        W->>PG: nhận job trong một câu lệnh: UPDATE job SET locked_until = now + 5 min, lease_token = UUID mới, attempts + 1 WHERE id = (job cũ nhất đã đến hạn thuộc các loại của mình, chưa có lease hoặc lease đã hết hạn, FOR UPDATE SKIP LOCKED) RETURNING
        Note right of PG: Commit ngay lập tức. Từ đây không giữ kết nối database nào.
        alt không có job
            W->>W: nghỉ 1 giây
        else đã cấp lease cho job
            par chạy handler, tự huỷ sau 2 phút
                W->>H: chạy handler(payload)
            and heartbeat mỗi 100 giây
                W->>PG: UPDATE locked_until = now + 5 min WHERE id AND lease_token
                Note right of PG: 0 dòng nghĩa là đã mất lease: huỷ handler.
            end
            alt thành công
                W->>PG: DELETE job WHERE id AND lease_token
            else lỗi và attempts < 10
                W->>PG: last_error, run_after = now + backoff (2^attempts s, một nửa ngẫu nhiên, tối đa 1 h), xoá lease — WHERE id AND lease_token
            else lỗi và attempts đạt 10
                W->>PG: dead_at = now, xoá lease — WHERE id AND lease_token
            end
            Note over W,PG: Mọi câu lệnh kết thúc đều kiểm tra lease_token (fencing). Một worker bị hết hạn lease và đã bị worker khác tiếp quản sẽ không làm thay đổi gì.
        end
    end
    Note over W,PG: Nếu một worker chết giữa chừng, sẽ không ai gia hạn lease của nó. Sau 5 phút lease hết hạn và một worker khác sẽ nhận job (at-least-once, vì thế các handler phải idempotent).
```

Một dead job (đã đặt `dead_at`) chờ người vận hành xử lý: khắc phục nguyên nhân gốc, sau đó xoá giá trị `dead_at` và đặt lại `attempts` để chạy lại job đó.
