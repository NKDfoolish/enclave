// Package infra stores workspaces, memberships and invitations in Postgres.
// Every query is scoped by workspace_id so one tenant can never read another's rows.
//
// The SQL lives in queries.sql; sqlc generates the typed Go calls in the db package. This file
// groups those calls into transactions, maps rows to domain types and translates errors.
package infra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/api/internal/workspace/domain"
	"enclave/api/internal/workspace/infra/db"
	"enclave/internal/platform/outbox"
	"enclave/internal/platform/postgres"
)

type Repository struct {
	pool    *pgxpool.Pool // to begin transactions
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool, queries: db.New(pool)}
}

// inTx runs fn in one transaction, with queries bound to it, then enqueues jobs (audit
// events) in the same transaction, so they commit with fn's changes or not at all.
func (r *Repository) inTx(ctx context.Context, fn func(q *db.Queries) error, jobs ...outbox.Job) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := fn(r.queries.WithTx(tx)); err != nil {
			return err
		}
		for _, job := range jobs {
			if err := outbox.Enqueue(ctx, tx, job); err != nil {
				return err
			}
		}
		return nil
	})
}

// CreateWorkspace inserts a workspace and its first admin in one transaction.
func (r *Repository) CreateWorkspace(ctx context.Context, name string, adminID uuid.UUID) (domain.Workspace, error) {
	var workspace domain.Workspace
	err := r.inTx(ctx, func(q *db.Queries) error {
		row, err := q.CreateWorkspace(ctx, name)
		if err != nil {
			return fmt.Errorf("insert workspace: %w", err)
		}
		workspace = domain.Workspace{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt}

		err = q.AddMember(ctx, db.AddMemberParams{
			WorkspaceID: workspace.ID, UserID: adminID, Role: string(domain.RoleAdmin),
		})
		if err != nil {
			return fmt.Errorf("insert admin membership: %w", err)
		}
		return nil
	})
	if err != nil {
		return domain.Workspace{}, err
	}
	return workspace, nil
}

// WorkspacesForUser lists the workspaces userID belongs to, with their role, by name.
func (r *Repository) WorkspacesForUser(ctx context.Context, userID uuid.UUID) ([]domain.UserWorkspace, error) {
	rows, err := r.queries.WorkspacesForUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("select workspaces: %w", err)
	}
	workspaces := make([]domain.UserWorkspace, len(rows))
	for i, row := range rows {
		workspaces[i] = domain.UserWorkspace{
			Workspace: domain.Workspace{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt},
			Role:      domain.Role(row.Role),
		}
	}
	return workspaces, nil
}

// WorkspaceForUser returns one workspace userID belongs to, or domain.ErrNotFound.
func (r *Repository) WorkspaceForUser(ctx context.Context, workspaceID, userID uuid.UUID) (domain.UserWorkspace, error) {
	row, err := r.queries.WorkspaceForUser(ctx, db.WorkspaceForUserParams{WorkspaceID: workspaceID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.UserWorkspace{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.UserWorkspace{}, fmt.Errorf("select membership: %w", err)
	}
	return domain.UserWorkspace{
		Workspace: domain.Workspace{ID: row.ID, Name: row.Name, CreatedAt: row.CreatedAt},
		Role:      domain.Role(row.Role),
	}, nil
}

// Members lists the members of a workspace with their role.
func (r *Repository) Members(ctx context.Context, workspaceID uuid.UUID) ([]domain.Member, error) {
	rows, err := r.queries.Members(ctx, workspaceID)
	if err != nil {
		return nil, fmt.Errorf("select members: %w", err)
	}
	members := make([]domain.Member, len(rows))
	for i, row := range rows {
		members[i] = domain.Member{
			UserID:      row.ID,
			Email:       row.Email,
			DisplayName: row.DisplayName,
			Role:        domain.Role(row.Role),
			JoinedAt:    row.CreatedAt,
		}
	}
	return members, nil
}

// IsMemberEmail reports whether a user with email is already a member of the workspace.
func (r *Repository) IsMemberEmail(ctx context.Context, workspaceID uuid.UUID, email string) (bool, error) {
	exists, err := r.queries.IsMemberEmail(ctx, db.IsMemberEmailParams{WorkspaceID: workspaceID, Email: email})
	if err != nil {
		return false, fmt.Errorf("check member email: %w", err)
	}
	return exists, nil
}

// ChangeRole updates a member's role, refusing to demote the last admin.
func (r *Repository) ChangeRole(ctx context.Context, workspaceID, userID uuid.UUID, newRole domain.Role, audit outbox.Job) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		currentRole, adminCount, err := lockMember(ctx, q, workspaceID, userID)
		if err != nil {
			return err
		}
		if err := domain.CheckAdminRemains(adminCount, currentRole, newRole); err != nil {
			return err
		}

		err = q.ChangeRole(ctx, db.ChangeRoleParams{WorkspaceID: workspaceID, UserID: userID, Role: string(newRole)})
		if err != nil {
			return fmt.Errorf("update role: %w", err)
		}
		return nil
	}, audit)
}

// RemoveMember deletes a membership, refusing to remove the last admin. Because roles are
// read from the database on every request, the removed user loses access immediately,
// even with a session that is still valid.
func (r *Repository) RemoveMember(ctx context.Context, workspaceID, userID uuid.UUID, audit outbox.Job) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		currentRole, adminCount, err := lockMember(ctx, q, workspaceID, userID)
		if err != nil {
			return err
		}
		if err := domain.CheckAdminRemains(adminCount, currentRole, ""); err != nil {
			return err
		}

		err = q.RemoveMember(ctx, db.RemoveMemberParams{WorkspaceID: workspaceID, UserID: userID})
		if err != nil {
			return fmt.Errorf("delete membership: %w", err)
		}
		return nil
	}, audit)
}

// lockMember locks the workspace row so concurrent role changes run one at a time, then
// returns the member's current role and the number of admins. Without the lock, two admins
// demoting each other at the same moment could both see "2 admins" and leave none.
// q must be bound to a transaction: the lock lasts until it ends.
func lockMember(ctx context.Context, q *db.Queries, workspaceID, userID uuid.UUID) (domain.Role, int, error) {
	_, err := q.LockWorkspace(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, domain.ErrNotFound
	}
	if err != nil {
		return "", 0, fmt.Errorf("lock workspace: %w", err)
	}

	currentRole, err := q.MemberRole(ctx, db.MemberRoleParams{WorkspaceID: workspaceID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, domain.ErrNotFound
	}
	if err != nil {
		return "", 0, fmt.Errorf("select member role: %w", err)
	}

	adminCount, err := q.CountAdmins(ctx, db.CountAdminsParams{WorkspaceID: workspaceID, Role: string(domain.RoleAdmin)})
	if err != nil {
		return "", 0, fmt.Errorf("count admins: %w", err)
	}
	return domain.Role(currentRole), int(adminCount), nil
}

// CreateInvitation stores a new invitation, closing expired ones for the same email first
// (see CloseExpiredInvitations in queries.sql).
func (r *Repository) CreateInvitation(ctx context.Context, invitation domain.Invitation, audit outbox.Job) (domain.Invitation, error) {
	err := r.inTx(ctx, func(q *db.Queries) error {
		err := q.CloseExpiredInvitations(ctx, db.CloseExpiredInvitationsParams{
			WorkspaceID: invitation.WorkspaceID, Email: invitation.Email,
		})
		if err != nil {
			return fmt.Errorf("close expired invitations: %w", err)
		}

		created, err := q.CreateInvitation(ctx, db.CreateInvitationParams{
			WorkspaceID: invitation.WorkspaceID,
			Email:       invitation.Email,
			Role:        string(invitation.Role),
			TokenHash:   invitation.TokenHash,
			InvitedBy:   &invitation.InvitedBy,
			ExpiresAt:   invitation.ExpiresAt,
		})
		if postgres.IsUniqueViolation(err, "invitations_open_email_idx") {
			return domain.ErrInvitationPending
		}
		if err != nil {
			return fmt.Errorf("insert invitation: %w", err)
		}
		invitation.ID, invitation.CreatedAt = created.ID, created.CreatedAt
		return nil
	}, audit)
	if err != nil {
		return domain.Invitation{}, err
	}
	return invitation, nil
}

// toInvitation converts a database row into a domain.Invitation.
func toInvitation(row db.Invitation) domain.Invitation {
	invitation := domain.Invitation{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID,
		Email:       row.Email,
		Role:        domain.Role(row.Role),
		TokenHash:   row.TokenHash,
		CreatedAt:   row.CreatedAt,
		ExpiresAt:   row.ExpiresAt,
		AcceptedAt:  row.AcceptedAt,
		RevokedAt:   row.RevokedAt,
	}
	if row.InvitedBy != nil { // NULL when the inviting user was deleted
		invitation.InvitedBy = *row.InvitedBy
	}
	return invitation
}

// OpenInvitations lists invitations that are not accepted, revoked or expired at now.
func (r *Repository) OpenInvitations(ctx context.Context, workspaceID uuid.UUID, now time.Time) ([]domain.Invitation, error) {
	rows, err := r.queries.OpenInvitations(ctx, db.OpenInvitationsParams{WorkspaceID: workspaceID, Now: now})
	if err != nil {
		return nil, fmt.Errorf("select invitations: %w", err)
	}
	invitations := make([]domain.Invitation, len(rows))
	for i, row := range rows {
		invitations[i] = toInvitation(row)
	}
	return invitations, nil
}

// InvitationByTokenHash returns the invitation whose token hashes to tokenHash, or
// domain.ErrNotFound.
func (r *Repository) InvitationByTokenHash(ctx context.Context, tokenHash []byte) (domain.Invitation, error) {
	row, err := r.queries.InvitationByTokenHash(ctx, tokenHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Invitation{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Invitation{}, fmt.Errorf("select invitation: %w", err)
	}
	return toInvitation(row), nil
}

// AcceptInvitation marks the invitation accepted and creates the membership in one
// transaction (see MarkInvitationAccepted in queries.sql for the concurrency check).
func (r *Repository) AcceptInvitation(ctx context.Context, invitationID, userID uuid.UUID, now time.Time, audit outbox.Job) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		accepted, err := q.MarkInvitationAccepted(ctx, db.MarkInvitationAcceptedParams{ID: invitationID, Now: now})
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrInvitationInvalid
		}
		if err != nil {
			return fmt.Errorf("mark invitation accepted: %w", err)
		}

		err = q.AddMember(ctx, db.AddMemberParams{
			WorkspaceID: accepted.WorkspaceID, UserID: userID, Role: accepted.Role,
		})
		if postgres.IsUniqueViolation(err, "memberships_pkey") {
			return domain.ErrAlreadyMember
		}
		if err != nil {
			return fmt.Errorf("insert membership: %w", err)
		}
		return nil
	}, audit)
}

// RevokeInvitation marks an open invitation revoked, or returns domain.ErrNotFound.
func (r *Repository) RevokeInvitation(ctx context.Context, workspaceID, invitationID uuid.UUID, now time.Time, audit outbox.Job) error {
	return r.inTx(ctx, func(q *db.Queries) error {
		revoked, err := q.RevokeInvitation(ctx, db.RevokeInvitationParams{
			WorkspaceID: workspaceID, ID: invitationID, Now: now,
		})
		if err != nil {
			return fmt.Errorf("revoke invitation: %w", err)
		}
		if revoked == 0 {
			return domain.ErrNotFound
		}
		return nil
	}, audit)
}
