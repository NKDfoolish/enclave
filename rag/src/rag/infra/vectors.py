"""Chunk vectors in Qdrant.

One collection per embedding model: vectors from different models cannot be compared, so a
model change means a new collection and re-indexing (ADR 0005). Each point carries the
workspace and visibility of its document so search can filter on them; Postgres stays the
source of truth and is checked again after every search.

Each point holds two vectors (ADR 0017): "dense", the embedding, and "bm25", the passage's term
weights (rag.domain.sparse). Hybrid search runs both searches inside Qdrant and merges the two
rankings with reciprocal rank fusion (RRF): score = sum over the rankings of 1 / (60 + rank).
RRF needs no common scale between cosine similarity and BM25, which have none.
"""

import uuid

from qdrant_client import QdrantClient, models

from rag.domain.answer import Passage
from rag.domain.chunks import Chunk
from rag.domain.sparse import SparseVector

# Fixed namespace so a chunk's point ID is the same on every run: re-indexing overwrites
# points instead of adding duplicates.
_POINT_NAMESPACE = uuid.UUID("6f1c2a52-8d0e-4a3e-9a51-6f0f1b0d7c11")
_KEYWORD_FIELDS = ("workspace_id", "document_id", "visibility")
DENSE = "dense"
SPARSE = "bm25"
# Search modes: both vectors fused, or the embedding alone (to measure what hybrid adds).
HYBRID = "hybrid"
DENSE_ONLY = "dense"
SEARCH_MODES = (HYBRID, DENSE_ONLY)
# The layout of points this module writes, recorded per document in document_index: a
# document written with an older layout is embedded again. 1 = one unnamed dense vector;
# 2 = named dense + bm25 vectors, in a collection with the "_hybrid" suffix.
INDEX_VERSION = 2


def point_id(document_id: str, chunk_index: int) -> str:
    """Return a stable point ID, so re-indexing overwrites the same points."""
    return str(uuid.uuid5(_POINT_NAMESPACE, f"{document_id}:{chunk_index}"))


def collection_name(embedding_model: str) -> str:
    """Return the collection for an embedding model; each model gets its own."""
    name = "".join(c if c.isalnum() or c in "-_" else "_" for c in embedding_model)
    return f"chunks_{name}_hybrid"


class VectorStore:
    """Stores and searches chunk vectors in Qdrant.

    search_mode is HYBRID (dense and BM25, fused) or DENSE_ONLY. min_score is the lowest
    cosine similarity a dense hit may have; BM25 hits have no such floor (see search).
    """

    index_version = INDEX_VERSION

    def __init__(
        self, url: str, embedding_model: str, search_mode: str = HYBRID, min_score: float = 0.0
    ):
        if search_mode not in SEARCH_MODES:
            raise ValueError(f"search mode must be one of {SEARCH_MODES}, not {search_mode!r}")
        self._client = QdrantClient(url=url, timeout=30)
        self.collection = collection_name(embedding_model)
        self._search_mode = search_mode
        self._min_score = min_score

    def ensure_collection(self, dimension: int) -> None:
        """Create the collection on first use.

        An existing one with another dimension means the configuration changed without a new
        collection name: refuse rather than mix.
        """
        if self._client.collection_exists(self.collection):
            existing = (
                self._client.get_collection(self.collection).config.params.vectors[DENSE].size
            )
            if existing != dimension:
                raise RuntimeError(
                    f"collection {self.collection} holds {existing}-dimension vectors, "
                    f"but the embedding model returns {dimension}"
                )
            return
        self._client.create_collection(
            self.collection,
            vectors_config={
                DENSE: models.VectorParams(size=dimension, distance=models.Distance.COSINE)
            },
            # IDF: Qdrant weighs each query term by how rare it is in the collection, computed
            # from the stored vectors, so the client never has to keep corpus statistics.
            sparse_vectors_config={SPARSE: models.SparseVectorParams(modifier=models.Modifier.IDF)},
        )
        for field in _KEYWORD_FIELDS:
            self._client.create_payload_index(
                self.collection, field, field_schema=models.PayloadSchemaType.KEYWORD
            )
        self._client.create_payload_index(
            self.collection, "chunk_index", field_schema=models.PayloadSchemaType.INTEGER
        )
        self._client.create_payload_index(
            self.collection, "suspected_injection", field_schema=models.PayloadSchemaType.BOOL
        )

    def replace_document(
        self,
        document_id: str,
        workspace_id: str,
        visibility: str,
        chunks: list[Chunk],
        vectors: list[list[float]],
        sparse_vectors: list[SparseVector],
    ) -> None:
        """Write the document's chunks, then remove chunks left over from a longer version.

        Upserting first means search never sees the document missing.
        """
        points = [
            models.PointStruct(
                id=point_id(document_id, chunk.index),
                vector={
                    DENSE: vector,
                    SPARSE: models.SparseVector(indices=sparse.indices, values=sparse.values),
                },
                payload={
                    "workspace_id": workspace_id,
                    "document_id": document_id,
                    "visibility": visibility,
                    "chunk_index": chunk.index,
                    "text": chunk.text,
                    "page": chunk.page,
                    "heading": chunk.heading,
                    "suspected_injection": chunk.suspected_injection,
                },
            )
            for chunk, vector, sparse in zip(chunks, vectors, sparse_vectors, strict=True)
        ]
        self._client.upsert(self.collection, points=points, wait=True)
        self._client.delete(
            self.collection,
            points_selector=models.FilterSelector(
                filter=models.Filter(
                    must=[
                        _match("document_id", document_id),
                        models.FieldCondition(
                            key="chunk_index", range=models.Range(gte=len(chunks))
                        ),
                    ]
                )
            ),
            wait=True,
        )

    def set_visibility(self, document_id: str, visibility: str) -> None:
        """Change the visibility stored with every chunk of a document."""
        if not self._client.collection_exists(self.collection):
            return
        self._client.set_payload(
            self.collection,
            payload={"visibility": visibility},
            points=models.Filter(must=[_match("document_id", document_id)]),
            wait=True,
        )

    def delete_document(self, document_id: str) -> None:
        """Delete every chunk of a document."""
        if not self._client.collection_exists(self.collection):
            return
        self._client.delete(
            self.collection,
            points_selector=models.FilterSelector(
                filter=models.Filter(must=[_match("document_id", document_id)])
            ),
            wait=True,
        )

    def search(
        self,
        vector: list[float],
        sparse: SparseVector,
        workspace_id: str,
        visibilities: list[str],
        limit: int,
    ) -> list[Passage]:
        """Best chunks inside one workspace, among the visibilities the caller may read.

        Hybrid: up to limit dense hits at or above min_score and up to limit BM25 hits that
        share a term with the query, merged by RRF; the score is then the RRF score, and only
        the order means something. Dense only: the cosine similarity.
        """
        if not self._client.collection_exists(self.collection):
            return []
        where = _readable(workspace_id, visibilities)
        if self._search_mode == DENSE_ONLY:
            result = self._client.query_points(
                self.collection,
                query=vector,
                using=DENSE,
                query_filter=where,
                score_threshold=self._min_score,
                limit=limit,
                with_payload=True,
            )
        else:
            result = self._client.query_points(
                self.collection,
                prefetch=[
                    models.Prefetch(
                        query=vector,
                        using=DENSE,
                        filter=where,
                        score_threshold=self._min_score,
                        limit=limit,
                    ),
                    models.Prefetch(
                        query=models.SparseVector(indices=sparse.indices, values=sparse.values),
                        using=SPARSE,
                        filter=where,
                        limit=limit,
                    ),
                ],
                query=models.FusionQuery(fusion=models.Fusion.RRF),
                limit=limit,
                with_payload=True,
            )
        return [
            Passage(
                document_id=point.payload["document_id"],
                chunk_index=point.payload["chunk_index"],
                text=point.payload["text"],
                page=point.payload.get("page", 0),
                heading=point.payload.get("heading", ""),
                score=point.score,
            )
            for point in result.points
        ]

    def count(self, document_id: str) -> int:
        """Return the number of chunks stored for a document."""
        if not self._client.collection_exists(self.collection):
            return 0
        return self._client.count(
            self.collection,
            count_filter=models.Filter(must=[_match("document_id", document_id)]),
            exact=True,
        ).count


def _readable(workspace_id: str, visibilities: list[str]) -> models.Filter:
    """Return the filter for chunks of one workspace, with a readable visibility, not flagged."""
    return models.Filter(
        must=[
            _match("workspace_id", workspace_id),
            models.FieldCondition(key="visibility", match=models.MatchAny(any=visibilities)),
        ],
        # Chunks flagged as instructions to an AI reader are stored but never searched.
        must_not=[
            models.FieldCondition(key="suspected_injection", match=models.MatchValue(value=True))
        ],
    )


def _match(key: str, value: str) -> models.FieldCondition:
    """Return a Qdrant condition that key equals value."""
    return models.FieldCondition(key=key, match=models.MatchValue(value=value))
