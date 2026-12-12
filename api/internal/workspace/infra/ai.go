package infra

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"enclave/api/internal/workspace/domain"
	"enclave/api/internal/workspace/infra/db"
	"enclave/internal/platform/outbox"
)

// AISettings returns the workspace's AI policy with this month's spend. A workspace without a
// row uses the default: no external providers, no MCP clients, PII redacted, no budget.
func (r *Repository) AISettings(ctx context.Context, workspaceID uuid.UUID) (domain.AISettings, error) {
	spent, err := r.queries.SpentThisMonth(ctx, workspaceID)
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("sum this month's llm usage: %w", err)
	}
	row, err := r.queries.AISettings(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		settings := domain.DefaultAISettings()
		settings.SpentThisMonthMicroUSD = spent
		return settings, nil
	}
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("select ai settings: %w", err)
	}
	settings := newAISettings(row)
	settings.SpentThisMonthMicroUSD = spent
	return settings, nil
}

// SaveAISettings creates or replaces the workspace's AI policy. The result's spend is zero:
// the caller keeps the spend it loaded.
func (r *Repository) SaveAISettings(ctx context.Context, workspaceID uuid.UUID, settings domain.AISettings, updatedBy uuid.UUID, audit outbox.Job) (domain.AISettings, error) {
	names := make([]string, len(settings.ExternalProviders))
	for i, provider := range settings.ExternalProviders {
		names[i] = string(provider)
	}

	var saved db.SaveAISettingsRow
	err := r.inTx(ctx, func(q *db.Queries) error {
		var err error
		saved, err = q.SaveAISettings(ctx, db.SaveAISettingsParams{
			WorkspaceID:           workspaceID,
			ExternalProviders:     names,
			McpClientsAllowed:     settings.MCPClientsAllowed,
			RedactPii:             settings.RedactPII,
			MonthlyBudgetMicrousd: settings.MonthlyBudgetMicroUSD,
			UpdatedBy:             &updatedBy,
		})
		if err != nil {
			return fmt.Errorf("upsert ai settings: %w", err)
		}
		return nil
	}, audit)
	if err != nil {
		return domain.AISettings{}, err
	}
	// Both queries return the same columns, so the rows convert.
	return newAISettings(db.AISettingsRow(saved)), nil
}

// newAISettings builds domain.AISettings from the stored columns.
func newAISettings(row db.AISettingsRow) domain.AISettings {
	providers := make([]domain.ExternalProvider, len(row.ExternalProviders))
	for i, name := range row.ExternalProviders {
		providers[i] = domain.ExternalProvider(name)
	}
	return domain.AISettings{
		ExternalProviders:     providers,
		MCPClientsAllowed:     row.McpClientsAllowed,
		RedactPII:             row.RedactPii,
		MonthlyBudgetMicroUSD: row.MonthlyBudgetMicrousd,
		UpdatedAt:             row.UpdatedAt,
	}
}
