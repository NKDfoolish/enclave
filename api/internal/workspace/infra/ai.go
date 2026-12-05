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
// no external providers.
func (r *Repository) AISettings(ctx context.Context, workspaceID uuid.UUID) (domain.AISettings, error) {
	row, err := r.queries.AISettings(ctx, workspaceID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.AISettings{ExternalProviders: []domain.ExternalProvider{}}, nil
	}
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("select ai settings: %w", err)
	}
	return newAISettings(row.ExternalProviders, row.UpdatedAt), nil
}

// SaveAISettings creates or replaces the workspace's AI policy.
func (r *Repository) SaveAISettings(ctx context.Context, workspaceID uuid.UUID, providers []domain.ExternalProvider, updatedBy uuid.UUID) (domain.AISettings, error) {
	names := make([]string, len(providers))
	for i, provider := range providers {
		names[i] = string(provider)
	}

	saved, err := r.queries.SaveAISettings(ctx, db.SaveAISettingsParams{
		WorkspaceID:       workspaceID,
		ExternalProviders: names,
		UpdatedBy:         &updatedBy,
	})
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("upsert ai settings: %w", err)
	}
	return newAISettings(saved.ExternalProviders, saved.UpdatedAt), nil
}

// newAISettings builds domain.AISettings from the stored provider names.
func newAISettings(names []string, updatedAt time.Time) domain.AISettings {
	providers := make([]domain.ExternalProvider, len(names))
	for i, name := range names {
		providers[i] = domain.ExternalProvider(name)
	}
	return domain.AISettings{ExternalProviders: providers, UpdatedAt: updatedAt}
}
