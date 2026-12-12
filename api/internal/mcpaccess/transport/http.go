// Package transport exposes MCP access over HTTP in two groups:
//
//   - token management for the web UI, behind the session cookie:
//     POST/GET /v1/workspaces/{workspaceID}/mcp-tokens, DELETE .../mcp-tokens/{tokenID};
//   - the tool endpoints the MCP server calls, behind an MCP token (Authorization: Bearer):
//     GET /v1/mcp/session, POST /v1/mcp/search, GET /v1/mcp/documents/{documentID}.
//
// The MCP server holds no permissions of its own: it forwards the client's token, and every
// tool endpoint authenticates it again.
package transport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	agentdomain "enclave/api/internal/agent/domain"
	"enclave/api/internal/authn"
	"enclave/api/internal/mcpaccess/app"
	"enclave/api/internal/mcpaccess/domain"
	"enclave/internal/platform/httpserver"
)

// Handler serves the MCP access routes.
type Handler struct {
	service *app.Service
	logger  *slog.Logger
}

// NewHandler returns the HTTP handler for the MCP access routes.
func NewHandler(service *app.Service, logger *slog.Logger) *Handler {
	return &Handler{service: service, logger: logger}
}

// RegisterRoutes adds the token routes behind requireAuth and the tool routes behind an MCP
// token.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, requireAuth httpserver.Middleware) {
	const tokens = "/v1/workspaces/{workspaceID}/mcp-tokens" //nolint:gosec // a route, not a credential
	mux.Handle("POST "+tokens, requireAuth(http.HandlerFunc(h.createToken)))
	mux.Handle("GET "+tokens, requireAuth(http.HandlerFunc(h.listTokens)))
	mux.Handle("DELETE "+tokens+"/{tokenID}", requireAuth(http.HandlerFunc(h.revokeToken)))

	mux.Handle("GET /v1/mcp/session", h.requireToken(h.session))
	mux.Handle("POST /v1/mcp/search", h.requireToken(h.search))
	mux.Handle("GET /v1/mcp/documents/{documentID}", h.requireToken(h.readDocument))
	mux.Handle("POST /v1/mcp/drafts", h.requireToken(h.saveDraft))
}

// --- Token management (web UI) ---

type tokenResponse struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  time.Time  `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// newTokenResponse converts a token into its JSON shape.
func newTokenResponse(t domain.Token) tokenResponse {
	return tokenResponse{ID: t.ID.String(), Name: t.Name, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, LastUsedAt: t.LastUsedAt}
}

// createToken handles POST .../mcp-tokens; the secret is in this response only.
func (h *Handler) createToken(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}
	var body struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"expires_in_days"`
	}
	if err := httpserver.ReadJSON(w, r, &body); err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	token, secret, err := h.service.CreateToken(r.Context(), caller(r), workspaceID, app.CreateTokenInput{
		Name:          body.Name,
		ExpiresInDays: body.ExpiresInDays,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusCreated, struct {
		tokenResponse
		// Token is the secret; it is shown once and cannot be read again.
		Token string `json:"token"`
	}{newTokenResponse(token), secret})
}

// listTokens handles GET .../mcp-tokens: the caller's own live tokens.
func (h *Handler) listTokens(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}
	tokens, err := h.service.ListTokens(r.Context(), caller(r), workspaceID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	items := make([]tokenResponse, len(tokens))
	for i, token := range tokens {
		items[i] = newTokenResponse(token)
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"tokens": items})
}

// revokeToken handles DELETE .../mcp-tokens/{tokenID}.
func (h *Handler) revokeToken(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}
	tokenID, ok := pathID(w, r, "tokenID")
	if !ok {
		return
	}
	if err := h.service.RevokeToken(r.Context(), caller(r), workspaceID, tokenID); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- Tool endpoints (MCP server) ---

// sessionHandler is a handler that runs with an authenticated MCP session.
type sessionHandler func(w http.ResponseWriter, r *http.Request, session domain.Session)

// requireToken authenticates the bearer MCP token on every request and passes the session on.
func (h *Handler) requireToken(next sessionHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secret, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !found {
			w.Header().Set("WWW-Authenticate", `Bearer realm="enclave-mcp"`)
			httpserver.WriteError(w, r, http.StatusUnauthorized, "invalid_token", domain.ErrInvalidToken.Error())
			return
		}
		session, err := h.service.Authenticate(r.Context(), secret)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		next(w, r, session)
	})
}

type sessionResponse struct {
	WorkspaceID string `json:"workspace_id"`
	UserID      string `json:"user_id"`
	Role        string `json:"role"`
	TokenID     string `json:"token_id"`
	// Kind is "client" or "agent"; the MCP server offers the save_draft tool to agent tokens only.
	Kind   string `json:"kind"`
	TaskID string `json:"task_id,omitempty"`
}

// session handles GET /v1/mcp/session: who the token belongs to, for the MCP server's verifier.
func (h *Handler) session(w http.ResponseWriter, _ *http.Request, session domain.Session) {
	httpserver.WriteJSON(w, http.StatusOK, sessionResponse{
		WorkspaceID: session.WorkspaceID.String(),
		UserID:      session.UserID.String(),
		Role:        string(session.Role),
		TokenID:     session.TokenID.String(),
		Kind:        string(session.Kind),
		TaskID:      optionalID(session.TaskID),
	})
}

type passageResponse struct {
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Page       int     `json:"page,omitempty"`
	Section    string  `json:"section,omitempty"`
	Text       string  `json:"text"`
	Score      float32 `json:"score"`
}

// search handles POST /v1/mcp/search {query, limit}.
func (h *Handler) search(w http.ResponseWriter, r *http.Request, session domain.Session) {
	var body struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := httpserver.ReadJSON(w, r, &body); err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	passages, err := h.service.Search(r.Context(), session, app.SearchInput{
		Query:     body.Query,
		Limit:     body.Limit,
		RequestID: httpserver.RequestIDFrom(r.Context()),
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	items := make([]passageResponse, len(passages))
	for i, p := range passages {
		items[i] = passageResponse{
			DocumentID: p.DocumentID.String(), Title: p.Title, Page: p.Page,
			Section: p.Section, Text: p.Text, Score: p.Score,
		}
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"passages": items})
}

type sectionResponse struct {
	Page    int    `json:"page,omitempty"`
	Heading string `json:"heading,omitempty"`
	Text    string `json:"text"`
}

type documentTextResponse struct {
	DocumentID string            `json:"document_id"`
	Title      string            `json:"title"`
	Sections   []sectionResponse `json:"sections"`
	Truncated  bool              `json:"truncated"`
}

// readDocument handles GET /v1/mcp/documents/{documentID}?max_chars=N.
func (h *Handler) readDocument(w http.ResponseWriter, r *http.Request, session domain.Session) {
	documentID, ok := pathID(w, r, "documentID")
	if !ok {
		return
	}
	maxChars := 0
	if raw := r.URL.Query().Get("max_chars"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", "max_chars must be a number")
			return
		}
		maxChars = n
	}

	text, err := h.service.ReadDocument(r.Context(), session, app.ReadInput{
		DocumentID: documentID,
		MaxChars:   maxChars,
		RequestID:  httpserver.RequestIDFrom(r.Context()),
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	response := documentTextResponse{
		DocumentID: text.DocumentID.String(),
		Title:      text.Title,
		Sections:   make([]sectionResponse, len(text.Sections)),
		Truncated:  text.Truncated,
	}
	for i, s := range text.Sections {
		response.Sections[i] = sectionResponse{Page: s.Page, Heading: s.Heading, Text: s.Text}
	}
	httpserver.WriteJSON(w, http.StatusOK, response)
}

// saveDraft handles POST /v1/mcp/drafts {task_id, action_id, title, content}: the agent's one
// write action, executed only with an approval of exactly these inputs (agent context).
func (h *Handler) saveDraft(w http.ResponseWriter, r *http.Request, session domain.Session) {
	var body struct {
		TaskID   string `json:"task_id"`
		ActionID string `json:"action_id"`
		Title    string `json:"title"`
		Content  string `json:"content"`
	}
	if err := httpserver.ReadJSON(w, r, &body); err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	taskID, err := uuid.Parse(body.TaskID)
	if err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", "task_id must be a UUID")
		return
	}
	documentID, replayed, err := h.service.SaveDraft(r.Context(), session, app.SaveDraftInput{
		TaskID: taskID, ActionID: body.ActionID, Title: body.Title, Content: body.Content,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"document_id": documentID.String(), "replayed": replayed})
}

// --- Helpers ---

// pathID parses a UUID path value; an invalid one is reported as not found.
func pathID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
		return uuid.UUID{}, false
	}
	return id, true
}

// writeError maps MCP access errors to HTTP responses. Unexpected errors are logged once here.
func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var rateLimited *domain.RateLimitedError
	switch {
	case r.Context().Err() != nil:
		return // the caller left
	case errors.As(err, &rateLimited):
		w.Header().Set("Retry-After", strconv.Itoa(domain.RetrySeconds(rateLimited.RetryAfter)))
		httpserver.WriteError(w, r, http.StatusTooManyRequests, "rate_limited", rateLimited.Error())
	case errors.Is(err, domain.ErrInvalidToken):
		w.Header().Set("WWW-Authenticate", `Bearer realm="enclave-mcp", error="invalid_token"`)
		httpserver.WriteError(w, r, http.StatusUnauthorized, "invalid_token", domain.ErrInvalidToken.Error())
	case errors.Is(err, domain.ErrAgentOnly):
		httpserver.WriteError(w, r, http.StatusForbidden, "agent_only", domain.ErrAgentOnly.Error())
	case errors.Is(err, agentdomain.ErrApprovalRequired):
		httpserver.WriteError(w, r, http.StatusForbidden, "approval_required", agentdomain.ErrApprovalRequired.Error())
	case errors.Is(err, agentdomain.ErrForbidden):
		httpserver.WriteError(w, r, http.StatusForbidden, "forbidden", "your role does not allow adding documents")
	case errors.Is(err, agentdomain.ErrTaskCancelled):
		httpserver.WriteError(w, r, http.StatusConflict, "task_cancelled", agentdomain.ErrTaskCancelled.Error())
	case errors.Is(err, agentdomain.ErrInvalidInput):
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, agentdomain.ErrNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, domain.ErrMCPNotAllowed):
		httpserver.WriteError(w, r, http.StatusForbidden, "mcp_not_allowed", domain.ErrMCPNotAllowed.Error())
	case errors.Is(err, domain.ErrInvalidInput):
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, domain.ErrNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, domain.ErrTooManyTokens):
		httpserver.WriteError(w, r, http.StatusConflict, "too_many_tokens", domain.ErrTooManyTokens.Error())
	case errors.Is(err, domain.ErrToolUnavailable), errors.Is(err, context.DeadlineExceeded):
		h.logError(r, err)
		httpserver.WriteError(w, r, http.StatusBadGateway, "tool_unavailable", domain.ErrToolUnavailable.Error())
	default:
		h.logError(r, err)
		httpserver.WriteError(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

// logError logs an unexpected error once, with the request ID.
func (h *Handler) logError(r *http.Request, err error) {
	h.logger.ErrorContext(r.Context(), "mcp access request failed",
		slog.String("request_id", httpserver.RequestIDFrom(r.Context())),
		slog.Any("err", err),
	)
}

// optionalID formats id, or returns "" for nil.
func optionalID(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

// caller returns the authenticated user that requireAuth put in the request context.
func caller(r *http.Request) authn.Principal {
	principal, _ := authn.PrincipalFrom(r.Context())
	return principal
}
