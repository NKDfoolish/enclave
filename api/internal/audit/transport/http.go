// Package transport serves the audit trail over HTTP:
// GET /v1/workspaces/{workspaceID}/audit-events?limit=50&cursor=...
package transport

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/audit/app"
	"enclave/api/internal/audit/domain"
	"enclave/api/internal/auditlog"
	"enclave/api/internal/authn"
	"enclave/internal/platform/httpserver"
)

// Handler serves the audit routes.
type Handler struct {
	service *app.Service
	logger  *slog.Logger
}

// NewHandler returns the HTTP handler for the audit routes.
func NewHandler(service *app.Service, logger *slog.Logger) *Handler {
	return &Handler{service: service, logger: logger}
}

// RegisterRoutes adds the audit routes behind requireAuth.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, requireAuth httpserver.Middleware) {
	mux.Handle("GET /v1/workspaces/{workspaceID}/audit-events", requireAuth(http.HandlerFunc(h.list)))
}

type eventResponse struct {
	ID         string            `json:"id"`
	ActorID    *string           `json:"actor_id"`
	Action     string            `json:"action"`
	TargetType string            `json:"target_type"`
	TargetID   string            `json:"target_id"`
	Details    map[string]string `json:"details"`
	OccurredAt time.Time         `json:"occurred_at"`
}

// newEventResponse converts an event into its JSON shape; a deleted actor is null.
func newEventResponse(event auditlog.Event) eventResponse {
	response := eventResponse{
		ID:         event.ID.String(),
		Action:     string(event.Action),
		TargetType: event.TargetType,
		TargetID:   event.TargetID,
		Details:    event.Details,
		OccurredAt: event.OccurredAt,
	}
	if response.Details == nil {
		response.Details = map[string]string{}
	}
	if event.ActorID != uuid.Nil {
		actorID := event.ActorID.String()
		response.ActorID = &actorID
	}
	return response
}

// list handles GET .../audit-events with an optional limit and cursor.
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	workspaceID, err := uuid.Parse(r.PathValue("workspaceID"))
	if err != nil {
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
		return
	}
	query := r.URL.Query()
	limit := 0
	if raw := query.Get("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil {
			httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", "limit must be a number")
			return
		}
	}
	var after *domain.Cursor
	if raw := query.Get("cursor"); raw != "" {
		cursor, err := domain.ParseCursor(raw)
		if err != nil {
			h.writeError(w, r, err)
			return
		}
		after = &cursor
	}

	principal, _ := authn.PrincipalFrom(r.Context())
	page, err := h.service.ListEvents(r.Context(), principal, workspaceID, after, limit)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	events := make([]eventResponse, len(page.Events))
	for i, event := range page.Events {
		events[i] = newEventResponse(event)
	}
	var next *string
	if page.Next != nil {
		cursor := page.Next.String()
		next = &cursor
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"events": events, "next_cursor": next})
}

// writeError maps audit errors to HTTP responses. Unexpected errors are logged once here.
func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, domain.ErrInvalidInput):
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, domain.ErrNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, domain.ErrForbidden):
		httpserver.WriteError(w, r, http.StatusForbidden, "forbidden", domain.ErrForbidden.Error())
	default:
		h.logger.ErrorContext(r.Context(), "audit request failed",
			slog.String("request_id", httpserver.RequestIDFrom(r.Context())), slog.Any("err", err))
		httpserver.WriteError(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}
