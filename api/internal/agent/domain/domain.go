// Package domain holds agent tasks and the approvals that let the agent act.
//
// A task is one goal a member gives the agent ("find the refund policies, compare them and
// draft a reply"). The agent service runs it; the Core API owns who may start it, see it and
// approve what it proposes. An approval is bound to one action with exactly one set of inputs:
// the action's arguments are hashed, and only an approval with the same hash lets it run, so a
// changed input needs a fresh human decision.
package domain

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

const (
	// ActionSaveDraft saves the reviewed draft as an internal document. It is the only action
	// with a side effect, and the code policy requires approval for it.
	ActionSaveDraft = "save_draft"
	maxGoalLength   = 2000
)

// draftNamespace makes draft document IDs deterministic (UUID v5) and distinct from other
// name-based IDs.
var draftNamespace = uuid.MustParse("7d1f2c4e-6a0b-4f2e-9c3d-5b8a1e0f6c27")

// Task is a goal given to the agent by its owner.
type Task struct {
	ID          uuid.UUID
	WorkspaceID uuid.UUID
	UserID      uuid.UUID
	Goal        string
	CreatedAt   time.Time
	CancelledAt *time.Time
}

// Decision is a human's answer to a proposed action.
type Decision string

const (
	DecisionApproved Decision = "approved"
	DecisionRejected Decision = "rejected"
)

// Approval is a decision on one action of a task with one set of inputs.
type Approval struct {
	ID         uuid.UUID
	TaskID     uuid.UUID
	ActionID   string
	Action     string
	ArgsHash   []byte
	Decision   Decision
	DecidedBy  *uuid.UUID
	DecidedAt  time.Time
	ExecutedAt *time.Time
	// DocumentID is what the executed action created.
	DocumentID *uuid.UUID
}

// DraftArgs are the inputs of save_draft.
type DraftArgs struct {
	Title   string
	Content string
}

var (
	// ErrNotFound covers tasks that do not exist or belong to someone else.
	ErrNotFound = errors.New("not found")
	// ErrInvalidInput wraps a message the caller can act on.
	ErrInvalidInput = errors.New("invalid input")
	// ErrForbidden is returned when the owner's role does not allow the action now.
	ErrForbidden = errors.New("forbidden")
	// ErrApprovalRequired is returned when an action runs without an approval of these inputs.
	ErrApprovalRequired = errors.New("this action with these inputs has not been approved")
	// ErrActionChanged is returned when a decision names an action that is not pending (any more).
	ErrActionChanged = errors.New("the proposed action changed or is no longer pending; review it again")
	// ErrNotResumable is returned for a task that is running, waiting for approval or finished.
	ErrNotResumable = errors.New("the task cannot be resumed in its current state")
	// ErrTaskCancelled is returned when acting on a cancelled task.
	ErrTaskCancelled = errors.New("the task was cancelled")
	// ErrAgentUnavailable is returned when the agent service cannot be reached.
	ErrAgentUnavailable = errors.New("the agent is unavailable, try again later")
)

// CleanGoal trims goal and checks it is 1 to 2000 characters.
func CleanGoal(goal string) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" || utf8.RuneCountInString(goal) > maxGoalLength {
		return "", fmt.Errorf("%w: goal must be 1-2000 characters", ErrInvalidInput)
	}
	return goal, nil
}

// ArgsHash returns the SHA-256 of an action and its arguments, the value an approval binds to.
// The fields are joined with NUL bytes, which cannot appear in them, so two different inputs
// never produce the same bytes. The agent service computes the same hash (agent/src/agent/
// domain/actions.py); a test in each language pins the same example value.
func ArgsHash(action string, args DraftArgs) []byte {
	sum := sha256.Sum256([]byte(action + "\x00" + args.Title + "\x00" + args.Content))
	return sum[:]
}

// DraftDocumentID is the ID of the document an approved save_draft creates. Deriving it from the
// task and the action makes the save idempotent: running the action twice (a crash after the
// save, a retry) finds the same document instead of creating a second one.
func DraftDocumentID(taskID uuid.UUID, actionID string) uuid.UUID {
	return uuid.NewSHA1(draftNamespace, []byte(taskID.String()+"/"+actionID))
}
