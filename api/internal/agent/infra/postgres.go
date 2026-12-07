// Package infra stores agent tasks and approvals in Postgres and talks to the agent service over
// HTTP. Every task query filters by workspace and owner.
//
// The SQL lives in queries.sql; sqlc generates the typed Go calls in the db package.
package infra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/api/internal/agent/domain"
	"enclave/api/internal/agent/infra/db"
	"enclave/internal/platform/outbox"
)

// Repository stores tasks and approvals in Postgres.
type Repository struct {
	pool    *pgxpool.Pool // to begin transactions
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool, queries: db.New(pool)}
}

// CreateTask inserts a task for its owner.
func (r *Repository) CreateTask(ctx context.Context, workspaceID, userID uuid.UUID, goal string) (domain.Task, error) {
	row, err := r.queries.CreateTask(ctx, db.CreateTaskParams{WorkspaceID: workspaceID, UserID: userID, Goal: goal})
	if err != nil {
		return domain.Task{}, fmt.Errorf("insert agent task: %w", err)
	}
	return domain.Task(row), nil
}

// Task returns the owner's task, or domain.ErrNotFound.
func (r *Repository) Task(ctx context.Context, workspaceID, userID, taskID uuid.UUID) (domain.Task, error) {
	row, err := r.queries.Task(ctx, db.TaskParams{WorkspaceID: workspaceID, UserID: userID, ID: taskID})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Task{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Task{}, fmt.Errorf("select agent task: %w", err)
	}
	return domain.Task(row), nil
}

// Tasks lists the owner's 50 newest tasks in a workspace.
func (r *Repository) Tasks(ctx context.Context, workspaceID, userID uuid.UUID) ([]domain.Task, error) {
	rows, err := r.queries.Tasks(ctx, db.TasksParams{WorkspaceID: workspaceID, UserID: userID})
	if err != nil {
		return nil, fmt.Errorf("select agent tasks: %w", err)
	}
	tasks := make([]domain.Task, len(rows))
	for i, row := range rows {
		tasks[i] = domain.Task(row)
	}
	return tasks, nil
}

// CancelTask marks the owner's task cancelled, or returns domain.ErrNotFound if it is missing or
// already cancelled.
func (r *Repository) CancelTask(ctx context.Context, workspaceID, userID, taskID uuid.UUID, now time.Time) error {
	n, err := r.queries.CancelTask(ctx, db.CancelTaskParams{WorkspaceID: workspaceID, UserID: userID, ID: taskID, CancelledAt: &now})
	if err != nil {
		return fmt.Errorf("cancel agent task: %w", err)
	}
	if n == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// RecordDecision stores a decision; the same action with the same inputs keeps its first one.
func (r *Repository) RecordDecision(ctx context.Context, a domain.Approval, audit outbox.Job) (domain.Approval, error) {
	var recorded domain.Approval
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		row, err := r.queries.WithTx(tx).RecordDecision(ctx, db.RecordDecisionParams{
			TaskID:    a.TaskID,
			ActionID:  a.ActionID,
			Action:    a.Action,
			ArgsHash:  a.ArgsHash,
			Decision:  string(a.Decision),
			DecidedBy: a.DecidedBy,
		})
		if err != nil {
			return fmt.Errorf("insert agent approval: %w", err)
		}
		recorded = toApproval(row)
		return outbox.Enqueue(ctx, tx, audit)
	})
	return recorded, err
}

// Approval returns the decision on exactly these inputs, or domain.ErrNotFound.
func (r *Repository) Approval(ctx context.Context, taskID uuid.UUID, actionID string, argsHash []byte) (domain.Approval, error) {
	row, err := r.queries.Approval(ctx, db.ApprovalParams{TaskID: taskID, ActionID: actionID, ArgsHash: argsHash})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Approval{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Approval{}, fmt.Errorf("select agent approval: %w", err)
	}
	return toApproval(row), nil
}

// MarkExecuted records the first successful execution of an approval and what it created.
func (r *Repository) MarkExecuted(ctx context.Context, approvalID, documentID uuid.UUID, now time.Time) error {
	if err := r.queries.MarkExecuted(ctx, db.MarkExecutedParams{ID: approvalID, ExecutedAt: &now, DocumentID: &documentID}); err != nil {
		return fmt.Errorf("mark approval executed: %w", err)
	}
	return nil
}

// toApproval converts a database row into a domain.Approval.
func toApproval(row db.AgentApproval) domain.Approval {
	return domain.Approval{
		ID:         row.ID,
		TaskID:     row.TaskID,
		ActionID:   row.ActionID,
		Action:     row.Action,
		ArgsHash:   row.ArgsHash,
		Decision:   domain.Decision(row.Decision),
		DecidedBy:  row.DecidedBy,
		DecidedAt:  row.DecidedAt,
		ExecutedAt: row.ExecutedAt,
		DocumentID: row.DocumentID,
	}
}
