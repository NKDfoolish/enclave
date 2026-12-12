"""The ingestion queue: a Redis Stream with a consumer group.

The Core API adds one message per document change ({"document_id": ...}) from its outbox, so
a message is never lost even if Redis is down at commit time. Workers in the group "indexers"
share the stream: Redis hands each message to one worker and remembers it as pending until
that worker acknowledges it.

- A worker that crashes leaves its messages pending. After CLAIM_IDLE_MS another worker
  claims them (XAUTOCLAIM), like an expired lease in the Core API's outbox.
- A message that keeps failing is moved to a dead-letter stream after MAX_DELIVERIES.
"""

import os
import socket
from dataclasses import dataclass

import redis
from prometheus_client.core import GaugeMetricFamily

STREAM = "rag:ingest"  # the dead-letter stream is STREAM + ":dead"
GROUP = "indexers"
# Long enough that a slow but alive worker (a large PDF on a local model) keeps its message.
CLAIM_IDLE_MS = 120_000
MAX_DELIVERIES = 5
# Retain a bounded diagnostic history in the dead-letter stream.
MAX_DEAD_LETTERS = 100_000


@dataclass(frozen=True)
class Message:
    """One ingestion request read from the Redis stream."""

    id: str
    document_id: str
    deliveries: int
    # The W3C traceparent of the change that queued the document, "" when it was not traced.
    traceparent: str = ""


class IngestQueue:
    """The Redis stream of documents to index, read through one consumer group."""

    def __init__(
        self,
        client: redis.Redis,
        consumer: str | None = None,
        stream: str = STREAM,
        claim_idle_ms: int = CLAIM_IDLE_MS,
    ):
        self._redis = client
        self.consumer = consumer or f"{socket.gethostname()}-{os.getpid()}"
        # Tests use their own stream and a short idle time; the worker keeps the defaults.
        self._stream = stream
        self._dead_letter_stream = f"{stream}:dead"
        self._claim_idle_ms = claim_idle_ms

    def ensure_group(self) -> None:
        """Create the consumer group at the start of the stream if it does not exist.

        Starting at the beginning means messages added before any worker ever ran are
        processed too.
        """
        try:
            self._redis.xgroup_create(self._stream, GROUP, id="0", mkstream=True)
        except redis.ResponseError as exc:
            if "BUSYGROUP" not in str(exc):
                raise

    def publish(self, document_id: str) -> str:
        """Adds a message. The Core API publishes from Go; this is for tools and tests."""
        return self._redis.xadd(self._stream, {"document_id": document_id})

    def receive(self, block_ms: int = 5000) -> list[Message]:
        """Return messages for this worker, waiting up to block_ms.

        First come any left pending too long by a dead or stuck worker, otherwise new ones.
        """
        _, claimed, _ = self._redis.xautoclaim(
            self._stream,
            GROUP,
            self.consumer,
            min_idle_time=self._claim_idle_ms,
            start_id="0-0",
            count=1,
        )
        if claimed:
            return [self._with_deliveries(message_id, fields) for message_id, fields in claimed]

        response = self._redis.xreadgroup(
            GROUP, self.consumer, {self._stream: ">"}, count=1, block=block_ms
        )
        if not response:
            return []
        _, entries = response[0]
        return [
            Message(
                _text(message_id),
                _text(fields[b"document_id"]),
                1,
                _text(fields.get(b"traceparent", b"")),
            )
            for message_id, fields in entries
        ]

    def ack(self, message: Message) -> None:
        # The ingestion stream has one consumer group. Retire only the processed entry.
        """Acknowledge and delete a processed message."""
        with self._redis.pipeline(transaction=True) as pipe:
            pipe.xack(self._stream, GROUP, message.id)
            pipe.xdel(self._stream, message.id)
            pipe.execute()

    def dead_letter(self, message: Message, error: str) -> None:
        """Keeps the failed message for a human and stops redelivering it."""
        with self._redis.pipeline(transaction=True) as pipe:
            pipe.xadd(
                self._dead_letter_stream,
                {
                    "document_id": message.document_id,
                    "message_id": message.id,
                    "error": error[:500],
                },
                maxlen=MAX_DEAD_LETTERS,
                approximate=True,
            )
            pipe.xack(self._stream, GROUP, message.id)
            pipe.xdel(self._stream, message.id)
            pipe.execute()

    def _with_deliveries(self, message_id: bytes, fields: dict) -> Message:
        """Build a Message with the number of times Redis has delivered it."""
        pending = self._redis.xpending_range(
            self._stream, GROUP, min=message_id, max=message_id, count=1
        )
        deliveries = pending[0]["times_delivered"] if pending else 1
        return Message(
            _text(message_id),
            _text(fields[b"document_id"]),
            deliveries,
            _text(fields.get(b"traceparent", b"")),
        )


def _text(value: bytes | str) -> str:
    """Decode Redis bytes to str."""
    return value.decode() if isinstance(value, bytes) else value


class BacklogCollector:
    """Reports the ingestion queue's state to Prometheus on each scrape.

    Reading Redis on scrape keeps the numbers right however many workers run: they all
    report the same stream.
    """

    def __init__(self, client: redis.Redis, stream: str = STREAM):
        self._redis = client
        self._stream = stream

    def collect(self):
        """Yield the waiting, pending and dead-letter counts of the stream."""
        try:
            groups = self._redis.xinfo_groups(self._stream)
            dead = self._redis.xlen(f"{self._stream}:dead")
        except redis.RedisError:
            return  # missing series are what an "absent" alert looks for
        group = next((g for g in groups if _text(g["name"]) == GROUP), None)
        if group is None:
            return
        yield GaugeMetricFamily(
            "rag_ingest_waiting",
            "Documents queued that no worker has taken yet (the consumer group's lag).",
            value=group.get("lag") or 0,
        )
        yield GaugeMetricFamily(
            "rag_ingest_pending",
            "Documents a worker has taken but not finished (or that wait to be delivered again).",
            value=group["pending"],
        )
        yield GaugeMetricFamily(
            "rag_ingest_dead_letters",
            "Documents moved to the dead-letter stream after too many failed deliveries.",
            value=dead,
        )
