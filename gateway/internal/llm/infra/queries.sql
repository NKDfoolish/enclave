-- LEFT JOIN: a workspace without settings exists but allows no external provider (and would
-- redact, the column's default); a missing workspace returns no row at all.
-- spent_this_month sums the workspace's llm_usage rows since the start of the calendar month
-- in UTC, through the (workspace_id, created_at) index.
-- name: Policy :one
SELECT coalesce(s.external_providers, '{}')::text[] AS external_providers,
       coalesce(s.redact_pii, true)::boolean AS redact_pii,
       s.monthly_budget_microusd,
       (SELECT coalesce(sum(u.cost_microusd), 0)
        FROM llm_usage u
        WHERE u.workspace_id = w.id
          AND u.created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
       )::bigint AS spent_this_month
FROM workspaces w
LEFT JOIN workspace_ai_settings s ON s.workspace_id = w.id
WHERE w.id = $1;

-- name: RecordUsage :exec
INSERT INTO llm_usage (
    workspace_id, caller, request_id, kind, model_alias, provider, provider_model,
    attempt, status, error_code, input_tokens, output_tokens, tokens_estimated,
    cost_microusd, latency_ms, first_token_ms)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16);
