package infra

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
	"go.opentelemetry.io/otel/propagation"
)

// IngestStream is the Redis Stream the RAG service's ingestion workers read
// (rag/src/rag/infra/queue.py). Each message is {"document_id": "<uuid>"}, plus
// "traceparent" when the change is being traced, so the worker continues the same trace.
const IngestStream = "rag:ingest"

// SearchIndex publishes document changes to the RAG service's ingestion queue.
type SearchIndex struct {
	client *goredis.Client
}

// NewSearchIndex returns a SearchIndex that publishes to Redis through client.
func NewSearchIndex(client *goredis.Client) *SearchIndex {
	return &SearchIndex{client: client}
}

// RequestSync asks the RAG worker to index, re-index or remove a document.
func (s *SearchIndex) RequestSync(ctx context.Context, documentID uuid.UUID) error {
	values := map[string]any{"document_id": documentID.String()}
	carrier := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, carrier)
	if traceParent, ok := carrier["traceparent"]; ok {
		values["traceparent"] = traceParent
	}
	err := s.client.XAdd(ctx, &goredis.XAddArgs{Stream: IngestStream, Values: values}).Err()
	if err != nil {
		return fmt.Errorf("add to %s: %w", IngestStream, err)
	}
	return nil
}
