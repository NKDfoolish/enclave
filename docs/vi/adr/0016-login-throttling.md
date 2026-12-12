# ADR 0016: Giới hạn đăng nhập thất bại theo tài khoản và client, lưu trong Redis

- Trạng thái: accepted
- Ngày: 2026-12-07

## Bối cảnh

Trước đây `POST /v1/auth/login` xử lý mọi lượt thử đăng nhập. Argon2id khiến mỗi lượt đoán tốn khoảng 50 ms CPU của server, nhưng không có gì ngăn một script thử cả danh sách mật khẩu vào một tài khoản, hoặc thử một mật khẩu phổ biến trên hàng loạt tài khoản (password spraying). Hướng dẫn xác thực của OWASP yêu cầu giới hạn số lần đăng nhập thất bại theo cách không cho phép kẻ tấn công lợi dụng để khóa tài khoản của người dùng thật.

## Quyết định

1. **Hai bộ đếm đăng nhập thất bại trong Redis**, cả hai dùng cửa sổ cố định (fixed window) 15 phút tính từ lần thất bại đầu tiên (`INCR`, sau đó `EXPIRE NX` để các lần thất bại sau không kéo dài thêm thời gian cửa sổ):
   - `auth:login-failures:account:{hash}` — một địa chỉ email từ một địa chỉ client, giới hạn **5** lần. Key là chuỗi SHA-256 của địa chỉ email và địa chỉ client, nhờ vậy không có địa chỉ email nào xuất hiện trực tiếp trong Redis.
   - `auth:login-failures:client:{ip}` — mọi lần thất bại từ một địa chỉ client, giới hạn **50** lần. Bộ đếm này chặn hành vi password spraying trên nhiều tài khoản.
2. **Kiểm tra trước khi kiểm tra mật khẩu.** Khi vượt một trong hai giới hạn, API trả về `429 too_many_attempts` kèm header `Retry-After` (số giây còn lại đến khi bộ đếm hết hạn) và thông báo "try again in N minutes", mà không tải thông tin user hay chạy argon2 — một kẻ tấn công bị chặn chỉ làm server tốn một lượt gọi Redis. Ngay cả mật khẩu đúng cũng bị từ chối cho tới khi hết cửa sổ thời gian; nếu không, chính mã 429 sẽ vô tình tiết lộ cho kẻ tấn công biết lượt đoán nào là đúng.
3. **Các địa chỉ email không tồn tại cũng được đếm như tài khoản có thật**, để giới hạn này không làm lộ tài khoản nào đang tồn tại (phản hồi 401 vốn đã giống hệt nhau; luồng 6).
4. **Đăng nhập thành công sẽ xóa bộ đếm của tài khoản**, nhưng không xóa bộ đếm của client: một mật khẩu đúng không được phép reset bộ đếm của kẻ đang thực hiện password spraying sang các tài khoản khác.
5. **Địa chỉ client = TCP peer (`RemoteAddr`).** Header `X-Forwarded-For` bị bỏ qua vì bất kỳ client nào cũng có thể tự gán. Khi chạy sau một reverse proxy, mọi request sẽ mang chung địa chỉ của proxy, nên môi trường triển khai đó phải lấy địa chỉ từ header mà *chính proxy đó* thiết lập, và chỉ khi request đến từ nó: cấu hình qua `API_TRUSTED_PROXIES` ([ADR 0018](0018-local-https.md)).
6. **Fail closed**: nếu không đọc được Redis, yêu cầu đăng nhập sẽ báo lỗi 500, tương tự cơ chế kiểm tra token (§7.6).

Các phương án đã cân nhắc:

- **Khóa tài khoản sau N lần sai** (cơ chế lockout kinh điển). Đơn giản, nhưng bất kỳ ai biết địa chỉ email của đồng nghiệp đều có thể khóa tài khoản họ từ bất cứ đâu. Đặt key theo cả tài khoản *và* client giúp giới hạn kẻ tấn công mà không trao cho họ công cụ phá hoại đó.
- **Exponential back-off theo tài khoản** (mỗi lần sai tăng gấp đôi thời gian chờ). Mượt mà hơn cho người dùng thật, nhưng vẫn dính vấn đề bị người khác cố tình khóa và khó giải thích rõ trong thông báo lỗi. Cửa sổ cố định cho phép thông báo rõ ràng "try again in N minutes".
- **Sliding window hoặc token bucket** (như rate limit của gateway trong ADR 0010). Chính xác hơn, nhưng bộ đếm đăng nhập sai không cần đến: điều quan trọng là một mức trần cứng trong mỗi khung thời gian, và cặp lệnh `INCR` + `EXPIRE` rất dễ đọc hiểu.
- **Bật CAPTCHA sau vài lần sai.** Chặn script tốt hơn, nhưng phụ thuộc vào dịch vụ bên thứ ba và ảnh hưởng tới khả năng tiếp cận (accessibility); có thể bổ sung như một lớp bảo vệ sau này nếu thực tế xuất hiện tấn công.
- **Đếm trong Postgres** (cột `failed_logins`). Không bị mất khi Redis khởi động lại, nhưng buộc phải ghi xuống database chính ở mỗi lần đăng nhập sai; trong khi đó việc mất bộ đếm trên Redis chỉ đơn giản làm reset một cửa sổ 15 phút.

## Hệ quả

- Người dùng gõ sai mật khẩu năm lần sẽ phải đợi tối đa 15 phút, hoặc đăng nhập từ một mạng khác. Bộ phận hỗ trợ có thể xóa key thủ công (`DEL auth:login-failures:account:...`), với điều kiện tính được chuỗi hash tương ứng.
- Những người dùng chung một NAT sẽ chia sẻ cùng hạn mức 50 lần sai mỗi 15 phút theo client; một văn phòng đông người có thể chạm ngưỡng này. Con số này là một hằng số trong `identity/domain` và có thể nâng lên khi cần.
- Tấn công phân tán (nhiều IP, mỗi IP đoán một lần) không bị chặn bởi cơ chế này; việc đó cần đến kiểm tra mật khẩu bị rò rỉ (breached-password checks) và xác thực đa yếu tố (multi-factor login), vốn nằm ngoài phạm vi hiện tại.
- Luồng liên quan: [6](../flows/identity.md#6-đăng-nhập).
