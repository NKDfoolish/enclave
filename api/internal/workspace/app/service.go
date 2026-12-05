// Package app implements the workspace use cases. Every use case starts by loading the
// caller's membership: non-members get ErrNotFound and members without the needed role
// get ErrForbidden. Access is denied unless a rule explicitly allows it.
package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"enclave/api/internal/authn"
	"enclave/api/internal/workspace/domain"
	"enclave/internal/platform/email"
	"enclave/internal/platform/securetoken"
)

const (
	invitationTTL          = 7 * 24 * time.Hour
	maxWorkspaceNameLength = 100
)

// Repository is the storage the use cases need, declared next to its consumer (ADR 0001).
// Methods that must check and change data together (role changes, accepting invitations)
// run in one transaction inside the repository.
type Repository interface {
	CreateWorkspace(ctx context.Context, name string, adminID uuid.UUID) (domain.Workspace, error)
	WorkspacesForUser(ctx context.Context, userID uuid.UUID) ([]domain.UserWorkspace, error)
	WorkspaceForUser(ctx context.Context, workspaceID, userID uuid.UUID) (domain.UserWorkspace, error)
	Members(ctx context.Context, workspaceID uuid.UUID) ([]domain.Member, error)
	IsMemberEmail(ctx context.Context, workspaceID uuid.UUID, email string) (bool, error)
	ChangeRole(ctx context.Context, workspaceID, userID uuid.UUID, newRole domain.Role) error
	RemoveMember(ctx context.Context, workspaceID, userID uuid.UUID) error

	CreateInvitation(ctx context.Context, invitation domain.Invitation) (domain.Invitation, error)
	OpenInvitations(ctx context.Context, workspaceID uuid.UUID, now time.Time) ([]domain.Invitation, error)
	InvitationByTokenHash(ctx context.Context, tokenHash []byte) (domain.Invitation, error)
	AcceptInvitation(ctx context.Context, invitationID, userID uuid.UUID, now time.Time) error
	RevokeInvitation(ctx context.Context, workspaceID, invitationID uuid.UUID, now time.Time) error

	AISettings(ctx context.Context, workspaceID uuid.UUID) (domain.AISettings, error)
	SaveAISettings(ctx context.Context, workspaceID uuid.UUID, providers []domain.ExternalProvider, updatedBy uuid.UUID) (domain.AISettings, error)
}

type Service struct {
	repo Repository
	now  func() time.Time
}

// NewService builds the workspace service.
func NewService(repo Repository) *Service {
	return &Service{repo: repo, now: time.Now}
}

// CreateWorkspace creates a workspace with the caller as its first admin.
func (s *Service) CreateWorkspace(ctx context.Context, caller authn.Principal, name string) (domain.UserWorkspace, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxWorkspaceNameLength {
		return domain.UserWorkspace{}, invalidInput(fmt.Sprintf("name must be 1-%d characters", maxWorkspaceNameLength))
	}

	workspace, err := s.repo.CreateWorkspace(ctx, name, caller.UserID)
	if err != nil {
		return domain.UserWorkspace{}, fmt.Errorf("create workspace: %w", err)
	}
	return domain.UserWorkspace{Workspace: workspace, Role: domain.RoleAdmin}, nil
}

// ListWorkspaces returns the workspaces the caller belongs to, each with their role.
func (s *Service) ListWorkspaces(ctx context.Context, caller authn.Principal) ([]domain.UserWorkspace, error) {
	workspaces, err := s.repo.WorkspacesForUser(ctx, caller.UserID)
	if err != nil {
		return nil, fmt.Errorf("list workspaces for user %s: %w", caller.UserID, err)
	}
	return workspaces, nil
}

// GetWorkspace returns one workspace the caller belongs to, or ErrNotFound.
func (s *Service) GetWorkspace(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (domain.UserWorkspace, error) {
	return s.membership(ctx, caller, workspaceID)
}

// MemberRole is how other contexts (documents) learn what the caller may do in a workspace.
// It returns ErrNotFound when the caller is not a member. The role is read fresh on every
// call, so role changes and removals take effect immediately everywhere.
func (s *Service) MemberRole(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (domain.Role, error) {
	membership, err := s.membership(ctx, caller, workspaceID)
	if err != nil {
		return "", err
	}
	return membership.Role, nil
}

// ListMembers returns the members of a workspace; clients are not allowed to see them.
func (s *Service) ListMembers(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) ([]domain.Member, error) {
	membership, err := s.membership(ctx, caller, workspaceID)
	if err != nil {
		return nil, err
	}
	if !membership.Role.CanViewMembers() {
		return nil, domain.ErrForbidden
	}

	members, err := s.repo.Members(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("list members of workspace %s: %w", workspaceID, err)
	}
	return members, nil
}

// ChangeRole gives a member a new role; only admins may, and the last admin cannot be demoted.
func (s *Service) ChangeRole(ctx context.Context, caller authn.Principal, workspaceID, userID uuid.UUID, rawRole string) error {
	if err := s.requireMemberManager(ctx, caller, workspaceID); err != nil {
		return err
	}
	role, ok := domain.ParseRole(rawRole)
	if !ok {
		return invalidInput("role must be admin, staff or client")
	}

	if err := s.repo.ChangeRole(ctx, workspaceID, userID, role); err != nil {
		return fmt.Errorf("change role of user %s in workspace %s: %w", userID, workspaceID, err)
	}
	return nil
}

// RemoveMember removes a member; only admins may, and the last admin cannot be removed.
func (s *Service) RemoveMember(ctx context.Context, caller authn.Principal, workspaceID, userID uuid.UUID) error {
	if err := s.requireMemberManager(ctx, caller, workspaceID); err != nil {
		return err
	}
	if err := s.repo.RemoveMember(ctx, workspaceID, userID); err != nil {
		return fmt.Errorf("remove user %s from workspace %s: %w", userID, workspaceID, err)
	}
	return nil
}

type InviteResult struct {
	Invitation domain.Invitation
	// Token is the secret for the invite link. It is returned once and never stored.
	Token string
}

// Invite creates an invitation and returns it with the one-time token to share.
func (s *Service) Invite(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID, rawEmail, rawRole string) (InviteResult, error) {
	if err := s.requireMemberManager(ctx, caller, workspaceID); err != nil {
		return InviteResult{}, err
	}
	address, ok := email.Normalize(rawEmail)
	if !ok {
		return InviteResult{}, invalidInput("email is not a valid address")
	}
	role, ok := domain.ParseRole(rawRole)
	if !ok {
		return InviteResult{}, invalidInput("role must be admin, staff or client")
	}

	isMember, err := s.repo.IsMemberEmail(ctx, workspaceID, address)
	if err != nil {
		return InviteResult{}, fmt.Errorf("check existing member: %w", err)
	}
	if isMember {
		return InviteResult{}, domain.ErrAlreadyMember
	}

	token, tokenHash := securetoken.New()
	invitation, err := s.repo.CreateInvitation(ctx, domain.Invitation{
		WorkspaceID: workspaceID,
		Email:       address,
		Role:        role,
		TokenHash:   tokenHash,
		InvitedBy:   caller.UserID,
		ExpiresAt:   s.now().Add(invitationTTL),
	})
	if err != nil {
		return InviteResult{}, fmt.Errorf("create invitation: %w", err)
	}
	return InviteResult{Invitation: invitation, Token: token}, nil
}

// ListInvitations returns the open invitations of a workspace; admins only.
func (s *Service) ListInvitations(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) ([]domain.Invitation, error) {
	if err := s.requireMemberManager(ctx, caller, workspaceID); err != nil {
		return nil, err
	}
	invitations, err := s.repo.OpenInvitations(ctx, workspaceID, s.now())
	if err != nil {
		return nil, fmt.Errorf("list invitations of workspace %s: %w", workspaceID, err)
	}
	return invitations, nil
}

// RevokeInvitation closes an open invitation so its link stops working; admins only.
func (s *Service) RevokeInvitation(ctx context.Context, caller authn.Principal, workspaceID, invitationID uuid.UUID) error {
	if err := s.requireMemberManager(ctx, caller, workspaceID); err != nil {
		return err
	}
	if err := s.repo.RevokeInvitation(ctx, workspaceID, invitationID, s.now()); err != nil {
		return fmt.Errorf("revoke invitation %s: %w", invitationID, err)
	}
	return nil
}

// AcceptInvitation adds the caller to the invitation's workspace. The caller must be logged
// in with the email the invitation was sent to.
func (s *Service) AcceptInvitation(ctx context.Context, caller authn.Principal, token string) (domain.UserWorkspace, error) {
	if token == "" {
		return domain.UserWorkspace{}, domain.ErrInvitationInvalid
	}

	invitation, err := s.repo.InvitationByTokenHash(ctx, securetoken.Hash(token))
	if errors.Is(err, domain.ErrNotFound) {
		return domain.UserWorkspace{}, domain.ErrInvitationInvalid
	}
	if err != nil {
		return domain.UserWorkspace{}, fmt.Errorf("load invitation: %w", err)
	}
	if !invitation.IsOpen(s.now()) {
		return domain.UserWorkspace{}, domain.ErrInvitationInvalid
	}
	if invitation.Email != caller.Email {
		return domain.UserWorkspace{}, domain.ErrInvitationEmailMismatch
	}

	if err := s.repo.AcceptInvitation(ctx, invitation.ID, caller.UserID, s.now()); err != nil {
		return domain.UserWorkspace{}, fmt.Errorf("accept invitation %s: %w", invitation.ID, err)
	}
	return s.membership(ctx, caller, invitation.WorkspaceID)
}

// membership returns the caller's view of the workspace, or ErrNotFound if the caller is
// not a member.
func (s *Service) membership(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (domain.UserWorkspace, error) {
	membership, err := s.repo.WorkspaceForUser(ctx, workspaceID, caller.UserID)
	if err != nil {
		return domain.UserWorkspace{}, fmt.Errorf("load membership in workspace %s: %w", workspaceID, err)
	}
	return membership, nil
}

// requireMemberManager returns nil if the caller may manage members, else ErrForbidden or
// ErrNotFound.
func (s *Service) requireMemberManager(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) error {
	membership, err := s.membership(ctx, caller, workspaceID)
	if err != nil {
		return err
	}
	if !membership.Role.CanManageMembers() {
		return domain.ErrForbidden
	}
	return nil
}

// invalidInput wraps ErrInvalidInput with a message safe to show the client.
func invalidInput(message string) error {
	return fmt.Errorf("%w: %s", domain.ErrInvalidInput, message)
}
