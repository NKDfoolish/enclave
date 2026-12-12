# Các luồng Chat và Q&A

Core API quản lý quyền truy cập và các cuộc hội thoại (`api/internal/chat`); RAG server (`rag/src/rag/transport/grpc_server.py`, `rag/src/rag/app/answering.py`) thực hiện retrieval các đoạn văn bản liên quan và stream câu trả lời qua gateway. Các quyết định kiến trúc: [ADR 0005](../adr/0005-rag-and-qa.md). Các bảng dữ liệu: [conversations](../database.md#conversations), [conversation_messages](../database.md#conversation_messages); vector: [Qdrant](../database.md#qdrant). Mục lục toàn bộ các luồng: [README.md](README.md).

Mọi thành viên đều có thể đặt câu hỏi. Tài liệu mà câu trả lời được phép khai thác phụ thuộc vào vai trò (role), được đọc lại trên từng request: admin và staff tìm kiếm trên cả tài liệu `internal` lẫn `client_common`, còn client chỉ được tìm trong `client_common`. Một cuộc hội thoại thuộc về riêng một user và ẩn hoàn toàn với mọi người khác, kể cả admin (404).

- [42. Tạo, liệt kê và xóa hội thoại](#42-tạo-liệt-kê-và-xóa-hội-thoại)
- [43. Mở một hội thoại](#43-mở-một-hội-thoại)
- [44. Đặt câu hỏi](#44-đặt-câu-hỏi)
- [45. Retrieval và kiểm tra quyền truy cập](#45-retrieval-và-kiểm-tra-quyền-truy-cập)
- [46. Các câu trả lời trước đó sau khi mất quyền truy cập](#46-các-câu-trả-lời-trước-đó-sau-khi-mất-quyền-truy-cập)
- [47. Đánh giá Q&A](#47-đánh-giá-qa)
- [63. Rate limit truyền tới caller](#63-rate-limit-truyền-tới-caller)

---

### 42. Tạo, liệt kê và xóa hội thoại

`chat/app/service.go` (`StartConversation`, `ListConversations`, `DeleteConversation`), `chat/infra/queries.sql`. Mọi câu query đều lọc đồng thời theo cả `workspace_id` và `user_id`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API (chat)
    participant PG as Postgres

    B->>API: POST /v1/workspaces/{ws}/conversations
    API->>PG: lấy role của caller (không phải thành viên → 404)
    API->>PG: INSERT conversations (workspace, user) — title để rỗng '' cho tới câu hỏi đầu tiên
    API-->>B: 201 {id, title, created_at, updated_at}
    B->>API: GET /v1/workspaces/{ws}/conversations
    API->>PG: SELECT ... WHERE workspace_id AND user_id ORDER BY updated_at DESC LIMIT 100
    API-->>B: 200 {conversations: [...]}
    B->>API: DELETE /v1/workspaces/{ws}/conversations/{id}
    API->>PG: DELETE conversations WHERE workspace_id AND user_id AND id
    alt 0 dòng bị xóa (hội thoại của người khác, hoặc không tồn tại)
        API-->>B: 404 not_found
    else
        API-->>B: 204 — các tin nhắn bên trong bị xóa theo (ON DELETE CASCADE)
    end
```

### 43. Mở một hội thoại

`chat/app/service.go` (`GetConversation`, `visibleMessages`), `document/app/service.go` (`Readable`). Quyền truy cập vào mọi tài liệu nguồn được kiểm tra tại thời điểm hiện tại, chứ không phải tại thời điểm câu trả lời được tạo ra.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API (chat)
    participant PG as Postgres

    B->>API: GET /v1/workspaces/{ws}/conversations/{id}
    API->>PG: lấy role của caller (không phải thành viên → 404)
    API->>PG: lấy conversation WHERE workspace_id AND user_id AND id (không có thì 404)
    API->>PG: lấy danh sách messages ORDER BY id, kèm theo source_document_ids
    API->>PG: trong số các tài liệu đó, role này hiện được đọc những tài liệu nào? (tồn tại, ready, visibility hợp lệ)
    API->>API: HideUnreadable — câu trả lời có bất kỳ nguồn nào không đọc được sẽ bị ẩn,<br/>tương tự với các câu trả lời cũ chưa từng lưu danh sách nguồn (NULL)
    API-->>B: 200 {conversation, messages: [{role, content, citations, grounded, hidden}]} — tin nhắn bị ẩn sẽ không kèm nội dung hay citation
```

### 44. Đặt câu hỏi

`api/internal/chat/{app,infra,transport}`, `api/internal/ragclient`, `rag/src/rag/transport/grpc_server.py`, `rag/src/rag/app/answering.py`. Câu trả lời được stream xuyên suốt từ đầu đến cuối; không có bước nào phải chờ sinh xong toàn bộ văn bản.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API (chat)
    participant PG as Postgres
    participant RAG as RAG server
    participant GW as LLM Gateway

    B->>API: POST /v1/workspaces/{ws}/conversations/{id}/messages {content}
    API->>PG: lấy role của caller (không phải thành viên → 404), kiểm tra hội thoại thuộc về caller (sai thì 404)
    API->>API: cắt khoảng trắng thừa của câu hỏi, kiểm tra giới hạn độ dài (vi phạm trả 400 invalid_question)
    API->>PG: đọc các tin nhắn trước đó, sau đó kiểm tra caller hiện đọc được tài liệu nguồn nào (luồng 43)
    API->>API: loại bỏ các câu trả lời bị ẩn và các câu hỏi chưa được trả lời, giữ lại tối đa 10 tin nhắn gần nhất làm history
    API->>PG: INSERT câu hỏi, UPDATE updated_at của hội thoại (và cập nhật title từ câu hỏi đầu tiên)
    API->>RAG: gRPC Answer {workspace, các visibility ứng với role, question, history, request id}<br/>+ authorization: Bearer RAG service token
    RAG->>GW: kiểm tra an toàn (safety check) cho câu hỏi (luồng 66), bị từ chối → 400 question_blocked
    RAG->>RAG: thực hiện retrieval (luồng 45)
    RAG-->>API: sources [{number, document, title, page, section, snippet}]
    API-->>B: 200 text/event-stream — event: sources
    alt không có nguồn tài liệu nào
        RAG-->>API: delta "không đủ thông tin" (theo ngôn ngữ của câu hỏi), done []
    else tìm thấy nguồn tài liệu
        RAG->>GW: POST /v1/chat/completions stream (system rules, history, các nguồn được đánh số, câu hỏi)
        loop trong lúc model đang sinh nội dung
            GW-->>RAG: chunk
            RAG-->>API: delta
            API-->>B: event: delta
        end
        RAG->>GW: kiểm tra độ bám sát nguồn (groundedness check) của câu trả lời so với các nguồn được trích dẫn (luồng 66)
        RAG-->>API: done {cited: [1, 3], support}
    end
    API->>PG: INSERT câu trả lời (citations = các nguồn được trích dẫn, grounded = có trích dẫn ít nhất 1 nguồn, support,<br/>source_document_ids = các nguồn mới + các tài liệu đứng sau history) — lưu ngay cả khi browser vừa ngắt kết nối
    API-->>B: event: done {message}
    alt RAG hoặc gateway lỗi trước khi stream bắt đầu
        API-->>B: JSON error — 400 question_blocked (luồng 66), 409 no_model_allowed (workspace không cho phép<br/>provider nào), 429 rate_limited + Retry-After (luồng 63) hoặc 503 answer_unavailable
    else lỗi xảy ra sau khi đã gửi event
        API-->>B: event: error {code[, retry_after_s]} — chỉ có câu hỏi được lưu lại
    else browser đóng kết nối giữa chừng khi đang trả lời
        B--xAPI: ngắt kết nối
        API->>RAG: hủy gRPC call
        RAG->>GW: đóng stream → gateway dừng provider (luồng 33)
        Note over API: Chỉ có câu hỏi được lưu lại.
    end
```

### 45. Retrieval và kiểm tra quyền truy cập

`rag/src/rag/app/answering.py` (`Answerer.retrieve`), `domain/sparse.py`, `infra/vectors.py`,
`infra/postgres.py`. Tìm kiếm kết hợp (hybrid search): [ADR 0017](../adr/0017-hybrid-search.md).

```mermaid
sequenceDiagram
    autonumber
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant Q as Qdrant
    participant PG as Postgres

    RAG->>GW: tạo embedding cho (câu hỏi trước + câu hỏi hiện tại), input_type query
    RAG->>RAG: tạo các BM25 query term (các từ viết thường bỏ stop word, mỗi từ trọng số 1)
    RAG->>Q: query_points, lọc workspace_id = ws AND visibility IN (visibilities) AND NOT flagged
    Q->>Q: prefetch 18 theo dense cosine, chỉ lấy score >= RAG_MIN_SCORE (0.6)
    Q->>Q: prefetch 18 theo bm25 (IDF x term weight), các đoạn có chung từ khóa
    Q->>Q: hợp nhất hai bảng xếp hạng bằng RRF: tổng 1 / (60 + rank), giữ lại 18 kết quả
    Q-->>RAG: các đoạn văn bản, tốt nhất trước (RAG_SEARCH_MODE=dense: chỉ dùng dense prefetch)
    RAG->>PG: SELECT id, title FROM documents WHERE workspace_id = ws AND id = ANY(found)<br/>AND status = 'ready' AND visibility = ANY(visibilities)
    RAG->>RAG: loại bỏ các đoạn có tài liệu không nằm trong kết quả trả về (vừa bị hủy chia sẻ hoặc xóa tức thì,<br/>Qdrant chưa kịp cập nhật), giữ lại top 6, đánh số 1..n
    Note over RAG,PG: Postgres là nguồn chân lý duy nhất. Bộ lọc của vector store chỉ giúp thu hẹp phạm vi tìm kiếm.
```

### 46. Các câu trả lời trước đó sau khi mất quyền truy cập

`api/internal/chat/domain` (`HideUnreadable`), `document/app` (`Readable`). Cơ chế tương tự cũng áp dụng khi admin hạ quyền (role) của một thành viên (luồng 17).

```mermaid
sequenceDiagram
    autonumber
    participant C as Browser của Client
    participant A as Admin
    participant API as Core API
    participant PG as Postgres

    Note over C,API: Trước đó, client đã hỏi và nhận câu trả lời có trích dẫn "Refund policy" (lúc ấy đang được chia sẻ).
    A->>API: PATCH chuyển visibility của tài liệu sang internal (luồng 24)
    API->>PG: cập nhật + đẩy job đồng bộ index vào hàng đợi (luồng 38)
    C->>API: GET cuộc hội thoại (luồng 43)
    API->>PG: đọc các tin nhắn và các tài liệu nguồn phụ thuộc
    API->>PG: trong số các tài liệu đó, client hiện được đọc tài liệu nào? (tồn tại, ready, client_common)
    API-->>C: câu trả lời được trả về ở trạng thái hidden: không có nội dung, không có citation
    C->>API: đặt câu hỏi tiếp nối (luồng 44)
    API->>API: các câu trả lời bị ẩn sẽ bị loại khỏi history gửi cho model
```

### 47. Đánh giá Q&A

`rag/eval/run.py`, `rag/eval/corpus.py`, `rag/eval/questions.json`, chạy bằng lệnh `make rag-eval` (thêm `ARGS=--ragas` nếu cần). Bộ đánh giá vận hành hệ thống thật thông qua public API giống như người dùng thực tế, rồi ghi báo cáo vào `rag/eval/results/`. Yêu cầu Core API, gateway, RAG server và worker đều đang chạy.

```mermaid
sequenceDiagram
    autonumber
    participant E as eval/run.py
    participant API as Core API
    participant W as Ingestion worker
    participant GW as LLM Gateway

    E->>API: đăng ký + đăng nhập 1 admin, 1 staff và 1 client (luồng 5, 6)
    E->>API: tạo workspace, gửi lời mời và chấp nhận cho hai người còn lại (luồng 11, 14, 16)
    opt --ragas hoặc --allow-nvidia
        E->>API: PUT .../ai-settings {external_providers: ["nvidia"]} (luồng 18)
    end
    loop từng tài liệu mẫu
        E->>API: upload, complete, chia sẻ các tài liệu dành cho client (luồng 19, 24)
    end
    loop cho tới khi mọi tài liệu có index_status là indexed
        E->>API: GET .../documents (luồng 21)
        W->>W: thực hiện indexing (luồng 39)
    end
    loop từng câu hỏi, với đúng vai trò được chỉ định
        E->>API: tạo hội thoại mới, đặt câu hỏi (luồng 42, 44) — đo thời gian tới delta đầu tiên và tới done
        opt 429 / event error rate_limited (các câu hỏi liên tiếp vượt rate limit, luồng 63)
            E->>E: chờ giá trị lớn hơn giữa retry_after và 2, 5, 10, 20 giây, rồi hỏi lại (đếm vào asked_again)
        end
        E->>E: chấm điểm retrieval, citation, độ chính xác, khả năng từ chối câu hỏi không thể trả lời,<br/>và quyền truy cập (client tuyệt đối không được thấy tài liệu hay thông tin internal)
    end
    opt --ragas
        E->>GW: Ragas chấm điểm answer relevancy và faithfulness bằng chat-judge (không stream, luồng 30) và embed-local (luồng 34)
    end
    E->>E: ghi file kết quả JSON, in bản tóm tắt
```

---

### 63. Rate limit truyền tới caller

`rag/src/rag/infra/gateway.py` (`RateLimitedError`), `rag/src/rag/transport/grpc_server.py`
(`_abort_for_gateway`), `api/internal/ragclient` (`RetryDelay`), `api/internal/chat/infra`
và `api/internal/mcpaccess/infra` (`classify`), tầng `transport` của cả hai bounded context,
`web/static/app.js` (`showAnswerFailure`), `agent/src/agent/app/graph.py` (`RATE_LIMIT_RETRY`).
Rate limit theo từng workspace của gateway (luồng 36) giữ nguyên thời gian chờ xuyên suốt tới
caller thay vì biến thành lỗi "unavailable". Quyết định kiến trúc: [ADR 0010](../adr/0010-rate-limit-errors.md).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser / MCP server
    participant API as Core API
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant A as Agent

    B->>API: đặt câu hỏi (luồng 44) hoặc tìm kiếm MCP (luồng 53)
    API->>RAG: gRPC Answer / Search
    RAG->>GW: POST /v1/embeddings hoặc /v1/chat/completions
    GW-->>RAG: 429 rate_limited + Retry-After: 4 (luồng 36)
    RAG->>RAG: RateLimitedError(retry_after_s=4)
    RAG-->>API: status RESOURCE_EXHAUSTED + google.rpc.RetryInfo{retry_delay: 4s}
    API->>API: ragclient.RetryDelay → RateLimitedError{RetryAfter: 4s} (không ghi log dạng error)
    alt chưa stream dữ liệu nào
        API-->>B: 429 rate_limited + Retry-After: 4<br/>"… try again in 4 seconds"
    else chat stream đã bắt đầu
        API-->>B: event: error {code: rate_limited, retry_after_s: 4}
    end
    Note over B: Web UI: thông báo thay thế phần câu trả lời và câu hỏi được đưa lại vào ô nhập.<br/>MCP server: trả tool error kèm cùng thông báo đó cho model phía client.
    opt caller là agent (qua MCP server, hoặc lệnh gọi gateway trực tiếp của chính nó)
        A->>A: RateLimitedError: LangGraph RetryPolicy chạy lại bước đó sau ~2, 4, 8 giây
        alt rate limit đã hết
            A->>A: bước hoàn tất, phiên chạy tiếp tục
        else vẫn bị giới hạn sau 4 lần thử
            A->>A: phiên chạy bị tạm dừng (interrupted), có thể resume (luồng 60)
        end
    end
```
