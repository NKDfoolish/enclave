// Command api runs the Enclave Core API.
//
// This package is the composition root: it loads config, builds dependencies and wires them
// together. Business rules live in the bounded contexts under internal/, never here.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	agentinfra "enclave/api/internal/agent/infra"
	auditapp "enclave/api/internal/audit/app"
	auditinfra "enclave/api/internal/audit/infra"
	"enclave/api/internal/auditlog"
	chatapp "enclave/api/internal/chat/app"
	chatinfra "enclave/api/internal/chat/infra"
	"enclave/api/internal/config"
	documentapp "enclave/api/internal/document/app"
	documentinfra "enclave/api/internal/document/infra"
	identityapp "enclave/api/internal/identity/app"
	identityinfra "enclave/api/internal/identity/infra"
	mcpaccessapp "enclave/api/internal/mcpaccess/app"
	mcpaccessinfra "enclave/api/internal/mcpaccess/infra"
	"enclave/api/internal/ragclient"
	workspaceapp "enclave/api/internal/workspace/app"
	workspaceinfra "enclave/api/internal/workspace/infra"
	"enclave/internal/platform/httpserver"
	"enclave/internal/platform/objectstore"
	"enclave/internal/platform/outbox"
	"enclave/internal/platform/postgres"
	"enclave/internal/platform/redis"
	"enclave/internal/platform/telemetry"
)

const abandonedUploadSweepInterval = 10 * time.Minute

// main runs the Core API and exits with status 1 if it fails.
func main() {
	logger := slog.New(telemetry.NewLogHandler(slog.NewJSONHandler(os.Stdout, nil)))
	if err := run(logger); err != nil {
		logger.Error("api exited", "err", err)
		os.Exit(1)
	}
}

// run loads the config, connects every dependency, serves HTTP and shuts down cleanly on a signal.
func run(logger *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}

	shutdownTracing, err := telemetry.SetupTracing(context.Background(), "api")
	if err != nil {
		return err
	}
	defer flushTraces(logger, shutdownTracing)
	registry := telemetry.NewRegistry()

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

	store := objectstore.New(cfg.ObjectStore)
	if err := store.CheckBucket(context.Background()); err != nil {
		return err
	}

	rag, err := ragclient.New(cfg.RAGAddr, cfg.RAGServiceToken)
	if err != nil {
		return err
	}
	defer func() {
		if err := rag.Close(); err != nil {
			logger.Warn("close rag client", "err", err)
		}
	}()

	workspaces := workspaceapp.NewService(workspaceinfra.NewRepository(pool))
	documents := documentapp.NewService(workspaces, documentinfra.NewRepository(pool), store,
		documentinfra.NewSearchIndex(redisClient), cfg.MaxDocumentBytes)
	mcpAccess := mcpaccessapp.NewService(workspaces, workspaces, documents,
		mcpaccessinfra.NewLibrary(rag), mcpaccessinfra.NewRepository(pool))
	audit := auditapp.NewService(workspaces, auditinfra.NewRepository(pool))
	svc := services{
		audit: audit,
		identity: identityapp.NewService(
			identityinfra.NewRepository(pool),
			identityinfra.NewRevocationStore(redisClient),
			identityinfra.NewLoginThrottle(redisClient),
			identityapp.TokenConfig{
				SigningKey: cfg.JWTSigningKey,
				AccessTTL:  cfg.AccessTokenTTL,
				RefreshTTL: cfg.RefreshTokenTTL,
			},
		),
		workspace: workspaces,
		document:  documents,
		chat:      chatapp.NewService(workspaces, documents, chatinfra.NewAnswerer(rag), chatinfra.NewRepository(pool)),
		mcpaccess: mcpAccess,
		agent: newAgent(mcpAccess, workspaces, documents,
			agentinfra.NewRunner(cfg.AgentURL, cfg.AgentServiceToken, 30*time.Second), agentinfra.NewRepository(pool)),
		rag: rag,
	}

	signalCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// After the first signal, restore default signal handling so a second Ctrl+C
	// kills the process immediately instead of waiting for graceful shutdown.
	go func() {
		<-signalCtx.Done()
		stop()
	}()

	// Background work stops when ctx is cancelled: on a signal, or when the HTTP server
	// exits with an error. Deferred calls run last-in-first-out, so cancel() runs before
	// background.Wait(), and both run before the pool is closed.
	ctx, cancel := context.WithCancel(signalCtx)
	var background sync.WaitGroup
	defer background.Wait()
	defer cancel()

	worker := outbox.NewWorker(pool, logger)
	worker.Handle(documentapp.JobValidateUpload, documents.ValidateUpload)
	worker.Handle(documentapp.JobDeleteObject, documents.DeleteObject)
	worker.Handle(documentapp.JobSyncSearchIndex, documents.SyncSearchIndex)
	worker.Handle(auditlog.JobRecord, audit.Record)
	worker.RegisterMetrics(registry)
	background.Go(func() { worker.Run(ctx) })
	background.Go(func() {
		if err := telemetry.ServeMetrics(ctx, logger, cfg.MetricsAddr, registry); err != nil {
			logger.Error("metrics server", "err", err)
		}
	})
	background.Go(func() {
		every(ctx, abandonedUploadSweepInterval, func() {
			removed, err := documents.CleanupAbandonedUploads(ctx)
			if err != nil {
				logger.Error("clean up abandoned uploads", "err", err)
			}
			if removed > 0 {
				logger.Info("cleaned up abandoned uploads", "removed", removed)
			}
		})
	})

	handler := routes(cfg, logger, svc, registry)
	return httpserver.Run(ctx, logger, cfg.HTTPAddr, handler, cfg.ShutdownTimeout)
}

// flushTraces sends the spans still buffered before the process exits.
func flushTraces(logger *slog.Logger, shutdown func(context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := shutdown(ctx); err != nil {
		logger.Warn("flush traces", "err", err)
	}
}

// every calls fn once per interval until ctx is cancelled.
func every(ctx context.Context, interval time.Duration, fn func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			fn()
		}
	}
}
