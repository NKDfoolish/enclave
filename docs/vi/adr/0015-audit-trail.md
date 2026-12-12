# ADR 0015: Audit trail dạng append-only, ghi thông qua outbox

- Trạng thái: accepted
- Ngày: 2026-12-07

## Bối cảnh

Enclave cho phép thay đổi quyền ai được đọc cái gì: role, lời mời (invitation), AI settings (provider nào được nhìn thấy nội dung, ngân sách), độ hiển thị (visibility) của tài liệu, MCP token, phê duyệt của agent. Trước đây dấu vết duy nhất là trạng thái hiện tại (`updated_by` trên AI settings, `decided_by` trên các approval). Admin không thể trả lời các câu hỏi như "ai đã mở tài liệu này cho client xem, và vào lúc nào?" hay "ai đã cho phép dùng NVIDIA?".

## Quyết định

1. **Một bảng duy nhất `audit_events`** (migration 00013), thuộc sở hữu của một bounded context mới trong Core API tên là `audit`: gồm `id`, `workspace`, `actor`, `action` (`member.role_changed`, `document.updated`, ...), loại và id của đối tượng đích (`target`), một trường `details` nhỏ (role, visibility, danh sách provider; tuyệt đối không chứa nội dung tài liệu, câu hỏi hay secret), và `occurred_at`.
2. **Ghi thông qua transactional outbox.** Context nào thực hiện thay đổi sẽ tạo một `auditlog.Event` và đưa một job `audit.record` vào hàng đợi **trong cùng một transaction** với thay đổi đó. Handler của context `audit` sẽ chèn dòng dữ liệu vào bảng. Nhờ vậy:
   - không thể xảy ra chuyện có thay đổi nhưng thiếu bản ghi audit (hoặc có bản ghi audit cho một thay đổi đã bị rollback);
   - không context nào ghi trực tiếp vào bảng của context khác: `audit` vẫn là nơi duy nhất ghi vào `audit_events`;
   - bản ghi xuất hiện sau chu kỳ poll tiếp theo của worker (khoảng một giây), không phải tức thì.
3. **Idempotent**: event ID được sinh ngay lúc enqueue job; câu lệnh `INSERT ... ON CONFLICT (id) DO NOTHING` đảm bảo job được retry nhiều lần cũng chỉ tạo ra đúng một dòng.
4. **Append-only**: một database trigger sẽ từ chối mọi câu lệnh `UPDATE`. Các dòng dữ liệu chỉ bị xóa khi toàn bộ workspace bị xóa (`ON DELETE CASCADE`), tức khi dữ liệu của tenant bị gỡ bỏ hoàn toàn.
5. **Chỉ admin mới được đọc**: qua endpoint `GET /v1/workspaces/{id}/audit-events` dùng keyset pagination (`cursor` = thời gian + id của dòng cuối cùng), hiển thị trong trang quản trị (admin panel).

Các hành động được ghi nhận audit: thay đổi role, xóa thành viên, thành viên tham gia (chấp nhận lời mời), tạo và thu hồi lời mời, thay đổi AI settings, cập nhật (tiêu đề, visibility) và xóa tài liệu, tạo và thu hồi personal MCP token, phê duyệt hoặc từ chối hành động của agent. Agent task token không được ghi audit (vì mỗi run tạo một cái); còn các lượt đăng nhập thuộc một mối quan tâm khác (rate limit và lockout, xử lý sau).

Các phương án đã cân nhắc:

- **Chèn thẳng dòng audit trong cùng transaction.** Đơn giản nhất và có hiệu lực ngay lập tức, nhưng mọi context sẽ phải ghi vào bảng của context `audit`, vi phạm quy tắc phân tầng (layering rule) và buộc từng context phải biết schema của `audit`. Dùng outbox đánh đổi khoảng một giây độ trễ để giữ quyền sở hữu dữ liệu sạch sẽ.
- **Chỉ ghi ra log (`slog` ở tầng transport).** Không thể truy vấn theo từng workspace, chỉ tồn tại trong thời gian lưu giữ log, và dòng log có thể bị ghi ra cho một thay đổi sau đó lại rollback.
- **Database trigger trên mọi bảng cần audit (change data capture).** Bắt được mọi thay đổi, nhưng không biết *ai* thực hiện (vì API kết nối bằng một database user duy nhất) cũng như *tại sao*.
- **Một audit service bên ngoài hoặc kho lưu trữ WORM (S3 Object Lock).** Chống giả mạo mạnh hơn, cần thiết cho các tiêu chuẩn tuân thủ (compliance); có thể bổ sung sau bằng cách stream dữ liệu từ bảng này ra ngoài.

## Hệ quả

- Mỗi thao tác có ghi audit sẽ enqueue thêm một dòng vào bảng outbox; các thao tác trước đây chỉ là một câu lệnh đơn lẻ (thu hồi lời mời, lưu AI settings, MCP token, approval) giờ phải chạy trong một transaction.
- Metric `outbox_jobs_total{kind="audit.record"}` cho thấy audit trail đang được ghi nhận; một dead job đồng nghĩa với một bản ghi bị thiếu và sẽ kích hoạt cảnh báo như mọi dead job khác.
- Database user của ứng dụng vẫn có quyền `DELETE` các dòng dữ liệu; để chống giả mạo thực sự cần tách riêng database role hoặc đồng bộ một bản sao ra ngoài.
- Luồng liên quan: [72](../flows/operations.md#72-audit-trail).
