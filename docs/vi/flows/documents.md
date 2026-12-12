# Các luồng thư viện tài liệu

Các file không bao giờ đi qua API: browser upload và download bằng presigned URL có thời hạn ngắn, còn các tác vụ cần chạy sau một thay đổi sẽ đi qua transactional outbox (luồng 27, [ADR 0003](../adr/0003-document-storage.md)). Các bảng dữ liệu: [documents](../database.md#documents), [outbox_jobs](../database.md#outbox_jobs), [document_index](../database.md#document_index); file lưu trữ: [object storage](../database.md#object-storage). Mục lục toàn bộ các luồng: [README.md](README.md).

| Hành động | admin | staff | client |
|---|---|---|---|
| Upload, đổi tên, chia sẻ, hủy chia sẻ, xóa | có | có | 403 |
| Liệt kê, xem, download | mọi tài liệu | mọi tài liệu | chỉ `client_common` và `ready`; còn lại 404 |

Một tài liệu đi qua các trạng thái sau (`documents.status`):

```mermaid
stateDiagram-v2
    [*] --> uploading: POST .../documents (luồng 19)
    uploading --> processing: POST .../complete, file đã tồn tại (luồng 19)
    uploading --> [*]: bị bỏ dở 1 giờ, xóa dòng (luồng 26)
    processing --> ready: kiểm tra nội dung đạt (luồng 20)
    processing --> failed: sai định dạng, kích thước hoặc thiếu file (luồng 20)
    ready --> [*]: DELETE (luồng 25)
    failed --> [*]: DELETE (luồng 25)
```

- [19. Upload tài liệu](#19-upload-tài-liệu)
- [20. Kiểm tra nội dung (chạy nền)](#20-kiểm-tra-nội-dung-chạy-nền)
- [21. Liệt kê tài liệu](#21-liệt-kê-tài-liệu)
- [22. Xem một tài liệu](#22-xem-một-tài-liệu)
- [23. Download tài liệu](#23-download-tài-liệu)
- [24. Đổi tên, chia sẻ và hủy chia sẻ](#24-đổi-tên-chia-sẻ-và-hủy-chia-sẻ)
- [25. Xóa tài liệu](#25-xóa-tài-liệu)
- [26. Dọn dẹp các lượt upload bị bỏ dở](#26-dọn-dẹp-các-lượt-upload-bị-bỏ-dở)

---

### 19. Upload tài liệu

`document/app/service.go` (`CreateUpload`, `CompleteUpload`), `internal/platform/objectstore`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres
    participant S3 as Object storage

    B->>API: POST /v1/workspaces/{ws}/documents {filename, title, size_bytes}
    API->>PG: caller phải là admin hoặc staff (client 403, người ngoài 404)
    API->>API: làm sạch filename, xác định định dạng từ phần mở rộng (PDF, MD, DOCX), size ≤ giới hạn
    alt định dạng không được hỗ trợ
        API-->>B: 415 unsupported_type
    else quá lớn
        API-->>B: 413 too_large
    end
    API->>PG: INSERT documents (status uploading, visibility internal, key chỉ tạo từ ID)
    API->>API: ký presigned PUT — cố định chính xác key, Content-Type và Content-Length, hiệu lực 15 phút
    API-->>B: 201 {document, upload: {url, method, headers}}
    B->>S3: CORS preflight (OPTIONS) — chỉ cho phép origin của ứng dụng
    B->>S3: PUT url kèm nội dung file
    alt key, kích thước hoặc định dạng khác với thông tin đã ký, hoặc URL đã hết hạn
        S3-->>B: 403
    else
        S3-->>B: 200
    end
    B->>API: POST .../documents/{doc}/complete
    API->>PG: tài liệu phải đang ở trạng thái "uploading" (nếu không 409 wrong_status)
    API->>S3: HEAD object — file đã có và đúng kích thước đã khai báo chưa? (nếu không 409 upload_incomplete)
    API->>PG: BEGIN, status = processing, INSERT outbox job document.validate_upload, COMMIT
    API-->>B: 202 {status: processing}
    loop mỗi 1.5 giây khi vẫn còn tài liệu đang uploading, processing hoặc chờ index
        B->>API: GET .../documents
    end
```

### 20. Kiểm tra nội dung (chạy nền)

`document/app/jobs.go` (`ValidateUpload`, `reject`), được chạy bởi outbox worker (luồng 27).

```mermaid
sequenceDiagram
    autonumber
    participant W as Outbox worker
    participant PG as Postgres
    participant S3 as Object storage

    W->>PG: nhận job document.validate_upload {document_id} (luồng 27)
    W->>PG: SELECT document
    alt đã bị xóa trong lúc đó, hoặc không còn ở trạng thái "processing"
        W->>PG: hoàn tất job — không cần làm gì (handler mang tính idempotent)
    end
    W->>S3: GET object (đọc tối đa limit + 1 byte)
    alt lỗi storage
        W->>PG: job thất bại — retry sau với backoff
    else thiếu file, sai kích thước, hoặc các byte không khớp định dạng đã khai báo
        W->>PG: BEGIN, status = failed + failure_reason,<br/>INSERT outbox job document.delete_object {storage_key}, COMMIT
    else hợp lệ (PDF header, UTF-8 Markdown, file zip DOCX có word/document.xml)
        W->>PG: BEGIN, status = ready, sha256 = hash của các byte,<br/>INSERT outbox job document.sync_search_index {document_id}, COMMIT
        Note right of PG: Job đồng bộ sẽ bắt đầu quá trình indexing (luồng 38). Khi document_index chưa có dòng nào, UI hiển thị "pending".
    end
```

### 21. Liệt kê tài liệu

`document/app/service.go` (`ListDocuments`), `document/app/cursor.go`, `document/infra/queries.sql` (`ListDocuments`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET .../documents?limit=50&cursor=...
    API->>PG: lấy role của caller (người ngoài 404)
    API->>API: giải mã cursor = vị trí dòng cuối đã xem (created_at, id) — cursor không hợp lệ trả 400
    API->>PG: SELECT d.*, i.status, i.error FROM documents d LEFT JOIN document_index i<br/>WHERE workspace_id AND (client → chỉ tài liệu đã chia sẻ và ready) AND (created_at, id) < cursor<br/>ORDER BY created_at DESC, id DESC LIMIT n+1
    API->>API: có n+1 dòng trả về → còn trang tiếp theo, cursor = dòng cuối được trả về
    API-->>B: 200 {documents (kèm index_status pending / indexed / failed), next_cursor}
    Note over API,PG: Khác với OFFSET, các dòng mới được chèn giữa các trang không bao giờ làm lệch hoặc lặp kết quả, và query dùng được index (workspace_id, created_at, id).
```

### 22. Xem một tài liệu

`document/app/service.go` (`GetDocument`), `document/domain` (`IsVisibleTo`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET .../documents/{doc}
    API->>PG: lấy role của caller (người ngoài 404)
    API->>PG: SELECT document WHERE workspace_id AND id (+ trạng thái index)
    alt không có dòng nào
        API-->>B: 404 not_found
    else là client, và tài liệu ở chế độ internal hoặc chưa ready
        API-->>B: 404 not_found — trả về giống hệt trường hợp "không tồn tại"
    else
        API-->>B: 200 {id, title, filename, content_type, size_bytes, visibility, status, failure_reason, index_status, ...}
    end
```

### 23. Download tài liệu

`document/app/service.go` (`DownloadURL`), `document/transport/http.go` (`download`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres
    participant S3 as Object storage

    B->>API: GET .../documents/{doc} — refresh token đã hết hạn trước nếu cần (luồng 9)
    B->>API: GET .../documents/{doc}/download
    API->>PG: lấy role của caller + tài liệu (visibility, status)
    alt người ngoài, hoặc client gặp tài liệu internal
        API-->>B: 404 not_found
    else chưa ready / đã failed
        API-->>B: 409 not_ready
    else được phép
        API->>API: ký presigned GET, hiệu lực 60 giây, Content-Disposition attachment với filename đã làm sạch
        API-->>B: 302 Location: presigned URL (Cache-Control: no-store)
        B->>S3: GET presigned URL (không kèm cookie — chữ ký chính là quyền truy cập)
        S3-->>B: 200 file, được phục vụ từ origin của storage, không phải origin của ứng dụng
    end
    Note over B,S3: Quyền truy cập được kiểm tra trên mỗi lượt download mới. Một URL được cấp ngay trước khi hủy chia sẻ chỉ dùng được tối đa 60 giây (ADR 0003).
```

### 24. Đổi tên, chia sẻ và hủy chia sẻ

`document/app/service.go` (`UpdateDocument`), `document/infra/postgres.go` (`UpdateDetails`). Một request `PATCH` có thể thay đổi tiêu đề (`title`), chế độ hiển thị (`visibility`), hoặc cả hai; các trường không gửi lên sẽ giữ nguyên giá trị cũ.

```mermaid
sequenceDiagram
    autonumber
    participant S as Browser của Staff
    participant C as Browser của Client
    participant API as Core API
    participant PG as Postgres

    S->>API: PATCH .../documents/{doc} {title?, visibility?: client_common}
    API->>PG: caller phải là admin hoặc staff
    API->>PG: đọc tài liệu hiện tại (404 nếu không thuộc workspace này)
    API->>API: làm sạch title (1–200 ký tự), parse visibility — sai thì 400 invalid_input
    API->>PG: BEGIN
    API->>PG: UPDATE documents SET title, visibility, updated_at
    API->>PG: SELECT lại tài liệu vừa cập nhật (trong cùng transaction)
    API->>PG: INSERT outbox job document.sync_search_index — Qdrant payload sẽ được đồng bộ sau (luồng 38)
    API->>PG: COMMIT
    API-->>S: 200 document
    C->>API: GET .../documents — nay đã bao gồm tài liệu này (nếu đã ready)
    S->>API: PATCH .../documents/{doc} {visibility: internal}
    API->>PG: thực hiện cùng transaction như trên
    C->>API: GET .../documents/{doc}
    API->>PG: đọc lại visibility trên request này
    API-->>C: 404 — bị chặn ngay lập tức, trước cả khi index kịp cập nhật
```

### 25. Xóa tài liệu

`document/app/service.go` (`DeleteDocument`), `document/infra/postgres.go` (`DeleteDocument`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres
    participant W as Outbox worker
    participant S3 as Object storage

    B->>API: DELETE .../documents/{doc}
    API->>PG: caller phải là admin hoặc staff
    API->>PG: BEGIN
    API->>PG: DELETE dòng documents — quyền truy cập bị chặn ngay từ thời điểm này<br/>(dòng document_index tương ứng cũng bị xóa theo, ON DELETE CASCADE)
    API->>PG: INSERT outbox job document.delete_object {storage_key}
    API->>PG: INSERT outbox job document.sync_search_index {document_id} — xóa các vector của tài liệu (luồng 39)
    API->>PG: COMMIT — việc xóa dòng và cả hai job được lưu đồng thời hoặc không lưu gì cả
    API-->>B: 204
    W->>PG: nhận job document.delete_object (luồng 27)
    W->>S3: DELETE object (vẫn thành công kể cả khi file đã bị xóa trước đó)
    alt lỗi storage
        W->>PG: retry sau — file không bao giờ bị bỏ sót
    else
        W->>PG: hoàn tất job
    end
```

### 26. Dọn dẹp các lượt upload bị bỏ dở

`document/app/jobs.go` (`CleanupAbandonedUploads`), được kích hoạt mỗi 10 phút từ `main.go`.

```mermaid
sequenceDiagram
    autonumber
    participant T as Ticker (10 phút)
    participant APP as Document service
    participant PG as Postgres

    T->>APP: CleanupAbandonedUploads
    APP->>PG: tìm các tài liệu vẫn đang "uploading" và cũ hơn 1 giờ (upload URL chỉ sống 15 phút)
    loop từng tài liệu bị bỏ dở
        APP->>PG: BEGIN, DELETE WHERE id AND status = uploading, INSERT outbox job document.delete_object, COMMIT
        Note right of PG: Nếu lượt upload đã hoàn tất trong lúc đó, điều kiện kiểm tra status sẽ bỏ qua nó.
    end
    Note over APP,PG: Sau đó worker sẽ xóa mọi file đã kịp được tải lên (luồng 25, phần delete_object).
```
