-- +goose Up
-- Who changed what in a workspace: role changes, invitations, AI settings, deleted or re-shared
-- documents, MCP tokens, agent approvals. Written only by the Core API's audit context, from
-- outbox jobs that other contexts enqueue in the same transaction as the change.
CREATE TABLE audit_events (
    -- Generated when the job is enqueued, so a job that runs twice writes one row.
    id          uuid PRIMARY KEY,
    workspace_id uuid NOT NULL REFERENCES workspaces (id) ON DELETE CASCADE,
    -- NULL once the user account is deleted; the event stays.
    actor_id    uuid REFERENCES users (id) ON DELETE SET NULL,
    action      text NOT NULL,
    target_type text NOT NULL,
    target_id   text NOT NULL,
    details     jsonb NOT NULL DEFAULT '{}',
    -- When the change committed (from the enqueuing context), and when the row was written.
    occurred_at timestamptz NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX audit_events_workspace_time_idx ON audit_events (workspace_id, occurred_at DESC, id DESC);

-- Append-only: an audit trail that can be edited proves nothing. Rows leave only with their
-- workspace (ON DELETE CASCADE), which a trigger on UPDATE does not block.
-- +goose StatementBegin
CREATE FUNCTION audit_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER audit_events_no_update
    BEFORE UPDATE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();

-- +goose Down
DROP TABLE audit_events;
DROP FUNCTION audit_events_append_only();
