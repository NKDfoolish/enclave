# ADR 0017: Hybrid search (embeddings + BM25, fused by RRF); no reranker yet

- Status: accepted
- Date: 2026-12-07

## Context

Retrieval used one dense embedding per chunk (`nomic-embed-text` through `embed-local`) and a
cosine threshold (`RAG_MIN_SCORE` 0.6). The evaluation showed the known weakness of embeddings:
"How often do Pro customers get free machine cleaning?" (English) never found the Vietnamese
warranty section that answers it ("Khách hàng gói Pro được vệ sinh máy miễn phí mỗi 6 tháng"):
the shared word is the plan name, "Pro", and a small embedding model does not carry it across
languages. Exact terms — plan names, codes, numbers, people — are what keyword search is for.

The plan also asked for a reranker: a model that reads (question, passage) pairs and reorders
the candidates.

## Decision

1. **Every chunk gets a second, sparse vector** of BM25 term weights (`rag/domain/sparse.py`):
   terms are `\w+` runs, lowercased and NFC-normalized (so Vietnamese diacritics survive), minus
   a short English and Vietnamese stop-word list; ids are CRC-32 hashes; weights are BM25's
   term-frequency part with K1 = 1.2, B = 0.75. Qdrant multiplies by each term's IDF at query
   time (`Modifier.IDF`), computed from the stored vectors.
2. **One query, two searches, fused in Qdrant**: a dense prefetch (cosine ≥ `RAG_MIN_SCORE`) and
   a sparse prefetch, both with the workspace / visibility / injection filter, merged with
   reciprocal rank fusion (RRF, k = 60). RRF uses ranks only, so the two scores need no common
   scale. Postgres still re-checks access afterwards (flow 45).
3. **A new collection layout**: named vectors `dense` and `bm25` in `chunks_{alias}_hybrid`;
   `document_index.index_version` (migration 00014) records the layout, so `make rag-reindex`
   re-embeds documents written with version 1. The old `chunks_{alias}` collection can be deleted
   once the re-index has finished.
4. **`RAG_SEARCH_MODE=hybrid|dense`** (default hybrid) keeps the dense-only path for measuring.
5. **No reranker in the request path.** Measured, not adopted (below).

### Measured (rag-eval, 26 answerable + 8 unanswerable questions, local models)

| | dense only | hybrid, no stop words | hybrid (adopted) |
|---|---|---|---|
| expected document among the sources | 25/26 | 26/26 | 26/26 |
| expected document ranked first | 25/26 | — | 25/26 |
| correct fact in the answer | 24/26 | 25/26 | 25/26 |
| unanswerable questions declined | 8/8 | 7/8 | 7/8 |
| sources given to the model (mean) | 1.9 | ~6 | 3.2 |
| time to first token, p50 | 0.54 s | 0.93 s | 0.69 s |

- Hybrid fixes the cross-language question (c16 now cites the warranty document).
- Without stop words every chunk containing "you" or "do" was a keyword hit, and since RRF ranks
  by position, such hits reached the model: six sources every time and a slower first token. The
  stop-word list fixed that.
- The one unanswerable question now answered, "What payment methods do you accept?", matches
  "payment" in the refunds section; the model replied that refunds go to the original payment
  method. True and cited, but not what was asked: the price of keyword recall.
- Differences of one question are within run-to-run noise of a 3B chat model (c07 and c14 lost
  their citation markers in one run and not in another). The corpus has 19 chunks; hybrid
  search pays off more with many documents and exact identifiers.

**Reranker probe** (`rag/eval/rerank_probe.py`): Granite Guardian, already served for the
guardrails, scores "is this context relevant to the question?" with log probabilities. Over every
searchable chunk for every question it put the expected document first in 23/26 questions
(hybrid: 25/26), cost about 3.2 s per question for 18 chunks with 4 parallel calls (about 170 ms
per pair), and its scores did not separate answerable from unanswerable questions (the best
chunk scored 0.71 for an unanswerable question, 0.49 for an answerable one). Through the gateway it would also
spend one rate-limit token per passage. A reranker earns its cost on large candidate sets with a
real cross-encoder (e.g. `bge-reranker-v2-m3`), served next to vLLM (Part 5) behind a gateway
`/v1/rerank` endpoint that counts one request per question; that is the next step if retrieval
quality becomes the bottleneck.

Alternatives considered:

- **Postgres full-text search (`tsvector`) next to Qdrant**: keyword search where the access
  check already runs, but two searches in two stores and fusion in Python; and Postgres has no
  Vietnamese text-search configuration.
- **A learned sparse model (SPLADE, BGE-M3 sparse)**: better than BM25 (it expands terms), but a
  model to serve; BM25 needs none.
- **Weighted fusion of normalized scores** (e.g. 0.7 dense + 0.3 BM25): needs score
  normalization per query and tuning; RRF is parameter-free and robust.
- **fastembed's `Qdrant/bm25`**: the same idea packaged, with a Snowball stemmer, but adds
  onnxruntime and a model download; twenty lines of code do the same here.

## Consequences

- Every chunk stores a few dozen (term, weight) pairs more; search runs two prefetches.
- The search `score` returned to MCP clients is the RRF score in hybrid mode (about 0.016 to
  0.033): only the order means something.
- No stemming: "methods" does not match "method". Acceptable for now; a stemmer would have to
  handle both languages.
- Changing the tokenizer or stop words changes the stored term ids: bump `INDEX_VERSION` in
  `rag/infra/vectors.py` and run `make rag-reindex`.
- Flows: [39](../flows/indexing.md#39-indexing-a-document), [41](../flows/indexing.md#41-re-index-every-document),
  [45](../flows/chat.md#45-retrieval-and-access-check).
