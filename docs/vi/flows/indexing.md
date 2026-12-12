# Các luồng indexing cho RAG

RAG service (`rag/`) chạy hai process: gRPC server phụ trách trả lời câu hỏi (luồng 44–45) và ingestion worker giữ cho Qdrant luôn đồng bộ với Postgres. Core API chỉ báo cho worker biết *tài liệu nào* đã thay đổi; worker tự đọc trạng thái hiện tại của tài liệu đó (reconcile thay vì replay). Các quyết định kiến trúc: [ADR 0005](../adr/0005-rag-and-qa.md). Dữ liệu: [document_index](../database.md#document_index), [Redis streams](../database.md#redis), [Qdrant](../database.md#qdrant). Mục lục toàn bộ các luồng: [README.md](README.md).

- [37. Khởi động và dừng các process RAG](#37-khởi-động-và-dừng-các-process-rag)
- [38. Thay đổi tài liệu đi tới index](#38-thay-đổi-tài-liệu-đi-tới-index)
- [39. Index một tài liệu](#39-index-một-tài-liệu)
- [40. Lỗi worker và cơ chế retry](#40-lỗi-worker-và-cơ-chế-retry)
- [41. Re-index toàn bộ tài liệu](#41-re-index-toàn-bộ-tài-liệu)

---

### 37. Khởi động và dừng các process RAG

`rag/src/rag/main.py` (server), `rag/src/rag/worker.py` (worker), `rag/src/rag/config.py`. Cả hai dùng chung cấu hình; khởi chạy bằng `make run-rag` và `make run-rag-worker`.

```mermaid
sequenceDiagram
    autonumber
    participant OS as OS
    participant Srv as RAG server (main.py)
    participant Wrk as Ingestion worker (worker.py)
    participant PG as Postgres
    participant R as Redis

    Srv->>Srv: config.load(), bắt buộc có RAG_SERVICE_TOKEN — thiếu thì thoát
    Srv->>PG: connection pool (1–10)
    Srv->>Srv: khởi tạo Answerer(gateway, VectorStore, Documents), build_server(token)
    Srv->>Srv: gRPC server.start() trên RAG_GRPC_LISTEN
    Wrk->>Wrk: config.load()
    Wrk->>PG: connection pool (1–2: một kết nối giữ lock theo từng tài liệu, một kết nối thực hiện query)
    Wrk->>R: XGROUP CREATE rag:ingest indexers 0 MKSTREAM (bỏ qua nếu "already exists")
    Wrk->>Wrk: khởi tạo Indexer(documents, object store, parser, gateway, VectorStore)
    loop cho tới khi nhận tín hiệu dừng
        Wrk->>R: nhận message (luồng 39)
    end
    OS->>Srv: SIGTERM / Ctrl+C
    Srv->>Srv: server.stop(grace=5) — các câu trả lời đang chạy có 5 giây hoàn tất, sau đó pool.close()
    OS->>Wrk: SIGTERM / Ctrl+C
    Wrk->>Wrk: stopping = True — xử lý xong tài liệu hiện tại rồi gọi pool.close()
```

### 38. Thay đổi tài liệu đi tới index

`api/internal/document/app/jobs.go` (`SyncSearchIndex`), `document/infra/searchindex.go`. Khi một tài liệu chuyển sang `ready` (luồng 20), đổi tiêu đề hoặc chế độ hiển thị (luồng 24), hay bị xóa (luồng 25), tất cả đều đẩy cùng một loại outbox job vào hàng đợi trong chính transaction thực hiện thay đổi đó.

```mermaid
sequenceDiagram
    autonumber
    participant API as Core API
    participant PG as Postgres
    participant OW as Outbox worker (Core API)
    participant R as Redis Stream rag:ingest

    API->>PG: BEGIN, thay đổi tài liệu (ready, title, visibility, delete),<br/>INSERT outbox_jobs(document.sync_search_index, document_id), COMMIT
    OW->>PG: lease job (luồng 27)
    OW->>R: XADD rag:ingest {document_id} — không đặt MAXLEN: worker sẽ tự xóa từng entry sau khi xử lý xong
    alt Redis gặp sự cố
        R--xOW: lỗi
        OW->>PG: lên lịch chạy lại với backoff (không mất sự kiện)
    else thêm thành công
        OW->>PG: DELETE job
    end
    Note over R: Message chỉ chứa ID tài liệu. Worker tự đọc trạng thái mới nhất nên message trùng lặp hay đảo thứ tự đều vô hại.
```

### 39. Index một tài liệu

`rag/src/rag/app/indexing.py` (`Indexer.sync`), `rag/src/rag/worker.py` (`handle`), `rag/src/rag/infra/{queue,parsing,vectors,postgres}.py`.

```mermaid
sequenceDiagram
    autonumber
    participant W as Ingestion worker
    participant R as Redis
    participant PG as Postgres
    participant S as Object storage
    participant GW as LLM Gateway
    participant Q as Qdrant

    W->>R: XAUTOCLAIM (pending quá 2 phút), nếu không có thì XREADGROUP group indexers, BLOCK 2 s
    R-->>W: {document_id}, số lần delivery
    W->>PG: pg_advisory_xact_lock(document_id) — hai sự kiện của cùng một tài liệu không bao giờ chạy song song
    W->>PG: SELECT document (status, visibility, title, sha256, workspace) + dòng document_index của nó
    alt không tồn tại hoặc chưa ready
        W->>Q: xóa toàn bộ point của tài liệu
    else đã được index trước đó với cùng file, title, embedding model và index version
        W->>Q: cập nhật lại visibility trên các point (chỉ thay đổi quyền chia sẻ)
    else cần index lại
        W->>S: GET file
        W->>W: parse (các trang PDF, các heading DOCX/Markdown) → section → chunk ≤ 1200 ký tự, 200 overlap
        W->>GW: POST /v1/embeddings (theo batch 32, input_type passage, theo workspace của tài liệu)
        GW-->>W: các vector (Ollama nomic-embed-text, thêm prefix "search_document: ")
        W->>W: tính trọng số từ khóa BM25 của cùng các đoạn text đó (sparse vector, không cần model)
        W->>Q: tạo collection chunks_embed-local_hybrid nếu chưa có (dense + bm25 có IDF),<br/>upsert các point (id = uuid5(document, chunk)), xóa các chunk vượt quá số lượng mới
        W->>PG: SELECT lại tài liệu lần nữa
        alt bị xóa hoặc không còn ready trong lúc đang xử lý
            W->>Q: xóa các point (một lượt chạy cũ không bao giờ làm "sống lại" tài liệu đã xóa)
        else visibility thay đổi trong lúc đang xử lý
            W->>Q: cập nhật lại visibility
        end
        W->>PG: UPSERT document_index (indexed, model, index version, sha256, title, số lượng chunk)
    end
    W->>R: XACK + XDEL entry (trong một lệnh MULTI)
    W->>PG: giải phóng lock (khi kết thúc transaction)
```

### 40. Lỗi worker và cơ chế retry

`rag/src/rag/worker.py` (`handle`), `rag/src/rag/infra/queue.py`. Mọi kết quả xử lý đều kết thúc bằng một ack, một dead-letter, hoặc giữ message ở trạng thái pending để Redis phân phát lại.

```mermaid
sequenceDiagram
    autonumber
    participant W as Worker A
    participant W2 as Worker B
    participant R as Redis
    participant PG as Postgres

    W->>R: XREADGROUP → message M (lần delivery 1)
    alt file không đọc được (ParseError), không có nội dung text, hoặc lỗi gateway vĩnh viễn (403 provider not allowed)
        W->>PG: ghi nhận document_index failed + error (hiển thị trên UI)
        W->>R: XACK — retry cũng không giải quyết được
    else gateway, Qdrant hoặc object storage tạm thời không khả dụng
        W->>W: giữ nguyên M ở trạng thái pending (không ack)
        Note over R: Sau 2 phút idle, M sẽ được worker khác nhận lại.
        W2->>R: XAUTOCLAIM min-idle 120 s → M (lần delivery 2)
    else worker bị crash giữa chừng
        Note over W: M vẫn ở trạng thái pending dưới tên của A
        W2->>R: XAUTOCLAIM → M, xử lý giống như một lượt retry
    end
    alt lần delivery thứ 5 vẫn thất bại
        W2->>PG: ghi nhận document_index failed "gave up after retries"
        W2->>R: XADD rag:ingest:dead MAXLEN ~100000 {document_id, message_id, error}, XACK + XDEL M
    end
```

### 41. Re-index toàn bộ tài liệu

`rag/src/rag/reindex.py`, chạy bằng lệnh `make rag-reindex` sau khi thay đổi `RAG_EMBEDDING_MODEL` hoặc bố cục index (`INDEX_VERSION`, ví dụ hybrid search, ADR 0017). Script này chỉ đẩy message vào hàng đợi; worker sẽ tự quyết định cần làm gì với từng tài liệu (luồng 39).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator
    participant RI as reindex.py
    participant PG as Postgres
    participant R as Redis
    participant W as Ingestion worker

    Op->>RI: make rag-reindex
    RI->>PG: SELECT id FROM documents WHERE status = 'ready' (trên mọi workspace)
    loop từng tài liệu
        RI->>R: XADD rag:ingest {document_id}
    end
    RI-->>Op: "queued N documents"
    W->>R: các message lần lượt đến (luồng 39)
    alt embedding_model hoặc index_version đã lưu khác với cấu hình hiện tại
        W->>W: tạo embedding lại vào collection mới chunks_<model>_hybrid
    else trùng cả model và file
        W->>W: chỉ làm mới payload visibility — không tạo embedding lại
    end
```
