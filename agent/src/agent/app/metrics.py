"""Prometheus metrics of runs: how they stop and which steps fail.

Labels are step names and outcomes only, never tasks, workspaces or content.
"""

from prometheus_client import Counter, Histogram

RUN_STOPS = Counter(
    "agent_run_stops_total",
    "Times a run stopped executing, by the status it stopped in: waiting_approval, completed, "
    "rejected, failed, interrupted, cancelled or error.",
    ["status"],
)
STEPS = Counter(
    "agent_steps_total",
    "Graph steps executed, by step and outcome: ok, failed (ends the run) or raised "
    "(a transient error; LangGraph may retry the step).",
    ["step", "outcome"],
)
STEP_SECONDS = Histogram(
    "agent_step_duration_seconds",
    "Time one step took, model calls and tool calls included.",
    ["step"],
    buckets=(0.1, 0.5, 1, 2, 5, 10, 20, 30, 60, 120),
)
