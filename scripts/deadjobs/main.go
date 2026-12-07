// Command deadjobs lists and requeues work that ran out of retries: outbox jobs with dead_at
// set (Core API background work) and entries of the RAG ingestion dead-letter stream.
// The runbook is docs/runbooks/dead-jobs.md.
//
// Usage (make dead-jobs ARGS="..."):
//
//	list                     show both kinds, with their last error
//	requeue-outbox ID|all    run dead outbox jobs again from attempt 1
//	drop-outbox ID           delete one dead outbox job that should never run
//	requeue-ingest ID|all    put dead-lettered documents back on the ingestion stream
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	goredis "github.com/redis/go-redis/v9"

	"enclave/internal/platform/postgres"
	"enclave/internal/platform/redis"
)

// The ingestion stream and its dead letters, as named by rag/src/rag/infra/queue.py.
const (
	ingestStream     = "rag:ingest"
	deadLetterStream = ingestStream + ":dead"
)

// main runs one subcommand and exits with status 1 on failure.
func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "deadjobs:", err)
		os.Exit(1)
	}
}

// run connects to Postgres and Redis and dispatches the subcommand in args.
func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: deadjobs list | requeue-outbox ID|all | drop-outbox ID | requeue-ingest ID|all")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	pool, err := postgres.Connect(ctx, env("DATABASE_URL", "postgres://enclave:enclave@localhost:5432/enclave?sslmode=disable"))
	if err != nil {
		return err
	}
	defer pool.Close()
	client, err := redis.Connect(ctx, env("REDIS_URL", "redis://localhost:6380/0"))
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	target := ""
	if len(args) > 1 {
		target = args[1]
	}
	switch args[0] {
	case "list":
		return list(ctx, pool, client)
	case "requeue-outbox":
		return requeueOutbox(ctx, pool, target)
	case "drop-outbox":
		return dropOutbox(ctx, pool, target)
	case "requeue-ingest":
		return requeueIngest(ctx, client, target)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

// list prints dead outbox jobs and dead-lettered ingestion entries.
func list(ctx context.Context, pool *pgxpool.Pool, client *goredis.Client) error {
	rows, err := pool.Query(ctx, `
		SELECT id, kind, attempts, dead_at, coalesce(last_error, '')
		FROM outbox_jobs WHERE dead_at IS NOT NULL ORDER BY id`)
	if err != nil {
		return fmt.Errorf("select dead outbox jobs: %w", err)
	}
	defer rows.Close()
	out := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(out, "OUTBOX ID\tKIND\tATTEMPTS\tDEAD AT\tLAST ERROR")
	for rows.Next() {
		var (
			id        int64
			kind      string
			attempts  int
			deadAt    time.Time
			lastError string
		)
		if err := rows.Scan(&id, &kind, &attempts, &deadAt, &lastError); err != nil {
			return fmt.Errorf("scan dead outbox job: %w", err)
		}
		_, _ = fmt.Fprintf(out, "%d\t%s\t%d\t%s\t%s\n", id, kind, attempts, deadAt.Format(time.RFC3339), shorten(lastError))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read dead outbox jobs: %w", err)
	}

	entries, err := client.XRange(ctx, deadLetterStream, "-", "+").Result()
	if err != nil {
		return fmt.Errorf("read %s: %w", deadLetterStream, err)
	}
	_, _ = fmt.Fprintln(out, "\nINGEST ENTRY\tDOCUMENT\t\t\tERROR")
	for _, entry := range entries {
		_, _ = fmt.Fprintf(out, "%s\t%v\t\t\t%s\n", entry.ID, entry.Values["document_id"], shorten(fmt.Sprint(entry.Values["error"])))
	}
	return out.Flush()
}

// requeueOutbox makes one dead job (or all of them, for target "all") due again with a fresh
// attempt count. Do it after fixing the cause, or the job dies again.
func requeueOutbox(ctx context.Context, pool *pgxpool.Pool, target string) error {
	query := `UPDATE outbox_jobs SET dead_at = NULL, attempts = 0, run_after = now(), last_error = NULL,
		locked_until = NULL, lease_token = NULL WHERE dead_at IS NOT NULL`
	var args []any
	if target != "all" {
		id, err := strconv.ParseInt(target, 10, 64)
		if err != nil {
			return fmt.Errorf("requeue-outbox needs a job ID or all, got %q", target)
		}
		query += ` AND id = $1`
		args = append(args, id)
	}
	tag, err := pool.Exec(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("requeue outbox jobs: %w", err)
	}
	fmt.Printf("requeued %d outbox job(s)\n", tag.RowsAffected())
	return nil
}

// dropOutbox deletes one dead job, for work that no longer makes sense (its document is gone).
func dropOutbox(ctx context.Context, pool *pgxpool.Pool, target string) error {
	id, err := strconv.ParseInt(target, 10, 64)
	if err != nil {
		return fmt.Errorf("drop-outbox needs one job ID, got %q", target)
	}
	tag, err := pool.Exec(ctx, `DELETE FROM outbox_jobs WHERE id = $1 AND dead_at IS NOT NULL`, id)
	if err != nil {
		return fmt.Errorf("delete outbox job %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("no dead outbox job %d", id)
	}
	fmt.Printf("dropped outbox job %d\n", id)
	return nil
}

// requeueIngest adds the dead-lettered documents back to the ingestion stream and removes them
// from the dead-letter stream, both in one MULTI so an entry is never lost or doubled.
func requeueIngest(ctx context.Context, client *goredis.Client, target string) error {
	start, end := "-", "+"
	if target != "all" {
		if target == "" {
			return errors.New("requeue-ingest needs an entry ID or all")
		}
		start, end = target, target
	}
	entries, err := client.XRange(ctx, deadLetterStream, start, end).Result()
	if err != nil {
		return fmt.Errorf("read %s: %w", deadLetterStream, err)
	}
	for _, entry := range entries {
		_, err := client.TxPipelined(ctx, func(pipe goredis.Pipeliner) error {
			pipe.XAdd(ctx, &goredis.XAddArgs{Stream: ingestStream, Values: map[string]any{"document_id": entry.Values["document_id"]}})
			pipe.XDel(ctx, deadLetterStream, entry.ID)
			return nil
		})
		if err != nil {
			return fmt.Errorf("requeue ingest entry %s: %w", entry.ID, err)
		}
	}
	fmt.Printf("requeued %d document(s) for indexing\n", len(entries))
	return nil
}

// shorten cuts an error message to one table cell.
func shorten(s string) string {
	const maxLen = 80
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

// env returns the environment variable key, or fallback when it is empty.
func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}
