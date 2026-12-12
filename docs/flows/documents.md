# Document library flows

Files never pass through the API: the browser uploads and downloads with short-lived presigned
URLs, and work that must follow a change goes through the transactional outbox (flow 27,
[ADR 0003](../adr/0003-document-storage.md)). Tables: [documents](../database.md#documents),
[outbox_jobs](../database.md#outbox_jobs), [document_index](../database.md#document_index);
stored files: [object storage](../database.md#object-storage). Index of all flows: [README.md](README.md).

| Action | admin | staff | client |
|---|---|---|---|
| Upload, rename, share, unshare, delete | yes | yes | 403 |
| List, view, download | every document | every document | only `client_common` and `ready`; others 404 |

A document moves through these states (`documents.status`):

```mermaid
stateDiagram-v2
    [*] --> uploading: POST .../documents (flow 19)
    uploading --> processing: POST .../complete, file present (flow 19)
    uploading --> [*]: abandoned for 1 h, row deleted (flow 26)
    processing --> ready: content check passes (flow 20)
    processing --> failed: wrong type, size or missing file (flow 20)
    ready --> [*]: DELETE (flow 25)
    failed --> [*]: DELETE (flow 25)
```

- [19. Upload a document](#19-upload-a-document)
- [20. Content check (background)](#20-content-check-background)
- [21. List documents](#21-list-documents)
- [22. View one document](#22-view-one-document)
- [23. Download a document](#23-download-a-document)
- [24. Rename, share and unshare](#24-rename-share-and-unshare)
- [25. Delete a document](#25-delete-a-document)
- [26. Abandoned upload sweep](#26-abandoned-upload-sweep)

---

### 19. Upload a document

`document/app/service.go` (`CreateUpload`, `CompleteUpload`), `internal/platform/objectstore`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres
    participant S3 as Object storage

    B->>API: POST /v1/workspaces/{ws}/documents {filename, title, size_bytes}
    API->>PG: caller must be admin or staff (client 403, outsider 404)
    API->>API: clean filename, type from extension (PDF, MD, DOCX), size ≤ limit
    alt unsupported type
        API-->>B: 415 unsupported_type
    else too large
        API-->>B: 413 too_large
    end
    API->>PG: INSERT documents (status uploading, visibility internal, key from IDs only)
    API->>API: presign PUT — exact key, Content-Type and Content-Length, 15 min
    API-->>B: 201 {document, upload: {url, method, headers}}
    B->>S3: CORS preflight (OPTIONS) — only the app's origin is allowed
    B->>S3: PUT url with the file
    alt key, size or type differ from what was signed, or URL expired
        S3-->>B: 403
    else
        S3-->>B: 200
    end
    B->>API: POST .../documents/{doc}/complete
    API->>PG: document must be "uploading" (else 409 wrong_status)
    API->>S3: HEAD object — present, with the declared size? (else 409 upload_incomplete)
    API->>PG: BEGIN, status = processing, INSERT outbox job document.validate_upload, COMMIT
    API-->>B: 202 {status: processing}
    loop every 1.5 s while anything is uploading, processing or waiting for the index
        B->>API: GET .../documents
    end
```

### 20. Content check (background)

`document/app/jobs.go` (`ValidateUpload`, `reject`), run by the outbox worker (flow 27).

```mermaid
sequenceDiagram
    autonumber
    participant W as Outbox worker
    participant PG as Postgres
    participant S3 as Object storage

    W->>PG: claim job document.validate_upload {document_id} (flow 27)
    W->>PG: SELECT document
    alt deleted meanwhile, or no longer "processing"
        W->>PG: job done — nothing to do (the handler is idempotent)
    end
    W->>S3: GET object (read at most limit + 1 bytes)
    alt storage error
        W->>PG: job failed — retry later with backoff
    else file missing, wrong size, or bytes are not the declared type
        W->>PG: BEGIN, status = failed + failure_reason,<br/>INSERT outbox job document.delete_object {storage_key}, COMMIT
    else valid (PDF header, UTF-8 Markdown, DOCX zip with word/document.xml)
        W->>PG: BEGIN, status = ready, sha256 = hash of the bytes,<br/>INSERT outbox job document.sync_search_index {document_id}, COMMIT
        Note right of PG: The sync job starts indexing (flow 38). Until document_index has a row, the UI shows "pending".
    end
```

### 21. List documents

`document/app/service.go` (`ListDocuments`), `document/app/cursor.go`, `document/infra/queries.sql`
(`ListDocuments`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET .../documents?limit=50&cursor=...
    API->>PG: caller's role (outsider 404)
    API->>API: decode cursor = position of the last row seen (created_at, id) — bad cursor 400
    API->>PG: SELECT d.*, i.status, i.error FROM documents d LEFT JOIN document_index i<br/>WHERE workspace_id AND (client → shared and ready only) AND (created_at, id) < cursor<br/>ORDER BY created_at DESC, id DESC LIMIT n+1
    API->>API: n+1 rows came back → there is a next page, cursor = last returned row
    API-->>B: 200 {documents (with index_status pending / indexed / failed), next_cursor}
    Note over API,PG: Unlike OFFSET, rows inserted between pages never shift or repeat results, and the query uses the (workspace_id, created_at, id) index.
```

### 22. View one document

`document/app/service.go` (`GetDocument`), `document/domain` (`IsVisibleTo`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET .../documents/{doc}
    API->>PG: caller's role (outsider 404)
    API->>PG: SELECT document WHERE workspace_id AND id (+ index state)
    alt no row
        API-->>B: 404 not_found
    else client, and the document is internal or not ready
        API-->>B: 404 not_found — same answer as "does not exist"
    else
        API-->>B: 200 {id, title, filename, content_type, size_bytes, visibility, status, failure_reason, index_status, ...}
    end
```

### 23. Download a document

`document/app/service.go` (`DownloadURL`), `document/transport/http.go` (`download`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres
    participant S3 as Object storage

    B->>API: GET .../documents/{doc} — refreshes an expired token first (flow 9)
    B->>API: GET .../documents/{doc}/download
    API->>PG: caller's role + document (visibility, status)
    alt outsider, or client and document internal
        API-->>B: 404 not_found
    else not ready yet / failed
        API-->>B: 409 not_ready
    else allowed
        API->>API: presign GET, 60 s, Content-Disposition attachment with the cleaned filename
        API-->>B: 302 Location: presigned URL (Cache-Control: no-store)
        B->>S3: GET presigned URL (no cookies — the signature is the permission)
        S3-->>B: 200 file, served from the storage origin, not the app's
    end
    Note over B,S3: Access is checked on every new download. A URL issued just before unsharing stays usable for at most 60 s (ADR 0003).
```

### 24. Rename, share and unshare

`document/app/service.go` (`UpdateDocument`), `document/infra/postgres.go` (`UpdateDetails`). One
`PATCH` changes the title, the visibility, or both; fields left out keep their value.

```mermaid
sequenceDiagram
    autonumber
    participant S as Staff browser
    participant C as Client browser
    participant API as Core API
    participant PG as Postgres

    S->>API: PATCH .../documents/{doc} {title?, visibility?: client_common}
    API->>PG: caller must be admin or staff
    API->>PG: current document (404 if not in this workspace)
    API->>API: clean title (1–200), parse visibility — else 400 invalid_input
    API->>PG: BEGIN
    API->>PG: UPDATE documents SET title, visibility, updated_at
    API->>PG: SELECT the updated document (same transaction)
    API->>PG: INSERT outbox job document.sync_search_index — Qdrant payload follows (flow 38)
    API->>PG: COMMIT
    API-->>S: 200 document
    C->>API: GET .../documents — now includes the document (if ready)
    S->>API: PATCH .../documents/{doc} {visibility: internal}
    API->>PG: same transaction as above
    C->>API: GET .../documents/{doc}
    API->>PG: visibility read again on this request
    API-->>C: 404 — blocked immediately, before the index is updated
```

### 25. Delete a document

`document/app/service.go` (`DeleteDocument`), `document/infra/postgres.go` (`DeleteDocument`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres
    participant W as Outbox worker
    participant S3 as Object storage

    B->>API: DELETE .../documents/{doc}
    API->>PG: caller must be admin or staff
    API->>PG: BEGIN
    API->>PG: DELETE documents row — access is blocked from this moment<br/>(its document_index row goes with it, ON DELETE CASCADE)
    API->>PG: INSERT outbox job document.delete_object {storage_key}
    API->>PG: INSERT outbox job document.sync_search_index {document_id} — removes its vectors (flow 39)
    API->>PG: COMMIT — the row and both jobs are saved together or not at all
    API-->>B: 204
    W->>PG: claim document.delete_object (flow 27)
    W->>S3: DELETE object (succeeds even if already gone)
    alt storage error
        W->>PG: retry later — the file is never forgotten
    else
        W->>PG: job done
    end
```

### 26. Abandoned upload sweep

`document/app/jobs.go` (`CleanupAbandonedUploads`), started every 10 minutes from `main.go`.

```mermaid
sequenceDiagram
    autonumber
    participant T as Ticker (10 min)
    participant APP as Document service
    participant PG as Postgres

    T->>APP: CleanupAbandonedUploads
    APP->>PG: documents still "uploading" and older than 1 hour (upload URLs live 15 min)
    loop each abandoned document
        APP->>PG: BEGIN, DELETE WHERE id AND status = uploading, INSERT outbox job document.delete_object, COMMIT
        Note right of PG: If the upload completed meanwhile, the status check leaves it alone.
    end
    Note over APP,PG: The worker then deletes any file that did arrive (flow 25, the delete_object part).
```
