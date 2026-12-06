package infra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"enclave/api/internal/workspace/domain"
	"enclave/api/internal/workspace/infra/db"
)

// AISettings returns the workspace's AI policy. A workspace without a row uses the default:
// no external providers, no MCP clients, PII redacted.
func (r *Repository) AISettings(ctx context.Context, workspaceID uuid.UUID) (domain.AISettings, error) {
	row, err := r.queries.AISettings(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.DefaultAISettings(), nil
	}
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("select ai settings: %w", err)
	}
	return newAISettings(row.ExternalProviders, row.McpClientsAllowed, row.RedactPii, row.UpdatedAt), nil
}

// SaveAISettings creates or replaces the workspace's AI policy.
func (r *Repository) SaveAISettings(ctx context.Context, workspaceID uuid.UUID, settings domain.AISettings, updatedBy uuid.UUID) (domain.AISettings, error) {
	names := make([]string, len(settings.ExternalProviders))
	for i, provider := range settings.ExternalProviders {
		names[i] = string(provider)
	}

	saved, err := r.queries.SaveAISettings(ctx, db.SaveAISettingsParams{
		WorkspaceID:       workspaceID,
		ExternalProviders: names,
		McpClientsAllowed: settings.MCPClientsAllowed,
		RedactPii:         settings.RedactPII,
		UpdatedBy:         &updatedBy,
	})
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("upsert ai settings: %w", err)
	}
	return newAISettings(saved.ExternalProviders, saved.McpClientsAllowed, saved.RedactPii, saved.UpdatedAt), nil
}

// newAISettings builds domain.AISettings from the stored columns.
func newAISettings(names []string, mcpClientsAllowed, redactPII bool, updatedAt time.Time) domain.AISettings {
	providers := make([]domain.ExternalProvider, len(names))
	for i, name := range names {
		providers[i] = domain.ExternalProvider(name)
	}
	return domain.AISettings{
		ExternalProviders: providers,
		MCPClientsAllowed: mcpClientsAllowed,
		RedactPII:         redactPII,
		UpdatedAt:         updatedAt,
	}
}
