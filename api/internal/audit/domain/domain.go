// Package domain holds the audit context's rules: what a page of the audit trail is and the
// errors its use cases return.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// DefaultPageSize and MaxPageSize bound one page of events.
	DefaultPageSize = 50
	MaxPageSize     = 200
)

var (
	// ErrNotFound is returned to non-members, so outsiders cannot tell the workspace exists.
	ErrNotFound = errors.New("not found")
	// ErrForbidden is returned to members whose role may not read the audit trail.
	ErrForbidden = errors.New("only admins can read the audit log")
	// ErrInvalidInput wraps a malformed page request.
	ErrInvalidInput = errors.New("invalid input")
)

// Cursor marks where a page ended: events are ordered newest first by (OccurredAt, ID), so
// the next page starts strictly after it. Keyset pagination stays fast and stable while new
// events arrive, unlike an offset.
type Cursor struct {
	OccurredAt time.Time
	ID         uuid.UUID
}

// String encodes the cursor for a URL query: "<RFC 3339 time>_<event id>".
func (c Cursor) String() string {
	return c.OccurredAt.UTC().Format(time.RFC3339Nano) + "_" + c.ID.String()
}

// ParseCursor decodes a cursor made by Cursor.String.
func ParseCursor(s string) (Cursor, error) {
	at, id, ok := strings.Cut(s, "_")
	if !ok {
		return Cursor{}, fmt.Errorf("%w: malformed cursor", ErrInvalidInput)
	}
	occurredAt, err := time.Parse(time.RFC3339Nano, at)
	if err != nil {
		return Cursor{}, fmt.Errorf("%w: malformed cursor", ErrInvalidInput)
	}
	eventID, err := uuid.Parse(id)
	if err != nil {
		return Cursor{}, fmt.Errorf("%w: malformed cursor", ErrInvalidInput)
	}
	return Cursor{OccurredAt: occurredAt, ID: eventID}, nil
}
