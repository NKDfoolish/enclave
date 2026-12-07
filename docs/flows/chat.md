# Chat and Q&A flows

The Core API owns access and conversations (`api/internal/chat`); the RAG server
(`rag/src/rag/transport/grpc_server.py`, `rag/src/rag/app/answering.py`) retrieves passages and
streams the answer through the gateway. Decisions: [ADR 0005](../adr/0005-rag-and-qa.md).
Tables: [conversations](../database.md#conversations),
[conversation_messages](../database.md#conversation_messages); vectors: [Qdrant](../database.md#qdrant).
Index of all flows: [README.md](README.md).

Every member may ask. What an answer can draw on depends on the role, read on every request:
admin and staff search `internal` and `client_common` documents, clients only `client_common`.
A conversation belongs to one user and is invisible to everyone else, admins included (404).

- [42. Start, list and delete conversations](#42-start-list-and-delete-conversations)
- [43. Open a conversation](#43-open-a-conversation)
- [44. Ask a question](#44-ask-a-question)
- [45. Retrieval and access check](#45-retrieval-and-access-check)
- [46. Earlier answers after access is lost](#46-earlier-answers-after-access-is-lost)
- [47. Q&A evaluation](#47-qa-evaluation)
- [63. A rate limit reaches the caller](#63-a-rate-limit-reaches-the-caller)

---

### 42. Start, list and delete conversations

`chat/app/service.go` (`StartConversation`, `ListConversations`, `DeleteConversation`),
`chat/infra/queries.sql`. Every query filters by both `workspace_id` and `user_id`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API (chat)
    participant PG as Postgres

    B->>API: POST /v1/workspaces/{ws}/conversations
    API->>PG: caller's role (non-member → 404)
    API->>PG: INSERT conversations (workspace, user) — title '' until the first question
    API-->>B: 201 {id, title, created_at, updated_at}
    B->>API: GET /v1/workspaces/{ws}/conversations
    API->>PG: SELECT ... WHERE workspace_id AND user_id ORDER BY updated_at DESC LIMIT 100
    API-->>B: 200 {conversations: [...]}
    B->>API: DELETE /v1/workspaces/{ws}/conversations/{id}
    API->>PG: DELETE conversations WHERE workspace_id AND user_id AND id
    alt 0 rows (someone else's, or unknown)
        API-->>B: 404 not_found
    else
        API-->>B: 204 — its messages go with it (ON DELETE CASCADE)
    end
```

### 43. Open a conversation

`chat/app/service.go` (`GetConversation`, `visibleMessages`), `document/app/service.go`
(`Readable`). Access to every source is checked now, not when the answer was given.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API (chat)
    participant PG as Postgres

    B->>API: GET /v1/workspaces/{ws}/conversations/{id}
    API->>PG: caller's role (non-member → 404)
    API->>PG: conversation WHERE workspace_id AND user_id AND id (else 404)
    API->>PG: messages ORDER BY id, with their source_document_ids
    API->>PG: which of those documents can this role read now? (exists, ready, visibility allowed)
    API->>API: HideUnreadable — an answer with any unreadable source is hidden,<br/>and so is a legacy answer whose sources were never recorded (NULL)
    API-->>B: 200 {conversation, messages: [{role, content, citations, grounded, hidden}]} — hidden ones without text or citations
```

### 44. Ask a question

`api/internal/chat/{app,infra,transport}`, `api/internal/ragclient`, `rag/src/rag/transport/grpc_server.py`,
`rag/src/rag/app/answering.py`. The answer streams end to end; nothing waits for the full text.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API (chat)
    participant PG as Postgres
    participant RAG as RAG server
    participant GW as LLM Gateway

    B->>API: POST /v1/workspaces/{ws}/conversations/{id}/messages {content}
    API->>PG: caller's role (non-member → 404), conversation owned by caller (else 404)
    API->>API: trim the question, length limit (else 400 invalid_question)
    API->>PG: earlier messages, then which source documents the caller can read now (flow 43)
    API->>API: leave out hidden answers and unanswered questions, keep the last 10 as history
    API->>PG: INSERT question, UPDATE conversation updated_at (and title from the first question)
    API->>RAG: gRPC Answer {workspace, visibilities for the role, question, history, request id}<br/>+ authorization: Bearer RAG service token
    RAG->>GW: safety check of the question (flow 66), refused → 400 question_blocked
    RAG->>RAG: retrieve (flow 45)
    RAG-->>API: sources [{number, document, title, page, section, snippet}]
    API-->>B: 200 text/event-stream — event: sources
    alt no source
        RAG-->>API: delta "not enough information" (question's language), done []
    else sources found
        RAG->>GW: POST /v1/chat/completions stream (system rules, history, numbered sources, question)
        loop as the model writes
            GW-->>RAG: chunk
            RAG-->>API: delta
            API-->>B: event: delta
        end
        RAG->>GW: groundedness check of the answer against its cited sources (flow 66)
        RAG-->>API: done {cited: [1, 3], support}
    end
    API->>PG: INSERT answer (citations = cited sources, grounded = cites any, support,<br/>source_document_ids = sources + documents behind the history) — even if the browser just left
    API-->>B: event: done {message}
    alt RAG or gateway fails before the stream started
        API-->>B: JSON error — 400 question_blocked (flow 66), 409 no_model_allowed (workspace allows<br/>no provider), 429 rate_limited + Retry-After (flow 63) or 503 answer_unavailable
    else fails after events were sent
        API-->>B: event: error {code[, retry_after_s]} — only the question is stored
    else browser closes mid-answer
        B--xAPI: connection closed
        API->>RAG: cancel gRPC call
        RAG->>GW: close stream → gateway stops the provider (flow 33)
        Note over API: Only the question is stored.
    end
```

### 45. Retrieval and access check

`rag/src/rag/app/answering.py` (`Answerer.retrieve`), `domain/sparse.py`, `infra/vectors.py`,
`infra/postgres.py`. Hybrid search: [ADR 0017](../adr/0017-hybrid-search.md).

```mermaid
sequenceDiagram
    autonumber
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant Q as Qdrant
    participant PG as Postgres

    RAG->>GW: embed (previous question + question), input_type query
    RAG->>RAG: BM25 query terms (lowercased words minus stop words, weight 1 each)
    RAG->>Q: query_points, filter workspace_id = ws AND visibility IN (visibilities) AND NOT flagged
    Q->>Q: prefetch 18 by dense cosine, only scores >= RAG_MIN_SCORE (0.6)
    Q->>Q: prefetch 18 by bm25 (IDF x term weight), passages sharing a term
    Q->>Q: fuse the two rankings with RRF: sum of 1 / (60 + rank), keep 18
    Q-->>RAG: passages, best first (RAG_SEARCH_MODE=dense: the dense prefetch alone)
    RAG->>PG: SELECT id, title FROM documents WHERE workspace_id = ws AND id = ANY(found)<br/>AND status = 'ready' AND visibility = ANY(visibilities)
    RAG->>RAG: drop passages whose document is not returned (unshared or deleted moments ago,<br/>Qdrant not yet updated), keep the top 6, number them 1..n
    Note over RAG,PG: Postgres is the authority. The vector store filter only narrows the search.
```

### 46. Earlier answers after access is lost

`api/internal/chat/domain` (`HideUnreadable`), `document/app` (`Readable`). The same applies when
an admin lowers someone's role (flow 17).

```mermaid
sequenceDiagram
    autonumber
    participant C as Client's browser
    participant A as Admin
    participant API as Core API
    participant PG as Postgres

    Note over C,API: Earlier, the client asked and got an answer citing "Refund policy" (shared then).
    A->>API: PATCH document visibility internal (flow 24)
    API->>PG: update + queue index sync (flow 38)
    C->>API: GET conversation (flow 43)
    API->>PG: messages and their source dependencies
    API->>PG: which of those documents can a client read now? (exists, ready, client_common)
    API-->>C: the answer returned as hidden: no text, no citations
    C->>API: ask a follow-up (flow 44)
    API->>API: hidden answers are left out of the history sent to the model
```

### 47. Q&A evaluation

`rag/eval/run.py`, `rag/eval/corpus.py`, `rag/eval/questions.json`, run with `make rag-eval`
(add `ARGS=--ragas`). It drives the real system through the public API, like users would, and
writes a report to `rag/eval/results/`. Needs the Core API, gateway, RAG server and worker running.

```mermaid
sequenceDiagram
    autonumber
    participant E as eval/run.py
    participant API as Core API
    participant W as Ingestion worker
    participant GW as LLM Gateway

    E->>API: register + log in an admin, a staff member and a client (flows 5, 6)
    E->>API: create a workspace, invite and accept the other two (flows 11, 14, 16)
    opt --ragas or --allow-nvidia
        E->>API: PUT .../ai-settings {external_providers: ["nvidia"]} (flow 18)
    end
    loop each sample document
        E->>API: upload, complete, share the client ones (flows 19, 24)
    end
    loop until every document's index_status is indexed
        E->>API: GET .../documents (flow 21)
        W->>W: indexing (flow 39)
    end
    loop each question, as the role it names
        E->>API: start a conversation, ask (flows 42, 44) — time to first delta and to done
        opt 429 / event error rate_limited (back-to-back questions exceed the rate limit, flow 63)
            E->>E: wait the longer of retry_after and 2, 5, 10, 20 s, then ask again (counted as asked_again)
        end
        E->>E: score retrieval, citation, correctness, refusal on unanswerable,<br/>permission (a client must never see internal documents or facts)
    end
    opt --ragas
        E->>GW: Ragas scores answer relevancy and faithfulness with chat-judge (non-streamed, flow 30) and embed-local (flow 34)
    end
    E->>E: write results JSON, print the summary
```

---

### 63. A rate limit reaches the caller

`rag/src/rag/infra/gateway.py` (`RateLimitedError`), `rag/src/rag/transport/grpc_server.py`
(`_abort_for_gateway`), `api/internal/ragclient` (`RetryDelay`), `api/internal/chat/infra`
and `api/internal/mcpaccess/infra` (`classify`), both contexts' `transport`,
`web/static/app.js` (`showAnswerFailure`), `agent/src/agent/app/graph.py` (`RATE_LIMIT_RETRY`).
The gateway's per-workspace limit (flow 36) keeps its wait all the way to the caller instead
of becoming "unavailable". Decision: [ADR 0010](../adr/0010-rate-limit-errors.md).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser / MCP server
    participant API as Core API
    participant RAG as RAG server
    participant GW as LLM Gateway
    participant A as Agent

    B->>API: ask (flow 44) or MCP search (flow 53)
    API->>RAG: gRPC Answer / Search
    RAG->>GW: POST /v1/embeddings or /v1/chat/completions
    GW-->>RAG: 429 rate_limited + Retry-After: 4 (flow 36)
    RAG->>RAG: RateLimitedError(retry_after_s=4)
    RAG-->>API: status RESOURCE_EXHAUSTED + google.rpc.RetryInfo{retry_delay: 4s}
    API->>API: ragclient.RetryDelay → RateLimitedError{RetryAfter: 4s} (not logged as an error)
    alt nothing streamed yet
        API-->>B: 429 rate_limited + Retry-After: 4<br/>"… try again in 4 seconds"
    else chat stream already started
        API-->>B: event: error {code: rate_limited, retry_after_s: 4}
    end
    Note over B: Web UI: the message replaces the answer and the question goes back in the box.<br/>MCP server: a tool error with the same message, for the client's model.
    opt the caller is the agent (through the MCP server, or its own gateway call)
        A->>A: RateLimitedError: LangGraph RetryPolicy runs the step again after ~2, 4, 8 s
        alt the limit cleared
            A->>A: the step completes, the run goes on
        else still limited after 4 attempts
            A->>A: run interrupted, resumable (flow 60)
        end
    end
```
