# ADR 0014: Ngân sách AI hằng tháng cho từng workspace, gateway áp dụng theo cơ chế soft cap

- Trạng thái: accepted
- Ngày: 2026-12-06

## Bối cảnh

Rate limit (ADR 0004) chỉ giới hạn *tần suất* một workspace gọi model, chứ không giới hạn *chi phí* của nó. Khi một paid route được phép sử dụng (`chat-smart` → Anthropic với giá 4 / 20 US$ cho mỗi triệu token), một workspace có thể tiêu tiền không giới hạn miễn là giữ dưới 60 request mỗi phút. Chi phí của từng lần gọi đã có sẵn trong `llm_usage.cost_microusd`, được tính từ bảng giá catalog. Thứ còn thiếu là một hạn mức mà admin có thể cấu hình và cơ chế thực thi hạn mức đó.

## Quyết định

1. **Thêm cột nullable `workspace_ai_settings.monthly_budget_microusd`** (migration 00012), được admin cấu hình qua `PUT .../ai-settings` (`monthly_budget_microusd`, `null` = không giới hạn). Chu kỳ tháng tính theo tháng dương lịch theo múi giờ UTC.
2. **Gateway kiểm tra hạn mức ngay khi tải policy**, trong cùng một câu query: tính `sum(cost_microusd)` các dòng `llm_usage` của workspace từ đầu tháng, tận dụng index `(workspace_id, created_at)` đã có. Khi vượt hạn mức:
   - các route có giá catalog bằng 0 (local model, free tier) vẫn dùng được: **giảm cấp (degrade), không dừng hẳn**. Việc trả lời vẫn tiếp tục hoạt động trên `llama3.2:3b` khi paid model bị chặn.
   - một alias không có route miễn phí nào sẽ bị từ chối với mã **402 `budget_exceeded`**. RAG service chuyển tiếp lỗi này thành `FAILED_PRECONDITION` kèm `ErrorInfo{reason: BUDGET_EXCEEDED}`; Core API trả về **403 `budget_exceeded`** với thông báo cho thành viên biết admin có thể nâng hạn mức; agent đánh fail run với lý do đó; còn ingestion worker sẽ retry sau.
3. **Cơ chế soft cap.** Các lần gọi đang chạy dở khi chạm trần vẫn chạy tiếp đến khi xong, và các lần gọi đồng thời cùng thấy trạng thái "dưới ngân sách" đều sẽ chạy, nên cuối tháng tổng chi tiêu có thể nhỉnh hơn hạn mức một chút. Mức vượt trần được giới hạn bởi (số request đồng thời × chi phí một lần gọi).
4. **Core API chỉ đọc `llm_usage`** (bảng thuộc quyền sở hữu của gateway) để hiển thị cho admin mục "đã chi trong tháng này", sử dụng đúng phép cộng mà gateway dùng để so sánh. Điều này đối xứng với việc gateway đọc `workspace_ai_settings`; cả hai đều chỉ đọc (read-only) trên bảng của service kia.

Các phương án đã cân nhắc:

- **Hard cap có cơ chế đặt chỗ (reservation)**: trước mỗi lần gọi, giữ trước mức chi phí tối đa (`max_tokens` × giá output) trong Redis, rồi đối soát lại chi phí thực tế sau khi gọi xong. Cách này không bao giờ vượt trần, nhưng đòi hỏi phải có mức trần token cho từng lần gọi, một bộ đếm Redis cần được reconcile với `llm_usage`, và logic hoàn tiền trên mọi nhánh lỗi. Phù hợp với mô hình credit trả trước, nhưng quá phức tạp cho một hạn mức nội bộ.
- **Lưu tổng cộng dồn trong Redis** (`INCRBY` sau mỗi lần gọi) thay vì cộng bằng SQL. Nhanh hơn ở quy mô lớn, nhưng tạo thêm một source of truth thứ hai có thể bị lệch khi Redis khởi động lại. Phép tổng SQL trên dữ liệu một tháng của một workspace rất rẻ ở quy mô hiện tại; nếu sau này chậm đi thì bước tiếp theo là dùng một bảng tổng hợp theo tháng (monthly rollup table).
- **Từ chối mọi request khi vượt ngân sách.** Đơn giản hơn, nhưng biến cơ chế kiểm soát chi phí thành sự cố ngừng dịch vụ (outage); giữ lại các route miễn phí giúp sản phẩm vẫn tiếp tục vận hành.
- **Ngân sách theo từng thành viên hoặc từng tính năng.** Có thể bổ sung sau với cùng kiểu cột trên bảng khác; ở hiện tại workspace là đơn vị chi trả.

## Hệ quả

- Thêm một phép tính tổng hợp (aggregate) cho mỗi request đi qua gateway (dạng indexed range scan); đã được đo trong test của luồng 71, và cần theo dõi qua `gateway_model_call_duration_seconds` khi lượng sử dụng tăng lên.
- Metric `gateway_over_budget_requests_total{kind,outcome}` đếm các request bị giảm cấp (`free_only`) và bị từ chối; một panel trên Grafana sẽ hiển thị các số liệu này.
- Admin theo dõi được mức chi tiêu so với hạn mức ngay trong bảng AI settings.
- Luồng liên quan: [71](../flows/operations.md#71-ngân-sách-hàng-tháng).
