# ADR 0006: Truy vấn có kiểu tĩnh với sqlc

- Trạng thái: accepted
- Ngày: 2026-11-29

## Bối cảnh

Từ Phần 1 đến Phần 4, toàn bộ các repository đều được viết tay bằng pgx: viết một chuỗi SQL, rồi gọi `Scan` vào các biến cục bộ theo đúng thứ tự cột. Khoảng 830 dòng code trải rộng trên 5 repository phần lớn chỉ phục vụ việc ánh xạ (mapping) đó. Khi đổi tên một cột, truyền sai thứ tự tham số, hay scan một giá trị NULL vào biến không phải pointer, lỗi chỉ bộc lộ ở runtime — tốt nhất thì cũng phải đến lúc chạy integration test mới phát hiện ra.

Chúng ta vẫn muốn giữ những ưu điểm của cách viết tay: SQL thuần dễ đọc và dễ review đúng nghĩa là SQL, hỗ trợ row lock, conditional update, các câu `LEFT JOIN` và ghi outbox trong cùng một transaction. Điều đó loại trừ các ORM như GORM, vốn buộc ta phải tìm cách lách qua đoạn SQL tự sinh cho đúng những truy vấn kiểu này.

## Quyết định

- SQL của mỗi context nằm trong `infra/queries.sql`, mỗi câu lệnh là một truy vấn được đặt tên (`-- name: MarkReady :execrows`). [sqlc](https://sqlc.dev) đọc các file goose migration làm schema, kiểm tra từng truy vấn đối chiếu với schema đó rồi sinh ra Go code có kiểu tĩnh trong `infra/db` (`db.Queries`, kèm một params struct và một row struct cho mỗi truy vấn). File cấu hình: [`sqlc.yaml`](../../../sqlc.yaml).
- Code được sinh ra được commit vào repo, tương tự code protobuf. Chạy `make sqlc` để sinh lại; CI chạy `sqlc diff` và đánh fail nếu code sinh bị cũ (stale). Phiên bản sqlc được ghim cố định trong Makefile và CI.
- Repository ở tầng `infra` giữ nguyên vai trò như trong ADR 0001: implement interface của `app`, gom các truy vấn vào transaction (`queries.WithTx(tx)`), thêm các outbox job, chuyển đổi các row được sinh sang kiểu domain và biến đổi `pgx.ErrNoRows` hoặc lỗi trùng lặp khoá duy nhất (unique violation) thành domain error. Các kiểu dữ liệu do sqlc sinh ra không bao giờ rời khỏi `infra`.
- Ánh xạ kiểu dữ liệu (Type mapping): `uuid` → `uuid.UUID`, `timestamptz` → `time.Time`, `int4` → `int`, và các cột cho phép null → pointer (`*string`, `*time.Time`). Các cột text mang kiểu domain (`role`, `status`, `visibility`) vẫn giữ là `string` trong code sinh ra và được chuyển đổi trong `infra`, nhờ đó `db` không phải import `domain`.
- `outbox.Enqueue` và outbox worker vẫn giữ SQL viết tay: đây là package hạ tầng dùng chung (`platform`) và câu truy vấn claim job (`FOR UPDATE SKIP LOCKED`) chính là trọng tâm cần đọc trực tiếp trong code.

## Hệ quả

- Một câu truy vấn không khớp schema sẽ báo lỗi ngay khi chạy `make sqlc`, trước khi bất kỳ bài test nào được chạy.
- Toàn bộ SQL của một context nằm gọn trong một file. Các repository không ngắn đi quá nhiều: phần `Scan` từng cột đã biến mất, nhưng phần ánh xạ từ các row sinh ra sang kiểu domain vẫn được viết tường minh. Điểm thay đổi lớn nhất là phần ánh xạ này giờ được compiler kiểm tra.
- sqlc không hỗ trợ tái sử dụng mảnh SQL (SQL fragments), nên các truy vấn tài liệu phải lặp lại đoạn `LEFT JOIN document_index`. Dùng `sqlc.embed(d)` giúp kết quả vẫn gọn gàng gồm một `db.Document` kèm theo các cột của phần index.
- Các bộ lọc tuỳ chọn (optional filters) được viết trực tiếp trong SQL (`sqlc.narg(x) IS NULL OR ...`) thay vì ghép chuỗi. Một truy vấn mà cấu trúc buộc phải thay đổi động ở runtime sẽ vẫn cần viết tay bằng pgx.
- Mỗi khi thay đổi migration, cần chạy kèm `make sqlc`.
