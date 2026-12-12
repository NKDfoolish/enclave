# Các luồng LLM Gateway

Gateway là một Go service tách biệt (`gateway/`) cung cấp API theo định dạng OpenAI. Các internal service (RAG server và worker, script eval) gọi gateway bằng service token và workspace ID; gateway không bao giờ tiếp xúc trực tiếp với browser hay user cookie. Các alias và route được nạp từ `gateway/catalog.json`. Các quyết định kiến trúc: [ADR 0004](../adr/0004-llm-gateway.md). Các bảng dữ liệu: [llm_usage](../database.md#llm_usage), [workspace_ai_settings](../database.md#workspace_ai_settings); Redis key [`gateway:ratelimit:*`](../database.md#redis). Mục lục toàn bộ các luồng: [README.md](README.md).

- [28. Khởi động Gateway](#28-khởi-động-gateway)
- [29. Chat completion dạng stream](#29-chat-completion-dạng-stream)
- [30. Chat completion không stream](#30-chat-completion-không-stream)
- [31. Fallback trước khi có output](#31-fallback-trước-khi-có-output)
- [32. Lỗi sau khi output đã bắt đầu](#32-lỗi-sau-khi-output-đã-bắt-đầu)
- [33. Caller hủy request](#33-caller-hủy-request)
- [34. Embeddings](#34-embeddings)
- [35. Liệt kê các model](#35-liệt-kê-các-model)
- [36. Rate limit](#36-rate-limit)

---

### 28. Khởi động Gateway

`gateway/cmd/gateway/main.go`, `gateway/internal/config`. File catalog định nghĩa tên các provider và alias; provider nào không được cấu hình API key sẽ bị vô hiệu hóa và các route của nó sẽ bị bỏ qua. Provider có `base_url_env` (các server tự triển khai `vllm-chat` và `vllm-embed`, luồng 48) sẽ lấy địa chỉ từ biến môi trường đó khi được đặt, nhờ vậy một file catalog duy nhất dùng được cho cả laptop, máy chủ GPU và AWS. Route và middleware: `gateway/cmd/gateway/routes.go` (cùng chuỗi middleware như luồng 2, `/healthz`, trả về JSON 404 cho các route còn lại).

```mermaid
sequenceDiagram
    autonumber
    participant Main as main / run
    participant Cfg as config
    participant Deps as Postgres, Redis
    participant HTTP as HTTP server

    Main->>Cfg: Load() — các biến môi trường, service token (name=token, mỗi token ≥ 16 ký tự)
    Main->>Cfg: LoadCatalog(gateway/catalog.json) — trường lạ, provider không tồn tại, hoặc fallback cho embedding đều báo lỗi
    alt config hoặc catalog không hợp lệ
        Main-->>Main: log toàn bộ các vấn đề, thoát với exit 1
    end
    Main->>Deps: kết nối Postgres, ping Redis
    loop từng provider trong catalog
        alt api_key_env có khai báo nhưng giá trị rỗng
            Main->>Main: log "provider disabled", bỏ qua provider này
        else kind openai (Ollama, vLLM, NVIDIA, OpenAI)
            Main->>Main: base URL = env[base_url_env] nếu có đặt, ngược lại dùng base_url
            Main->>Main: openai adapter: chat + embeddings
        else kind anthropic
            Main->>Main: anthropic adapter (SDK chính thức, tắt env defaults, 0 retry): chỉ chat
        end
    end
    Main->>HTTP: phục vụ request cho tới khi nhận SIGTERM, sau đó graceful shutdown
```

### 29. Chat completion dạng stream

`gateway/internal/llm/transport/http.go`, `app/service.go`, `infra/openai`. Luồng thành công (happy path). Trước khi gọi bất kỳ provider nào, request được kiểm tra tính hợp lệ, phân giải alias, lọc route theo AI settings của workspace và lấy 1 token từ bucket của workspace.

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
    T->>T: service token hợp lệ? (so sánh constant-time) sai thì 401 — workspace header có phải UUID? sai thì 400
    T->>S: Chat(call, request, sseOutput)
    S->>S: kiểm tra messages, max_tokens — alias "chat-fast" có tồn tại? không thì 404
    S->>PG: workspace có tồn tại? (không thì 404 workspace_not_found) và các external provider nó cho phép (workspace_ai_settings)
    S->>S: giữ lại các route có provider đã được cấu hình và được phép dùng (provider local luôn được phép)
    alt không còn route nào
        S-->>T: 403 provider_not_allowed — workspace không cho phép bất kỳ provider nào cho alias này
    end
    S->>R: chạy token bucket script: nạp lại token, lấy 1 token (atomic, luồng 36)
    alt bucket rỗng
        S-->>T: RateLimitError → 429 + Retry-After
    end
    S->>P: POST /v1/chat/completions stream=true, include_usage (bắt đầu first-token timer 30 giây)
    P-->>S: data: {"choices":[{"delta":{"content":"Xin"}}]}
    S->>S: nhận event đầu tiên: dừng timer — chốt sử dụng provider này
    S->>T: Begin(route) rồi Write(chunk)
    T-->>C: 200 text/event-stream, X-Enclave-Provider: ollama — data: chunk (flush ngay)
    loop mỗi chunk tiếp theo
        P-->>S: data: chunk
        S->>T: Write(chunk)
        T-->>C: data: chunk (flush ngay)
    end
    P-->>S: finish_reason, usage {prompt_tokens, completion_tokens}, [DONE]
    S->>PG: INSERT llm_usage (attempt 1, ok, tokens, cost, latency, first token)
    T-->>C: finish chunk, usage chunk (nếu được yêu cầu), data: [DONE]
```

### 30. Chat completion không stream

`transport/http.go` (`chatCompletions`, `collectOutput`). Đi qua đúng cùng một luồng `Service.Chat` như luồng 29, bao gồm cả fallback (luồng 31); chỉ khác ở cách thu thập output. Eval judge (luồng 47) sử dụng luồng này.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as transport
    participant S as app.Service
    participant P as Provider

    C->>T: POST /v1/chat/completions {model, messages, stream: false, response_format?}
    T->>T: response_format.type là text hay json_object? sai thì 400
    T->>S: Chat(call, request, collectOutput)
    S->>P: cùng bước kiểm tra, routing và streaming request như luồng 29
    loop các chunk
        P-->>S: chunk
        S->>T: Write — nối vào buffer, chưa gửi gì cho caller
    end
    alt mọi route đều thất bại, dính rate limit, hoặc vi phạm policy
        T-->>C: trả JSON error kèm status code tương ứng (502, 429, 403...) — chưa có dữ liệu nào được gửi đi
    else
        T-->>C: 200 {choices: [{message, finish_reason}], usage} + các header X-Enclave-Provider<br/>+ X-Enclave-Cost-Microusd (giá route x usage)
    end
```

`X-Enclave-Cost-Microusd` là chi phí của lời gọi tính bằng phần triệu USD (0 đối với local model), chính là giá trị được ghi vào `llm_usage.cost_microusd`. Agent (Phần 7) cộng giá trị này vào ngân sách của một task; phản hồi dạng stream không thể mang header này vì header được gửi đi trước khi biết mức usage.

### 31. Fallback trước khi có output

`app/service.go` (`Chat`, `chatAttempt`). Route kế tiếp chỉ được thử khi chưa có dữ liệu nào được gửi tới caller và lỗi là loại mà provider khác có thể tránh được: không kết nối được, timeout, 429, 5xx, cũng như 401/403/404 (API key hỏng hoặc model đã bị gỡ bỏ ở provider đó). Các lỗi 400, 413 và 422 do bản thân request nên được trả về ngay lập tức.

```mermaid
sequenceDiagram
    autonumber
    participant S as app.Service
    participant A as Route 1 (ollama)
    participant B as Route 2 (nvidia, external)
    participant PG as Postgres
    participant T as transport

    S->>A: gửi stream request (bắt đầu first-token timer)
    alt từ chối kết nối / 503 / 404 model không còn tồn tại
        A-->>S: ProviderError, có thể retry
    else không có phản hồi sau 30 giây
        S->>S: timer hủy attempt với nguyên nhân ErrFirstTokenTimeout
        S->>A: ngắt request
    end
    S->>PG: INSERT llm_usage (attempt 1, failed, error_code, 0 token — chưa sinh ra dữ liệu nào)
    Note over S,B: Route 2 chỉ nằm trong danh sách nếu workspace cho phép nvidia.
    S->>B: gửi stream request (bắt đầu first-token timer mới)
    B-->>S: chunk đầu tiên
    S->>T: Begin(route 2), Write(...)
    S->>PG: INSERT llm_usage (attempt 2, ok)
    alt mọi route đều thất bại
        S-->>T: ErrAllProvidersFailed → 502 provider_error
    end
```

### 32. Lỗi sau khi output đã bắt đầu

Caller đã nhận một phần câu trả lời cùng status 200. Nếu chuyển sang provider khác, câu trả lời sẽ bị viết lại từ đầu, vì vậy gateway báo lỗi ngay bên trong stream rồi dừng lại.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as transport (sseOutput)
    participant S as app.Service
    participant P as Provider
    participant PG as Postgres

    P-->>S: data: chunk "half an ans"
    S->>T: Write — caller nhận được chunk này
    P--xS: kết nối bị ngắt (không có finish_reason, không có [DONE]) → io.ErrUnexpectedEOF
    S->>PG: INSERT llm_usage (interrupted, số token ước tính từ lượng text đã nhận)
    S-->>T: error, began = true — không fallback
    T-->>C: data: {"error": {"code": "provider_error", ...}} — và không gửi [DONE]
```

### 33. Caller hủy request

Tín hiệu hủy (cancellation) lan truyền xuống qua context: kết nối của caller đóng lại, request context bị hủy, và request gửi tới provider (tạo bằng child context) cũng bị ngắt theo để model dừng sinh token và dừng tính phí.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as net/http + transport
    participant S as app.Service
    participant P as Provider
    participant PG as Postgres

    C->>T: gửi streaming request
    T-->>C: các chunk đầu tiên
    C--xT: đóng kết nối (user rời trang, hoặc timeout phía caller)
    T->>S: r.Context() bị hủy
    S->>P: attempt context bị hủy → HTTP request bị ngắt
    P-->>P: dừng sinh nội dung
    S->>PG: INSERT llm_usage (cancelled) — dùng một context sống lâu hơn request
    Note over T: Không ghi gì trả về: không còn ai lắng nghe.
```

### 34. Embeddings

`transport/http.go` (`embeddings`), `app/service.go` (`Embed`). Một embedding alias chỉ có duy nhất một route: vector tạo bởi hai model khác nhau không thể so sánh với nhau nên không áp dụng fallback.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG worker / server)
    participant T as transport
    participant S as app.Service
    participant P as Provider (Ollama hoặc NVIDIA)
    participant PG as Postgres

    C->>T: POST /v1/embeddings {model: "embed-local", input: [...], input_type?, encoding_format?}
    T->>S: Embed(call, request)
    S->>S: kiểm tra 1-256 input, alias là embedding alias, AI policy, rate limit
    S->>S: thêm input prefix của route (Ollama nomic: "search_query: " / "search_document: ")
    S->>P: POST /v1/embeddings (NVIDIA còn nhận thêm input_type: query | passage)
    P-->>S: các vector kèm index và usage
    S->>S: sắp xếp các vector theo index, số lượng phải khớp với số lượng input
    S->>PG: INSERT llm_usage (embedding)
    T-->>C: {data: [{index, embedding}]} — mảng float, hoặc base64 little-endian float32 (OpenAI Python client yêu cầu base64)
```

### 35. Liệt kê các model

`transport/http.go` (`models`). Liệt kê các alias trong catalog chứ không phải tên model gốc của provider: các caller chỉ bao giờ gọi theo alias, nhờ đó có thể thay đổi provider mà không cần sửa phía caller.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller
    participant T as transport

    C->>T: GET /v1/models + Authorization: Bearer service token
    T->>T: service token hợp lệ? sai thì 401
    T-->>C: 200 {object: "list", data: [{id: "chat-fast", kind: "chat", owned_by: "enclave"}, {id: "embed-local", kind: "embedding"}, ...]}
    Note over T: Không gọi database hay provider: catalog đã được nạp sẵn khi khởi động (luồng 28).
```

### 36. Rate limit

`gateway/internal/llm/infra/ratelimit.go`. Mỗi workspace có một token bucket riêng, chạy gói gọn trong một Lua script để nhiều request đồng thời đi qua nhiều instance gateway không thể cùng lấy mất token cuối cùng.

```mermaid
sequenceDiagram
    autonumber
    participant S as app.Service
    participant R as Redis (Lua script)

    S->>R: EVALSHA bucket "gateway:ratelimit:{workspace}" capacity=20 rate=1/s
    R->>R: now = TIME (đồng hồ của Redis, nhất quán giữa mọi instance gateway)
    R->>R: tokens = min(capacity, tokens + elapsed × rate)
    alt tokens ≥ 1
        R->>R: tokens -= 1, lưu lại, PEXPIRE cho tới thời điểm nạp đầy
        R-->>S: {1, 0} được phép
    else
        R-->>S: {0, số ms cho tới khi có 1 token} → 429, Retry-After
    end
    Note over S,R: Không kết nối được Redis → báo lỗi → 500. Áp dụng fail closed: không có limiter thì không gọi model.
```
