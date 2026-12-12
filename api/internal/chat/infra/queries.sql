-- name: CreateConversation :one
INSERT INTO conversations (workspace_id, user_id) VALUES ($1, $2)
RETURNING *;

-- name: Conversations :many
SELECT * FROM conversations
WHERE workspace_id = $1 AND user_id = $2
ORDER BY updated_at DESC, id
LIMIT 100;

-- name: Conversation :one
SELECT * FROM conversations
WHERE workspace_id = $1 AND user_id = $2 AND id = $3;

-- name: DeleteConversation :execrows
DELETE FROM conversations WHERE workspace_id = $1 AND user_id = $2 AND id = $3;

-- name: Messages :many
SELECT id, role, content, citations, grounded, created_at, source_document_ids, support
FROM conversation_messages
WHERE conversation_id = $1
ORDER BY id;

-- name: AddMessage :one
INSERT INTO conversation_messages (conversation_id, role, content, citations, grounded, source_document_ids, support)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING id, created_at;

-- The first question names the conversation; later ones keep that title.
-- name: TouchConversation :exec
UPDATE conversations
SET updated_at = now(), title = CASE WHEN title = '' THEN sqlc.arg(title)::text ELSE title END
WHERE id = $1;
