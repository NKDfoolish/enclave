"""How long run checkpoints are kept.

LangGraph saves a checkpoint after every step, and the service only ever reads a thread's latest
one (to resume or report a run). So older checkpoints of a run that is no longer executing are
dead weight, and a run nobody has touched for the retention period is deleted entirely.
"""

from dataclasses import dataclass
from datetime import datetime, timedelta

# A run never spends this long in one step, so a thread idle longer is not executing and can be
# pruned without racing the run that writes it.
MIN_IDLE = timedelta(minutes=10)


@dataclass(frozen=True)
class ThreadActivity:
    """One run's checkpoint thread (thread ID = task ID) and when it last saved a checkpoint."""

    thread_id: str
    last_checkpoint_at: datetime
    checkpoints: int


@dataclass(frozen=True)
class CleanupPlan:
    """Threads to delete entirely, and threads to cut down to their latest checkpoint."""

    delete: list[str]
    compact: list[str]


def cleanup_plan(threads: list[ThreadActivity], now: datetime, retention: timedelta) -> CleanupPlan:
    """Delete threads idle longer than retention; compact idle threads with history to drop."""
    delete, compact = [], []
    for thread in threads:
        idle = now - thread.last_checkpoint_at
        if idle > retention:
            delete.append(thread.thread_id)
        elif idle > MIN_IDLE and thread.checkpoints > 1:
            compact.append(thread.thread_id)
    return CleanupPlan(delete=delete, compact=compact)
