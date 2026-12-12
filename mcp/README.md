# mcp — Enclave's MCP server (Part 6)

Lets MCP clients (Claude Code, Claude Desktop, an IDE, the Part 7 agent) search and read one
workspace's documents with a member's personal token, never beyond that member's own access.

| Tool | Arguments | Returns |
|---|---|---|
| `search_documents` | `query` (1–4000 chars), `limit` (1–20, default 8) | passages `{document_id, title, page, section, text, score}`, best first |
| `get_document` | `document_id`, `max_chars` (1–200000, default 50000) | `{document_id, title, sections: [{page, heading, text}], truncated}` |
| `save_draft` (agent tokens only) | `task_id`, `action_id`, `title`, `content` | `{document_id, replayed}`; refused unless the task's owner approved exactly these inputs ([ADR 0009](../docs/adr/0009-agent.md)) |

Personal tokens see the first two tools. Tokens the Core API mints for an agent task (Part 7)
also see `save_draft`; the server picks the tool list per request from the token's kind.

The server holds no data and no credentials: it forwards each call, with the client's own token,
to the Core API, which checks the token, the member's current role and the workspace's policy on
every call. Why it is built this way: [ADR 0008](../docs/adr/0008-mcp-server.md). Step by step:
[flows 51–55](../docs/flows/mcp.md). Concepts (MCP, transports, OAuth, identity propagation):
[Part 6 learnings](../docs/learnings/part-6-mcp.md).

```text
mcp/
├── cmd/mcp/main.go           config (MCP_*), routes: /mcp, /healthz
├── cmd/mcp/main_test.go      SDK client ↔ server ↔ fake Core API
├── internal/tools/           the MCP server: tools, token verifier, tool errors, logging
└── internal/coreapi/         HTTP client for the Core API's /v1/mcp/* endpoints
```

## 1. Run it

Next to the usual processes (`make up`, `make run-api`, `make run-rag`, `make run-rag-worker`,
`make run-gateway`, `ollama serve`):

```bash
make run-mcp
```

Settings (all optional, see `.env.example`): `MCP_HTTP_ADDR` (`:8070`), `MCP_CORE_API_URL`
(`http://localhost:8080`), `MCP_CORE_API_TIMEOUT` (`45s`).

## 2. Get a token

1. As a workspace **admin**, open the workspace, tick **Allow MCP clients** under "AI providers"
   and save. (Off by default: an MCP client sends what it reads to its own model.)
2. As any **member**, under **MCP access tokens**, create a token. Copy it: it is shown once and
   starts with `enc_mcp_`. It reaches only this workspace, with your role, for up to 90 days.

Revoke it from the same list when you stop using it.

## 3. Connect a client

Every client needs the URL `http://localhost:8070/mcp` and the header
`Authorization: Bearer <token>`. Keep the token out of shell history and shared files; an
environment variable is the simplest way.

**Claude Code** (adds the server to your Claude Code configuration):

```bash
claude mcp add --transport http enclave http://localhost:8070/mcp --header "Authorization: Bearer $ENCLAVE_MCP_TOKEN"
```

Then ask, for example, "Using the enclave tools, what is our refund policy? Cite the documents."

**Claude Desktop** (Settings → Developer → Edit Config), through the `mcp-remote` bridge, which
turns a remote HTTP server into the local stdio server Desktop starts:

```json
{
  "mcpServers": {
    "enclave": {
      "command": "npx",
      "args": ["mcp-remote", "http://localhost:8070/mcp", "--header", "Authorization:${ENCLAVE_AUTH}"],
      "env": { "ENCLAVE_AUTH": "Bearer enc_mcp_..." }
    }
  }
}
```

**MCP Inspector** (a browser UI to call tools by hand, good for learning the protocol):

```bash
npx @modelcontextprotocol/inspector
```

Choose transport "Streamable HTTP", URL `http://localhost:8070/mcp`, add the `Authorization`
header, connect, then "List Tools" and call one.

**Without a client** — the protocol is plain JSON-RPC over HTTP:

```bash
curl -s localhost:8070/mcp -H "Authorization: Bearer $ENCLAVE_MCP_TOKEN" -H 'Accept: application/json, text/event-stream' -H 'Content-Type: application/json' -d '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_documents","arguments":{"query":"refund policy"}}}'
```

## 4. What a client sees when access changes

| Change | Next request |
|---|---|
| Token revoked, expired, or the member removed | `401 invalid_token` — the client asks for a new token |
| Admin turns MCP clients off | `401` "this workspace does not allow MCP clients" |
| Member demoted to client | works, but only shared documents |
| Document unshared | `get_document` → tool error "not found"; search no longer returns it |
| RAG service or gateway down | tool error "the document service is unavailable, try again later" |
| Workspace over the gateway's rate limit | tool error "the workspace rate limit was reached; try again in N seconds" (Core API `429` + `Retry-After`) |

## 5. Development

```bash
go test ./mcp/...
```

`make lint` and `make test` include this directory; `make test` also runs the Core API's MCP
integration tests (`api/cmd/api/mcp_test.go`) against real Postgres. The Core API side lives in
`api/internal/mcpaccess`.
