-- MCP tokens (Part 6). Every query on a member's tokens filters by workspace and user.

-- name: CreateToken :one
INSERT INTO mcp_tokens (workspace_id, user_id, name, token_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, workspace_id, user_id, name, created_at, expires_at, last_used_at;

-- Tokens that still work, newest first.
-- name: ActiveTokens :many
SELECT id, workspace_id, user_id, name, created_at, expires_at, last_used_at
FROM mcp_tokens
WHERE workspace_id = $1 AND user_id = $2 AND revoked_at IS NULL AND expires_at > $3
ORDER BY created_at DESC;

-- name: CountActiveTokens :one
SELECT count(*) FROM mcp_tokens
WHERE workspace_id = $1 AND user_id = $2 AND revoked_at IS NULL AND expires_at > $3;

-- name: RevokeToken :execrows
UPDATE mcp_tokens SET revoked_at = $4
WHERE id = $1 AND workspace_id = $2 AND user_id = $3 AND revoked_at IS NULL;

-- The token behind a presented secret, if it still works.
-- name: ActiveTokenByHash :one
SELECT id, workspace_id, user_id, name, created_at, expires_at, last_used_at
FROM mcp_tokens
WHERE token_hash = $1 AND revoked_at IS NULL AND expires_at > $2;

-- name: TouchToken :exec
UPDATE mcp_tokens SET last_used_at = $2
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < $2::timestamptz - interval '1 minute');
