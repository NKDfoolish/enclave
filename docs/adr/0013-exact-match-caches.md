# ADR 0013: Exact-match caches for embeddings (gateway) and first-question answers (RAG), in Redis

- Status: accepted
- Date: 2026-12-06

## Context

Every embedding and every answer was computed from scratch. Two kinds of repetition are common:

- **Embeddings.** `make rag-reindex`, a re-upload of the same file, a title change (which
  re-embeds every chunk, since the title is part of the embedding text) or a provider outage
  that makes the worker retry: most chunk texts were embedded before. Questions repeat too.
- **Answers.** In a company workspace, many people ask the same first question ("how many days
  to return a product?") over the same documents.

On a laptop the cost is time and battery; with an external provider, money; for a GPU, capacity.

## Decision

**Exact-match only, keyed by everything the result depends on, in Redis with a TTL.**

1. **Embedding cache in the gateway** (`gateway:embcache:{workspace}:{sha256}`). The hash covers
   provider, provider model, input type and the exact text the provider receives (after
   redaction and the route's prefix). Inputs are looked up one by one: only the misses go to the
   provider, and only a request with a miss takes a rate-limit token (a fully cached request
   costs nothing to protect). Vectors are stored as float32 bytes. TTL 7 days
   (`GATEWAY_EMBEDDING_CACHE_TTL`, `0` turns it off).
2. **Answer cache in the RAG service** (`rag:answer:{workspace}:{sha256}`), for a question
   without history. The hash covers the normalized question (case, spaces, trailing
   punctuation), every retrieved source exactly as the model sees it, the chat alias and the
   system prompt's version. The safety check and retrieval with the access re-check run before
   the lookup, every time. Answers marked unsupported are not stored. TTL 1 day
   (`RAG_ANSWER_CACHE_TTL_S`).
3. **Both are scoped to the workspace** and **fail open**: Redis unreadable means compute as if
   nothing were cached.

Because the key contains every input, nothing is ever invalidated: an edited document has new
chunk text, so new keys; old entries expire.

Alternatives considered:

- **Semantic cache** (embed the question, reuse the answer of a *similar* past question above a
  similarity threshold; GPTCache, Redis LangCache). Hits far more often, but "how many days to
  return" and "how many days to return a *sale item*" are close in embedding space and have
  different answers. A wrong cached answer is worse than a slow right one; exact match first.
- **Caching in the Core API** (by question text). It would skip retrieval, and with it the
  access re-check: a client could get an answer built from an internal document a staff member
  asked about. The cache sits after retrieval for that reason.
- **Provider-side prompt caching** (Anthropic `cache_control`, OpenAI automatic prefix caching).
  It reuses the model's computation of a shared prefix (the system prompt) and cuts cost, not
  calls; it needs those providers' keys, left for later. vLLM's automatic prefix caching does the
  same for the self-hosted route.
- **A cache across workspaces** (same text, same vector). Saves more, but a hit tells one tenant
  that another embedded the same text (a timing side channel), so keys stay per workspace.
- **Postgres or an in-process LRU.** Postgres is the source of truth and should not hold
  throwaway data; an in-process cache is lost on restart and not shared by several instances.

## Consequences

- Re-indexing unchanged documents and repeating first questions cost no model calls; measured in
  the [caching learnings](../learnings/ai/caching.md#4-measured).
- Redis holds more: about 3 KB per distinct chunk and model for 7 days, and the text of cached
  answers for a day. Cached answers are as sensitive as stored conversation messages and stay in
  the workspace's key space; Redis must be treated as holding customer data.
- `llm_usage` no longer has a row for a fully cached embedding request; cache hits are counted
  by `gateway_embedding_cache_inputs_total` and `rag_answer_cache_total` instead.
- A cached answer is replayed in one piece (no token-by-token stream).
- Flows: [69](../flows/operations.md#69-embedding-cache), [70](../flows/operations.md#70-answer-cache).
