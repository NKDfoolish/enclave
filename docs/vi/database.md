# Mô hình dữ liệu (Data model)

Mọi nơi Enclave lưu trữ dữ liệu, ý nghĩa của từng bảng, cột và key, cùng với service sở hữu
chúng. Nên đọc tài liệu này song song với [các runtime flow](flows/README.md), nơi mô tả thời điểm mỗi dòng dữ liệu được
ghi xuống.

| Store | Lưu trữ | Source of truth cho |
|---|---|---|
| [Postgres](#postgres) | users, workspaces, documents, outbox, AI settings, LLM usage, trạng thái index, conversations | mọi thứ, bao gồm cả quyền truy cập |
| [Redis](#redis) | các phiên đăng nhập bị thu hồi, refresh token đã dùng, rate-limit buckets, ingestion stream | không lưu dữ liệu bền vững nào: mất Redis không khiến ai đăng nhập trái phép và không làm mất job nào |
| [Qdrant](#qdrant) | các chunk vector kèm bản sao workspace và visibility của document | không: có thể xây lại hoàn toàn từ Postgres + storage (flow 41) |
| [Object storage](#object-storage) | các file đã upload | nội dung byte của file |

## Postgres

Schema chỉ thay đổi thông qua goose migration trong [`migrations/`](../../migrations/)
(`make migrate-new name=...`); không bao giờ sửa một migration đã push. Code Go đọc và ghi qua
các query do sqlc sinh ra trong `infra/queries.sql` của từng context ([ADR 0006](adr/0006-sqlc-for-data-access.md)).
Mọi query trên các bảng thuộc về tenant đều lọc theo `workspace_id`.

Các quy ước áp dụng cho mọi bảng:

- ID dùng kiểu `uuid` (`gen_random_uuid()`), ngoại trừ các bảng log chỉ ghi thêm (append-only) gồm `outbox_jobs`, `llm_usage`,
  `conversation_messages` — các bảng này dùng `bigint GENERATED ALWAYS AS IDENTITY` vì thứ tự rất quan trọng
  và không có gì bên ngoài cơ sở dữ liệu tham chiếu tới chúng.
- Mốc thời gian dùng `timestamptz` theo UTC, mặc định `now()`.
- Các tập giá trị (enumeration) dùng `text` kèm `CHECK (... IN (...))` thay vì Postgres enum, để việc thêm giá trị mới
  chỉ là một migration đơn giản.
- Xóa một workspace sẽ xóa mọi thứ thuộc về nó (`ON DELETE CASCADE`). Xóa một user sẽ xóa
  các membership và conversation của họ, đồng thời đặt các cột "ai đã thực hiện" về NULL
  (`ON DELETE SET NULL`) để các bản ghi dùng chung vẫn được giữ lại.

### Quyền sở hữu từng bảng

Mỗi bảng chỉ có một writer duy nhất. Các service khác có thể đọc, nhưng không bao giờ ghi.

| Bảng | Ghi bởi | Cũng được đọc bởi | Migration |
|---|---|---|---|
| [users](#users) | Core API `identity` | Core API `workspace` (members, invitations) | 00002 |
| [workspaces](#workspaces) | Core API `workspace` | gateway (kiểm tra workspace có tồn tại không) | 00002 |
| [memberships](#memberships) | Core API `workspace` | mọi context của Core API, thông qua `workspace/app` | 00002 |
| [invitations](#invitations) | Core API `workspace` | — | 00002 |
| [documents](#documents) | Core API `document` | RAG worker, RAG server (kiểm tra lại quyền truy cập), `reindex.py` | 00003 |
| [outbox_jobs](#outbox_jobs) | Core API (mọi context, thông qua `platform/outbox`) | — | 00003 |
| [workspace_ai_settings](#workspace_ai_settings) | Core API `workspace` | gateway (mỗi lần gọi) | 00004 |
| [llm_usage](#llm_usage) | gateway | — (báo cáo, về sau) | 00004 |
| [document_index](#document_index) | RAG worker | Core API `document` (hiển thị tiến độ indexing) | 00005, 00006 |
| [conversations](#conversations) | Core API `chat` | — | 00005 |
| [conversation_messages](#conversation_messages) | Core API `chat` | — | 00005, 00006 |
| `goose_db_version` | goose | — | do goose tạo |

### Quan hệ giữa các bảng

```mermaid
erDiagram
    users ||--o{ memberships : "tham gia qua"
    workspaces ||--o{ memberships : "có"
    workspaces ||--o{ invitations : "có"
    users |o--o{ invitations : "invited_by"
    workspaces ||--o{ documents : "sở hữu"
    users |o--o{ documents : "uploaded_by"
    documents ||--o| document_index : "trạng thái index"
    workspaces ||--o| workspace_ai_settings : "AI policy"
    users |o--o{ workspace_ai_settings : "updated_by"
    workspaces ||--o{ llm_usage : "tính phí cho"
    workspaces ||--o{ conversations : "chứa"
    users ||--o{ conversations : "sở hữu"
    conversations ||--o{ conversation_messages : "có"

    users {
        uuid id PK
        citext email UK
        text display_name
        text password_hash
        timestamptz created_at
    }
    workspaces {
        uuid id PK
        text name
        timestamptz created_at
    }
    memberships {
        uuid workspace_id PK,FK
        uuid user_id PK,FK
        text role
        timestamptz created_at
    }
    invitations {
        uuid id PK
        uuid workspace_id FK
        citext email
        text role
        bytea token_hash UK
        uuid invited_by FK
        timestamptz expires_at
        timestamptz accepted_at
        timestamptz revoked_at
    }
    documents {
        uuid id PK
        uuid workspace_id FK
        text title
        text filename
        text content_type
        bigint size_bytes
        bytea sha256
        text storage_key UK
        text visibility
        text status
        uuid uploaded_by FK
    }
    document_index {
        uuid document_id PK,FK
        text status
        text embedding_model
        bytea content_sha256
        text indexed_title
        int chunk_count
    }
    outbox_jobs {
        bigint id PK
        text kind
        jsonb payload
        int attempts
        timestamptz run_after
        timestamptz locked_until
        uuid lease_token
        timestamptz dead_at
    }
    workspace_ai_settings {
        uuid workspace_id PK,FK
        text_array external_providers
        uuid updated_by FK
    }
    llm_usage {
        bigint id PK
        uuid workspace_id FK
        text kind
        text model_alias
        text provider
        int attempt
        text status
        bigint cost_microusd
    }
    conversations {
        uuid id PK
        uuid workspace_id FK
        uuid user_id FK
        text title
        timestamptz updated_at
    }
    conversation_messages {
        bigint id PK
        uuid conversation_id FK
        text role
        text content
        jsonb citations
        boolean grounded
        uuid_array source_document_ids
    }
```

`outbox_jobs` không có foreign key: payload của một job có thể trỏ đến một document đã bị xóa
(đó chính là mục đích của `document.delete_object`).

---

### users

Người dùng có thể đăng nhập. Chỉ lưu danh tính (identity): quyền hạn của user nằm trong [memberships](#memberships).
Queries: `api/internal/identity/infra/queries.sql`. Flows: 5, 6.

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | uuid | không | `gen_random_uuid()` | Primary key; là claim `sub` trong các JWT của user. |
| `email` | citext | không | | Tên đăng nhập. `citext` so sánh không phân biệt hoa/thường, nên `A@x.com` và `a@x.com` là cùng một tài khoản. Lưu ở dạng chuẩn hóa (đã trim). Unique. |
| `display_name` | text | không | | Tên hiển thị với các thành viên khác. 1–100 ký tự (`CHECK`). |
| `password_hash` | text | không | | Hash argon2id theo định dạng PHC (`$argon2id$v=19$m=...,t=...,p=...$salt$hash`): các tham số và salt đi kèm với hash, nên có thể thay đổi về sau. Bản thân mật khẩu không bao giờ được lưu hay ghi log. |
| `created_at` | timestamptz | không | `now()` | Thời điểm đăng ký tài khoản. |

Ràng buộc: `UNIQUE (email)` — đăng ký lần thứ hai sẽ nhận `409 email_taken`.

### workspaces

Là tenant. Mọi document, conversation, AI setting và lệnh gọi model đều thuộc về một workspace.
Queries: `api/internal/workspace/infra/queries.sql`. Flows: 11, 12.

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | uuid | không | `gen_random_uuid()` | Primary key; là `{workspaceID}` trong mọi URL `/v1/workspaces/...` và header `X-Enclave-Workspace-ID` gửi tới gateway. |
| `name` | text | không | | Hiển thị trên UI. 1–100 ký tự. Không bắt buộc unique: hai công ty có thể trùng tên. |
| `created_at` | timestamptz | không | `now()` | |

Một workspace luôn được tạo đồng thời với membership `admin` đầu tiên của nó trong cùng một transaction.

### memberships

Ai thuộc workspace nào, với role gì. Được đọc trên **mọi** request đã xác thực
(flow 8), vì vậy thay đổi có hiệu lực ngay ở request tiếp theo.

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `workspace_id` | uuid | không | | FK → `workspaces`, cascade. |
| `user_id` | uuid | không | | FK → `users`, cascade. |
| `role` | text | không | | `admin` (quản lý thành viên và AI settings), `staff` (quản lý document), `client` (đọc document được chia sẻ, đặt câu hỏi). Xem bảng phân quyền trong [workspaces flows](flows/workspaces.md) và [documents flows](flows/documents.md). |
| `created_at` | timestamptz | không | `now()` | Thời điểm user tham gia; hiển thị là "joined" trong danh sách thành viên. |

Ràng buộc và index:

- `PRIMARY KEY (workspace_id, user_id)` — mỗi user có một role duy nhất trong mỗi workspace; đồng thời phục vụ truy vấn "các thành viên của
  workspace này".
- `memberships_user_id_idx (user_id)` — phục vụ truy vấn "user này thuộc những workspace nào?" (flow 12).
- Ứng dụng đảm bảo luôn có ít nhất một admin trong mỗi workspace (`CheckAdminRemains`, flow 17); dòng
  workspace được khóa `FOR UPDATE` trong lúc kiểm tra, để hai thao tác hạ quyền đồng thời không thể cùng vượt qua.

### invitations

Lời mời tham gia một workspace với một role cụ thể, gửi tới một địa chỉ email. Flows: 14, 15, 16.

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | uuid | không | `gen_random_uuid()` | Primary key; dùng để thu hồi (revoke). |
| `workspace_id` | uuid | không | | FK → `workspaces`, cascade. |
| `email` | citext | không | | Người được phép chấp nhận: user chấp nhận phải đang đăng nhập bằng địa chỉ email này (nếu không sẽ trả về 403). |
| `role` | text | không | | Role được cấp khi chấp nhận: `admin`, `staff` hoặc `client`. |
| `token_hash` | bytea | không | | SHA-256 của token ngẫu nhiên 128-bit nằm trong link mời. Bản thân token chỉ trả về một lần cho admin và không bao giờ được lưu, nên nếu cơ sở dữ liệu bị rò rỉ cũng không lộ các link dùng được. Unique. |
| `invited_by` | uuid | có | | FK → `users`, đặt về NULL nếu tài khoản admin đó bị xóa. |
| `created_at` | timestamptz | không | `now()` | |
| `expires_at` | timestamptz | không | | `created_at` + 7 ngày. |
| `accepted_at` | timestamptz | có | | Được ghi một lần duy nhất bởi transaction chấp nhận (`WHERE` vẫn đang mở, nên hai lần chấp nhận đồng thời không thể cùng thành công). |
| `revoked_at` | timestamptz | có | | Được ghi khi một admin thu hồi lời mời. |

Một invitation đang ở trạng thái **mở (open)** khi `accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now()`.

Index:

- `UNIQUE (token_hash)` — tra cứu khi chấp nhận lời mời.
- `invitations_open_email_idx UNIQUE (workspace_id, email) WHERE accepted_at IS NULL AND revoked_at IS NULL`
  — tối đa một lời mời đang chờ cho mỗi cặp email + workspace (`409 invitation_pending`). Các lời mời đã hết hạn
  vẫn bị tính vào index này, nên khi tạo lời mời mới hệ thống sẽ đóng các lời mời đã hết hạn trước trong cùng transaction.

### documents

Một file trong thư viện của workspace: metadata lưu tại đây, nội dung byte lưu trong [object storage](#object-storage).
Queries: `api/internal/document/infra/queries.sql`. Flows: 19–26. Sơ đồ trạng thái:
[documents flows](flows/documents.md).

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | uuid | không | | Primary key, do API sinh ra **trước** khi insert, vì storage key được tạo từ ID này. |
| `workspace_id` | uuid | không | | FK → `workspaces`, cascade. |
| `title` | text | không | | Tên hiển thị, có thể chỉnh sửa (flow 24). 1–200 ký tự. Cũng được embed cùng với mỗi chunk, nên đổi tên sẽ kích hoạt re-index document. |
| `filename` | text | không | | Tên file được upload, đã làm sạch (chỉ giữ phần tử cuối của đường dẫn, loại bỏ ký tự điều khiển). Chỉ dùng để hiển thị và cho header `Content-Disposition` khi tải xuống; không bao giờ là một phần của đường dẫn storage. 1–255 ký tự. |
| `content_type` | text | không | | `application/pdf`, `text/markdown` hoặc kiểu MIME của DOCX. Xác định từ phần mở rộng khi upload, sau đó được kiểm chứng lại từ nội dung byte qua bước kiểm tra nội dung (flow 20). |
| `size_bytes` | bigint | không | | Dung lượng mà trình duyệt khai báo. Presigned PUT ép buộc đúng kích thước này, và bước kiểm tra nội dung sẽ đối chiếu lại kích thước thực tế đã lưu. `> 0`. |
| `sha256` | bytea | có | | SHA-256 của các byte đã lưu, được ghi khi document chuyển sang `ready`. RAG worker so sánh giá trị này với `document_index.content_sha256` để bỏ qua các file không thay đổi. |
| `storage_key` | text | không | | Object key trong bucket: `workspaces/{workspace_id}/documents/{id}`. Chỉ tạo từ các ID nên không có input nào của người dùng lọt vào đường dẫn. Unique. |
| `visibility` | text | không | `'internal'` | `internal`: chỉ admin và staff. `client_common`: cho phép cả client. Document mới mặc định là internal; chia sẻ là một hành động tường minh. |
| `status` | text | không | `'uploading'` | `uploading` → `processing` → `ready` hoặc `failed` (xem sơ đồ trạng thái). Chỉ các document `ready` mới có thể tải xuống, tìm kiếm hoặc trích dẫn. |
| `failure_reason` | text | có | | Lý do bước kiểm tra nội dung thất bại, hiển thị trên UI. Là NULL trừ khi `status = 'failed'`. |
| `uploaded_by` | uuid | có | | FK → `users`, đặt về NULL nếu tài khoản đó bị xóa. |
| `created_at` | timestamptz | không | `now()` | Khóa sắp xếp của thư viện (mới nhất trước). |
| `updated_at` | timestamptz | không | `now()` | Lần thay đổi gần nhất của title, visibility hoặc status. |

Index:

- `UNIQUE (storage_key)`.
- `documents_workspace_page_idx (workspace_id, created_at DESC, id DESC)` — phục vụ keyset pagination
  (flow 21): `WHERE (created_at, id) < cursor ORDER BY created_at DESC, id DESC` đọc index theo đúng
  thứ tự, và `id` phân định thứ tự giữa các dòng tạo trong cùng một microsecond.
- `documents_uploading_idx (created_at) WHERE status = 'uploading'` — partial index cho tác vụ
  quét các upload bị bỏ dở (flow 26); nó chỉ chứa số ít các dòng đang ở trạng thái uploading.

### outbox_jobs

Công việc cần thực hiện sau khi một transaction commit, được ghi ngay trong chính transaction đó (transactional outbox,
flow 27). Code: `internal/platform/outbox/outbox.go` (SQL viết tay, không dùng sqlc). Các loại job và
payload: [outbox flows](flows/outbox.md).

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | bigint | không | identity | Primary key; tăng dần, nên truy vấn "cũ nhất trước" rất rẻ. |
| `kind` | text | không | | Handler nào sẽ chạy job, ví dụ `document.validate_upload`. Một worker chỉ nhận (claim) các kind mà nó có handler tương ứng. |
| `payload` | jsonb | không | | Đầu vào của handler, ví dụ `{"document_id": "..."}` hoặc `{"storage_key": "..."}`. Chỉ chứa ID, không bao giờ chứa văn bản document. |
| `attempts` | integer | không | `0` | Tăng lên sau mỗi lần claim. Sau 10 lần thất bại, job bị đánh dấu dead. |
| `run_after` | timestamptz | không | `now()` | Không chạy trước thời điểm này. Đặt bằng now + backoff (2^attempts giây kèm jitter, tối đa 1 giờ) sau mỗi lần lỗi. |
| `locked_until` | timestamptz | có | | Hạn lease: một job đã được claim thuộc về worker đó cho đến mốc này (now + 5 phút, gia hạn mỗi 100 giây). Lease hết hạn nghĩa là worker đã chết; worker khác có thể claim job này. |
| `lease_token` | uuid | có | | Token ngẫu nhiên được ghi khi claim. Mọi câu lệnh kết thúc job đều có `WHERE id AND lease_token = $token`, nên một worker đã mất lease sẽ không làm thay đổi gì (fencing). |
| `last_error` | text | có | | Lỗi gần nhất của handler, phục vụ người điều tra sự cố. |
| `dead_at` | timestamptz | có | | Được ghi sau 10 lần thử thất bại: job ngừng retry và chờ con người xử lý. |
| `created_at` | timestamptz | không | `now()` | Thời điểm thay đổi tạo ra job này được commit. |

Job chạy xong sẽ bị **xóa**, do đó bảng chỉ chứa các job đang chờ, đang chạy và đã dead.

Index: `outbox_jobs_due_idx (run_after) WHERE dead_at IS NULL` — phục vụ query claim lấy "job đến hạn cũ nhất",
bỏ qua các job đã dead.

### workspace_ai_settings

Quy định những **external** AI provider nào (host bên ngoài Enclave) được phép nhận nội dung của workspace.
Thuộc sở hữu của Core API (admin chỉnh sửa, flow 18); gateway đọc bảng này ở mọi lệnh gọi (flow 29).
Queries: `api/internal/workspace/infra/queries.sql`, `gateway/internal/llm/infra/queries.sql`.

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `workspace_id` | uuid | không | | Primary key và FK → `workspaces`, cascade. Mỗi workspace tối đa một dòng. |
| `external_providers` | text[] | không | `'{}'` | Tên các provider từ gateway catalog có `"external": true`, ví dụ `{nvidia}`. Đã sắp xếp, không trùng lặp. Các local provider (Ollama) luôn được phép và không bao giờ liệt kê ở đây. |
| `updated_by` | uuid | có | | FK → `users`: admin lưu cấu hình lần cuối; NULL nếu tài khoản đó đã bị xóa. |
| `updated_at` | timestamptz | không | `now()` | |

Không có dòng nào đồng nghĩa với mặc định: không cho phép external provider nào. Thao tác lưu là một upsert
(`INSERT ... ON CONFLICT (workspace_id) DO UPDATE`).

### llm_usage

Mỗi dòng tương ứng với một **lần gọi provider** của gateway, bao gồm cả các lần thất bại và fallback, để có thể
đo lường chi phí và độ tin cậy theo từng workspace. Chỉ do gateway ghi (flows 29–34).

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | bigint | không | identity | Primary key. |
| `workspace_id` | uuid | không | | FK → `workspaces`, cascade. Workspace bị tính phí. |
| `caller` | text | không | | Tên của service token được dùng, lấy từ `GATEWAY_SERVICE_TOKENS` (`name=token`): `rag` cho RAG server và worker, `dev` cho các công cụ local như eval judge. |
| `request_id` | text | không | | Request ID của caller, dùng để đối chiếu với log. Hai dòng sẽ có cùng giá trị này khi gateway thực hiện fallback. |
| `kind` | text | không | | `chat` hoặc `embedding`. |
| `model_alias` | text | không | | Alias mà caller yêu cầu, ví dụ `chat-fast`. |
| `provider` | text | không | | Provider thực sự được gọi, ví dụ `ollama`, `nvidia`. |
| `provider_model` | text | không | | Tên model riêng của provider, ví dụ `llama3.2:3b`. |
| `attempt` | integer | không | | 1 cho route đầu tiên được thử, 2 cho fallback thứ nhất, ... `>= 1`. |
| `status` | text | không | | `ok` (trả lời đầy đủ), `failed` (lỗi trước khi có output; gateway có thể fallback), `interrupted` (lỗi sau khi đã bắt đầu trả output), `cancelled` (caller ngắt kết nối). |
| `error_code` | text | có | | Mã lỗi ổn định khi không phải `ok`: `first_token_timeout`, `request_timeout`, `cancelled`, `provider_unreachable`, `provider_status_{code}` (ví dụ `provider_status_503`) hoặc `error` (`app/attempt.go`). |
| `input_tokens` | integer | không | `0` | Số prompt token theo báo cáo của provider. |
| `output_tokens` | integer | không | `0` | Số completion token. |
| `tokens_estimated` | boolean | không | `false` | True khi provider không trả về thông số usage (stream bị cắt ngang) và gateway phải ước lượng từ văn bản. |
| `cost_microusd` | bigint | không | `0` | Chi phí tính bằng phần triệu đô la Mỹ, dựa trên đơn giá theo triệu token trong catalog, giúp phép cộng luôn giữ dạng số nguyên chính xác. Các local model có chi phí bằng 0. |
| `latency_ms` | integer | không | | Tổng thời gian thực hiện cuộc gọi. |
| `first_token_ms` | integer | có | | Thời gian chờ tới token đầu tiên; NULL nếu không có token nào trả về. |
| `created_at` | timestamptz | không | `now()` | |

Index: `llm_usage_workspace_time_idx (workspace_id, created_at DESC)` — phục vụ truy vấn "mức sử dụng của workspace này
theo thời gian".

### document_index

Trạng thái search index của từng document, được RAG worker ghi sau mỗi lần sync (flow 39) và
được Core API đọc để hiển thị `index_status` (`LEFT JOIN` trong các query document).

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `document_id` | uuid | không | | Primary key và FK → `documents`, cascade: xóa document sẽ xóa luôn dòng này. |
| `status` | text | không | | `indexed` (các chunk đã nằm trong Qdrant) hoặc `failed` (lỗi vĩnh viễn, ví dụ file PDF dạng scan không có text). |
| `embedding_model` | text | không | | Alias trên gateway đã tạo ra các vector, ví dụ `embed-local`. Nếu model đang cấu hình khác đi, document phải được embed lại: vector của hai model khác nhau không thể so sánh được. |
| `content_sha256` | bytea | có | | Giá trị `documents.sha256` của file đã được index. |
| `indexed_title` | text | có | | Tiêu đề đã được embed cùng các chunk (thêm ở migration 00006). Khi file, model và tiêu đề đều giữ nguyên, một lần sync chỉ cần cập nhật payload visibility. |
| `chunk_count` | integer | không | `0` | Số lượng chunk đã ghi; dùng để xóa các chunk dư thừa khi phiên bản mới ngắn hơn. |
| `error` | text | có | | Lý do indexing thất bại, hiển thị trên UI. |
| `updated_at` | timestamptz | không | `now()` | |

Cách API đọc bảng này: một document ở trạng thái `ready` nhưng **không có dòng nào** trong bảng sẽ mang trạng thái `pending` (chưa index xong);
một document không ở trạng thái `ready` sẽ không có trạng thái index.

### conversations

Một luồng hỏi đáp (Q&A) riêng tư của một user trong một workspace (flow 42). Queries:
`api/internal/chat/infra/queries.sql`.

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | uuid | không | `gen_random_uuid()` | Primary key. |
| `workspace_id` | uuid | không | | FK → `workspaces`, cascade. |
| `user_id` | uuid | không | | FK → `users`, cascade. User duy nhất được phép xem; mọi query đều lọc theo cột này. |
| `title` | text | không | `''` | Đặt từ câu hỏi đầu tiên (`TitleFrom`), sau đó giữ nguyên. Tối đa 200 ký tự. |
| `created_at` | timestamptz | không | `now()` | |
| `updated_at` | timestamptz | không | `now()` | Được cập nhật ở mỗi câu hỏi mới; danh sách conversation sắp xếp theo cột này. |

Index: `conversations_owner_idx (workspace_id, user_id, updated_at DESC)` — phục vụ truy vấn "các conversation của tôi trong
workspace này, gần nhất trước".

### conversation_messages

Các câu hỏi và câu trả lời trong một conversation, theo đúng thứ tự (flows 43–46).

| Cột | Kiểu | Null | Mặc định | Ý nghĩa |
|---|---|---|---|---|
| `id` | bigint | không | identity | Primary key; đồng thời là thứ tự của các tin nhắn. |
| `conversation_id` | uuid | không | | FK → `conversations`, cascade. |
| `role` | text | không | | `user` (câu hỏi) hoặc `assistant` (câu trả lời). |
| `content` | text | không | | Nội dung câu hỏi, hoặc toàn bộ văn bản câu trả lời. Một câu trả lời chỉ được lưu sau khi đã sinh xong hoàn toàn. |
| `citations` | jsonb | không | `'[]'` | Các nguồn mà câu trả lời trích dẫn: `[{number, document_id, title, page, section, snippet}]`. `number` khớp với các dấu `[1]` trong nội dung. |
| `grounded` | boolean | không | `false` | True khi câu trả lời trích dẫn ít nhất một nguồn; false đối với trường hợp "không đủ thông tin". |
| `source_document_ids` | uuid[] | có | | Mọi document mà ngữ cảnh của model phụ thuộc vào khi sinh câu trả lời: các nguồn được retrieve cộng thêm các document phía sau lịch sử hội thoại đã truyền vào (thêm ở migration 00006). Nếu người đọc không còn quyền đọc bất kỳ document nào trong số đó, câu trả lời sẽ bị ẩn. Một câu trả lời không trích dẫn nguồn nào sẽ lưu `{}`. Giá trị NULL trên một câu trả lời đánh dấu bản ghi được lưu từ trước khi cột này tồn tại; nó sẽ bị ẩn để đảm bảo an toàn, vì không thể tái dựng lại ngữ cảnh của nó. Các câu hỏi luôn lưu NULL và không bao giờ bị ẩn. |
| `created_at` | timestamptz | không | `now()` | |

Index: `conversation_messages_conversation_idx (conversation_id, id)` — tải một conversation theo đúng thứ tự.

### Migrations

| File | Bổ sung |
|---|---|
| `00001_init.sql` | extension `citext` |
| `00002_identity_and_workspaces.sql` | `users`, `workspaces`, `memberships`, `invitations` |
| `00003_documents_and_outbox.sql` | `documents`, `outbox_jobs` |
| `00004_ai_settings_and_llm_usage.sql` | `workspace_ai_settings`, `llm_usage` |
| `00005_search_index_and_conversations.sql` | `document_index`, `conversations`, `conversation_messages` |
| `00006_rag_provenance_and_backfill.sql` | `conversation_messages.source_document_ids`, `document_index.indexed_title`; đưa một job `document.sync_search_index` vào hàng đợi cho mọi document đang ở trạng thái ready (data migration) |

---

## Redis

Chỉ lưu trạng thái ngắn hạn; không có key nào là bản sao duy nhất của bất kỳ dữ liệu quan trọng nào. Các flow sử dụng từng
key đều được liên kết bên dưới.

| Key | Kiểu | Giá trị | TTL | Ghi bởi | Mục đích |
|---|---|---|---|---|---|
| `auth:revoked-family:{fid}` | string | `"1"` | 7 ngày (vòng đời của refresh token) | Core API `identity` | Chuỗi đăng nhập (login family) `fid` đã đăng xuất hoặc bị đánh cắp: mọi access token và refresh token mang `fid` này đều bị từ chối (flows 8–10). Redis sập → request fail closed (500). |
| `auth:used-refresh:{jti}` | string | Unix ms của lần sử dụng đầu tiên | thời gian sống còn lại của refresh token đó | Core API `identity` | Phát hiện tái sử dụng refresh token bằng `SET NX GET`: lần dùng thứ hai trong vòng 10 giây được xem là race giữa các tab (409); muộn hơn thì xem là bản sao bị đánh cắp (flow 9). |
| `gateway:ratelimit:{workspace_id}` | hash | `tokens` (float), `at` (Redis ms) | cho đến khi nạp đầy lại, sau đó về trạng thái mặc định | gateway Lua script | Token bucket, sức chứa 20, nạp lại 1/giây, theo từng workspace (flow 36). |
| `rag:ingest` | stream | các entry `{document_id}` | các entry bị `XDEL` sau khi xử lý xong | Core API outbox worker (`XADD`), RAG worker (`XACK`/`XDEL`) | Danh sách document cần đồng bộ vào index (flows 38–40). Consumer group `indexers`, khởi tạo tại offset 0 để các entry có trước đó cũng được xử lý. |
| `rag:ingest:dead` | stream | `{document_id, message_id, error}` | `MAXLEN ~100000` | RAG worker | Các message đã thất bại 5 lần delivery, giữ lại để con người kiểm tra (flow 40). |

## Qdrant

Chỉ do RAG worker ghi (flow 39), được RAG server tìm kiếm (flow 45). Code:
`rag/src/rag/infra/vectors.py`.

- **Mỗi embedding model một collection riêng**: `chunks_{alias}`, ví dụ `chunks_embed-local`. Vector của
  hai model khác nhau không thể so sánh với nhau, nên khi đổi `RAG_EMBEDDING_MODEL` hệ thống sẽ ghi vào một collection mới
  (flow 41). Kích thước vector được lấy từ batch đầu tiên (768 với `nomic-embed-text`); một
  collection đã tồn tại nhưng khác kích thước sẽ báo lỗi. Độ đo khoảng cách (distance): cosine.
- **Mỗi chunk một point.** Point ID = `uuid5(namespace, "{document_id}:{chunk_index}")`, nhờ vậy
  re-index sẽ ghi đè point cũ thay vì tạo bản trùng lặp.

| Trường payload | Đánh index | Ý nghĩa |
|---|---|---|
| `workspace_id` | keyword | Bản sao của `documents.workspace_id`; mọi lệnh tìm kiếm đều lọc theo trường này. |
| `document_id` | keyword | Bản sao của `documents.id`; dùng để xóa hoặc cập nhật các point của một document. |
| `visibility` | keyword | Bản sao của `documents.visibility`; lệnh tìm kiếm lọc theo các mức visibility mà caller được phép xem. Được cập nhật trực tiếp (in place) khi chia sẻ/hủy chia sẻ. |
| `chunk_index` | integer | Vị trí của chunk trong document (bắt đầu từ 0); xóa các point có `chunk_index >= số lượng mới` sẽ dọn sạch phần dư thừa. |
| `text` | không | Nội dung văn bản của chunk (≤ 1200 ký tự, overlap 200), trả về làm đoạn trích (passage). |
| `page` | không | Số trang PDF (bắt đầu từ 1), bằng 0 khi không áp dụng. |
| `heading` | không | Tiêu đề mục (section heading) từ DOCX/Markdown, hiển thị làm phần section của citation. |

Các bản sao trong payload chỉ là **bộ lọc sơ bộ (pre-filter)**: sau mỗi lần tìm kiếm, RAG server luôn kiểm tra lại các
document tìm được trong Postgres (`status = 'ready'`, visibility hợp lệ) và loại bỏ phần còn lại (flow 45).

## Object storage

RustFS ở local, Amazon S3 trên AWS ([ADR 0003](adr/0003-document-storage.md)). Một private bucket duy nhất
(`OBJECTSTORE_BUCKET`).

| Key | Nội dung | Ghi bởi | Đọc bởi | Xóa bởi |
|---|---|---|---|---|
| `workspaces/{workspace_id}/documents/{document_id}` | File đã upload, từng byte một | trình duyệt, thông qua presigned PUT (15 phút, đúng kích thước và định dạng) | bước kiểm tra nội dung (flow 20), RAG worker (flow 39), trình duyệt thông qua presigned GET (60 giây) | outbox job `document.delete_object` (flows 20, 25, 26) |

Key chỉ được xây dựng từ các ID (`document/domain.StorageKey`), và được lưu trong
`documents.storage_key`. Bucket chỉ cho phép CORS từ origin của ứng dụng.
