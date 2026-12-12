# ADR 0018: HTTPS ở môi trường local qua Caddy, và chỉ tin cậy các proxy đã biết

- Trạng thái: accepted
- Ngày: 2026-12-07

## Bối cảnh

Ở môi trường local, UI chạy trên `http://localhost:8080` thuần với `API_SECURE_COOKIES=false`. Trong khi đó môi trường production chạy sau TLS, khiến nhiều thành phần không bao giờ được kiểm thử ở local: `Secure` cookie, presigned upload lên một origin object storage dùng `https` (gồm CORS và header `Host` đã ký), cấu hình CSP với `connect-src` dạng `https`, và — điểm mới đi kèm cơ chế giới hạn đăng nhập thất bại (ADR 0016) — một reverse proxy nằm giữa trình duyệt và API vốn che mất địa chỉ gốc của client.

## Quyết định

1. **Chạy Caddy trong Docker Compose** (profile `https`, lệnh `make https`), cấu hình tại [https/Caddyfile](../../../https/Caddyfile):
   - `https://localhost:8443` → Core API chạy trên máy host (`host.docker.internal:8080`);
   - `https://localhost:9443` → object storage, để các presigned URL cũng dùng được `https`. Caddy chuyển tiếp nguyên vẹn header `Host`; một SigV4 presigned URL ký trực tiếp lên giá trị host mà trình duyệt gửi đi, nên object storage phải nhìn thấy đúng `localhost:9443`.
2. **`local_certs`**: Caddy đóng vai trò là certificate authority (CA) riêng. Nó tự tạo một root certificate một lần duy nhất (lưu trong volume `caddy-data`), sau đó tự cấp phát và gia hạn certificate ngắn hạn cho `localhost`. Trình duyệt chỉ tin cậy certificate này sau khi root CA được thêm vào trust store của hệ thống; `make https-trust` sao chép nó ra `https/root.crt` (đã git-ignore) và in ra câu lệnh cài đặt, vì thao tác này cần mật khẩu của lập trình viên nên để người dùng tự chạy.
3. **`API_TRUSTED_PROXIES`** (danh sách CIDR hoặc địa chỉ IP phân cách bằng dấu phẩy, mặc định rỗng): middleware `httpserver.TrustedProxies` đứng đầu tiên trong chuỗi middleware của API sẽ thay thế `RemoteAddr` bằng địa chỉ client lấy từ `X-Forwarded-For` — nhưng chỉ khi TCP peer là một trusted proxy, và lấy phần tử ngoài cùng bên phải mà bản thân nó không phải là trusted proxy (các phần tử nằm xa hơn về bên trái là do client gửi lên). Nhờ đó log, trace và bộ giới hạn đăng nhập đều thấy đúng địa chỉ của client thay vì proxy.
4. Chế độ `http://localhost:8080` thuần vẫn tiếp tục hoạt động bình thường; chế độ HTTPS là tùy chọn (opt-in): `API_SECURE_COOKIES=true`, `OBJECTSTORE_PUBLIC_ENDPOINT=https://localhost:9443`, `API_TRUSTED_PROXIES=127.0.0.1`. Quy tắc CORS của bucket liệt kê cả hai origin.

Các phương án đã cân nhắc:

- **mkcert** (một CA local cài bằng một lệnh, mount certificate vào proxy). Proxy có ít thành phần động hơn, nhưng lại phải cài thêm một công cụ ngoài; Caddy tự cấp phát và gia hạn chứng chỉ ngay bên trong.
- **Chạy TLS trực tiếp trong Go server (`ListenAndServeTLS`)**. Không cần proxy, nhưng môi trường production sẽ terminate TLS ở load balancer, nên cách làm local này sẽ kiểm thử sai mô hình kiến trúc — hơn nữa object storage vẫn cần TLS riêng của nó.
- **Tin cậy `X-Forwarded-For` từ bất kỳ nguồn nào** (điều mà nhiều helper lấy "real IP" trong các framework thường làm). Khi đó bất kỳ client nào cũng có thể tự chọn địa chỉ IP giả để vượt qua giới hạn theo client.
- **PROXY protocol** (proxy chèn địa chỉ client vào đầu luồng TCP). Client không thể giả mạo, nhưng đòi hỏi cả hai đầu cùng hỗ trợ; trong khi AWS ALB gửi thông tin qua HTTP header.

## Hệ quả

- Đã xác minh end-to-end qua `https://localhost:8443` với root CA của Caddy là chứng chỉ duy nhất được tin cậy: đăng nhập thiết lập đúng `Secure` cookie, presigned `PUT` qua cổng `:9443` được chấp nhận, tài liệu được index, redirect tải xuống lấy được file, và bucket phản hồi đúng CORS cho origin https.
- Với Colima (Docker runtime đang dùng ở đây), các kết nối từ container tới `host.docker.internal` đi vào máy host dưới địa chỉ `127.0.0.1`, vì vậy giá trị cho môi trường local là `API_TRUSTED_PROXIES=127.0.0.1`. Cách này cũng vô tình tin cậy mọi process local khác có gửi kèm header đó — chấp nhận được trên laptop, nhưng tuyệt đối không dùng trên production, nơi giá trị cấu hình phải là subnet của load balancer.
- Không bật HSTS ở local: nếu bật, trình duyệt sẽ ghim cứng `localhost` sang HTTPS cho cả mọi dự án khác.
- Luồng liên quan: [76](../flows/platform.md#76-https-qua-caddy).
