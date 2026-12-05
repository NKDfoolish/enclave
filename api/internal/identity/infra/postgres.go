// Package infra stores users in Postgres and the token revocation list in Redis.
//
// The SQL lives in queries.sql; sqlc generates the typed Go calls in the db package. This file
// maps between those generated rows and the domain types, and translates Postgres errors.
package infra

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/api/internal/identity/domain"
	"enclave/api/internal/identity/infra/db"
	"enclave/internal/platform/postgres"
)

type Repository struct {
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{queries: db.New(pool)}
}

// CreateUser inserts user, or returns domain.ErrEmailTaken if the email is used.
func (r *Repository) CreateUser(ctx context.Context, user domain.User) (domain.User, error) {
	created, err := r.queries.CreateUser(ctx, db.CreateUserParams{
		Email:        user.Email,
		DisplayName:  user.DisplayName,
		PasswordHash: user.PasswordHash,
	})
	if postgres.IsUniqueViolation(err, "users_email_key") {
		return domain.User{}, domain.ErrEmailTaken
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("insert user: %w", err)
	}
	user.ID, user.CreatedAt = created.ID, created.CreatedAt
	return user, nil
}

// UserByEmail returns the user with email, or domain.ErrNotFound.
func (r *Repository) UserByEmail(ctx context.Context, email string) (domain.User, error) {
	row, err := r.queries.UserByEmail(ctx, email)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.User{}, fmt.Errorf("select user by email: %w", err)
	}
	return domain.User{
		ID:           row.ID,
		Email:        row.Email,
		DisplayName:  row.DisplayName,
		PasswordHash: row.PasswordHash,
		CreatedAt:    row.CreatedAt,
	}, nil
}
