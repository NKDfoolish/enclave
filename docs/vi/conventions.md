# Quy ước viết code

Code trong repo này cần dễ đọc, dễ review và dễ thay đổi. Khi phân vân, hãy chọn phương án tường
minh, đơn giản và ít bất ngờ nhất. Các quy tắc dưới đây áp dụng cho mọi service; phần Go được mô tả
chi tiết nhất vì phần lớn backend được viết bằng Go.

## Nguyên tắc chung

- **Tường minh hơn là thông minh lắt léo.** Người đọc phải hiểu được một hàm từ trên xuống dưới mà
  không phải nhảy qua nhiều tầng gián tiếp.
- **Không trừu tượng hóa sớm (no speculative abstraction).** Viết code cụ thể trước. Chỉ tách
  interface, helper hoặc generic khi xuất hiện trường hợp sử dụng thực tế thứ hai (một implementation
  khác, một test fake, một đoạn code lặp lại). Ba dòng tương tự nhau vẫn tốt hơn một lớp trừu tượng
  quá sớm.
- **Mỗi hàm làm một việc.** Giữ luồng điều khiển phẳng: xử lý lỗi và các trường hợp biên trước,
  return sớm, và để luồng chính (happy path) không bị thụt lề sâu.
- **Comment giải thích lý do (why)**, không lặp lại những gì code đã tự thể hiện. Viết doc comment
  cho các identifier được export.
- **Tên gọi thể hiện rõ ý định.** Dùng `pendingInvitations` thay vì `list2`; dùng `expiresAt` thay
  vì `t`.

## Go

### Package và bố cục thư mục

- Bố cục tuân theo [ADR 0001](adr/0001-go-code-structure.md): mỗi service (`api/`, `gateway/`) có
  các bounded context dưới `<service>/internal/<context>/` với `domain/`, `app/`, `infra/`,
  `transport/` bên trong. Phần hạ tầng dùng chung giữa các service nằm ở thư mục gốc
  `internal/platform/`; một package chỉ chuyển vào đó khi có service thứ hai cần đến.
- Tên package ngắn, viết thường, danh từ số ít: `workspace`, `identity`, `httpserver`. Không bao giờ
  đặt tên `utils`, `common`, `helpers`, `models`, `base`.
- Chiều phụ thuộc hướng vào trong: `transport -> app -> domain <- infra`. `domain` không import bất
  kỳ layer nào khác. Các context giao tiếp với nhau thông qua `app` API của chúng, không bao giờ
  truy cập chéo bảng dữ liệu của nhau.
- Package `cmd/` của mỗi service là nơi duy nhất khởi tạo các concrete implementation và kết nối
  chúng lại với nhau.
- Sử dụng SDK chính thức của provider khi ngôn ngữ đó có hỗ trợ (Anthropic adapter của gateway);
  viết bằng `net/http` thuần cho các định dạng wire mở dùng chung bởi nhiều provider (như OpenAI).

### Đặt tên

| Quy tắc | Nên dùng | Tránh dùng |
|---|---|---|
| Không lặp lại tên package | `workspace.Service`, `workspace.Member` | `workspace.WorkspaceService` |
| Từ viết tắt giữ đồng nhất kiểu hoa/thường | `userID`, `HTTPAddr`, `ParseURL` | `userId`, `HttpAddr` |
| Receiver dài 1–2 ký tự, nhất quán trên cùng kiểu | `func (s *Service)` | `func (this *Service)`, `func (svc *Service)` |
| Phạm vi (scope) quyết định độ dài tên | `i`, `err`, `ctx` trong scope ngắn; tên mô tả rõ trong scope rộng | `theIndexOfLoop`, hoặc `x` cho một struct field |
| Getter không có tiền tố `Get` | `m.Role()` | `m.GetRole()` |
| Biến boolean đọc như câu hỏi | `isOwner`, `hasExpired`, `canInvite` | `owner`, `flag` |
| Constructor là `New` / `NewX` | `workspace.NewService(repo)` | `workspace.CreateServiceInstance` |
| Sentinel errors bắt đầu bằng `Err` | `ErrNotFound`, `ErrForbidden` | `NotFoundError` cho một biến lỗi |

### Interface

- Nhỏ gọn (một đến ba method) và **được khai báo ở phía consumer**, ngay cạnh phần code sử dụng nó.
- Nhận interface, trả về concrete struct.
- Chỉ tạo interface khi có implementation thứ hai, khi test cần một fake, hoặc khi đó là ranh giới
  `app` → `infra` theo ADR 0001 (port `Repository`). Không tạo các bản sao `IUserService` cho mọi
  struct, không tạo `Repository[T]` dạng generic.

### Xử lý lỗi

- Error là giá trị: hãy return chúng, không panic cho các lỗi nằm trong dự kiến.
- Wrap kèm ngữ cảnh bằng `%w`; thông điệp viết thường và không có dấu câu ở cuối:
  `fmt.Errorf("accept invitation %s: %w", invitationID, err)`.
- So sánh bằng `errors.Is` / `errors.As`, không bao giờ dùng `==` trên lỗi đã wrap.
- Các lỗi domain là sentinel error trong `domain` (`ErrForbidden`, `ErrNotMember`); `transport` ánh
  xạ chúng sang HTTP status code tại một nơi duy nhất.
- Xử lý mọi lỗi hoặc log nó đúng một lần tại ranh giới. Không vừa log vừa return cùng một lỗi.

### Context, concurrency và tài nguyên

- `ctx context.Context` luôn là tham số đầu tiên của bất kỳ hàm nào thực hiện I/O hoặc có thể block.
- Mọi cặp `(ctx, cancel)` đều phải đi kèm `defer cancel()` ngay tại nơi tạo ra nó.
- Bất kỳ thành phần nào sở hữu goroutine, kết nối hoặc file đều phải có method `Close`, và nơi tạo
  ra nó phải chịu trách nhiệm gọi `Close`.
- Không bao giờ khởi chạy một goroutine mà không biết rõ cách nó dừng lại.

### Truy cập dữ liệu

- SQL viết tay trong `infra/queries.sql` của từng context; sqlc sinh ra các hàm pgx có kiểu dữ liệu
  trong `infra/db` (ADR 0006). Không dùng ORM, không dùng query builder. Chạy `make sqlc` sau khi
  sửa query hoặc migration.
- Mọi query trên bảng thuộc tenant đều phải lọc theo `workspace_id`.
- Transaction phải tường minh và ngắn gọn; commit hoặc rollback trong cùng một hàm.
- Thay đổi schema chỉ được thực hiện thông qua goose migration; không bao giờ sửa một migration đã
  được push.

### Những điều cần tránh

- Trạng thái khả biến toàn cục (global mutable state) và side effect trong `init()`.
- Reflection, các thủ thuật struct-tag phức tạp và các dependency-injection framework.
- Generics ở những nơi dùng kiểu cụ thể là đủ.
- Tham số boolean làm thay đổi hành vi (`Load(true)`); hãy dùng hai hàm riêng hoặc một options
  struct.
- Hàm dài quá một màn hình, hoặc lồng ghép (nesting) sâu quá khoảng ba cấp.

## HTTP API

- Tên các field JSON dùng `snake_case`.
- Lỗi tuân theo một cấu trúc duy nhất: `{"error": {"code": "...", "message": "...", "request_id": "..."}}`.
  `code` ổn định cho client sử dụng; `message` không bao giờ chứa chi tiết nội bộ.
- Status codes: `400` đầu vào không hợp lệ, `401` chưa xác thực, `403` đã xác thực nhưng không có
  quyền trong một workspace mà người gọi là thành viên, `404` cho tài nguyên thuộc workspace mà
  người gọi không thấy được (không để lộ rằng nó tồn tại), `409` xung đột (conflict), `502` lỗi từ
  hệ thống phía sau (downstream failure).
- Không bao giờ log request body, query string, mật khẩu, token hay nội dung tài liệu.

## Python

- Có type hint trên mọi chữ ký hàm; hàm nhỏ gọn; không dùng metaprogramming.
- `ruff` quyết định định dạng code và thứ tự import.
- Áp dụng cùng mô hình layering như Go (`rag/src/rag/`): `domain/` (logic thuần và dataclasses),
  `app/` (use cases), `infra/` (Postgres, Redis, Qdrant, storage, gateway, định dạng file),
  `transport/` (gRPC). `app` khai báo những gì nó cần bằng `typing.Protocol` và không bao giờ import
  `infra`; các entry point (`main.py`, `worker.py`) kết nối các concrete class vào, giống như `cmd/`
  trong Go.
- Các lỗi đi qua ranh giới giữa các layer (`ParseError`, `GatewayError` có thuộc tính `retryable`)
  nằm trong `domain`.

## Kiểm thử (Tests)

- Kiểm thử hành vi, không kiểm thử chi tiết cài đặt. Dùng table-driven test cho nhiều trường hợp
  tương tự nhau.
- Kiểm thử các nhánh lỗi (forbidden, not found, timeout, đầu vào không hợp lệ) kỹ lưỡng ngang với
  nhánh thành công (happy path).
- Fake là các struct nhỏ viết tay ngay trong file test; không dùng mocking framework.
- Integration test kết nối với Postgres thật; unit test không chạm tới mạng.

## Commits

- Tiêu đề ở thể mệnh lệnh, gắn phạm vi theo khu vực: `api: add workspace invitations`, `ci: ...`,
  `docs: ...`.
- Phần nội dung giải thích vì sao cần thay đổi này và thay đổi đã được kiểm chứng như thế nào.
