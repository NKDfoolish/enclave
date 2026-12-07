// Package domain holds the identity model: users and the errors of logging in and staying
// logged in.
package domain

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"
)

type User struct {
	ID          uuid.UUID
	Email       string
	DisplayName string
	// PasswordHash is an argon2id hash in PHC string format, never the password itself.
	PasswordHash string
	CreatedAt    time.Time
}

var (
	ErrInvalidInput       = errors.New("invalid input")
	ErrEmailTaken         = errors.New("email is already registered")
	ErrInvalidCredentials = errors.New("invalid email or password")
	ErrUnauthenticated    = errors.New("not authenticated")
	ErrNotFound           = errors.New("not found")
	// ErrRefreshConflict: the refresh token was rotated a moment ago, typically by another
	// browser tab. The new cookies are already set, so the client should simply retry.
	ErrRefreshConflict = errors.New("refresh token was just rotated")
	// ErrRefreshReused: a refresh token that was rotated long ago came back. Only a copy can
	// do that, so the whole login is revoked as a precaution.
	ErrRefreshReused = errors.New("refresh token reuse detected")
)

// Failed-login limits. Failures are counted in a window that starts at the first failure.
// The per-account limit is keyed by account *and* client address: keyed by account alone,
// anyone could lock any user out by typing their e-mail address with wrong passwords.
const (
	MaxFailuresPerAccount = 5
	MaxFailuresPerClient  = 50
	FailureWindow         = 15 * time.Minute
)

// TooManyAttemptsError: too many failed logins; the next attempt is accepted after RetryAfter.
type TooManyAttemptsError struct {
	RetryAfter time.Duration
}

// Error says how long to wait, in whole minutes.
func (e *TooManyAttemptsError) Error() string {
	minutes := int(math.Ceil(e.RetryAfter.Minutes()))
	if minutes <= 1 {
		return "too many failed logins; try again in a minute"
	}
	return fmt.Sprintf("too many failed logins; try again in %d minutes", minutes)
}
