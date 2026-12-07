"""Keeping the search index in step with the documents table.

sync() does not take an instruction ("index this", "delete that"). It looks at the document
as Postgres has it now and makes Qdrant match: index it, refresh its visibility, or remove it.
Messages can therefore arrive twice, late or out of order, and the result is still right. A
delete that races an indexing run is caught by checking Postgres again after writing.
"""

import hashlib
import logging
from collections.abc import Callable
from dataclasses import dataclass, replace
from typing import Protocol

from rag.domain.chunks import Chunk, Section, chunk_sections, embedding_text
from rag.domain.documents import (
    DocumentRecord,
    FileMissingError,
    GatewayError,
    IndexState,
    ParseError,
)
from rag.domain.injection import looks_like_injection
from rag.domain.sparse import SparseVector, passage_vector

log = logging.getLogger("rag.indexing")


class DocumentSource(Protocol):
    """Reads document rows and stores their index state."""

    def get(self, document_id: str) -> DocumentRecord | None:
        """Return the document row, or None if it was deleted."""

    def index_state(self, document_id: str) -> IndexState | None:
        """Return how the document was last indexed, or None if never."""

    def save_index(self, document_id: str, **fields) -> None:
        """Insert or update the document's index state with the given fields."""


class FileSource(Protocol):
    """Reads uploaded files from object storage."""

    def read(self, key: str) -> bytes:
        """Return the bytes stored under key."""


# Turns a file's bytes into sections; raises ParseError for unreadable files.
Parser = Callable[[str, bytes], list[Section]]


class Embedder(Protocol):
    """Turns texts into embedding vectors with a known model."""

    embedding_model: str

    def embed(
        self, texts: list[str], input_type: str, workspace_id: str, request_id: str = ""
    ) -> list[list[float]]:
        """Return one vector per text, embedded for input_type ("query" or "passage")."""


class ChunkIndex(Protocol):
    """Stores chunk vectors and their payload in the vector database."""

    # The layout of what it writes; a document indexed with another layout is indexed again.
    index_version: int

    def ensure_collection(self, dimension: int) -> None:
        """Create the collection for vectors of this dimension if it does not exist."""

    def replace_document(
        self,
        document_id: str,
        workspace_id: str,
        visibility: str,
        chunks: list[Chunk],
        vectors: list[list[float]],
        sparse_vectors: list[SparseVector],
    ) -> None:
        """Replace all chunks of a document with the given chunks, embeddings and term weights."""

    def set_visibility(self, document_id: str, visibility: str) -> None:
        """Change the visibility stored with every chunk of a document."""

    def delete_document(self, document_id: str) -> None:
        """Delete every chunk of a document."""


@dataclass(frozen=True)
class SyncResult:
    """What one sync did to a document."""

    # "indexed", "refreshed" (only visibility changed), "removed" or "failed".
    outcome: str
    chunks: int = 0
    # Chunks that look like instructions to an AI reader; stored but never searched.
    suspected_injection: int = 0
    error: str = ""


class Indexer:
    """Keeps the vector index in step with the documents table, one document at a time."""

    def __init__(
        self,
        documents: DocumentSource,
        files: FileSource,
        parse: Parser,
        embedder: Embedder,
        index: ChunkIndex,
    ):
        self._documents = documents
        self._files = files
        self._parse = parse
        self._embedder = embedder
        self._index = index

    def sync(self, document_id: str) -> SyncResult:
        """Bring the index in line with the document.

        Raises on failures worth retrying (the gateway or a store is down); records and
        returns permanent failures.
        """
        document = self._documents.get(document_id)
        if document is None or not document.is_searchable:
            self._index.delete_document(document_id)
            return SyncResult("removed")

        state = self._documents.index_state(document_id)
        if self._is_current(state, document):
            # The embedding inputs are unchanged; refresh the visibility filter.
            self._index.set_visibility(document_id, document.visibility)
            return SyncResult("refreshed")

        try:
            chunks = self._chunks(document)
            if not chunks:
                return self._fail(document, "no text found (a scanned PDF needs OCR)")
            texts = [embedding_text(document.title, chunk) for chunk in chunks]
            vectors = self._embedder.embed(
                texts,
                input_type="passage",
                workspace_id=document.workspace_id,
            )
        except ParseError as exc:
            return self._fail(document, str(exc))
        except FileMissingError:
            # Deleted while waiting; the delete's own message removes anything left.
            return SyncResult("removed")
        except GatewayError as exc:
            if exc.retryable:
                raise
            return self._fail(document, str(exc))

        self._index.ensure_collection(len(vectors[0]))
        self._index.replace_document(
            document_id,
            document.workspace_id,
            document.visibility,
            chunks,
            vectors,
            # Keywords come from the same text as the embedding: title and heading included.
            [passage_vector(text) for text in texts],
        )

        # The document may have been deleted or unshared while it was being embedded. Writing
        # first and checking after means a stale run can never leave it searchable.
        latest = self._documents.get(document_id)
        if latest is None or not latest.is_searchable:
            self._index.delete_document(document_id)
            return SyncResult("removed")
        if latest.visibility != document.visibility:
            self._index.set_visibility(document_id, latest.visibility)

        self._documents.save_index(
            document_id,
            status="indexed",
            embedding_model=self._embedder.embedding_model,
            index_version=self._index.index_version,
            content_sha256=document.sha256,
            indexed_title=document.title,
            chunk_count=len(chunks),
        )
        suspected = sum(chunk.suspected_injection for chunk in chunks)
        if suspected:
            log.warning(
                "document %s: %d chunks look like instructions to an AI and are not searched",
                document_id,
                suspected,
            )
        log.info("indexed document %s: %d chunks", document_id, len(chunks))
        return SyncResult("indexed", chunks=len(chunks), suspected_injection=suspected)

    def record_failure(self, document_id: str, error: str) -> None:
        """Marks a document failed after its message was given up on."""
        document = self._documents.get(document_id)
        if document is not None:
            self._fail(document, error)

    def _is_current(self, state: IndexState | None, document: DocumentRecord) -> bool:
        """Return True if the index already matches this content, title, model and layout."""
        return (
            state is not None
            and state.status == "indexed"
            and state.embedding_model == self._embedder.embedding_model
            and state.index_version == self._index.index_version
            and state.content_sha256 == document.sha256
            and state.indexed_title == document.title
        )

    def _chunks(self, document: DocumentRecord) -> list[Chunk]:
        """Read the stored file, check it is the validated upload, split it and flag injections."""
        data = self._files.read(document.storage_key)
        if hashlib.sha256(data).digest() != document.sha256:
            raise ParseError("stored file differs from validated upload")
        chunks = chunk_sections(self._parse(document.content_type, data))
        return [replace(c, suspected_injection=looks_like_injection(c.text)) for c in chunks]

    def _fail(self, document: DocumentRecord, error: str) -> SyncResult:
        """Remove the document's chunks and record why it cannot be indexed."""
        log.warning("cannot index document %s: %s", document.id, error)
        self._index.delete_document(document.id)
        self._documents.save_index(
            document.id,
            status="failed",
            embedding_model=self._embedder.embedding_model,
            index_version=self._index.index_version,
            content_sha256=document.sha256,
            error=error[:500],
        )
        return SyncResult("failed", error=error)
