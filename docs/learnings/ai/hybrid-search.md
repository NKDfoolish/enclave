# Hybrid search: embeddings and keywords together

Enclave's retrieval runs two searches in one Qdrant query and merges them
([ADR 0017](../../adr/0017-hybrid-search.md), flow 45). This page explains the pieces and what
the measurements showed.

## 1. Why one kind of search is not enough

| | Dense (embeddings) | Sparse (keywords, BM25) |
|---|---|---|
| Matches | meaning: "refund period" finds "returns within 14 days" | shared words: "Pro" finds "gói Pro" |
| Fails on | exact identifiers, rare names, numbers, codes, small models across languages | synonyms, paraphrases, other languages with no shared word |
| Needs | an embedding model at index and query time | a tokenizer, no model |
| Score | cosine similarity, 0–1, comparable across queries | unbounded sum, only comparable within one query |

They fail on different questions, which is why combining them helps: a passage either search
finds can reach the model.

## 2. BM25 in five lines

For each term *t* the query and a passage share:

    score += IDF(t) * tf * (k1 + 1) / (tf + k1 * (1 - b + b * len / avg_len))

- **tf** — how often *t* occurs in the passage. The fraction *saturates*: the 10th "refund"
  adds much less than the 2nd (k1 = 1.2 controls how fast).
- **len / avg_len** — a long passage that mentions *t* once is less about *t* than a short one
  (b = 0.75 controls how much length counts).
- **IDF(t) = ln(1 + (N - n + 0.5) / (n + 0.5))** — *n* of *N* passages contain *t*. "Pro" in
  3 of 19 chunks is worth much more than "coffee" in 15.

In Enclave the passage side (tf and length) is computed in `rag/domain/sparse.py` and stored as
a sparse vector; Qdrant's `IDF` modifier computes IDF from the collection when the query runs.
That split matters: IDF changes every time a document is added, and keeping it server-side means
nothing has to be re-written when it does.

**A sparse vector** is just `{term_id: weight}` for the terms present: a 4-billion-dimension
vector with a few dozen non-zeros. Term ids are CRC-32 hashes of the words, stable across
processes (Python's `hash()` is randomized per run, so it cannot be stored).

## 3. Tokenizing two languages

- `\w+` in Python 3 is Unicode-aware: "bảo", "hành", "tháng" are words.
- **NFC normalization** first: "à" can be one code point or "a" plus a combining accent; both
  must give the same term.
- Vietnamese is written in syllables separated by spaces, so "bảo hành" becomes two terms. A
  query "bảo hành" still matches both; phrase order is lost, as in any bag-of-words model.
- **Stop words** are removed. This turned out to be essential with RRF (next section): without
  them, every passage containing "you" was a keyword hit for every question with "you".
- No stemming: "methods" ≠ "method". English stemmers (Snowball) exist; Vietnamese barely
  inflects. A gap accepted for now.

## 4. Fusing two rankings: reciprocal rank fusion

Cosine scores (0–1) and BM25 scores (0–∞) cannot be added. **RRF** ignores scores and uses
positions:

    RRF(passage) = Σ over the rankings  1 / (k + rank),   k = 60

A passage first in both lists scores 2/61 ≈ 0.033; first in one and absent from the other,
1/61 ≈ 0.016. k = 60 (from the original paper, Cormack et al., 2009) flattens the difference
between ranks 1 and 5, so neither list dominates.

The catch learned here: because only ranks count, the *best* keyword hit gets a high RRF score
even when its BM25 score is tiny (it matched one common word). Thresholds must therefore be
applied *before* fusion — the dense prefetch keeps only cosine ≥ 0.6 — and noise kept out of the
sparse side (stop words).

Qdrant runs it all in one request: two `prefetch` searches with the same filter, then
`query=FusionQuery(fusion=RRF)`. Other stores do the same with different names (Elasticsearch
`rrf` retriever, Weaviate `hybrid`, pgvector + `tsvector` with fusion in SQL).

## 5. Rerankers

A **bi-encoder** (the embedding model) encodes question and passage separately — fast, so it
can search millions of passages, but the two never "see" each other. A **cross-encoder**
(reranker) reads question and passage *together* and outputs one relevance score — much more
accurate, but one model call per pair, so it is used on the top 20–100 candidates only.

| Kind | Example | Cost per pair |
|---|---|---|
| Cross-encoder | `bge-reranker-v2-m3`, Cohere Rerank, Jina Reranker | ~5–20 ms on a GPU, batched |
| LLM, pointwise | ask "is this relevant? yes/no" and read the log probability | one generation step of a chat model |
| LLM, listwise | give the model all candidates, ask for an order | one long call; small models do it badly |

What was measured (ADR 0017): Granite Guardian, already running for the guardrails, used
pointwise as a reranker. It ranked the right document first in 23/26 questions — hybrid search
alone did 25/26 — at about 3 s per question, and its scores could not tell an answerable question
from an unanswerable one. Not worth it on this corpus. The lesson is general: **measure the
retriever first**; a reranker repairs a ranking, it cannot find what the first stage missed,
and on a small corpus the first stage already finds almost everything.

## 6. Measuring retrieval

`make rag-eval` reports `retrieval_hit` (expected document among the sources) and
`correct_fact`; `RAG_SEARCH_MODE=dense` reproduces the old behaviour for an A/B comparison.
Standard metrics for larger test sets: **recall@k** (did the right passage make the top k),
**MRR** (mean of 1/rank of the first right passage) and **nDCG** (graded relevance, position
discounted). With 26 questions, one question is 4 points: treat differences of one or two
questions as noise and look at *which* questions changed.

## 7. Questions to test yourself

1. Why is IDF computed by Qdrant and not stored in the sparse vectors?
2. A query "What is the refund policy?" has the stop words removed. Which terms are left, and
   which chunks would BM25 rank first in the evaluation corpus?
3. Why does RRF make stop words more harmful than a weighted sum of scores would?
4. Where would you put a reranker in flow 45, and what would you do with `RAG_MIN_SCORE`?
5. The tokenizer changes. What must happen to the documents already indexed, and how does the
   worker know?
