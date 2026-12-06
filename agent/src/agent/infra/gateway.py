"""Model calls through the LLM Gateway (Part 3), with the async openai client.

The gateway picks the provider, enforces the workspace's AI settings and rate limit, and
returns what the call cost in the X-Enclave-Cost-Microusd header, which the agent adds to the
task's budget.
"""

import math

import openai
from opentelemetry import propagate

from agent.app.graph import Completion
from agent.domain.run import RateLimitedError, RunFailedError, TransientError

WORKSPACE_HEADER = "X-Enclave-Workspace-ID"
REQUEST_ID_HEADER = "X-Request-ID"
COST_HEADER = "X-Enclave-Cost-Microusd"

# How many likeliest first tokens the safety model reports; "Yes" and "No" are always among them.
_GUARD_TOP_LOGPROBS = 5

# Statuses that blame the request or the configuration: retrying gives the same answer.
_PERMANENT_STATUSES = {400, 401, 403, 404, 413, 422}


class Gateway:
    """Calls one chat model alias of the LLM Gateway; implements app.graph.ChatModel."""

    def __init__(
        self,
        base_url: str,
        token: str,
        model: str,
        max_tokens: int,
        guard_model: str = "",
        timeout_seconds: float = 180,
    ):
        # Retries are off: the gateway already falls back between providers, and an interrupted
        # run is resumed from its checkpoint.
        self._client = openai.AsyncOpenAI(
            base_url=base_url, api_key=token, max_retries=0, timeout=timeout_seconds
        )
        self._model = model
        self._max_tokens = max_tokens
        self._guard_model = guard_model

    async def complete(
        self, messages: list[dict], workspace_id: str, request_id: str
    ) -> Completion:
        """Return the model's reply and its cost.

        Raises RunFailedError when the call is refused, RateLimitedError when the workspace hit
        the gateway's rate limit, and TransientError when the gateway or the model is down.
        """
        try:
            raw = await self._client.chat.completions.with_raw_response.create(
                model=self._model,
                messages=messages,
                max_tokens=self._max_tokens,
                extra_headers=_headers(workspace_id, request_id),
            )
        except openai.APIError as exc:
            raise _run_error(exc) from exc
        completion = raw.parse()
        text = ""
        if completion.choices:
            text = completion.choices[0].message.content or ""
        return Completion(text=text, cost_microusd=_cost(raw.headers.get(COST_HEADER, "")))

    async def risk_probability(
        self, risk: str, messages: list[dict], workspace_id: str, request_id: str
    ) -> float:
        """Return the safety model's probability that messages carry risk ("jailbreak", ...).

        P(yes) = e^lp(yes) / (e^lp(yes) + e^lp(no)), from the first token's top alternatives.
        Raises the same errors as complete.
        """
        try:
            completion = await self._client.chat.completions.create(
                model=self._guard_model,
                messages=[{"role": "system", "content": risk}, *messages],
                max_tokens=1,
                temperature=0,
                logprobs=True,
                top_logprobs=_GUARD_TOP_LOGPROBS,
                extra_headers=_headers(workspace_id, request_id),
            )
        except openai.APIError as exc:
            raise _run_error(exc) from exc
        return _yes_probability(completion)

    async def close(self) -> None:
        """Close the HTTP connections."""
        await self._client.close()


def _headers(workspace_id: str, request_id: str) -> dict[str, str]:
    """Return the workspace, request and trace headers of a gateway call.

    The traceparent is added by hand: openai 3 sends through httpx2, which the OpenTelemetry
    httpx instrumentation does not patch.
    """
    headers = {WORKSPACE_HEADER: workspace_id}
    if request_id:
        headers[REQUEST_ID_HEADER] = request_id
    propagate.inject(headers)
    return headers


def _run_error(exc: openai.APIError) -> Exception:
    """Map a failed gateway call to RateLimitedError, RunFailedError or TransientError."""
    if isinstance(exc, openai.APIStatusError):
        if exc.status_code == 429:
            return RateLimitedError("the workspace rate limit was reached")
        if exc.status_code == 402:
            return RunFailedError("the workspace has used its monthly AI budget")
        if exc.status_code in _PERMANENT_STATUSES:
            return RunFailedError(f"the model call was refused ({exc.status_code})")
        return TransientError(f"the model is unavailable ({exc.status_code})")
    return TransientError("the LLM gateway is unreachable")


def _yes_probability(completion) -> float:
    """Return P(yes) among the yes/no alternatives of the first answer token."""
    logprobs = completion.choices[0].logprobs if completion.choices else None
    if logprobs is None or not logprobs.content:
        raise RunFailedError("the safety model returned no logprobs")
    yes = no = 0.0
    for alternative in logprobs.content[0].top_logprobs:
        word = alternative.token.strip().lower()
        if word == "yes":
            yes += math.exp(alternative.logprob)
        elif word == "no":
            no += math.exp(alternative.logprob)
    if yes + no == 0:
        raise RunFailedError("the safety model answered neither yes nor no")
    return yes / (yes + no)


def _cost(header: str) -> int:
    """Parse the cost header; a missing or bad value counts as zero."""
    try:
        return max(0, int(header))
    except ValueError:
        return 0
