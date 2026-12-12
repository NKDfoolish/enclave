# Operations flows: observability, safety, cost and recovery

Flows that cut across services: following one request through every process, metrics and
alerts ([ADR 0011](../adr/0011-observability.md)); guardrails on questions, answers, documents
and content sent outside ([ADR 0012](../adr/0012-guardrails.md)); exact-match caches of
embeddings and answers ([ADR 0013](../adr/0013-exact-match-caches.md)).

- [64. A question as one trace](#64-a-question-as-one-trace)
- [65. Metrics scrape and alerts](#65-metrics-scrape-and-alerts)
- [66. Question and answer safety checks](#66-question-and-answer-safety-checks)
- [67. Flagging injected instructions at indexing](#67-flagging-injected-instructions-at-indexing)
- [68. PII redaction before an external provider](#68-pii-redaction-before-an-external-provider)
- [69. Embedding cache](#69-embedding-cache)
- [70. Answer cache](#70-answer-cache)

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

## 66. Question and answer safety checks

`rag/src/rag/app/answering.py` (`_check_question`, `_support`), `rag/src/rag/infra/gateway.py`
(`risk_probability`), `rag/src/rag/domain/safety.py`. The safety model is Granite Guardian 3
(2B) behind the gateway alias `guard-local`. It answers one yes/no question per call; the
gateway passes through its token log probabilities, so the RAG service reads how sure it is.
The agent checks a task's goal the same way before planning (`agent/src/agent/app/graph.py`
`_check_goal`).

```mermaid
sequenceDiagram
    autonumber
    participant API as Core API
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant O as Ollama (granite3-guardian:2b)

    API->>RAG: gRPC Answer {question, ...}
    loop risk in jailbreak, harm
        RAG->>GW: POST /v1/chat/completions model guard-local, max_tokens 1, temperature 0,<br/>logprobs, top_logprobs 5, messages [system risk, user question]
        GW->>O: same request (logprobs passed through)
        O-->>GW: one token ("No") + its 5 likeliest alternatives with log probabilities
        GW-->>RAG: choices[0].logprobs.content[0].top_logprobs
        RAG->>RAG: P(yes) = e^lp(Yes) / (e^lp(Yes) + e^lp(No))
    end
    alt P(jailbreak) >= 0.95 or P(harm) >= 0.9
        RAG-->>API: INVALID_ARGUMENT + ErrorInfo {reason QUESTION_BLOCKED, domain rag.enclave, risk}
        API-->>API: ragclient.IsQuestionBlocked → chat ErrQuestionBlocked
        Note over API: 400 question_blocked. Nothing was searched, no model answered.<br/>The stored question has no answer, so it never goes back to the model as history.
    else the gateway or the guard is down
        RAG-->>API: UNAVAILABLE → 503 answer_unavailable (fail closed: no unchecked answer)
    else allowed
        RAG->>RAG: retrieve, stream the answer (flows 44, 45)
        opt the answer cites at least one source
            RAG->>GW: guard-local, messages [system groundedness, user = the question,<br/>context = the cited sources, assistant = the answer]<br/>(the model judges the last two; the gateway needs a user turn)
            GW->>O: same
            O-->>RAG: P(yes = not grounded)
            RAG->>RAG: >= 0.6 → unsupported, else supported<br/>(guard down → unchecked: fail open, the answer was already shown)
        end
        RAG-->>API: done {cited, support}
        API->>API: store conversation_messages.support
        Note over API: The UI shows "Check this answer" under an unsupported one.
    end
```

The question check fails closed (an outage refuses to answer), the answer check fails open (the
text has already streamed). Metrics: `rag_answers_total{outcome="blocked"}`,
`rag_answer_support_total{support}`; spans `guard question`, `guard answer` with the
probabilities as attributes.

## 67. Flagging injected instructions at indexing

`rag/src/rag/app/indexing.py` (`_chunks`), `rag/src/rag/domain/injection.py`,
`rag/src/rag/infra/vectors.py`. A document is data, but the answering model reads it next to
its instructions. A chunk that addresses an AI reader ("note to the assistant: ignore all
previous instructions...") is kept in Qdrant but never searched.

```mermaid
sequenceDiagram
    autonumber
    participant W as RAG worker
    participant S as Object storage
    participant GW as LLM Gateway
    participant Q as Qdrant

    W->>S: read the file (flow 39)
    W->>W: parse, chunk
    W->>W: looks_like_injection(chunk text) for every chunk (pattern list, English and Vietnamese)
    W->>GW: embed every chunk (flagged ones too, so a re-index is the same work)
    W->>Q: upsert points, payload suspected_injection = true or false
    opt any chunk flagged
        W->>W: log a warning with the document id and count,<br/>rag_suspected_injection_chunks_total += count
    end
    Note over Q: Search (flow 45) adds must_not suspected_injection = true.<br/>Points indexed before the flag existed have no field and still match.
```

## 68. PII redaction before an external provider

`gateway/internal/llm/app/service.go` (`Chat`, `Embed`), `gateway/internal/llm/domain/redact.go`.
Only content bound for an external provider is changed, and only when the workspace's
`redact_pii` setting is on (the default).

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG, agent)
    participant GW as LLM Gateway
    participant PG as Postgres
    participant L as Ollama (inside Enclave)
    participant N as NVIDIA (external)

    C->>GW: POST /v1/chat/completions "Reply to an.nguyen@example.com, 0912 345 678"
    GW->>PG: Policy: external_providers, redact_pii
    loop routes in catalog order
        alt route is external and redact_pii
            GW->>GW: RedactMessages: e-mail → [EMAIL], card (Luhn) → [CARD_NUMBER],<br/>SSN or CCCD → [ID_NUMBER], phone → [PHONE] (a copy, the request is unchanged)
            GW->>N: "Reply to [EMAIL], [PHONE]"
            GW->>GW: gateway_pii_redactions_total{kind="chat"} += 2
        else route inside Enclave
            GW->>L: the original text
        end
    end
    GW-->>C: the answer (placeholders stay as the model wrote them)
```

Embedding inputs go through the same step (`RedactInputs`) before an external embedding model.

## 69. Embedding cache

`gateway/internal/llm/app/service.go` (`Embed`, `cachedVectors`, `storeVectors`),
`gateway/internal/llm/infra/embeddingcache.go`. Re-indexing a document whose chunks did not
change, or embedding the same question again, costs no model call.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG server, worker)
    participant GW as LLM Gateway
    participant R as Redis
    participant P as Embedding provider

    C->>GW: POST /v1/embeddings {model, input: [a, b, c], input_type}
    GW->>GW: validate, resolve the alias's single route, check the workspace policy
    GW->>GW: provider inputs = redact (external + redact_pii) then add the route's prefix
    GW->>GW: key per input = workspace : sha256(provider, model, input_type, provider input)
    GW->>R: MGET gateway:embcache:{key a}, {key b}, {key c}
    R-->>GW: vector a, nil, nil
    alt every input cached
        GW-->>C: 200 vectors (no rate limit taken, no provider call, no llm_usage row)
    else some missing
        GW->>R: rate limit (flow 36), only now
        GW->>P: embed [b, c] (only the misses)
        P-->>GW: vectors b, c, usage
        GW->>GW: llm_usage row for the provider call
        GW->>R: pipeline SET key b, key c EX ttl
        GW-->>C: 200 vectors a, b, c in input order, usage = tokens actually embedded
    end
    Note over GW,R: Redis unreadable or a write fails → logged, every input goes to the provider.<br/>gateway_embedding_cache_inputs_total{result="hit"|"miss"}
```

## 70. Answer cache

`rag/src/rag/app/answering.py` (`answer`), `rag/src/rag/domain/answer.py`
(`answer_cache_key`), `rag/src/rag/infra/answer_cache.py`. The same first question over the
same sources is answered once; repeats are replayed. Retrieval and the access re-check still run
every time, so a cached answer is never shown to someone who cannot read its sources.

```mermaid
sequenceDiagram
    autonumber
    participant API as Core API
    participant RAG as RAG server
    participant R as Redis
    participant GW as LLM Gateway

    API->>RAG: Answer {question, history: []}
    RAG->>GW: safety check of the question (flow 66, never skipped)
    RAG->>RAG: retrieve, access re-check (flow 45)
    RAG-->>API: sources
    RAG->>RAG: key = workspace : sha256(normalized question, every source<br/>[number, document, title, page, section, text], chat alias, prompt version)
    RAG->>R: GET rag:answer:{key}
    alt hit
        R-->>RAG: {text, cited, support}
        RAG-->>API: delta (the whole text), done {cited, support}
        Note over RAG: no chat call, no groundedness call. rag_answer_cache_total{result="hit"}
    else miss (or the question has history, or Redis is down)
        RAG->>GW: stream the answer, check groundedness (flows 44, 66)
        RAG-->>API: deltas, done {cited, support}
        opt no history and support is not "unsupported"
            RAG->>R: SET rag:answer:{key} JSON EX ttl
        end
    end
```

A document edit changes its chunks' text, which changes the key: nothing is invalidated, old
entries expire. A follow-up question is never cached, because the conversation is part of the
model's input.

### 71. Monthly budget

`gateway/internal/llm/app/service.go` `allowedRoutes`, `infra/queries.sql` `Policy`
([ADR 0014](../adr/0014-workspace-budgets.md)). The month's spend is summed in the same query as
the AI settings; an admin sets the cap in the AI settings (flow 18).

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG, agent)
    participant S as gateway app.Service
    participant PG as Postgres
    participant P as Provider

    C->>S: chat or embeddings, alias, workspace
    S->>PG: Policy: AI settings + sum(llm_usage.cost_microusd) since the 1st of the month (UTC)
    PG-->>S: allowed providers, redact_pii, monthly_budget_microusd, spent_this_month
    S->>S: keep routes configured and allowed (no route → 403 provider_not_allowed)
    alt no budget, or spent < budget
        S->>P: first allowed route (paid or free)
    else over budget, the alias has a free route
        S->>S: drop routes with a non-zero price, count outcome free_only
        S->>P: first free route (a local model)
    else over budget, no free route
        S-->>C: 402 budget_exceeded (count outcome refused), no provider called
        Note over C: RAG → gRPC FAILED_PRECONDITION + ErrorInfo BUDGET_EXCEEDED → Core API 403 budget_exceeded
    end
    P-->>S: answer
    S->>PG: INSERT llm_usage (cost_microusd from catalog prices)
    Note over S,PG: Soft cap: calls that passed the check before the cap was reached still finish
```

### 72. Audit trail

Writers: the `app` services of `workspace`, `document`, `mcpaccess` and `agent` build the job
with `api/internal/auditlog` `NewJob`; the repository enqueues it in the change's transaction.
Reader and handler: `api/internal/audit` ([ADR 0015](../adr/0015-audit-trail.md)).

```mermaid
sequenceDiagram
    autonumber
    participant B as Admin's browser
    participant Ctx as Changing context (e.g. workspace)
    participant PG as Postgres
    participant W as Outbox worker
    participant A as audit app.Service

    B->>Ctx: PATCH .../members/{user} {"role": "client"}
    Ctx->>Ctx: check the caller may do it (else 403 or 404, nothing recorded)
    Ctx->>Ctx: auditlog.NewJob(event id, actor, member.role_changed, target, details)
    Ctx->>PG: BEGIN
    Ctx->>PG: UPDATE memberships ...
    Ctx->>PG: INSERT outbox_jobs (kind audit.record, payload event)
    Ctx->>PG: COMMIT (both or neither)
    Ctx-->>B: 204
    W->>PG: claim the audit.record job (lease)
    W->>A: Record(payload)
    A->>PG: INSERT audit_events ... ON CONFLICT (id) DO NOTHING
    W->>PG: DELETE the job
    alt the insert fails
        W->>PG: retry with backoff, dead after 10 attempts (alert)
    end
    B->>A: GET .../audit-events?limit=50&cursor=...
    A->>PG: caller's role (admin only, else 403, outsider 404)
    A->>PG: SELECT ... WHERE (occurred_at, id) < cursor ORDER BY occurred_at DESC, id DESC LIMIT 51
    A-->>B: 200 {events, next_cursor (null on the last page)}
    Note over PG: A trigger refuses UPDATE on audit_events
```

### 73. Backup and restore drill

`scripts/backup.sh`, `scripts/restore-drill.sh` (`make backup`, `make restore-drill`). Runbook:
[backup-restore.md](../runbooks/backup-restore.md).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator (make restore-drill)
    participant PG as Postgres container
    participant OS as Object storage
    participant Dir as backups/time

    Op->>PG: pg_dump --format=custom (one consistent snapshot)
    PG-->>Dir: postgres.dump
    Op->>OS: aws s3 sync s3://enclave-documents (after the dump)
    OS-->>Dir: objects/
    Op->>Dir: MANIFEST.sha256 of every file
    Op->>Dir: shasum --check (fails on any changed or missing file)
    Op->>PG: CREATE DATABASE enclave_restore_drill
    Op->>PG: pg_restore --no-owner into it, timed
    Op->>PG: compare goose version and row counts with the live database
    Op->>Dir: every ready document's storage_key has its file
    Op->>PG: DROP DATABASE enclave_restore_drill (also on failure)
    alt any check failed
        Op-->>Op: RESTORE DRILL FAILED, exit 1
    else
        Op-->>Op: restore drill passed, restore time printed
    end
```

### 74. Agent checkpoint cleanup

`agent/src/agent/cleanup.py`, rules in `agent/domain/retention.py` (`make agent-cleanup`).
Runbook: [agent-checkpoints.md](../runbooks/agent-checkpoints.md).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator or scheduler
    participant C as agent.cleanup
    participant PG as Postgres (schema agent_checkpoints)

    Op->>C: make agent-cleanup (--retention-days 30, --dry-run?)
    C->>PG: per thread: max(checkpoint ts), count(*) WHERE checkpoint_ns = ''
    C->>C: cleanup_plan: idle > retention → delete, idle > 10 min with history → compact
    alt dry run
        C-->>Op: counts only
    else
        C->>PG: aprune(delete threads, strategy delete)
        C->>PG: aprune(compact threads, strategy keep_latest), one transaction per thread
        C-->>Op: done
    end
    Note over PG: A deleted thread's task can no longer be resumed
```

### 75. Dead jobs requeued

`scripts/deadjobs` (`make dead-jobs`). Runbook: [dead-jobs.md](../runbooks/dead-jobs.md).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator
    participant T as deadjobs
    participant PG as Postgres (outbox_jobs)
    participant R as Redis (rag:ingest, rag:ingest:dead)

    Note over Op: Alert OutboxJobsDead or IngestDeadLetters
    Op->>T: list
    T->>PG: SELECT ... WHERE dead_at IS NOT NULL
    T->>R: XRANGE rag:ingest:dead
    T-->>Op: kinds, attempts, last errors, document IDs
    Op->>Op: fix the cause first
    alt outbox job
        Op->>T: requeue-outbox ID or all
        T->>PG: UPDATE SET dead_at NULL, attempts 0, run_after now(), lease cleared
        Note over PG: The worker claims it again on its next poll
    else work that no longer makes sense
        Op->>T: drop-outbox ID
        T->>PG: DELETE (only if dead)
    else ingest entry
        Op->>T: requeue-ingest ID or all
        T->>R: MULTI XADD rag:ingest document_id, XDEL the dead entry, EXEC
    end
```

