# Platform flows (Core API process)

How the Core API process starts, stops and handles every request before a use case runs.
Index of all flows: [README.md](README.md). Code layout: [ADR 0001](../adr/0001-go-code-structure.md).

- [1. Core API startup and shutdown](#1-core-api-startup-and-shutdown)
- [2. Request pipeline](#2-request-pipeline)
- [3. Web UI and unknown routes](#3-web-ui-and-unknown-routes)
- [4. Health check and RAG ping](#4-health-check-and-rag-ping)

---

### 1. Core API startup and shutdown

`api/cmd/api/main.go` (`run`). Configuration is validated before anything starts; every
resource is closed in reverse order on shutdown. A second signal kills the process at once.

```mermaid
sequenceDiagram
    autonumber
    participant OS as OS / ECS
    participant Main as main / run
    participant Deps as Postgres, Redis, storage, RAG client
    participant BG as Outbox worker + upload sweep
    participant HTTP as HTTP server

    Main->>Main: config.Load() — report every invalid setting at once
    alt invalid config
        Main-->>OS: log error, exit 1
    end
    Main->>Deps: connect Postgres, ping Redis, HEAD bucket, create gRPC client (lazy)
    Main->>Main: build services (identity, workspace, document, chat), routes()
    Main->>Main: signal.NotifyContext(SIGINT, SIGTERM)
    Main->>BG: start outbox worker (flow 27) and 10-minute sweep ticker (flow 26) with ctx
    Main->>HTTP: ListenAndServe (goroutine), then wait for error or ctx.Done
    OS->>Main: SIGTERM / Ctrl+C
    Main->>Main: stop() — a second signal now kills immediately
    Main->>HTTP: Shutdown — stop accepting, wait for in-flight requests (≤ API_SHUTDOWN_TIMEOUT)
    Main->>BG: cancel ctx, wait — a running job finishes first
    Main->>Deps: close RAG client, Redis, Postgres pool
    Main-->>OS: exit 0
```

### 2. Request pipeline

`api/cmd/api/routes.go` (`routes`), `internal/platform/httpserver/middleware.go`. Every request
goes through the same three middleware before routing. The Core API puts `TrustedProxies` in
front of them, which only acts behind a configured proxy (flow 76). The gateway (`gateway/cmd/gateway/routes.go`)
uses the same chain.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant RID as RequestID
    participant LOG as AccessLog
    participant REC as Recover
    participant MUX as ServeMux
    participant H as Handler

    C->>RID: request (optional X-Request-ID)
    RID->>RID: keep a safe incoming ID, otherwise generate one
    RID->>LOG: ctx carries request_id
    LOG->>LOG: start timer, wrap ResponseWriter to record the status
    LOG->>REC: request
    REC->>MUX: request (defer recover)
    MUX->>H: route by method + path (Go 1.22 patterns: 404 or 405 if nothing matches)
    alt handler panics
        H--xREC: panic
        REC->>REC: log panic with stack trace
        REC-->>LOG: 500 {"error": {"code": "internal_error"}}
    else normal
        H-->>LOG: response
    end
    LOG->>LOG: log method, path (never the query), status, bytes, duration_ms, request_id
    LOG-->>C: response + X-Request-ID header
```

### 3. Web UI and unknown routes

`web/web.go` (`Handler`), `api/cmd/api/routes.go`. The UI is embedded in the API binary, so the
UI and the API share one origin and the cookies need no CORS.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant MUX as ServeMux
    participant WEB as web.Handler
    participant API as /v1 handlers

    B->>MUX: GET /, /app.js, /style.css ...
    MUX->>WEB: catch-all pattern "/"
    alt method other than GET or HEAD
        WEB-->>B: 405 + Allow: GET, HEAD
    else
        WEB->>WEB: set CSP (self + storage origin for uploads), nosniff, no-referrer, no-cache
        WEB-->>B: file from the embedded static/ directory
    end
    B->>MUX: GET /v1/does-not-exist
    MUX->>API: pattern "/v1/" (more specific than "/")
    API-->>B: 404 {"error": {"code": "not_found"}} — JSON, never the HTML UI
```

### 4. Health check and RAG ping

`api/internal/diagnostics`, `api/internal/ragclient`, `rag/src/rag/transport/grpc_server.py`
(`Ping`). `/healthz` is for load balancers and must stay cheap. The ping route exists only with
`API_ENABLE_DEBUG_ROUTES=true` and is what `make smoke` calls.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client / load balancer
    participant API as Core API
    participant RAG as RAG service (Python)

    C->>API: GET /healthz
    API-->>C: 200 {"status": "ok"} — no dependency is touched
    C->>API: GET /v1/debug/rag-ping
    API->>API: ctx with a 2 s deadline
    API->>RAG: gRPC RagService.Ping(message) — deadline travels with the call
    alt RAG answers
        RAG-->>API: PingResponse{message, service}
        API-->>C: 200 {"service": "rag", "message": "..."}
    else unreachable or too slow
        RAG--xAPI: Unavailable / DeadlineExceeded
        API->>API: log the real error with request_id
        API-->>C: 502 {"error": {"code": "rag_unavailable"}}
    end
```

### 76. HTTPS through Caddy

`https/Caddyfile`, `internal/platform/httpserver/proxy.go` (`TrustedProxies`),
[ADR 0018](../adr/0018-local-https.md). Started with `make https`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant C as Caddy (:8443, :9443)
    participant API as Core API (:8080)
    participant S as Object storage (:9000)

    Note over C: First start: create a local root CA, issue a certificate for localhost
    B->>C: TLS handshake for localhost:8443
    C-->>B: certificate signed by Caddy's local root (trusted after make https-trust)
    B->>C: POST /v1/auth/login
    C->>API: same request + X-Forwarded-For: browser address (as Caddy saw it)
    API->>API: TrustedProxies: peer 127.0.0.1 is in API_TRUSTED_PROXIES,<br/>so RemoteAddr = right-most untrusted X-Forwarded-For entry
    API->>API: login limits count that client (flow 6)
    API-->>C: 200 + Set-Cookie ... Secure (API_SECURE_COOKIES=true)
    C-->>B: response
    B->>C: PUT https://localhost:9443/bucket/key?X-Amz-Signature=... (presigned)
    C->>S: same request, Host: localhost:9443 unchanged
    S->>S: check the signature over method, path, query and Host
    S-->>B: 200 (through Caddy)
    alt a client sends X-Forwarded-For straight to :8080
        API->>API: peer not trusted, the header is ignored
    end
```

