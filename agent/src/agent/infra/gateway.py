"""Model calls through the LLM Gateway (Part 3), with the async openai client.

The gateway picks the provider, enforces the workspace's AI settings and rate limit, and
returns what the call cost in the X-Enclave-Cost-Microusd header, which the agent adds to the
task's budget.
"""

import openai
from opentelemetry import propagate

from agent.app.graph import Completion
from agent.domain.run import RateLimitedError, RunFailedError, TransientError

WORKSPACE_HEADER = "X-Enclave-Workspace-ID"
REQUEST_ID_HEADER = "X-Request-ID"
COST_HEADER = "X-Enclave-Cost-Microusd"

# Statuses that blame the request or the configuration: retrying gives the same answer.
_PERMANENT_STATUSES = {400, 401, 403, 404, 413, 422}


class Gateway:
    """Calls one chat model alias of the LLM Gateway; implements app.graph.ChatModel."""

    def __init__(
        self, base_url: str, token: str, model: str, max_tokens: int, timeout_seconds: float = 180
    ):
        # Retries are off: the gateway already falls back between providers, and an interrupted
        # run is resumed from its checkpoint.
        self._client = openai.AsyncOpenAI(
            base_url=base_url, api_key=token, max_retries=0, timeout=timeout_seconds
        )
        self._model = model
        self._max_tokens = max_tokens

    async def complete(
        self, messages: list[dict], workspace_id: str, request_id: str
    ) -> Completion:
        """Return the model's reply and its cost.

        Raises RunFailedError when the call is refused, RateLimitedError when the workspace hit
        the gateway's rate limit, and TransientError when the gateway or the model is down.
        """
        headers = {WORKSPACE_HEADER: workspace_id}
        if request_id:
            headers[REQUEST_ID_HEADER] = request_id
        # The gateway continues the run's trace. Added by hand: openai 3 sends through httpx2,
        # which the OpenTelemetry httpx instrumentation does not patch.
        propagate.inject(headers)
        try:
            raw = await self._client.chat.completions.with_raw_response.create(
                model=self._model,
                messages=messages,
                max_tokens=self._max_tokens,
                extra_headers=headers,
            )
        except openai.APIStatusError as exc:
            if exc.status_code == 429:
                raise RateLimitedError("the workspace rate limit was reached") from exc
            if exc.status_code in _PERMANENT_STATUSES:
                raise RunFailedError(f"the model call was refused ({exc.status_code})") from exc
            raise TransientError(f"the model is unavailable ({exc.status_code})") from exc
        except openai.APIConnectionError as exc:
            raise TransientError("the LLM gateway is unreachable") from exc
        completion = raw.parse()
        text = ""
        if completion.choices:
            text = completion.choices[0].message.content or ""
        return Completion(text=text, cost_microusd=_cost(raw.headers.get(COST_HEADER, "")))

    async def close(self) -> None:
        """Close the HTTP connections."""
        await self._client.close()


def _cost(header: str) -> int:
    """Parse the cost header; a missing or bad value counts as zero."""
    try:
        return max(0, int(header))
    except ValueError:
        return 0
