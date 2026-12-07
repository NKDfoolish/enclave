// Package infra stores document metadata in Postgres. Every query on a workspace's documents
// filters by workspace_id. Status changes are conditional updates, so a stale or repeated
// request cannot move a document backwards. Reads return each document together with its
// search index state from document_index (written by the RAG service); LEFT JOIN, because a
// document not indexed yet has no index row.
//
// The SQL lives in queries.sql; sqlc generates the typed Go calls in the db package. This file
// groups those calls into transactions with their outbox jobs, maps rows to domain types and
// translates "no row" into domain errors.
package infra

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/api/internal/document/app"
	"enclave/api/internal/document/domain"
	"enclave/api/internal/document/infra/db"
	"enclave/internal/platform/outbox"
)

type Repository struct {
	pool    *pgxpool.Pool // to begin transactions
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool, queries: db.New(pool)}
}

// toDocument maps a documents row and its search index state (nil when the RAG service has
// not recorded one yet) to the domain type.
func toDocument(row db.Document, indexStatus, indexError *string) domain.Document {
	doc := domain.Document{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID,
		Title:       row.Title,
		Filename:    row.Filename,
		ContentType: domain.ContentType(row.ContentType),
		SizeBytes:   row.SizeBytes,
		SHA256:      row.Sha256,
		StorageKey:  row.StorageKey,
		Visibility:  domain.Visibility(row.Visibility),
		Status:      domain.Status(row.Status),
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,
	}
	if row.FailureReason != nil {
		doc.FailureReason = *row.FailureReason
	}
	if row.UploadedBy != nil { // NULL when the uploader's account was deleted
		doc.UploadedBy = *row.UploadedBy
	}
	recorded := ""
	if indexStatus != nil {
		recorded = *indexStatus
	}
	doc.Index = domain.IndexStatusOf(doc.Status, recorded)
	if indexError != nil {
		doc.IndexError = *indexError
	}
	return doc
}

// CreateDocument inserts a new document row.
func (r *Repository) CreateDocument(ctx context.Context, doc domain.Document) (domain.Document, error) {
	row, err := r.queries.CreateDocument(ctx, db.CreateDocumentParams{
		ID:          doc.ID,
		WorkspaceID: doc.WorkspaceID,
		Title:       doc.Title,
		Filename:    doc.Filename,
		ContentType: string(doc.ContentType),
		SizeBytes:   doc.SizeBytes,
		StorageKey:  doc.StorageKey,
		Visibility:  string(doc.Visibility),
		Status:      string(doc.Status),
		UploadedBy:  &doc.UploadedBy,
	})
	if err != nil {
		return domain.Document{}, fmt.Errorf("insert document: %w", err)
	}
	return toDocument(row, nil, nil), nil // a new document has no index state
}

// Document returns a document in a workspace, or domain.ErrNotFound.
func (r *Repository) Document(ctx context.Context, workspaceID, documentID uuid.UUID) (domain.Document, error) {
	return getDocument(ctx, r.queries, workspaceID, documentID)
}

// getDocument loads a document with q, so it works both inside and outside a transaction.
func getDocument(ctx context.Context, q *db.Queries, workspaceID, documentID uuid.UUID) (domain.Document, error) {
	row, err := q.Document(ctx, db.DocumentParams{WorkspaceID: workspaceID, ID: documentID})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Document{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Document{}, fmt.Errorf("select document: %w", err)
	}
	return toDocument(row.Document, row.IndexStatus, row.IndexError), nil
}

// DocumentByID returns a document by ID alone; only background jobs, which have no workspace, use it.
func (r *Repository) DocumentByID(ctx context.Context, documentID uuid.UUID) (domain.Document, error) {
	row, err := r.queries.DocumentByID(ctx, documentID)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Document{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Document{}, fmt.Errorf("select document: %w", err)
	}
	return toDocument(row.Document, row.IndexStatus, row.IndexError), nil
}

// Documents returns one page of documents matching q, newest first.
func (r *Repository) Documents(ctx context.Context, q app.ListQuery) ([]domain.Document, error) {
	params := db.ListDocumentsParams{
		WorkspaceID:     q.WorkspaceID,
		SharedReadyOnly: q.SharedReadyOnly,
		PageSize:        q.Limit,
	}
	if q.After != nil {
		params.AfterCreatedAt, params.AfterID = &q.After.CreatedAt, q.After.ID
	}

	rows, err := r.queries.ListDocuments(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("select documents: %w", err)
	}
	docs := make([]domain.Document, len(rows))
	for i, row := range rows {
		docs[i] = toDocument(row.Document, row.IndexStatus, row.IndexError)
	}
	return docs, nil
}

// UpdateDetails changes the title and visibility and queues the search index update in the
// same transaction, so an unshare always reaches the index.
func (r *Repository) UpdateDetails(ctx context.Context, workspaceID, documentID uuid.UUID, title string, visibility domain.Visibility, syncIndex, audit outbox.Job) (domain.Document, error) {
	var updated domain.Document
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.queries.WithTx(tx)
		changed, err := q.UpdateDocumentDetails(ctx, db.UpdateDocumentDetailsParams{
			WorkspaceID: workspaceID, ID: documentID, Title: title, Visibility: string(visibility),
		})
		if err != nil {
			return fmt.Errorf("update document: %w", err)
		}
		if changed == 0 {
			return domain.ErrNotFound
		}
		if updated, err = getDocument(ctx, q, workspaceID, documentID); err != nil {
			return err
		}
		if err := outbox.Enqueue(ctx, tx, syncIndex); err != nil {
			return err
		}
		return outbox.Enqueue(ctx, tx, audit)
	})
	return updated, err
}

// MarkProcessing moves an upload to "processing" and queues its content check together.
func (r *Repository) MarkProcessing(ctx context.Context, workspaceID, documentID uuid.UUID, validate outbox.Job) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		changed, err := r.queries.WithTx(tx).MarkProcessing(ctx, db.MarkProcessingParams{
			WorkspaceID: workspaceID, ID: documentID,
		})
		if err != nil {
			return fmt.Errorf("update status: %w", err)
		}
		if changed == 0 {
			return domain.ErrWrongStatus // completed twice, or deleted meanwhile
		}
		return outbox.Enqueue(ctx, tx, validate)
	})
}

// MarkReady records a checked file and queues indexing it for search, in one transaction.
func (r *Repository) MarkReady(ctx context.Context, documentID uuid.UUID, sha256 []byte, syncIndex outbox.Job) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		changed, err := r.queries.WithTx(tx).MarkReady(ctx, db.MarkReadyParams{ID: documentID, Sha256: sha256})
		if err != nil {
			return fmt.Errorf("update status: %w", err)
		}
		if changed == 0 {
			return nil // already decided by an earlier run
		}
		return outbox.Enqueue(ctx, tx, syncIndex)
	})
}

// MarkFailed records why a file was rejected and queues deleting it, in one transaction.
func (r *Repository) MarkFailed(ctx context.Context, documentID uuid.UUID, reason string, cleanup outbox.Job) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		changed, err := r.queries.WithTx(tx).MarkFailed(ctx, db.MarkFailedParams{ID: documentID, FailureReason: &reason})
		if err != nil {
			return fmt.Errorf("update status: %w", err)
		}
		if changed == 0 {
			return nil // already decided by an earlier run
		}
		return outbox.Enqueue(ctx, tx, cleanup)
	})
}

// DeleteDocument removes the row, which blocks access at once, and queues deleting the stored file
// and the document's search index entries. All happen in one transaction: there is never a
// deleted document whose file or passages are forgotten.
func (r *Repository) DeleteDocument(ctx context.Context, workspaceID, documentID uuid.UUID, deleteFile, syncIndex, audit outbox.Job) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		deleted, err := r.queries.WithTx(tx).DeleteDocument(ctx, db.DeleteDocumentParams{
			WorkspaceID: workspaceID, ID: documentID,
		})
		if err != nil {
			return fmt.Errorf("delete document: %w", err)
		}
		if deleted == 0 {
			return domain.ErrNotFound
		}
		for _, job := range []outbox.Job{deleteFile, syncIndex, audit} {
			if err := outbox.Enqueue(ctx, tx, job); err != nil {
				return err
			}
		}
		return nil
	})
}

// DocumentsInWorkspace returns the documents among ids that exist in the workspace, in any order.
func (r *Repository) DocumentsInWorkspace(ctx context.Context, workspaceID uuid.UUID, ids []uuid.UUID) ([]domain.Document, error) {
	rows, err := r.queries.DocumentsInWorkspace(ctx, db.DocumentsInWorkspaceParams{WorkspaceID: workspaceID, Ids: ids})
	if err != nil {
		return nil, fmt.Errorf("select documents: %w", err)
	}
	docs := make([]domain.Document, len(rows))
	for i, row := range rows {
		docs[i] = toDocument(row.Document, row.IndexStatus, row.IndexError)
	}
	return docs, nil
}

// AbandonedUploads returns up to limit uploads still pending since before createdBefore.
func (r *Repository) AbandonedUploads(ctx context.Context, createdBefore time.Time, limit int) ([]domain.Document, error) {
	rows, err := r.queries.AbandonedUploads(ctx, db.AbandonedUploadsParams{
		CreatedAt: createdBefore,
		MaxRows:   limit,
	})
	if err != nil {
		return nil, fmt.Errorf("select abandoned uploads: %w", err)
	}
	docs := make([]domain.Document, len(rows))
	for i, row := range rows {
		docs[i] = toDocument(row, nil, nil) // an upload is never indexed
	}
	return docs, nil
}

// DeleteAbandonedUpload deletes a pending upload's row and enqueues cleanup in the same
// transaction.
func (r *Repository) DeleteAbandonedUpload(ctx context.Context, documentID uuid.UUID, cleanup outbox.Job) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		deleted, err := r.queries.WithTx(tx).DeleteAbandonedUpload(ctx, documentID)
		if err != nil {
			return fmt.Errorf("delete abandoned upload: %w", err)
		}
		if deleted == 0 {
			return domain.ErrNotFound
		}
		return outbox.Enqueue(ctx, tx, cleanup)
	})
}
