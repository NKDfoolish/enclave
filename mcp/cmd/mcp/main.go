// Command mcp runs Enclave's MCP server: it lets MCP clients (Claude Desktop, Claude Code, an
// IDE, the Part 7 agent) search and read a workspace's documents with a member's personal
// token. It has no database and no credentials: every call goes to the Core API with the
// client's own token, and the Core API decides what the member may read.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"enclave/internal/platform/env"
	"enclave/internal/platform/httpserver"
	"enclave/internal/platform/telemetry"
	"enclave/mcp/internal/coreapi"
	"enclave/mcp/internal/tools"
)

// config is the MCP server's settings, read from the environment.
type config struct {
	// HTTPAddr is where MCP clients connect, e.g. ":8070".
	HTTPAddr string
	// MetricsAddr serves Prometheus metrics on a listener of its own.
	MetricsAddr string
	// CoreAPIURL is the Core API's base URL.
	CoreAPIURL string
	// CoreAPITimeout bounds one call to the Core API, a document read included.
	CoreAPITimeout  time.Duration
	ShutdownTimeout time.Duration
}

// main runs the MCP server and exits with status 1 if it fails.
func main() {
	logger := slog.New(telemetry.NewLogHandler(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(logger); err != nil {
		logger.Error("mcp server exited", "err", err)
		os.Exit(1)
	}
}

// run loads the config, serves HTTP and shuts down on a signal.
func run(logger *slog.Logger) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, a second Ctrl+C kills the process instead of waiting.
	go func() {
		<-ctx.Done()
		stop()
	}()

	shutdownTracing, err := telemetry.SetupTracing(context.Background(), "mcp")
	if err != nil {
		return err
	}
	defer flushTraces(logger, shutdownTracing)

	registry := telemetry.NewRegistry()
	var background sync.WaitGroup
	defer background.Wait()
	background.Go(func() {
		if err := telemetry.ServeMetrics(ctx, logger, cfg.MetricsAddr, registry); err != nil {
			logger.Error("metrics server", "err", err)
		}
	})

	core := coreapi.New(cfg.CoreAPIURL, cfg.CoreAPITimeout)
	logger.Info("mcp server starting", "addr", cfg.HTTPAddr, "core_api", cfg.CoreAPIURL)
	return httpserver.Run(ctx, logger, cfg.HTTPAddr, routes(core, logger, registry), cfg.ShutdownTimeout)
}

// flushTraces sends the spans still buffered before the process exits.
func flushTraces(logger *slog.Logger, shutdown func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		logger.Warn("flush traces", "err", err)
	}
}

// loadConfig reads the config from the environment and reports every invalid setting at once.
func loadConfig() (config, error) {
	var r env.Reader
	cfg := config{
		HTTPAddr:        r.String("MCP_HTTP_ADDR", ":8070"),
		MetricsAddr:     r.String("MCP_METRICS_ADDR", "127.0.0.1:9103"),
		CoreAPIURL:      r.String("MCP_CORE_API_URL", "http://localhost:8080"),
		CoreAPITimeout:  r.Duration("MCP_CORE_API_TIMEOUT", 45*time.Second),
		ShutdownTimeout: r.Duration("MCP_SHUTDOWN_TIMEOUT", 10*time.Second),
	}
	if cfg.CoreAPITimeout <= 0 || cfg.ShutdownTimeout <= 0 {
		r.Fail(errors.New("MCP_CORE_API_TIMEOUT and MCP_SHUTDOWN_TIMEOUT must be positive"))
	}
	if err := r.Err(); err != nil {
		return config{}, fmt.Errorf("invalid config: %w", err)
	}
	return cfg, nil
}

// routes lists every endpoint of the MCP server.
func routes(core tools.Core, logger *slog.Logger, registry prometheus.Registerer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		httpserver.WriteJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.Handle("/mcp", tools.Handler(core, logger))
	return httpserver.Chain(mux,
		httpserver.RequestID,
		telemetry.HTTPTracing,
		forwardRequestID,
		httpserver.AccessLog(logger),
		httpserver.Recover(logger),
		telemetry.HTTPMetrics(registry),
	)
}

// forwardRequestID copies the request ID into the request headers, so the tools (which only
// see headers) can pass it to the Core API and logs line up across services.
func forwardRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(httpserver.RequestIDHeader, httpserver.RequestIDFrom(r.Context()))
		next.ServeHTTP(w, r)
	})
}
