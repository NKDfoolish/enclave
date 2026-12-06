"""Runs the ingestion worker: `python -m rag.worker`.

It takes document IDs from the Redis Stream and brings the search index in line with each
document (Indexer.sync). A message is acknowledged once handled; a failure worth retrying
leaves it pending, and Redis hands it out again after CLAIM_IDLE_MS. After MAX_DELIVERIES the
document is marked failed and the message moved to the dead-letter stream.

Several workers can run at once: the consumer group gives each message to one of them.
"""

import logging
import signal
import time

import redis
from opentelemetry import trace
from opentelemetry.trace.propagation.tracecontext import TraceContextTextMapPropagator
from prometheus_client import REGISTRY, Counter, Histogram
from psycopg_pool import ConnectionPool

from rag import config as settings
from rag.app.indexing import Indexer
from rag.infra.gateway import Gateway
from rag.infra.parsing import parse_document
from rag.infra.postgres import Documents
from rag.infra.queue import MAX_DELIVERIES, BacklogCollector, IngestQueue, Message
from rag.infra.storage import ObjectStore
from rag.infra.telemetry import serve_metrics, setup_logging, setup_tracing
from rag.infra.vectors import VectorStore

log = logging.getLogger("rag.worker")
tracer = trace.get_tracer("rag.worker")

SYNCS = Counter(
    "rag_document_syncs_total",
    "Documents handled by the worker, by outcome (the Indexer's result, or retry / dead_letter).",
    ["outcome"],
)
SUSPECTED_CHUNKS = Counter(
    "rag_suspected_injection_chunks_total",
    "Chunks indexed but kept out of search because they address an AI reader with instructions.",
)
SYNC_SECONDS = Histogram(
    "rag_document_sync_duration_seconds",
    "Time to bring one document's index in line: download, parse, embed and write.",
    buckets=(0.1, 0.5, 1, 2, 5, 10, 30, 60, 120, 300),
)


def handle(indexer: Indexer, queue: IngestQueue, message: Message) -> None:
    """Process one message from the ingestion queue.

    Never raises: every outcome ends in ack, dead letter, or a pending message that will be
    delivered again.
    """
    try:
        result = indexer.sync(message.document_id)
    except Exception as exc:  # retryable: gateway, Qdrant, storage or Postgres trouble
        trace.get_current_span().record_exception(exc)
        if message.deliveries >= MAX_DELIVERIES:
            SYNCS.labels("dead_letter").inc()
            log.error("giving up on document %s: %s", message.document_id, exc)
            indexer.record_failure(message.document_id, f"gave up after retries: {exc}")
            queue.dead_letter(message, str(exc))
        else:
            SYNCS.labels("retry").inc()
            log.warning(
                "document %s failed (delivery %d of %d), will retry: %s",
                message.document_id,
                message.deliveries,
                MAX_DELIVERIES,
                exc,
            )
        return
    SYNCS.labels(result.outcome).inc()
    SUSPECTED_CHUNKS.inc(result.suspected_injection)
    log.info("document %s: %s", message.document_id, result.outcome)
    queue.ack(message)


def handle_traced(indexer: Indexer, queue: IngestQueue, message: Message) -> None:
    """Handle a message inside a span that continues the trace of the change that queued it."""
    parent = TraceContextTextMapPropagator().extract({"traceparent": message.traceparent})
    started = time.monotonic()
    with tracer.start_as_current_span(
        "rag ingest",
        context=parent,
        kind=trace.SpanKind.CONSUMER,
        attributes={
            "enclave.document_id": message.document_id,
            "enclave.delivery": message.deliveries,
        },
    ):
        handle(indexer, queue, message)
    SYNC_SECONDS.observe(time.monotonic() - started)


def main() -> None:
    """Run the ingestion worker until SIGINT or SIGTERM."""
    setup_logging()
    config = settings.load()
    flush_traces = setup_tracing("rag-worker")

    pool = ConnectionPool(config.database_url, min_size=1, max_size=2, open=True)
    redis_client = redis.Redis.from_url(config.redis_url)
    queue = IngestQueue(redis_client)
    REGISTRY.register(BacklogCollector(redis_client))
    serve_metrics(config.worker_metrics_listen)
    queue.ensure_group()
    documents = Documents(pool)
    indexer = Indexer(
        documents=documents,
        files=ObjectStore(
            config.objectstore_endpoint,
            config.objectstore_bucket,
            config.objectstore_access_key,
            config.objectstore_secret_key,
            config.objectstore_region,
        ),
        parse=parse_document,
        embedder=Gateway(
            config.gateway_url,
            config.gateway_token,
            config.embedding_model,
            config.chat_model,
            config.max_answer_tokens,
        ),
        index=VectorStore(config.qdrant_url, config.embedding_model),
    )

    stopping = False

    def stop(signum, _frame):
        """Ask the loop to stop after the current document."""
        nonlocal stopping
        log.info("received signal %d, stopping after the current document", signum)
        stopping = True

    signal.signal(signal.SIGINT, stop)
    signal.signal(signal.SIGTERM, stop)

    log.info("ingestion worker %s started (embedding %s)", queue.consumer, config.embedding_model)
    while not stopping:
        for message in queue.receive(block_ms=2000):
            with documents.lock_index(message.document_id):
                handle_traced(indexer, queue, message)
    pool.close()
    flush_traces()
    log.info("ingestion worker stopped")


if __name__ == "__main__":
    main()
