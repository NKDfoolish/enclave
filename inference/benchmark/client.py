"""Timed calls to an OpenAI-compatible server (vLLM, Ollama, the LLM Gateway)."""

import json
import time
from dataclasses import dataclass

import httpx

from benchmark.stats import ChatSample


@dataclass(frozen=True)
class EmbedSample:
    """One embeddings request: how many texts, how long, how many dimensions came back."""

    texts: int
    seconds: float
    dimensions: int


class ModelServer:
    """A thread-safe client for the chat and embeddings endpoints of one server."""

    def __init__(self, base_url: str, api_key: str, timeout_s: float = 300):
        headers = {"Authorization": f"Bearer {api_key}"} if api_key else {}
        self._http = httpx.Client(base_url=base_url.rstrip("/"), headers=headers, timeout=timeout_s)

    def close(self) -> None:
        """Close the connection pool."""
        self._http.close()

    def stream_chat(self, model: str, prompt: str, max_tokens: int) -> ChatSample:
        """Send one streamed chat request and time its first token and its end."""
        body = {
            "model": model,
            "messages": [{"role": "user", "content": prompt}],
            "max_tokens": max_tokens,
            "temperature": 0,
            "stream": True,
            # Ask for exact token counts in the last chunk; servers that ignore this fall back
            # to counting chunks, which is about one token each.
            "stream_options": {"include_usage": True},
        }
        started = time.perf_counter()
        first_token_s = 0.0
        chunks = 0
        reported_tokens = 0
        with self._http.stream("POST", "/chat/completions", json=body) as response:
            response.raise_for_status()
            for line in response.iter_lines():
                event = _event_data(line)
                if event is None:
                    continue
                if _delta_text(event):
                    chunks += 1
                    if not first_token_s:
                        first_token_s = time.perf_counter() - started
                usage = event.get("usage") or {}
                reported_tokens = usage.get("completion_tokens", reported_tokens)
        total_s = time.perf_counter() - started
        return ChatSample(first_token_s or total_s, total_s, reported_tokens or chunks)

    def embed(self, model: str, texts: list[str]) -> EmbedSample:
        """Embed texts in one request and time it."""
        started = time.perf_counter()
        response = self._http.post("/embeddings", json={"model": model, "input": texts})
        response.raise_for_status()
        seconds = time.perf_counter() - started
        data = response.json()["data"]
        return EmbedSample(len(data), seconds, len(data[0]["embedding"]) if data else 0)


def _event_data(line: str) -> dict | None:
    """Return the JSON of one server-sent "data:" line, or None for anything else."""
    if not line.startswith("data:"):
        return None
    payload = line.removeprefix("data:").strip()
    if not payload or payload == "[DONE]":
        return None
    return json.loads(payload)


def _delta_text(event: dict) -> str:
    """Return the text a chat completion chunk adds, or "" for role and usage chunks."""
    choices = event.get("choices") or []
    if not choices:
        return ""
    return (choices[0].get("delta") or {}).get("content") or ""
