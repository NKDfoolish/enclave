// Package tools is Enclave's MCP server: two read-only tools, search_documents and
// get_document, served over the streamable HTTP transport behind a bearer token. Tokens minted
// for an agent task (Part 7) also see save_draft, the agent's one write action.
//
// The server decides nothing about access. The verifier asks the Core API who the token
// belongs to (and rejects it if revoked, expired, or the workspace turned MCP off); each tool
// then forwards the same token to the Core API, which checks the member's role again.
package tools

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"enclave/mcp/internal/coreapi"
)

// sessionTTL is how long the SDK may treat a verified token as valid within one HTTP request.
// Every request is verified again, so this only satisfies the SDK's expiry check.
const sessionTTL = time.Minute

// Keys of auth.TokenInfo.Extra: the raw token (forwarded by tools) and the token's kind.
const (
	tokenKey = "token"
	kindKey  = "kind"
)

// kindAgent is the kind of a token minted for one agent task.
const kindAgent = "agent"

// Core is the Core API as the tools use it.
type Core interface {
	Session(ctx context.Context, token string) (coreapi.Session, error)
	Search(ctx context.Context, token, requestID, query string, limit int) ([]coreapi.Passage, error)
	Document(ctx context.Context, token, requestID, documentID string, maxChars int) (coreapi.Document, error)
	SaveDraft(ctx context.Context, token, requestID, taskID, actionID, title, content string) (coreapi.Draft, error)
}

// Handler returns the /mcp endpoint: bearer-token check, then the MCP streamable HTTP transport.
func Handler(core Core, logger *slog.Logger) http.Handler {
	clientServer := NewServer(core, logger)
	agentServer := NewAgentServer(core, logger)
	// The token was verified before this runs, so its kind picks the tool list: MCP clients never
	// see save_draft, and the Core API refuses it for them anyway.
	serverFor := func(r *http.Request) *mcp.Server {
		if info := auth.TokenInfoFromContext(r.Context()); info != nil && info.Extra[kindKey] == kindAgent {
			return agentServer
		}
		return clientServer
	}
	transport := mcp.NewStreamableHTTPHandler(serverFor, &mcp.StreamableHTTPOptions{
		// Stateless: no session kept between requests, so any replica can serve any request,
		// and nothing about the caller is cached; each request carries and re-proves its token.
		Stateless: true,
		Logger:    logger,
	})
	return auth.RequireBearerToken(Verifier(core), nil)(transport)
}

// Verifier checks a bearer token with the Core API on every HTTP request.
func Verifier(core Core) auth.TokenVerifier {
	return func(ctx context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		session, err := core.Session(ctx, token)
		if errors.Is(err, coreapi.ErrUnauthorized) {
			return nil, auth.ErrInvalidToken
		}
		var apiErr *coreapi.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusForbidden {
			// MCP access turned off: the token cannot be used, so the client must stop.
			return nil, fmt.Errorf("%w: %s", auth.ErrInvalidToken, apiErr.Message)
		}
		if err != nil {
			return nil, fmt.Errorf("verify token: %w", err)
		}
		return &auth.TokenInfo{
			// UserID lets the SDK refuse a session continued by a different user.
			UserID:     session.UserID,
			Expiration: time.Now().Add(sessionTTL),
			Extra: map[string]any{
				tokenKey:       token,
				"workspace_id": session.WorkspaceID,
				"role":         session.Role,
				kindKey:        session.Kind,
			},
		}, nil
	}
}

// NewServer builds the MCP server with Enclave's tools.
func NewServer(core Core, logger *slog.Logger) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: "enclave", Title: "Enclave documents", Version: "0.6.0"}, &mcp.ServerOptions{
		Instructions: "Search and read the documents of one Enclave workspace, with the permissions of " +
			"the member who created the token. Search first, then read a document by its document_id " +
			"when a passage is not enough. Cite document titles and pages in answers.",
	})
	t := &toolset{core: core, logger: logger}
	// The tools only reach Enclave's own documents, never the internet.
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: new(bool)}
	mcp.AddTool(server, &mcp.Tool{
		Name:  "search_documents",
		Title: "Search documents",
		Description: "Find the passages most relevant to a query in the workspace's documents you may read. " +
			"Returns up to `limit` passages, best first, with document_id, title, page and a relevance score. " +
			"An empty list means nothing relevant was found.",
		Annotations: readOnly,
	}, t.search)
	mcp.AddTool(server, &mcp.Tool{
		Name:  "get_document",
		Title: "Read a document",
		Description: "Return the text of one document by document_id (from search_documents), as sections " +
			"(one per PDF page or heading). Long documents are cut at max_chars and marked truncated.",
		Annotations: readOnly,
	}, t.getDocument)
	return server
}

// NewAgentServer builds the server agent tokens see: the read tools plus save_draft.
func NewAgentServer(core Core, logger *slog.Logger) *mcp.Server {
	server := NewServer(core, logger)
	t := &toolset{core: core, logger: logger}
	mcp.AddTool(server, &mcp.Tool{
		Name:  "save_draft",
		Title: "Save an approved draft",
		Description: "Save a draft as an internal document of the workspace. It runs only after the user " +
			"approved this action_id with exactly this title and content; otherwise it fails with " +
			"\"approval_required\". Saving the same approved draft again returns the same document.",
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true, DestructiveHint: new(bool), OpenWorldHint: new(bool)},
	}, t.saveDraft)
	return server
}

// toolset holds what the tool handlers share.
type toolset struct {
	core   Core
	logger *slog.Logger
}

// SearchInput is the search_documents arguments.
type SearchInput struct {
	Query string `json:"query" jsonschema:"what to look for, in natural language"`
	Limit int    `json:"limit,omitempty" jsonschema:"most passages to return, 1-20 (default 8)"`
}

// SearchOutput is the search_documents result.
type SearchOutput struct {
	Passages []coreapi.Passage `json:"passages"`
}

// search handles a search_documents call.
func (t *toolset) search(ctx context.Context, req *mcp.CallToolRequest, in SearchInput) (*mcp.CallToolResult, SearchOutput, error) {
	started := time.Now()
	token, requestID := callerOf(req)
	passages, err := t.core.Search(ctx, token, requestID, in.Query, in.Limit)
	t.logCall(ctx, "search_documents", requestID, started, err)
	if err != nil {
		return nil, SearchOutput{}, toolError(err)
	}
	return nil, SearchOutput{Passages: passages}, nil
}

// DocumentInput is the get_document arguments.
type DocumentInput struct {
	DocumentID string `json:"document_id" jsonschema:"the document_id from a search_documents result"`
	MaxChars   int    `json:"max_chars,omitempty" jsonschema:"most characters of text to return, 1-200000 (default 50000)"`
}

// getDocument handles a get_document call.
func (t *toolset) getDocument(ctx context.Context, req *mcp.CallToolRequest, in DocumentInput) (*mcp.CallToolResult, coreapi.Document, error) {
	started := time.Now()
	token, requestID := callerOf(req)
	document, err := t.core.Document(ctx, token, requestID, in.DocumentID, in.MaxChars)
	t.logCall(ctx, "get_document", requestID, started, err)
	if err != nil {
		return nil, coreapi.Document{}, toolError(err)
	}
	return nil, document, nil
}

// DraftInput is the save_draft arguments.
type DraftInput struct {
	TaskID   string `json:"task_id" jsonschema:"the agent task the approval belongs to"`
	ActionID string `json:"action_id" jsonschema:"the approved action's id"`
	Title    string `json:"title" jsonschema:"the approved document title"`
	Content  string `json:"content" jsonschema:"the approved document text (markdown)"`
}

// saveDraft handles a save_draft call.
func (t *toolset) saveDraft(ctx context.Context, req *mcp.CallToolRequest, in DraftInput) (*mcp.CallToolResult, coreapi.Draft, error) {
	started := time.Now()
	token, requestID := callerOf(req)
	draft, err := t.core.SaveDraft(ctx, token, requestID, in.TaskID, in.ActionID, in.Title, in.Content)
	t.logCall(ctx, "save_draft", requestID, started, err)
	if err != nil {
		return nil, coreapi.Draft{}, toolError(err)
	}
	return nil, draft, nil
}

// callerOf returns the verified token and the request ID of the HTTP request carrying the call.
func callerOf(req *mcp.CallToolRequest) (token, requestID string) {
	if req.Extra == nil {
		return "", ""
	}
	if req.Extra.TokenInfo != nil {
		token, _ = req.Extra.TokenInfo.Extra[tokenKey].(string)
	}
	if req.Extra.Header != nil {
		requestID = req.Extra.Header.Get("X-Request-ID")
	}
	return token, requestID
}

// toolError turns a Core API failure into the message the model sees. The SDK returns it as a
// tool result with isError set, so the model can read it and try something else.
func toolError(err error) error {
	var apiErr *coreapi.APIError
	switch {
	case errors.Is(err, coreapi.ErrUnauthorized):
		return errors.New("access was revoked; ask the user for a new token")
	case errors.As(err, &apiErr) && apiErr.Status < http.StatusInternalServerError:
		return errors.New(apiErr.Message)
	default:
		return errors.New("the document service is unavailable, try again later")
	}
}

// logCall logs one tool call without its arguments: queries and document text stay private.
func (t *toolset) logCall(ctx context.Context, tool, requestID string, started time.Time, err error) {
	attrs := []any{
		slog.String("tool", tool),
		slog.String("request_id", requestID),
		slog.Duration("duration", time.Since(started)),
	}
	var apiErr *coreapi.APIError
	switch {
	case err == nil:
		t.logger.InfoContext(ctx, "tool call", attrs...)
	case errors.Is(err, coreapi.ErrUnauthorized), errors.As(err, &apiErr) && apiErr.Status < http.StatusInternalServerError:
		t.logger.InfoContext(ctx, "tool call refused", append(attrs, slog.Any("err", err))...)
	default:
		t.logger.ErrorContext(ctx, "tool call failed", append(attrs, slog.Any("err", err))...)
	}
}
