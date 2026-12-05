"""What a run is: its statuses, its limits and usage, and the errors that end or pause it."""

from dataclasses import dataclass

# Statuses reported to the Core API (api/internal/agent/app/run.go has the same list).
NOT_STARTED = "not_started"
RUNNING = "running"
WAITING_APPROVAL = "waiting_approval"
INTERRUPTED = "interrupted"
COMPLETED = "completed"
REJECTED = "rejected"
CANCELLED = "cancelled"
FAILED = "failed"

# Statuses after which the graph does nothing more.
FINAL = frozenset({COMPLETED, REJECTED, FAILED})


@dataclass(frozen=True)
class Limits:
    """Ceilings for one task, so a confused model cannot loop or spend without bound.

    max_cost_microusd is in millionths of a US dollar, as the gateway reports cost.
    """

    max_steps: int = 12
    max_model_calls: int = 6
    max_cost_microusd: int = 200_000


class RunFailedError(Exception):
    """A failure that retrying will not fix: access revoked, a limit reached, bad model output.

    The run ends with status failed and this message, which is shown to the owner.
    """


class TransientError(Exception):
    """A failure that may pass: the MCP server, Core API or gateway is unreachable or overloaded.

    The run stops where it is and can be resumed from its last checkpoint.
    """


class RateLimitedError(TransientError):
    """The workspace reached the LLM Gateway's rate limit; the same call succeeds a bit later.

    The graph retries the step after a short pause; if the limit still holds, the run stops
    like any TransientError and can be resumed.
    """
