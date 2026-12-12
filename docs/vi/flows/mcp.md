# Các luồng MCP (Phần 6)

Các MCP client (Claude Desktop, Claude Code, IDE, agent ở Phần 7) tìm kiếm và đọc tài liệu của một
workspace thông qua MCP server (`mcp/`). Bản thân MCP server không giữ bất kỳ quyền nào: nó chỉ chuyển
tiếp token của chính thành viên đó, còn bounded context `mcpaccess` của Core API sẽ kiểm tra token,
role hiện tại của thành viên và chính sách workspace trên mọi lời gọi. Các quyết định kiến trúc:
[ADR 0008](../adr/0008-mcp-server.md). Khái niệm: [Ghi chú Phần 6](../../learnings/part-6-mcp.md).
Mục lục toàn bộ các flow: [README.md](README.md).

- [51. Tạo, liệt kê và thu hồi MCP token](#51-tạo-liệt-kê-và-thu-hồi-mcp-token)
- [52. MCP client kết nối](#52-mcp-client-kết-nối)
- [53. search_documents](#53-search_documents)
- [54. get_document](#54-get_document)
- [55. Kết thúc quyền truy cập](#55-kết-thúc-quyền-truy-cập)

---

### 51. Tạo, liệt kê và thu hồi MCP token

`api/internal/mcpaccess/app/service.go` `CreateToken`, `ListTokens`, `RevokeToken`; web UI
`web/static/app.js` (bảng MCP access tokens). Đứng sau session cookie (flow 8). Admin cần bật
`mcp_clients_allowed` trước (flow 18).

```mermaid
sequenceDiagram
    autonumber
    actor M as Member (browser)
    participant H as mcpaccess transport
    participant S as mcpaccess app
    participant W as workspace app
    participant PG as Postgres

    M->>H: POST /v1/workspaces/{ws}/mcp-tokens {name, expires_in_days}
    H->>S: CreateToken(caller, ws, input)
    S->>W: MemberRole(caller, ws)
    W->>PG: SELECT membership
    alt không phải thành viên
        S-->>H: ErrNotFound
        H-->>M: 404 not_found
    end
    S->>W: MCPClientsAllowed(ws)
    W->>PG: SELECT mcp_clients_allowed FROM workspace_ai_settings
    alt chính sách đang tắt
        S-->>H: ErrMCPNotAllowed
        H-->>M: 403 mcp_not_allowed
    end
    S->>S: CleanName (1-100 ký tự), TokenTTL (1-90 ngày, mặc định 30)
    alt không hợp lệ
        H-->>M: 400 invalid_input
    end
    S->>PG: CountActiveTokens(ws, user, now)
    alt đã có đủ 5 token đang hoạt động
        H-->>M: 409 too_many_tokens
    end
    S->>S: secret = "enc_mcp_" + 128 random bits, hash = SHA-256(secret)
    S->>PG: INSERT mcp_tokens (ws, user, name, hash, expires_at)
    H-->>M: 201 {id, name, expires_at, token: secret}
    Note over M: Chuỗi secret chỉ hiển thị một lần duy nhất — thành viên dán vào cấu hình của MCP client.

    M->>H: GET .../mcp-tokens
    H->>S: ListTokens → SELECT các token đang hoạt động WHERE workspace_id AND user_id
    H-->>M: 200 {tokens: [{id, name, created_at, expires_at, last_used_at}]} (không trả secret)

    M->>H: DELETE .../mcp-tokens/{id}
    H->>S: RevokeToken (vẫn hoạt động ngay cả khi chính sách đang tắt)
    S->>PG: UPDATE mcp_tokens SET revoked_at WHERE id AND workspace_id AND user_id AND revoked_at IS NULL
    alt không có dòng nào khớp (không tồn tại, đã thu hồi, hoặc token của thành viên khác)
        H-->>M: 404 not_found
    end
    H-->>M: 204
```

### 52. MCP client kết nối

`mcp/cmd/mcp/main.go` `routes`, `mcp/internal/tools/tools.go` `Handler`, `Verifier`;
`api/internal/mcpaccess/transport/http.go` `requireToken`, `session`; `app` `Authenticate`.
Mọi HTTP request tới `/mcp` (từng JSON-RPC message) đều đi qua verifier; server là stateless nên không
lưu nhớ bất kỳ thông tin nào về caller giữa các request.

```mermaid
sequenceDiagram
    autonumber
    participant C as MCP client
    participant MW as MCP server: RequireBearerToken
    participant V as Verifier
    participant T as Streamable HTTP handler + SDK server
    participant API as Core API /v1/mcp/session
    participant S as mcpaccess app
    participant PG as Postgres

    C->>MW: POST /mcp {"method": "initialize"}, Authorization: Bearer enc_mcp_...
    alt không có bearer token
        MW-->>C: 401
    end
    MW->>V: verify(token)
    V->>API: GET /v1/mcp/session, cùng Bearer token, X-Request-ID
    API->>S: Authenticate(secret)
    S->>S: HasTokenPrefix (các bearer token khác dừng tại đây, không truy vấn database)
    S->>PG: SELECT ... FROM mcp_tokens WHERE token_hash = SHA-256(secret) AND live
    alt không tồn tại, đã hết hạn hoặc bị thu hồi
        API-->>V: 401 invalid_token
        V-->>MW: auth.ErrInvalidToken
        MW-->>C: 401, WWW-Authenticate: Bearer error="invalid_token"
    end
    S->>PG: kiểm tra membership của token.user_id trong token.workspace_id (role hiện tại)
    alt không còn là thành viên
        API-->>V: 401 invalid_token
        MW-->>C: 401
    end
    S->>PG: SELECT mcp_clients_allowed
    alt chính sách đang tắt
        API-->>V: 403 mcp_not_allowed
        V-->>MW: ErrInvalidToken bọc thông điệp "this workspace does not allow MCP clients"
        MW-->>C: 401 (client không thể sử dụng token này)
    end
    S->>PG: UPDATE last_used_at (bỏ qua nếu đã ghi trong vòng một phút gần nhất)
    API-->>V: 200 {workspace_id, user_id, role, token_id}
    V-->>MW: TokenInfo{UserID, Expiration: now+1m, Extra: {token, workspace_id, role}}
    MW->>T: request kèm TokenInfo trong context
    T-->>C: 200 {"result": {"serverInfo": {"name": "enclave"}, "capabilities": {"tools": {}}, "instructions": ...}}
    C->>MW: POST /mcp {"method": "tools/list"} (xác thực lại từ đầu, các bước 2-19)
    T-->>C: search_documents, get_document kèm input schema và readOnlyHint
```

### 53. search_documents

`mcp/internal/tools/tools.go` `search`; `mcp/internal/coreapi/client.go` `Search`;
`api/internal/mcpaccess/app/service.go` `Search`; `mcpaccess/infra/library.go`;
`rag/src/rag/app/library.py` `Library.search`, `answering.py` `Retriever.passages`.

```mermaid
sequenceDiagram
    autonumber
    participant C as MCP client (dùng model riêng)
    participant M as MCP server
    participant API as Core API /v1/mcp/search
    participant S as mcpaccess app
    participant R as RAG service (gRPC Search)
    participant GW as LLM Gateway
    participant Q as Qdrant
    participant PG as Postgres

    C->>M: tools/call search_documents {query, limit?}
    Note over M: xác thực như trong flow 52
    M->>API: POST /v1/mcp/search {query, limit}, Bearer token, X-Request-ID
    API->>S: Authenticate (kiểm tra lại: token, membership, policy)
    S->>S: query 1-4000 ký tự, limit 1-20 (mặc định 8)
    alt không hợp lệ
        API-->>M: 400 invalid_input "query must be 1-4000 characters"
        M-->>C: result {isError: true, text: thông báo lỗi}
    end
    S->>S: visibilities = SearchableVisibilities(role): client → [client_common], staff/admin → cả hai
    S->>R: Search {workspace_id, visibilities, query, limit, request_id}
    R->>GW: embed query (dùng embedding model của workspace)
    R->>Q: tìm top limit×SEARCH_FACTOR, lọc workspace_id AND visibility IN visibilities
    R->>R: loại bỏ các passage có điểm dưới RAG_MIN_SCORE
    R->>PG: visible_titles: kiểm tra lại workspace, visibility, trạng thái ready (lấy tiêu đề hiện tại)
    R-->>S: passages {document_id, title, page, section, text, score}
    alt RAG hoặc gateway đang sập
        API-->>M: 502 tool_unavailable
        M-->>C: result {isError: true, "the document service is unavailable, try again later"}
    else workspace chạm rate limit của gateway (flow 63)
        API-->>M: 429 rate_limited + Retry-After
        M-->>C: result {isError: true, "the workspace rate limit was reached — try again in N seconds"}
    end
    API-->>M: 200 {passages}
    M-->>C: result {structuredContent: {passages}, content: [JSON text]}
    Note over C: Model của client đọc các passage rồi tự trả lời, trích dẫn tiêu đề và số trang. Không gọi chat model nào của Enclave.
```

### 54. get_document

`mcp/internal/tools/tools.go` `getDocument`; `api/internal/mcpaccess/app/service.go`
`ReadDocument`; `rag/src/rag/app/library.py` `Library.document_text`.

```mermaid
sequenceDiagram
    autonumber
    participant C as MCP client
    participant M as MCP server
    participant API as Core API /v1/mcp/documents/{id}
    participant S as mcpaccess app
    participant D as document app
    participant R as RAG service (gRPC DocumentText)
    participant PG as Postgres
    participant S3 as Object storage

    C->>M: tools/call get_document {document_id, max_chars?}
    M->>API: GET /v1/mcp/documents/{id}?max_chars=N, Bearer token
    API->>S: Authenticate, sau đó gọi ReadDocument (max_chars 1-200000, mặc định 50000)
    S->>D: GetDocument(member, ws, id): dùng chung bước kiểm tra của web app
    D->>PG: SELECT document WHERE workspace_id AND id
    alt không tồn tại, thuộc workspace khác, hoặc role không được xem (client + internal)
        D-->>S: ErrNotFound
        API-->>M: 404 not_found
        M-->>C: result {isError: true, "not found"}
        Note over C,S: Không bao giờ gọi xuống RAG service: chỉ biết document ID là không đủ.
    end
    S->>S: IsDownloadable (chỉ trạng thái ready — staff có thể thấy file upload chưa kiểm tra, nhưng không đọc được ở đây)
    S->>R: DocumentText {workspace_id, document_id, visibilities, max_chars}
    R->>PG: documents.get(id): kiểm tra lại workspace, visibility nằm trong visibilities, trạng thái ready
    alt kiểm tra lại thất bại hoặc file không còn
        R-->>S: NOT_FOUND
        API-->>M: 404
    end
    R->>S3: đọc file đã lưu
    R->>R: phân tách thành các section (theo trang PDF / heading Markdown hoặc DOCX), cắt tại max_chars
    R-->>S: {title, sections, truncated}
    API-->>M: 200 {document_id, title, sections: [{page, heading, text}], truncated}
    M-->>C: result {structuredContent: tài liệu}
```

### 55. Kết thúc quyền truy cập

`mcpaccess/app/service.go` `Authenticate`, `workspace/app/ai.go` `UpdateAISettings`,
`workspace/app/service.go` `ChangeRole`, `RemoveMember`. Không có gì được cache nên mọi thay đổi dưới
đây đều có hiệu lực ngay ở MCP request tiếp theo; bộ test: `api/cmd/api/mcp_test.go` `TestMCPAccess`.

```mermaid
sequenceDiagram
    autonumber
    actor A as Admin / thành viên (web UI)
    participant API as Core API
    participant PG as Postgres
    participant M as MCP server
    participant C as MCP client

    alt thành viên thu hồi token (flow 51)
        A->>API: DELETE .../mcp-tokens/{id}
        API->>PG: revoked_at = now()
        C->>M: request tiếp theo
        M->>API: GET /v1/mcp/session → token không còn hiệu lực → 401
        M-->>C: 401 invalid_token: client yêu cầu người dùng cung cấp token mới
    else admin tắt quyền dùng MCP client (flow 18)
        A->>API: PUT .../ai-settings {mcp_clients_allowed: false}
        C->>M: request tiếp theo
        M->>API: session → 403 mcp_not_allowed
        M-->>C: 401 "this workspace does not allow MCP clients"
    else admin xóa thành viên khỏi workspace (flow 17)
        A->>API: DELETE .../members/{user}
        C->>M: request tiếp theo
        M->>API: session → không còn membership → 401
        M-->>C: 401 invalid_token
    else admin hạ quyền staff xuống client (flow 17)
        A->>API: PATCH .../members/{user} {role: client}
        C->>M: tools/call search_documents
        M->>API: role lúc này là client → visibilities [client_common]
        M-->>C: chỉ trả các passage được chia sẻ — get_document trên tài liệu internal → isError "not found"
    else tài liệu bị hủy chia sẻ (flow 24)
        A->>API: PATCH .../documents/{id} {visibility: internal}
        C->>M: tools/call get_document (client)
        M-->>C: isError "not found" (bước kiểm tra GetDocument) — tìm kiếm cũng loại bỏ ngay lập tức (RAG kiểm tra lại visibility hiện tại từ Postgres)
    end
    Note over API,PG: Token hết hạn không cần tác động gì thêm: câu truy vấn luôn lọc expires_at > now().
```
