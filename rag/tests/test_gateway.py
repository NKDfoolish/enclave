import httpx
import openai
import pytest

from rag.domain.documents import GatewayError, RateLimitedError
from rag.infra.gateway import _status_error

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


@pytest.mark.parametrize(("status", "retryable"), [(503, True), (502, True), (403, False)])
def test_other_statuses_stay_plain_gateway_errors(status, retryable):
    error = _status_error("embed", status_error(status))

    assert type(error) is GatewayError
    assert error.retryable is retryable
