# ADR 0008: MCP server with personal workspace tokens

- Status: accepted
- Date: 2026-12-05

## Context

Part 6 lets MCP clients (Claude Desktop, Claude Code, an IDE, and the Part 7 agent) search and
read a workspace's documents through the [Model Context Protocol](https://modelcontextprotocol.io).
Requirements from the plan:

- two tools, `search_documents` and `get_document`, built with the official Go SDK;
- every caller is authenticated, and its verified identity reaches the tools;
- the same workspace and document permissions as the web app; client accounts never reach
  internal documents, not even by calling a tool directly with a known document ID;
- revoked access and tool errors are handled;
- external MCP clients only under the workspace's data-sharing policy.

An MCP client is different from the web UI in one important way: it sends what it reads to *its
own* model (Claude Desktop sends tool results to Anthropic), outside the LLM Gateway and its
per-workspace provider policy (ADR 0004). Letting one in is a data-sharing decision.

Flows: [mcp](../flows/mcp.md) (51–55). Concepts: [Part 6 learnings](../learnings/part-6-mcp.md).
Running and connecting a client: [mcp/README.md](../../mcp/README.md).

## Decision

### 1. A separate MCP service that holds no permissions

`mcp/` is a small Go service (`mcp/cmd/mcp`, `mcp/internal/tools`, `mcp/internal/coreapi`). It
has no database, no Redis, no service credentials. Each tool call forwards the client's own token
to new Core API endpoints (`/v1/mcp/session`, `/v1/mcp/search`, `/v1/mcp/documents/{id}`), and the
Core API's new `mcpaccess` context decides everything.

| Option | Why not |
|---|---|
| **MCP endpoint inside the Core API** | One hop fewer. But the MCP SDK, its sessions and its transport would live in the process that holds the database credentials and the JWT signing key; and an MCP edge that may face the internet would share a deployment with the web API. A separate process can be scaled, exposed and restarted on its own, and a bug in it cannot read more than the token allows. |
| **MCP server with a service token, asserting the user** ("on behalf of") | The MCP server would hold a credential that can act as *any* member. A bug or a prompt-injected parameter could then read another member's or another workspace's documents (a confused deputy). Forwarding the member's token makes that impossible by construction. |
| **Python MCP server (FastMCP) next to the RAG service** | The plan asks for Go; the Core API, which owns access, is Go; and the official Go SDK is now stable. |

The access rules are not copied: `mcpaccess` calls the same code as the web app. Search uses
`documentdomain.SearchableVisibilities(role)` (as chat does); reading a document goes through
`document.Service.GetDocument` and `IsDownloadable` (as the web download does). The RAG service
then re-checks workspace, visibility and status against Postgres (as for answers, ADR 0005), so
a bug in one service is not enough to leak a document.

### 2. Authentication: personal tokens bound to one member in one workspace

A member creates a token in the web UI (`POST /v1/workspaces/{ws}/mcp-tokens`) and pastes it into
the client's configuration as `Authorization: Bearer enc_mcp_...`.

- **Bound to one member in one workspace.** The token row has `workspace_id` and `user_id` and
  no role: the member's *current* role is looked up on every call, so a demotion takes effect on
  the next call and a removal makes the token invalid (401).
- **Stored as a SHA-256 hash**, shown once (like invitation links, ADR 0003). 128 random bits make
  a slow hash unnecessary. The `enc_mcp_` prefix lets secret scanners and people recognise a
  leaked token, and lets the server reject other bearer tokens without a database lookup.
- **Short-lived and few**: 1–90 days (default 30), at most 5 live tokens per member per workspace.
- **Only the owner manages it.** Members list and revoke only their own tokens; admins control
  access through the workspace policy and membership instead.

| Option | Why not (for this part) |
|---|---|
| **OAuth 2.1 authorization (the MCP spec's method for remote servers)** | The right long-term answer: the client discovers the authorization server from protected resource metadata (RFC 9728), registers, and the user logs in and consents in a browser (PKCE); no secret is pasted anywhere. It needs an authorization server (the Core API would become one: authorize and token endpoints, client registration, consent screen). Tokens bound to a workspace and a member are the same model with a simpler issuing step; the verifier and the tools would not change. A later step. |
| **Reuse the web session (JWT cookie)** | Lives 15 minutes, refreshes through a cookie only a browser holds, and gives access to every workspace and every action of the user, not only reading one workspace. |
| **One token per user for all workspaces** | A leaked token would expose every workspace; the policy check would need a workspace argument on every tool. One workspace per token is least privilege and makes each tool call unambiguous. |

### 3. The workspace policy: `mcp_clients_allowed`, off by default

A new column on `workspace_ai_settings`, edited by admins next to the external providers. With it
off, no token can be created and every existing token is refused at its next call (403 from the
Core API, 401 `invalid_token` from the MCP server, so the client stops). It is checked on every
request, not cached.

It is a single switch rather than a list of allowed client applications: the server cannot verify
which application presents a token (any program can send any header), so a per-client list would
look like a control without being one.

### 4. Tools: two read-only tools on new RAG RPCs

- `search_documents {query, limit≤20}`: new `RagService.Search` RPC: embed, Qdrant search under
  the given visibilities, relevance threshold, Postgres re-check: the retrieval half of `Answer`
  (now a shared `Retriever` class), with **no chat model call**: the client has its own model.
- `get_document {document_id, max_chars≤200000}`: new `RagService.DocumentText` RPC: re-parses
  the stored file into sections (page or heading). Text is not stored separately; parsing a
  document on demand is fast enough at this size, and there is no second copy to keep in sync.

Both are annotated `readOnlyHint`, `idempotentHint` and `openWorldHint: false`. There are no
write tools: least privilege for a client that acts on model output. Tool errors (not found,
invalid input, service down) are returned as tool results with `isError`, so the model can read
them and adapt; protocol errors are kept for protocol problems.

### 5. Transport: streamable HTTP, stateless

The server speaks the MCP streamable HTTP transport at `/mcp`, wrapped by the SDK's
`auth.RequireBearerToken`, whose verifier calls `GET /v1/mcp/session`. It runs **stateless**: no
MCP session is kept between HTTP requests, so any replica can serve any request and nothing
about the caller is cached; every request proves its token again.

| Option | Why not |
|---|---|
| **stdio** (the client starts the server as a subprocess) | Only for local servers; each user would run the binary with the token in an environment variable, and the server could not be shared or deployed. Fine as a later convenience wrapper. |
| **HTTP + SSE** (the 2024 transport) | Deprecated by the spec in favour of streamable HTTP. |
| **Stateful sessions** | Needed only for server-to-client requests (sampling, elicitation) and resumable streams, which these tools do not use; it would tie a client to one replica. |

## Consequences

- One tool call costs the MCP server two Core API calls (verify, then the tool endpoint, each
  authenticating the token: a hash lookup, a membership lookup and the policy), and the Core API
  one gRPC call to the RAG service. Milliseconds next to embedding and search; accepted for
  re-checking access on every call.
- The token passes from the MCP server to the Core API. Both are Enclave and the token is issued
  by Enclave for Enclave, so this is not the "token passthrough" anti-pattern the MCP security
  guidance warns about (forwarding a token to a *third-party* API it was not issued for). If the
  MCP server ever calls another organisation's API, it must get its own token for it (OAuth token
  exchange, RFC 8693), never forward this one.
- What an MCP client does with the text after reading it is outside Enclave's control. The admin
  switch, short token lifetimes and the read-only tools limit what can leave. The MCP server logs
  every tool call (tool, request ID, duration, outcome) and the Core API logs the matching
  request under the same request ID; neither logs queries or document text.
- A client user sees the same documents as in the web UI. Prompt injection inside a shared
  document can steer the client's model, but cannot widen access: every call is checked against
  the member's own permissions.
