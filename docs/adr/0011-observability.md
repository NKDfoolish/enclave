# ADR 0011: Traces with OpenTelemetry to Jaeger, metrics with Prometheus, dashboards in Grafana

- Status: accepted
- Date: 2026-12-06

## Context

Until now each process logged on its own, and the request ID (`X-Request-ID`, stored in
`llm_usage.request_id`) was the only thread between them. Finding why one answer was slow
meant reading four logs and lining up timestamps. Nothing counted anything: a stuck outbox
queue, a dead-lettered document or a provider failing one call in five were noticed only when
someone complained. The plan's Part 8 asks for OpenTelemetry traces, Prometheus metrics and
Grafana; the parts that need no cloud are done now.

## Decision

**Traces: OpenTelemetry in every service, exported over OTLP to a collector, stored in Jaeger.**

- Go uses the OpenTelemetry SDK (`internal/platform/telemetry`), Python the OpenTelemetry SDK
  (`infra/telemetry.py` in `rag/` and `agent/`). Context travels in the W3C `traceparent`:
  HTTP headers (otelhttp in Go; set by hand in Python, because openai 3 and the MCP client use
  `httpx2`, which the httpx instrumentation does not patch), gRPC metadata (otelgrpc /
  `opentelemetry-instrumentation-grpc`), the outbox row (`outbox_jobs.trace_parent`) and the
  Redis Stream entry (`traceparent` field). An upload and the indexing it causes, or a question
  and every model call behind it, are therefore one trace.
- Spans are named after the route pattern or operation, never a raw path, and hold no content.
  Model calls follow the GenAI semantic conventions (`chat llama3.2:3b`, `gen_ai.usage.*`).
  The collector deletes `url.query` and query strings in `url.full` as a second line of defence.
- External providers get client spans on our side but no trace headers
  (`telemetry.ExternalTransport`).
- Without `OTEL_EXPORTER_OTLP_ENDPOINT`, nothing is exported; the propagator still passes the
  trace on. `make` sets it to the local collector.

**Metrics: Prometheus client libraries, a separate `/metrics` listener per process, scraped by
Prometheus.** Ports 9101–9106 on 127.0.0.1, apart from the API ports, so metrics are never
public. Every HTTP service has RED metrics per route pattern; each service adds its own
(gateway calls, tokens, cost, first token; answers by outcome; document syncs; agent runs and
steps). Queue gauges are read from Postgres and Redis **on scrape**, so they are right with any
number of processes. Labels are bounded sets (routes, aliases, providers, outcomes); never a
workspace, user or document ID.

**Alerts: Prometheus rules** (`observability/alerts.yaml`) for dead jobs, an old outbox job, an
ingestion backlog, dead letters, the 5xx rate, slow answers, a failing provider and a target
that is down. Locally they only show in Prometheus and Grafana; a deployment adds Alertmanager.

**Grafana** is provisioned from files (data sources, one overview dashboard), so `make
observability` gives the same screens to everyone.

Alternatives considered:

- **Tempo instead of Jaeger.** Same OTLP input, cheaper storage at scale (object storage, no
  index), and native Grafana correlation. Jaeger is one container with its own search UI, enough
  locally; swapping is a change in `otel-collector.yaml` only, since services talk to the
  collector, never to the backend.
- **OpenTelemetry metrics instead of the Prometheus clients.** One SDK for both signals, pushed
  over OTLP. The Prometheus clients are simpler to read, need no collector for metrics, and the
  pull model makes "is it up?" a metric (`up`) for free. Moving later is mechanical.
- **Logs into Loki as well.** Useful, but logs already carry `trace_id`, so a trace leads to its
  log lines with one search; a log store waits for deployment.
- **A managed vendor (Datadog, Honeycomb, Grafana Cloud).** Costs money and sends telemetry off
  the machine; OTLP keeps that option open.

## Consequences

- One question is one trace across five processes: the slow step is visible at a glance.
- The outbox table gains a column (migration 00009); stream entries gain an optional field.
  Older entries without it are handled as before.
- Every process has a second port. Their exposure must be decided at deployment (private
  network only).
- Python's metrics use `prometheus_client`'s default registry (the library's convention); Go
  uses an explicit registry built in `cmd/`.
- Sampling is "always" (`OTEL_TRACES_SAMPLER` changes it). At production volume, parent-based
  ratio sampling or tail sampling in the collector would be needed.
- Flows: [64](../flows/operations.md#64-a-question-as-one-trace),
  [65](../flows/operations.md#65-metrics-scrape-and-alerts).
