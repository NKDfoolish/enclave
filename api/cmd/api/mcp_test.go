package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	documentdomain "enclave/api/internal/document/domain"
	mcpaccessapp "enclave/api/internal/mcpaccess/app"
	mcpaccessdomain "enclave/api/internal/mcpaccess/domain"
)

// fakeLibrary stands in for the RAG service's Search and DocumentText. It records the
// visibilities it was given, which is what the Core API decides.
type fakeLibrary struct {
	mu        sync.Mutex
	searches  []mcpaccessapp.SearchRequest
	reads     []mcpaccessapp.TextRequest
	searchErr error // returned by Search when set
}

func (f *fakeLibrary) Search(_ context.Context, req mcpaccessapp.SearchRequest) ([]mcpaccessdomain.Passage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searches = append(f.searches, req)
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	return []mcpaccessdomain.Passage{{Title: "Refund policy", Text: "Refunds within 30 days.", Score: 0.8}}, nil
}

func (f *fakeLibrary) DocumentText(_ context.Context, req mcpaccessapp.TextRequest) (mcpaccessdomain.DocumentText, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads = append(f.reads, req)
	return mcpaccessdomain.DocumentText{
		Title:    "Support policy",
		Sections: []mcpaccessdomain.Section{{Page: 1, Text: "Page one."}},
	}, nil
}

func (f *fakeLibrary) failSearches(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.searchErr = err
}

func (f *fakeLibrary) lastSearch() mcpaccessapp.SearchRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.searches[len(f.searches)-1]
}

func (f *fakeLibrary) lastRead() mcpaccessapp.TextRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads[len(f.reads)-1]
}

// mcpCall sends a request the way the MCP server does: a bearer token and no cookies.
func (env *testEnv) mcpCall(t *testing.T, token, method, path string, payload any) (int, map[string]any) {
	t.Helper()
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, env.server.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var decoded map[string]any
	raw, _ := io.ReadAll(resp.Body)
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("decode %q: %v", raw, err)
		}
	}
	return resp.StatusCode, decoded
}

// createMCPToken creates a token and returns its ID and secret.
func (u *testUser) createMCPToken(workspaceID, name string) (string, string) {
	u.t.Helper()
	status, body := u.do(http.MethodPost, "/v1/workspaces/"+workspaceID+"/mcp-tokens", map[string]any{"name": name})
	wantStatus(u.t, "create mcp token", status, http.StatusCreated, body)
	return body["id"].(string), body["token"].(string)
}

// setMCPAllowed turns MCP access on or off for the workspace.
func (u *testUser) setMCPAllowed(workspaceID string, allowed bool) {
	u.t.Helper()
	status, body := u.do(http.MethodPut, "/v1/workspaces/"+workspaceID+"/ai-settings", map[string]any{
		"external_providers": []string{}, "mcp_clients_allowed": allowed,
	})
	wantStatus(u.t, "set mcp_clients_allowed", status, http.StatusOK, body)
}

func TestMCPAccess(t *testing.T) {
	env := newTestEnv(t)
	admin := env.newUser(t, "admin")
	staff := env.newUser(t, "staff")
	client := env.newUser(t, "client")
	workspaceID := admin.createWorkspace("MCP")
	admin.addMember(workspaceID, staff, "staff")
	admin.addMember(workspaceID, client, "client")
	internal := staff.uploadDocument(workspaceID, "Support policy.pdf", samplePDF)
	internalID := internal["id"].(string)
	tokensPath := "/v1/workspaces/" + workspaceID + "/mcp-tokens"

	t.Run("tokens cannot be created until an admin allows MCP clients", func(t *testing.T) {
		status, body := client.do(http.MethodPost, tokensPath, map[string]any{"name": "laptop"})
		wantStatus(t, "create while off", status, http.StatusForbidden, body)
		if errorCode(body) != "mcp_not_allowed" {
			t.Fatalf("code = %q, want mcp_not_allowed", errorCode(body))
		}
	})

	admin.setMCPAllowed(workspaceID, true)

	t.Run("changing providers without the field keeps MCP allowed", func(t *testing.T) {
		status, body := admin.do(http.MethodPut, "/v1/workspaces/"+workspaceID+"/ai-settings",
			map[string]any{"external_providers": []string{"nvidia"}})
		wantStatus(t, "update providers", status, http.StatusOK, body)
		if body["mcp_clients_allowed"] != true {
			t.Fatalf("mcp_clients_allowed = %v, want true", body["mcp_clients_allowed"])
		}
	})

	clientTokenID, clientToken := client.createMCPToken(workspaceID, "Claude Desktop")
	_, staffToken := staff.createMCPToken(workspaceID, "IDE")

	t.Run("secret is shown once with a recognisable prefix", func(t *testing.T) {
		if !strings.HasPrefix(clientToken, mcpaccessdomain.TokenPrefix) {
			t.Fatalf("token %q lacks the prefix", clientToken)
		}
		status, body := client.do(http.MethodGet, tokensPath, nil)
		wantStatus(t, "list tokens", status, http.StatusOK, body)
		tokens := body["tokens"].([]any)
		if len(tokens) != 1 {
			t.Fatalf("client sees %d tokens, want only their own", len(tokens))
		}
		if _, leaked := tokens[0].(map[string]any)["token"]; leaked {
			t.Fatal("list must not return the secret")
		}
	})

	t.Run("session reports the member's current role", func(t *testing.T) {
		status, body := env.mcpCall(t, clientToken, http.MethodGet, "/v1/mcp/session", nil)
		wantStatus(t, "session", status, http.StatusOK, body)
		if body["role"] != "client" || body["workspace_id"] != workspaceID || body["user_id"] != client.ID {
			t.Fatalf("session = %v", body)
		}
	})

	t.Run("missing, unknown and non-MCP tokens are rejected", func(t *testing.T) {
		for name, token := range map[string]string{
			"missing":      "",
			"unknown":      mcpaccessdomain.TokenPrefix + "AAAAAAAAAAAAAAAAAAAAAAAAAA",
			"wrong prefix": "enclave-dev-gateway-token",
		} {
			status, body := env.mcpCall(t, token, http.MethodGet, "/v1/mcp/session", nil)
			wantStatus(t, name, status, http.StatusUnauthorized, body)
		}
	})

	t.Run("search runs under the caller's visibilities", func(t *testing.T) {
		status, body := env.mcpCall(t, clientToken, http.MethodPost, "/v1/mcp/search", map[string]any{"query": "refunds"})
		wantStatus(t, "client search", status, http.StatusOK, body)
		got := env.library.lastSearch()
		if got.WorkspaceID.String() != workspaceID || !slices.Equal(got.Visibilities, []documentdomain.Visibility{documentdomain.VisibilityClientCommon}) {
			t.Fatalf("client search request = %+v", got)
		}
		if got.Limit != 8 {
			t.Fatalf("default limit = %d, want 8", got.Limit)
		}

		status, body = env.mcpCall(t, staffToken, http.MethodPost, "/v1/mcp/search", map[string]any{"query": "refunds", "limit": 3})
		wantStatus(t, "staff search", status, http.StatusOK, body)
		if got := env.library.lastSearch().Visibilities; len(got) != 2 {
			t.Fatalf("staff visibilities = %v, want internal and client_common", got)
		}
	})

	t.Run("invalid tool arguments are 400", func(t *testing.T) {
		status, body := env.mcpCall(t, clientToken, http.MethodPost, "/v1/mcp/search", map[string]any{"query": ""})
		wantStatus(t, "empty query", status, http.StatusBadRequest, body)
		status, body = env.mcpCall(t, clientToken, http.MethodPost, "/v1/mcp/search", map[string]any{"query": "x", "limit": 21})
		wantStatus(t, "limit too high", status, http.StatusBadRequest, body)
		status, body = env.mcpCall(t, staffToken, http.MethodGet, "/v1/mcp/documents/"+internalID+"?max_chars=abc", nil)
		wantStatus(t, "max_chars not a number", status, http.StatusBadRequest, body)
	})

	t.Run("a rate-limited search is 429 and says to wait", func(t *testing.T) {
		env.library.failSearches(&mcpaccessdomain.RateLimitedError{RetryAfter: 4 * time.Second})
		t.Cleanup(func() { env.library.failSearches(nil) })

		status, body := env.mcpCall(t, clientToken, http.MethodPost, "/v1/mcp/search", map[string]any{"query": "refunds"})

		if status != http.StatusTooManyRequests || errorCode(body) != "rate_limited" {
			t.Fatalf("status %d body %v", status, body)
		}
		// The agent reads "rate limit" in the message as a pause, not a refusal.
		if message := body["error"].(map[string]any)["message"].(string); !strings.Contains(message, "rate limit") ||
			!strings.Contains(message, "4 seconds") {
			t.Fatalf("message %q", message)
		}
	})

	t.Run("clients cannot read internal documents, even by direct call", func(t *testing.T) {
		reads := len(env.library.reads)
		status, body := env.mcpCall(t, clientToken, http.MethodGet, "/v1/mcp/documents/"+internalID, nil)
		wantStatus(t, "client reads internal", status, http.StatusNotFound, body)
		if len(env.library.reads) != reads {
			t.Fatal("the RAG service must not be asked for a document the caller may not read")
		}

		status, body = env.mcpCall(t, staffToken, http.MethodGet, "/v1/mcp/documents/"+internalID+"?max_chars=1000", nil)
		wantStatus(t, "staff reads internal", status, http.StatusOK, body)
		if body["document_id"] != internalID || len(body["sections"].([]any)) != 1 {
			t.Fatalf("document = %v", body)
		}
		if got := env.library.lastRead(); got.MaxChars != 1000 || got.DocumentID.String() != internalID {
			t.Fatalf("read request = %+v", got)
		}
	})

	t.Run("sharing a document lets the client read it on the next call", func(t *testing.T) {
		status, body := staff.do(http.MethodPatch, documentPath(workspaceID, internalID), map[string]string{"visibility": "client_common"})
		wantStatus(t, "share", status, http.StatusOK, body)
		status, body = env.mcpCall(t, clientToken, http.MethodGet, "/v1/mcp/documents/"+internalID, nil)
		wantStatus(t, "client reads shared", status, http.StatusOK, body)
	})

	t.Run("a token only reaches its own workspace", func(t *testing.T) {
		other := staff.createWorkspace("Other")
		otherDoc := staff.uploadDocument(other, "Other.pdf", samplePDF)
		status, body := env.mcpCall(t, staffToken, http.MethodGet, "/v1/mcp/documents/"+otherDoc["id"].(string), nil)
		wantStatus(t, "read other workspace", status, http.StatusNotFound, body)
	})

	t.Run("members cannot revoke each other's tokens", func(t *testing.T) {
		status, body := admin.do(http.MethodDelete, tokensPath+"/"+clientTokenID, nil)
		wantStatus(t, "admin revokes client token", status, http.StatusNotFound, body)
	})

	t.Run("turning MCP access off blocks existing tokens", func(t *testing.T) {
		admin.setMCPAllowed(workspaceID, false)
		status, body := env.mcpCall(t, clientToken, http.MethodPost, "/v1/mcp/search", map[string]any{"query": "refunds"})
		wantStatus(t, "search while off", status, http.StatusForbidden, body)
		admin.setMCPAllowed(workspaceID, true)
	})

	t.Run("revoked token stops working", func(t *testing.T) {
		status, body := client.do(http.MethodDelete, tokensPath+"/"+clientTokenID, nil)
		wantStatus(t, "revoke", status, http.StatusNoContent, body)
		status, body = env.mcpCall(t, clientToken, http.MethodGet, "/v1/mcp/session", nil)
		wantStatus(t, "session after revoke", status, http.StatusUnauthorized, body)
		status, body = client.do(http.MethodDelete, tokensPath+"/"+clientTokenID, nil)
		wantStatus(t, "revoke twice", status, http.StatusNotFound, body)
	})

	t.Run("a demoted member's token gets the new role; a removed member's stops", func(t *testing.T) {
		status, body := admin.do(http.MethodPatch, "/v1/workspaces/"+workspaceID+"/members/"+staff.ID, map[string]string{"role": "client"})
		wantStatus(t, "demote staff", status, http.StatusNoContent, body)
		status, body = env.mcpCall(t, staffToken, http.MethodGet, "/v1/mcp/session", nil)
		wantStatus(t, "session after demotion", status, http.StatusOK, body)
		if body["role"] != "client" {
			t.Fatalf("role = %v, want client", body["role"])
		}

		status, body = admin.do(http.MethodDelete, "/v1/workspaces/"+workspaceID+"/members/"+staff.ID, nil)
		wantStatus(t, "remove staff", status, http.StatusNoContent, body)
		status, body = env.mcpCall(t, staffToken, http.MethodGet, "/v1/mcp/session", nil)
		wantStatus(t, "session after removal", status, http.StatusUnauthorized, body)
	})

	t.Run("a member holds at most five live tokens", func(t *testing.T) {
		for range mcpaccessdomain.MaxActiveTokens {
			client.createMCPToken(workspaceID, "spare")
		}
		status, body := client.do(http.MethodPost, tokensPath, map[string]any{"name": "one too many"})
		wantStatus(t, "sixth token", status, http.StatusConflict, body)
	})
}
