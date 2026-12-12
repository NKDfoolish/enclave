# LLM Gateway flows

The gateway is a separate Go service (`gateway/`) with an OpenAI-format API. Internal services
(the RAG server and worker, the eval script) call it with a service token and the workspace ID;
it never sees browsers or user cookies. Aliases and routes come from `gateway/catalog.json`.
Decisions: [ADR 0004](../adr/0004-llm-gateway.md). Tables: [llm_usage](../database.md#llm_usage),
[workspace_ai_settings](../database.md#workspace_ai_settings); Redis key
[`gateway:ratelimit:*`](../database.md#redis). Index of all flows: [README.md](README.md).

- [28. Gateway startup](#28-gateway-startup)
- [29. Streamed chat completion](#29-streamed-chat-completion)
- [30. Non-streamed chat completion](#30-non-streamed-chat-completion)
- [31. Fallback before output](#31-fallback-before-output)
- [32. Failure after output began](#32-failure-after-output-began)
- [33. Caller cancels](#33-caller-cancels)
- [34. Embeddings](#34-embeddings)
- [35. List models](#35-list-models)
- [36. Rate limit](#36-rate-limit)

---

### 28. Gateway startup

`gateway/cmd/gateway/main.go`, `gateway/internal/config`. The catalog file names providers and
aliases; a provider whose API key is not set is disabled and its routes are skipped. A provider
with `base_url_env` (the self-hosted `vllm-chat` and `vllm-embed`, flow 48) takes its address
from that variable when it is set, so one catalog serves the laptop, a GPU host and AWS. Routes and
middleware: `gateway/cmd/gateway/routes.go` (same chain as flow 2, `/healthz`, JSON 404 for the rest).

```mermaid
sequenceDiagram
    autonumber
    participant Main as main / run
    participant Cfg as config
    participant Deps as Postgres, Redis
    participant HTTP as HTTP server

    Main->>Cfg: Load() — env settings, service tokens (name=token, ≥ 16 chars each)
    Main->>Cfg: LoadCatalog(gateway/catalog.json) — unknown fields, unknown providers, embedding fallback are errors
    alt invalid config or catalog
        Main-->>Main: log every problem, exit 1
    end
    Main->>Deps: connect Postgres, ping Redis
    loop each provider in the catalog
        alt api_key_env set but empty
            Main->>Main: log "provider disabled", skip it
        else kind openai (Ollama, vLLM, NVIDIA, OpenAI)
            Main->>Main: base URL = env[base_url_env] if set, else base_url
            Main->>Main: openai adapter: chat + embeddings
        else kind anthropic
            Main->>Main: anthropic adapter (official SDK, env defaults off, 0 retries): chat only
        end
    end
    Main->>HTTP: serve until SIGTERM, then graceful shutdown
```

### 29. Streamed chat completion

`gateway/internal/llm/transport/http.go`, `app/service.go`, `infra/openai`. The happy path.
Before any provider is called, the request is checked, the alias resolved, routes filtered by
the workspace's AI settings, and one token taken from the workspace's bucket.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG)
    participant T as transport
    participant S as app.Service
    participant PG as Postgres
    participant R as Redis
    participant P as Provider (Ollama)

    C->>T: POST /v1/chat/completions {model: "chat-fast", stream: true, messages}<br/>Authorization: Bearer token, X-Enclave-Workspace-ID
    T->>T: service token valid? (constant-time) else 401 — workspace header a UUID? else 400
    T->>S: Chat(call, request, sseOutput)
    S->>S: validate messages, max_tokens — alias "chat-fast" known? else 404
    S->>PG: workspace exists? (else 404 workspace_not_found) external providers it allows (workspace_ai_settings)
    S->>S: keep routes whose provider is configured and allowed (local ones always are)
    alt no route left
        S-->>T: 403 provider_not_allowed — the workspace allows no provider for this alias
    end
    S->>R: token bucket script: refill, take 1 (atomic, flow 36)
    alt bucket empty
        S-->>T: RateLimitError → 429 + Retry-After
    end
    S->>P: POST /v1/chat/completions stream=true, include_usage (first-token timer 30 s starts)
    P-->>S: data: {"choices":[{"delta":{"content":"Xin"}}]}
    S->>S: first event: stop the timer — committed to this provider
    S->>T: Begin(route) then Write(chunk)
    T-->>C: 200 text/event-stream, X-Enclave-Provider: ollama — data: chunk (flushed)
    loop every further chunk
        P-->>S: data: chunk
        S->>T: Write(chunk)
        T-->>C: data: chunk (flushed)
    end
    P-->>S: finish_reason, usage {prompt_tokens, completion_tokens}, [DONE]
    S->>PG: INSERT llm_usage (attempt 1, ok, tokens, cost, latency, first token)
    T-->>C: finish chunk, usage chunk (if asked), data: [DONE]
```

### 30. Non-streamed chat completion

`transport/http.go` (`chatCompletions`, `collectOutput`). The same `Service.Chat` path as flow
29, including fallback (flow 31); only the output differs. The eval judge (flow 47) uses it.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as transport
    participant S as app.Service
    participant P as Provider

    C->>T: POST /v1/chat/completions {model, messages, stream: false, response_format?}
    T->>T: response_format.type text or json_object? else 400
    T->>S: Chat(call, request, collectOutput)
    S->>P: same checks, routing and streaming request as flow 29
    loop chunks
        P-->>S: chunk
        S->>T: Write — appended to a buffer, nothing sent yet
    end
    alt every route failed, rate limited, policy
        T-->>C: JSON error with its status (502, 429, 403...) — nothing had been sent
    else
        T-->>C: 200 {choices: [{message, finish_reason}], usage} + X-Enclave-Provider headers<br/>+ X-Enclave-Cost-Microusd (route price x usage)
    end
```

`X-Enclave-Cost-Microusd` is what the call cost in millionths of a US dollar (0 for local
models), the same value written to `llm_usage.cost_microusd`. The agent (Part 7) adds it to a
task's budget; a streamed response cannot carry it, because headers are sent before the usage is
known.

### 31. Fallback before output

`app/service.go` (`Chat`, `chatAttempt`). The next route is tried only while nothing has reached
the caller and the error is one another provider could avoid: no connection, a timeout, 429,
5xx, and also 401/403/404 (a bad key or a retired model at that provider). 400, 413 and 422 blame
the request itself and are returned at once.

```mermaid
sequenceDiagram
    autonumber
    participant S as app.Service
    participant A as Route 1 (ollama)
    participant B as Route 2 (nvidia, external)
    participant PG as Postgres
    participant T as transport

    S->>A: stream request (first-token timer starts)
    alt connection refused / 503 / 404 model gone
        A-->>S: ProviderError, retryable
    else nothing for 30 s
        S->>S: timer cancels the attempt with cause ErrFirstTokenTimeout
        S->>A: request aborted
    end
    S->>PG: INSERT llm_usage (attempt 1, failed, error_code, 0 tokens — nothing was produced)
    Note over S,B: Route 2 is only in the list if the workspace allows nvidia.
    S->>B: stream request (new first-token timer)
    B-->>S: first chunk
    S->>T: Begin(route 2), Write(...)
    S->>PG: INSERT llm_usage (attempt 2, ok)
    alt every route failed
        S-->>T: ErrAllProvidersFailed → 502 provider_error
    end
```

### 32. Failure after output began

The caller already has part of the answer and a 200 status. Another provider would start the
answer over, so the gateway reports the failure inside the stream and stops.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as transport (sseOutput)
    participant S as app.Service
    participant P as Provider
    participant PG as Postgres

    P-->>S: data: chunk "half an ans"
    S->>T: Write — caller receives it
    P--xS: connection drops (no finish_reason, no [DONE]) → io.ErrUnexpectedEOF
    S->>PG: INSERT llm_usage (interrupted, tokens estimated from the text seen)
    S-->>T: error, began = true — no fallback
    T-->>C: data: {"error": {"code": "provider_error", ...}} — and no [DONE]
```

### 33. Caller cancels

Cancellation travels down the context: the caller's connection closes, the request context is
cancelled, and the provider request (made with a child context) is aborted, so the model stops
generating and billing.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as net/http + transport
    participant S as app.Service
    participant P as Provider
    participant PG as Postgres

    C->>T: streaming request
    T-->>C: first chunks
    C--xT: closes the connection (user left, timeout on the caller's side)
    T->>S: r.Context() cancelled
    S->>P: attempt context cancelled → HTTP request aborted
    P-->>P: stops generating
    S->>PG: INSERT llm_usage (cancelled) — with a context that outlives the request
    Note over T: Nothing is written back: nobody is listening.
```

### 34. Embeddings

`transport/http.go` (`embeddings`), `app/service.go` (`Embed`). An embedding alias has exactly
one route: vectors from two models are not comparable, so there is no fallback.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG worker / server)
    participant T as transport
    participant S as app.Service
    participant P as Provider (Ollama or NVIDIA)
    participant PG as Postgres

    C->>T: POST /v1/embeddings {model: "embed-local", input: [...], input_type?, encoding_format?}
    T->>S: Embed(call, request)
    S->>S: 1-256 inputs, alias is an embedding alias, AI policy, rate limit
    S->>S: add the route's input prefix (Ollama nomic: "search_query: " / "search_document: ")
    S->>P: POST /v1/embeddings (NVIDIA also gets input_type: query | passage)
    P-->>S: vectors with index, usage
    S->>S: order vectors by index, their count must equal the input count
    S->>PG: INSERT llm_usage (embedding)
    T-->>C: {data: [{index, embedding}]} — floats, or base64 little-endian float32 (OpenAI's Python client asks for base64)
```

### 35. List models

`transport/http.go` (`models`). Lists the catalog's aliases, not provider models: callers only
ever name aliases, so providers can change without touching them.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as transport

    C->>T: GET /v1/models + Authorization: Bearer service token
    T->>T: service token valid? else 401
    T-->>C: 200 {object: "list", data: [{id: "chat-fast", kind: "chat", owned_by: "enclave"}, {id: "embed-local", kind: "embedding"}, ...]}
    Note over T: No database or provider call: the catalog was loaded at startup (flow 28).
```

### 36. Rate limit

`gateway/internal/llm/infra/ratelimit.go`. A token bucket per workspace, run as one Lua script
so concurrent requests through several gateway instances cannot both take the last token.

```mermaid
sequenceDiagram
    autonumber
    participant S as app.Service
    participant R as Redis (Lua script)

    S->>R: EVALSHA bucket "gateway:ratelimit:{workspace}" capacity=20 rate=1/s
    R->>R: now = TIME (Redis clock, same for every gateway instance)
    R->>R: tokens = min(capacity, tokens + elapsed × rate)
    alt tokens ≥ 1
        R->>R: tokens -= 1, save, PEXPIRE until a full refill
        R-->>S: {1, 0} allowed
    else
        R-->>S: {0, ms until one token} → 429, Retry-After
    end
    Note over S,R: Redis unreachable → error → 500. Fail closed: no limiter, no model calls.
```
