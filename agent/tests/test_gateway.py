import httpx
import openai
import pytest

from agent.domain.run import RateLimitedError, RunFailedError, TransientError
from agent.infra.gateway import _run_error

REQUEST = httpx.Request("POST", "http://gateway/v1/chat/completions")


def status_error(status: int) -> openai.APIStatusError:
    response = httpx.Response(status, request=REQUEST)
    return openai.APIStatusError("gateway error", response=response, body=None)


@pytest.mark.parametrize(
    ("status", "error_type"),
    [
        (429, RateLimitedError),
        (402, RunFailedError),
        (403, RunFailedError),
        (503, TransientError),
    ],
)
def test_gateway_statuses_map_to_run_errors(status, error_type):
    assert type(_run_error(status_error(status))) is error_type


def test_an_exhausted_budget_says_so():
    assert "monthly AI budget" in str(_run_error(status_error(402)))
