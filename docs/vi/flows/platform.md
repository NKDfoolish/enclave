# Các luồng Platform (tiến trình Core API)

Cách tiến trình Core API khởi động, tắt và xử lý mọi request trước khi một use case được thực thi.
Danh mục tất cả các luồng: [README.md](README.md). Cấu trúc mã nguồn: [ADR 0001](../adr/0001-go-code-structure.md).

- [1. Khởi động và tắt Core API](#1-khởi-động-và-tắt-core-api)
- [2. Request pipeline](#2-request-pipeline)
- [3. Web UI và các route không xác định](#3-web-ui-và-các-route-không-xác-định)
- [4. Health check và RAG ping](#4-health-check-và-rag-ping)

---

### 1. Khởi động và tắt Core API

`api/cmd/api/main.go` (`run`). Cấu hình được kiểm tra hợp lệ trước khi bất kỳ thành phần nào khởi chạy; mọi tài nguyên đều được đóng theo thứ tự ngược lại khi tắt. Tín hiệu thứ hai sẽ dừng tiến trình ngay lập tức.

```mermaid
sequenceDiagram
    autonumber
    participant OS as OS / ECS
    participant Main as main / run
    participant Deps as Postgres, Redis, storage, RAG client
    participant BG as Outbox worker + upload sweep
    participant HTTP as HTTP server

    Main->>Main: config.Load() — báo cáo tất cả cấu hình không hợp lệ cùng lúc
    alt cấu hình không hợp lệ
        Main-->>OS: ghi log lỗi, exit 1
    end
    Main->>Deps: kết nối Postgres, ping Redis, HEAD bucket, tạo gRPC client (lazy)
    Main->>Main: khởi tạo các service (identity, workspace, document, chat), routes()
    Main->>Main: signal.NotifyContext(SIGINT, SIGTERM)
    Main->>BG: chạy outbox worker (luồng 27) và ticker dọn upload mỗi 10 phút (luồng 26) với ctx
    Main->>HTTP: ListenAndServe (goroutine), sau đó chờ lỗi hoặc ctx.Done
    OS->>Main: SIGTERM / Ctrl+C
    Main->>Main: stop() — tín hiệu thứ hai lúc này sẽ dừng tiến trình ngay lập tức
    Main->>HTTP: Shutdown — ngừng nhận kết nối mới, chờ các request đang chạy hoàn tất (≤ API_SHUTDOWN_TIMEOUT)
    Main->>BG: huỷ ctx, chờ dừng — job đang chạy sẽ hoàn thành trước
    Main->>Deps: đóng RAG client, Redis, Postgres pool
    Main-->>OS: exit 0
```

### 2. Request pipeline

`api/cmd/api/routes.go` (`routes`), `internal/platform/httpserver/middleware.go`. Mọi request đều đi qua cùng một chuỗi ba middleware trước khi định tuyến. Gateway (`gateway/cmd/gateway/routes.go`) cũng sử dụng đúng chuỗi này.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client
    participant RID as RequestID
    participant LOG as AccessLog
    participant REC as Recover
    participant MUX as ServeMux
    participant H as Handler

    C->>RID: request (tuỳ chọn header X-Request-ID)
    RID->>RID: giữ lại ID hợp lệ từ request đến, nếu không thì tạo mới
    RID->>LOG: ctx mang theo request_id
    LOG->>LOG: bắt đầu bấm giờ, bọc ResponseWriter để ghi nhận status code
    LOG->>REC: request
    REC->>MUX: request (defer recover)
    MUX->>H: định tuyến theo method + path (pattern Go 1.22: trả 404 hoặc 405 nếu không khớp)
    alt handler bị panic
        H--xREC: panic
        REC->>REC: ghi log panic kèm stack trace
        REC-->>LOG: 500 {"error": {"code": "internal_error"}}
    else bình thường
        H-->>LOG: response
    end
    LOG->>LOG: ghi log method, path (không bao giờ log query), status, bytes, duration_ms, request_id
    LOG-->>C: response + header X-Request-ID
```

### 3. Web UI và các route không xác định

`web/web.go` (`Handler`), `api/cmd/api/routes.go`. UI được nhúng trực tiếp vào binary của API, nhờ đó UI và API dùng chung một origin nên cookie không cần CORS.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant MUX as ServeMux
    participant WEB as web.Handler
    participant API as /v1 handlers

    B->>MUX: GET /, /app.js, /style.css ...
    MUX->>WEB: pattern catch-all "/"
    alt method khác GET hoặc HEAD
        WEB-->>B: 405 + Allow: GET, HEAD
    else
        WEB->>WEB: đặt CSP (self + origin của storage cho upload), nosniff, no-referrer, no-cache
        WEB-->>B: tệp từ thư mục static/ đã nhúng
    end
    B->>MUX: GET /v1/does-not-exist
    MUX->>API: pattern "/v1/" (cụ thể hơn "/")
    API-->>B: 404 {"error": {"code": "not_found"}} — luôn là JSON, không bao giờ trả HTML UI
```

### 4. Health check và RAG ping

`api/internal/diagnostics`, `api/internal/ragclient`, `rag/src/rag/transport/grpc_server.py`
(`Ping`). `/healthz` dành cho load balancer nên phải luôn nhẹ và nhanh. Route ping chỉ tồn tại khi bật `API_ENABLE_DEBUG_ROUTES=true` và được `make smoke` gọi tới.

```mermaid
sequenceDiagram
    autonumber
    participant C as Client / load balancer
    participant API as Core API
    participant RAG as RAG service (Python)

    C->>API: GET /healthz
    API-->>C: 200 {"status": "ok"} — không đụng tới bất kỳ dependency nào
    C->>API: GET /v1/debug/rag-ping
    API->>API: tạo ctx với deadline 2 giây
    API->>RAG: gRPC RagService.Ping(message) — deadline được truyền theo lời gọi
    alt RAG phản hồi
        RAG-->>API: PingResponse{message, service}
        API-->>C: 200 {"service": "rag", "message": "..."}
    else không thể kết nối hoặc quá chậm
        RAG--xAPI: Unavailable / DeadlineExceeded
        API->>API: ghi log lỗi thực tế kèm request_id
        API-->>C: 502 {"error": {"code": "rag_unavailable"}}
    end
```
