# MCP flows (Part 6)

MCP clients (Claude Desktop, Claude Code, an IDE, the Part 7 agent) search and read a workspace's
documents through the MCP server (`mcp/`). The MCP server holds no permissions: it forwards the
member's own token, and the Core API's `mcpaccess` context checks the token, the member's current
role and the workspace policy on every call. Decisions: [ADR 0008](../adr/0008-mcp-server.md).
Concepts: [Part 6 learnings](../learnings/part-6-mcp.md). Index of all flows: [README.md](README.md).

- [51. Create, list and revoke an MCP token](#51-create-list-and-revoke-an-mcp-token)
- [52. MCP client connects](#52-mcp-client-connects)
- [53. search_documents](#53-search_documents)
- [54. get_document](#54-get_document)
- [55. Access ends](#55-access-ends)

---

### 51. Create, list and revoke an MCP token

`api/internal/mcpaccess/app/service.go` `CreateToken`, `ListTokens`, `RevokeToken`; web UI
`web/static/app.js` (MCP access tokens panel). Behind the session cookie (flow 8). The admin turns
on `mcp_clients_allowed` first (flow 18).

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
    alt not a member
        S-->>H: ErrNotFound
        H-->>M: 404 not_found
    end
    S->>W: MCPClientsAllowed(ws)
    W->>PG: SELECT mcp_clients_allowed FROM workspace_ai_settings
    alt policy off
        S-->>H: ErrMCPNotAllowed
        H-->>M: 403 mcp_not_allowed
    end
    S->>S: CleanName (1-100 chars), TokenTTL (1-90 days, default 30)
    alt invalid
        H-->>M: 400 invalid_input
    end
    S->>PG: CountActiveTokens(ws, user, now)
    alt 5 live tokens already
        H-->>M: 409 too_many_tokens
    end
    S->>S: secret = "enc_mcp_" + 128 random bits, hash = SHA-256(secret)
    S->>PG: INSERT mcp_tokens (ws, user, name, hash, expires_at)
    H-->>M: 201 {id, name, expires_at, token: secret}
    Note over M: The secret is shown once — the member pastes it into the MCP client's config.

    M->>H: GET .../mcp-tokens
    H->>S: ListTokens → SELECT live tokens WHERE workspace_id AND user_id
    H-->>M: 200 {tokens: [{id, name, created_at, expires_at, last_used_at}]} (no secrets)

    M->>H: DELETE .../mcp-tokens/{id}
    H->>S: RevokeToken (works even while the policy is off)
    S->>PG: UPDATE mcp_tokens SET revoked_at WHERE id AND workspace_id AND user_id AND revoked_at IS NULL
    alt no row (unknown, already revoked, or another member's token)
        H-->>M: 404 not_found
    end
    H-->>M: 204
```

### 52. MCP client connects

`mcp/cmd/mcp/main.go` `routes`, `mcp/internal/tools/tools.go` `Handler`, `Verifier`;
`api/internal/mcpaccess/transport/http.go` `requireToken`, `session`; `app` `Authenticate`.
Every HTTP request to `/mcp` (each JSON-RPC message) goes through the verifier; the server is
stateless, so nothing about the caller is remembered between requests.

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
    alt no bearer token
        MW-->>C: 401
    end
    MW->>V: verify(token)
    V->>API: GET /v1/mcp/session, same Bearer token, X-Request-ID
    API->>S: Authenticate(secret)
    S->>S: HasTokenPrefix (other bearer tokens stop here, no database lookup)
    S->>PG: SELECT ... FROM mcp_tokens WHERE token_hash = SHA-256(secret) AND live
    alt unknown, expired or revoked
        API-->>V: 401 invalid_token
        V-->>MW: auth.ErrInvalidToken
        MW-->>C: 401, WWW-Authenticate: Bearer error="invalid_token"
    end
    S->>PG: membership of token.user_id in token.workspace_id (current role)
    alt no longer a member
        API-->>V: 401 invalid_token
        MW-->>C: 401
    end
    S->>PG: SELECT mcp_clients_allowed
    alt policy off
        API-->>V: 403 mcp_not_allowed
        V-->>MW: ErrInvalidToken wrapping "this workspace does not allow MCP clients"
        MW-->>C: 401 (the client cannot use this token)
    end
    S->>PG: UPDATE last_used_at (skipped if written in the last minute)
    API-->>V: 200 {workspace_id, user_id, role, token_id}
    V-->>MW: TokenInfo{UserID, Expiration: now+1m, Extra: {token, workspace_id, role}}
    MW->>T: request with TokenInfo in the context
    T-->>C: 200 {"result": {"serverInfo": {"name": "enclave"}, "capabilities": {"tools": {}}, "instructions": ...}}
    C->>MW: POST /mcp {"method": "tools/list"} (verified again, steps 2-19)
    T-->>C: search_documents, get_document with input schemas and readOnlyHint
```

### 53. search_documents

`mcp/internal/tools/tools.go` `search`; `mcp/internal/coreapi/client.go` `Search`;
`api/internal/mcpaccess/app/service.go` `Search`; `mcpaccess/infra/library.go`;
`rag/src/rag/app/library.py` `Library.search`, `answering.py` `Retriever.passages`.

```mermaid
sequenceDiagram
    autonumber
    participant C as MCP client (its own model)
    participant M as MCP server
    participant API as Core API /v1/mcp/search
    participant S as mcpaccess app
    participant R as RAG service (gRPC Search)
    participant GW as LLM Gateway
    participant Q as Qdrant
    participant PG as Postgres

    C->>M: tools/call search_documents {query, limit?}
    Note over M: verified as in flow 52
    M->>API: POST /v1/mcp/search {query, limit}, Bearer token, X-Request-ID
    API->>S: Authenticate (again: token, membership, policy)
    S->>S: query 1-4000 chars, limit 1-20 (default 8)
    alt invalid
        API-->>M: 400 invalid_input "query must be 1-4000 characters"
        M-->>C: result {isError: true, text: the message}
    end
    S->>S: visibilities = SearchableVisibilities(role): client → [client_common], staff/admin → both
    S->>R: Search {workspace_id, visibilities, query, limit, request_id}
    R->>GW: embed query (the workspace's embedding model)
    R->>Q: search top limit×SEARCH_FACTOR, filter workspace_id AND visibility IN visibilities
    R->>R: drop passages under RAG_MIN_SCORE
    R->>PG: visible_titles: re-check workspace, visibility, ready status (current titles)
    R-->>S: passages {document_id, title, page, section, text, score}
    alt RAG or gateway down
        API-->>M: 502 tool_unavailable
        M-->>C: result {isError: true, "the document service is unavailable, try again later"}
    else the workspace hit the gateway's rate limit (flow 63)
        API-->>M: 429 rate_limited + Retry-After
        M-->>C: result {isError: true, "the workspace rate limit was reached — try again in N seconds"}
    end
    API-->>M: 200 {passages}
    M-->>C: result {structuredContent: {passages}, content: [JSON text]}
    Note over C: The client's model reads the passages and answers, citing titles and pages. No Enclave chat model is called.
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
    API->>S: Authenticate, then ReadDocument (max_chars 1-200000, default 50000)
    S->>D: GetDocument(member, ws, id): the web app's check
    D->>PG: SELECT document WHERE workspace_id AND id
    alt missing, other workspace, or not visible to the role (client + internal)
        D-->>S: ErrNotFound
        API-->>M: 404 not_found
        M-->>C: result {isError: true, "not found"}
        Note over C,S: The RAG service is never asked: a known document ID is not enough.
    end
    S->>S: IsDownloadable (ready only — staff can see unchecked uploads, but not read them here)
    S->>R: DocumentText {workspace_id, document_id, visibilities, max_chars}
    R->>PG: documents.get(id): re-check workspace, visibility in visibilities, ready
    alt re-check fails or file missing
        R-->>S: NOT_FOUND
        API-->>M: 404
    end
    R->>S3: read the stored file
    R->>R: parse into sections (PDF page / Markdown or DOCX heading), cut at max_chars
    R-->>S: {title, sections, truncated}
    API-->>M: 200 {document_id, title, sections: [{page, heading, text}], truncated}
    M-->>C: result {structuredContent: the document}
```

### 55. Access ends

`mcpaccess/app/service.go` `Authenticate`, `workspace/app/ai.go` `UpdateAISettings`,
`workspace/app/service.go` `ChangeRole`, `RemoveMember`. Nothing is cached, so every change below
applies to the very next MCP request; tests: `api/cmd/api/mcp_test.go` `TestMCPAccess`.

```mermaid
sequenceDiagram
    autonumber
    actor A as Admin / member (web UI)
    participant API as Core API
    participant PG as Postgres
    participant M as MCP server
    participant C as MCP client

    alt member revokes the token (flow 51)
        A->>API: DELETE .../mcp-tokens/{id}
        API->>PG: revoked_at = now()
        C->>M: next request
        M->>API: GET /v1/mcp/session → token not live → 401
        M-->>C: 401 invalid_token: the client asks the user for a new token
    else admin turns MCP clients off (flow 18)
        A->>API: PUT .../ai-settings {mcp_clients_allowed: false}
        C->>M: next request
        M->>API: session → 403 mcp_not_allowed
        M-->>C: 401 "this workspace does not allow MCP clients"
    else admin removes the member (flow 17)
        A->>API: DELETE .../members/{user}
        C->>M: next request
        M->>API: session → membership gone → 401
        M-->>C: 401 invalid_token
    else admin demotes staff to client (flow 17)
        A->>API: PATCH .../members/{user} {role: client}
        C->>M: tools/call search_documents
        M->>API: role is now client → visibilities [client_common]
        M-->>C: only shared passages — get_document on an internal document → isError "not found"
    else document unshared (flow 24)
        A->>API: PATCH .../documents/{id} {visibility: internal}
        C->>M: tools/call get_document (client)
        M-->>C: isError "not found" (GetDocument check) — search drops it at once (the RAG re-check reads the current visibility from Postgres)
    end
    Note over API,PG: Token expiry needs no action: the lookup filters expires_at > now().
```
