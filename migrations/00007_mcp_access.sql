-- MCP server (Part 6): which workspaces allow MCP clients, and the tokens those clients use.
-- The Core API owns both: admins set the policy, each member manages their own tokens.

-- +goose Up

-- An MCP client (Claude Desktop, an IDE, an agent) runs outside Enclave's control and sends
-- what it reads to its own model, so letting one in is the admin's data-sharing decision. Off
-- by default; turning it off blocks every existing token at its next call.
ALTER TABLE workspace_ai_settings
    ADD COLUMN mcp_clients_allowed boolean NOT NULL DEFAULT false;

-- A token lets one MCP client act as one member in one workspace, read-only. The client gets
-- the member's current role on every call (a role change or removal applies at once). Only the
-- SHA-256 of the token is stored; the plain token is shown once, at creation.
CREATE TABLE mcp_tokens (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    -- A label the member chooses, e.g. "Claude Desktop on my laptop".
    name         text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 100),
    token_hash   bytea NOT NULL UNIQUE,
    created_at   timestamptz NOT NULL DEFAULT now(),
    expires_at   timestamptz NOT NULL,
    revoked_at   timestamptz,
    -- Updated at most once a minute, so a busy client does not write on every call.
    last_used_at timestamptz,
    CHECK (expires_at > created_at)
);

-- A member's tokens in a workspace, for the token list in the web UI.
CREATE INDEX mcp_tokens_workspace_user_idx ON mcp_tokens (workspace_id, user_id);

-- +goose Down

DROP TABLE mcp_tokens;
ALTER TABLE workspace_ai_settings DROP COLUMN mcp_clients_allowed;
