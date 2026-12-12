// Package app implements MCP access: members manage personal tokens in the web UI, and MCP
// clients use a token to search and read documents with exactly the member's permissions.
//
// Access is decided here, never in the MCP server or the RAG service:
//   - a token is checked by hash, expiry and revocation, then the owner's membership and role
//     are looked up again, so a removed or demoted member loses access on the next call;
//   - the workspace's admins must have allowed MCP clients (AI settings), checked every call;
//   - search runs under the visibilities the role may read, and reading a whole document goes
//     through the document context's GetDocument, the same check as the web download.
package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/auditlog"
	"enclave/api/internal/authn"
	documentdomain "enclave/api/internal/document/domain"
	"enclave/api/internal/mcpaccess/domain"
	workspacedomain "enclave/api/internal/workspace/domain"
	"enclave/internal/platform/outbox"
	"enclave/internal/platform/securetoken"
)

const (
	maxQueryLength    = 4000
	defaultSearchSize = 8
	maxSearchSize     = 20
	// DefaultDocumentChars is how much text get_document returns when the client does not say.
	DefaultDocumentChars = 50_000
	maxDocumentChars     = 200_000
)

// Memberships is the part of the workspace context MCP access depends on.
type Memberships interface {
	MemberRole(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (workspacedomain.Role, error)
}

// Policies tells whether a workspace lets MCP clients connect.
type Policies interface {
	MCPClientsAllowed(ctx context.Context, workspaceID uuid.UUID) (bool, error)
}

// Documents is the part of the document context MCP access depends on.
type Documents interface {
	GetDocument(ctx context.Context, caller authn.Principal, workspaceID, documentID uuid.UUID) (documentdomain.Document, error)
}

// SearchRequest is a search the RAG service runs under the given visibilities.
type SearchRequest struct {
	WorkspaceID  uuid.UUID
	Visibilities []documentdomain.Visibility
	Query        string
	Limit        int
	RequestID    string
}

// TextRequest asks the RAG service for one document's text.
type TextRequest struct {
	WorkspaceID  uuid.UUID
	DocumentID   uuid.UUID
	Visibilities []documentdomain.Visibility
	MaxChars     int
	RequestID    string
}

// Library is the RAG service's read-only document access.
type Library interface {
	Search(ctx context.Context, req SearchRequest) ([]domain.Passage, error)
	DocumentText(ctx context.Context, req TextRequest) (domain.DocumentText, error)
}

// Drafts executes an approved save_draft (the agent context).
type Drafts interface {
	ExecuteApprovedDraft(ctx context.Context, in DraftInput) (documentID uuid.UUID, replayed bool, err error)
}

// DraftInput is a save_draft call from an agent run, already tied to its member and task.
type DraftInput struct {
	UserID      uuid.UUID
	WorkspaceID uuid.UUID
	TaskID      uuid.UUID
	ActionID    string
	Title       string
	Content     string
}

// Repository stores tokens. Methods on a member's tokens take the workspace and the owner, so a
// query can never touch another member's token.
type Repository interface {
	// CreateToken enqueues jobs (an audit event) in the same transaction as the insert.
	CreateToken(ctx context.Context, token domain.Token, hash []byte, jobs ...outbox.Job) (domain.Token, error)
	ActiveTokens(ctx context.Context, workspaceID, userID uuid.UUID, now time.Time) ([]domain.Token, error)
	CountActiveTokens(ctx context.Context, workspaceID, userID uuid.UUID, now time.Time) (int, error)
	// RevokeToken returns domain.ErrNotFound if no live token matches.
	RevokeToken(ctx context.Context, workspaceID, userID, tokenID uuid.UUID, now time.Time, audit outbox.Job) error
	// ActiveTokenByHash returns domain.ErrNotFound for an unknown, expired or revoked token.
	ActiveTokenByHash(ctx context.Context, hash []byte, now time.Time) (domain.Token, error)
	// RevokeTaskTokens ends every token minted for an agent task.
	RevokeTaskTokens(ctx context.Context, workspaceID, taskID uuid.UUID, now time.Time) error
	// TouchToken records a use; it writes at most once a minute per token.
	TouchToken(ctx context.Context, tokenID uuid.UUID, now time.Time) error
}

// Service is the MCP access use cases.
type Service struct {
	memberships Memberships
	policies    Policies
	documents   Documents
	library     Library
	drafts      Drafts
	repo        Repository
	now         func() time.Time
}

// NewService builds the MCP access service from its ports.
func NewService(memberships Memberships, policies Policies, documents Documents, library Library, repo Repository) *Service {
	return &Service{
		memberships: memberships,
		policies:    policies,
		documents:   documents,
		library:     library,
		repo:        repo,
		now:         time.Now,
	}
}

// SetDrafts connects the agent context, which is built after this one because it mints tokens
// here. Until it is set, save_draft is refused.
func (s *Service) SetDrafts(drafts Drafts) {
	s.drafts = drafts
}

// SaveDraftInput is a save_draft tool call.
type SaveDraftInput struct {
	TaskID   uuid.UUID
	ActionID string
	Title    string
	Content  string
}

// SaveDraft runs an approved save_draft for the agent. Only an agent token minted for this very
// task may call it; client tokens (a member's own MCP client) never can, whatever their role.
func (s *Service) SaveDraft(ctx context.Context, session domain.Session, in SaveDraftInput) (uuid.UUID, bool, error) {
	if session.Kind != domain.KindAgent || session.TaskID == nil || *session.TaskID != in.TaskID {
		return uuid.Nil, false, domain.ErrAgentOnly
	}
	if s.drafts == nil {
		return uuid.Nil, false, domain.ErrToolUnavailable
	}
	return s.drafts.ExecuteApprovedDraft(ctx, DraftInput{
		UserID:      session.UserID,
		WorkspaceID: session.WorkspaceID,
		TaskID:      in.TaskID,
		ActionID:    in.ActionID,
		Title:       in.Title,
		Content:     in.Content,
	})
}

// CreateTokenInput is what a member sends to create a token.
type CreateTokenInput struct {
	Name          string
	ExpiresInDays int // 0 means domain.DefaultTokenTTL
}

// CreateToken issues a token for the caller in a workspace that allows MCP clients. The secret
// is returned once; only its hash is stored.
func (s *Service) CreateToken(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID, in CreateTokenInput) (domain.Token, string, error) {
	if _, err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return domain.Token{}, "", err
	}
	if err := s.requireAllowed(ctx, workspaceID); err != nil {
		return domain.Token{}, "", err
	}
	name, err := domain.CleanName(in.Name)
	if err != nil {
		return domain.Token{}, "", err
	}
	ttl, err := domain.TokenTTL(in.ExpiresInDays)
	if err != nil {
		return domain.Token{}, "", err
	}

	now := s.now()
	active, err := s.repo.CountActiveTokens(ctx, workspaceID, caller.UserID, now)
	if err != nil {
		return domain.Token{}, "", fmt.Errorf("count tokens: %w", err)
	}
	if active >= domain.MaxActiveTokens {
		return domain.Token{}, "", domain.ErrTooManyTokens
	}

	// Agent tokens are not audited: one is minted per run, and the task records the run.
	audit, err := auditlog.NewJob(auditlog.Event{
		WorkspaceID: workspaceID, ActorID: caller.UserID, Action: auditlog.ActionMCPTokenCreated,
		TargetType: "mcp_token", TargetID: name,
		Details: map[string]string{"expires_at": now.Add(ttl).UTC().Format(time.RFC3339)},
	})
	if err != nil {
		return domain.Token{}, "", err
	}
	random, _ := securetoken.New()
	secret := domain.TokenPrefix + random
	token, err := s.repo.CreateToken(ctx, domain.Token{
		WorkspaceID: workspaceID,
		UserID:      caller.UserID,
		Name:        name,
		ExpiresAt:   now.Add(ttl),
		Kind:        domain.KindClient,
	}, securetoken.Hash(secret), audit)
	if err != nil {
		return domain.Token{}, "", fmt.Errorf("create token: %w", err)
	}
	return token, secret, nil
}

// CreateAgentToken mints a short-lived token for one run of an agent task: the agent reads
// documents through the MCP server with it, as the task's owner. It is called on every start and
// resume, so it is also where the owner's membership is checked again after a pause.
func (s *Service) CreateAgentToken(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID) (string, error) {
	if _, err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return "", err
	}
	random, _ := securetoken.New()
	secret := domain.TokenPrefix + random
	_, err := s.repo.CreateToken(ctx, domain.Token{
		WorkspaceID: workspaceID,
		UserID:      caller.UserID,
		Name:        "agent task " + taskID.String(),
		ExpiresAt:   s.now().Add(domain.AgentTokenTTL),
		Kind:        domain.KindAgent,
		TaskID:      &taskID,
	}, securetoken.Hash(secret))
	if err != nil {
		return "", fmt.Errorf("create agent token: %w", err)
	}
	return secret, nil
}

// RevokeTaskTokens ends every token of an agent task, so a cancelled run cannot read or act
// any more, even if it is still running somewhere.
func (s *Service) RevokeTaskTokens(ctx context.Context, workspaceID, taskID uuid.UUID) error {
	if err := s.repo.RevokeTaskTokens(ctx, workspaceID, taskID, s.now()); err != nil {
		return fmt.Errorf("revoke tokens of task %s: %w", taskID, err)
	}
	return nil
}

// ListTokens returns the caller's live tokens in a workspace, newest first. Members only see
// their own tokens; admins cannot list or use anyone else's.
func (s *Service) ListTokens(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) ([]domain.Token, error) {
	if _, err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return nil, err
	}
	tokens, err := s.repo.ActiveTokens(ctx, workspaceID, caller.UserID, s.now())
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	return tokens, nil
}

// RevokeToken ends one of the caller's tokens; the next call with it fails. Revoking works even
// while MCP access is off, so a member can always clean up.
func (s *Service) RevokeToken(ctx context.Context, caller authn.Principal, workspaceID, tokenID uuid.UUID) error {
	if _, err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return err
	}
	audit, err := auditlog.NewJob(auditlog.Event{
		WorkspaceID: workspaceID, ActorID: caller.UserID, Action: auditlog.ActionMCPTokenRevoked,
		TargetType: "mcp_token", TargetID: tokenID.String(),
	})
	if err != nil {
		return err
	}
	if err := s.repo.RevokeToken(ctx, workspaceID, caller.UserID, tokenID, s.now(), audit); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return err
		}
		return fmt.Errorf("revoke token %s: %w", tokenID, err)
	}
	return nil
}

// Authenticate resolves a presented secret to a session: the token must be live, its owner must
// still be a member, and for a client token the workspace must allow MCP clients. Every MCP
// request calls it.
func (s *Service) Authenticate(ctx context.Context, secret string) (domain.Session, error) {
	if !domain.HasTokenPrefix(secret) {
		return domain.Session{}, domain.ErrInvalidToken
	}
	now := s.now()
	token, err := s.repo.ActiveTokenByHash(ctx, securetoken.Hash(secret), now)
	if errors.Is(err, domain.ErrNotFound) {
		return domain.Session{}, domain.ErrInvalidToken
	}
	if err != nil {
		return domain.Session{}, fmt.Errorf("look up token: %w", err)
	}

	role, err := s.memberships.MemberRole(ctx, authn.Principal{UserID: token.UserID}, token.WorkspaceID)
	if errors.Is(err, workspacedomain.ErrNotFound) {
		return domain.Session{}, domain.ErrInvalidToken
	}
	if err != nil {
		return domain.Session{}, fmt.Errorf("load role in workspace %s: %w", token.WorkspaceID, err)
	}
	if token.Kind == domain.KindClient {
		if err := s.requireAllowed(ctx, token.WorkspaceID); err != nil {
			return domain.Session{}, err
		}
	}
	if err := s.repo.TouchToken(ctx, token.ID, now); err != nil {
		return domain.Session{}, fmt.Errorf("touch token %s: %w", token.ID, err)
	}
	return domain.Session{
		TokenID:     token.ID,
		WorkspaceID: token.WorkspaceID,
		UserID:      token.UserID,
		Role:        role,
		Kind:        token.Kind,
		TaskID:      token.TaskID,
	}, nil
}

// SearchInput is a search_documents tool call.
type SearchInput struct {
	Query     string
	Limit     int // 0 means a default of 8
	RequestID string
}

// Search returns passages relevant to the query from documents the session's member may read.
func (s *Service) Search(ctx context.Context, session domain.Session, in SearchInput) ([]domain.Passage, error) {
	if in.Query == "" || len(in.Query) > maxQueryLength {
		return nil, invalidInput(fmt.Sprintf("query must be 1-%d characters", maxQueryLength))
	}
	limit := in.Limit
	if limit == 0 {
		limit = defaultSearchSize
	}
	if limit < 1 || limit > maxSearchSize {
		return nil, invalidInput(fmt.Sprintf("limit must be 1-%d", maxSearchSize))
	}
	return s.library.Search(ctx, SearchRequest{
		WorkspaceID:  session.WorkspaceID,
		Visibilities: documentdomain.SearchableVisibilities(session.Role),
		Query:        in.Query,
		Limit:        limit,
		RequestID:    in.RequestID,
	})
}

// ReadInput is a get_document tool call.
type ReadInput struct {
	DocumentID uuid.UUID
	MaxChars   int // 0 means DefaultDocumentChars
	RequestID  string
}

// ReadDocument returns a document's text if the session's member may download it in the web UI.
func (s *Service) ReadDocument(ctx context.Context, session domain.Session, in ReadInput) (domain.DocumentText, error) {
	maxChars := in.MaxChars
	if maxChars == 0 {
		maxChars = DefaultDocumentChars
	}
	if maxChars < 1 || maxChars > maxDocumentChars {
		return domain.DocumentText{}, invalidInput(fmt.Sprintf("max_chars must be 1-%d", maxDocumentChars))
	}

	caller := authn.Principal{UserID: session.UserID}
	doc, err := s.documents.GetDocument(ctx, caller, session.WorkspaceID, in.DocumentID)
	if errors.Is(err, documentdomain.ErrNotFound) || errors.Is(err, workspacedomain.ErrNotFound) {
		return domain.DocumentText{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.DocumentText{}, fmt.Errorf("load document %s: %w", in.DocumentID, err)
	}
	if !doc.IsDownloadable() {
		return domain.DocumentText{}, domain.ErrNotFound
	}

	text, err := s.library.DocumentText(ctx, TextRequest{
		WorkspaceID:  session.WorkspaceID,
		DocumentID:   doc.ID,
		Visibilities: documentdomain.SearchableVisibilities(session.Role),
		MaxChars:     maxChars,
		RequestID:    in.RequestID,
	})
	if err != nil {
		return domain.DocumentText{}, err
	}
	text.DocumentID = doc.ID
	return text, nil
}

// requireMember returns the caller's role, or domain.ErrNotFound if they are not a member.
func (s *Service) requireMember(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (workspacedomain.Role, error) {
	role, err := s.memberships.MemberRole(ctx, caller, workspaceID)
	if errors.Is(err, workspacedomain.ErrNotFound) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load role in workspace %s: %w", workspaceID, err)
	}
	return role, nil
}

// requireAllowed returns domain.ErrMCPNotAllowed unless the workspace allows MCP clients.
func (s *Service) requireAllowed(ctx context.Context, workspaceID uuid.UUID) error {
	allowed, err := s.policies.MCPClientsAllowed(ctx, workspaceID)
	if err != nil {
		return fmt.Errorf("load mcp policy of workspace %s: %w", workspaceID, err)
	}
	if !allowed {
		return domain.ErrMCPNotAllowed
	}
	return nil
}

// invalidInput wraps domain.ErrInvalidInput with a message for the caller.
func invalidInput(message string) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidInput, message)
}
