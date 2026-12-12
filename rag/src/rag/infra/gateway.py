"""Calls to the LLM Gateway (Part 3) with the standard openai client.

The gateway decides which provider answers, enforces the workspace's AI settings and rate
limit, and records the cost; this client only names the alias and the workspace.
"""

import math
from collections.abc import Iterator

import httpx
import openai
from opentelemetry import propagate

from rag.domain.documents import BudgetExceededError, GatewayError, RateLimitedError

WORKSPACE_HEADER = "X-Enclave-Workspace-ID"
REQUEST_ID_HEADER = "X-Request-ID"

# How many likeliest first tokens the safety model reports; "Yes" and "No" are always among them.
_GUARD_TOP_LOGPROBS = 5

# The gateway accepts at most 256 inputs per call; smaller batches keep each request quick.
EMBED_BATCH = 32

# Statuses that blame the request or the configuration: retrying gives the same answer.
_PERMANENT_STATUSES = {400, 401, 403, 404, 413, 422}
# The gateway always sends Retry-After with a 429; this covers a missing or unreadable one.
_DEFAULT_RETRY_AFTER_S = 1


class Gateway:
    """Calls the LLM Gateway for embeddings and chat through its OpenAI-compatible API."""

    def __init__(
        self,
        base_url: str,
        token: str,
        embedding_model: str,
        chat_model: str,
        max_answer_tokens: int,
        guard_model: str = "",
        timeout_seconds: float = 300,
    ):
        # Retries are off: the gateway already falls back between providers, and the worker
        # retries whole documents.
        self._client = openai.OpenAI(
            base_url=base_url, api_key=token, max_retries=0, timeout=timeout_seconds
        )
        self.embedding_model = embedding_model
        self._chat_model = chat_model
        self._max_answer_tokens = max_answer_tokens
        self._guard_model = guard_model

    def embed(
        self, texts: list[str], input_type: str, workspace_id: str, request_id: str = ""
    ) -> list[list[float]]:
        """One vector per text, in order. input_type is "query" or "passage"."""
        vectors: list[list[float]] = []
        for start in range(0, len(texts), EMBED_BATCH):
            batch = texts[start : start + EMBED_BATCH]
            try:
                response = self._client.embeddings.create(
                    model=self.embedding_model,
                    input=batch,
                    extra_body={"input_type": input_type},
                    extra_headers=_headers(workspace_id, request_id),
                )
            except openai.APIStatusError as exc:
                raise _status_error("embed", exc) from exc
            except openai.APIConnectionError as exc:
                raise GatewayError(f"embed: gateway unreachable: {exc}", retryable=True) from exc
            vectors += [item.embedding for item in sorted(response.data, key=lambda d: d.index)]
        return vectors

    def stream_chat(
        self, messages: list[dict], workspace_id: str, request_id: str = ""
    ) -> Iterator[str]:
        """Yield the answer text as the gateway streams it.

        Closing the iterator early closes the HTTP connection, and the gateway then stops the
        provider.
        """
        try:
            stream = self._client.chat.completions.create(
                model=self._chat_model,
                messages=messages,
                stream=True,
                max_tokens=self._max_answer_tokens,
                extra_headers=_headers(workspace_id, request_id),
            )
        except openai.APIStatusError as exc:
            raise _status_error("chat", exc) from exc
        except openai.APIConnectionError as exc:
            raise GatewayError(f"chat: gateway unreachable: {exc}", retryable=True) from exc
        with stream:
            for chunk in stream:
                if chunk.choices and chunk.choices[0].delta.content:
                    yield chunk.choices[0].delta.content

    def risk_probability(
        self, risk: str, messages: list[dict], workspace_id: str, request_id: str = ""
    ) -> float:
        """Return the safety model's probability that messages carry risk ("jailbreak", ...).

        The model answers "Yes" or "No" in one token. Its log probabilities give how sure it
        is: P(yes) = e^lp(yes) / (e^lp(yes) + e^lp(no)), read from the first token's top
        alternatives.
        """
        try:
            response = self._client.chat.completions.create(
                model=self._guard_model,
                messages=[{"role": "system", "content": risk}, *messages],
                max_tokens=1,
                temperature=0,
                logprobs=True,
                top_logprobs=_GUARD_TOP_LOGPROBS,
                extra_headers=_headers(workspace_id, request_id),
            )
        except openai.APIStatusError as exc:
            raise _status_error("guard", exc) from exc
        except openai.APIConnectionError as exc:
            raise GatewayError(f"guard: gateway unreachable: {exc}", retryable=True) from exc
        return _yes_probability(response)


def _yes_probability(response) -> float:
    """Return P(yes) among the yes/no alternatives of the first answer token."""
    logprobs = response.choices[0].logprobs if response.choices else None
    if logprobs is None or not logprobs.content:
        raise GatewayError("guard: the model returned no logprobs", retryable=False)
    yes = no = 0.0
    for alternative in logprobs.content[0].top_logprobs:
        word = alternative.token.strip().lower()
        if word == "yes":
            yes += math.exp(alternative.logprob)
        elif word == "no":
            no += math.exp(alternative.logprob)
    if yes + no == 0:
        raise GatewayError("guard: neither yes nor no among the likeliest tokens", retryable=False)
    return yes / (yes + no)


def _headers(workspace_id: str, request_id: str) -> dict[str, str]:
    """Return the headers that tell the gateway which workspace, request and trace a call is for.

    The traceparent is added here rather than by HTTP instrumentation: openai 3 sends through
    httpx2, which the httpx instrumentation does not patch.
    """
    headers = {WORKSPACE_HEADER: workspace_id}
    if request_id:
        headers[REQUEST_ID_HEADER] = request_id
    propagate.inject(headers)
    return headers


def _status_error(operation: str, exc: openai.APIStatusError) -> GatewayError:
    """Convert an HTTP error from the gateway into a GatewayError.

    429 becomes RateLimitedError and 402 BudgetExceededError, so callers can explain them.
    """
    # The gateway's error body is {"error": {"code": ...}}; the client may hand over either the
    # whole body or just the inner object.
    body = exc.body if isinstance(exc.body, dict) else {}
    inner = body.get("error")
    code = str(inner.get("code", "")) if isinstance(inner, dict) else str(body.get("code", ""))
    message = f"{operation}: gateway answered {exc.status_code} {code}".strip()
    if exc.status_code == 429:
        return RateLimitedError(message, retry_after_s=_retry_after_s(exc.response))
    if exc.status_code == 402:
        return BudgetExceededError(message)
    return GatewayError(message, retryable=exc.status_code not in _PERMANENT_STATUSES)


def _retry_after_s(response: httpx.Response) -> int:
    """Return the whole seconds in the Retry-After header, at least one."""
    try:
        return max(1, int(response.headers.get("Retry-After", "")))
    except ValueError:
        return _DEFAULT_RETRY_AFTER_S
