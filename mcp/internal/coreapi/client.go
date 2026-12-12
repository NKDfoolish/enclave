// Package coreapi calls the Core API's MCP endpoints on behalf of an MCP client. It forwards
// the client's own token on every call and holds no credentials of its own, so the MCP server
// can never read more than the member behind the token.
package coreapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"enclave/internal/platform/telemetry"
)

// maxResponseBytes bounds a Core API response; a 200,000-character document fits easily.
const maxResponseBytes = 4 << 20

// ErrUnauthorized is returned when the Core API rejects the token (401).
var ErrUnauthorized = errors.New("token rejected")

// APIError is a Core API error response other than 401. Message is safe to show the client.
type APIError struct {
	Status  int
	Code    string
	Message string
}

// Error returns the Core API's code and message.
func (e *APIError) Error() string {
	return fmt.Sprintf("core api %d %s: %s", e.Status, e.Code, e.Message)
}

// Client calls the Core API over HTTP.
type Client struct {
	baseURL    string
	httpClient *http.Client
}

// New returns a Client for the Core API at baseURL, e.g. "http://localhost:8080".
func New(baseURL string, timeout time.Duration) *Client {
	return &Client{baseURL: baseURL, httpClient: &http.Client{
		Timeout:   timeout,
		Transport: telemetry.TracedTransport(http.DefaultTransport),
	}}
}

// Session is the member behind a token, as the Core API resolves it now.
type Session struct {
	WorkspaceID string `json:"workspace_id"`
	UserID      string `json:"user_id"`
	Role        string `json:"role"`
	TokenID     string `json:"token_id"`
	// Kind is "client" for a member's personal token, "agent" for a token minted for one agent
	// task (TaskID).
	Kind   string `json:"kind"`
	TaskID string `json:"task_id,omitempty"`
}

// Passage is a search hit.
type Passage struct {
	DocumentID string  `json:"document_id"`
	Title      string  `json:"title"`
	Page       int     `json:"page,omitempty"`
	Section    string  `json:"section,omitempty"`
	Text       string  `json:"text"`
	Score      float32 `json:"score"`
}

// Section is one page or headed part of a document.
type Section struct {
	Page    int    `json:"page,omitempty"`
	Heading string `json:"heading,omitempty"`
	Text    string `json:"text"`
}

// Document is a document's text.
type Document struct {
	DocumentID string    `json:"document_id"`
	Title      string    `json:"title"`
	Sections   []Section `json:"sections"`
	Truncated  bool      `json:"truncated"`
}

// Session returns who the token belongs to, or ErrUnauthorized.
func (c *Client) Session(ctx context.Context, token string) (Session, error) {
	var session Session
	err := c.call(ctx, token, "", http.MethodGet, "/v1/mcp/session", nil, &session)
	return session, err
}

// Search returns passages relevant to query from documents the token's member may read.
func (c *Client) Search(ctx context.Context, token, requestID, query string, limit int) ([]Passage, error) {
	var body struct {
		Passages []Passage `json:"passages"`
	}
	payload := map[string]any{"query": query, "limit": limit}
	err := c.call(ctx, token, requestID, http.MethodPost, "/v1/mcp/search", payload, &body)
	return body.Passages, err
}

// Document returns a document's text, cut at maxChars (0 means the Core API's default).
func (c *Client) Document(ctx context.Context, token, requestID, documentID string, maxChars int) (Document, error) {
	path := "/v1/mcp/documents/" + url.PathEscape(documentID)
	if maxChars > 0 {
		path += "?max_chars=" + strconv.Itoa(maxChars)
	}
	var document Document
	err := c.call(ctx, token, requestID, http.MethodGet, path, nil, &document)
	return document, err
}

// Draft is the document a save_draft call created, or found because it already existed.
type Draft struct {
	DocumentID string `json:"document_id"`
	Replayed   bool   `json:"replayed"`
}

// SaveDraft saves an approved draft for an agent task. The Core API refuses it unless the
// owner approved exactly this action with exactly this title and content.
func (c *Client) SaveDraft(ctx context.Context, token, requestID, taskID, actionID, title, content string) (Draft, error) {
	payload := map[string]string{"task_id": taskID, "action_id": actionID, "title": title, "content": content}
	var draft Draft
	err := c.call(ctx, token, requestID, http.MethodPost, "/v1/mcp/drafts", payload, &draft)
	return draft, err
}

// call sends one request with the client's token and decodes a 2xx JSON response into out.
func (c *Client) call(ctx context.Context, token, requestID, method, path string, payload, out any) error {
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return fmt.Errorf("encode request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("call core api %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("read core api response: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return ErrUnauthorized
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return newAPIError(resp.StatusCode, raw)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode core api response: %w", err)
	}
	return nil
}

// newAPIError reads the Core API's {"error": {"code", "message"}} body.
func newAPIError(status int, raw []byte) *APIError {
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil || body.Error.Code == "" {
		return &APIError{Status: status, Code: "unexpected_response", Message: http.StatusText(status)}
	}
	return &APIError{Status: status, Code: body.Error.Code, Message: body.Error.Message}
}
