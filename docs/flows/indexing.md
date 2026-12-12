# RAG indexing flows

The RAG service (`rag/`) runs two processes: the gRPC server that answers (flows 44–45) and the
ingestion worker that keeps Qdrant in line with Postgres. The Core API only tells the worker
*which* document changed; the worker reads its current state itself (reconcile, do not replay).
Decisions: [ADR 0005](../adr/0005-rag-and-qa.md). Data: [document_index](../database.md#document_index),
[Redis streams](../database.md#redis), [Qdrant](../database.md#qdrant). Index of all flows: [README.md](README.md).

- [37. RAG processes start and stop](#37-rag-processes-start-and-stop)
- [38. Document change reaches the index](#38-document-change-reaches-the-index)
- [39. Indexing a document](#39-indexing-a-document)
- [40. Worker failures and retries](#40-worker-failures-and-retries)
- [41. Re-index every document](#41-re-index-every-document)

---

### 37. RAG processes start and stop

`rag/src/rag/main.py` (server), `rag/src/rag/worker.py` (worker), `rag/src/rag/config.py`.
Both read the same settings; `make run-rag` and `make run-rag-worker` start them.

```mermaid
sequenceDiagram
    autonumber
    participant OS as OS
    participant Srv as RAG server (main.py)
    participant Wrk as Ingestion worker (worker.py)
    participant PG as Postgres
    participant R as Redis

    Srv->>Srv: config.load(), RAG_SERVICE_TOKEN required — else exit
    Srv->>PG: connection pool (1–10)
    Srv->>Srv: wire Answerer(gateway, VectorStore, Documents), build_server(token)
    Srv->>Srv: gRPC server.start() on RAG_GRPC_LISTEN
    Wrk->>Wrk: config.load()
    Wrk->>PG: connection pool (1–2: one for the per-document lock, one for work)
    Wrk->>R: XGROUP CREATE rag:ingest indexers 0 MKSTREAM (ignore "already exists")
    Wrk->>Wrk: wire Indexer(documents, object store, parser, gateway, VectorStore)
    loop until a signal
        Wrk->>R: receive (flow 39)
    end
    OS->>Srv: SIGTERM / Ctrl+C
    Srv->>Srv: server.stop(grace=5) — in-flight answers get 5 s, then pool.close()
    OS->>Wrk: SIGTERM / Ctrl+C
    Wrk->>Wrk: stopping = True — finish the current document, then pool.close()
```

### 38. Document change reaches the index

`api/internal/document/app/jobs.go` (`SyncSearchIndex`), `document/infra/searchindex.go`. A
document becoming ready (flow 20), a new title or visibility (flow 24), and a delete (flow 25)
each queue the same outbox job, in the same transaction as the change.

```mermaid
sequenceDiagram
    autonumber
    participant API as Core API
    participant PG as Postgres
    participant OW as Outbox worker (Core API)
    participant R as Redis Stream rag:ingest

    API->>PG: BEGIN, change the document (ready, title, visibility, delete),<br/>INSERT outbox_jobs(document.sync_search_index, document_id), COMMIT
    OW->>PG: lease the job (flow 27)
    OW->>R: XADD rag:ingest {document_id} — no MAXLEN: the worker deletes each entry once handled
    alt Redis down
        R--xOW: error
        OW->>PG: reschedule with backoff (nothing is lost)
    else added
        OW->>PG: DELETE job
    end
    Note over R: The message only names the document. The worker reads its current state itself, so duplicates and reordering are harmless.
```

### 39. Indexing a document

`rag/src/rag/app/indexing.py` (`Indexer.sync`), `rag/src/rag/worker.py` (`handle`),
`rag/src/rag/infra/{queue,parsing,vectors,postgres}.py`.

```mermaid
sequenceDiagram
    autonumber
    participant W as Ingestion worker
    participant R as Redis
    participant PG as Postgres
    participant S as Object storage
    participant GW as LLM Gateway
    participant Q as Qdrant

    W->>R: XAUTOCLAIM (pending over 2 min) else XREADGROUP group indexers, BLOCK 2 s
    R-->>W: {document_id}, delivery count
    W->>PG: pg_advisory_xact_lock(document_id) — two events for one document never run at once
    W->>PG: SELECT document (status, visibility, title, sha256, workspace) + its document_index row
    alt missing or not ready
        W->>Q: delete points of the document
    else indexed before with the same file, title, embedding model and index version
        W->>Q: set visibility on its points (sharing changed)
    else needs indexing
        W->>S: GET file
        W->>W: parse (PDF pages, DOCX/Markdown headings) → sections → chunks ≤ 1200 chars, 200 overlap
        W->>GW: POST /v1/embeddings (batches of 32, input_type passage, workspace of the document)
        GW-->>W: vectors (Ollama nomic-embed-text, prefixed "search_document: ")
        W->>W: BM25 term weights of the same texts (sparse vectors, no model)
        W->>Q: create collection chunks_embed-local_hybrid if missing (dense + bm25 with IDF),<br/>upsert points (id = uuid5(document, chunk)), delete chunks beyond the new count
        W->>PG: SELECT document again
        alt deleted or unready meanwhile
            W->>Q: delete points (a stale run never resurrects a document)
        else visibility changed meanwhile
            W->>Q: set visibility
        end
        W->>PG: UPSERT document_index (indexed, model, index version, sha256, title, chunk count)
    end
    W->>R: XACK + XDEL the entry (one MULTI)
    W->>PG: release the lock (end of transaction)
```

### 40. Worker failures and retries

`rag/src/rag/worker.py` (`handle`), `rag/src/rag/infra/queue.py`. Every outcome ends in an
ack, a dead letter, or a pending message that Redis hands out again.

```mermaid
sequenceDiagram
    autonumber
    participant W as Worker A
    participant W2 as Worker B
    participant R as Redis
    participant PG as Postgres

    W->>R: XREADGROUP → message M (delivery 1)
    alt unreadable file (ParseError), no text, or a permanent gateway error (403 provider not allowed)
        W->>PG: document_index failed + error (shown in the UI)
        W->>R: XACK — retrying would not help
    else gateway, Qdrant or storage unavailable
        W->>W: leave M pending (no ack)
        Note over R: After 2 minutes idle, M is claimed again.
        W2->>R: XAUTOCLAIM min-idle 120 s → M (delivery 2)
    else worker crashes mid-way
        Note over W: M stays pending with A's name
        W2->>R: XAUTOCLAIM → M, same as a retry
    end
    alt delivery 5 fails too
        W2->>PG: document_index failed "gave up after retries"
        W2->>R: XADD rag:ingest:dead MAXLEN ~100000 {document_id, message_id, error}, XACK + XDEL M
    end
```

### 41. Re-index every document

`rag/src/rag/reindex.py`, run with `make rag-reindex` after changing `RAG_EMBEDDING_MODEL` or
the index layout (`INDEX_VERSION`, e.g. hybrid search, ADR 0017). It
only queues messages; the worker decides per document what to do (flow 39).

```mermaid
sequenceDiagram
    autonumber
    participant Op as Operator
    participant RI as reindex.py
    participant PG as Postgres
    participant R as Redis
    participant W as Ingestion worker

    Op->>RI: make rag-reindex
    RI->>PG: SELECT id FROM documents WHERE status = 'ready' (every workspace)
    loop each document
        RI->>R: XADD rag:ingest {document_id}
    end
    RI-->>Op: "queued N documents"
    W->>R: messages arrive (flow 39)
    alt recorded embedding_model or index_version differs from the current one
        W->>W: embed again into the new collection chunks_<model>_hybrid
    else same model and file
        W->>W: only refresh the visibility payload — nothing is embedded again
    end
```
