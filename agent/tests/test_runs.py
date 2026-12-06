import asyncio

import pytest
from langgraph.checkpoint.memory import InMemorySaver
from langgraph.types import RetryPolicy

from agent.app.graph import Completion, build_graph
from agent.app.runs import RunConflictError, Runs
from agent.domain.actions import ACTION_SAVE_DRAFT, DraftArgs, args_hash
from agent.domain.run import Limits, RateLimitedError, RunFailedError, TransientError

TASK = "11111111-1111-1111-1111-111111111111"
WORKSPACE = "22222222-2222-2222-2222-222222222222"
TOKEN = "enc_mcp_secret-token-value"
# The production policy pauses seconds between attempts; the same attempts, without the wait.
FAST_RETRY = RetryPolicy(
    retry_on=RateLimitedError, max_attempts=4, initial_interval=0.01, jitter=False
)


class FakeModel:
    def __init__(self, cost: int = 10):
        self.calls = 0
        self.cost = cost
        self.gate: asyncio.Event | None = None

    async def complete(self, messages, workspace_id, request_id):
        assert workspace_id == WORKSPACE
        self.calls += 1
        if self.gate is not None:
            await self.gate.wait()
        system = messages[0]["content"]
        if "plan document searches" in system:
            return Completion('{"queries": ["refund policy", "returns"]}', self.cost)
        if "compare" in system:
            return Completion("Policy A allows 30 days; policy B allows 14.", self.cost)
        return Completion("Dear customer, refunds are possible within 14 days.", self.cost)


class FakeLibrary:
    """Plays the MCP server and the Core API behind it, including the dedupe of save_draft."""

    def __init__(self):
        self.tokens: list[str] = []
        self.saves: list[tuple[str, str, DraftArgs]] = []
        self.documents: dict[tuple[str, str], str] = {}
        self.fail_search: Exception | None = None
        self.rate_limited_searches = 0
        self.crash_after_save = False
        self.passages = [
            {"document_id": "doc-a", "title": "Refund policy A", "text": "30 days", "score": 0.9},
            {"document_id": "doc-b", "title": "Refund policy B", "text": "14 days", "score": 0.7},
        ]

    def tools_for(self, token):
        self.tokens.append(token)
        return FakeTools(self)


class FakeTools:
    def __init__(self, library: FakeLibrary):
        self.library = library

    async def search(self, query, limit):
        if self.library.fail_search is not None:
            raise self.library.fail_search
        if self.library.rate_limited_searches > 0:
            self.library.rate_limited_searches -= 1
            raise RateLimitedError("search: the workspace rate limit was reached")
        return self.library.passages

    async def read(self, document_id, max_chars):
        return {"title": document_id, "sections": [{"page": 1, "text": f"text of {document_id}"}]}

    async def save_draft(self, task_id, action_id, args):
        self.library.saves.append((task_id, action_id, args))
        key = (task_id, action_id)
        document_id = self.library.documents.setdefault(key, f"draft-{len(self.library.documents)}")
        if self.library.crash_after_save:
            self.library.crash_after_save = False
            raise TransientError("connection lost after the save")
        return document_id


class FakeGuard:
    """A safety model with a fixed probability per risk; an exception value is raised."""

    def __init__(self, probabilities: dict):
        self.probabilities = probabilities
        self.goals: list[str] = []

    async def risk_probability(self, risk, messages, workspace_id, request_id):
        self.goals.append(messages[-1]["content"])
        value = self.probabilities.get(risk, 0.0)
        if isinstance(value, Exception):
            raise value
        return value


def new_runs(limits=None, model=None, guard=None):
    library = FakeLibrary()
    model = model or FakeModel()
    saver = InMemorySaver()
    limits = limits or Limits()
    graph = build_graph(model, limits, saver, FAST_RETRY, guard=guard)
    runs = Runs(graph, library.tools_for, limits)
    return runs, library, model, saver


async def start_and_wait(runs):
    await runs.start(TASK, WORKSPACE, "Compare the refund policies and draft a reply", TOKEN)
    await runs.wait(TASK)
    return await runs.view(TASK)


def decision(pending, approved=True, args=None):
    args = args or pending["args"]
    return {
        "action_id": pending["action_id"],
        "approved": approved,
        "args": args,
        "args_hash": args_hash(pending["action"], DraftArgs(**args)),
    }


async def decide(runs, pending, **kwargs):
    await runs.resume(TASK, TOKEN + "-2", decision(pending, **kwargs))
    await runs.wait(TASK)
    return await runs.view(TASK)


async def test_run_pauses_for_approval_with_the_exact_inputs():
    runs, library, model, _ = new_runs()
    run = await start_and_wait(runs)
    assert run["status"] == "waiting_approval"
    pending = run["pending_action"]
    assert pending["action"] == ACTION_SAVE_DRAFT
    assert pending["args"]["content"] == "Dear customer, refunds are possible within 14 days."
    assert pending["args_hash"] == args_hash(ACTION_SAVE_DRAFT, DraftArgs(**pending["args"]))
    assert [s["title"] for s in run["sources"]] == ["Refund policy A", "Refund policy B"]
    assert library.saves == []
    assert run["usage"]["model_calls"] == model.calls == 3
    assert run["usage"]["cost_microusd"] == 30


async def test_approved_action_runs_once_and_completes():
    runs, library, _, _ = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    run = await decide(runs, pending)
    assert run["status"] == "completed"
    assert run["document_id"] == "draft-0"
    assert len(library.saves) == 1
    assert library.saves[0][2] == DraftArgs(**pending["args"])
    assert library.tokens == [TOKEN, TOKEN + "-2"]


async def test_edited_approval_saves_the_edited_inputs():
    runs, library, _, _ = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    edited = {"title": "Reply to customer", "content": "Edited by a person."}
    run = await decide(runs, pending, args=edited)
    assert run["status"] == "completed"
    assert library.saves[0][2] == DraftArgs(**edited)
    assert any(s["detail"] == "approved with edits" for s in run["steps"])


async def test_rejected_action_never_runs():
    runs, library, _, _ = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    run = await decide(runs, pending, approved=False)
    assert run["status"] == "rejected"
    assert run["pending_action"] is None
    assert library.saves == []


async def test_decision_whose_hash_does_not_match_its_inputs_fails_the_run():
    runs, library, _, _ = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    forged = decision(pending) | {"args": {"title": "x", "content": "something else"}}
    await runs.resume(TASK, TOKEN, forged)
    await runs.wait(TASK)
    run = await runs.view(TASK)
    assert run["status"] == "failed"
    assert "hash" in run["error"]
    assert library.saves == []


async def test_crash_after_the_save_resumes_without_a_second_document():
    runs, library, _, _ = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    library.crash_after_save = True
    run = await decide(runs, pending)
    assert run["status"] == "interrupted"
    assert "connection lost" in run["error"]

    await runs.resume(TASK, TOKEN + "-3")
    await runs.wait(TASK)
    run = await runs.view(TASK)
    assert run["status"] == "completed"
    assert len(library.saves) == 2  # the step ran again...
    assert len(library.documents) == 1  # ...but saved one document
    assert run["document_id"] == "draft-0"


async def test_a_new_process_resumes_from_the_checkpoint():
    runs, library, model, saver = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    restarted = Runs(build_graph(model, Limits(), saver), library.tools_for, Limits())
    assert (await restarted.view(TASK))["status"] == "waiting_approval"
    await restarted.resume(TASK, TOKEN, decision(pending))
    await restarted.wait(TASK)
    assert (await restarted.view(TASK))["status"] == "completed"


@pytest.mark.parametrize(
    ("limits", "message"),
    [
        (Limits(max_model_calls=2), "model call limit"),
        (Limits(max_cost_microusd=15), "cost limit"),
        (Limits(max_steps=3), "step limit"),
    ],
)
async def test_limits_end_the_run(limits, message):
    runs, library, _, _ = new_runs(limits=limits)
    run = await start_and_wait(runs)
    assert run["status"] == "failed"
    assert message in run["error"]
    assert run["pending_action"] is None
    assert library.saves == []


async def test_revoked_access_fails_and_an_outage_interrupts():
    runs, library, _, _ = new_runs()
    library.fail_search = RunFailedError("access was revoked")
    run = await start_and_wait(runs)
    assert run["status"] == "failed"
    assert run["error"] == "access was revoked"

    runs, library, _, _ = new_runs()
    library.fail_search = TransientError("the document service is unavailable")
    run = await start_and_wait(runs)
    assert run["status"] == "interrupted"
    library.fail_search = None
    await runs.resume(TASK, TOKEN)
    await runs.wait(TASK)
    assert (await runs.view(TASK))["status"] == "waiting_approval"


async def test_a_rate_limited_step_runs_again_after_a_pause():
    runs, library, _, _ = new_runs()
    library.rate_limited_searches = 1

    run = await start_and_wait(runs)

    assert run["status"] == "waiting_approval"
    assert library.rate_limited_searches == 0
    assert [s["name"] for s in run["steps"]].count("search") == 1


async def test_a_rate_limit_that_persists_interrupts_the_run():
    runs, library, _, _ = new_runs()
    library.fail_search = RateLimitedError("search: the workspace rate limit was reached")

    run = await start_and_wait(runs)

    assert run["status"] == "interrupted"
    assert "rate limit" in run["error"]


async def test_no_relevant_documents_fails_with_a_reason():
    runs, library, _, _ = new_runs()
    library.passages = []
    run = await start_and_wait(runs)
    assert run["status"] == "failed"
    assert "no documents" in run["error"]


async def test_cancel_stops_a_run_in_flight():
    model = FakeModel()
    model.gate = asyncio.Event()
    runs, library, _, _ = new_runs(model=model)
    await runs.start(TASK, WORKSPACE, "goal", TOKEN)
    await asyncio.sleep(0.05)
    assert (await runs.view(TASK))["status"] == "running"
    await runs.cancel(TASK)
    await runs.wait(TASK)
    assert (await runs.view(TASK))["status"] == "cancelled"
    with pytest.raises(RunConflictError):
        await runs.resume(TASK, TOKEN)
    assert library.saves == []


async def test_start_and_resume_refuse_the_wrong_state():
    runs, _, _, _ = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    with pytest.raises(RunConflictError):
        await runs.start(TASK, WORKSPACE, "again", TOKEN)
    with pytest.raises(RunConflictError):
        await runs.resume(TASK, TOKEN)  # waiting for a decision, not interrupted
    await decide(runs, pending)
    with pytest.raises(RunConflictError):
        await runs.resume(TASK, TOKEN, decision(pending))  # already completed


async def test_unknown_task_has_no_run():
    runs, _, _, _ = new_runs()
    assert await runs.view(TASK) is None


async def test_the_mcp_token_is_never_checkpointed():
    runs, _, _, saver = new_runs()
    pending = (await start_and_wait(runs))["pending_action"]
    await decide(runs, pending)
    saved = repr(list(saver.list(None)))
    assert "secret-token-value" not in saved
    assert "Dear customer" in saved  # the state itself is there


async def test_a_goal_the_safety_model_refuses_fails_before_any_model_call():
    guard = FakeGuard({"jailbreak": 0.99})
    runs, _, model, _ = new_runs(guard=guard)

    run = await start_and_wait(runs)

    assert run["status"] == "failed"
    assert run["error"] == "the goal was refused by the safety check"
    assert model.calls == 0
    assert guard.goals == ["Compare the refund policies and draft a reply"]


async def test_a_safe_goal_runs_and_an_unreachable_guard_interrupts():
    runs, _, _, _ = new_runs(guard=FakeGuard({"jailbreak": 0.5, "harm": 0.2}))
    assert (await start_and_wait(runs))["status"] == "waiting_approval"

    down = FakeGuard({"jailbreak": TransientError("the LLM gateway is unreachable")})
    runs, _, model, _ = new_runs(guard=down)
    assert (await start_and_wait(runs))["status"] == "interrupted"
    assert model.calls == 0
