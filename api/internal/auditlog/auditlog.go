// Package auditlog describes the audit events the Core API's contexts record, and turns one into
// an outbox job. A context enqueues the job in the same transaction as the change it describes,
// so the change and its record commit together or not at all; the audit context's job handler
// then writes the row. No context but audit ever touches the audit_events table.
package auditlog

import (
	"time"

	"github.com/google/uuid"

	"enclave/internal/platform/outbox"
)

// JobRecord is the outbox job kind that writes one audit event.
const JobRecord = "audit.record"

// Action names what happened. Values are stable: they are stored and filtered on.
type Action string

const (
	ActionRoleChanged        Action = "member.role_changed"
	ActionMemberRemoved      Action = "member.removed"
	ActionMemberJoined       Action = "member.joined"
	ActionInvitationCreated  Action = "invitation.created"
	ActionInvitationRevoked  Action = "invitation.revoked"
	ActionAISettingsChanged  Action = "ai_settings.changed"
	ActionDocumentUpdated    Action = "document.updated"
	ActionDocumentDeleted    Action = "document.deleted"
	ActionMCPTokenCreated    Action = "mcp_token.created" //nolint:gosec // an action name, not a credential
	ActionMCPTokenRevoked    Action = "mcp_token.revoked" //nolint:gosec // an action name, not a credential
	ActionAgentActionDecided Action = "agent_action.decided"
)

// Event is one security-relevant change in a workspace. Details holds small facts (a role, a
// visibility, a provider list), never document text, questions or secrets.
type Event struct {
	// ID makes recording idempotent: the outbox may run the job more than once.
	ID          uuid.UUID         `json:"id"`
	WorkspaceID uuid.UUID         `json:"workspace_id"`
	ActorID     uuid.UUID         `json:"actor_id"`
	Action      Action            `json:"action"`
	TargetType  string            `json:"target_type"`
	TargetID    string            `json:"target_id"`
	Details     map[string]string `json:"details,omitempty"`
	OccurredAt  time.Time         `json:"occurred_at"`
}

// NewJob returns the outbox job that records event, giving it an ID and the current time.
func NewJob(event Event) (outbox.Job, error) {
	event.ID = uuid.New()
	event.OccurredAt = time.Now().UTC()
	return outbox.NewJob(JobRecord, event)
}
