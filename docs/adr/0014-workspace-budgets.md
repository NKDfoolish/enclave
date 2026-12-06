# ADR 0014: A monthly AI budget per workspace, enforced by the gateway as a soft cap

- Status: accepted
- Date: 2026-12-06

## Context

The rate limit (ADR 0004) bounds how *often* a workspace calls models, not what it *costs*. With
a paid route allowed (`chat-smart` → Anthropic at 4 / 20 US$ per million tokens), a workspace can
spend without limit as long as it stays under 60 requests a minute. Every call's cost is already
in `llm_usage.cost_microusd`, computed from catalog prices. What is missing is a cap an admin
can set and something that acts on it.

## Decision

1. **A nullable `workspace_ai_settings.monthly_budget_microusd`** (migration 00012), set by
   admins through `PUT .../ai-settings` (`monthly_budget_microusd`, null = no cap). The month is
   the calendar month in UTC.
2. **The gateway checks it when it loads the policy**, in the same query: `sum(cost_microusd)`
   of the workspace's `llm_usage` rows since the start of the month, through the existing
   `(workspace_id, created_at)` index. Over the cap:
   - routes whose catalog price is zero (local models, free tiers) stay usable: **degrade, do
     not stop**. Answers keep working on `llama3.2:3b` when the paid model is off limits.
   - an alias with no free route is refused with **402 `budget_exceeded`**. The RAG service
     passes it on as `FAILED_PRECONDITION` with `ErrorInfo{reason: BUDGET_EXCEEDED}`; the Core
     API answers **403 `budget_exceeded`** with a message telling the member an admin can raise
     it; the agent fails the run with that reason; the ingestion worker retries later.
3. **A soft cap.** Calls already running when the cap is reached finish, and concurrent calls
   that all saw "under budget" all run, so the month can end slightly over. The overshoot is
   bounded by (concurrent requests × cost of one call).
4. **The Core API reads `llm_usage`** (a gateway table) only to show admins "spent this month",
   the same sum the gateway compares. This is the mirror of the gateway reading
   `workspace_ai_settings`; both stay read-only on the other's table.

Alternatives considered:

- **A hard cap with reservations**: before a call, reserve its maximum cost (`max_tokens` ×
  output price) in Redis, settle the real cost afterwards. Never overshoots, but needs a
  maximum per call, a Redis counter that must be reconciled with `llm_usage`, and refunds on
  every failure path. Worth it for prepaid credit; not for an internal cap.
- **A running total in Redis** (`INCRBY` per call) instead of a SQL sum. Faster at scale, but a
  second source of truth that drifts on Redis restarts. The SQL sum over one month of one
  workspace's rows is cheap at this size; a monthly rollup table is the next step if it is not.
- **Refuse everything over budget.** Simpler, but turns a cost control into an outage; keeping
  free routes keeps the product working.
- **Per-member or per-feature budgets.** Possible later with the same column on another table;
  the workspace is who pays.

## Consequences

- One more aggregate per gateway request (indexed range scan); measured in flow 71's test, and
  to be watched in `gateway_model_call_duration_seconds` if usage grows.
- `gateway_over_budget_requests_total{kind,outcome}` counts degraded (`free_only`) and refused
  requests; a Grafana panel shows them.
- Admins see spend against the cap in the AI settings panel.
- Flow: [71](../flows/operations.md#71-monthly-budget).
