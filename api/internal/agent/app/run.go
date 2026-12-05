package app

import (
	"time"

	"github.com/google/uuid"

	"enclave/api/internal/agent/domain"
)

// RunStatus is where a run is, as the agent service reports it.
type RunStatus string

const (
	RunNotStarted      RunStatus = "not_started"      // the agent has no checkpoint for the task
	RunRunning         RunStatus = "running"          // a worker is executing it now
	RunWaitingApproval RunStatus = "waiting_approval" // paused until the owner decides
	RunInterrupted     RunStatus = "interrupted"      // stopped mid-run (agent restart); resumable
	RunCompleted       RunStatus = "completed"
	RunRejected        RunStatus = "rejected" // the owner rejected the proposed action
	RunCancelled       RunStatus = "cancelled"
	RunFailed          RunStatus = "failed"      // an error or an exhausted limit
	RunUnavailable     RunStatus = "unavailable" // the agent service could not be reached
)

// Run is the agent's view of a task.
type Run struct {
	Status        RunStatus
	Steps         []Step
	Sources       []Source
	Comparison    string
	Draft         string
	PendingAction *Action
	DocumentID    *uuid.UUID
	Usage         Usage
	Error         string
}

// Step is one finished node of the graph, for the progress list.
type Step struct {
	Name   string
	Detail string
	At     time.Time
}

// Source is a document the agent read.
type Source struct {
	DocumentID uuid.UUID
	Title      string
}

// Action is an action the agent proposes and waits to have approved.
type Action struct {
	ActionID string
	Action   string
	Args     domain.DraftArgs
	ArgsHash string // hex, as the agent computed it
	Reason   string // why the code policy requires approval
}

// Usage is what the run has spent so far, and its limits.
type Usage struct {
	Steps           int
	ModelCalls      int
	CostMicroUSD    int64
	MaxSteps        int
	MaxModelCalls   int
	MaxCostMicroUSD int64
}
