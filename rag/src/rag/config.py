"""Settings for the RAG service and its ingestion worker, read from environment variables.

Every problem is collected and reported at once, so a misconfigured process fails at startup
instead of on the first document or question.
"""

import os
from dataclasses import dataclass

from rag.infra.vectors import HYBRID, SEARCH_MODES


class ConfigError(Exception):
    """Raised when the environment holds missing or invalid settings."""

    pass


@dataclass(frozen=True)
class Config:
    """Settings for the RAG service and worker, read from the environment."""

    grpc_listen: str
    # Where Prometheus scrapes this process; the server and the worker need different ports.
    metrics_listen: str
    worker_metrics_listen: str
    database_url: str
    redis_url: str
    qdrant_url: str
    # The LLM Gateway's OpenAI-format base URL, e.g. http://localhost:8090/v1.
    gateway_url: str
    gateway_token: str
    # Gateway aliases. Changing the embedding model means re-indexing every document.
    embedding_model: str
    chat_model: str
    # The safety model's alias ("guard-local"). Empty turns the question and answer checks off.
    guard_model: str
    # How many passages the model sees, and the lowest cosine similarity worth showing it.
    top_k: int
    min_score: float
    # "hybrid" (embeddings and BM25 keywords, fused) or "dense" (embeddings only).
    search_mode: str
    max_answer_tokens: int
    # How long a finished first-question answer is reused, in seconds; 0 turns the cache off.
    answer_cache_ttl_s: int
    objectstore_endpoint: str
    objectstore_bucket: str
    objectstore_access_key: str
    objectstore_secret_key: str
    objectstore_region: str


def load() -> Config:
    """Read the config and raise ConfigError listing every invalid setting at once."""
    errors: list[str] = []

    def required(key: str) -> str:
        """Return the variable key, recording an error if it is empty."""
        value = os.environ.get(key, "")
        if not value:
            errors.append(f"{key} is required")
        return value

    def number(key: str, default: str, parse):
        """Return key parsed with parse, recording an error and using default if invalid."""
        raw = os.environ.get(key, default)
        try:
            return parse(raw)
        except ValueError:
            errors.append(f"{key}: {raw!r} is not a number")
            return parse(default)

    config = Config(
        grpc_listen=os.environ.get("RAG_GRPC_LISTEN", "127.0.0.1:50051"),
        metrics_listen=os.environ.get("RAG_METRICS_LISTEN", "127.0.0.1:9104"),
        worker_metrics_listen=os.environ.get("RAG_WORKER_METRICS_LISTEN", "127.0.0.1:9105"),
        database_url=required("DATABASE_URL"),
        redis_url=required("REDIS_URL"),
        qdrant_url=os.environ.get("QDRANT_URL", "http://localhost:6333"),
        gateway_url=os.environ.get("GATEWAY_URL", "http://localhost:8090/v1"),
        gateway_token=required("RAG_GATEWAY_TOKEN"),
        embedding_model=os.environ.get("RAG_EMBEDDING_MODEL", "embed-local"),
        chat_model=os.environ.get("RAG_CHAT_MODEL", "chat-fast"),
        guard_model=os.environ.get("RAG_GUARD_MODEL", "guard-local"),
        top_k=number("RAG_TOP_K", "6", int),
        min_score=number("RAG_MIN_SCORE", "0.6", float),
        search_mode=os.environ.get("RAG_SEARCH_MODE", HYBRID),
        max_answer_tokens=number("RAG_MAX_ANSWER_TOKENS", "4000", int),
        answer_cache_ttl_s=number("RAG_ANSWER_CACHE_TTL_S", "86400", int),
        objectstore_endpoint=required("OBJECTSTORE_ENDPOINT"),
        objectstore_bucket=os.environ.get("OBJECTSTORE_BUCKET", "enclave-documents"),
        objectstore_access_key=required("OBJECTSTORE_ACCESS_KEY"),
        objectstore_secret_key=required("OBJECTSTORE_SECRET_KEY"),
        objectstore_region=os.environ.get("OBJECTSTORE_REGION", "us-east-1"),
    )
    if config.top_k < 1:
        errors.append("RAG_TOP_K must be at least 1")
    if config.answer_cache_ttl_s < 0:
        errors.append("RAG_ANSWER_CACHE_TTL_S must not be negative")
    if not 0 <= config.min_score < 1:
        errors.append("RAG_MIN_SCORE must be between 0 and 1")
    if config.search_mode not in SEARCH_MODES:
        errors.append(f"RAG_SEARCH_MODE must be one of {', '.join(SEARCH_MODES)}")
    if errors:
        raise ConfigError("invalid config: " + "; ".join(errors))
    return config
