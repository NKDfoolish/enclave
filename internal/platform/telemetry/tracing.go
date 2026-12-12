// Package telemetry sets up the two signals every Enclave service exports: traces
// (OpenTelemetry, sent over OTLP to the collector) and metrics (Prometheus, scraped from a
// separate /metrics listener). It also adds the trace ID to log lines, so a log line leads to
// its trace and back.
//
// Nothing here records content: span and metric attributes are names, IDs, sizes, durations
// and status codes, never questions, prompts, answers or document text.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.37.0"

	"enclave/internal/platform/httpserver"
)

// endpointEnv is the standard OpenTelemetry variable naming the OTLP receiver, e.g.
// http://localhost:4317. Unset means tracing is off.
const endpointEnv = "OTEL_EXPORTER_OTLP_ENDPOINT"

// SetupTracing installs the process-wide tracer provider and the W3C trace-context propagator,
// and returns a function that flushes buffered spans on shutdown.
//
// OpenTelemetry's API is global by design (otel.Tracer works from any package without
// passing a provider around), so this is the one place that sets it. Without
// OTEL_EXPORTER_OTLP_ENDPOINT, no exporter is installed and spans cost almost nothing; the
// propagator is installed either way, so a service that does not export still passes the
// trace on to the next one. The sampler follows OTEL_TRACES_SAMPLER (default: always, or
// whatever the caller decided).
func SetupTracing(ctx context.Context, service string) (shutdown func(context.Context) error, err error) {
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if os.Getenv(endpointEnv) == "" {
		return func(context.Context) error { return nil }, nil
	}

	exporter, err := otlptracegrpc.New(ctx) // reads the endpoint and options from OTEL_* variables
	if err != nil {
		return nil, fmt.Errorf("create otlp trace exporter: %w", err)
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(semconv.ServiceName(service)))
	if err != nil && !errors.Is(err, resource.ErrSchemaURLConflict) {
		return nil, fmt.Errorf("build trace resource: %w", err)
	}
	provider := sdktrace.NewTracerProvider(
		// Batching keeps exporting off the request path; spans leave in the background.
		sdktrace.WithBatcher(exporter),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(provider)
	return provider.Shutdown, nil
}

// HTTPTracing starts a server span for every request except health checks, continuing the
// caller's trace when the request carries a traceparent header. The span is named after the
// matched route ("GET /v1/workspaces/{id}"), never the raw path, which holds IDs.
//
// It must sit inside httpserver.RequestID and outside the handlers that log, so log lines
// carry the trace ID.
func HTTPTracing(next http.Handler) http.Handler {
	return otelhttp.NewHandler(next, "http",
		otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" }),
		otelhttp.WithSpanNameFormatter(spanName),
	)
}

// spanName names a server span after the route pattern once the mux has matched one, and after
// the method alone before that.
func spanName(_ string, r *http.Request) string {
	if r.Pattern != "" {
		return r.Pattern
	}
	return r.Method
}

// TracedTransport wraps base so every outgoing request gets a client span and carries the
// trace context to an Enclave service that continues it.
func TracedTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base, otelhttp.WithSpanNameFormatter(clientSpanName))
}

// ExternalTransport wraps base with client spans but sends no trace headers: providers outside
// Enclave (NVIDIA, Anthropic) have no use for our trace IDs, and they would learn something
// about our request graph from them.
func ExternalTransport(base http.RoundTripper) http.RoundTripper {
	return otelhttp.NewTransport(base,
		otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator()),
		otelhttp.WithSpanNameFormatter(clientSpanName),
	)
}

// clientSpanName names a client span "POST host", without the path, which may hold IDs.
func clientSpanName(_ string, r *http.Request) string {
	return r.Method + " " + r.URL.Host
}

// The middleware type is shared with httpserver so Chain accepts these directly.
var _ httpserver.Middleware = HTTPTracing
