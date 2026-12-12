package main

// End-to-end tests of the MCP server: a real MCP client (the official SDK) talks streamable
// HTTP to routes(), which calls a fake Core API over HTTP. The fake plays the Core API's
// access rules for two tokens: a client's and a staff member's.

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"

	"enclave/internal/platform/httpserver"
	"enclave/mcp/internal/coreapi"
)

//nolint:gosec // fake tokens for the fake Core API
const (
	clientToken  = "enc_mcp_client"
	staffToken   = "enc_mcp_staff"
	revokedToken = "enc_mcp_revoked"
	agentToken   = "enc_mcp_agent"
	internalDoc  = "11111111-1111-1111-1111-111111111111"
)

// fakeCore answers like the Core API's /v1/mcp endpoints and records what it received.
type fakeCore struct {
	mu         sync.Mutex
	tokens     []string
	requestIDs []string
	down       bool
}

func (f *fakeCore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	f.tokens = append(f.tokens, token)
	f.requestIDs = append(f.requestIDs, r.Header.Get("X-Request-ID"))
	down := f.down
	f.mu.Unlock()

	role := map[string]string{clientToken: "client", staffToken: "staff", agentToken: "staff"}[token]
	if role == "" {
		httpserver.WriteError(w, r, http.StatusUnauthorized, "invalid_token", "invalid or expired token")
		return
	}
	switch {
	case r.URL.Path == "/v1/mcp/session":
		kind := "client"
		if token == agentToken {
			kind = "agent"
		}
		httpserver.WriteJSON(w, http.StatusOK, coreapi.Session{WorkspaceID: "ws", UserID: token, Role: role, Kind: kind})
	case down:
		httpserver.WriteError(w, r, http.StatusBadGateway, "tool_unavailable", "document tools are unavailable")
	case r.URL.Path == "/v1/mcp/search":
		var body struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Query == "" {
			httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", "invalid input: query must be 1-4000 characters")
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, map[string]any{"passages": []coreapi.Passage{
			{DocumentID: internalDoc, Title: "Refund policy", Page: 2, Text: "Refunds within 30 days.", Score: 0.81},
		}})
	case r.URL.Path == "/v1/mcp/drafts":
		var body struct{ Content string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Content != "approved text" {
			httpserver.WriteError(w, r, http.StatusForbidden, "approval_required", "this action with these inputs has not been approved")
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, coreapi.Draft{DocumentID: internalDoc})
	case r.URL.Path == "/v1/mcp/documents/"+internalDoc:
		if role == "client" {
			httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
			return
		}
		httpserver.WriteJSON(w, http.StatusOK, coreapi.Document{
			DocumentID: internalDoc, Title: "Refund policy",
			Sections: []coreapi.Section{{Page: 1, Text: "Internal text."}},
		})
	default:
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
	}
}

// newMCPServer starts the MCP server in front of core and returns its /mcp URL.
func newMCPServer(t *testing.T, core *fakeCore) string {
	t.Helper()
	coreServer := httptest.NewServer(core)
	t.Cleanup(coreServer.Close)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := httptest.NewServer(routes(coreapi.New(coreServer.URL, 5*time.Second), logger, prometheus.NewRegistry()))
	t.Cleanup(server.Close)
	return server.URL + "/mcp"
}

// bearer adds a token to every request, as an MCP client configured with a header does.
type bearer struct {
	token string
}

func (b bearer) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// connect opens an MCP client session with token.
func connect(t *testing.T, endpoint, token string) (*mcp.ClientSession, error) {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "1"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: bearer{token: token}},
		MaxRetries: -1,
	}
	session, err := client.Connect(t.Context(), transport, nil)
	if err == nil {
		t.Cleanup(func() { _ = session.Close() })
	}
	return session, err
}

// text returns the text content of a tool result.
func text(result *mcp.CallToolResult) string {
	var parts []string
	for _, content := range result.Content {
		if c, ok := content.(*mcp.TextContent); ok {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func TestMCPServer(t *testing.T) {
	core := &fakeCore{}
	endpoint := newMCPServer(t, core)

	t.Run("lists the two read-only tools", func(t *testing.T) {
		session, err := connect(t, endpoint, clientToken)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		names := map[string]bool{}
		for _, tool := range result.Tools {
			names[tool.Name] = tool.Annotations != nil && tool.Annotations.ReadOnlyHint
		}
		if len(names) != 2 || !names["search_documents"] || !names["get_document"] {
			t.Fatalf("tools = %v, want search_documents and get_document, both read-only", names)
		}
	})

	t.Run("an agent token also sees save_draft, which needs an approval", func(t *testing.T) {
		session, err := connect(t, endpoint, agentToken)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Tools) != 3 {
			t.Fatalf("agent sees %d tools, want 3", len(result.Tools))
		}
		call := func(content string) *mcp.CallToolResult {
			t.Helper()
			res, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "save_draft", Arguments: map[string]any{
				"task_id": "t", "action_id": "a1", "title": "Reply", "content": content,
			}})
			if err != nil {
				t.Fatal(err)
			}
			return res
		}
		if res := call("unapproved text"); !res.IsError || !strings.Contains(text(res), "not been approved") {
			t.Fatalf("unapproved save = %+v", res)
		}
		if res := call("approved text"); res.IsError || !strings.Contains(text(res), internalDoc) {
			t.Fatalf("approved save = %+v", res)
		}
	})

	t.Run("search returns passages and forwards the client's own token", func(t *testing.T) {
		session, err := connect(t, endpoint, clientToken)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "search_documents", Arguments: map[string]any{"query": "refunds"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError || !strings.Contains(text(result), "Refunds within 30 days.") {
			t.Fatalf("result = %+v", result)
		}
		core.mu.Lock()
		defer core.mu.Unlock()
		for _, token := range core.tokens {
			if token != clientToken && token != staffToken && token != agentToken {
				t.Fatalf("core api received token %q; the server must forward the client's token only", token)
			}
		}
		if last := core.requestIDs[len(core.requestIDs)-1]; last == "" {
			t.Fatal("the request ID must be forwarded to the Core API")
		}
	})

	t.Run("a document the caller may not read is a tool error, not a leak", func(t *testing.T) {
		session, err := connect(t, endpoint, clientToken)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "get_document", Arguments: map[string]any{"document_id": internalDoc},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || strings.Contains(text(result), "Internal text.") {
			t.Fatalf("client read an internal document: %+v", result)
		}

		staff, err := connect(t, endpoint, staffToken)
		if err != nil {
			t.Fatal(err)
		}
		result, err = staff.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "get_document", Arguments: map[string]any{"document_id": internalDoc},
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError || !strings.Contains(text(result), "Internal text.") {
			t.Fatalf("staff result = %+v", result)
		}
	})

	t.Run("invalid arguments come back as a readable tool error", func(t *testing.T) {
		session, err := connect(t, endpoint, clientToken)
		if err != nil {
			t.Fatal(err)
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "search_documents", Arguments: map[string]any{"query": ""},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(text(result), "query must be") {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("a Core API outage is reported without internal details", func(t *testing.T) {
		session, err := connect(t, endpoint, clientToken)
		if err != nil {
			t.Fatal(err)
		}
		core.mu.Lock()
		core.down = true
		core.mu.Unlock()
		defer func() {
			core.mu.Lock()
			core.down = false
			core.mu.Unlock()
		}()
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{
			Name: "search_documents", Arguments: map[string]any{"query": "refunds"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(text(result), "unavailable") {
			t.Fatalf("result = %+v", result)
		}
	})

	t.Run("unknown or revoked tokens cannot connect", func(t *testing.T) {
		if _, err := connect(t, endpoint, revokedToken); err == nil {
			t.Fatal("connect with a revoked token must fail")
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, endpoint, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("no token: status %d, want 401", resp.StatusCode)
		}
	})
}
