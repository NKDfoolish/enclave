// Package ragclient is the Core API's gRPC client for the RAG service.
package ragclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	ragv1 "enclave/gen/go/enclave/rag/v1"
)

// DefaultTimeout bounds each call so a slow RAG service cannot hang API requests.
const DefaultTimeout = 2 * time.Second

// DefaultToolTimeout bounds a search or a document read: an embedding call or a file parse.
const DefaultToolTimeout = 30 * time.Second

// DefaultAnswerTimeout bounds a whole streamed answer. Answers take long: a reasoning model
// can think for a minute before writing.
const DefaultAnswerTimeout = 3 * time.Minute

// The google.rpc.ErrorInfo reasons the RAG service attaches to a refused call.
const (
	errorDomain           = "rag.enclave"
	questionBlockedReason = "QUESTION_BLOCKED"
	budgetExceededReason  = "BUDGET_EXCEEDED"
)

// Client calls the RAG service with the Core API's service token.
type Client struct {
	serviceToken  string
	conn          *grpc.ClientConn
	rag           ragv1.RagServiceClient
	timeout       time.Duration
	toolTimeout   time.Duration
	answerTimeout time.Duration
}

// New creates a client for addr (host:port). The connection is established lazily on first call.
// Internal traffic is plaintext for local development; TLS comes with deployment (Part 8).
// Every call gets a client span and carries the trace context in its metadata.
func New(addr, serviceToken string, opts ...grpc.DialOption) (*Client, error) {
	opts = append([]grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithStatsHandler(otelgrpc.NewClientHandler()),
	}, opts...)
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("create rag client for %s: %w", addr, err)
	}
	return &Client{
		conn: conn, serviceToken: serviceToken,
		rag:           ragv1.NewRagServiceClient(conn),
		timeout:       DefaultTimeout,
		toolTimeout:   DefaultToolTimeout,
		answerTimeout: DefaultAnswerTimeout,
	}, nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error {
	return c.conn.Close()
}

// Ping sends message to the RAG service and returns its echo.
func (c *Client) Ping(ctx context.Context, message string) (*ragv1.PingResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	resp, err := c.rag.Ping(ctx, &ragv1.PingRequest{Message: message})
	if err != nil {
		return nil, fmt.Errorf("rag ping: %w", err)
	}
	return resp, nil
}

// Answer streams an answer, calling onResponse for each event until the stream ends. If ctx
// is cancelled (the browser left), the call is cancelled and the RAG service stops the model.
func (c *Client) Answer(ctx context.Context, req *ragv1.AnswerRequest, onResponse func(*ragv1.AnswerResponse) error) error {
	ctx, cancel := context.WithTimeout(ctx, c.answerTimeout)
	defer cancel()

	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.serviceToken)
	stream, err := c.rag.Answer(ctx, req)
	if err != nil {
		return fmt.Errorf("rag answer: %w", err)
	}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("rag answer: %w", err)
		}
		if err := onResponse(resp); err != nil {
			return err
		}
	}
}

// Search returns the passages the RAG service finds for req, best first.
func (c *Client) Search(ctx context.Context, req *ragv1.SearchRequest) (*ragv1.SearchResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.toolTimeout)
	defer cancel()

	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.serviceToken)
	resp, err := c.rag.Search(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("rag search: %w", err)
	}
	return resp, nil
}

// RetryDelay reports whether err is the RAG service's RESOURCE_EXHAUSTED status (the
// workspace hit the gateway's rate limit), and how long the RAG service said to wait, from
// the google.rpc.RetryInfo detail it attaches. A missing detail means one second.
func RetryDelay(err error) (time.Duration, bool) {
	st, ok := status.FromError(err)
	if !ok || st.Code() != codes.ResourceExhausted {
		return 0, false
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.RetryInfo); ok && info.GetRetryDelay() != nil {
			return max(info.GetRetryDelay().AsDuration(), time.Second), true
		}
	}
	return time.Second, true
}

// IsQuestionBlocked reports whether err is the RAG service refusing a question after its safety
// check: INVALID_ARGUMENT with a google.rpc.ErrorInfo of reason QUESTION_BLOCKED.
func IsQuestionBlocked(err error) bool {
	return hasErrorInfo(err, codes.InvalidArgument, questionBlockedReason)
}

// IsBudgetExceeded reports whether err is the RAG service saying the workspace has used its
// monthly AI budget: FAILED_PRECONDITION with a google.rpc.ErrorInfo of reason BUDGET_EXCEEDED.
func IsBudgetExceeded(err error) bool {
	return hasErrorInfo(err, codes.FailedPrecondition, budgetExceededReason)
}

// hasErrorInfo reports whether err is a status with code and a RAG ErrorInfo of reason.
func hasErrorInfo(err error, code codes.Code, reason string) bool {
	st, ok := status.FromError(err)
	if !ok || st.Code() != code {
		return false
	}
	for _, detail := range st.Details() {
		if info, ok := detail.(*errdetails.ErrorInfo); ok && info.GetReason() == reason && info.GetDomain() == errorDomain {
			return true
		}
	}
	return false
}

// DocumentText returns the extracted text of the document in req.
func (c *Client) DocumentText(ctx context.Context, req *ragv1.DocumentTextRequest) (*ragv1.DocumentTextResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, c.toolTimeout)
	defer cancel()

	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+c.serviceToken)
	resp, err := c.rag.DocumentText(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("rag document text: %w", err)
	}
	return resp, nil
}
