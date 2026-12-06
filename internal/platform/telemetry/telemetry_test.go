package telemetry

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"go.opentelemetry.io/otel/trace"

	"enclave/internal/platform/httpserver"
)

func TestHTTPMetrics(t *testing.T) {
	registry := prometheus.NewRegistry()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/workspaces/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	handler := httpserver.Chain(mux, httpserver.RequestID, HTTPTracing, HTTPMetrics(registry))

	for _, path := range []string{"/v1/workspaces/1", "/v1/workspaces/2", "/nowhere"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	t.Run("requests are counted by route pattern, not by path", func(t *testing.T) {
		expected := `
# HELP http_server_requests_total HTTP requests handled, by route and status code.
# TYPE http_server_requests_total counter
http_server_requests_total{code="403",route="GET /v1/workspaces/{id}"} 2
http_server_requests_total{code="404",route="unmatched"} 1
`
		if err := testutil.GatherAndCompare(registry, strings.NewReader(expected), "http_server_requests_total"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestHTTPTracingKeepsStreamsFlushable(t *testing.T) {
	handler := httpserver.Chain(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("data: one\n\n"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush through the middlewares: %v", err)
		}
	}), HTTPTracing, httpserver.AccessLog(slog.New(slog.DiscardHandler)), HTTPMetrics(prometheus.NewRegistry()))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/stream", nil))
}

func TestLogHandler(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(NewLogHandler(slog.NewJSONHandler(&out, nil)))

	t.Run("a context with a span adds its trace ID", func(t *testing.T) {
		out.Reset()
		spanContext := trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: trace.TraceID{1, 2, 3}, SpanID: trace.SpanID{4, 5}, TraceFlags: trace.FlagsSampled,
		})
		logger.InfoContext(trace.ContextWithSpanContext(context.Background(), spanContext), "hello")
		if !strings.Contains(out.String(), `"trace_id":"01020300000000000000000000000000"`) {
			t.Fatalf("log line %s has no trace_id", out.String())
		}
	})

	t.Run("a context without a span adds nothing", func(t *testing.T) {
		out.Reset()
		logger.With("component", "test").InfoContext(context.Background(), "hello")
		if strings.Contains(out.String(), "trace_id") {
			t.Fatalf("log line %s has a trace_id", out.String())
		}
	})
}
