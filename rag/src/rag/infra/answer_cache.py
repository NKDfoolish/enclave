"""Finished answers kept in Redis for reuse (the answer cache).

One string key per answer, `rag:answer:{workspace_id}:{sha256}`, holding JSON
{text, cited, support}, expiring after a TTL. The key already covers everything the answer
depends on (rag.domain.answer.answer_cache_key), so entries are never invalidated, only expired.
"""

import json

import redis

from rag.domain.answer import CachedAnswer

PREFIX = "rag:answer:"


class CachedAnswers:
    """Reads and writes cached answers in Redis; entries live for ttl_s seconds."""

    def __init__(self, client: redis.Redis, ttl_s: int):
        self._redis = client
        self._ttl_s = ttl_s

    def cached_answer(self, key: str) -> CachedAnswer | None:
        """Return the answer stored under key, or None."""
        raw = self._redis.get(PREFIX + key)
        if raw is None:
            return None
        data = json.loads(raw)
        return CachedAnswer(text=data["text"], cited=data["cited"], support=data["support"])

    def store_answer(self, key: str, answer: CachedAnswer) -> None:
        """Keep answer under key until the TTL passes."""
        value = {"text": answer.text, "cited": answer.cited, "support": answer.support}
        self._redis.set(PREFIX + key, json.dumps(value, ensure_ascii=False), ex=self._ttl_s)
