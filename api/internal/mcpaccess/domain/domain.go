// Package domain holds MCP access tokens: personal credentials a workspace member creates so an
// MCP client (Claude Desktop, an IDE, the Part 7 agent) can search and read the workspace's
// documents on their behalf.
//
// A token is bound to one member in one workspace. It carries no permissions of its own: every
// call looks up the member's current role and the workspace's policy, so removing the member,
// demoting them or turning MCP access off takes effect on the next tool call.
package domain

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	workspacedomain "enclave/api/internal/workspace/domain"
)

const (
	// TokenPrefix marks Enclave MCP tokens, so secret scanners and people recognise a leaked one.
	TokenPrefix = "enc_mcp_" //nolint:gosec // a public prefix, not a credential
	// DefaultTokenTTL is used when the member does not choose a lifetime.
	DefaultTokenTTL = 30 * 24 * time.Hour
	// MaxTokenTTL bounds how long a leaked token can be used.
	MaxTokenTTL = 90 * 24 * time.Hour
	// MaxActiveTokens bounds how many live client tokens one member holds in one workspace.
	MaxActiveTokens = 5
	// AgentTokenTTL is the lifetime of a token minted for one agent run. The Core API mints a
	// new one on every start and resume, so a run never holds a long-lived credential.
	AgentTokenTTL = 30 * time.Minute
	maxNameLength = 100
)

// TokenKind says who holds a token.
type TokenKind string

const (
	// KindClient is a member's own MCP client (Claude Desktop, an IDE); it needs the
	// workspace's mcp_clients_allowed switch.
	KindClient TokenKind = "client"
	// KindAgent is minted by the Core API for one agent task. The agent's model calls go through
	// the LLM Gateway and its provider policy, so the external-client switch does not apply.
	KindAgent TokenKind = "agent"
)

// Token is an MCP access token without its secret; only the secret's hash is stored.
type Token struct {
	ID          uuid.UUID
	WorkspaceID uuid.UUID
	UserID      uuid.UUID
	// Name tells the member which client uses it, e.g. "Claude Desktop on laptop".
	Name       string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	LastUsedAt *time.Time
	Kind       TokenKind
	// TaskID is the agent task an agent token was minted for; nil for client tokens.
	TaskID *uuid.UUID
}

// Session is who is calling through an MCP token, resolved fresh on every request.
type Session struct {
	TokenID     uuid.UUID
	WorkspaceID uuid.UUID
	UserID      uuid.UUID
	// Role is the member's role now, not when the token was created.
	Role   workspacedomain.Role
	Kind   TokenKind
	TaskID *uuid.UUID
}

// Passage is a search hit: a piece of a document the caller may read.
type Passage struct {
	DocumentID uuid.UUID
	Title      string
	Page       int
	Section    string
	Text       string
	Score      float32
}

// Section is part of a document's text: one PDF page or the text under one heading.
type Section struct {
	Page    int
	Heading string
	Text    string
}

// DocumentText is a document's extracted text, possibly cut short.
type DocumentText struct {
	DocumentID uuid.UUID
	Title      string
	Sections   []Section
	Truncated  bool
}

var (
	// ErrInvalidInput wraps a message the caller can act on; the message is safe to show.
	ErrInvalidInput = errors.New("invalid input")
	// ErrNotFound covers tokens and documents the caller may not see.
	ErrNotFound = errors.New("not found")
	// ErrInvalidToken is returned for an unknown, expired or revoked token, or one whose owner
	// is no longer a member. The cases are not told apart.
	ErrInvalidToken = errors.New("invalid or expired token")
	// ErrMCPNotAllowed is returned while the workspace's admins have not allowed MCP clients.
	ErrMCPNotAllowed = errors.New("this workspace does not allow MCP clients")
	// ErrTooManyTokens is returned when the member already holds MaxActiveTokens live tokens.
	ErrTooManyTokens = errors.New("too many active tokens; revoke one first")
	// ErrAgentOnly is returned when a tool meant for one agent task is called with another token.
	ErrAgentOnly = errors.New("only the agent run of this task may call this tool")
	// ErrToolUnavailable is returned when the RAG service cannot serve a tool call.
	ErrToolUnavailable = errors.New("document tools are unavailable, try again later")
)

// RateLimitedError is returned when the workspace has used up its share of model calls for
// now (a search embeds the query through the LLM Gateway, which limits each workspace).
// Calling again after RetryAfter may succeed.
type RateLimitedError struct {
	RetryAfter time.Duration
}

// Error says how long to wait, in whole seconds. MCP clients show it to the model, and the
// agent recognises "rate limit" in it as a pause rather than a refusal.
func (e *RateLimitedError) Error() string {
	return "the workspace rate limit was reached; try again in " + inSeconds(e.RetryAfter)
}

// RetrySeconds rounds a wait up to whole seconds, at least one, as Retry-After expects.
func RetrySeconds(wait time.Duration) int {
	return max(1, int(math.Ceil(wait.Seconds())))
}

// inSeconds words a wait as "1 second" or "N seconds", rounded up as RetrySeconds does.
func inSeconds(wait time.Duration) string {
	if seconds := RetrySeconds(wait); seconds != 1 {
		return fmt.Sprintf("%d seconds", seconds)
	}
	return "1 second"
}

// CleanName trims name and checks it is 1 to 100 characters.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxNameLength {
		return "", invalidInput("name must be 1-100 characters")
	}
	return name, nil
}

// TokenTTL returns the lifetime for a requested number of days; 0 means the default.
func TokenTTL(days int) (time.Duration, error) {
	if days == 0 {
		return DefaultTokenTTL, nil
	}
	ttl := time.Duration(days) * 24 * time.Hour
	if days < 0 || ttl > MaxTokenTTL {
		return 0, invalidInput("expires_in_days must be 1-90")
	}
	return ttl, nil
}

// HasTokenPrefix reports whether secret looks like an Enclave MCP token. It lets the server
// reject other bearer tokens (a session JWT, a gateway token) before touching the database.
func HasTokenPrefix(secret string) bool {
	return strings.HasPrefix(secret, TokenPrefix) && len(secret) > len(TokenPrefix)
}

// invalidInput wraps ErrInvalidInput with a message for the caller.
func invalidInput(message string) error {
	return fmt.Errorf("%w: %s", ErrInvalidInput, message)
}
