package ragclient

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/durationpb"

	ragv1 "enclave/gen/go/enclave/rag/v1"
)

// fakeRag stands in for the Python RAG service so Go tests need no external process.
type fakeRag struct {
	ragv1.UnimplementedRagServiceServer
	delay time.Duration
}

func (f *fakeRag) Ping(ctx context.Context, req *ragv1.PingRequest) (*ragv1.PingResponse, error) {
	select {
	case <-time.After(f.delay):
		return &ragv1.PingResponse{Message: req.GetMessage(), Service: "fake-rag"}, nil
	case <-ctx.Done():
		return nil, status.FromContextError(ctx.Err()).Err()
	}
}

// newTestClient starts an in-memory gRPC server and returns a client connected to it.
func newTestClient(t *testing.T, srv ragv1.RagServiceServer) *Client {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	s := grpc.NewServer()
	ragv1.RegisterRagServiceServer(s, srv)
	go func() { _ = s.Serve(lis) }()
	t.Cleanup(s.Stop)

	c, err := New("passthrough:///bufnet", "test-secret", grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
		return lis.DialContext(ctx)
	}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestPing(t *testing.T) {
	c := newTestClient(t, &fakeRag{})

	resp, err := c.Ping(context.Background(), "hello")
	if err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if resp.GetMessage() != "hello" || resp.GetService() != "fake-rag" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestPingTimesOut(t *testing.T) {
	c := newTestClient(t, &fakeRag{delay: time.Second})
	c.timeout = 50 * time.Millisecond

	_, err := c.Ping(context.Background(), "slow")
	if status.Code(err) != codes.DeadlineExceeded {
		t.Fatalf("want DeadlineExceeded, got %v", err)
	}
}

func (f *fakeRag) Answer(_ *ragv1.AnswerRequest, stream grpc.ServerStreamingServer[ragv1.AnswerResponse]) error {
	tokens := metadata.ValueFromIncomingContext(stream.Context(), "authorization")
	if len(tokens) != 1 || tokens[0] != "Bearer test-secret" {
		return status.Error(codes.Unauthenticated, "missing service credential")
	}
	return nil
}

func TestAnswerAuthenticatesCoreAPI(t *testing.T) {
	c := newTestClient(t, &fakeRag{})
	if err := c.Answer(context.Background(), &ragv1.AnswerRequest{}, func(*ragv1.AnswerResponse) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

// limitedRag answers every Search with searchErr, as the RAG service does when the gateway
// rate-limits the workspace.
type limitedRag struct {
	ragv1.UnimplementedRagServiceServer
	searchErr error
}

func (f *limitedRag) Search(context.Context, *ragv1.SearchRequest) (*ragv1.SearchResponse, error) {
	return nil, f.searchErr
}

// exhausted builds a RESOURCE_EXHAUSTED status, with a RetryInfo detail when delay > 0.
func exhausted(t *testing.T, delay time.Duration) error {
	t.Helper()
	st := status.New(codes.ResourceExhausted, "workspace rate limit exceeded")
	if delay > 0 {
		var err error
		st, err = st.WithDetails(&errdetails.RetryInfo{RetryDelay: durationpb.New(delay)})
		if err != nil {
			t.Fatal(err)
		}
	}
	return st.Err()
}

func TestRetryDelay(t *testing.T) {
	tests := []struct {
		name      string
		searchErr error
		wantDelay time.Duration
		wantOK    bool
	}{
		{"retry info travels across the call", exhausted(t, 4*time.Second), 4 * time.Second, true},
		{"missing retry info means one second", exhausted(t, 0), time.Second, true},
		{"a shorter delay is raised to one second", exhausted(t, 200*time.Millisecond), time.Second, true},
		{"other failures are not rate limits", status.Error(codes.Unavailable, "down"), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, &limitedRag{searchErr: tt.searchErr})

			_, err := c.Search(context.Background(), &ragv1.SearchRequest{})
			delay, ok := RetryDelay(err)

			if ok != tt.wantOK || delay != tt.wantDelay {
				t.Fatalf("RetryDelay = %v, %v; want %v, %v", delay, ok, tt.wantDelay, tt.wantOK)
			}
		})
	}
}

func TestIsQuestionBlocked(t *testing.T) {
	withInfo := func(code codes.Code, reason, domain string) error {
		st, err := status.New(code, "refused").WithDetails(&errdetails.ErrorInfo{Reason: reason, Domain: domain})
		if err != nil {
			t.Fatal(err)
		}
		return st.Err()
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"refused by the safety check", withInfo(codes.InvalidArgument, "QUESTION_BLOCKED", "rag.enclave"), true},
		{"plain invalid question", status.Error(codes.InvalidArgument, "question must be 1-4000 characters"), false},
		{"another domain", withInfo(codes.InvalidArgument, "QUESTION_BLOCKED", "other"), false},
		{"another code", withInfo(codes.Unavailable, "QUESTION_BLOCKED", "rag.enclave"), false},
		{"not a status", errors.New("boom"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsQuestionBlocked(tt.err); got != tt.want {
				t.Fatalf("IsQuestionBlocked = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestIsBudgetExceeded(t *testing.T) {
	over, err := status.New(codes.FailedPrecondition, "over budget").WithDetails(&errdetails.ErrorInfo{Reason: "BUDGET_EXCEEDED", Domain: "rag.enclave"})
	if err != nil {
		t.Fatal(err)
	}
	if !IsBudgetExceeded(over.Err()) {
		t.Fatal("a BUDGET_EXCEEDED status was not recognised")
	}
	if IsBudgetExceeded(status.Error(codes.FailedPrecondition, "provider_not_allowed")) {
		t.Fatal("a plain FAILED_PRECONDITION is not a budget error")
	}
}
