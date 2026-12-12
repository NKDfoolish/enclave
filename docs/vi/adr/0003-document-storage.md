# ADR 0003: Lưu trữ tài liệu với presigned URL và transactional outbox

- Trạng thái: accepted
- Ngày: 2026-11-08

## Bối cảnh

Phần 2 lưu trữ các file gốc của người dùng (PDF, Markdown, DOCX, tối đa 25 MB) và phải đảm bảo:

- giữ file ở trạng thái riêng tư (private), kiểm tra quyền truy cập dựa trên workspace role và visibility hiện tại;
- chặn truy cập ngay lập tức khi tài liệu bị huỷ chia sẻ (unshare) hoặc bị xoá;
- không bao giờ giữ lại file của một tài liệu đã bị xoá;
- không bao giờ phục vụ một file không đúng với định dạng mà nó khai báo.

Các luồng liên quan: [documents](../flows/documents.md) (19–26) và [outbox](../flows/outbox.md) (27). Các bảng dữ liệu: [documents](../database.md#documents), [outbox_jobs](../database.md#outbox_jobs).

## Quyết định

**Object storage theo chuẩn S3 API.** File được lưu trong một private bucket; metadata và phân quyền nằm trong Postgres — nguồn chân lý duy nhất (source of truth). Code dùng AWS SDK for Go để làm việc với bất kỳ server nào tương thích S3: Amazon S3 trên production, RustFS ở môi trường local và CI. Ban đầu MinIO là lựa chọn đầu tiên, nhưng dự án này không còn phát hành container image bản cộng đồng; RustFS đã vượt qua bài kiểm tra tương thích cho toàn bộ tính năng được dùng ở đây (presigned PUT có ký kích thước và kiểu file, presigned GET có ghi đè response header, thời hạn hết hạn, CORS, xoá object).

**Upload đi thẳng tới storage, không qua API.** `POST /documents` đăng ký bản ghi tài liệu ở trạng thái `uploading` và trả về một presigned PUT có hiệu lực 15 phút, gắn chặt với một key do server sinh ra, `Content-Type` đã khai báo và chính xác `Content-Length`. Trình duyệt upload trực tiếp lên storage rồi gọi `/complete`; API kiểm tra object đã tồn tại với đúng kích thước khai báo, chuyển trạng thái sang `processing` và đưa vào hàng đợi kiểm tra nội dung. Chỉ các tài liệu vượt qua bước kiểm tra mới chuyển sang `ready`, và chỉ tài liệu `ready` mới được phép tải xuống.

**Kiểm tra nội dung từ chính dữ liệu byte**, không dựa vào tên file: PDF header đối với PDF, chuỗi UTF-8 hợp lệ không chứa NUL byte đối với Markdown, file ZIP có chứa `word/document.xml` đối với DOCX (chỉ đọc phần mục lục/directory, không giải nén). File bị từ chối sẽ được đánh dấu `failed` và xoá bỏ.

**Tải xuống qua presigned GET.** Endpoint `/download` kiểm tra quyền truy cập rồi redirect (302) sang một URL có hiệu lực 60 giây, ép buộc `Content-Disposition: attachment` kèm tên file đã được làm sạch (sanitised) và content type đã xác minh. File được phục vụ từ origin của storage chứ không phải origin của ứng dụng, nên dù file có chứa mã độc cũng không thể chạy script nhắm vào cookie của ứng dụng.

**Transactional outbox cho các tác vụ nối tiếp.** Các thao tác xoá tài liệu, từ chối file và hoàn tất upload đều ghi một dòng vào bảng `outbox_jobs` trong cùng transaction với thay đổi dữ liệu. Một worker goroutine **lease** một job đến hạn trong một câu lệnh ngắn (`locked_until`, một `lease_token` ngẫu nhiên, `FOR UPDATE SKIP LOCKED`) rồi commit, sau đó chạy handler có tính idempotent bên ngoài mọi transaction với timeout 2 phút, đồng thời gia hạn (renew) lease 5 phút sau mỗi 1/3 chu kỳ. Bước kết thúc job (xoá dòng khi thành công, lên lịch lại hoặc đánh dấu dead khi thất bại) yêu cầu khớp `lease_token`, nên một worker đã mất lease sẽ không thể đụng vào job đó nữa. Các lần retry dùng backoff luỹ thừa (bắt đầu từ 2 giây, nhân đôi dần, trần 1 giờ) với một nửa thời gian trễ là ngẫu nhiên ("equal jitter") để các job lỗi cùng lúc không retry dồn vào cùng một thời điểm; một job bị đưa vào trạng thái dead sau 10 lần claim. Một ticker định kỳ dọn dẹp các lượt upload bị bỏ dở quá 1 giờ.

**Keyset pagination** cho thao tác liệt kê danh sách: sử dụng một opaque cursor chứa `(created_at, id)` của dòng cuối cùng.

## Hệ quả

- API không bao giờ buffer hay stream file người dùng, nên bộ nhớ và băng thông của nó không tăng theo kích thước file upload. Tác vụ kiểm tra nội dung đọc tối đa `limit + 1` byte cho mỗi job.
- **Sai lệch có chủ đích so với yêu cầu "chặn truy cập ngay lập tức":** mọi yêu cầu tải xuống mới đều được kiểm tra lại trên database, nhưng một presigned URL được cấp ngay trước lúc unshare vẫn có hiệu lực tối đa 60 giây. Nếu stream file tải xuống qua API thì sẽ đóng được khoảng cửa sổ này nhưng phải đánh đổi bằng việc đẩy toàn bộ byte của file đi qua API; sẽ cân nhắc lại nếu đây trở thành yêu cầu bắt buộc.
- Quá trình upload tốn ba request thay vì một, và storage cần cấu hình CORS cho origin của ứng dụng. Presigned URL đóng vai trò như một bearer credential trong suốt thời gian hiệu lực nên tuyệt đối không được ghi vào log.
- Xoá tài liệu sẽ chặn truy cập tức thì (bản ghi bị xoá khỏi DB); file trong storage sẽ được xoá theo sau trong vài giây, hoặc muộn hơn nếu storage đang gặp sự cố, nhưng sẽ không bao giờ bị bỏ sót.
- Các outbox handler bắt buộc phải idempotent: một job có thể chạy hai lần nếu process bị dừng ngay sau khi handler thành công nhưng trước khi dòng job bị xoá, hoặc nếu lease hết hạn khi handler vẫn đang chạy (timeout 2 phút nằm dưới mức lease 5 phút giúp trường hợp này rất hiếm xảy ra).
- Một job có worker bị crash sẽ chỉ được worker khác nhận lại sau khi lease hết hạn (tối đa 5 phút).
- Xoá cả một workspace sẽ cascade xoá các dòng tài liệu mà không xếp hàng đợi xoá file trong storage. Hiện chưa có tính năng này; khi bổ sung về sau bắt buộc phải enqueue các job `delete_object`.
- Chưa thực hiện: quét virus, phiên bản tài liệu (document versions), chia sẻ riêng cho từng client (dự kiến sau v1.0).
