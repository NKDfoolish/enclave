// Package app runs the audit context's use cases: recording an event from its outbox job, and
// listing a workspace's trail for its admins.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/audit/domain"
	"enclave/api/internal/auditlog"
	"enclave/api/internal/authn"
	workspacedomain "enclave/api/internal/workspace/domain"
)

// Memberships is the part of the workspace context the audit trail depends on.
type Memberships interface {
	MemberRole(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (workspacedomain.Role, error)
}

// Repository stores audit events.
type Repository interface {
	InsertEvent(ctx context.Context, event auditlog.Event) error
	Events(ctx context.Context, workspaceID uuid.UUID, before domain.Cursor, limit int) ([]auditlog.Event, error)
}

// Service records and lists audit events.
type Service struct {
	members Memberships
	repo    Repository
}

// NewService returns a Service.
func NewService(members Memberships, repo Repository) *Service {
	return &Service{members: members, repo: repo}
}

// Record handles an auditlog.JobRecord outbox job: it stores the event once, however many
// times the job runs.
func (s *Service) Record(ctx context.Context, payload json.RawMessage) error {
	var event auditlog.Event
	if err := json.Unmarshal(payload, &event); err != nil {
		return fmt.Errorf("decode audit event: %w", err)
	}
	return s.repo.InsertEvent(ctx, event)
}

// Page is one page of the audit trail; Next is nil on the last page.
type Page struct {
	Events []auditlog.Event
	Next   *domain.Cursor
}

// ListEvents returns the workspace's events newest first, after cursor when given, to admins.
func (s *Service) ListEvents(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID, after *domain.Cursor, limit int) (Page, error) {
	role, err := s.members.MemberRole(ctx, caller, workspaceID)
	if errors.Is(err, workspacedomain.ErrNotFound) {
		return Page{}, domain.ErrNotFound
	}
	if err != nil {
		return Page{}, fmt.Errorf("member role: %w", err)
	}
	if !role.CanViewAuditLog() {
		return Page{}, domain.ErrForbidden
	}
	if limit == 0 {
		limit = domain.DefaultPageSize
	}
	if limit < 1 || limit > domain.MaxPageSize {
		return Page{}, fmt.Errorf("%w: limit must be 1-%d", domain.ErrInvalidInput, domain.MaxPageSize)
	}

	before := firstPage()
	if after != nil {
		before = *after
	}
	// One extra row says whether another page follows, without a count query.
	events, err := s.repo.Events(ctx, workspaceID, before, limit+1)
	if err != nil {
		return Page{}, fmt.Errorf("list audit events of workspace %s: %w", workspaceID, err)
	}
	if len(events) <= limit {
		return Page{Events: events}, nil
	}
	last := events[limit-1]
	return Page{Events: events[:limit], Next: &domain.Cursor{OccurredAt: last.OccurredAt, ID: last.ID}}, nil
}

// firstPage is a cursor after every stored event: far in the future, with the largest UUID.
func firstPage() domain.Cursor {
	return domain.Cursor{OccurredAt: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), ID: uuid.Max}
}
