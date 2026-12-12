# Các luồng Identity (tài khoản và đăng nhập)

Tài khoản, đăng nhập và cách Core API nhận diện người gọi. Trạng thái đăng nhập nằm trong các JWT đã ký kèm theo danh sách revocation trên Redis, không lưu trong Postgres ([ADR 0002](../adr/0002-jwt-authentication.md)).
Bảng và key: [users](../database.md#users), [Redis `auth:*`](../database.md#redis).
Danh mục tất cả các luồng: [README.md](README.md).

- [5. Đăng ký tài khoản](#5-đăng-ký-tài-khoản)
- [6. Đăng nhập](#6-đăng-nhập)
- [7. Khôi phục phiên khi tải trang](#7-khôi-phục-phiên-khi-tải-trang)
- [8. Request đã xác thực](#8-request-đã-xác-thực)
- [9. Refresh token](#9-refresh-token)
- [10. Đăng xuất](#10-đăng-xuất)

---

### 5. Đăng ký tài khoản

`api/internal/identity/app/service.go` (`Register`). Đăng ký không tự động đăng nhập; UI sẽ gọi API đăng nhập ngay sau đó.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: POST /v1/auth/register {email, display_name, password}
    API->>API: ReadJSON — chỉ chấp nhận content type JSON, giới hạn kích thước, không cho phép field lạ
    API->>API: chuẩn hoá email, kiểm tra độ dài tên hiển thị và mật khẩu
    alt dữ liệu đầu vào không hợp lệ
        API-->>B: 400 invalid_input
    end
    API->>API: hash mật khẩu bằng argon2id + salt ngẫu nhiên 16-byte
    API->>PG: INSERT users
    alt email đã được đăng ký (không phân biệt hoa thường, citext)
        PG-->>API: unique violation
        API-->>B: 409 email_taken
    else
        API-->>B: 201 {id, email, display_name}
    end
```

### 6. Đăng nhập

`identity/app/service.go` (`Login`), `identity/app/tokens.go`, `identity/infra/throttle.go`
(giới hạn số lần đăng nhập thất bại, [ADR 0016](../adr/0016-login-throttling.md)).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant R as Redis
    participant PG as Postgres

    B->>API: POST /v1/auth/login {email, password}
    API->>API: client = địa chỉ TCP peer (không tin cậy X-Forwarded-For)
    API->>R: GET + PTTL auth:login-failures:account:{sha256(email, client)} và :client:{client}
    alt số lần thất bại của account >= 5 hoặc của client >= 50
        API-->>B: 429 too_many_attempts, Retry-After = số giây còn lại, "try again in N minutes"
        Note over API: Không kiểm tra mật khẩu, kể cả khi mật khẩu đúng
    end
    API->>PG: SELECT user theo email
    alt email không tồn tại
        API->>API: đối chiếu với dummy hash — thời gian xử lý giống hệt tài khoản thật
        API->>R: INCR cả hai bộ đếm, EXPIRE NX 15 phút
        API-->>B: 401 invalid_credentials
    else email có tồn tại
        API->>API: kiểm tra argon2id (so sánh constant-time)
        alt sai mật khẩu
            API->>R: INCR cả hai bộ đếm, EXPIRE NX 15 phút
            API-->>B: 401 invalid_credentials (phản hồi giống hệt trường hợp email không tồn tại)
        else đúng mật khẩu
            API->>R: DEL bộ đếm của account (giữ nguyên bộ đếm của client)
            API->>API: tạo login family mới fid
            API->>API: ký access JWT (15 phút) và refresh JWT (7 ngày) bằng Ed25519
            API-->>B: 200 user + Set-Cookie enclave_access (Path=/) + enclave_refresh (Path=/v1/auth)
        end
    end
    Note over B,API: Cả hai cookie đều bật HttpOnly và SameSite=Lax. Không ghi dòng nào vào database: trạng thái đăng nhập nằm hoàn toàn trong token đã ký.
    Note over API,R: Redis gặp sự cố: đăng nhập thất bại với 500 (fail closed)
```

### 7. Khôi phục phiên khi tải trang

`web/static/app.js` (`start`, `api`), `identity/transport/http.go` (`me`). UI không thể đọc các HttpOnly cookie của chính nó nên sẽ hỏi API xem ai đang đăng nhập.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser (app.js)
    participant API as Core API

    B->>B: đọc #accept=TOKEN từ thanh địa chỉ nếu có (luồng 16)
    B->>API: GET /v1/me + cookies
    alt access token hợp lệ (luồng 8)
        API-->>B: 200 {id, email} — lấy từ token, không đọc database
        B->>B: hiển thị màn hình workspaces (luồng 12), hoặc màn hình chấp nhận lời mời nếu có invite đang chờ
    else 401
        B->>API: POST /v1/auth/refresh (luồng 9), sau đó gọi lại GET /v1/me một lần nữa
        alt refresh thành công
            API-->>B: 200 {id, email}
        else vẫn 401
            B->>B: hiển thị biểu mẫu đăng nhập / đăng ký
        end
    end
```

### 8. Request đã xác thực

`identity/transport/http.go` (`RequireAuth`), `workspace/app/service.go` (`membership`). Danh tính lấy từ token; quyền hạn luôn được đọc từ Postgres.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant MW as RequireAuth
    participant R as Redis
    participant APP as Use case (workspace / document / chat)
    participant PG as Postgres

    B->>MW: request + Cookie enclave_access
    MW->>MW: xác thực JWT — chỉ chấp nhận EdDSA, kiểm tra chữ ký, issuer, audience, hạn dùng, token_use=access
    MW->>R: EXISTS auth:revoked-family:fid
    alt token không hợp lệ, hoặc family đã bị revoke
        MW-->>B: 401 unauthenticated
    else không thể kết nối Redis
        MW-->>B: 500 — fail closed, không bao giờ tin cậy token chưa được kiểm tra
    else hợp lệ
        MW->>APP: ctx mang theo Principal{user, email}
        APP->>PG: truy vấn membership và vai trò của người gọi trong workspace này
        alt không phải thành viên
            APP-->>B: 404 not_found — không tiết lộ workspace có tồn tại hay không
        else vai trò không được phép
            APP-->>B: 403 forbidden
        else được phép
            APP->>PG: truy vấn SQL giới hạn theo workspace_id
            APP-->>B: 2xx
        end
    end
```

### 9. Refresh token

`identity/app/service.go` (`Refresh`), `identity/infra/redis.go`. UI gọi luồng này khi bất kỳ request nào trả về 401, sau đó retry request gốc một lần.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant R as Redis

    B->>API: request bất kỳ với access token đã hết hạn
    API-->>B: 401
    B->>API: POST /v1/auth/refresh + Cookie enclave_refresh (chỉ gửi tới /v1/auth)
    API->>API: xác thực refresh JWT (token_use=refresh)
    API->>R: EXISTS auth:revoked-family:fid
    API->>R: SET auth:used-refresh:jti now NX GET (TTL = thời gian sống còn lại của token)
    alt lần sử dụng đầu tiên của refresh token này
        API->>API: ký cặp access + refresh token mới, giữ nguyên fid
        API-->>B: 204 + cookie mới
        B->>API: retry request ban đầu
    else đã được dùng chưa tới 10 giây trước (hai tab gọi cùng lúc)
        API-->>B: 409 refresh_conflict — cookie đã mới rồi, chỉ cần retry
    else đã được dùng từ lâu (bản sao bị đánh cắp đang được sử dụng)
        API->>R: SET auth:revoked-family:fid (TTL 7 ngày)
        API-->>B: 401 + xoá cookie — toàn bộ phiên đăng nhập bị revoke, bao gồm cả bản của kẻ tấn công
    end
```

### 10. Đăng xuất

`identity/app/service.go` (`Logout`). Hoạt động ngay cả khi access token đã hết hạn.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant R as Redis

    B->>API: POST /v1/auth/logout + cookies
    API->>API: đọc fid từ refresh token, nếu không có thì đọc từ access token (kiểm tra chữ ký, bỏ qua hạn dùng)
    opt tìm thấy token do hệ thống phát hành
        API->>R: SET auth:revoked-family:fid (TTL 7 ngày)
    end
    API-->>B: 204 + xoá cả hai cookie
    Note over API,R: Mọi token thuộc phiên đăng nhập đó, kể cả các bản sao bị đánh cắp, từ nay đều bị từ chối (luồng 8 và 9).
```
