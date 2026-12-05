# Self-hosted inference flows (vLLM)

Part 5 serves a chat model and an embedding model on Enclave's own GPU with vLLM, behind the
same LLM Gateway as every other provider. Nothing outside the gateway knows where a model runs:
the RAG service asks for an alias (`chat-selfhosted`, `embed-selfhosted`), and the catalog maps
it to the `vllm-chat` / `vllm-embed` providers. Runbook: [inference/README.md](../../inference/README.md).
Decisions: [ADR 0007](../adr/0007-self-hosted-inference.md). Concepts and measurements:
[Part 5 learnings](../learnings/part-5-inference.md). Index of all flows: [README.md](README.md).

- [48. Self-hosted model call](#48-self-hosted-model-call)
- [49. Switch the RAG service to self-hosted models](#49-switch-the-rag-service-to-self-hosted-models)
- [50. Benchmark a model server](#50-benchmark-a-model-server)

---

### 48. Self-hosted model call

`gateway/catalog.json` (providers `vllm-chat`, `vllm-embed`), `inference/compose.gpu.yaml`.
The gateway side is flow 29 (or 34 for embeddings) with an internal provider: no workspace
approval is needed, because the content never leaves Enclave. The vLLM side is what Part 5 is
about: one engine loop serves many requests at once.

```mermaid
sequenceDiagram
    autonumber
    participant RAG as RAG service
    participant GW as LLM Gateway
    participant T as SSH tunnel (laptop:8000 → GPU host)
    participant API as vLLM OpenAI server
    participant S as vLLM scheduler + engine
    participant GPU as GPU (weights + KV cache)

    RAG->>GW: POST /v1/chat/completions {model: chat-selfhosted, stream: true}
    GW->>GW: alias → route vllm-chat / enclave-chat (internal: no AI-settings approval needed)
    GW->>T: POST {base_url}/chat/completions, Authorization: Bearer VLLM_API_KEY
    T->>API: same request on 127.0.0.1:8000
    API->>API: check --api-key, apply the chat template, tokenize
    API->>S: add the request to the waiting queue
    loop every engine step (a few ms)
        S->>S: continuous batching: admit waiting requests while KV-cache blocks are free
        S->>GPU: prefill new prompts (reusing cached blocks of the shared system-prompt prefix)
        S->>GPU: decode one token for every running request in one batched forward pass
        GPU-->>S: next tokens
        S-->>API: new text per request
        API-->>T: SSE data: {choices: [{delta: {content}}]}
        T-->>GW: chunk
        GW-->>RAG: chunk (first-token timeout and usage accounting as in flow 29)
    end
    alt request finished (stop token or max_tokens)
        S->>S: free its KV-cache blocks, the next waiting request can start
    else KV cache full
        S->>S: preempt the newest request (recompute it later), keep the others running
    end
    Note over GW,API: GPU host down or tunnel closed: connection refused before output. chat-selfhosted has no fallback route, so the caller gets 502 (flow 31). Deliberate: a benchmark must not silently measure another model.
```

### 49. Switch the RAG service to self-hosted models

Environment settings `RAG_EMBEDDING_MODEL`, `RAG_CHAT_MODEL`, `VLLM_*` (see `.env.example`),
`rag/src/rag/infra/vectors.py` (`collection_name`), `make rag-reindex` (flow 41). Each
embedding model gets its own Qdrant collection, so switching never mixes vectors of two models.

```mermaid
sequenceDiagram
    autonumber
    actor Op as Operator
    participant GW as LLM Gateway
    participant W as RAG worker
    participant Q as Qdrant
    participant R as RAG server

    Op->>Op: start the GPU host and the SSH tunnel (inference/README.md)
    Op->>GW: restart with VLLM_API_KEY set → vllm-chat, vllm-embed enabled (flow 28)
    Op->>W: restart with RAG_EMBEDDING_MODEL=embed-selfhosted
    W->>Q: ensure collection chunks_embed-selfhosted (1024 dimensions for bge-m3)
    Op->>W: make rag-reindex — every ready document queued again (flow 41)
    loop each document
        W->>GW: embed passages with embed-selfhosted
        W->>Q: upsert into chunks_embed-selfhosted
    end
    Op->>R: restart with RAG_EMBEDDING_MODEL=embed-selfhosted, RAG_CHAT_MODEL=chat-selfhosted, RAG_MIN_SCORE measured for bge-m3
    Op->>Op: make rag-eval — quality, citations, refusals, permission probes (flow 47)
    Note over Q: chunks_embed-local stays untouched, so switching back is a restart, not a re-index.
```

### 50. Benchmark a model server

`inference/benchmark/` (`make inference-bench`). The benchmark calls the model server directly,
not through the gateway, so the gateway's per-workspace rate limit (flow 36) does not cap the
measured throughput.

```mermaid
sequenceDiagram
    autonumber
    participant B as benchmark (python -m benchmark)
    participant M as Model server (vLLM, or Ollama stand-in)

    B->>B: read the key from the variable named by --api-key-env (never from the command line)
    B->>M: warm-up chat request (not measured)
    loop each concurrency level (e.g. 1, 4, 16)
        par up to N requests in flight
            B->>M: POST /chat/completions, stream, temperature 0, include_usage
            M-->>B: first chunk: record time to first token
            M-->>B: remaining chunks and usage: record total time and output tokens
        end
        B->>B: p50/p95 TTFT and latency, decode tok/s per request, total tok/s, requests/s
    end
    opt --embed-model given
        B->>M: POST /embeddings, batches of 32 passages
        B->>B: passages/s
    end
    B->>B: $/M output tokens = GPU $/hour ÷ (tok/s × 3600) × 10⁶, break-even vs the API price
    B-->>B: Markdown report on stdout, raw samples to the --out JSON file
```
