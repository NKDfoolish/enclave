// Package infra stores MCP tokens in Postgres and reaches the RAG service for search and
// document text. Every query on a member's tokens filters by workspace and owner; the one
// lookup by hash does not, because the hash of a 128-bit random secret is the credential.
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

	"enclave/api/internal/mcpaccess/domain"
	"enclave/api/internal/mcpaccess/infra/db"
)

// Repository stores MCP tokens in Postgres.
type Repository struct {
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{queries: db.New(pool)}
}

// CreateToken inserts a token with the hash of its secret and returns the stored row.
func (r *Repository) CreateToken(ctx context.Context, token domain.Token, hash []byte) (domain.Token, error) {
	row, err := r.queries.CreateToken(ctx, db.CreateTokenParams{
		WorkspaceID: token.WorkspaceID,
		UserID:      token.UserID,
		Name:        token.Name,
		TokenHash:   hash,
		ExpiresAt:   token.ExpiresAt,
		Kind:        string(token.Kind),
		TaskID:      token.TaskID,
	})
	if err != nil {
		return domain.Token{}, fmt.Errorf("insert mcp token: %w", err)
	}
	return toToken(db.ActiveTokenByHashRow(row)), nil
}

// ActiveTokens lists a member's live tokens in a workspace, newest first.
func (r *Repository) ActiveTokens(ctx context.Context, workspaceID, userID uuid.UUID, now time.Time) ([]domain.Token, error) {
	rows, err := r.queries.ActiveTokens(ctx, db.ActiveTokensParams{WorkspaceID: workspaceID, UserID: userID, ExpiresAt: now})
	if err != nil {
		return nil, fmt.Errorf("select mcp tokens: %w", err)
	}
	tokens := make([]domain.Token, len(rows))
	for i, row := range rows {
		tokens[i] = toToken(db.ActiveTokenByHashRow(row))
	}
	return tokens, nil
}

// CountActiveTokens counts a member's live tokens in a workspace.
func (r *Repository) CountActiveTokens(ctx context.Context, workspaceID, userID uuid.UUID, now time.Time) (int, error) {
	count, err := r.queries.CountActiveTokens(ctx, db.CountActiveTokensParams{WorkspaceID: workspaceID, UserID: userID, ExpiresAt: now})
	if err != nil {
		return 0, fmt.Errorf("count mcp tokens: %w", err)
	}
	return int(count), nil
}

// RevokeToken marks one of the member's tokens revoked, or returns domain.ErrNotFound.
func (r *Repository) RevokeToken(ctx context.Context, workspaceID, userID, tokenID uuid.UUID, now time.Time) error {
	revoked, err := r.queries.RevokeToken(ctx, db.RevokeTokenParams{
		ID: tokenID, WorkspaceID: workspaceID, UserID: userID, RevokedAt: &now,
	})
	if err != nil {
		return fmt.Errorf("revoke mcp token: %w", err)
	}
	if revoked == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// ActiveTokenByHash returns the live token with this secret hash, or domain.ErrNotFound.
func (r *Repository) ActiveTokenByHash(ctx context.Context, hash []byte, now time.Time) (domain.Token, error) {
	row, err := r.queries.ActiveTokenByHash(ctx, db.ActiveTokenByHashParams{TokenHash: hash, ExpiresAt: now})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Token{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Token{}, fmt.Errorf("select mcp token by hash: %w", err)
	}
	return toToken(db.ActiveTokenByHashRow(row)), nil
}

// RevokeTaskTokens ends every token minted for an agent task.
func (r *Repository) RevokeTaskTokens(ctx context.Context, workspaceID, taskID uuid.UUID, now time.Time) error {
	if err := r.queries.RevokeTaskTokens(ctx, db.RevokeTaskTokensParams{WorkspaceID: workspaceID, TaskID: &taskID, RevokedAt: &now}); err != nil {
		return fmt.Errorf("revoke task tokens: %w", err)
	}
	return nil
}

// TouchToken records that the token was used now; the query skips the write if it was used in
// the last minute, so a busy client does not write on every call.
func (r *Repository) TouchToken(ctx context.Context, tokenID uuid.UUID, now time.Time) error {
	if err := r.queries.TouchToken(ctx, db.TouchTokenParams{ID: tokenID, LastUsedAt: &now}); err != nil {
		return fmt.Errorf("touch mcp token: %w", err)
	}
	return nil
}

// toToken converts a token row (every token query returns the same columns) into a domain.Token.
func toToken(row db.ActiveTokenByHashRow) domain.Token {
	return domain.Token{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID,
		UserID:      row.UserID,
		Name:        row.Name,
		CreatedAt:   row.CreatedAt,
		ExpiresAt:   row.ExpiresAt,
		LastUsedAt:  row.LastUsedAt,
		Kind:        domain.TokenKind(row.Kind),
		TaskID:      row.TaskID,
	}
}
