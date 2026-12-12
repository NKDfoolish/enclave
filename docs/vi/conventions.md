# Quy ước viết code

Code trong repo này cần dễ đọc, dễ review và dễ thay đổi. Các quy tắc dưới đây được rút ra từ
những tài liệu tham khảo mà cộng đồng của từng ngôn ngữ coi là tiêu chuẩn, và được ghi lại để mọi
file đều tuân theo cùng một chuẩn mực. Khi phân vân, hãy chọn phương án tường minh, đơn giản và ít
bất ngờ nhất.

Nguồn tham khảo: [Effective Go](https://go.dev/doc/effective_go),
[Go Code Review Comments](https://go.dev/wiki/CodeReviewComments),
[Google Go Style Guide](https://google.github.io/styleguide/go/) (decisions và best practices),
[PEP 8](https://peps.python.org/pep-0008/), [PEP 257](https://peps.python.org/pep-0257/),
[Google Python Style Guide](https://google.github.io/styleguide/pyguide.html).

Được kiểm tra tự động bởi `make lint`: golangci-lint, `scripts/doccheck` (Go doc comments), ruff
với các bộ quy tắc `E F I UP B N D SIM RUF`, và `scripts/pydoccheck.py` (Python docstrings).

## 1. Nguyên tắc chung

- **Tường minh hơn là thông minh lắt léo.** Người đọc phải hiểu được một hàm từ trên xuống dưới mà
  không phải nhảy qua nhiều tầng gián tiếp.
- **Không trừu tượng hóa sớm (no speculative abstraction).** Viết code cụ thể trước. Chỉ tách
  interface, helper hoặc generic khi xuất hiện trường hợp sử dụng thực tế thứ hai (một implementation
  khác, một test fake, một đoạn code lặp lại). Ba dòng tương tự nhau vẫn tốt hơn một lớp trừu tượng
  quá sớm.
- **Mỗi hàm làm một việc.** Xử lý lỗi và các trường hợp biên trước, return sớm, và để luồng chính
  (happy path) không bị thụt lề sâu. Một hàm nên nằm gọn trong một màn hình; mức độ lồng ghép
  (nesting) giữ ở khoảng dưới ba cấp.
- **Mọi hàm đều có một doc comment ngắn** nói rõ nó làm gì, dù có được export hay không (mục 4).
  Các comment khác giải thích *vì sao (why)*, không bao giờ lặp lại những gì dòng tiếp theo đã thể
  hiện rõ.
- **Tên gọi thể hiện rõ ý định.** Dùng `pendingInvitations`, không dùng `list2`; dùng `expiresAt`,
  không dùng `t`.

## 2. Đặt tên

### 2.1 Động từ hay danh từ?

Một quy tắc thống nhất cho hàm, method và method của interface, áp dụng cho cả hai ngôn ngữ:

| Nếu hàm... | Đặt tên bằng | Ví dụ Go | Ví dụ Python |
|---|---|---|---|
| trả về một giá trị và không làm thay đổi trạng thái (query) | một **danh từ** mô tả giá trị trả về | `Members`, `UserByEmail`, `OpenInvitations`, `Policy` | `visible_titles`, `index_state`, `collection_name` |
| trả lời có/không | `Is`/`Has`/`Can` + tính từ hoặc danh từ | `IsFamilyRevoked`, `CanManage`, `hasEmbedder` | `is_searchable`, `all_indexed` |
| thay đổi trạng thái hoặc gây ra tác động (command) | một **động từ** (+ danh từ) | `CreateWorkspace`, `RevokeInvitation`, `MarkReady`, `Close` | `replace_document`, `publish`, `ack` |
| chuyển đổi từ kiểu này sang kiểu khác | `newX` / `toX` / `ParseX` | `newMessageResponse`, `toConversation`, `ParseRole` | `_to_proto`, `parse_document` |
| là một use case trong `app.Service` | động từ + danh từ, mô tả hành động người dùng thực hiện | `ListDocuments`, `GetDocument`, `Invite`, `Ask` | `Answerer.answer`, `Indexer.sync` |

- **Không dùng tiền tố `Get` cho query và getter** (`Role()`, không phải `GetRole()`). Ngoại lệ duy
  nhất là use case trong `app.Service`, nơi `GetDocument` gọi tên hành động của người dùng đặt cạnh
  `ListDocuments` và `DeleteDocument`, đồng thời method này thực hiện kiểm tra quyền truy cập trước
  tiên.
- **Không lặp lại những gì người đọc đã biết**: tên package (`workspace.Service`, không phải
  `workspace.WorkspaceService`), tên receiver (`s.Members`, không phải `s.WorkspaceMembers` trên một
  workspace repository) hoặc kiểu tham số.

### 2.2 Định danh Go (Go identifiers)

| Quy tắc | Nên dùng | Tránh dùng |
|---|---|---|
| Dùng MixedCaps ở mọi nơi, kể cả hằng số | `maxPageSize`, `RoleAdmin` | `MAX_PAGE_SIZE`, `role_admin` |
| Từ viết tắt giữ đồng nhất kiểu hoa/thường | `userID`, `HTTPAddr`, `ParseURL` | `userId`, `HttpAddr` |
| Độ dài tên đi theo phạm vi (scope) | `i`, `err`, `ctx` trong vài dòng; `pendingInvitations` xuyên suốt một hàm | `theIndexOfLoop`; `x` làm struct field |
| Receiver dài 1–2 ký tự, giống nhau ở mọi method của cùng kiểu | `func (s *Service)` | `this`, `self`, `svc` trộn lẫn với `s` |
| Constructor là `New` / `NewX` | `workspace.NewService(repo)` | `CreateServiceInstance` |
| Biến boolean đọc như câu hỏi | `isOwner`, `hasExpired`, `canInvite` | `owner`, `flag` |
| Sentinel error bắt đầu bằng `Err`; error type kết thúc bằng `Error` | `ErrNotFound`, `*ProviderError` | `NotFound`, `ProviderErr` |
| Package: ngắn, viết thường, danh từ số ít | `workspace`, `httpserver`, `outbox` | `utils`, `common`, `helpers`, `models`, `base` |
| File: viết thường, phân chia theo chủ đề | `postgres.go`, `ratelimit.go` | `Postgres.go`, `misc.go` |

### 2.3 Go interfaces

- **Được khai báo ở phía consumer**, ngay cạnh phần code sử dụng nó, và giữ nhỏ gọn (một đến ba
  method). Nhận interface, trả về concrete struct. Không khai báo interface ở phía implementation
  chỉ "để mock", không tạo bản sao `IUserService` của một struct, không tạo `Repository[T]` dạng
  generic.
- Chỉ đưa ra một interface khi có implementation thứ hai, một test fake, hoặc port `app` → `infra`
  theo ADR 0001.
- **Đặt tên interface** (theo Effective Go):

  | Interface | Cách đặt tên | Ví dụ trong repo |
  |---|---|---|
  | có một method *thực hiện* một hành động | tên method + `-er` (danh từ chỉ tác nhân) | `Embedder`, `Answerer`, `RateLimiter`, `UsageRecorder` |
  | là một port tới dữ liệu lưu trữ (nhiều method) | danh từ chỉ thứ nó lưu trữ | `Repository`, `ObjectStore`, `RevocationStore`, `Policies` |
  | là góc nhìn (view) sang một context khác | dữ liệu của context đó, danh từ số nhiều | `Memberships`, `Documents` |
  | là một stream hoặc sink để caller ghi vào | vai trò mà nó đảm nhiệm | `ChatOutput`, `AskOutput`, `ChatStream` |

- **Tên method tuân theo mục 2.1**: `Memberships.MemberRole` (query, danh từ),
  `SearchIndex.RequestSync` (command, động từ), `ChatStream.Next` / `Close`.

### 2.4 Định danh Python (PEP 8)

| Loại | Phong cách | Ví dụ |
|---|---|---|
| module, package | `lower_snake` ngắn gọn | `answering`, `vectors` |
| hàm, method, biến | `lower_snake` | `chunk_sections`, `top_k` |
| class, dataclass, Protocol | `CapWords` | `Answerer`, `SyncResult` |
| exception | `CapWords` kết thúc bằng `Error` | `ParseError`, `InvalidQuestionError` |
| hằng số | `UPPER_SNAKE` ở cấp module | `MAX_CHARS`, `STREAM` |
| nội bộ trong module hoặc class | có dấu `_` ở đầu | `_validate`, `self._pool` |
| từ viết tắt trong `CapWords` | viết hoa toàn bộ | `APIError`, không phải `ApiError` |

Protocol (interface khai báo ở phía consumer trong Python) được đặt tên giống Go interface: theo
khả năng (`Embedder`, `ChatModel`) hoặc dữ liệu mà chúng cung cấp quyền truy cập (`DocumentSource`,
`ChunkIndex`). Những tên bị cố định bởi code sinh tự động (gRPC `Ping`, `Answer`) giữ nguyên cách
viết kèm `# noqa: N802`.

## 3. Cấu trúc mã nguồn

### 3.1 Bố cục và layering trong Go

- Bố cục tuân theo [ADR 0001](adr/0001-go-code-structure.md): mỗi service (`api/`, `gateway/`) có
  các bounded context dưới `<service>/internal/<context>/` với `domain/`, `app/`, `infra/`,
  `transport/`. Phần hạ tầng dùng chung giữa các service nằm ở `internal/platform/`; một package
  chỉ chuyển vào đó khi có service thứ hai cần đến.
- Chiều phụ thuộc hướng vào trong: `transport -> app -> domain <- infra`. `domain` không import bất
  kỳ layer nào khác. Các context giao tiếp với nhau thông qua `app` API của chúng, không bao giờ
  truy cập chéo bảng dữ liệu của nhau.
- Package `cmd/` của mỗi service là nơi duy nhất khởi tạo các concrete type và kết nối chúng lại
  với nhau.
- Thứ tự bên trong một file: package doc, imports, constants, các type kèm constructor và method
  của chúng, sau đó là các helper không export theo thứ tự xuất hiện lần đầu khi được dùng.
- Sử dụng SDK chính thức của provider khi có sẵn (Anthropic adapter của gateway); viết bằng
  `net/http` thuần cho các định dạng wire mở dùng chung bởi nhiều provider (như OpenAI).

### 3.2 Bố cục trong Python

- Áp dụng cùng mô hình layering như Go (`rag/src/rag/`): `domain/` (logic thuần và dataclasses),
  `app/` (use cases), `infra/` (Postgres, Redis, Qdrant, storage, gateway, định dạng file),
  `transport/` (gRPC). `app` khai báo những gì nó cần dưới dạng `typing.Protocol` và không bao giờ
  import `infra`; các entry point (`main.py`, `worker.py`) kết nối các concrete class vào, giống
  như `cmd/` trong Go.
- Các lỗi đi qua ranh giới giữa các layer (`ParseError`, `GatewayError` có thuộc tính `retryable`)
  nằm trong `domain`.
- Có type hint trên mọi chữ ký hàm; hàm nhỏ gọn; không dùng metaprogramming.

## 4. Doc comments

Mọi hàm và method đều phải có doc comment, dù có được export hay không. Đa số chỉ cần một dòng.

**Go** — một câu hoàn chỉnh bắt đầu bằng chính tên hàm/method (`doccheck` kiểm tra cả hai điều này):

```go
// RevokeInvitation marks an open invitation revoked, or returns domain.ErrNotFound.
func (r *Repository) RevokeInvitation(ctx context.Context, workspaceID, invitationID uuid.UUID, now time.Time) error {
```

- Query nói rõ nó trả về gì (`Members lists ...`, `IsFamilyRevoked reports whether ...`); command
  nói rõ nó thay đổi gì. Đề cập các lỗi mà caller phải xử lý.
- HTTP handler nêu rõ route của nó: `// list handles GET .../documents with optional filters.`
- Các method của interface được viết doc trên chính interface khi contract không tự hiển nhiên.
- Mọi package đều có một comment `// Package x ...` ở trong một file.

**Python** — docstring ở thể mệnh lệnh (PEP 257), dòng tóm tắt dưới 100 ký tự và kết thúc bằng dấu
chấm. Với docstring dài hơn, thêm một dòng trống rồi viết phần chi tiết (phong cách Google: chỉ
dùng `Args:`, `Returns:`, `Raises:` khi tên biến/tham số chưa đủ rõ):

```python
def chunk_sections(sections: list[Section], max_chars: int = MAX_CHARS) -> list[Chunk]:
    """Split sections into chunks of at most max_chars, overlapping by about overlap_chars."""
```

- Class có docstring nói rõ một instance biểu diễn điều gì; các tham số của `__init__` được mô tả ở
  đó.
- Mọi module và package đều bắt đầu bằng một docstring.
- Các hàm test được miễn: tên test đã tự nói rõ nó kiểm tra điều gì.

## 5. Lỗi, context và tài nguyên trong Go

- Error là giá trị: hãy return chúng, không bao giờ panic cho các lỗi nằm trong dự kiến.
- Wrap kèm ngữ cảnh bằng `%w`; thông điệp viết thường, không có dấu câu ở cuối, không bắt đầu bằng
  "failed to": `fmt.Errorf("accept invitation %s: %w", invitationID, err)`.
- So sánh bằng `errors.Is` / `errors.As`, không bao giờ dùng `==` trên lỗi đã wrap.
- Các lỗi domain là sentinel error trong `domain` (`ErrForbidden`, `ErrNotMember`); `transport` ánh
  xạ chúng sang HTTP status code tại một nơi duy nhất.
- Xử lý lỗi hoặc return nó; chỉ log đúng một lần tại ranh giới. Không bao giờ vừa log vừa return
  cùng một lỗi.
- `ctx context.Context` luôn là tham số đầu tiên của bất kỳ hàm nào thực hiện I/O hoặc có thể block.
- Mọi cặp `(ctx, cancel)` đều phải đi kèm `defer cancel()` ngay tại nơi tạo ra nó.
- Bất kỳ thành phần nào sở hữu goroutine, kết nối hoặc file đều phải có method `Close`, và nơi tạo
  ra nó phải chịu trách nhiệm gọi `Close`.
- Không bao giờ khởi chạy một goroutine mà không biết rõ cách nó dừng lại.

## 6. Truy cập dữ liệu

- SQL viết tay trong `infra/queries.sql` của từng context; sqlc sinh ra các lời gọi pgx có kiểu dữ
  liệu trong `infra/db` (ADR 0006). Không dùng ORM, không dùng query builder. Chạy `make sqlc` sau
  khi sửa query hoặc migration.
- Mọi query trên bảng thuộc tenant đều phải lọc theo `workspace_id`.
- Transaction phải tường minh và ngắn gọn; commit hoặc rollback trong cùng một hàm.
- Thay đổi schema chỉ được thực hiện thông qua goose migration; không bao giờ sửa một migration đã
  được push.

## 7. Những điều cần tránh

- Trạng thái khả biến toàn cục (global mutable state) và side effect trong `init()`.
- Reflection, các thủ thuật struct-tag phức tạp và các dependency-injection framework.
- Generics ở những nơi dùng kiểu cụ thể là đủ.
- Tham số boolean làm thay đổi hành vi (`Load(true)`); hãy dùng hai hàm riêng hoặc một options
  struct.

## 8. HTTP API

- Tên các field JSON dùng `snake_case`.
- Lỗi tuân theo một cấu trúc duy nhất: `{"error": {"code": "...", "message": "...", "request_id": "..."}}`.
  `code` ổn định cho client sử dụng; `message` không bao giờ chứa chi tiết nội bộ.
- Status codes: `400` đầu vào không hợp lệ, `401` chưa xác thực, `403` đã xác thực nhưng không có
  quyền trong một workspace mà người gọi là thành viên, `404` cho tài nguyên thuộc workspace mà
  người gọi không thấy được (không để lộ rằng nó tồn tại), `409` xung đột (conflict), `429` bị rate
  limit (kèm `Retry-After` tính bằng giây và thông báo cho biết cần đợi bao lâu), `502` lỗi từ hệ
  thống phía sau (downstream failure), `503` một dependency tạm thời không khả dụng.
- Không bao giờ log request body, query string, mật khẩu, token hay nội dung tài liệu.

## 9. Kiểm thử (Tests)

- Kiểm thử hành vi, không kiểm thử chi tiết cài đặt. Dùng table-driven test cho nhiều trường hợp
  tương tự nhau.
- Kiểm thử các nhánh lỗi (forbidden, not found, timeout, đầu vào không hợp lệ) kỹ lưỡng ngang với
  nhánh thành công (happy path).
- Fake là các struct nhỏ viết tay ngay trong file test; không dùng mocking framework.
- Integration test kết nối với Postgres thật; unit test không chạm tới mạng.
- Go: `TestThing` với các subtest `t.Run` đặt tên theo từng trường hợp; Python: `test_` + hành vi
  viết thành một câu (`test_stale_or_failed_index_is_rebuilt`).

## 10. Commits

- Tiêu đề ở thể mệnh lệnh, gắn phạm vi theo khu vực: `api: add workspace invitations`, `ci: ...`,
  `docs: ...`.
- Phần nội dung giải thích vì sao cần thay đổi này và thay đổi đã được kiểm chứng như thế nào.
