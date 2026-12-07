"""Runs the RAG gRPC server: `python -m rag.main`."""

import logging
import os
import signal

import redis
from psycopg_pool import ConnectionPool

from rag import config as settings
from rag.app.answering import Answerer, Retriever
from rag.app.library import Library
from rag.infra.answer_cache import CachedAnswers
from rag.infra.gateway import Gateway
from rag.infra.parsing import parse_document
from rag.infra.postgres import Documents
from rag.infra.storage import ObjectStore
from rag.infra.telemetry import serve_metrics, setup_logging, setup_tracing
from rag.infra.vectors import VectorStore
from rag.transport.grpc_server import build_server

log = logging.getLogger("rag")


def main() -> None:
    """Run the gRPC server until SIGINT or SIGTERM."""
    setup_logging()
    config = settings.load()
    flush_traces = setup_tracing("rag")
    serve_metrics(config.metrics_listen)

    service_token = os.environ.get("RAG_SERVICE_TOKEN")
    if not service_token:
        raise settings.ConfigError("RAG_SERVICE_TOKEN is required")

    pool = ConnectionPool(config.database_url, min_size=1, max_size=10, open=True)
    gateway = Gateway(
        config.gateway_url,
        config.gateway_token,
        config.embedding_model,
        config.chat_model,
        config.max_answer_tokens,
        guard_model=config.guard_model,
    )
    vectors = VectorStore(
        config.qdrant_url, config.embedding_model, config.search_mode, config.min_score
    )
    cache = None
    if config.answer_cache_ttl_s > 0:
        cache = CachedAnswers(redis.Redis.from_url(config.redis_url), config.answer_cache_ttl_s)
    documents = Documents(pool)
    answerer = Answerer(
        embedder=gateway,
        chat=gateway,
        search=vectors,
        access=documents,
        top_k=config.top_k,
        guard=gateway if config.guard_model else None,
        cache=cache,
        model=config.chat_model,
    )
    # The MCP tools (Part 6): the same retrieval rules, plus whole-document text from storage.
    library = Library(
        retriever=Retriever(gateway, vectors, documents),
        documents=documents,
        files=ObjectStore(
            config.objectstore_endpoint,
            config.objectstore_bucket,
            config.objectstore_access_key,
            config.objectstore_secret_key,
            config.objectstore_region,
        ),
        parse=parse_document,
    )

    server, port = build_server(config.grpc_listen, answerer, service_token, library)
    server.start()
    log.info(
        "rag gRPC server listening on port %d (embedding %s, chat %s, guard %s, search %s)",
        port,
        config.embedding_model,
        config.chat_model,
        config.guard_model or "off",
        config.search_mode,
    )

    # Stop gracefully on Ctrl+C or container stop, letting in-flight calls finish.
    def shutdown(signum, _frame):
        """Stop the server, letting running calls finish for a few seconds."""
        log.info("received signal %d, shutting down", signum)
        server.stop(grace=5)

    signal.signal(signal.SIGINT, shutdown)
    signal.signal(signal.SIGTERM, shutdown)
    server.wait_for_termination()
    pool.close()
    flush_traces()


if __name__ == "__main__":
    main()
