-- name: CreateWorkspace :one
INSERT INTO workspaces (name) VALUES ($1)
RETURNING id, name, created_at;

-- name: AddMember :exec
INSERT INTO memberships (workspace_id, user_id, role) VALUES ($1, $2, $3);

-- name: WorkspacesForUser :many
SELECT w.id, w.name, w.created_at, m.role
FROM memberships m
JOIN workspaces w ON w.id = m.workspace_id
WHERE m.user_id = $1
ORDER BY w.name, w.id;

-- name: WorkspaceForUser :one
SELECT w.id, w.name, w.created_at, m.role
FROM memberships m
JOIN workspaces w ON w.id = m.workspace_id
WHERE m.workspace_id = $1 AND m.user_id = $2;

-- name: Members :many
SELECT u.id, u.email, u.display_name, m.role, m.created_at
FROM memberships m
JOIN users u ON u.id = m.user_id
WHERE m.workspace_id = $1
ORDER BY u.display_name, u.id;

-- name: IsMemberEmail :one
SELECT EXISTS (
    SELECT 1
    FROM memberships m
    JOIN users u ON u.id = m.user_id
    WHERE m.workspace_id = $1 AND u.email = $2
);

-- name: LockWorkspace :one
SELECT id FROM workspaces WHERE id = $1 FOR UPDATE;

-- name: MemberRole :one
SELECT role FROM memberships WHERE workspace_id = $1 AND user_id = $2;

-- name: CountAdmins :one
SELECT count(*) FROM memberships WHERE workspace_id = $1 AND role = $2;

-- name: ChangeRole :exec
UPDATE memberships SET role = $3 WHERE workspace_id = $1 AND user_id = $2;

-- name: RemoveMember :exec
DELETE FROM memberships WHERE workspace_id = $1 AND user_id = $2;

-- The "one open invitation per email" index cannot see expiry (now() is not allowed in an
-- index predicate), so expired invitations are closed before a new one is created.
-- name: CloseExpiredInvitations :exec
UPDATE invitations
SET revoked_at = now()
WHERE workspace_id = $1 AND email = $2
  AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at <= now();

-- name: CreateInvitation :one
INSERT INTO invitations (workspace_id, email, role, token_hash, invited_by, expires_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING id, created_at;

-- name: OpenInvitations :many
SELECT id, workspace_id, email, role, token_hash, invited_by,
       created_at, expires_at, accepted_at, revoked_at
FROM invitations
WHERE workspace_id = $1 AND accepted_at IS NULL AND revoked_at IS NULL
  AND expires_at > sqlc.arg(now)::timestamptz
ORDER BY created_at DESC;

-- name: InvitationByTokenHash :one
SELECT id, workspace_id, email, role, token_hash, invited_by,
       created_at, expires_at, accepted_at, revoked_at
FROM invitations
WHERE token_hash = $1;

-- The WHERE re-checks that the invitation is still open, so two concurrent accepts of the
-- same link cannot both succeed.
-- name: MarkInvitationAccepted :one
UPDATE invitations
SET accepted_at = sqlc.arg(now)::timestamptz
WHERE id = sqlc.arg(id) AND accepted_at IS NULL AND revoked_at IS NULL
  AND expires_at > sqlc.arg(now)::timestamptz
RETURNING workspace_id, role;

-- name: RevokeInvitation :execrows
UPDATE invitations
SET revoked_at = sqlc.arg(now)::timestamptz
WHERE workspace_id = $1 AND id = $2 AND accepted_at IS NULL AND revoked_at IS NULL;

-- A workspace without a row uses the default: no external providers.
-- name: AISettings :one
SELECT external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_at
FROM workspace_ai_settings WHERE workspace_id = $1;

-- name: SaveAISettings :one
INSERT INTO workspace_ai_settings (workspace_id, external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_by)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (workspace_id) DO UPDATE
SET external_providers = EXCLUDED.external_providers,
    mcp_clients_allowed = EXCLUDED.mcp_clients_allowed,
    redact_pii = EXCLUDED.redact_pii,
    monthly_budget_microusd = EXCLUDED.monthly_budget_microusd,
    updated_by = EXCLUDED.updated_by,
    updated_at = now()
RETURNING external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_at;

-- llm_usage belongs to the LLM Gateway; the Core API only sums it to show admins the spend
-- against the budget, the same sum the gateway compares with the cap.
-- name: SpentThisMonth :one
SELECT coalesce(sum(cost_microusd), 0)::bigint
FROM llm_usage
WHERE workspace_id = $1
  AND created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
