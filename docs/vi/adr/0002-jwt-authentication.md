# ADR 0002: Xác thực bằng JWT access token, rotating refresh token và Redis revocation list

- Trạng thái: accepted
- Ngày: 2026-11-07

## Bối cảnh

Core API cần biết ai là người gọi trên mỗi request. Các service về sau (RAG ở Phần 4, MCP ở Phần 6, agent ở Phần 7) cũng cần tin tưởng danh tính đó mà không phải hỏi lại Core API mỗi lần.

Hai hướng tiếp cận đã được cân nhắc:

1. **Server-side sessions**: lưu một token ngẫu nhiên trong cookie và tra cứu trong Postgres ở mỗi request. Đơn giản và thu hồi tức thì, nhưng mọi service đều phải truy vấn session store.
2. **Signed JWTs**: bản thân token chứng minh danh tính, nên bất kỳ service nào giữ public key đều có thể tự xác minh cục bộ (verify locally). Tuy nhiên việc thu hồi (revocation) cần thêm trạng thái bổ sung.

## Quyết định

Sử dụng signed JWT kết hợp với revocation list.

- **Chữ ký Ed25519 (EdDSA).** Chỉ Core API giữ private key; các service khác xác minh bằng public key và không thể tự tạo (mint) token. Bộ parser chỉ chấp nhận EdDSA, giúp chặn đứng các kiểu tấn công `alg=none` và nhầm lẫn HS256/public-key.
- **Hai token cho mỗi lần đăng nhập**, đều là JWT nằm trong cookie `HttpOnly`, `SameSite=Lax`:
  - access token, thời hạn 15 phút, `Path=/`, gửi kèm mọi lời gọi API;
  - refresh token, thời hạn 7 ngày, `Path=/v1/auth`, chỉ gửi tới các auth endpoint.
- **Login families.** Mọi token sinh ra từ cùng một phiên đăng nhập mang chung một `fid`. Khi đăng xuất (logout), toàn bộ family sẽ bị thu hồi, vô hiệu hoá cả hai token hiện tại lẫn toàn bộ các token kế nhiệm.
- **Refresh rotation kèm phát hiện tái sử dụng (reuse detection).** `POST /v1/auth/refresh` sẽ vô hiệu hoá refresh token vừa gửi lên và cấp một cặp token mới. Nếu một refresh token đã dùng quay trở lại sau hơn 10 giây, chắc chắn đó là bản sao bị đánh cắp, nên toàn bộ family sẽ bị thu hồi. Nếu trong vòng 10 giây, hệ thống xem như hai tab trình duyệt đang race với nhau và trả về `409 refresh_conflict` (cookie lúc này đã được làm mới; client chỉ cần retry).
- **Revocation list trong Redis**, với TTL trên mọi key để tự động dọn dẹp:
  - `auth:revoked-family:<fid>` sống bằng thời hạn tối đa của một refresh token;
  - `auth:used-refresh:<jti>` sống đến khi refresh token đó lẽ ra hết hạn, được ghi bằng lệnh `SET NX GET` để hai yêu cầu refresh đồng thời không thể cùng thắng.
- **Fail closed.** Nếu không thể đọc Redis, hệ thống từ chối request thay vì mặc định tin tưởng.
- **Không nhúng role vào token.** Workspace role vẫn được đọc từ Postgres trên mỗi request, nên việc đổi role hay xoá thành viên có hiệu lực ngay lập tức ngay cả khi access token vẫn còn hạn.

## Hệ quả

- Chi phí xác thực một request chỉ gồm một lần kiểm tra chữ ký và một lệnh Redis `EXISTS`; không tốn query Postgres.
- Không hoàn toàn stateless: giờ đây Redis là thành phần bắt buộc để API phục vụ các request có xác thực.
- Một access token bị đánh cắp chỉ dùng được tối đa 15 phút trừ khi người dùng đăng xuất (lúc đó nó bị thu hồi ngay). Một refresh token bị đánh cắp sẽ bị phát hiện ngay lần đầu tiên cả kẻ tấn công lẫn người dùng cùng thực hiện refresh.
- Các service tuyến sau (downstream) có thể xác minh danh tính bằng public key (Phần 4). Chúng cũng cần kiểm tra revocation list, hoặc chấp nhận khoảng cửa sổ 15 phút.
- Signing key là bí mật (secret): không có giá trị mặc định và server sẽ từ chối khởi động nếu thiếu nó. Xoay vòng (rotate) key sẽ khiến mọi người dùng bị đăng xuất; cơ chế key rotation dùng header `kid` được hoãn lại cho đến khi thực sự cần.
