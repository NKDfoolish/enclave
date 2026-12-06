import httpx
import openai
import pytest

from rag.domain.documents import BudgetExceededError, GatewayError, RateLimitedError
from rag.infra.gateway import _status_error, _yes_probability

REQUEST = httpx.Request("POST", "http://gateway/v1/chat/completions")


def status_error(status: int, headers: dict | None = None) -> openai.APIStatusError:
    response = httpx.Response(status, headers=headers or {}, request=REQUEST)
    body = {"error": {"code": "rate_limited" if status == 429 else "x", "message": "m"}}
    return openai.APIStatusError("gateway error", response=response, body=body)


@pytest.mark.parametrize(
    ("headers", "retry_after_s"),
    [({"Retry-After": "4"}, 4), ({"Retry-After": "0"}, 1), ({}, 1), ({"Retry-After": "soon"}, 1)],
)
def test_429_becomes_rate_limited_with_the_wait_the_gateway_asked_for(headers, retry_after_s):
    error = _status_error("chat", status_error(429, headers))

    assert isinstance(error, RateLimitedError)
    assert error.retryable
    assert error.retry_after_s == retry_after_s


def test_402_becomes_budget_exceeded():
    error = _status_error("chat", status_error(402))

    assert isinstance(error, BudgetExceededError)
    assert error.retryable, "the ingestion worker tries again later"


@pytest.mark.parametrize(("status", "retryable"), [(503, True), (502, True), (403, False)])
def test_other_statuses_stay_plain_gateway_errors(status, retryable):
    error = _status_error("embed", status_error(status))

    assert type(error) is GatewayError
    assert error.retryable is retryable


def guard_response(top: list[tuple[str, float]]):
    return openai.types.chat.ChatCompletion.model_validate(
        {
            "id": "c",
            "object": "chat.completion",
            "created": 0,
            "model": "guard-local",
            "choices": [
                {
                    "index": 0,
                    "finish_reason": "length",
                    "message": {"role": "assistant", "content": top[0][0]},
                    "logprobs": {
                        "content": [
                            {
                                "token": top[0][0],
                                "logprob": top[0][1],
                                "bytes": None,
                                "top_logprobs": [
                                    {"token": t, "logprob": lp, "bytes": None} for t, lp in top
                                ],
                            }
                        ]
                    },
                }
            ],
        }
    )


def test_yes_probability_is_read_from_the_first_token_alternatives():
    # e^-0.1 / (e^-0.1 + e^-2.5): "No" was printed, but "Yes" still had about 8%.
    response = guard_response([("No", -0.1), ("Yes", -2.5), (" no", -9.0), ("The", -12.0)])

    assert _yes_probability(response) == pytest.approx(0.0832, abs=0.001)


def test_a_guard_answer_without_yes_or_no_is_an_error():
    with pytest.raises(GatewayError):
        _yes_probability(guard_response([("The", -0.1), ("A", -1.0)]))
