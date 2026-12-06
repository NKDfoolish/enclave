// Command gateway runs the Enclave LLM Gateway: the one service that talks to model
// providers. Other services (RAG, agent) send it OpenAI-style requests with a model alias;
// it applies the workspace's AI settings and rate limit, routes to a provider with
// fallback, streams the answer back and records the cost.
//
// This package is the composition root: it loads config, builds the provider adapters and
// wires everything together.
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"enclave/gateway/internal/config"
	"enclave/gateway/internal/llm/app"
	"enclave/gateway/internal/llm/infra"
	"enclave/gateway/internal/llm/infra/anthropic"
	"enclave/gateway/internal/llm/infra/openai"
	"enclave/internal/platform/httpserver"
	"enclave/internal/platform/postgres"
	"enclave/internal/platform/redis"
	"enclave/internal/platform/telemetry"
)

// main runs the gateway and exits with status 1 if it fails.
func main() {
	logger := slog.New(telemetry.NewLogHandler(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(logger); err != nil {
		logger.Error("gateway exited", "err", err)
		os.Exit(1)
	}
}

// run loads the config and catalog, connects every dependency, serves HTTP and shuts down on a
// signal.
func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	catalog, err := config.LoadCatalog(cfg.CatalogFile)
	if err != nil {
		return err
	}

	shutdownTracing, err := telemetry.SetupTracing(context.Background(), "gateway")
	if err != nil {
		return err
	}
	defer flushTraces(logger, shutdownTracing)

	pool, err := postgres.Connect(context.Background(), cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	redisClient, err := redis.Connect(context.Background(), cfg.RedisURL)
	if err != nil {
		return err
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Warn("close redis client", "err", err)
		}
	}()

	registry := telemetry.NewRegistry()
	chatProviders, embedders := buildProviders(catalog.Providers, newProviderHTTPClients(), logger)
	// Declared as the interface: a nil *infra.EmbeddingCache inside it would not compare to nil.
	var embeddingCache app.EmbeddingCache
	if cfg.EmbeddingCacheTTL > 0 {
		embeddingCache = infra.NewEmbeddingCache(redisClient, cfg.EmbeddingCacheTTL)
	}
	service := app.NewService(app.Options{
		Catalog:           catalog.Models,
		ChatProviders:     chatProviders,
		Embedders:         embedders,
		Policies:          infra.NewPolicies(pool),
		Limiter:           infra.NewRateLimiter(redisClient, cfg.RateLimitPerMinute, cfg.RateLimitBurst),
		Usage:             infra.NewUsageRecorder(pool),
		Metrics:           infra.NewMetrics(registry),
		Logger:            logger,
		FirstTokenTimeout: cfg.FirstTokenTimeout,
		RequestTimeout:    cfg.RequestTimeout,
		EmbeddingCache:    embeddingCache,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, a second Ctrl+C kills the process instead of waiting.
	go func() {
		<-ctx.Done()
		stop()
	}()

	var background sync.WaitGroup
	defer background.Wait()
	background.Go(func() {
		if err := telemetry.ServeMetrics(ctx, logger, cfg.MetricsAddr, registry); err != nil {
			logger.Error("metrics server", "err", err)
		}
	})

	return httpserver.Run(ctx, logger, cfg.HTTPAddr, routes(cfg, logger, service, registry), cfg.ShutdownTimeout)
}

// flushTraces sends the spans still buffered before the process exits.
func flushTraces(logger *slog.Logger, shutdown func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		logger.Warn("flush traces", "err", err)
	}
}

// buildProviders creates one adapter per configured provider. A provider whose API key is
// not set is left out with a log line: its routes are skipped, and aliases fall back to the
// providers that are available.
func buildProviders(providers []config.ProviderConfig, clients providerHTTPClients, logger *slog.Logger) (map[string]app.ChatProvider, map[string]app.Embedder) {
	chatProviders := map[string]app.ChatProvider{}
	embedders := map[string]app.Embedder{}
	for _, p := range providers {
		apiKey := ""
		if p.APIKeyEnv != "" {
			apiKey = os.Getenv(p.APIKeyEnv)
			if apiKey == "" {
				logger.Warn("provider disabled: API key not set", "provider", p.Name, "env", p.APIKeyEnv)
				continue
			}
		}

		baseURL := p.EffectiveBaseURL()
		httpClient := clients.internal
		if p.External {
			httpClient = clients.external
		}
		switch p.Kind {
		case config.KindOpenAI:
			client := openai.New(openai.Options{
				Provider: p.Name, BaseURL: baseURL, APIKey: apiKey,
				HTTPClient: httpClient, SendInputType: p.SendInputType,
			})
			chatProviders[p.Name] = client
			embedders[p.Name] = client
		case config.KindAnthropic:
			chatProviders[p.Name] = anthropic.New(anthropic.Options{
				Provider: p.Name, BaseURL: baseURL, APIKey: apiKey, HTTPClient: httpClient,
			})
		}
		logger.Info("provider enabled", "provider", p.Name, "kind", p.Kind, "external", p.External, "base_url", baseURL)
	}
	return chatProviders, embedders
}

// providerHTTPClients are the HTTP clients the adapters share: one for providers inside
// Enclave (Ollama, vLLM), which continue our traces, and one for external providers, which get
// client spans on our side but no trace headers.
type providerHTTPClients struct {
	internal *http.Client
	external *http.Client
}

// newProviderHTTPClients builds both clients. They have no overall timeout because answers
// stream for as long as they need; contexts bound each call instead. They keep more idle
// connections per provider than the default (2), since the gateway sends many concurrent
// requests to the same few hosts.
func newProviderHTTPClients() providerHTTPClients {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 64
	return providerHTTPClients{
		internal: &http.Client{Transport: telemetry.TracedTransport(transport)},
		external: &http.Client{Transport: telemetry.ExternalTransport(transport)},
	}
}
