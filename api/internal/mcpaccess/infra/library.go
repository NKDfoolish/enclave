package infra

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	documentdomain "enclave/api/internal/document/domain"
	"enclave/api/internal/mcpaccess/app"
	"enclave/api/internal/mcpaccess/domain"
	"enclave/api/internal/ragclient"
	ragv1 "enclave/gen/go/enclave/rag/v1"
)

// Library calls the RAG service's Search and DocumentText RPCs.
type Library struct {
	rag *ragclient.Client
}

// NewLibrary returns a Library that calls the RAG service through rag.
func NewLibrary(rag *ragclient.Client) *Library {
	return &Library{rag: rag}
}

// Search asks the RAG service for passages under the request's visibilities.
func (l *Library) Search(ctx context.Context, req app.SearchRequest) ([]domain.Passage, error) {
	resp, err := l.rag.Search(ctx, &ragv1.SearchRequest{
		WorkspaceId:  req.WorkspaceID.String(),
		Visibilities: visibilityNames(req.Visibilities),
		Query:        req.Query,
		Limit:        int32(req.Limit), //nolint:gosec // the app bounds Limit to 1-20
		RequestId:    req.RequestID,
	})
	if err != nil {
		return nil, classify(err)
	}
	passages := make([]domain.Passage, 0, len(resp.GetPassages()))
	for _, p := range resp.GetPassages() {
		documentID, err := uuid.Parse(p.GetDocumentId())
		if err != nil {
			return nil, fmt.Errorf("rag returned passage with document id %q: %w", p.GetDocumentId(), err)
		}
		passages = append(passages, domain.Passage{
			DocumentID: documentID,
			Title:      p.GetTitle(),
			Page:       int(p.GetPage()),
			Section:    p.GetSection(),
			Text:       p.GetText(),
			Score:      p.GetScore(),
		})
	}
	return passages, nil
}

// DocumentText asks the RAG service for a document's text under the request's visibilities.
func (l *Library) DocumentText(ctx context.Context, req app.TextRequest) (domain.DocumentText, error) {
	resp, err := l.rag.DocumentText(ctx, &ragv1.DocumentTextRequest{
		WorkspaceId:  req.WorkspaceID.String(),
		DocumentId:   req.DocumentID.String(),
		Visibilities: visibilityNames(req.Visibilities),
		MaxChars:     int32(req.MaxChars), //nolint:gosec // the app bounds MaxChars to 1-200000
		RequestId:    req.RequestID,
	})
	if err != nil {
		return domain.DocumentText{}, classify(err)
	}
	text := domain.DocumentText{Title: resp.GetTitle(), Truncated: resp.GetTruncated()}
	for _, s := range resp.GetSections() {
		text.Sections = append(text.Sections, domain.Section{
			Page:    int(s.GetPage()),
			Heading: s.GetHeading(),
			Text:    s.GetText(),
		})
	}
	return text, nil
}

// visibilityNames converts visibilities to the strings the RAG service expects.
func visibilityNames(visibilities []documentdomain.Visibility) []string {
	names := make([]string, len(visibilities))
	for i, v := range visibilities {
		names[i] = string(v)
	}
	return names
}

// classify maps gRPC status codes to domain errors. A context error (the caller left) is passed
// through unchanged.
func classify(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	if wait, ok := ragclient.RetryDelay(err); ok {
		return fmt.Errorf("%w: %w", &domain.RateLimitedError{RetryAfter: wait}, err)
	}
	switch status.Code(err) {
	case codes.NotFound:
		return fmt.Errorf("%w: %w", domain.ErrNotFound, err)
	case codes.InvalidArgument:
		return fmt.Errorf("%w: invalid tool arguments", domain.ErrInvalidInput)
	case codes.Canceled:
		return fmt.Errorf("%w: %w", context.Canceled, err)
	case codes.Unavailable, codes.DeadlineExceeded, codes.FailedPrecondition, codes.Internal, codes.Unknown:
		return fmt.Errorf("%w: %w", domain.ErrToolUnavailable, err)
	default:
		return err
	}
}
