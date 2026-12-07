# OpenTelemetry, Jaeger, Prometheus and Grafana

## 1. What it is

**Observability** is being able to answer "what is happening, and why?" about a running system
from the outside, without adding a print statement and redeploying. Three kinds of data
("signals") do that: **traces** (what one request did, step by step, across processes),
**metrics** (numbers over time: how many, how fast, how full) and **logs** (what one process
said at one moment).

- **OpenTelemetry (OTel)** is the vendor-neutral standard for producing traces (and metrics and
  logs): an API that libraries call, an SDK that collects, and a wire protocol, **OTLP**.
- **Jaeger** stores traces and lets you search and look at them.
- **Prometheus** collects metrics by scraping HTTP endpoints, stores them as time series, and
  evaluates alert rules.
- **Grafana** draws dashboards from Prometheus (and Jaeger, Loki, ...).

## 2. How it works inside

### 2.1 Traces, spans and context propagation

A **trace** is a tree of **spans**. A span is one unit of work: a name, a start and end time, a
status, attributes (`gen_ai.request.model = llama3.2:3b`), events, and the ID of its parent. All
spans of one request share a 128-bit **trace ID**; each has its own 64-bit **span ID**.

The hard part is the tree crossing process boundaries. **Context propagation** solves it: when
a process calls another, it writes the current trace ID and span ID into the request, and the
receiver reads them and makes its first span a child. The standard format is the W3C
**traceparent** header:

```
traceparent: 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
             version-trace id (32 hex)----------span id (16 hex)-flags (01 = sampled)
```

Any carrier works if both sides agree: HTTP headers, gRPC metadata, a message queue's fields, a
database row. Enclave uses all four (flow 64). Inside a process the "current span" lives in the
context: Go's `context.Context`, Python's `contextvars` (which `asyncio.create_task` copies, so
a background task becomes a child of the request that started it).

A **span kind** says which side of a call a span is: `SERVER` (handling a request), `CLIENT`
(making one), `PRODUCER`/`CONSUMER` (queues), `INTERNAL`. Backends use kinds to compute
service maps and latency between services.

### 2.2 The SDK pipeline and the collector

Instrumented code calls the **API** (`tracer.Start`). With no SDK installed, the API is a
no-op, which is why libraries can depend on it safely. The **SDK** adds a `TracerProvider`
with a **sampler** (keep this trace or not), **span processors** (the batch processor queues
finished spans and exports them in the background, off the request path) and an **exporter**
(OTLP over gRPC to `:4317`).

The **collector** is a separate process with a pipeline of **receivers** (OTLP in),
**processors** (memory limit, batching, attribute edits, sampling) and **exporters** (Jaeger,
Tempo, a vendor). Services know only the collector, so the backend can change without touching
them; it is also the one place to scrub data (Enclave deletes `url.query` there) or sample.

**Sampling.** Keeping every trace is fine locally and too expensive at scale. *Head sampling*
decides at the first span (keep 10%); `ParentBased` makes children follow the parent's
decision, so a trace is never half-kept. *Tail sampling* (in the collector) decides after the
trace ends, so it can keep every error and every slow trace and drop the boring rest.

### 2.3 Semantic conventions

Attribute names are standardized so tools understand them: `http.request.method`,
`http.response.status_code`, `url.path`, `rpc.method`, and for model calls the **GenAI
conventions**: span name `{operation} {model}` (`chat llama3.2:3b`), `gen_ai.operation.name`,
`gen_ai.provider.name`, `gen_ai.request.model`, `gen_ai.usage.input_tokens`,
`gen_ai.usage.output_tokens`. The GenAI conventions also define attributes for the prompt and
completion text, which Enclave deliberately does not set (section 7).

### 2.4 Prometheus: pull, time series, and four metric types

Prometheus **pulls**: every `scrape_interval` it GETs `/metrics` from each target, a plain-text
page of `name{label="value"} number` lines. Each distinct combination of name and labels is one
**time series**, stored in Prometheus's own TSDB (two-hour blocks in memory, then compacted to
disk). Pulling means Prometheus knows when a target is down (`up == 0`) and the service needs
no idea where metrics go.

| Type | What it is | Example here | Query it with |
|---|---|---|---|
| Counter | only goes up (resets to 0 on restart) | `gateway_model_calls_total` | `rate(x[5m])`: per-second increase, restart-safe |
| Gauge | goes up and down | `outbox_jobs_pending` | the value itself, `max_over_time` |
| Histogram | counts of observations per bucket (`le` = "less or equal") plus sum and count | `rag_answer_duration_seconds` | `histogram_quantile(0.95, sum by (le) (rate(x_bucket[5m])))` |
| Summary | quantiles computed in the process | not used | cannot be aggregated across processes, which is why histograms are preferred |

A histogram's quantile is an estimate: Prometheus assumes observations spread evenly inside a
bucket, so bucket boundaries should sit around the values you care about (Enclave's answer
buckets go 1, 2, 5, 10, 20, 30, 60 s because answers take seconds).

**Cardinality** is the number of series. Every label value multiplies it: a `workspace_id`
label would create series per tenant forever, and Prometheus memory grows with series. Labels
must be small, bounded sets (route patterns, aliases, outcomes). Per-tenant numbers belong in a
database (`llm_usage`).

### 2.5 What to measure: RED and USE

- **RED** for request-driven services: **R**ate (requests per second), **E**rrors (share that
  fail), **D**uration (latency distribution). Enclave's `http_server_requests_total{route,code}`
  and `http_server_request_duration_seconds{route}` give all three for every HTTP service.
- **USE** for resources and queues: **U**tilization, **S**aturation (work waiting), **E**rrors.
  The outbox and ingestion gauges are saturation: how much waits and how old the oldest is.

### 2.6 Alerts

A rule is a PromQL expression plus `for:` (how long it must hold). While the condition holds
but `for` has not passed, the alert is *pending*; then *firing*. `for` stops a single slow
request or a deploy from paging anyone. Good alerts are on **symptoms users feel** (errors,
latency, a backlog that keeps documents unsearchable) rather than causes (CPU), and each says
what to do (`description` links the runbook). Prometheus only evaluates; **Alertmanager**
groups, silences and delivers (email, Slack, PagerDuty).

### 2.7 Jaeger and Grafana

Jaeger v2 is built on the OpenTelemetry collector itself: it receives OTLP, stores spans
(memory locally; Elasticsearch, Cassandra or ClickHouse in production) and indexes them by
service, operation, tags and duration. Grafana stores no data: each panel is a query against a
data source, run when the panel refreshes. Provisioning (YAML and JSON files read at startup)
makes data sources and dashboards code.

## 3. How Enclave uses it

- Go: [`internal/platform/telemetry`](../../../internal/platform/telemetry) (`SetupTracing`,
  `HTTPTracing`, `TracedTransport`/`ExternalTransport`, `HTTPMetrics`, `ServeMetrics`,
  `LogHandler`); gRPC client spans in `api/internal/ragclient`; job spans and queue gauges in
  `internal/platform/outbox`; model-call spans and metrics in `gateway/internal/llm`.
- Python: `rag/src/rag/infra/telemetry.py` and `agent/src/agent/infra/telemetry.py`; the gRPC
  server interceptor; `retrieve`/`generate` spans; worker spans from the stream's
  `traceparent`; agent run and step spans.
- Dashboard rows (`observability/grafana/dashboards/enclave-overview.json`): services (RED),
  questions and answers, models, background work, agent, and safety / caches / cost control.
  The last row answers "are the protections doing anything?": a cache hit ratio is
  `rate(hits) / rate(all)` over 15 minutes (a ratio of rates, never of raw counters, which
  reset on restart); failed logins need no new metric, they are
  `http_server_requests_total{route="POST /v1/auth/login", code=~"401|429"}`.
- Stack: [`observability/`](../../../observability) (collector, Prometheus, alerts, Grafana
  provisioning), started by `make observability`.
- Data: `outbox_jobs.trace_parent`, the `traceparent` field of `rag:ingest` entries
  ([database.md](../../database.md)).
- Flows: [64](../../flows/operations.md#64-a-question-as-one-trace),
  [65](../../flows/operations.md#65-metrics-scrape-and-alerts). Decision:
  [ADR 0011](../../adr/0011-observability.md).

## 4. Other features

- **Exemplars**: a histogram bucket can carry the trace ID of one observation, so a point on a
  latency graph links to an example trace. Useful once latency graphs exist in production.
- **Span links**: relate a span to spans of other traces (a batch job that processes 100
  messages links to each producer). Enclave uses plain parent/child because each job has one
  cause.
- **Baggage**: key-values propagated with the trace (`tenant=...`) for every downstream service
  to read. Powerful and dangerous: it travels in headers, so nothing sensitive goes there.
- **Service performance monitoring** (Jaeger SPM, Grafana's service graph): RED metrics
  computed from spans by the collector, no code needed.
- **Recording rules**: precompute expensive queries (`job:http_errors:ratio5m`) so dashboards
  and alerts read one series.
- **Logs over OTLP into Loki**, with `trace_id` as a link from log to trace.
- **Continuous profiling** (Pyroscope, OTel profiles): which functions use the CPU, per trace.

## 5. Alternatives

| Need | Chosen | Alternatives | Why |
|---|---|---|---|
| Trace backend | Jaeger | Grafana Tempo, Zipkin, a vendor (Honeycomb, Datadog) | One container with its own UI; Tempo is cheaper at scale (object storage, no index) and the likely production choice |
| Metrics | Prometheus client libraries | OTel metrics SDK over OTLP, StatsD, VictoriaMetrics | Simplest, pull gives `up` for free; OTel metrics would unify the SDK |
| Long-term metrics | none (7 days locally) | Thanos, Mimir, VictoriaMetrics, Amazon Managed Prometheus | Needed once metrics must outlive one Prometheus |
| Dashboards | Grafana | Kibana, vendor UIs | The common choice, reads every backend |
| Instrumentation | manual + library instrumentation | zero-code agents (`opentelemetry-instrument`, eBPF) | Explicit spans name the business steps (`retrieve`, `generate`), which auto-instrumentation cannot know |

## 6. Operating it

```bash
make observability                                  # start the stack
curl -s localhost:9101/metrics | grep outbox_        # what Prometheus sees from the API
curl -s localhost:9090/api/v1/targets | jq '.data.activeTargets[] | {job: .labels.job, health}'
curl -s 'localhost:9090/api/v1/query?query=sum by (outcome) (rag_answers_total)' | jq .data.result
curl -s 'localhost:16686/api/traces?service=api&limit=5' | jq '.data[].spans | length'
docker-compose logs otel-collector                  # export errors show here
```

In Jaeger, search service `api`, operation `POST /v1/workspaces/{workspaceID}/conversations/
{conversationID}/messages`, and open a trace: the gap between `retrieve` and its children is
time spent outside instrumented calls (the Postgres access check).

## 7. Pitfalls

- **Content in telemetry.** URL query strings, request bodies, prompts and completions end up
  in spans easily (some instrumentations record them by default). Telemetry is usually
  readable by more people than the data it describes. Enclave records none and scrubs URLs in
  the collector.
- **Instrumentation that silently does nothing.** openai 3 and the MCP client moved to
  `httpx2`; the httpx instrumentation patched nothing, and RAG → gateway became two separate
  traces. Check traces end to end after upgrading HTTP libraries; Enclave now injects the
  header itself.
- **Copied requests in middleware.** Go's `r.WithContext` returns a new request; the mux
  records the matched pattern on the one it receives. Middleware that needs the pattern must
  sit inside every copy (Enclave puts tracing inside `RequestID` and metrics next to the mux).
- **Unbounded labels**: IDs, raw paths or error messages as label values.
- **Averages** hide the slow tail; use quantiles from histograms. And never average quantiles
  across instances; aggregate buckets, then take the quantile.
- **Counters across restarts**: always `rate()`/`increase()`, never the raw value.
- **Clock skew** between hosts makes child spans look like they start before their parent.
- **Propagating to third parties** leaks your request graph; Enclave sends no trace headers to
  external providers.

## 8. Questions to test yourself

1. A request goes Core API → RAG (gRPC) → gateway (HTTP). Name the carrier at each hop and what
   happens to the trace if one hop does not propagate.
2. Why does the outbox store `trace_parent` in the row instead of the worker starting a new
   trace? What would a span link be better for?
3. Why is `rag_answers_total` a counter and `outbox_jobs_pending` a gauge read on scrape?
4. Your p95 latency panel averages the p95 of three API instances. What is wrong, and what is
   the right query?
5. Someone proposes a `workspace_id` label on `gateway_model_calls_total` to show cost per
   tenant. What happens to Prometheus, and where does that number belong instead?
6. Head sampling at 10% loses most error traces. What does tail sampling do differently, and
   where does it run?
7. An alert fires every time a deploy restarts the API. Which two fields of the rule do you
   change?
