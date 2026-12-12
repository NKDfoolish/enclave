// Package infra stores audit events in Postgres. The table is append-only (a trigger refuses
// UPDATE); rows are only inserted here and leave with their workspace.
package infra

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/api/internal/audit/domain"
	"enclave/api/internal/audit/infra/db"
	"enclave/api/internal/auditlog"
)

// Repository reads and writes audit_events.
type Repository struct {
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{queries: db.New(pool)}
}

// InsertEvent stores event once; inserting the same event ID again does nothing.
func (r *Repository) InsertEvent(ctx context.Context, event auditlog.Event) error {
	details, err := json.Marshal(event.Details)
	if err != nil {
		return fmt.Errorf("encode audit details: %w", err)
	}
	if event.Details == nil {
		details = []byte("{}")
	}
	var actorID *uuid.UUID
	if event.ActorID != uuid.Nil {
		actorID = &event.ActorID
	}
	err = r.queries.InsertEvent(ctx, db.InsertEventParams{
		ID:          event.ID,
		WorkspaceID: event.WorkspaceID,
		ActorID:     actorID,
		Action:      string(event.Action),
		TargetType:  event.TargetType,
		TargetID:    event.TargetID,
		Details:     details,
		OccurredAt:  event.OccurredAt,
	})
	if err != nil {
		return fmt.Errorf("insert audit event: %w", err)
	}
	return nil
}

// Events returns up to limit events of the workspace older than before, newest first.
func (r *Repository) Events(ctx context.Context, workspaceID uuid.UUID, before domain.Cursor, limit int) ([]auditlog.Event, error) {
	rows, err := r.queries.Events(ctx, db.EventsParams{
		WorkspaceID: workspaceID,
		BeforeTime:  before.OccurredAt,
		BeforeID:    before.ID,
		PageSize:    int32(limit), //nolint:gosec // limit is at most domain.MaxPageSize
	})
	if err != nil {
		return nil, fmt.Errorf("select audit events: %w", err)
	}
	events := make([]auditlog.Event, len(rows))
	for i, row := range rows {
		var details map[string]string
		if err := json.Unmarshal(row.Details, &details); err != nil {
			return nil, fmt.Errorf("decode audit details of %s: %w", row.ID, err)
		}
		events[i] = auditlog.Event{
			ID:          row.ID,
			WorkspaceID: row.WorkspaceID,
			Action:      auditlog.Action(row.Action),
			TargetType:  row.TargetType,
			TargetID:    row.TargetID,
			Details:     details,
			OccurredAt:  row.OccurredAt,
		}
		if row.ActorID != nil {
			events[i].ActorID = *row.ActorID
		}
	}
	return events, nil
}
