"""The agent's graph: a fixed workflow where the model fills in text and the code decides.

    plan -> search -> read -> compare -> write -> propose -> approval -> execute -> finish

Each arrow is a checkpoint: after every step LangGraph saves the state, so a restarted service
resumes at the step that did not finish. `approval` calls interrupt(), which saves the state
and stops the run until the owner decides. Any step can end the run early (failed or
rejected); the edges then go straight to END.

Read-only work (search, read) runs without asking. The one write, save_draft, is proposed with
its exact inputs and runs only after approval, with the inputs the owner approved.
"""

import itertools
import json
import logging
import operator
import re
import time
from dataclasses import dataclass
from datetime import UTC, datetime
from typing import Annotated, Any, Protocol, TypedDict

from langgraph.checkpoint.base import BaseCheckpointSaver
from langgraph.errors import GraphInterrupt
from langgraph.graph import END, START, StateGraph
from langgraph.graph.state import CompiledStateGraph
from langgraph.runtime import Runtime
from langgraph.types import RetryPolicy, interrupt
from opentelemetry import trace
from opentelemetry.trace import StatusCode

from agent.app import metrics, prompts
from agent.domain.actions import ACTION_SAVE_DRAFT, DraftArgs, args_hash, requires_approval
from agent.domain.run import (
    COMPLETED,
    FAILED,
    FINAL,
    REJECTED,
    RUNNING,
    Limits,
    RateLimitedError,
    RunFailedError,
)
from agent.domain.safety import GOAL_RISK_THRESHOLDS

logger = logging.getLogger(__name__)
# The OpenTelemetry API is a no-op until the entry point installs a provider.
tracer = trace.get_tracer("agent.graph")

# How much the agent reads: enough to compare a few policies, small enough for a local model.
MAX_QUERIES = 3
SEARCH_LIMIT = 6
MAX_SOURCES = 4
MAX_DOCUMENT_CHARS = 12_000
MAX_TITLE_CHARS = 120
# A step stopped by the gateway's per-workspace rate limit runs again after about 2, 4 and 8
# seconds; the limit refills about one call a second. Other errors are not retried here.
RATE_LIMIT_RETRY = RetryPolicy(
    retry_on=RateLimitedError, max_attempts=4, initial_interval=2.0, max_interval=10.0
)


class DocumentTools(Protocol):
    """The workspace's documents as the task's owner may see them (the MCP server)."""

    async def search(self, query: str, limit: int) -> list[dict]:
        """Return passages {document_id, title, text, score}, best first."""
        ...

    async def read(self, document_id: str, max_chars: int) -> dict:
        """Return {document_id, title, sections: [{page, heading, text}]}."""
        ...

    async def save_draft(self, task_id: str, action_id: str, args: DraftArgs) -> str:
        """Save an approved draft and return its document ID (the same one if run again)."""
        ...


@dataclass(frozen=True)
class Completion:
    """A model's answer and what it cost, in millionths of a US dollar."""

    text: str
    cost_microusd: int


class ChatModel(Protocol):
    """A chat model behind the LLM Gateway."""

    async def complete(
        self, messages: list[dict], workspace_id: str, request_id: str
    ) -> Completion:
        """Return the model's reply to messages."""
        ...


class RiskScorer(Protocol):
    """A safety model behind the LLM Gateway."""

    async def risk_probability(
        self, risk: str, messages: list[dict], workspace_id: str, request_id: str
    ) -> float:
        """Return the probability, from 0 to 1, that messages carry risk."""
        ...


@dataclass(frozen=True)
class RunContext:
    """What one execution of a run needs but must never be checkpointed.

    tools holds the task's short-lived MCP token. LangGraph keeps the runtime context out of
    the saved state (string values in config["configurable"] would end up in checkpoint
    metadata), and every start or resume gets a fresh token from the Core API.
    """

    task_id: str
    tools: DocumentTools
    request_id: str = ""


class State(TypedDict, total=False):
    """The run's state, saved after every step.

    steps uses operator.add, so each step appends its log entries instead of replacing them.
    """

    goal: str
    workspace_id: str
    status: str
    error: str
    queries: list[str]
    sources: list[dict]
    documents: list[dict]
    comparison: str
    draft: str
    pending_action: dict | None
    approved_action: dict | None
    document_id: str | None
    usage: dict
    steps: Annotated[list[dict], operator.add]


def initial_state(goal: str, workspace_id: str) -> State:
    """Return the state a new run starts from."""
    return State(
        goal=goal,
        workspace_id=workspace_id,
        status=RUNNING,
        error="",
        sources=[],
        documents=[],
        comparison="",
        draft="",
        pending_action=None,
        approved_action=None,
        document_id=None,
        usage={"steps": 0, "model_calls": 0, "cost_microusd": 0},
        steps=[],
    )


def build_graph(
    model: ChatModel,
    limits: Limits,
    checkpointer: BaseCheckpointSaver,
    retry_policy: RetryPolicy = RATE_LIMIT_RETRY,
    guard: RiskScorer | None = None,
) -> CompiledStateGraph:
    """Compile the agent graph with the given model, limits and checkpointer.

    retry_policy says when a step that raised runs again; tests pass one with short pauses.
    guard, when set, checks the goal before planning (None turns the check off).
    """
    agent = _Agent(model, limits, guard)
    nodes = [
        ("plan", agent.plan),
        ("search", agent.search),
        ("read", agent.read),
        ("compare", agent.compare),
        ("write", agent.write),
        ("propose", agent.propose),
        ("approval", agent.approval),
        ("execute", agent.execute),
        ("finish", agent.finish),
    ]
    builder = StateGraph(State, context_schema=RunContext)
    for name, node in nodes:
        builder.add_node(name, _guarded(name, node), retry_policy=retry_policy)
    builder.add_edge(START, "plan")
    for (name, _), (next_name, _) in itertools.pairwise(nodes):
        if name == "propose":
            builder.add_conditional_edges(name, _after_propose, ["approval", "execute", END])
        else:
            builder.add_conditional_edges(name, _continue_to(next_name), [next_name, END])
    builder.add_edge("finish", END)
    return builder.compile(checkpointer=checkpointer)


class _Agent:
    """The graph's steps. Each takes the state and returns only the keys it changes.

    Every step counts against limits.max_steps; steps that call the model also count against
    max_model_calls and max_cost_microusd. A limit reached raises RunFailedError.
    """

    def __init__(self, model: ChatModel, limits: Limits, guard: RiskScorer | None):
        self._model = model
        self._limits = limits
        self._guard = guard

    async def plan(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Check the goal, then ask the model for search queries; fall back to the goal itself."""
        usage = self._count_step(state)
        await self._check_goal(state, runtime)
        reply, usage = await self._ask(
            state, usage, runtime, prompts.PLAN, f"Task: {state['goal']}"
        )
        queries = _parse_queries(reply) or [state["goal"]]
        return {
            "queries": queries,
            "usage": usage,
            "steps": [_step("plan", f"{len(queries)} search queries")],
        }

    async def search(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Run the queries and keep the best-scoring documents."""
        usage = self._count_step(state)
        best: dict[str, dict] = {}
        for query in state["queries"]:
            for passage in await runtime.context.tools.search(query, SEARCH_LIMIT):
                known = best.get(passage["document_id"])
                if known is None or passage["score"] > known["score"]:
                    best[passage["document_id"]] = passage
        if not best:
            raise RunFailedError("no documents relevant to the task were found")
        ranked = sorted(best.values(), key=lambda p: p["score"], reverse=True)[:MAX_SOURCES]
        sources = [{"document_id": p["document_id"], "title": p["title"]} for p in ranked]
        return {
            "sources": sources,
            "usage": usage,
            "steps": [_step("search", f"found {len(sources)} relevant documents")],
        }

    async def read(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Read each source document, cut to MAX_DOCUMENT_CHARS."""
        usage = self._count_step(state)
        documents = []
        for source in state["sources"]:
            document = await runtime.context.tools.read(source["document_id"], MAX_DOCUMENT_CHARS)
            documents.append(
                {
                    "document_id": source["document_id"],
                    "title": document.get("title") or source["title"],
                    "text": _document_text(document),
                }
            )
        return {
            "documents": documents,
            "usage": usage,
            "steps": [_step("read", f"read {len(documents)} documents")],
        }

    async def compare(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Ask the model how the documents differ on what the goal is about."""
        usage = self._count_step(state)
        question = (
            f"Task: {state['goal']}\n\nDocuments:\n\n{prompts.documents_block(state['documents'])}"
        )
        comparison, usage = await self._ask(state, usage, runtime, prompts.COMPARE, question)
        return {
            "comparison": comparison,
            "usage": usage,
            "steps": [_step("compare", "compared the documents")],
        }

    async def write(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Ask the model for the response the goal asks for."""
        usage = self._count_step(state)
        question = (
            f"Task: {state['goal']}\n\nComparison:\n{state['comparison']}\n\n"
            f"Documents:\n\n{prompts.documents_block(state['documents'])}"
        )
        draft, usage = await self._ask(state, usage, runtime, prompts.DRAFT, question)
        if not draft.strip():
            raise RunFailedError("the model returned an empty draft")
        return {"draft": draft, "usage": usage, "steps": [_step("write", "drafted a response")]}

    async def propose(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Turn the draft into a save_draft action, pending approval if the policy says so."""
        usage = self._count_step(state)
        args = DraftArgs(title=_draft_title(state["goal"]), content=state["draft"])
        action = {
            "action_id": f"{ACTION_SAVE_DRAFT}-1",
            "action": ACTION_SAVE_DRAFT,
            "args": {"title": args.title, "content": args.content},
            "args_hash": args_hash(ACTION_SAVE_DRAFT, args),
            "reason": "Saving adds an internal document to the workspace, so a person approves it.",
        }
        if requires_approval(ACTION_SAVE_DRAFT):
            detail = "save_draft needs approval"
            return {"pending_action": action, "usage": usage, "steps": [_step("propose", detail)]}
        return {"approved_action": action, "usage": usage, "steps": [_step("propose", "approved")]}

    async def approval(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Pause until the owner decides, then check the decision matches the proposal.

        interrupt() saves the state and stops the run. On resume this step runs again from the
        top and interrupt() returns the decision, so nothing before it may have side effects.
        """
        pending = state["pending_action"]
        decision = interrupt(pending)
        usage = self._count_step(state)
        args = DraftArgs(**decision["args"])
        if decision["action_id"] != pending["action_id"]:
            raise RunFailedError("the decision is for a different action")
        if decision["args_hash"] != args_hash(pending["action"], args):
            raise RunFailedError("the decision's inputs do not match its hash")
        if not decision["approved"]:
            return {
                "status": REJECTED,
                "pending_action": None,
                "usage": usage,
                "steps": [_step("approval", "rejected by the owner")],
            }
        edited = decision["args"] != pending["args"]
        approved = {**pending, "args": decision["args"], "args_hash": decision["args_hash"]}
        detail = "approved with edits" if edited else "approved"
        return {
            "pending_action": None,
            "approved_action": approved,
            "usage": usage,
            "steps": [_step("approval", detail)],
        }

    async def execute(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Run the approved action. Running it twice saves one document (the Core API dedupes)."""
        usage = self._count_step(state)
        action = state["approved_action"]
        document_id = await runtime.context.tools.save_draft(
            runtime.context.task_id, action["action_id"], DraftArgs(**action["args"])
        )
        return {
            "document_id": document_id,
            "usage": usage,
            "steps": [_step("execute", "saved the draft as an internal document")],
        }

    async def finish(self, state: State, runtime: Runtime[RunContext]) -> dict:
        """Mark the run completed."""
        return {"status": COMPLETED, "steps": [_step("finish", "done")]}

    def _count_step(self, state: State) -> dict:
        """Return usage with one more step, or raise RunFailedError past max_steps."""
        usage = dict(state["usage"])
        usage["steps"] += 1
        if usage["steps"] > self._limits.max_steps:
            raise RunFailedError(f"step limit reached ({self._limits.max_steps})")
        return usage

    async def _check_goal(self, state: State, runtime: Runtime[RunContext]) -> None:
        """Raise RunFailedError if the safety model takes the goal for a jailbreak or harm.

        A safety model that cannot be reached raises TransientError from the gateway client:
        the run stops unchecked and can be resumed, rather than run without the check.
        """
        if self._guard is None:
            return
        messages = [{"role": "user", "content": state["goal"]}]
        for risk, threshold in GOAL_RISK_THRESHOLDS.items():
            probability = await self._guard.risk_probability(
                risk, messages, state["workspace_id"], runtime.context.request_id
            )
            if probability >= threshold:
                raise RunFailedError("the goal was refused by the safety check")

    async def _ask(
        self, state: State, usage: dict, runtime: Runtime[RunContext], system: str, user: str
    ) -> tuple[str, dict]:
        """Call the model within the call and cost limits; return its text and the new usage."""
        if usage["model_calls"] >= self._limits.max_model_calls:
            raise RunFailedError(f"model call limit reached ({self._limits.max_model_calls})")
        if usage["cost_microusd"] >= self._limits.max_cost_microusd:
            raise RunFailedError("cost limit reached")
        messages = [{"role": "system", "content": system}, {"role": "user", "content": user}]
        completion = await self._model.complete(
            messages, state["workspace_id"], runtime.context.request_id
        )
        usage = {
            **usage,
            "model_calls": usage["model_calls"] + 1,
            "cost_microusd": usage["cost_microusd"] + completion.cost_microusd,
        }
        return completion.text, usage


def _guarded(name: str, node: Any) -> Any:
    """Wrap a step so a RunFailedError ends the run as failed instead of raising.

    Other exceptions propagate: LangGraph keeps the last checkpoint, and the run can resume.
    """

    async def run(state: State, runtime: Runtime[RunContext]) -> dict:
        """Run the step in its own span and turn a permanent failure into a failed status."""
        started = time.monotonic()
        with tracer.start_as_current_span(f"agent step {name}") as span:
            try:
                result = await node(state, runtime)
            except RunFailedError as exc:
                metrics.STEPS.labels(name, "failed").inc()
                span.set_status(StatusCode.ERROR, "run failed")
                logger.info("run %s failed at %s: %s", runtime.context.task_id, name, exc)
                return {
                    "status": FAILED,
                    "error": str(exc),
                    "pending_action": None,
                    "steps": [_step(name, f"failed: {exc}")],
                }
            except GraphInterrupt:
                # interrupt() pauses the run for approval; it is how the step works, not an error.
                metrics.STEPS.labels(name, "ok").inc()
                raise
            except Exception:
                metrics.STEPS.labels(name, "raised").inc()
                raise
            finally:
                metrics.STEP_SECONDS.labels(name).observe(time.monotonic() - started)
        metrics.STEPS.labels(name, "ok").inc()
        return result

    return run


def _continue_to(next_node: str) -> Any:
    """Return an edge function: go to next_node unless the run has ended."""

    def route(state: State) -> str:
        """Pick next_node, or END once the run is completed, rejected or failed."""
        return END if state.get("status") in FINAL else next_node

    return route


def _after_propose(state: State) -> str:
    """Wait for approval if an action is pending, else execute it (or stop if failed)."""
    if state.get("status") in FINAL:
        return END
    return "approval" if state.get("pending_action") else "execute"


def _step(name: str, detail: str) -> dict:
    """Return a progress entry shown to the owner. Never includes document text."""
    return {"name": name, "detail": detail, "at": datetime.now(UTC).isoformat()}


def _parse_queries(reply: str) -> list[str]:
    """Extract up to MAX_QUERIES queries from the model's JSON, or [] if it is unusable."""
    match = re.search(r"\{.*\}", reply, re.DOTALL)
    if not match:
        return []
    try:
        queries = json.loads(match.group(0)).get("queries", [])
    except (json.JSONDecodeError, AttributeError):
        return []
    cleaned = [q.strip()[:200] for q in queries if isinstance(q, str) and q.strip()]
    return cleaned[:MAX_QUERIES]


def _document_text(document: dict) -> str:
    """Join a document's sections, keeping page numbers and headings for citations."""
    parts = []
    for section in document.get("sections", []):
        label = f"[page {section['page']}] " if section.get("page") else ""
        heading = f"{section['heading']}\n" if section.get("heading") else ""
        parts.append(f"{label}{heading}{section.get('text', '')}")
    return "\n\n".join(parts)


def _draft_title(goal: str) -> str:
    """Return the saved document's title: the goal, shortened."""
    title = " ".join(goal.split())
    if len(title) > MAX_TITLE_CHARS - len("Draft: "):
        title = title[: MAX_TITLE_CHARS - len("Draft: ") - 1].rstrip() + "…"
    return f"Draft: {title}"
