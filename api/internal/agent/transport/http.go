// Package transport exposes agent tasks over HTTP, behind the session cookie. Only a task's
// owner sees or steers it:
//
//	POST /v1/workspaces/{ws}/agent/tasks                       start {goal}
//	GET  /v1/workspaces/{ws}/agent/tasks                       list own
//	GET  /v1/workspaces/{ws}/agent/tasks/{taskID}              task + run (polled by the UI)
//	POST /v1/workspaces/{ws}/agent/tasks/{taskID}/decision     approve or reject the pending action
//	POST /v1/workspaces/{ws}/agent/tasks/{taskID}/resume       continue an interrupted run
//	POST /v1/workspaces/{ws}/agent/tasks/{taskID}/cancel
package transport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/agent/app"
	"enclave/api/internal/agent/domain"
	"enclave/api/internal/authn"
	"enclave/internal/platform/httpserver"
)

// Handler serves the agent routes.
type Handler struct {
	service *app.Service
	logger  *slog.Logger
}

// NewHandler returns the HTTP handler for the agent routes.
func NewHandler(service *app.Service, logger *slog.Logger) *Handler {
	return &Handler{service: service, logger: logger}
}

// RegisterRoutes adds the agent routes to mux, all behind requireAuth.
func (h *Handler) RegisterRoutes(mux *http.ServeMux, requireAuth httpserver.Middleware) {
	const base = "/v1/workspaces/{workspaceID}/agent/tasks"
	routes := map[string]http.HandlerFunc{
		"POST " + base:                        h.start,
		"GET " + base:                         h.list,
		"GET " + base + "/{taskID}":           h.get,
		"POST " + base + "/{taskID}/decision": h.decide,
		"POST " + base + "/{taskID}/resume":   h.resume,
		"POST " + base + "/{taskID}/cancel":   h.cancel,
	}
	for pattern, handler := range routes {
		mux.Handle(pattern, requireAuth(handler))
	}
}

type taskResponse struct {
	ID          string     `json:"id"`
	Goal        string     `json:"goal"`
	CreatedAt   time.Time  `json:"created_at"`
	CancelledAt *time.Time `json:"cancelled_at"`
}

// newTaskResponse converts a task into its JSON shape.
func newTaskResponse(t domain.Task) taskResponse {
	return taskResponse{ID: t.ID.String(), Goal: t.Goal, CreatedAt: t.CreatedAt, CancelledAt: t.CancelledAt}
}

// start handles POST .../agent/tasks {goal}. The task is created even if the agent is down; the
// response then says so and the task can be resumed.
func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}
	var body struct {
		Goal string `json:"goal"`
	}
	if err := httpserver.ReadJSON(w, r, &body); err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	task, err := h.service.StartTask(r.Context(), caller(r), workspaceID, body.Goal, httpserver.RequestIDFrom(r.Context()))
	if err != nil && task.ID == uuid.Nil {
		h.writeError(w, r, err)
		return
	}
	response := map[string]any{"task": newTaskResponse(task), "started": err == nil}
	if err != nil {
		h.logger.WarnContext(r.Context(), "agent task created but not started",
			slog.String("request_id", httpserver.RequestIDFrom(r.Context())), slog.Any("err", err))
	}
	httpserver.WriteJSON(w, http.StatusCreated, response)
}

// list handles GET .../agent/tasks.
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}
	tasks, err := h.service.ListTasks(r.Context(), caller(r), workspaceID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	items := make([]taskResponse, len(tasks))
	for i, task := range tasks {
		items[i] = newTaskResponse(task)
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"tasks": items})
}

type runResponse struct {
	Status        string           `json:"status"`
	Steps         []stepResponse   `json:"steps"`
	Sources       []sourceResponse `json:"sources"`
	Comparison    string           `json:"comparison"`
	Draft         string           `json:"draft"`
	PendingAction *actionResponse  `json:"pending_action"`
	DocumentID    *string          `json:"document_id"`
	Usage         map[string]int64 `json:"usage"`
	Error         string           `json:"error,omitempty"`
}

type stepResponse struct {
	Name   string    `json:"name"`
	Detail string    `json:"detail"`
	At     time.Time `json:"at"`
}

type sourceResponse struct {
	DocumentID string `json:"document_id"`
	Title      string `json:"title"`
}

type actionResponse struct {
	ActionID string            `json:"action_id"`
	Action   string            `json:"action"`
	Args     map[string]string `json:"args"`
	ArgsHash string            `json:"args_hash"`
	Reason   string            `json:"reason"`
}

// newRunResponse converts a run into its JSON shape.
func newRunResponse(run app.Run) runResponse {
	response := runResponse{
		Status:     string(run.Status),
		Steps:      []stepResponse{},
		Sources:    []sourceResponse{},
		Comparison: run.Comparison,
		Draft:      run.Draft,
		Error:      run.Error,
		Usage: map[string]int64{
			"steps": int64(run.Usage.Steps), "model_calls": int64(run.Usage.ModelCalls),
			"cost_microusd": run.Usage.CostMicroUSD, "max_steps": int64(run.Usage.MaxSteps),
			"max_model_calls": int64(run.Usage.MaxModelCalls), "max_cost_microusd": run.Usage.MaxCostMicroUSD,
		},
	}
	for _, s := range run.Steps {
		response.Steps = append(response.Steps, stepResponse(s))
	}
	for _, s := range run.Sources {
		response.Sources = append(response.Sources, sourceResponse{DocumentID: s.DocumentID.String(), Title: s.Title})
	}
	if a := run.PendingAction; a != nil {
		response.PendingAction = &actionResponse{
			ActionID: a.ActionID, Action: a.Action, ArgsHash: a.ArgsHash, Reason: a.Reason,
			Args: map[string]string{"title": a.Args.Title, "content": a.Args.Content},
		}
	}
	if run.DocumentID != nil {
		id := run.DocumentID.String()
		response.DocumentID = &id
	}
	return response
}

// get handles GET .../agent/tasks/{taskID}.
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	workspaceID, taskID, ok := taskPath(w, r)
	if !ok {
		return
	}
	view, err := h.service.GetTask(r.Context(), caller(r), workspaceID, taskID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, map[string]any{"task": newTaskResponse(view.Task), "run": newRunResponse(view.Run)})
}

// decide handles POST .../{taskID}/decision {action_id, decision, title?, content?}.
func (h *Handler) decide(w http.ResponseWriter, r *http.Request) {
	workspaceID, taskID, ok := taskPath(w, r)
	if !ok {
		return
	}
	var body struct {
		ActionID string `json:"action_id"`
		Decision string `json:"decision"`
		Title    string `json:"title"`
		Content  string `json:"content"`
	}
	if err := httpserver.ReadJSON(w, r, &body); err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if body.Decision != "approve" && body.Decision != "reject" {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", `decision must be "approve" or "reject"`)
		return
	}
	err := h.service.Decide(r.Context(), caller(r), workspaceID, taskID, app.DecisionInput{
		ActionID:  body.ActionID,
		Approve:   body.Decision == "approve",
		Title:     body.Title,
		Content:   body.Content,
		RequestID: httpserver.RequestIDFrom(r.Context()),
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// resume handles POST .../{taskID}/resume.
func (h *Handler) resume(w http.ResponseWriter, r *http.Request) {
	workspaceID, taskID, ok := taskPath(w, r)
	if !ok {
		return
	}
	if err := h.service.ResumeTask(r.Context(), caller(r), workspaceID, taskID, httpserver.RequestIDFrom(r.Context())); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

// cancel handles POST .../{taskID}/cancel.
func (h *Handler) cancel(w http.ResponseWriter, r *http.Request) {
	workspaceID, taskID, ok := taskPath(w, r)
	if !ok {
		return
	}
	if err := h.service.CancelTask(r.Context(), caller(r), workspaceID, taskID); err != nil {
		h.writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// taskPath parses the workspace and task IDs from the path.
func taskPath(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return uuid.Nil, uuid.Nil, false
	}
	taskID, ok := pathID(w, r, "taskID")
	return workspaceID, taskID, ok
}

// pathID parses a UUID path value; an invalid one is reported as not found.
func pathID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
		return uuid.Nil, false
	}
	return id, true
}

// writeError maps agent errors to HTTP responses. Unexpected errors are logged once here.
func (h *Handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case r.Context().Err() != nil:
		return // the caller left
	case errors.Is(err, domain.ErrInvalidInput):
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_input", err.Error())
	case errors.Is(err, domain.ErrNotFound):
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, domain.ErrActionChanged):
		httpserver.WriteError(w, r, http.StatusConflict, "action_changed", domain.ErrActionChanged.Error())
	case errors.Is(err, domain.ErrNotResumable):
		httpserver.WriteError(w, r, http.StatusConflict, "not_resumable", domain.ErrNotResumable.Error())
	case errors.Is(err, domain.ErrTaskCancelled):
		httpserver.WriteError(w, r, http.StatusConflict, "task_cancelled", domain.ErrTaskCancelled.Error())
	case errors.Is(err, domain.ErrAgentUnavailable), errors.Is(err, context.DeadlineExceeded):
		h.logError(r, err)
		httpserver.WriteError(w, r, http.StatusBadGateway, "agent_unavailable", domain.ErrAgentUnavailable.Error())
	default:
		h.logError(r, err)
		httpserver.WriteError(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

// logError logs an unexpected error once, with the request ID.
func (h *Handler) logError(r *http.Request, err error) {
	h.logger.ErrorContext(r.Context(), "agent request failed",
		slog.String("request_id", httpserver.RequestIDFrom(r.Context())),
		slog.Any("err", err),
	)
}

// caller returns the authenticated user that requireAuth put in the request context.
func caller(r *http.Request) authn.Principal {
	principal, _ := authn.PrincipalFrom(r.Context())
	return principal
}
