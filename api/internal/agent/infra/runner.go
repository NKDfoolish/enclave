package infra

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/agent/app"
	"enclave/api/internal/agent/domain"
	"enclave/internal/platform/telemetry"
)

// maxRunBytes bounds a run response (a draft and a comparison of a few documents).
const maxRunBytes = 2 << 20

// Runner calls the agent service's internal HTTP API with the shared service token.
type Runner struct {
	baseURL      string
	serviceToken string
	httpClient   *http.Client
}

// NewRunner returns a Runner for the agent service at baseURL, e.g. "http://localhost:8060".
func NewRunner(baseURL, serviceToken string, timeout time.Duration) *Runner {
	return &Runner{baseURL: baseURL, serviceToken: serviceToken, httpClient: &http.Client{
		Timeout:   timeout,
		Transport: telemetry.TracedTransport(http.DefaultTransport),
	}}
}

// Start asks the agent to run a new task.
func (r *Runner) Start(ctx context.Context, req app.StartRequest) error {
	body := map[string]string{
		"task_id":      req.TaskID.String(),
		"workspace_id": req.WorkspaceID.String(),
		"goal":         req.Goal,
		"mcp_token":    req.MCPToken,
	}
	status, _, err := r.send(ctx, http.MethodPost, "/runs", req.RequestID, body)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		return domain.ErrNotResumable
	}
	return expect(status, http.StatusAccepted)
}

// Run returns the agent's current view of a task.
func (r *Runner) Run(ctx context.Context, taskID uuid.UUID) (app.Run, error) {
	status, raw, err := r.send(ctx, http.MethodGet, "/runs/"+taskID.String(), "", nil)
	if err != nil {
		return app.Run{}, err
	}
	if status == http.StatusNotFound {
		return app.Run{Status: app.RunNotStarted}, nil
	}
	if err := expect(status, http.StatusOK); err != nil {
		return app.Run{}, err
	}
	var body runJSON
	if err := json.Unmarshal(raw, &body); err != nil {
		return app.Run{}, fmt.Errorf("decode agent run: %w", err)
	}
	return body.toRun()
}

// Resume continues a run, with the owner's decision if it waits for one.
func (r *Runner) Resume(ctx context.Context, req app.ResumeRequest) error {
	body := map[string]any{"mcp_token": req.MCPToken}
	if d := req.Decision; d != nil {
		body["decision"] = map[string]any{
			"action_id": d.ActionID,
			"approved":  d.Approved,
			"args":      map[string]string{"title": d.Args.Title, "content": d.Args.Content},
			"args_hash": d.ArgsHash,
		}
	}
	status, _, err := r.send(ctx, http.MethodPost, "/runs/"+req.TaskID.String()+"/resume", req.RequestID, body)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		return domain.ErrNotResumable
	}
	return expect(status, http.StatusAccepted)
}

// Cancel tells the agent to stop a run at its next step.
func (r *Runner) Cancel(ctx context.Context, taskID uuid.UUID) error {
	status, _, err := r.send(ctx, http.MethodPost, "/runs/"+taskID.String()+"/cancel", "", nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return nil // never started: nothing to stop
	}
	return expect(status, http.StatusAccepted)
}

// send makes one call and returns the status and body. A network failure is ErrAgentUnavailable.
func (r *Runner) send(ctx context.Context, method, path, requestID string, payload any) (int, []byte, error) {
	if r.baseURL == "" {
		return 0, nil, domain.ErrAgentUnavailable
	}
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, fmt.Errorf("encode agent request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.baseURL+path, body)
	if err != nil {
		return 0, nil, fmt.Errorf("build agent request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+r.serviceToken)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if requestID != "" {
		req.Header.Set("X-Request-ID", requestID)
	}
	resp, err := r.httpClient.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("%w: %w", domain.ErrAgentUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxRunBytes))
	if err != nil {
		return 0, nil, fmt.Errorf("%w: read response: %w", domain.ErrAgentUnavailable, err)
	}
	return resp.StatusCode, raw, nil
}

// expect returns ErrAgentUnavailable unless status is want.
func expect(status, want int) error {
	if status != want {
		return fmt.Errorf("%w: agent answered %d", domain.ErrAgentUnavailable, status)
	}
	return nil
}

// runJSON is the agent service's run shape (agent/src/agent/transport/http.py).
type runJSON struct {
	Status string `json:"status"`
	Steps  []struct {
		Name   string    `json:"name"`
		Detail string    `json:"detail"`
		At     time.Time `json:"at"`
	} `json:"steps"`
	Sources []struct {
		DocumentID string `json:"document_id"`
		Title      string `json:"title"`
	} `json:"sources"`
	Comparison    string `json:"comparison"`
	Draft         string `json:"draft"`
	PendingAction *struct {
		ActionID string `json:"action_id"`
		Action   string `json:"action"`
		Args     struct {
			Title   string `json:"title"`
			Content string `json:"content"`
		} `json:"args"`
		ArgsHash string `json:"args_hash"`
		Reason   string `json:"reason"`
	} `json:"pending_action"`
	DocumentID *string `json:"document_id"`
	Usage      struct {
		Steps           int   `json:"steps"`
		ModelCalls      int   `json:"model_calls"`
		CostMicroUSD    int64 `json:"cost_microusd"`
		MaxSteps        int   `json:"max_steps"`
		MaxModelCalls   int   `json:"max_model_calls"`
		MaxCostMicroUSD int64 `json:"max_cost_microusd"`
	} `json:"usage"`
	Error string `json:"error"`
}

// toRun converts the agent's JSON into an app.Run.
func (j runJSON) toRun() (app.Run, error) {
	run := app.Run{
		Status:     app.RunStatus(j.Status),
		Comparison: j.Comparison,
		Draft:      j.Draft,
		Error:      j.Error,
		Usage: app.Usage{
			Steps: j.Usage.Steps, ModelCalls: j.Usage.ModelCalls, CostMicroUSD: j.Usage.CostMicroUSD,
			MaxSteps: j.Usage.MaxSteps, MaxModelCalls: j.Usage.MaxModelCalls, MaxCostMicroUSD: j.Usage.MaxCostMicroUSD,
		},
	}
	for _, s := range j.Steps {
		run.Steps = append(run.Steps, app.Step{Name: s.Name, Detail: s.Detail, At: s.At})
	}
	for _, s := range j.Sources {
		id, err := uuid.Parse(s.DocumentID)
		if err != nil {
			return app.Run{}, fmt.Errorf("agent returned source id %q: %w", s.DocumentID, err)
		}
		run.Sources = append(run.Sources, app.Source{DocumentID: id, Title: s.Title})
	}
	if p := j.PendingAction; p != nil {
		run.PendingAction = &app.Action{
			ActionID: p.ActionID,
			Action:   p.Action,
			Args:     domain.DraftArgs{Title: p.Args.Title, Content: p.Args.Content},
			ArgsHash: p.ArgsHash,
			Reason:   p.Reason,
		}
	}
	if j.DocumentID != nil {
		id, err := uuid.Parse(*j.DocumentID)
		if err != nil {
			return app.Run{}, fmt.Errorf("agent returned document id %q: %w", *j.DocumentID, err)
		}
		run.DocumentID = &id
	}
	return run, nil
}
