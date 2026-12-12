// Package infra holds the gateway's storage: workspace AI policies and usage records in
// Postgres, and the per-workspace rate limit in Redis. Provider adapters live in the
// openai and anthropic subpackages.
//
// The SQL lives in queries.sql; sqlc generates the typed Go calls in the db package.
package infra

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/gateway/internal/llm/domain"
	"enclave/gateway/internal/llm/infra/db"
)

// Policies reads workspace_ai_settings, which the Core API owns and writes. The gateway only
// reads it, on every call, so an admin's change applies to the very next model call.
type Policies struct {
	queries *db.Queries
}

// NewPolicies returns Policies backed by pool.
func NewPolicies(pool *pgxpool.Pool) *Policies {
	return &Policies{queries: db.New(pool)}
}

// Policy reads a workspace's AI settings and what it has spent this month; a workspace without
// a settings row allows no external providers and has no budget.
func (p *Policies) Policy(ctx context.Context, workspaceID uuid.UUID) (domain.Policy, error) {
	row, err := p.queries.Policy(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Policy{}, domain.ErrWorkspaceNotFound
	}
	if err != nil {
		return domain.Policy{}, fmt.Errorf("select ai settings: %w", err)
	}
	return domain.Policy{
		AllowedExternal:        row.ExternalProviders,
		RedactPII:              row.RedactPii,
		MonthlyBudgetMicroUSD:  row.MonthlyBudgetMicrousd,
		SpentThisMonthMicroUSD: row.SpentThisMonth,
	}, nil
}

// UsageRecorder writes llm_usage rows.
type UsageRecorder struct {
	queries *db.Queries
}

// NewUsageRecorder returns a UsageRecorder backed by pool.
func NewUsageRecorder(pool *pgxpool.Pool) *UsageRecorder {
	return &UsageRecorder{queries: db.New(pool)}
}

// Record inserts one row into llm_usage.
func (u *UsageRecorder) Record(ctx context.Context, record domain.UsageRecord) error {
	var firstTokenMS *int
	if record.FirstToken != nil {
		ms := int(record.FirstToken.Milliseconds())
		firstTokenMS = &ms
	}
	var errorCode *string
	if record.ErrorCode != "" {
		errorCode = &record.ErrorCode
	}

	err := u.queries.RecordUsage(ctx, db.RecordUsageParams{
		WorkspaceID:     record.Call.WorkspaceID,
		Caller:          record.Call.Caller,
		RequestID:       record.Call.RequestID,
		Kind:            string(record.Kind),
		ModelAlias:      record.Alias,
		Provider:        record.Route.Provider.Name,
		ProviderModel:   record.Route.Model,
		Attempt:         record.Attempt,
		Status:          string(record.Status),
		ErrorCode:       errorCode,
		InputTokens:     record.Usage.InputTokens,
		OutputTokens:    record.Usage.OutputTokens,
		TokensEstimated: record.Estimated,
		CostMicrousd:    record.CostMicroUSD,
		LatencyMs:       int(record.Latency.Milliseconds()),
		FirstTokenMs:    firstTokenMS,
	})
	if err != nil {
		return fmt.Errorf("insert usage record: %w", err)
	}
	return nil
}
