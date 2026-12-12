# Cost control: metering every call and capping a workspace's month

Decision: [ADR 0014](../../adr/0014-workspace-budgets.md). Flow:
[71](../../flows/operations.md#71-monthly-budget). Metering itself is Part 3
([part-3-llm-gateway.md](../part-3-llm-gateway.md)).

## 1. What it is

Model calls are billed by the token, and a single request can cost from nothing (a local model)
to dollars (a long prompt to a frontier model). Cost control has three layers, each needing the
one before:

1. **Metering**: know what every call cost, per tenant. Here: one `llm_usage` row per provider
   attempt, `cost_microusd` from catalog prices.
2. **Limits**: stop or reduce spending past a line. Here: a monthly cap per workspace.
3. **Optimisation**: spend less for the same result. Here: caches (ADR 0013), local models first
   in the route order, small models for checks (Granite Guardian 2B).

A **rate limit is not a cost limit**: 60 requests a minute to a model at 20 US$ per million
output tokens, each writing 4,000 tokens, is about 290 US$ an hour.

## 2. How it works inside

### 2.1 Money as integers

Costs are stored in **millionths of a dollar** (`bigint`). Floats cannot represent 0.1 exactly,
and summing millions of float costs drifts; integers sum exactly. A call of 1,234 input tokens
at 4 US$/MTok costs 1,234 × 4,000,000 / 1,000,000 = 4,936 µUSD. The integer division rounds down
per call: at most 1 µUSD lost per call, which is acceptable for a cap and documented.

### 2.2 Soft cap vs hard cap

| | Soft cap (Enclave) | Hard cap |
|---|---|---|
| Check | before the call: "spent so far < cap?" | before the call: reserve the worst case |
| Overshoot | calls in flight when the cap is reached, plus concurrent calls that all saw "under" | none |
| State | the sum of usage rows | a counter of reservations, settled after each call |
| Failure paths | nothing to undo | every failure must release its reservation |

A hard cap needs the **worst case of a call** before it starts: `max_tokens × output price +
prompt tokens × input price`. That is how prepaid systems work (cloud credits, phone
balances). For an internal budget, a bounded overshoot is the better trade.

### 2.3 The check is a range scan

`sum(cost_microusd) WHERE workspace_id = $1 AND created_at >= <first of the month>` uses the
index `(workspace_id, created_at DESC)`: Postgres seeks to the workspace and reads only this
month's rows. Cost grows with calls per workspace per month. When it becomes noticeable, the
usual next step is a **rollup**: a `llm_usage_monthly (workspace_id, month, cost)` row updated
in the same transaction as each insert, or a Redis counter rebuilt from Postgres on start.

### 2.4 Time zones

"This month" must mean the same thing to the gateway and the Core API: both use
`date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'`, the instant the UTC month
began. Without the explicit zone, the result would depend on the database session's `TimeZone`.

### 2.5 Degrade before refusing

Over budget, the gateway drops routes with a non-zero price and keeps the rest. Because route
order already puts local models first or last per alias, `chat-fast` keeps answering on Ollama,
`chat-smart` falls through to its last (local) route, and only an alias that has nothing free
fails. This is **graceful degradation**: the expensive feature turns off, the product stays up.

### 2.6 One error, four protocols

The same condition travels as: gateway HTTP **402** `budget_exceeded` → RAG Python
`BudgetExceededError` → gRPC `FAILED_PRECONDITION` + `google.rpc.ErrorInfo{reason:
BUDGET_EXCEEDED}` → Core API HTTP **403** `budget_exceeded` with a message for the member. Each
hop keeps the meaning instead of collapsing it into "unavailable". 402 between services is
precise; for members, 403 says "not allowed in this workspace right now", and the message says
what to do.

## 3. How Enclave uses it

| Piece | Code |
|---|---|
| cap column | `migrations/00012_workspace_budget.sql` |
| spend + cap in one query | `gateway/internal/llm/infra/queries.sql` `Policy` |
| over-budget rule | `gateway/internal/llm/domain/catalog.go` `Policy.IsOverBudget`, `Price.IsFree` |
| route filtering | `gateway/internal/llm/app/service.go` `allowedRoutes` |
| error mapping | gateway `transport/http.go`, `rag/infra/gateway.py`, `rag/transport/grpc_server.py`, `api/internal/ragclient` `IsBudgetExceeded`, `agent/infra/gateway.py` |
| admin setting and spend | `PUT/GET /v1/workspaces/{id}/ai-settings` `monthly_budget_microusd`, `spent_this_month_microusd`; web AI settings panel |
| metric | `gateway_over_budget_requests_total{kind,outcome}` |

## 4. Other features (not used yet)

- **Alerts at 50/80/100 %** of the budget, e-mailed to admins through the outbox.
- **Per-member or per-feature budgets** (agent runs vs questions).
- **Cost attribution** on traces: `enclave.cost_microusd` is already on every model span.
- **Provider-reported cost**: some providers return the charge; catalog prices can drift from it.

## 5. Alternatives

| Option | Why not here |
|---|---|
| Hard cap with reservations | needs a worst case per call and a second counter to reconcile |
| Running total in Redis | a second source of truth that drifts |
| Refuse everything over budget | turns a cost control into an outage |
| Provider-side spend limits (organisation caps) | per provider, not per workspace, and they stop everyone |

## 6. Looking inside

```sql
SELECT workspace_id, sum(cost_microusd) / 1e6 AS usd
FROM llm_usage
WHERE created_at >= date_trunc('month', now() AT TIME ZONE 'UTC') AT TIME ZONE 'UTC'
GROUP BY 1 ORDER BY 2 DESC;
```

Prometheus: `sum by (outcome) (rate(gateway_over_budget_requests_total[1h]))`.

## 7. Pitfalls

- **Pricing zero by accident**: a route without a price is free to the budget. A paid provider
  must have its prices in the catalog.
- **Retries and fallbacks cost too**: every attempt has its own row, so a failed paid attempt
  counts; that is correct (the provider may have billed it) but surprises people.
- **Cache hits are free** and leave no row: budgets measure what was actually spent.
- **Changing prices mid-month** changes only new rows; old costs are not recomputed.

## 8. Questions to test yourself

1. Why is a rate limit not enough to bound cost? Give numbers.
2. Two requests arrive when the workspace has 1 µUSD of budget left. What happens, and how
   large can the overshoot get?
3. What would a hard cap need to know before each call?
4. Why does the Core API answer 403 rather than 402?
5. Where would you add a 80 % warning, and through which existing mechanism would it be sent?
