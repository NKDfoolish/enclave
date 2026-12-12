"""Pure calculations for the benchmark report: percentiles, throughput and cost."""

import math
from dataclasses import dataclass

SECONDS_PER_HOUR = 3600
TOKENS_PER_MILLION = 1_000_000


@dataclass(frozen=True)
class ChatSample:
    """One streamed chat request as the client saw it."""

    first_token_s: float  # time to first token (TTFT): queueing plus prompt processing
    total_s: float
    output_tokens: int


@dataclass(frozen=True)
class ChatLevel:
    """Results of one concurrency level: many requests, at most `concurrency` at a time."""

    concurrency: int
    samples: list[ChatSample]
    wall_s: float  # from the first request sent to the last one finished

    @property
    def output_tokens_per_s(self) -> float:
        """Return the output tokens the server produced per second, over all requests."""
        if self.wall_s <= 0:
            return 0.0
        return sum(s.output_tokens for s in self.samples) / self.wall_s

    @property
    def requests_per_s(self) -> float:
        """Return the requests completed per second."""
        return len(self.samples) / self.wall_s if self.wall_s > 0 else 0.0


def percentile(values: list[float], p: float) -> float:
    """Return the p-th percentile (0-100) of values by the nearest-rank method, 0 if empty."""
    if not values:
        return 0.0
    ordered = sorted(values)
    rank = max(1, math.ceil(p / 100 * len(ordered)))
    return ordered[rank - 1]


def decode_tokens_per_s(sample: ChatSample) -> float:
    """Return one request's generation speed after its first token (what a reader sees)."""
    decode_s = sample.total_s - sample.first_token_s
    if sample.output_tokens <= 1 or decode_s <= 0:
        return 0.0
    return (sample.output_tokens - 1) / decode_s


def usd_per_million_tokens(gpu_usd_per_hour: float, tokens_per_s: float) -> float:
    """Return what a million output tokens cost on a rented GPU kept busy at tokens_per_s.

    A self-hosted server is paid by the hour whether it is busy or idle, so this is the best
    case: the price at full utilisation. Divide by the expected utilisation for a real figure.
    """
    if tokens_per_s <= 0:
        return math.inf
    tokens_per_hour = tokens_per_s * SECONDS_PER_HOUR
    return gpu_usd_per_hour / tokens_per_hour * TOKENS_PER_MILLION


def break_even_tokens_per_s(gpu_usd_per_hour: float, api_usd_per_mtok: float) -> float:
    """Return the steady output rate above which the GPU is cheaper than the API."""
    if api_usd_per_mtok <= 0:
        return math.inf
    return gpu_usd_per_hour / SECONDS_PER_HOUR / api_usd_per_mtok * TOKENS_PER_MILLION
