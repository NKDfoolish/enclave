"""Runs: start, resume, cancel and report agent tasks on top of the checkpointed graph.

A run's durable state is its LangGraph checkpoint (thread_id = task ID). What only this process
knows is kept in memory: which runs are executing now, which were cancelled, and the last
unexpected error. After a restart that memory is empty, so a run that was executing reports
"interrupted" (its checkpoint still has steps to do) and the Core API can resume it. The Core
API records cancellations itself, so losing that set here is harmless.
"""

import asyncio
import logging
from collections.abc import Callable
from typing import Any

from langgraph.graph.state import CompiledStateGraph
from langgraph.types import Command, StateSnapshot
from opentelemetry import trace

from agent.app import metrics
from agent.app.graph import DocumentTools, RunContext, initial_state
from agent.domain.run import (
    CANCELLED,
    COMPLETED,
    FINAL,
    INTERRUPTED,
    NOT_STARTED,
    RUNNING,
    WAITING_APPROVAL,
    Limits,
    TransientError,
)

logger = logging.getLogger(__name__)
tracer = trace.get_tracer("agent.runs")


class RunConflictError(Exception):
    """Raised when a run cannot start or resume in its current state."""


class Runs:
    """Executes runs in background tasks of the current event loop.

    tools_for turns an MCP token into the DocumentTools a run uses; it is called on every start
    and resume because the Core API sends a fresh token each time.
    """

    def __init__(
        self,
        graph: CompiledStateGraph,
        tools_for: Callable[[str], DocumentTools],
        limits: Limits,
    ):
        self._graph = graph
        self._tools_for = tools_for
        self._limits = limits
        self._executing: dict[str, asyncio.Task] = {}
        self._cancelled: set[str] = set()
        self._errors: dict[str, str] = {}

    async def start(
        self, task_id: str, workspace_id: str, goal: str, mcp_token: str, request_id: str = ""
    ) -> None:
        """Start a new run; raise RunConflictError if the task already has one."""
        if task_id in self._executing or task_id in self._cancelled:
            raise RunConflictError("the run already exists")
        snapshot = await self._graph.aget_state(_config(task_id))
        if snapshot.values:
            raise RunConflictError("the run already exists")
        self._launch(task_id, initial_state(goal, workspace_id), mcp_token, request_id)

    async def resume(
        self, task_id: str, mcp_token: str, decision: dict | None = None, request_id: str = ""
    ) -> None:
        """Continue a run: with a decision if it waits for one, else after an interruption."""
        status = (await self.status_of(task_id))[0]
        if decision is not None and status == WAITING_APPROVAL:
            self._launch(task_id, Command(resume=decision), mcp_token, request_id)
        elif decision is None and status == INTERRUPTED:
            self._launch(task_id, None, mcp_token, request_id)
        else:
            raise RunConflictError(f"the run is {status}")

    async def cancel(self, task_id: str) -> None:
        """Stop a run now. Its next step never starts; the step in flight is abandoned."""
        self._cancelled.add(task_id)
        execution = self._executing.get(task_id)
        if execution is not None:
            execution.cancel()

    async def view(self, task_id: str) -> dict | None:
        """Return the run as the Core API shows it, or None if the task never started."""
        status, snapshot = await self.status_of(task_id)
        if status == NOT_STARTED:
            return None
        values: dict[str, Any] = snapshot.values if snapshot else {}
        usage = values.get("usage", {"steps": 0, "model_calls": 0, "cost_microusd": 0})
        return {
            "status": status,
            "steps": values.get("steps", []),
            "sources": values.get("sources", []),
            "comparison": values.get("comparison", ""),
            "draft": values.get("draft", ""),
            "pending_action": values.get("pending_action") if status == WAITING_APPROVAL else None,
            "document_id": values.get("document_id"),
            "usage": {
                **usage,
                "max_steps": self._limits.max_steps,
                "max_model_calls": self._limits.max_model_calls,
                "max_cost_microusd": self._limits.max_cost_microusd,
            },
            "error": values.get("error") or self._errors.get(task_id, ""),
        }

    async def status_of(self, task_id: str) -> tuple[str, StateSnapshot | None]:
        """Return the run's status and its latest checkpoint."""
        if task_id in self._cancelled:
            return CANCELLED, None
        snapshot = await self._graph.aget_state(_config(task_id))
        if task_id in self._executing:
            return RUNNING, snapshot
        if not snapshot.values:
            return NOT_STARTED, snapshot
        status = snapshot.values.get("status")
        if status in FINAL:
            return status, snapshot
        if any(task.interrupts for task in snapshot.tasks):
            return WAITING_APPROVAL, snapshot
        if snapshot.next:
            return INTERRUPTED, snapshot
        return status or COMPLETED, snapshot

    async def wait(self, task_id: str) -> None:
        """Wait until the run stops executing (finished, paused, failed or cancelled)."""
        execution = self._executing.get(task_id)
        if execution is not None:
            await asyncio.gather(execution, return_exceptions=True)

    async def close(self) -> None:
        """Cancel every executing run, at shutdown. Each resumes later from its checkpoint."""
        executions = list(self._executing.values())
        for execution in executions:
            execution.cancel()
        await asyncio.gather(*executions, return_exceptions=True)

    def _launch(self, task_id: str, graph_input: Any, mcp_token: str, request_id: str) -> None:
        """Execute the graph for task_id in a background task."""
        context = RunContext(
            task_id=task_id, tools=self._tools_for(mcp_token), request_id=request_id
        )
        self._errors.pop(task_id, None)
        execution = asyncio.create_task(self._execute(task_id, graph_input, context))
        self._executing[task_id] = execution

    async def _execute(self, task_id: str, graph_input: Any, context: RunContext) -> None:
        """Run the graph until it ends or pauses; record why it stopped if it did not.

        The span is a child of the request that started or resumed the run (the task copies
        the request's context), so one trace shows the request and the work it caused.
        """
        stopped_in = "error"
        with tracer.start_as_current_span(
            "agent run", attributes={"enclave.task_id": task_id}
        ) as span:
            try:
                # durability="sync" writes each checkpoint before the next step starts, so a
                # crash never loses a step that already had an effect.
                await self._graph.ainvoke(
                    graph_input, _config(task_id), context=context, durability="sync"
                )
                stopped_in = (await self.status_of(task_id))[0]
            except asyncio.CancelledError:
                stopped_in = CANCELLED
                logger.info("run %s cancelled", task_id)
                raise
            except TransientError as exc:
                stopped_in = INTERRUPTED
                logger.warning("run %s interrupted: %s", task_id, exc)
                self._errors[task_id] = str(exc)
            except Exception as exc:
                logger.exception("run %s stopped by an unexpected error", task_id)
                self._errors[task_id] = f"unexpected error: {type(exc).__name__}"
            finally:
                self._executing.pop(task_id, None)
                span.set_attribute("enclave.run_status", stopped_in)
                metrics.RUN_STOPS.labels(stopped_in).inc()


def _config(task_id: str) -> dict:
    """Return the LangGraph config for a task's thread. Holds no secrets: it is checkpointed."""
    return {"configurable": {"thread_id": task_id}}
