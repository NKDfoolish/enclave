-- name: CreateDocument :one
INSERT INTO documents (id, workspace_id, title, filename, content_type, size_bytes,
                       storage_key, visibility, status, uploaded_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: Document :one
SELECT sqlc.embed(d), i.status AS index_status, i.error AS index_error
FROM documents d
LEFT JOIN document_index i ON i.document_id = d.id
WHERE d.workspace_id = $1 AND d.id = $2;

-- For background jobs, which act on a document they were given, not on behalf of a user in
-- a workspace.
-- name: DocumentByID :one
SELECT sqlc.embed(d), i.status AS index_status, i.error AS index_error
FROM documents d
LEFT JOIN document_index i ON i.document_id = d.id
WHERE d.id = $1;

-- One page in (created_at DESC, id DESC) order. The row comparison (created_at, id) < cursor
-- continues exactly after the previous page and uses documents_workspace_page_idx.
-- name: ListDocuments :many
SELECT sqlc.embed(d), i.status AS index_status, i.error AS index_error
FROM documents d
LEFT JOIN document_index i ON i.document_id = d.id
WHERE d.workspace_id = sqlc.arg(workspace_id)
  AND (NOT sqlc.arg(shared_ready_only)::boolean
       OR (d.visibility = 'client_common' AND d.status = 'ready'))
  AND (sqlc.narg(after_created_at)::timestamptz IS NULL
       OR (d.created_at, d.id) < (sqlc.narg(after_created_at)::timestamptz, sqlc.arg(after_id)::uuid))
ORDER BY d.created_at DESC, d.id DESC
LIMIT sqlc.arg(page_size)::int;

-- name: DocumentsInWorkspace :many
SELECT sqlc.embed(d), i.status AS index_status, i.error AS index_error
FROM documents d
LEFT JOIN document_index i ON i.document_id = d.id
WHERE d.workspace_id = $1 AND d.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: UpdateDocumentDetails :execrows
UPDATE documents
SET title = $3, visibility = $4, updated_at = now()
WHERE workspace_id = $1 AND id = $2;

-- name: MarkProcessing :execrows
UPDATE documents SET status = 'processing', updated_at = now()
WHERE workspace_id = $1 AND id = $2 AND status = 'uploading';

-- name: MarkReady :execrows
UPDATE documents SET status = 'ready', sha256 = $2, updated_at = now()
WHERE id = $1 AND status = 'processing';

-- name: MarkFailed :execrows
UPDATE documents SET status = 'failed', failure_reason = $2, updated_at = now()
WHERE id = $1 AND status = 'processing';

-- name: DeleteDocument :execrows
DELETE FROM documents WHERE workspace_id = $1 AND id = $2;

-- An upload is never indexed, so there is no index state to read.
-- name: AbandonedUploads :many
SELECT * FROM documents
WHERE status = 'uploading' AND created_at < $1
ORDER BY created_at
LIMIT sqlc.arg(max_rows)::int;

-- Only deletes a document that is still "uploading", so an upload that completes during the
-- sweep is left alone.
-- name: DeleteAbandonedUpload :execrows
DELETE FROM documents WHERE id = $1 AND status = 'uploading';
