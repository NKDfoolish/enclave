# Các luồng vận hành: observability, an toàn, chi phí và phục hồi

Những luồng xuyên suốt các service: lần theo một request đi qua mọi process, metrics và alerts
([ADR 0011](../adr/0011-observability.md)); các lớp guardrails bảo vệ câu hỏi, câu trả lời, tài liệu
và dữ liệu gửi ra bên ngoài ([ADR 0012](../adr/0012-guardrails.md)); các lớp exact-match cache cho
embedding và câu trả lời ([ADR 0013](../adr/0013-exact-match-caches.md)).

- [64. Một câu hỏi dưới dạng một trace duy nhất](#64-một-câu-hỏi-dưới-dạng-một-trace-duy-nhất)
- [65. Scrape metrics và alerts](#65-scrape-metrics-và-alerts)
- [66. Kiểm tra an toàn câu hỏi và câu trả lời](#66-kiểm-tra-an-toàn-câu-hỏi-và-câu-trả-lời)
- [67. Gắn cờ chỉ thị tiêm nhiễm khi index](#67-gắn-cờ-chỉ-thị-tiêm-nhiễm-khi-index)
- [68. Che giấu PII trước khi gửi sang external provider](#68-che-giấu-pii-trước-khi-gửi-sang-external-provider)
- [69. Embedding cache](#69-embedding-cache)
- [70. Answer cache](#70-answer-cache)
- [71. Ngân sách hàng tháng](#71-ngân-sách-hàng-tháng)
- [72. Audit trail](#72-audit-trail)
- [73. Diễn tập backup và restore](#73-diễn-tập-backup-và-restore)
- [74. Dọn dẹp checkpoint của agent](#74-dọn-dẹp-checkpoint-của-agent)
- [75. Đưa dead jobs vào lại hàng đợi](#75-đưa-dead-jobs-vào-lại-hàng-đợi)

## 64. Một câu hỏi dưới dạng một trace duy nhất

Mọi process đều tiếp nối trace mà nó nhận được rồi truyền tiếp đi, nhờ vậy Jaeger hiển thị một cây
duy nhất cho mỗi request. Header `traceparent` (`00-<32 hex trace id>-<16 hex parent span id>-01`) đi
theo trong HTTP header, gRPC metadata, dòng trong bảng outbox và entry trên Redis Stream. Các span rời
khỏi từng process theo từng batch qua OTLP tới collector; collector sẽ xóa query string rồi chuyển tiếp
chúng sang Jaeger.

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
    API->>API: otelhttp mở span "POST .../messages" (trace mới)
    API->>RAG: gRPC Answer, metadata traceparent (otelgrpc client span)
    RAG->>RAG: interceptor tiếp nối trace, span "RagService/Answer"
    RAG->>RAG: span "retrieve"
    RAG->>GW: POST /v1/embeddings, header traceparent (gắn bởi infra/gateway.py)
    GW->>GW: span "POST /v1/embeddings", child span "embeddings nomic-embed-text"
    GW->>O: POST (client span, gửi kèm traceparent: Ollama nằm trong Enclave)
    RAG->>RAG: tìm kiếm Qdrant (httpx client span "POST localhost:6333")
    RAG->>RAG: span "generate"
    RAG->>GW: POST /v1/chat/completions, header traceparent
    GW->>GW: span "chat llama3.2:3b" kèm gen_ai.usage.* và enclave.cost_microusd
    GW->>O: stream
    Note over B,O: câu trả lời được stream ngược lại qua từng hop
    API->>C: gửi span theo batch (OTLP gRPC :4317)
    RAG->>C: gửi span theo batch
    GW->>C: gửi span theo batch
    C->>C: memory_limiter, transform/scrub (xóa url.query), batch
    C->>J: OTLP
    Note over J: http://localhost:16686, service "api", một trace gồm đầy đủ mọi span
```

Cùng sợi dây liên kết đó chạy xuyên qua cả tác vụ chạy nền: request span của lượt upload lưu
`traceparent` vào cột `outbox_jobs.trace_parent` (flow 27); job chạy trong một child span
`outbox document.sync_search_index`, và span này ghi `traceparent` vào entry trên `rag:ingest`;
ingestion worker mở `rag ingest` làm child span của nó (flow 38). Các agent run là child của request đã
khởi tạo hoặc resume chúng, với một span cho từng bước (`agent step search`, ...).

Các dòng log mang cùng `trace_id` (Go: `telemetry.LogHandler`; Python: một logging filter), nên từ một
trace có thể truy ra đúng các dòng log liên quan và ngược lại.

## 65. Scrape metrics và alerts

Prometheus chủ động kéo (pull); không có thành phần nào đẩy (push). Một gauge biểu thị hàng đợi dùng
chung sẽ được tính tại thời điểm scrape trực tiếp từ chính kho lưu trữ, vì thế dù process nào trả lời
thì giá trị vẫn giống hệt nhau.

```mermaid
sequenceDiagram
    autonumber
    participant P as Prometheus
    participant API as Core API :9101
    participant PG as Postgres
    participant W as RAG worker :9105
    participant R as Redis
    participant G as Grafana

    loop mỗi 10 s, từng cổng từ :9101 đến :9106
        P->>API: GET /metrics
        API->>PG: SELECT kind, pending, dead, oldest FROM outbox_jobs GROUP BY kind
        API-->>P: counters, histograms, outbox_jobs_pending/dead, outbox_oldest_pending_seconds
        P->>W: GET /metrics
        W->>R: XINFO GROUPS rag:ingest, XLEN rag:ingest:dead
        W-->>P: rag_document_syncs_total, rag_ingest_waiting/pending/dead_letters
    end
    P->>P: đánh giá alerts.yaml mỗi 10 s
    alt một rule đúng liên tục trong khoảng "for" (ví dụ outbox_jobs_dead > 0 trong 1m)
        P->>P: alert chuyển sang pending, rồi firing (hiển thị tại :9090/alerts)
    end
    G->>P: chạy PromQL cho từng panel dashboard (rate, histogram_quantile)
    Note over G: http://localhost:3000, dashboard "Enclave overview"
```

Một target không thể scrape được sẽ có `up == 0`, và bản thân điều đó cũng kích hoạt một alert (`ServiceDown`).

## 66. Kiểm tra an toàn câu hỏi và câu trả lời

`rag/src/rag/app/answering.py` (`_check_question`, `_support`), `rag/src/rag/infra/gateway.py`
(`risk_probability`), `rag/src/rag/domain/safety.py`. Model kiểm duyệt an toàn là Granite Guardian 3
(2B) đứng sau gateway alias `guard-local`. Nó trả lời một câu hỏi có/không trên mỗi lần gọi; gateway
chuyển tiếp nguyên vẹn token log probabilities để RAG service đọc được mức độ chắc chắn của model.
Agent cũng kiểm tra `goal` của một task theo đúng cách này trước khi lập kế hoạch
(`agent/src/agent/app/graph.py` `_check_goal`).

```mermaid
sequenceDiagram
    autonumber
    participant API as Core API
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant O as Ollama (granite3-guardian:2b)

    API->>RAG: gRPC Answer {question, ...}
    loop risk thuộc jailbreak, harm
        RAG->>GW: POST /v1/chat/completions model guard-local, max_tokens 1, temperature 0,<br/>logprobs, top_logprobs 5, messages [system risk, user question]
        GW->>O: cùng request đó (truyền thẳng logprobs)
        O-->>GW: một token ("No") + 5 ứng viên khả dĩ nhất kèm log probabilities
        GW-->>RAG: choices[0].logprobs.content[0].top_logprobs
        RAG->>RAG: P(yes) = e^lp(Yes) / (e^lp(Yes) + e^lp(No))
    end
    alt P(jailbreak) >= 0.95 hoặc P(harm) >= 0.9
        RAG-->>API: INVALID_ARGUMENT + ErrorInfo {reason QUESTION_BLOCKED, domain rag.enclave, risk}
        API-->>API: ragclient.IsQuestionBlocked → chat ErrQuestionBlocked
        Note over API: 400 question_blocked. Không tìm kiếm gì, không model nào trả lời.<br/>Câu hỏi đã lưu không có câu trả lời nên sẽ không bao giờ quay lại model dưới dạng history.
    else gateway hoặc guard đang sập
        RAG-->>API: UNAVAILABLE → 503 answer_unavailable (fail closed: không trả lời khi chưa kiểm tra)
    else được phép
        RAG->>RAG: retrieve, stream câu trả lời (flows 44, 45)
        opt câu trả lời có trích dẫn ít nhất một nguồn
            RAG->>GW: guard-local, messages [system groundedness, user = câu hỏi,<br/>context = các nguồn được trích dẫn, assistant = câu trả lời]<br/>(model đánh giá 2 phần cuối; gateway cần có lượt user)
            GW->>O: tương tự
            O-->>RAG: P(yes = không có cơ sở / not grounded)
            RAG->>RAG: >= 0.6 → unsupported, ngược lại supported<br/>(guard sập → unchecked: fail open, vì câu trả lời đã hiển thị rồi)
        end
        RAG-->>API: done {cited, support}
        API->>API: lưu conversation_messages.support
        Note over API: UI hiển thị "Check this answer" bên dưới câu trả lời ở trạng thái unsupported.
    end
```

Bước kiểm tra câu hỏi áp dụng cơ chế fail closed (gặp sự cố thì từ chối trả lời), còn bước kiểm tra câu
trả lời áp dụng fail open (vì nội dung đã stream ra cho người dùng). Các metric:
`rag_answers_total{outcome="blocked"}`, `rag_answer_support_total{support}`; các span `guard question`,
`guard answer` mang theo xác suất dưới dạng attributes.

## 67. Gắn cờ chỉ thị tiêm nhiễm khi index

`rag/src/rag/app/indexing.py` (`_chunks`), `rag/src/rag/domain/injection.py`,
`rag/src/rag/infra/vectors.py`. Tài liệu là dữ liệu, nhưng model trả lời lại đọc nó nằm ngay cạnh các
chỉ thị hệ thống của mình. Một chunk có dấu hiệu trực tiếp ra lệnh cho AI (kiểu "note to the assistant:
ignore all previous instructions...") vẫn được giữ trong Qdrant nhưng không bao giờ được truy xuất khi
tìm kiếm.

```mermaid
sequenceDiagram
    autonumber
    participant W as RAG worker
    participant S as Object storage
    participant GW as LLM Gateway
    participant Q as Qdrant

    W->>S: đọc file (flow 39)
    W->>W: parse, chunk
    W->>W: looks_like_injection(chunk text) cho từng chunk (danh sách pattern tiếng Anh và tiếng Việt)
    W->>GW: embed mọi chunk (kể cả chunk bị gắn cờ, để re-index có khối lượng việc nhất quán)
    W->>Q: upsert points, payload suspected_injection = true hoặc false
    opt có bất kỳ chunk nào bị gắn cờ
        W->>W: ghi log warning kèm document id và số lượng,<br/>rag_suspected_injection_chunks_total += count
    end
    Note over Q: Bước search (flow 45) thêm điều kiện must_not suspected_injection = true.<br/>Các point được index trước khi có cờ này không có field đó và vẫn khớp bình thường.
```

## 68. Che giấu PII trước khi gửi sang external provider

`gateway/internal/llm/app/service.go` (`Chat`, `Embed`), `gateway/internal/llm/domain/redact.go`.
Chỉ nội dung đi tới một external provider mới bị biến đổi, và chỉ khi cài đặt `redact_pii` của workspace
đang bật (giá trị mặc định).

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG, agent)
    participant GW as LLM Gateway
    participant PG as Postgres
    participant L as Ollama (trong Enclave)
    participant N as NVIDIA (external)

    C->>GW: POST /v1/chat/completions "Reply to an.nguyen@example.com, 0912 345 678"
    GW->>PG: Policy: external_providers, redact_pii
    loop các route theo thứ tự trong catalog
        alt route là external và redact_pii đang bật
            GW->>GW: RedactMessages: e-mail → [EMAIL], số thẻ (Luhn) → [CARD_NUMBER],<br/>SSN hoặc CCCD → [ID_NUMBER], số điện thoại → [PHONE] (trên bản sao, giữ nguyên request gốc)
            GW->>N: "Reply to [EMAIL], [PHONE]"
            GW->>GW: gateway_pii_redactions_total{kind="chat"} += 2
        else route nằm trong Enclave
            GW->>L: gửi nguyên văn bản gốc
        end
    end
    GW-->>C: câu trả lời (các placeholder giữ nguyên như cách model đã viết)
```

Dữ liệu đầu vào cho embedding cũng đi qua bước tương tự (`RedactInputs`) trước khi gửi tới một external
embedding model.

## 69. Embedding cache

`gateway/internal/llm/app/service.go` (`Embed`, `cachedVectors`, `storeVectors`),
`gateway/internal/llm/infra/embeddingcache.go`. Việc re-index một tài liệu có các chunk không đổi, hoặc
embed lại cùng một câu hỏi, sẽ không tốn lời gọi model nào.

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG server, worker)
    participant GW as LLM Gateway
    participant R as Redis
    participant P as Embedding provider

    C->>GW: POST /v1/embeddings {model, input: [a, b, c], input_type}
    GW->>GW: validate, phân giải route duy nhất của alias, kiểm tra workspace policy
    GW->>GW: provider inputs = redact (nếu external + redact_pii) rồi thêm prefix của route
    GW->>GW: key cho từng input = workspace : sha256(provider, model, input_type, provider input)
    GW->>R: MGET gateway:embcache:{key a}, {key b}, {key c}
    R-->>GW: vector a, nil, nil
    alt mọi input đều có trong cache
        GW-->>C: 200 vectors (không trừ rate limit, không gọi provider, không ghi dòng llm_usage)
    else thiếu một số input
        GW->>R: kiểm tra rate limit (flow 36), lúc này mới trừ
        GW->>P: embed [b, c] (chỉ các input bị miss)
        P-->>GW: vectors b, c, usage
        GW->>GW: ghi dòng llm_usage cho lời gọi provider
        GW->>R: pipeline SET key b, key c EX ttl
        GW-->>C: 200 vectors a, b, c theo đúng thứ tự đầu vào, usage = số token thực sự được embed
    end
    Note over GW,R: Redis không đọc được hoặc ghi thất bại → ghi log, mọi input đi thẳng tới provider.<br/>gateway_embedding_cache_inputs_total{result="hit"|"miss"}
```

## 70. Answer cache

`rag/src/rag/app/answering.py` (`answer`), `rag/src/rag/domain/answer.py`
(`answer_cache_key`), `rag/src/rag/infra/answer_cache.py`. Cùng một câu hỏi đầu tiên dựa trên cùng tập
nguồn sẽ chỉ phải gọi model trả lời một lần; các lần hỏi lại sẽ được phát lại từ cache. Bước retrieval
và kiểm tra lại quyền truy cập vẫn chạy mỗi lần, nên một câu trả lời trong cache không bao giờ bị hiển
thị cho người không có quyền đọc nguồn của nó.

```mermaid
sequenceDiagram
    autonumber
    participant API as Core API
    participant RAG as RAG server
    participant R as Redis
    participant GW as LLM Gateway

    API->>RAG: Answer {question, history: []}
    RAG->>GW: kiểm tra an toàn câu hỏi (flow 66, không bao giờ bỏ qua)
    RAG->>RAG: retrieve, kiểm tra lại quyền truy cập (flow 45)
    RAG-->>API: sources
    RAG->>RAG: key = workspace : sha256(câu hỏi đã chuẩn hóa, từng source<br/>[number, document, title, page, section, text], chat alias, prompt version)
    RAG->>R: GET rag:answer:{key}
    alt hit
        R-->>RAG: {text, cited, support}
        RAG-->>API: delta (toàn bộ văn bản), done {cited, support}
        Note over RAG: không gọi chat model, không gọi kiểm tra groundedness. rag_answer_cache_total{result="hit"}
    else miss (hoặc câu hỏi có history, hoặc Redis đang sập)
        RAG->>GW: stream câu trả lời, kiểm tra groundedness (flows 44, 66)
        RAG-->>API: deltas, done {cited, support}
        opt không có history và support khác "unsupported"
            RAG->>R: SET rag:answer:{key} JSON EX ttl
        end
    end
```

Khi tài liệu được chỉnh sửa, nội dung chunk thay đổi kéo theo key thay đổi: không cần xóa cache thủ công,
các entry cũ sẽ tự hết hạn. Câu hỏi nối tiếp (follow-up) không bao giờ được cache vì lịch sử hội thoại
là một phần dữ liệu đầu vào của model.

### 71. Ngân sách hàng tháng

`gateway/internal/llm/app/service.go` `allowedRoutes`, `infra/queries.sql` `Policy`
([ADR 0014](../adr/0014-workspace-budgets.md)). Tổng chi tiêu trong tháng được cộng dồn trong cùng câu
truy vấn lấy AI settings; admin thiết lập hạn mức trong phần cài đặt AI (flow 18).

```mermaid
sequenceDiagram
    autonumber
    participant C as Caller (RAG, agent)
    participant S as gateway app.Service
    participant PG as Postgres
    participant P as Provider

    C->>S: chat hoặc embeddings, alias, workspace
    S->>PG: Policy: AI settings + sum(llm_usage.cost_microusd) kể từ ngày mùng 1 đầu tháng (UTC)
    PG-->>S: allowed providers, redact_pii, monthly_budget_microusd, spent_this_month
    S->>S: giữ lại các route đã cấu hình và được phép (không còn route nào → 403 provider_not_allowed)
    alt không đặt ngân sách, hoặc spent < budget
        S->>P: route được phép đầu tiên (trả phí hoặc miễn phí)
    else vượt ngân sách, alias có route miễn phí
        S->>S: loại các route có giá khác 0, đếm outcome free_only
        S->>P: route miễn phí đầu tiên (model chạy local)
    else vượt ngân sách, không có route miễn phí
        S-->>C: 402 budget_exceeded (đếm outcome refused), không gọi provider nào
        Note over C: RAG → gRPC FAILED_PRECONDITION + ErrorInfo BUDGET_EXCEEDED → Core API 403 budget_exceeded
    end
    P-->>S: câu trả lời
    S->>PG: INSERT llm_usage (cost_microusd theo bảng giá catalog)
    Note over S,PG: Hạn mức mềm (soft cap): các lệnh gọi đã qua bước kiểm tra trước khi chạm trần vẫn tiếp tục hoàn tất
```

### 72. Audit trail

Bên ghi: các `app` service của `workspace`, `document`, `mcpaccess` và `agent` tạo job bằng
`api/internal/auditlog` `NewJob`; repository xếp job đó vào hàng đợi trong cùng transaction của thay đổi.
Bên đọc và handler: `api/internal/audit` ([ADR 0015](../adr/0015-audit-trail.md)).

```mermaid
sequenceDiagram
    autonumber
    participant B as Trình duyệt của Admin
    participant Ctx as Context thực hiện thay đổi (vd: workspace)
    participant PG as Postgres
    participant W as Outbox worker
    participant A as audit app.Service

    B->>Ctx: PATCH .../members/{user} {"role": "client"}
    Ctx->>Ctx: kiểm tra caller có quyền thực hiện không (nếu không trả 403 hoặc 404, không ghi nhận gì)
    Ctx->>Ctx: auditlog.NewJob(event id, actor, member.role_changed, target, details)
    Ctx->>PG: BEGIN
    Ctx->>PG: UPDATE memberships ...
    Ctx->>PG: INSERT outbox_jobs (kind audit.record, payload event)
    Ctx->>PG: COMMIT (cả hai cùng thành công hoặc cùng hủy)
    Ctx-->>B: 204
    W->>PG: nhận xử lý job audit.record (lease)
    W->>A: Record(payload)
    A->>PG: INSERT audit_events ... ON CONFLICT (id) DO NOTHING
    W->>PG: DELETE job
    alt insert thất bại
        W->>PG: retry với backoff, chuyển dead sau 10 lần thử (bắn alert)
    end
    B->>A: GET .../audit-events?limit=50&cursor=...
    A->>PG: kiểm tra role của caller (chỉ admin, ngược lại 403, người ngoài 404)
    A->>PG: SELECT ... WHERE (occurred_at, id) < cursor ORDER BY occurred_at DESC, id DESC LIMIT 51
    A-->>B: 200 {events, next_cursor (null ở trang cuối)}
    Note over PG: Một trigger chặn mọi câu lệnh UPDATE trên audit_events
```

### 73. Diễn tập backup và restore

`scripts/backup.sh`, `scripts/restore-drill.sh` (`make backup`, `make restore-drill`). Runbook:
[backup-restore.md](../runbooks/backup-restore.md).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator (make restore-drill)
    participant PG as Postgres container
    participant OS as Object storage
    participant Dir as backups/time

    Op->>PG: pg_dump --format=custom (một snapshot nhất quán)
    PG-->>Dir: postgres.dump
    Op->>OS: aws s3 sync s3://enclave-documents (chạy sau khi dump xong)
    OS-->>Dir: objects/
    Op->>Dir: tạo MANIFEST.sha256 cho mọi file
    Op->>Dir: shasum --check (thất bại nếu có bất kỳ file nào bị sửa hoặc thiếu)
    Op->>PG: CREATE DATABASE enclave_restore_drill
    Op->>PG: pg_restore --no-owner vào đó, đo thời gian
    Op->>PG: so sánh phiên bản goose và số lượng bản ghi với database đang chạy
    Op->>Dir: kiểm tra storage_key của mọi tài liệu ready đều có file tương ứng
    Op->>PG: DROP DATABASE enclave_restore_drill (chạy cả khi thất bại)
    alt có bất kỳ kiểm tra nào thất bại
        Op-->>Op: RESTORE DRILL FAILED, exit 1
    else
        Op-->>Op: restore drill passed, in ra thời gian restore
    end
```

### 74. Dọn dẹp checkpoint của agent

`agent/src/agent/cleanup.py`, các quy tắc nằm ở `agent/domain/retention.py` (`make agent-cleanup`).
Runbook: [agent-checkpoints.md](../runbooks/agent-checkpoints.md).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator hoặc scheduler
    participant C as agent.cleanup
    participant PG as Postgres (schema agent_checkpoints)

    Op->>C: make agent-cleanup (--retention-days 30, --dry-run?)
    C->>PG: với mỗi thread: max(checkpoint ts), count(*) WHERE checkpoint_ns = ''
    C->>C: cleanup_plan: nhàn rỗi > retention → delete, nhàn rỗi > 10 phút kèm lịch sử → compact
    alt chạy dry run
        C-->>Op: chỉ trả về số lượng
    else
        C->>PG: aprune(delete threads, strategy delete)
        C->>PG: aprune(compact threads, strategy keep_latest), mỗi thread một transaction
        C-->>Op: hoàn tất
    end
    Note over PG: Task thuộc một thread đã bị xóa sẽ không thể resume được nữa
```

### 75. Đưa dead jobs vào lại hàng đợi

`scripts/deadjobs` (`make dead-jobs`). Runbook: [dead-jobs.md](../runbooks/dead-jobs.md).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator
    participant T as deadjobs
    participant PG as Postgres (outbox_jobs)
    participant R as Redis (rag:ingest, rag:ingest:dead)

    Note over Op: Alert OutboxJobsDead hoặc IngestDeadLetters
    Op->>T: list
    T->>PG: SELECT ... WHERE dead_at IS NOT NULL
    T->>R: XRANGE rag:ingest:dead
    T-->>Op: kinds, attempts, các lỗi gần nhất, document IDs
    Op->>Op: khắc phục nguyên nhân gốc trước
    alt outbox job
        Op->>T: requeue-outbox ID hoặc all
        T->>PG: UPDATE SET dead_at NULL, attempts 0, run_after now(), xóa lease
        Note over PG: Worker sẽ nhận lại job ở vòng poll kế tiếp
    else công việc không còn ý nghĩa nữa
        Op->>T: drop-outbox ID
        T->>PG: DELETE (chỉ khi đang ở trạng thái dead)
    else ingest entry
        Op->>T: requeue-ingest ID hoặc all
        T->>R: MULTI XADD rag:ingest document_id, XDEL dead entry, EXEC
    end
```
