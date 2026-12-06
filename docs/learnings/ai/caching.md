# Caching model calls: exact match, keyed by everything the result depends on

Decision: [ADR 0013](../../adr/0013-exact-match-caches.md). Flows:
[69](../../flows/operations.md#69-embedding-cache), [70](../../flows/operations.md#70-answer-cache).

## 1. What it is

A cache keeps a computed result so the same request later is answered without recomputing it.
For model calls the computation is the expensive part (hundreds of milliseconds to seconds, and
money per token), so even a modest hit rate pays. The hard part is never storing; it is
**deciding when two requests are "the same"** and **when a stored result is no longer right**.

## 2. How it works inside

### 2.1 The key is the whole input

A model call is a function: same model, same input, same parameters → (for embeddings exactly,
for chat at temperature 0 almost) the same output. So the safe key is a hash of everything that
goes into the call:

| Cache | What the key hashes | Why each part |
|---|---|---|
| embeddings (gateway) | provider, provider model, input type, the exact provider input | another model or another prefix (`search_query:` vs `search_document:`) gives another vector; redaction changes the text |
| answers (RAG) | normalized question, every source (number, document, title, page, section, text), chat alias, prompt version | the model's prompt is built from exactly these; a new system prompt changes answers |

Plus the **workspace**, in both. Not for correctness (the same text gives the same vector in any
workspace) but for isolation: if a cache is shared, a fast response tells tenant B that tenant A
already embedded that exact text. That is a **timing side channel**, the same class as the
cross-user cache attacks on CPU caches and CDNs. Per-tenant keys close it at the cost of fewer
hits.

### 2.2 No invalidation needed when the key is complete

"There are only two hard things in computer science: cache invalidation and naming things."
The classic trap is keying on an identifier (`document 42`) and having to delete the entry when
document 42 changes. Here, the key holds the content itself (its hash), so a changed document
produces different keys, and the old entries are simply never asked for again; the **TTL**
reclaims their memory. This is **content addressing**, the idea behind git objects and Docker
layers.

The TTL then only bounds memory and staleness *outside* the key (a provider silently updating a
model behind the same name).

### 2.3 Where to put the cache: after the access check

The answer cache sits **after** retrieval and the Postgres access re-check, not in the Core API
in front of everything. Caching on the question alone would hand a client an answer a staff
member got from internal documents. Rule: **a cache must sit behind every decision that depends
on who is asking**, or the caller's identity must be part of the key. Here the retrieved sources
already reflect the caller's visibility, and they are in the key.

### 2.4 What not to cache

- **Follow-up questions**: the conversation is part of the prompt; the key would almost never
  repeat, and every miss costs a write.
- **Answers flagged unsupported**: caching a bad answer makes it permanent for a day. Not storing
  it lets the next asking try again.
- **Failures and partial answers**: only a finished answer is written.

### 2.5 Fail open

A cache is an optimisation. If Redis cannot be read or written, the request is computed as if
the cache were empty, and a warning is logged. Compare the rate limiter, which fails *closed*:
without it nothing stops one workspace from running up cost, while without a cache only speed
is lost.

### 2.6 Partial hits for batches

An embedding request carries up to 256 inputs. The gateway looks them up with one `MGET`, sends
only the misses to the provider, writes the new vectors with one pipelined `SET` batch, and
reassembles the answer in input order. A fully cached request takes no rate-limit token and adds
no `llm_usage` row: nothing was spent.

### 2.7 Exact match vs semantic cache

A **semantic cache** embeds the question and reuses the answer of the nearest past question
above a similarity threshold. It hits far more often ("refund window?" ≈ "how long can I return
items?"), but near-duplicates can differ in exactly the word that matters ("...a *sale* item?"),
and the threshold trades wrong answers for hits. In a Q&A system over company policy, a wrong
answer delivered fast is worse than a right one delivered in 5 s. Start exact; add semantic
caching only with an evaluation that measures wrong hits.

### 2.8 Prompt (prefix) caching is a different thing

Providers and inference servers cache the model's **internal state** (the attention key/value
tensors) for a prompt prefix they have seen, so a long shared system prompt is not recomputed:
Anthropic's `cache_control` blocks, OpenAI's automatic prefix caching, vLLM's
`--enable-prefix-caching`. It lowers cost and time-to-first-token but still runs the model. It
complements a response cache: one avoids recomputing a prefix, the other avoids the call.

## 3. How Enclave uses it

| Piece | Code |
|---|---|
| embedding key | `gateway/internal/llm/domain/embedding.go` `EmbeddingCacheKey` |
| lookup, partial batch, rate limit only on a miss | `gateway/internal/llm/app/service.go` `Embed`, `cachedVectors`, `storeVectors` |
| Redis storage, float32 bytes | `gateway/internal/llm/infra/embeddingcache.go` |
| answer key, normalization, prompt version | `rag/src/rag/domain/answer.py` `answer_cache_key`, `normalized_question`, `PROMPT_VERSION` |
| lookup and store around generation | `rag/src/rag/app/answering.py` `Answerer.answer` |
| Redis storage, JSON | `rag/src/rag/infra/answer_cache.py` `CachedAnswers` |
| settings | `GATEWAY_EMBEDDING_CACHE_TTL` (7 days), `RAG_ANSWER_CACHE_TTL_S` (1 day); `0` turns either off |

Metrics: `gateway_embedding_cache_inputs_total{result}`, `rag_answer_cache_total{result}`. The
question span carries `enclave.answer_cached`.

## 4. Measured

Laptop (Apple M4), Ollama, `embed-local` (nomic-embed-text) and `chat-fast` (llama3.2:3b), Redis
in Docker:

| What | Cold | Cached |
|---|---|---|
| 30 corpus paragraphs, one embedding request | 1120 ms, 1149 tokens | 9–10 ms, 0 tokens |
| "How many days do I have to return a product for a refund?" (client, full answer) | 5.43 s | 0.29–0.30 s |

The cached answer still costs about 0.3 s: two safety checks, the question's embedding (itself
cached on a repeat) and the vector search with the access re-check. Those are on purpose.

## 5. Other features (not used yet)

- **Semantic cache** with an evaluated threshold (section 2.7); Redis can do the vector search
  itself (Redis Query Engine) or reuse Qdrant.
- **Caching the question's embedding at the RAG side** is redundant: the gateway already does it.
- **Stale-while-revalidate**: serve a cached answer and refresh it in the background.
- **Negative caching** of "not enough information" answers (today they cost no model call anyway).
- **Prefix caching** on vLLM for the self-hosted route, and Anthropic prompt caching once that
  provider is used.
- **Redis eviction policy** `allkeys-lru` with a `maxmemory`, so caches cannot push out the
  rate-limit and revocation keys; better, a separate Redis for caches in production.

## 6. Alternatives

| Option | Why not here |
|---|---|
| Cache in the Core API by question | skips the access check (section 2.3) |
| Cross-workspace cache | timing side channel between tenants |
| In-process LRU | lost on restart, not shared between instances |
| Postgres table | the source of truth should not hold throwaway data; slower than Redis |
| GPTCache, LangChain caches, Redis LangCache | semantic by default; a library for a few lines of code |

## 7. Operating it

```bash
docker compose exec redis redis-cli -p 6379 --scan --pattern 'gateway:embcache:*' | head
docker compose exec redis redis-cli -p 6379 --scan --pattern 'rag:answer:*' | wc -l
docker compose exec redis redis-cli -p 6379 TTL rag:answer:<key>
```

- Empty a cache: `redis-cli --scan --pattern 'rag:answer:*' | xargs redis-cli DEL` (they are
  only caches).
- Turn one off: `GATEWAY_EMBEDDING_CACHE_TTL=0`, `RAG_ANSWER_CACHE_TTL_S=0`.
- Hit rate in Prometheus:
  `sum(rate(rag_answer_cache_total{result="hit"}[1h])) / sum(rate(rag_answer_cache_total[1h]))`.

## 8. Pitfalls

- **An incomplete key** serves a wrong result silently: forgetting the input type or the prefix
  would mix query and passage vectors. List every input of the computation and hash all of it.
- **A cache in front of authorization** (section 2.3).
- **Hash collisions by concatenation**: `"ab" + "c"` and `"a" + "bc"` hash the same unless parts
  are separated (a 0 byte here) or encoded (JSON for the answer key).
- **Caching non-deterministic output as if it were deterministic**: a chat answer at temperature
  0.7 differs on each call; a cache freezes one sample. Fine for Q&A, wrong for "give me ideas".
- **Unbounded growth**: every entry has a TTL; without one, a cache is a slow memory leak.
- **Treating cached answers as harmless**: they contain document content and live in Redis,
  which then needs the same protection as Postgres.

## 9. Questions to test yourself

1. Why does a changed document never return a stale cached answer, without any delete?
2. A client and a staff member ask the same question. Can the client get the staff member's
   cached answer? Walk through the key.
3. Why does a fully cached embedding request skip the rate limit, and why is that safe?
4. What would break if the key left out `input_type`?
5. When would you add a semantic cache, and how would you measure that it is safe?
6. Why is the rate limiter fail-closed and the cache fail-open?
