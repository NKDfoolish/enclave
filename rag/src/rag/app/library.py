"""Read-only access to a workspace's documents for tools (the MCP server, Part 6).

Two use cases, both under the visibilities the Core API passes for the caller:

- search: the passages most relevant to a query, with the same threshold and Postgres re-check
  as answering, but no model call;
- document_text: a whole document's text, re-parsed from the stored file.

The Core API decides who the caller is and what they may read; this module checks again that
the document belongs to the workspace, has an allowed visibility and is ready, so a bug in one
service is not enough to leak a document.
"""

from dataclasses import dataclass
from typing import Protocol

from rag.app.answering import Found, Retriever
from rag.app.indexing import FileSource, Parser
from rag.domain.answer import VISIBILITIES
from rag.domain.chunks import Section
from rag.domain.documents import DocumentRecord, FileMissingError

MAX_QUERY_CHARS = 4000
MAX_SEARCH_RESULTS = 20
MAX_DOCUMENT_CHARS = 200_000


class InvalidRequestError(ValueError):
    """Raised when a search or text request has invalid arguments."""


class DocumentUnavailableError(Exception):
    """Raised when a document does not exist for this caller.

    Wrong workspace, not visible to them, deleted or not ready all raise this one error, so a
    caller cannot probe which it was.
    """


class DocumentRecords(Protocol):
    """Reads rows of the Core API's documents table."""

    def get(self, document_id: str) -> DocumentRecord | None:
        """Return the document row, or None if it was deleted."""


@dataclass(frozen=True)
class SearchRequest:
    """A search by one caller in one workspace."""

    workspace_id: str
    visibilities: list[str]
    query: str
    limit: int
    request_id: str = ""


@dataclass(frozen=True)
class TextRequest:
    """A request for one document's text by one caller."""

    workspace_id: str
    document_id: str
    visibilities: list[str]
    max_chars: int
    request_id: str = ""


@dataclass(frozen=True)
class DocumentText:
    """A document's extracted text, possibly cut at max_chars."""

    title: str
    sections: list[Section]
    truncated: bool


class Library:
    """Search and read documents on behalf of a caller, never beyond their visibilities."""

    def __init__(
        self, retriever: Retriever, documents: DocumentRecords, files: FileSource, parse: Parser
    ):
        self._retriever = retriever
        self._documents = documents
        self._files = files
        self._parse = parse

    def search(self, request: SearchRequest) -> list[Found]:
        """Return up to request.limit readable passages for the query, best first."""
        _check_visibilities(request.visibilities)
        if not request.query.strip() or len(request.query) > MAX_QUERY_CHARS:
            raise InvalidRequestError(f"query must be 1-{MAX_QUERY_CHARS} characters")
        if not 1 <= request.limit <= MAX_SEARCH_RESULTS:
            raise InvalidRequestError(f"limit must be 1-{MAX_SEARCH_RESULTS}")
        return self._retriever.passages(
            request.workspace_id,
            request.visibilities,
            request.query,
            request.limit,
            request.request_id,
        )

    def document_text(self, request: TextRequest) -> DocumentText:
        """Return the document's text as sections, cut at request.max_chars characters."""
        _check_visibilities(request.visibilities)
        if not 1 <= request.max_chars <= MAX_DOCUMENT_CHARS:
            raise InvalidRequestError(f"max_chars must be 1-{MAX_DOCUMENT_CHARS}")
        document = self._documents.get(request.document_id)
        if (
            document is None
            or document.workspace_id != request.workspace_id
            or document.visibility not in request.visibilities
            or not document.is_searchable
        ):
            raise DocumentUnavailableError(request.document_id)
        try:
            data = self._files.read(document.storage_key)
        except FileMissingError as exc:
            raise DocumentUnavailableError(request.document_id) from exc
        sections = self._parse(document.content_type, data)
        cut, truncated = _cut(sections, request.max_chars)
        return DocumentText(document.title, cut, truncated)


def _check_visibilities(visibilities: list[str]) -> None:
    """Raise InvalidRequestError unless visibilities is a non-empty subset of the known ones."""
    if not visibilities or not set(visibilities) <= VISIBILITIES:
        raise InvalidRequestError(
            "visibilities must be a non-empty subset of internal, client_common"
        )


def _cut(sections: list[Section], max_chars: int) -> tuple[list[Section], bool]:
    """Keep sections in order until max_chars characters; report whether anything was cut."""
    kept: list[Section] = []
    remaining = max_chars
    for section in sections:
        if len(section.text) > remaining:
            if remaining > 0:
                kept.append(Section(section.text[:remaining], section.page, section.heading))
            return kept, True
        kept.append(section)
        remaining -= len(section.text)
    return kept, False
