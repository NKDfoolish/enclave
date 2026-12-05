-- Agent (Part 7): tasks a member gives the agent, the approvals bound to exact actions, MCP
-- tokens minted for one task, and a schema for LangGraph's checkpoints.

-- +goose Up

-- A task: one goal given to the agent by one member in one workspace. Owner-only, like
-- conversations. The run itself (steps, findings, draft) lives in the agent's checkpoints.
CREATE TABLE agent_tasks (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    user_id      uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    goal         text NOT NULL CHECK (char_length(goal) BETWEEN 1 AND 2000),
    created_at   timestamptz NOT NULL DEFAULT now(),
    -- Set when the owner cancels; the Core API also revokes the task's tokens.
    cancelled_at timestamptz
);

-- The owner's tasks in a workspace, newest first.
CREATE INDEX agent_tasks_workspace_user_idx ON agent_tasks (workspace_id, user_id, created_at DESC);

-- A human decision on one proposed action with exactly these inputs. args_hash is SHA-256 of
-- the action name and its arguments; executing the action requires an approval row with the
-- same hash, so changed inputs need a fresh approval.
CREATE TABLE agent_approvals (
    id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    task_id      uuid NOT NULL REFERENCES agent_tasks (id) ON DELETE CASCADE,
    action_id    text NOT NULL,
    action       text NOT NULL,
    args_hash    bytea NOT NULL,
    decision     text NOT NULL CHECK (decision IN ('approved', 'rejected')),
    decided_by   uuid REFERENCES users (id) ON DELETE SET NULL,
    decided_at   timestamptz NOT NULL DEFAULT now(),
    -- Set once, by the first successful execution; a replay returns the same result.
    executed_at  timestamptz,
    document_id  uuid,
    UNIQUE (task_id, action_id, args_hash)
);

-- MCP tokens gain a kind: 'client' (a member's own MCP client, Part 6) or 'agent' (minted by the
-- Core API for one task run, short-lived, not subject to the external-client switch because the
-- agent's model calls go through the LLM Gateway and its provider policy).
ALTER TABLE mcp_tokens
    ADD COLUMN kind text NOT NULL DEFAULT 'client' CHECK (kind IN ('client', 'agent')),
    ADD COLUMN task_id uuid REFERENCES agent_tasks (id) ON DELETE CASCADE,
    ADD CONSTRAINT mcp_tokens_agent_has_task CHECK ((kind = 'agent') = (task_id IS NOT NULL));

CREATE INDEX mcp_tokens_task_idx ON mcp_tokens (task_id) WHERE task_id IS NOT NULL;

-- LangGraph's Postgres checkpointer creates and migrates its own tables inside this schema
-- (checkpoints, checkpoint_blobs, checkpoint_writes, checkpoint_migrations). The agent service
-- is their only reader and writer.
CREATE SCHEMA agent_checkpoints;

-- +goose Down

DROP SCHEMA agent_checkpoints CASCADE;
DROP INDEX mcp_tokens_task_idx;
ALTER TABLE mcp_tokens
    DROP CONSTRAINT mcp_tokens_agent_has_task,
    DROP COLUMN task_id,
    DROP COLUMN kind;
DROP TABLE agent_approvals;
DROP TABLE agent_tasks;
