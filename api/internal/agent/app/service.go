// Package app implements agent tasks: starting the agent on a goal, showing its progress,
// approving or rejecting what it proposes, resuming and cancelling it, and executing an approved
// action.
//
// The agent service (Python, LangGraph) runs the graph and keeps its checkpoints; this package
// decides who may do what:
//   - only the task's owner sees or steers it (else ErrNotFound, as for conversations);
//   - each start and resume mints a fresh 30-minute MCP token for the owner, which fails if they
//     left the workspace, so permissions are checked again after every pause;
//   - an action runs only if a stored approval matches its exact inputs (ArgsHash), and the
//     owner's role is checked again at that moment by the document context.
package app

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/agent/domain"
	"enclave/api/internal/auditlog"
	"enclave/api/internal/authn"
	documentapp "enclave/api/internal/document/app"
	documentdomain "enclave/api/internal/document/domain"
	mcpaccessdomain "enclave/api/internal/mcpaccess/domain"
	workspacedomain "enclave/api/internal/workspace/domain"
	"enclave/internal/platform/outbox"
)

// Memberships is the part of the workspace context the agent depends on.
type Memberships interface {
	MemberRole(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (workspacedomain.Role, error)
}

// Tokens mints and revokes the MCP tokens agent runs use (the mcpaccess context).
type Tokens interface {
	CreateAgentToken(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID) (string, error)
	RevokeTaskTokens(ctx context.Context, workspaceID, taskID uuid.UUID) error
}

// Documents saves an approved draft (the document context).
type Documents interface {
	SaveText(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID, in documentapp.SaveTextInput) (documentdomain.Document, error)
}

// Repository stores tasks and approvals. Task methods take the owner, so a query can never return
// another member's task.
type Repository interface {
	CreateTask(ctx context.Context, workspaceID, userID uuid.UUID, goal string) (domain.Task, error)
	Task(ctx context.Context, workspaceID, userID, taskID uuid.UUID) (domain.Task, error)
	Tasks(ctx context.Context, workspaceID, userID uuid.UUID) ([]domain.Task, error)
	// CancelTask returns domain.ErrNotFound if the task is missing or already cancelled.
	CancelTask(ctx context.Context, workspaceID, userID, taskID uuid.UUID, now time.Time) error
	// RecordDecision enqueues audit in the same transaction as the decision.
	RecordDecision(ctx context.Context, approval domain.Approval, audit outbox.Job) (domain.Approval, error)
	// Approval returns domain.ErrNotFound when no decision matches these exact inputs.
	Approval(ctx context.Context, taskID uuid.UUID, actionID string, argsHash []byte) (domain.Approval, error)
	MarkExecuted(ctx context.Context, approvalID, documentID uuid.UUID, now time.Time) error
}

// Runner is the agent service.
type Runner interface {
	Start(ctx context.Context, req StartRequest) error
	// Run returns the run's current state; Status is RunNotStarted if the agent has none.
	Run(ctx context.Context, taskID uuid.UUID) (Run, error)
	Resume(ctx context.Context, req ResumeRequest) error
	Cancel(ctx context.Context, taskID uuid.UUID) error
}

// StartRequest starts a run.
type StartRequest struct {
	TaskID      uuid.UUID
	WorkspaceID uuid.UUID
	Goal        string
	MCPToken    string
	RequestID   string
}

// ResumeRequest continues a paused or interrupted run, with a decision if it waits for one.
type ResumeRequest struct {
	TaskID    uuid.UUID
	MCPToken  string
	Decision  *RunDecision
	RequestID string
}

// RunDecision is the owner's answer to the pending action, with the inputs they approved
// (possibly edited) and their hash.
type RunDecision struct {
	ActionID string
	Approved bool
	Args     domain.DraftArgs
	ArgsHash string // hex
}

// Service is the agent use cases.
type Service struct {
	memberships Memberships
	tokens      Tokens
	documents   Documents
	runner      Runner
	repo        Repository
	now         func() time.Time
}

// NewService builds the agent service from its ports.
func NewService(memberships Memberships, tokens Tokens, documents Documents, runner Runner, repo Repository) *Service {
	return &Service{
		memberships: memberships,
		tokens:      tokens,
		documents:   documents,
		runner:      runner,
		repo:        repo,
		now:         time.Now,
	}
}

// TaskView is a task with the agent's current view of its run.
type TaskView struct {
	Task domain.Task
	Run  Run
}

// StartTask creates a task and starts the agent on it. Every member may use the agent; what it
// can read is what they can read. If the agent service is down the task is still created and
// can be resumed later.
func (s *Service) StartTask(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID, goal, requestID string) (domain.Task, error) {
	if err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return domain.Task{}, err
	}
	goal, err := domain.CleanGoal(goal)
	if err != nil {
		return domain.Task{}, err
	}
	task, err := s.repo.CreateTask(ctx, workspaceID, caller.UserID, goal)
	if err != nil {
		return domain.Task{}, fmt.Errorf("create task: %w", err)
	}
	if err := s.start(ctx, caller, task, requestID); err != nil {
		return task, err
	}
	return task, nil
}

// ListTasks returns the caller's own tasks in a workspace, newest first.
func (s *Service) ListTasks(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) ([]domain.Task, error) {
	if err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return nil, err
	}
	tasks, err := s.repo.Tasks(ctx, workspaceID, caller.UserID)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	return tasks, nil
}

// GetTask returns one of the caller's tasks with its run. If the agent service is down the run
// status is RunUnavailable rather than an error, so the task stays visible.
func (s *Service) GetTask(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID) (TaskView, error) {
	task, err := s.ownTask(ctx, caller, workspaceID, taskID)
	if err != nil {
		return TaskView{}, err
	}
	run, err := s.runner.Run(ctx, task.ID)
	if errors.Is(err, domain.ErrAgentUnavailable) {
		run = Run{Status: RunUnavailable}
	} else if err != nil {
		return TaskView{}, err
	}
	if task.CancelledAt != nil {
		run.Status = RunCancelled
		run.PendingAction = nil
	}
	return TaskView{Task: task, Run: run}, nil
}

// DecisionInput is the owner's decision on the pending action. Title and Content are what the
// owner approves, edited or not.
type DecisionInput struct {
	ActionID  string
	Approve   bool
	Title     string
	Content   string
	RequestID string
}

// Decide records the owner's approval or rejection of exactly the pending action with exactly
// the given inputs, then resumes the run. If the agent proposed something else meanwhile, it
// returns ErrActionChanged and nothing is recorded.
func (s *Service) Decide(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID, in DecisionInput) error {
	task, err := s.ownTask(ctx, caller, workspaceID, taskID)
	if err != nil {
		return err
	}
	if task.CancelledAt != nil {
		return domain.ErrTaskCancelled
	}
	run, err := s.runner.Run(ctx, task.ID)
	if err != nil {
		return err
	}
	pending := run.PendingAction
	if run.Status != RunWaitingApproval || pending == nil || pending.ActionID != in.ActionID {
		return domain.ErrActionChanged
	}

	args := domain.DraftArgs{Title: in.Title, Content: in.Content}
	if in.Title == "" && in.Content == "" {
		args = pending.Args // approved as proposed
	}
	hash := domain.ArgsHash(pending.Action, args)
	decision := domain.DecisionRejected
	if in.Approve {
		decision = domain.DecisionApproved
	}
	audit, err := auditlog.NewJob(auditlog.Event{
		WorkspaceID: workspaceID, ActorID: caller.UserID, Action: auditlog.ActionAgentActionDecided,
		TargetType: "agent_task", TargetID: task.ID.String(),
		Details: map[string]string{"action": pending.Action, "action_id": pending.ActionID, "decision": string(decision)},
	})
	if err != nil {
		return err
	}
	if _, err := s.repo.RecordDecision(ctx, domain.Approval{
		TaskID:    task.ID,
		ActionID:  pending.ActionID,
		Action:    pending.Action,
		ArgsHash:  hash,
		Decision:  decision,
		DecidedBy: &caller.UserID,
	}, audit); err != nil {
		return fmt.Errorf("record decision: %w", err)
	}

	token, err := s.tokens.CreateAgentToken(ctx, caller, workspaceID, task.ID)
	if err != nil {
		return s.memberError(err)
	}
	return s.runner.Resume(ctx, ResumeRequest{
		TaskID:   task.ID,
		MCPToken: token,
		Decision: &RunDecision{
			ActionID: pending.ActionID,
			Approved: in.Approve,
			Args:     args,
			ArgsHash: hex.EncodeToString(hash),
		},
		RequestID: in.RequestID,
	})
}

// ResumeTask continues a run that was interrupted (the agent restarted mid-run) or never
// started (the agent was down). A fresh token is minted, so a removed member cannot resume.
func (s *Service) ResumeTask(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID, requestID string) error {
	task, err := s.ownTask(ctx, caller, workspaceID, taskID)
	if err != nil {
		return err
	}
	if task.CancelledAt != nil {
		return domain.ErrTaskCancelled
	}
	run, err := s.runner.Run(ctx, task.ID)
	if err != nil {
		return err
	}
	switch run.Status {
	case RunNotStarted:
		return s.start(ctx, caller, task, requestID)
	case RunInterrupted:
		token, err := s.tokens.CreateAgentToken(ctx, caller, workspaceID, task.ID)
		if err != nil {
			return s.memberError(err)
		}
		return s.runner.Resume(ctx, ResumeRequest{TaskID: task.ID, MCPToken: token, RequestID: requestID})
	default:
		return domain.ErrNotResumable
	}
}

// CancelTask stops a task: it is marked cancelled, its tokens are revoked (so even a run still
// in progress can read and act no more), and the agent is told to stop.
func (s *Service) CancelTask(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID) error {
	task, err := s.ownTask(ctx, caller, workspaceID, taskID)
	if err != nil {
		return err
	}
	if err := s.repo.CancelTask(ctx, workspaceID, caller.UserID, task.ID, s.now()); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return domain.ErrTaskCancelled
		}
		return fmt.Errorf("cancel task %s: %w", task.ID, err)
	}
	if err := s.tokens.RevokeTaskTokens(ctx, workspaceID, task.ID); err != nil {
		return err
	}
	// The tokens are already revoked; telling the agent only stops it sooner.
	if err := s.runner.Cancel(ctx, task.ID); err != nil && !errors.Is(err, domain.ErrAgentUnavailable) {
		return err
	}
	return nil
}

// ExecuteDraftInput is a save_draft call arriving through the MCP server with an agent token.
type ExecuteDraftInput struct {
	UserID      uuid.UUID
	WorkspaceID uuid.UUID
	TaskID      uuid.UUID
	ActionID    string
	Args        domain.DraftArgs
}

// ExecuteApprovedDraft saves the draft if, and only if, the owner approved this action with
// exactly these inputs, the task is not cancelled, and the owner may still add documents. Running
// it again returns the same document (replayed = true) instead of creating another.
func (s *Service) ExecuteApprovedDraft(ctx context.Context, in ExecuteDraftInput) (documentID uuid.UUID, replayed bool, err error) {
	caller := authn.Principal{UserID: in.UserID}
	task, err := s.ownTask(ctx, caller, in.WorkspaceID, in.TaskID)
	if err != nil {
		return uuid.Nil, false, err
	}
	if task.CancelledAt != nil {
		return uuid.Nil, false, domain.ErrTaskCancelled
	}
	approval, err := s.repo.Approval(ctx, task.ID, in.ActionID, domain.ArgsHash(domain.ActionSaveDraft, in.Args))
	if errors.Is(err, domain.ErrNotFound) {
		return uuid.Nil, false, domain.ErrApprovalRequired
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("load approval: %w", err)
	}
	if approval.Decision != domain.DecisionApproved {
		return uuid.Nil, false, domain.ErrApprovalRequired
	}
	if approval.ExecutedAt != nil && approval.DocumentID != nil {
		return *approval.DocumentID, true, nil
	}

	doc, err := s.documents.SaveText(ctx, caller, in.WorkspaceID, documentapp.SaveTextInput{
		DocumentID: domain.DraftDocumentID(task.ID, in.ActionID),
		Title:      in.Args.Title,
		Content:    []byte(in.Args.Content),
	})
	switch {
	case errors.Is(err, documentdomain.ErrForbidden), errors.Is(err, documentdomain.ErrNotFound):
		return uuid.Nil, false, domain.ErrForbidden
	case errors.Is(err, documentdomain.ErrInvalidInput):
		return uuid.Nil, false, fmt.Errorf("%w: %w", domain.ErrInvalidInput, err)
	case err != nil:
		return uuid.Nil, false, fmt.Errorf("save draft: %w", err)
	}
	if err := s.repo.MarkExecuted(ctx, approval.ID, doc.ID, s.now()); err != nil {
		return uuid.Nil, false, fmt.Errorf("mark approval executed: %w", err)
	}
	return doc.ID, false, nil
}

// start mints a token and asks the agent service to run the task.
func (s *Service) start(ctx context.Context, caller authn.Principal, task domain.Task, requestID string) error {
	token, err := s.tokens.CreateAgentToken(ctx, caller, task.WorkspaceID, task.ID)
	if err != nil {
		return s.memberError(err)
	}
	return s.runner.Start(ctx, StartRequest{
		TaskID:      task.ID,
		WorkspaceID: task.WorkspaceID,
		Goal:        task.Goal,
		MCPToken:    token,
		RequestID:   requestID,
	})
}

// ownTask returns the caller's task, or domain.ErrNotFound if they are not a member or it is not
// theirs.
func (s *Service) ownTask(ctx context.Context, caller authn.Principal, workspaceID, taskID uuid.UUID) (domain.Task, error) {
	if err := s.requireMember(ctx, caller, workspaceID); err != nil {
		return domain.Task{}, err
	}
	return s.repo.Task(ctx, workspaceID, caller.UserID, taskID)
}

// requireMember returns domain.ErrNotFound unless the caller belongs to the workspace.
func (s *Service) requireMember(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) error {
	_, err := s.memberships.MemberRole(ctx, caller, workspaceID)
	if errors.Is(err, workspacedomain.ErrNotFound) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load role in workspace %s: %w", workspaceID, err)
	}
	return nil
}

// memberError maps a failed token mint: a non-member is ErrNotFound, anything else is wrapped.
func (s *Service) memberError(err error) error {
	if errors.Is(err, mcpaccessdomain.ErrNotFound) {
		return domain.ErrNotFound
	}
	return fmt.Errorf("create agent token: %w", err)
}
