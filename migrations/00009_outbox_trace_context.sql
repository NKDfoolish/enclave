-- +goose Up
-- The W3C traceparent of the request that enqueued the job ("00-<trace id>-<span id>-01"), so
-- the job's work shows up in the same trace as the upload or change that caused it. NULL when
-- tracing was off at enqueue time. It identifies a trace only; it carries no content.
ALTER TABLE outbox_jobs ADD COLUMN trace_parent text;

-- +goose Down
ALTER TABLE outbox_jobs DROP COLUMN trace_parent;
