import math

import pytest

from benchmark.stats import (
    ChatLevel,
    ChatSample,
    break_even_tokens_per_s,
    decode_tokens_per_s,
    percentile,
    usd_per_million_tokens,
)


@pytest.mark.parametrize(
    ("values", "p", "want"),
    [
        ([], 50, 0.0),
        ([3.0], 95, 3.0),
        ([4.0, 1.0, 3.0, 2.0], 50, 2.0),
        ([float(i) for i in range(1, 101)], 95, 95.0),
        ([float(i) for i in range(1, 21)], 95, 19.0),
    ],
)
def test_percentile_uses_nearest_rank(values, p, want):
    assert percentile(values, p) == want


def test_throughput_counts_all_requests_over_wall_time():
    level = ChatLevel(4, [ChatSample(0.1, 2.0, 100), ChatSample(0.2, 2.0, 300)], wall_s=2.0)
    assert level.output_tokens_per_s == 200
    assert level.requests_per_s == 1


def test_decode_speed_excludes_the_first_token():
    assert decode_tokens_per_s(ChatSample(1.0, 3.0, 101)) == 50
    assert decode_tokens_per_s(ChatSample(1.0, 1.0, 1)) == 0


def test_gpu_cost_per_million_tokens():
    # $0.72/hour at 200 tok/s = 720,000 tokens/hour -> $1 per million.
    assert usd_per_million_tokens(0.72, 200) == pytest.approx(1.0)
    assert math.isinf(usd_per_million_tokens(0.72, 0))


def test_break_even_rate_matches_api_price():
    # At $1/M tokens an API costs $0.72 for 720,000 tokens, which is 200 tok/s for an hour.
    assert break_even_tokens_per_s(0.72, 1.0) == pytest.approx(200)
    assert math.isinf(break_even_tokens_per_s(0.72, 0))
