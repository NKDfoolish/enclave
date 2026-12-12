package telemetry

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"enclave/internal/platform/httpserver"
)

// NewRegistry returns a metrics registry with the Go runtime and process collectors (memory,
// goroutines, GC pauses, open file descriptors). Each service builds its own registry in cmd/
// and passes it to whatever records metrics, instead of using Prometheus's global default.
func NewRegistry() *prometheus.Registry {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return registry
}

// ServeMetrics serves registry at GET /metrics on addr until ctx is cancelled. It is a separate
// listener from the service's API, so the metrics port can stay private while the API is public.
func ServeMetrics(ctx context.Context, logger *slog.Logger, addr string, registry *prometheus.Registry) error {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(registry, promhttp.HandlerOpts{Registry: registry}))
	return httpserver.Run(ctx, logger, addr, mux, 5*time.Second)
}

// HTTPMetrics counts requests and measures their duration per route and status code: the RED
// metrics (rate, errors, duration) every dashboard starts from. The route label is the matched
// pattern, so cardinality stays bounded by the number of routes; requests no route matched are
// labelled "unmatched".
//
// It must sit directly around the mux (only middlewares that do not copy the request inside
// it), because the mux records the matched pattern on the request it receives.
func HTTPMetrics(registry prometheus.Registerer) httpserver.Middleware {
	requests := prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "http_server_requests_total",
		Help: "HTTP requests handled, by route and status code.",
	}, []string{"route", "code"})
	duration := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "http_server_request_duration_seconds",
		Help: "Time to handle an HTTP request, by route. Streams count until they end.",
		// From a cached lookup to a long streamed answer.
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
	}, []string{"route"})
	registry.MustRegister(requests, duration)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			recorder := &codeRecorder{ResponseWriter: w}
			next.ServeHTTP(recorder, r)

			route := r.Pattern
			if route == "" {
				route = "unmatched"
			}
			code := recorder.code
			if code == 0 {
				code = http.StatusOK
			}
			requests.WithLabelValues(route, strconv.Itoa(code)).Inc()
			duration.WithLabelValues(route).Observe(time.Since(start).Seconds())
		})
	}
}

// codeRecorder remembers the status code a handler writes.
type codeRecorder struct {
	http.ResponseWriter
	code int
}

// WriteHeader records the first status code before passing it on.
func (c *codeRecorder) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
	c.ResponseWriter.WriteHeader(code)
}

// Unwrap lets http.ResponseController reach the writer underneath, to flush streams.
func (c *codeRecorder) Unwrap() http.ResponseWriter {
	return c.ResponseWriter
}
