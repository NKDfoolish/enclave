-- Agent tasks and approvals (Part 7). Every task query filters by workspace and owner.

-- name: CreateTask :one
INSERT INTO agent_tasks (workspace_id, user_id, goal)
VALUES ($1, $2, $3)
RETURNING id, workspace_id, user_id, goal, created_at, cancelled_at;

-- name: Task :one
SELECT id, workspace_id, user_id, goal, created_at, cancelled_at
FROM agent_tasks
WHERE workspace_id = $1 AND user_id = $2 AND id = $3;

-- The owner's tasks, newest first.
-- name: Tasks :many
SELECT id, workspace_id, user_id, goal, created_at, cancelled_at
FROM agent_tasks
WHERE workspace_id = $1 AND user_id = $2
ORDER BY created_at DESC
LIMIT 50;

-- name: CancelTask :execrows
UPDATE agent_tasks SET cancelled_at = $4
WHERE workspace_id = $1 AND user_id = $2 AND id = $3 AND cancelled_at IS NULL;

-- Records a decision. Deciding the same action with the same inputs twice keeps the first.
-- name: RecordDecision :one
INSERT INTO agent_approvals (task_id, action_id, action, args_hash, decision, decided_by)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (task_id, action_id, args_hash) DO UPDATE SET task_id = EXCLUDED.task_id
RETURNING id, task_id, action_id, action, args_hash, decision, decided_by, decided_at, executed_at, document_id;

-- The decision on exactly this action with exactly these inputs, if any.
-- name: Approval :one
SELECT id, task_id, action_id, action, args_hash, decision, decided_by, decided_at, executed_at, document_id
FROM agent_approvals
WHERE task_id = $1 AND action_id = $2 AND args_hash = $3;

-- name: MarkExecuted :exec
UPDATE agent_approvals SET executed_at = $2, document_id = $3
WHERE id = $1 AND executed_at IS NULL;
