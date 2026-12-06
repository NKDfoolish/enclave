"""Prometheus metrics of the gRPC server: how questions and searches end, and how long they take.

Labels are outcomes only. Workspaces stay out of labels (one series per tenant would not
scale); per-workspace model usage is in the gateway's llm_usage table.
"""

from prometheus_client import Counter, Histogram

from rag.domain.documents import BudgetExceededError, GatewayError, RateLimitedError

ANSWERS = Counter(
    "rag_answers_total",
    "Questions handled, by outcome: answered, no_sources, invalid, blocked, rate_limited, "
    "over_budget, unavailable, not_allowed or cancelled.",
    ["outcome"],
)
ANSWER_SECONDS = Histogram(
    "rag_answer_duration_seconds",
    "Time from the question to the last piece of the answer.",
    buckets=(0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 60, 120),
)
ANSWER_SUPPORT = Counter(
    "rag_answer_support_total",
    "Answers by the safety model's groundedness verdict: supported, unsupported or unchecked.",
    ["support"],
)
ANSWER_CACHE = Counter(
    "rag_answer_cache_total",
    "Answers with sources by origin: hit (replayed from the answer cache) or miss (generated).",
    ["result"],
)
SEARCHES = Counter(
    "rag_searches_total",
    "Searches for MCP tools, by outcome: ok, invalid, rate_limited, over_budget, unavailable"
    " or not_allowed.",
    ["outcome"],
)


def gateway_outcome(exc: Exception) -> str:
    """Return the outcome label for a gateway failure."""
    if isinstance(exc, RateLimitedError):
        return "rate_limited"
    if isinstance(exc, BudgetExceededError):
        return "over_budget"
    if isinstance(exc, GatewayError) and exc.retryable:
        return "unavailable"
    return "not_allowed"
