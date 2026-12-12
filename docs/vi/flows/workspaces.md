# Các luồng Workspace (thành viên, lời mời, cài đặt AI)

Workspace chính là tenant: mọi tài liệu, cuộc hội thoại và lệnh gọi model đều thuộc về một workspace. Vai trò (`admin`, `staff`, `client`) gắn với membership chứ không gắn trực tiếp với user, và được đọc từ Postgres trên mỗi request (luồng 8). Các bảng liên quan: [workspaces](../database.md#workspaces), [memberships](../database.md#memberships), [invitations](../database.md#invitations), [workspace_ai_settings](../database.md#workspace_ai_settings). Danh mục tất cả các luồng: [README.md](README.md).

| Hành động | admin | staff | client |
|---|---|---|---|
| Mở workspace | có | có | có |
| Liệt kê thành viên | có | có | 403 |
| Mời, liệt kê hoặc thu hồi lời mời, đổi vai trò, xoá thành viên | có | 403 | 403 |
| Xem cài đặt AI | có | có | 403 |
| Thay đổi cài đặt AI | có | 403 | 403 |

Người gọi không phải là thành viên sẽ nhận 404 cho mọi hành động, để người ngoài không thể biết workspace có tồn tại hay không. Quy tắc phân quyền: `workspace/domain/domain.go` (các phương thức `Can*` trên `Role`).

- [11. Tạo workspace](#11-tạo-workspace)
- [12. Liệt kê và mở workspace](#12-liệt-kê-và-mở-workspace)
- [13. Liệt kê thành viên](#13-liệt-kê-thành-viên)
- [14. Mời thành viên](#14-mời-thành-viên)
- [15. Liệt kê và thu hồi lời mời](#15-liệt-kê-và-thu-hồi-lời-mời)
- [16. Chấp nhận lời mời](#16-chấp-nhận-lời-mời)
- [17. Đổi vai trò hoặc xoá thành viên](#17-đổi-vai-trò-hoặc-xoá-thành-viên)
- [18. Xem và thay đổi cài đặt AI](#18-xem-và-thay-đổi-cài-đặt-ai)

---

### 11. Tạo workspace

`workspace/app/service.go` (`CreateWorkspace`), `workspace/infra/postgres.go`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: POST /v1/workspaces {name}
    API->>API: cắt khoảng trắng thừa ở name, kiểm tra dài 1–100 ký tự (nếu sai trả 400 invalid_input)
    API->>PG: BEGIN
    API->>PG: INSERT workspaces
    API->>PG: INSERT memberships (người gọi, role admin)
    API->>PG: COMMIT — một workspace không bao giờ tồn tại mà không có admin
    API-->>B: 201 {id, name, role: admin}
```

### 12. Liệt kê và mở workspace

`workspace/app/service.go` (`ListWorkspaces`, `GetWorkspace`). Cả hai đều đọc thông qua bảng `memberships`, vì vậy user chỉ thấy các workspace mình thuộc về kèm vai trò tương ứng của chính họ.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET /v1/workspaces
    API->>PG: SELECT w.*, m.role FROM memberships m JOIN workspaces w WHERE m.user_id = caller ORDER BY name
    API-->>B: 200 {workspaces: [{id, name, role, created_at}]}
    B->>API: GET /v1/workspaces/{ws}
    API->>PG: cùng phép join WHERE m.workspace_id = ws AND m.user_id = caller
    alt không có dòng nào (không phải thành viên, hoặc không có workspace này)
        API-->>B: 404 not_found
    else
        API-->>B: 200 {id, name, role, created_at}
    end
```

### 13. Liệt kê thành viên

`workspace/app/service.go` (`ListMembers`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET /v1/workspaces/{ws}/members
    API->>PG: vai trò của người gọi
    alt không phải thành viên
        API-->>B: 404
    else client
        API-->>B: 403 — client không được thấy những ai khác đang ở trong workspace
    else admin hoặc staff
        API->>PG: SELECT u.id, u.email, u.display_name, m.role, m.created_at FROM memberships JOIN users
        API-->>B: 200 {members: [...]}
    end
```

### 14. Mời thành viên

`workspace/app/service.go` (`Invite`), `internal/platform/securetoken`.

```mermaid
sequenceDiagram
    autonumber
    participant A as Browser của admin
    participant API as Core API
    participant PG as Postgres

    A->>API: POST /v1/workspaces/{ws}/invitations {email, role}
    API->>PG: vai trò của người gọi — bắt buộc là admin (staff/client 403, người ngoài 404)
    API->>API: kiểm tra hợp lệ email và role
    API->>PG: email này đã là thành viên chưa?
    alt đã là thành viên
        API-->>A: 409 already_member
    end
    API->>API: sinh token ngẫu nhiên 128-bit, chỉ lưu SHA-256(token)
    API->>PG: BEGIN, đóng các lời mời đang mở nhưng đã hết hạn của email này
    API->>PG: INSERT invitations (token_hash, hết hạn sau 7 ngày), COMMIT
    alt đã có lời mời đang mở (partial unique index)
        API-->>A: 409 invitation_pending
    else
        API-->>A: 201 {invitation, token, accept_url: "/#accept=TOKEN"}
    end
    Note over A: Admin chia sẻ đường dẫn này. Token nằm sau dấu "#", nên trình duyệt không bao giờ gửi nó tới log của bất kỳ server nào.
```

### 15. Liệt kê và thu hồi lời mời

`workspace/app/service.go` (`ListInvitations`, `RevokeInvitation`). Chỉ dành cho admin. Thao tác thu hồi giữ lại dòng dữ liệu (cập nhật `revoked_at`) làm lịch sử; partial unique index khi đó sẽ cho phép tạo lời mời mới cho cùng email.

```mermaid
sequenceDiagram
    autonumber
    participant A as Browser của admin
    participant API as Core API
    participant PG as Postgres

    A->>API: GET /v1/workspaces/{ws}/invitations
    API->>PG: người gọi bắt buộc là admin
    API->>PG: SELECT ... WHERE workspace_id AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now
    API-->>A: 200 {invitations: [...]} — không bao giờ trả token vì hệ thống không lưu token gốc
    A->>API: DELETE /v1/workspaces/{ws}/invitations/{inv}
    API->>PG: người gọi bắt buộc là admin
    API->>PG: UPDATE invitations SET revoked_at = now WHERE workspace_id AND id AND còn đang mở
    alt 0 dòng bị ảnh hưởng (không tồn tại, khác workspace, đã chấp nhận hoặc đã thu hồi)
        API-->>A: 404 not_found
    else
        API-->>A: 204 — đường dẫn mời mất hiệu lực ngay lập tức (luồng 16 kiểm tra revoked_at)
    end
```

### 16. Chấp nhận lời mời

`web/static/app.js` (`readInviteToken`), `workspace/app/service.go` (`AcceptInvitation`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser của người được mời
    participant API as Core API
    participant PG as Postgres

    B->>B: mở /#accept=TOKEN — đọc token rồi xoá khỏi thanh địa chỉ
    B->>API: đăng nhập hoặc đăng ký (luồng 5 và 6) bằng đúng email được mời
    B->>API: POST /v1/invitations/accept {token}
    API->>PG: SELECT invitation theo SHA-256(token)
    alt không tìm thấy, hết hạn, đã thu hồi hoặc đã chấp nhận
        API-->>B: 404 invitation_invalid
    else email đang đăng nhập khác email được mời
        API-->>B: 403 invitation_email_mismatch
    else
        API->>PG: BEGIN
        API->>PG: UPDATE invitations SET accepted_at WHERE id AND còn đang mở RETURNING workspace, role
        Note right of PG: Trong hai lần chấp nhận đồng thời, chỉ một lần khớp điều kiện "còn đang mở".
        API->>PG: INSERT memberships (user, role)
        API->>PG: COMMIT
        API-->>B: 200 {workspace, role}
    end
```

### 17. Đổi vai trò hoặc xoá thành viên

`workspace/infra/postgres.go` (`ChangeRole`, `RemoveMember`, `lockMember`),
`workspace/domain/domain.go` (`CheckAdminRemains`).

```mermaid
sequenceDiagram
    autonumber
    participant A as Browser của admin
    participant API as Core API
    participant PG as Postgres

    A->>API: PATCH /v1/workspaces/{ws}/members/{user} {role} (hoặc DELETE)
    API->>PG: người gọi bắt buộc là admin
    API->>PG: BEGIN
    API->>PG: SELECT workspace FOR UPDATE — tuần tự hoá các thay đổi vai trò trong workspace này
    API->>PG: vai trò hiện tại của thành viên mục tiêu, tổng số admin
    alt thành viên mục tiêu không thuộc workspace
        API->>PG: ROLLBACK
        API-->>A: 404 not_found
    end
    API->>API: domain.CheckAdminRemains
    alt sẽ khiến workspace không còn admin nào
        API->>PG: ROLLBACK
        API-->>A: 409 last_admin
    else
        API->>PG: UPDATE / DELETE membership, COMMIT
        API-->>A: 204
    end
    Note over API,PG: Vai trò được đọc trên mọi request, nên thay đổi áp dụng ngay từ request kế tiếp của người đó, kể cả khi token vẫn còn hạn. Các câu trả lời trước đó mà người này không còn quyền đọc sẽ bị ẩn (luồng 46).
```

### 18. Xem và thay đổi cài đặt AI

`api/internal/workspace/{domain,app,infra,transport}/ai.go`. Core API sở hữu cấu hình này; gateway đọc nó trên mỗi lời gọi, nên mọi thay đổi sẽ áp dụng ngay ở lần gọi model kế tiếp (luồng 29). Cùng dòng dữ liệu đó lưu `mcp_clients_allowed` (Phần 6), trường mà bounded context `mcpaccess` đọc trên mỗi lời gọi MCP (luồng 52–55).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser của admin
    participant API as Core API
    participant PG as Postgres
    participant GW as LLM Gateway

    B->>API: GET /v1/workspaces/{ws}/ai-settings
    API->>PG: vai trò của người gọi — admin hoặc staff (client 403, người ngoài 404)
    API->>PG: SELECT sum(cost_microusd) FROM llm_usage kể từ ngày mùng 1 đầu tháng (UTC)
    API->>PG: SELECT external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_at FROM workspace_ai_settings
    API-->>B: 200 {external_providers ([] khi chưa có dòng), mcp_clients_allowed (false khi chưa có dòng),<br/>redact_pii (true khi chưa có dòng), monthly_budget_microusd (null = không giới hạn),<br/>spent_this_month_microusd, available_external_providers, updated_at}
    B->>API: PUT /v1/workspaces/{ws}/ai-settings {"external_providers": ["nvidia"], "mcp_clients_allowed"?: true, "redact_pii"?: false, "monthly_budget_microusd"?: 5000000 hoặc null}
    API->>PG: vai trò của người gọi
    alt không phải thành viên
        API-->>B: 404
    else staff hoặc client
        API-->>B: 403
    end
    API->>API: mọi tên có phải external provider hợp lệ không? sắp xếp, loại trùng — nếu sai trả 400
    API->>API: budget là số nguyên từ 0 đến 10^12, hoặc null — nếu sai trả 400
    API->>PG: đọc cài đặt hiện tại và mức chi tiêu (các trường request bỏ qua sẽ được giữ nguyên)
    API->>PG: INSERT ... ON CONFLICT (workspace_id) DO UPDATE external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_by, updated_at
    API-->>B: 200 {external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, spent_this_month_microusd, available_external_providers, updated_at}
    Note over GW,PG: Lần gọi model kế tiếp của workspace này: gateway đọc danh sách mới, nên các route nvidia dùng được ngay (hoặc sau khi gỡ bỏ sẽ bị bỏ qua ngay lập tức), và ngân sách được áp dụng (luồng 71). Lần gọi MCP kế tiếp: token chỉ hoạt động khi mcp_clients_allowed là true.
```
