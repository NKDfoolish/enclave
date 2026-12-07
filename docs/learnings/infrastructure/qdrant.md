# Qdrant

## 1. What it is

A vector database. It stores **points** (an ID, one or more vectors, and a JSON *payload*) and
answers "which points have vectors closest to this one?" quickly, optionally only among points
whose payload matches a filter. Enclave stores one point per document chunk, and the RAG service
uses it to find the passages most similar in meaning to a question.

## 2. How it works inside

### 2.1 The problem: nearest neighbours in many dimensions

An embedding model maps text to a vector (768 numbers for `nomic-embed-text`). Texts with
similar meaning get vectors pointing in similar directions. **Cosine similarity**, the cosine of
the angle between them, measures that; Qdrant normalizes vectors at insert, so cosine becomes a
fast dot product.

Comparing a query with every stored vector (exact *k*-NN) costs O(n·d) per query. Fine for
thousands of chunks, too slow for tens of millions. Vector databases use **approximate**
nearest-neighbour (ANN) indexes that trade a little recall for orders of magnitude of speed.

### 2.2 HNSW: a navigable small-world graph

Qdrant's index is **HNSW** (Hierarchical Navigable Small World):

- Every point is a node, linked to about `m` close neighbours (default 16).
- Nodes are also randomly promoted to sparser upper **layers**, like the express lanes of a skip
  list.
- **Search**: start at the top layer and greedily move to whichever neighbour is closer to the
  query; drop a layer and repeat. On the bottom layer, keep a candidate list of size `ef` and
  explore until it stops improving. Larger `ef` gives better recall and slower search.
- **Build**: inserting a point runs the same search to find its neighbours (`ef_construct`,
  default 100). Building is the expensive part, which is why Qdrant indexes in the background.

Recall (the share of true nearest neighbours found) is typically above 95–99% with defaults;
measure it on your data if it matters.

### 2.3 Filtering during the search

Pre-filtering (filter first, then exact search) is slow when many points match. Post-filtering
(search, then drop non-matching results) returns too few results when few match. Qdrant does
neither:

- **Payload indexes** (`keyword`, `integer`, `float`, `bool`, `geo`, `datetime`, `text`) map
  values to points.
- The **query planner** estimates how many points match the filter. If few do, it skips HNSW
  and scores those points exactly using the payload index (below `full_scan_threshold`). If many
  do, it traverses HNSW and checks the filter on each visited node.
- For keyword fields used in filters, Qdrant also adds **extra HNSW links within each payload
  value**, so the graph stays connected when a filter removes most nodes. This is called
  *filterable HNSW*.

That is why Enclave creates payload indexes on `workspace_id`, `visibility` and `document_id`
(`rag/src/rag/infra/vectors.py`): every search filters by workspace and visibility.

### 2.4 Storage: segments, WAL, optimizer

- A collection is split into **segments**. New points go to an *appendable* segment. The
  **optimizer** merges segments, removes deleted points (vacuum) and builds HNSW indexes on
  large segments in the background. Small segments are searched exactly.
- Every write is first appended to a **WAL**, so acknowledged writes survive a crash, as in
  Postgres.
- Vectors and payloads live in RAM or **on disk via mmap** (`on_disk: true`), which trades
  latency for memory.

### 2.5 Shrinking vectors: quantization

| Kind | Compression | Note |
|---|---|---|
| Scalar (int8) | 4× | small recall loss; the usual first step |
| Binary (1 bit per dimension) | 32× | fast; works well only with some models (high-dimensional, centred) |
| Product quantization | up to 64× | larger recall loss |

With quantization, the search runs on compressed vectors, then **rescores** the top candidates
with the original vectors (on disk). That keeps most of the recall with a fraction of the RAM.

## 3. How Enclave uses it

Since ADR 0017 each point has two named vectors, `dense` and `bm25` (a sparse vector with
`modifier: idf`), and search is one `query_points` call with two `prefetch` searches fused by
`FusionQuery(RRF)` — see [hybrid-search.md](../ai/hybrid-search.md).


- **One collection per embedding model**, `chunks_{alias}`. Vectors of different models are not
  comparable, so switching models builds a new collection (`make rag-reindex`, flow 41).
- **Deterministic point IDs**: `uuid5(namespace, "{document_id}:{chunk_index}")`. Re-indexing
  overwrites points instead of duplicating them. This is the same idempotency trick as the
  agent's draft ID.
- **Payload copies of permissions** (`workspace_id`, `visibility`) are only a **pre-filter**.
  After each search, the RAG server re-checks the documents in Postgres and drops anything not
  `ready` or not visible to the caller (flow 45). Qdrant can be stale for a moment after a share
  change, so it is never the authority.
- `query_points` with a filter and `limit = top_k`; results below `RAG_MIN_SCORE` (0.6) are
  dropped, so "nothing relevant" is a real answer.
- Rebuildable: Qdrant holds nothing that Postgres and object storage cannot recreate.

Field list: [database.md › Qdrant](../../database.md#qdrant).

## 4. Other features

| Feature | What | When it would help here |
|---|---|---|
| **Hybrid search** | sparse vectors (BM25/SPLADE) next to dense ones; the Query API combines them with `prefetch` and fusion (RRF) | exact terms, codes and names that embeddings blur, a known weakness (Part 4) |
| **Named vectors** | several vectors per point (title, body; two models) | migrate embedding models without a second collection |
| **Multivectors** (late interaction, ColBERT) | many vectors per point, scored with MaxSim | higher-quality reranking |
| **Recommendation / discovery API** | search by positive and negative examples | "more like this document" |
| **Grouping** (`group_by`) | at most N hits per document | stop one long document crowding out others |
| **Snapshots** | consistent copy of a collection | backup and migration |
| **Distributed mode** | shards and replicas across nodes (Raft for cluster metadata) | tens of millions of chunks, high availability |
| **Multitenancy tuning** | payload index with `is_tenant: true` groups each tenant's points on disk | many workspaces with very different sizes |

## 5. Alternatives

| Option | Trade-off |
|---|---|
| **pgvector** (Postgres extension, HNSW/IVFFlat) | one system fewer, transactional with the documents table, so no stale filter. Filtering with HNSW is weaker (post-filter, which `iterative_scan` in 0.8 improves). At Enclave's scale it would work; Qdrant was chosen to learn a dedicated engine and for filtering quality ([ADR 0005](../../adr/0005-rag-and-qa.md)) |
| Elasticsearch / OpenSearch | strong keyword search plus kNN; heavier to run |
| Weaviate, Milvus | similar dedicated engines; Milvus targets very large scale |
| Pinecone, managed Qdrant Cloud | no operations; data leaves your infrastructure |
| FAISS (library) | the fastest ANN building blocks, but no server, payloads, filters or durability |

## 6. Operating it

The dashboard is at <http://localhost:6333/dashboard>.

```bash
curl -s localhost:6333/collections | jq
```

```bash
curl -s localhost:6333/collections/chunks_embed-local | jq '.result | {points_count, indexed_vectors_count, segments_count, status, payload_schema}'
```

```bash
curl -s -X POST localhost:6333/collections/chunks_embed-local/points/scroll -H 'Content-Type: application/json' -d '{"limit": 2, "with_payload": ["document_id","visibility","chunk_index"], "with_vector": false}' | jq
```

`indexed_vectors_count` below `points_count` is normal: small segments are not HNSW-indexed and
are searched exactly.

## 7. Pitfalls

- **Mixing models in one collection**: the scores become meaningless without any error.
- **Filtering on an unindexed payload field**: correct but slow, because every candidate's
  payload is checked.
- **Trusting the payload for permissions**: it is a copy and can lag; always re-check the
  source of truth.
- **Random point IDs**: re-indexing then duplicates chunks. Derive IDs from content position.
- **A fixed similarity threshold across models**: 0.6 was measured for one model; another model
  has another score distribution.

## 8. Questions to test yourself

1. Why does HNSW need upper layers, and what does `ef` trade?
2. A workspace has 50 chunks among 10 million. How does Qdrant answer a search filtered to that
   workspace?
3. Why does Enclave re-check Postgres after Qdrant already filtered by visibility?
4. What would break if point IDs were random UUIDs?
5. When would you add sparse vectors, and what does RRF fusion do?
