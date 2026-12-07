-- The id comes from the job: a job that runs twice inserts once.
-- name: InsertEvent :exec
INSERT INTO audit_events (id, workspace_id, actor_id, action, target_type, target_id, details, occurred_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (id) DO NOTHING;

-- Newest first; after_* is the last event of the previous page (keyset pagination). The first
-- page passes a time far in the future and the largest UUID.
-- name: Events :many
SELECT id, workspace_id, actor_id, action, target_type, target_id, details, occurred_at
FROM audit_events
WHERE workspace_id = sqlc.arg(workspace_id)
  AND (occurred_at, id) < (sqlc.arg(before_time)::timestamptz, sqlc.arg(before_id)::uuid)
ORDER BY occurred_at DESC, id DESC
LIMIT sqlc.arg(page_size);
