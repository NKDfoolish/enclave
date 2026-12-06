// Package infra stores conversations in Postgres and asks the RAG service for answers. Every
// conversation query filters by workspace and owner, so one member's conversations can never
// be read through another's request.
//
// The SQL lives in queries.sql; sqlc generates the typed Go calls in the db package. This file
// maps between those generated rows and the domain types.
package infra

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"enclave/api/internal/chat/domain"
	"enclave/api/internal/chat/infra/db"
)

type Repository struct {
	pool    *pgxpool.Pool // to begin transactions
	queries *db.Queries
}

// NewRepository returns a Repository backed by pool.
func NewRepository(pool *pgxpool.Pool) *Repository {
	return &Repository{pool: pool, queries: db.New(pool)}
}

// toConversation converts a database row into a domain.Conversation.
func toConversation(row db.Conversation) domain.Conversation {
	return domain.Conversation{
		ID:          row.ID,
		WorkspaceID: row.WorkspaceID,
		UserID:      row.UserID,
		Title:       row.Title,
		CreatedAt:   row.CreatedAt,
		UpdatedAt:   row.UpdatedAt,
	}
}

// CreateConversation inserts an empty conversation owned by userID.
func (r *Repository) CreateConversation(ctx context.Context, workspaceID, userID uuid.UUID) (domain.Conversation, error) {
	row, err := r.queries.CreateConversation(ctx, db.CreateConversationParams{WorkspaceID: workspaceID, UserID: userID})
	if err != nil {
		return domain.Conversation{}, fmt.Errorf("insert conversation: %w", err)
	}
	return toConversation(row), nil
}

// Conversations lists userID's conversations in a workspace, most recently active first.
func (r *Repository) Conversations(ctx context.Context, workspaceID, userID uuid.UUID) ([]domain.Conversation, error) {
	rows, err := r.queries.Conversations(ctx, db.ConversationsParams{WorkspaceID: workspaceID, UserID: userID})
	if err != nil {
		return nil, fmt.Errorf("select conversations: %w", err)
	}
	conversations := make([]domain.Conversation, len(rows))
	for i, row := range rows {
		conversations[i] = toConversation(row)
	}
	return conversations, nil
}

// Conversation returns one conversation owned by userID, or domain.ErrNotFound.
func (r *Repository) Conversation(ctx context.Context, workspaceID, userID, conversationID uuid.UUID) (domain.Conversation, error) {
	row, err := r.queries.Conversation(ctx, db.ConversationParams{
		WorkspaceID: workspaceID, UserID: userID, ID: conversationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Conversation{}, domain.ErrNotFound
	}
	if err != nil {
		return domain.Conversation{}, fmt.Errorf("select conversation: %w", err)
	}
	return toConversation(row), nil
}

// DeleteConversation deletes a conversation owned by userID, or returns domain.ErrNotFound.
func (r *Repository) DeleteConversation(ctx context.Context, workspaceID, userID, conversationID uuid.UUID) error {
	deleted, err := r.queries.DeleteConversation(ctx, db.DeleteConversationParams{
		WorkspaceID: workspaceID, UserID: userID, ID: conversationID,
	})
	if err != nil {
		return fmt.Errorf("delete conversation: %w", err)
	}
	if deleted == 0 {
		return domain.ErrNotFound
	}
	return nil
}

// citationJSON is how a citation is stored in conversation_messages.citations.
type citationJSON struct {
	Number     int       `json:"number"`
	DocumentID uuid.UUID `json:"document_id"`
	Title      string    `json:"title"`
	Page       int       `json:"page,omitempty"`
	Section    string    `json:"section,omitempty"`
	Snippet    string    `json:"snippet,omitempty"`
}

// Messages returns the messages of a conversation in the order they were written.
func (r *Repository) Messages(ctx context.Context, conversationID uuid.UUID) ([]domain.Message, error) {
	rows, err := r.queries.Messages(ctx, conversationID)
	if err != nil {
		return nil, fmt.Errorf("select messages: %w", err)
	}
	messages := make([]domain.Message, len(rows))
	for i, row := range rows {
		var citations []citationJSON
		if err := json.Unmarshal(row.Citations, &citations); err != nil {
			return nil, fmt.Errorf("decode citations of message %d: %w", row.ID, err)
		}
		message := domain.Message{
			ID:                row.ID,
			Role:              domain.MessageRole(row.Role),
			Content:           row.Content,
			SourceDocumentIDs: row.SourceDocumentIds,
			Grounded:          row.Grounded,
			Support:           row.Support,
			CreatedAt:         row.CreatedAt,
		}
		// NULL sources: an answer saved before sources were recorded, so it cannot be checked.
		message.Hidden = message.Role == domain.RoleAssistant && message.SourceDocumentIDs == nil
		for _, c := range citations {
			message.Citations = append(message.Citations, domain.Citation(c))
		}
		messages[i] = message
	}
	return messages, nil
}

// AddMessage stores message and updates the conversation's title and activity time in one
// transaction.
func (r *Repository) AddMessage(ctx context.Context, conversationID uuid.UUID, message domain.Message, title string) (domain.Message, error) {
	citations := make([]citationJSON, 0, len(message.Citations))
	for _, c := range message.Citations {
		citations = append(citations, citationJSON(c))
	}
	encoded, err := json.Marshal(citations)
	if err != nil {
		return domain.Message{}, fmt.Errorf("encode citations: %w", err)
	}

	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.queries.WithTx(tx)
		added, err := q.AddMessage(ctx, db.AddMessageParams{
			ConversationID:    conversationID,
			Role:              string(message.Role),
			Content:           message.Content,
			Citations:         encoded,
			Grounded:          message.Grounded,
			SourceDocumentIds: message.SourceDocumentIDs,
			Support:           message.Support,
		})
		if err != nil {
			return fmt.Errorf("insert message: %w", err)
		}
		message.ID, message.CreatedAt = added.ID, added.CreatedAt

		if err := q.TouchConversation(ctx, db.TouchConversationParams{ID: conversationID, Title: title}); err != nil {
			return fmt.Errorf("touch conversation: %w", err)
		}
		return nil
	})
	return message, err
}
