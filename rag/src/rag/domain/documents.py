"""Documents as the RAG service sees them, and the errors its adapters raise."""

from dataclasses import dataclass


@dataclass(frozen=True)
class DocumentRecord:
    """A row of the Core API's documents table."""

    id: str
    workspace_id: str
    title: str
    content_type: str
    storage_key: str
    visibility: str
    status: str
    sha256: bytes | None

    @property
    def is_searchable(self) -> bool:
        """Only documents whose content passed the Core API's check are indexed."""
        return self.status == "ready"


@dataclass(frozen=True)
class IndexState:
    """What was last indexed for a document."""

    status: str  # "indexed" or "failed"
    embedding_model: str
    content_sha256: bytes | None
    indexed_title: str | None
    # The vector layout it was written with (rag.infra.vectors.INDEX_VERSION).
    index_version: int


class ParseError(Exception):
    """The file cannot be read as its declared type. Retrying will not help."""


class FileMissingError(Exception):
    """The stored file is gone, e.g. the document was deleted while the job waited."""


class GatewayError(Exception):
    """A model call through the LLM Gateway failed."""

    def __init__(self, message: str, retryable: bool):
        super().__init__(message)
        self.retryable = retryable


class RateLimitedError(GatewayError):
    """The workspace used up its model-call budget; a call after retry_after_s may succeed.

    Kept apart from other gateway failures so the caller can say "wait N seconds" instead of
    "unavailable".
    """

    def __init__(self, message: str, retry_after_s: int):
        super().__init__(message, retryable=True)
        self.retry_after_s = retry_after_s


class BudgetExceededError(GatewayError):
    """The workspace used up its monthly AI budget and the model has no free route.

    Retryable for the ingestion worker (the next month or a higher cap lets it through); an
    answer reports it to the member instead.
    """

    def __init__(self, message: str):
        super().__init__(message, retryable=True)
