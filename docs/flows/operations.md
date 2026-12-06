# Operations flows: observability, safety, cost and recovery

Flows that cut across services: following one request through every process, metrics and
alerts. Decisions: [ADR 0011](../adr/0011-observability.md).

- [64. A question as one trace](#64-a-question-as-one-trace)
- [65. Metrics scrape and alerts](#65-metrics-scrape-and-alerts)

## 64. A question as one trace

Every process continues the trace it receives and passes it on, so Jaeger shows one tree per
request. The `traceparent` header (`00-<32 hex trace id>-<16 hex parent span id>-01`) travels in
HTTP headers, gRPC metadata, the outbox row and the Redis Stream entry. Spans leave each process
in batches over OTLP to the collector, which strips query strings and forwards them to Jaeger.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant O as Ollama
    participant C as OTel collector
    participant J as Jaeger

    B->>API: POST .../conversations/{id}/messages
    API->>API: otelhttp starts span "POST .../messages" (new trace)
    API->>RAG: gRPC Answer, metadata traceparent (otelgrpc client span)
    RAG->>RAG: interceptor continues the trace, span "RagService/Answer"
    RAG->>RAG: span "retrieve"
    RAG->>GW: POST /v1/embeddings, header traceparent (set by infra/gateway.py)
    GW->>GW: span "POST /v1/embeddings", child span "embeddings nomic-embed-text"
    GW->>O: POST (client span, traceparent sent: Ollama is inside Enclave)
    RAG->>RAG: Qdrant search (httpx client span "POST localhost:6333")
    RAG->>RAG: span "generate"
    RAG->>GW: POST /v1/chat/completions, header traceparent
    GW->>GW: span "chat llama3.2:3b" with gen_ai.usage.* and enclave.cost_microusd
    GW->>O: stream
    Note over B,O: the answer streams back through every hop
    API->>C: spans in a batch (OTLP gRPC :4317)
    RAG->>C: spans in a batch
    GW->>C: spans in a batch
    C->>C: memory_limiter, transform/scrub (drop url.query), batch
    C->>J: OTLP
    Note over J: http://localhost:16686, service "api", one trace with every span
```

The same thread runs through background work: an upload's request span stores its
`traceparent` in `outbox_jobs.trace_parent` (flow 27); the job runs in a child span
`outbox document.sync_search_index`, which writes `traceparent` into the `rag:ingest` entry; the
ingestion worker starts `rag ingest` as its child (flow 38). Agent runs are children of the
request that started or resumed them, with one span per step (`agent step search`, ...).

Log lines carry the same `trace_id` (Go: `telemetry.LogHandler`; Python: a logging filter), so a
trace leads to its log lines and back.

## 65. Metrics scrape and alerts

Prometheus pulls; nothing pushes. A gauge about a shared queue is computed when scraped, from
the store itself, so it is the same whichever process answers.

```mermaid
sequenceDiagram
    autonumber
    participant P as Prometheus
    participant API as Core API :9101
    participant PG as Postgres
    participant W as RAG worker :9105
    participant R as Redis
    participant G as Grafana

    loop every 10 s, each of :9101 to :9106
        P->>API: GET /metrics
        API->>PG: SELECT kind, pending, dead, oldest FROM outbox_jobs GROUP BY kind
        API-->>P: counters, histograms, outbox_jobs_pending/dead, outbox_oldest_pending_seconds
        P->>W: GET /metrics
        W->>R: XINFO GROUPS rag:ingest, XLEN rag:ingest:dead
        W-->>P: rag_document_syncs_total, rag_ingest_waiting/pending/dead_letters
    end
    P->>P: evaluate alerts.yaml every 10 s
    alt a rule holds for its "for" duration (e.g. outbox_jobs_dead > 0 for 1m)
        P->>P: alert pending, then firing (shown at :9090/alerts)
    end
    G->>P: PromQL for each dashboard panel (rate, histogram_quantile)
    Note over G: http://localhost:3000, dashboard "Enclave overview"
```

A target that cannot be scraped gets `up == 0`, which is itself an alert (`ServiceDown`).
