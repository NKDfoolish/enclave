# ADR 0009: An approval-gated agent: LangGraph in Python, tasks and approvals in the Core API

- Status: accepted
- Date: 2026-12-05

## Context

Part 7 adds an agent that, given a goal such as "find the relevant policies, summarize the
differences, and prepare a response for review", searches the workspace's documents, compares
them and drafts a response, using the MCP tools of Part 6 and the gateway's models. The plan
asks for:

- Postgres checkpoints, so a run survives a restart and resumes where it stopped;
- step and cost limits;
- code policies that decide which actions need a human's approval, with the approval bound to
  the exact action and inputs (changed inputs need a fresh approval);
- a persisted action never runs twice;
- permissions checked again after every pause;
- a UI for approvals, and a fixed evaluation set with baseline results.

The hard part is not the model. An agent is a long-running program that pauses for days,
crashes mid-step and acts on a person's behalf. Every choice below is about who may act, and
what happens when something stops halfway.

Flows: [agent](../flows/agent.md) (56–61). Concepts: [Part 7 learnings](../learnings/part-7-agent.md).
Running it: [agent/README.md](../../agent/README.md).

## Decision

### 1. Two owners: the Core API owns tasks and approvals, the agent service owns runs

| Lives in | What | Why there |
|---|---|---|
| Core API (`api/internal/agent`), tables `agent_tasks`, `agent_approvals` | who started a task, who may see it, every approval or rejection, what an approved action created | Access decisions stay in the one service that knows members and roles (ADR 0001). The audit trail of approvals is business data and outlives any agent implementation. |
| Agent service (`agent/`, Python), schema `agent_checkpoints` | the run: graph state after every step, the pending action | The graph runtime owns its own checkpoint format; nothing else reads it. |

The browser never reaches the agent service. The Core API checks the session and ownership, then
calls the agent over an internal HTTP API with a shared service token (`AGENT_SERVICE_TOKEN`).

| Option | Why not |
|---|---|
| **Everything in the agent service** (it stores tasks and approvals and checks users) | It would need the JWT key or a second user store, and a second implementation of roles. A bug there could approve or reveal another member's task. |
| **Agent inside the Core API process (Go)** | LangGraph, the reference library for durable agent graphs (checkpoints, `interrupt()`), is Python; Go has no equivalent with the same durability story. And a model-driven loop does not belong in the process that holds the database credentials. |
| **A job queue (outbox) instead of HTTP calls** | Start/resume/cancel need an immediate answer ("the agent is down" must show in the UI), and the run itself already has durable state in its checkpoints. The outbox (ADR 0003) remains the tool for fire-and-forget work. |

### 2. LangGraph with a fixed graph, not a free-running tool loop

```text
plan → search → read → compare → write → propose → approval → execute → finish
```

The model writes text in four places (queries, comparison, draft; one call each, plus planning).
The code decides the order of steps, which documents to read, and which action to propose.

| Option | Why not |
|---|---|
| **ReAct loop** (the model picks the next tool each turn) | More flexible, but the number of model calls, the actions taken and their order are unbounded and untestable. For a workflow whose shape is known, a fixed graph is cheaper, faster on small local models and easy to test with fakes. A later version can add a bounded loop inside `search`. |
| **Hand-written state machine + own checkpoint table** | Possible, and the outbox shows how. But resuming mid-graph, `interrupt()`/resume with a value, and checkpoint storage are exactly what LangGraph provides and is known for; re-implementing them would be the bulk of the work. |
| **Temporal / a workflow engine** | The strongest durability model (deterministic replay), but a new cluster to run for one feature, and its replay model is heavier to learn than "checkpoint after each step". |

Checkpoints go to Postgres (`AsyncPostgresSaver`) in their own schema, created by migration
00008 and filled by the library's `setup()`. Runs use `durability="sync"`: each checkpoint is
written before the next step starts.

### 3. Reads through MCP with a task-scoped token; one write, behind approval

The agent has no database access and no document credentials. On every start, resume and
decision the Core API mints a new MCP token (`mcp_tokens.kind = 'agent'`, bound to the task,
30 minutes) for the task's owner and hands it to the agent. Through the Part 6 MCP server the
agent sees exactly what the owner may see *now*.

- Agent tokens are not personal tokens: they are hidden from the token list, not counted in the
  limit of five, and work even if the workspace does not allow external MCP clients (the agent
  is Enclave's own; its model calls go through the gateway and its provider policy).
- The token travels in LangGraph's runtime `context`, never in the state or the config: string
  values in `config["configurable"]` are copied into checkpoint metadata. A test checks the
  token never reaches a checkpoint.
- Cancelling a task revokes its tokens, so even a step in flight can read and write no more.

The only action with a side effect is `save_draft` (save the draft as an internal document). It
is an MCP tool listed only to agent tokens, and it calls `POST /v1/mcp/drafts`.

### 4. An approval binds to `sha256(action ‖ 0 ‖ title ‖ 0 ‖ content)`

When the owner approves (possibly after editing the draft), the Core API stores
`agent_approvals(task_id, action_id, args_hash, decision)`. `save_draft` runs only if a stored
**approved** row has the hash of exactly the inputs it is called with. Go and Python compute the
same hash and both test suites pin the same value.

- Changed inputs (edited after approval, or a different draft) give a different hash → `403
  approval_required`, so they need a fresh decision.
- The policy is code (`requires_approval` in `agent/src/agent/domain/actions.py`); unknown actions
  require approval. It is the first gate; the Core API's hash check is the one that cannot be
  skipped, since the agent cannot write any other way.

| Option | Why not |
|---|---|
| **Approve "the task" or "the next action"** | The agent could then save something other than what the person read. |
| **Store the full approved inputs and compare** | Same guarantee, more storage; a hash also fits the unique key `(task_id, action_id, args_hash)`. |

### 5. Idempotency by a deterministic document ID

The saved document's ID is UUIDv5(task, action_id). `document.SaveText` creates the row if it is
missing, uploads only while the document is still `uploading`, and otherwise returns what exists.
The approval row records `executed_at` and `document_id`, and a second call answers
`replayed: true`. So a crash after the save but before the checkpoint, when the `execute` step
runs again on resume, finds the same document instead of creating a second one.

### 6. Permissions are checked again at three points

1. **Minting a token** (start, resume, decision): the owner must still be a member.
2. **Every MCP call**: the Core API resolves the token's member and current role (Part 6).
3. **Executing the action**: `SaveText` requires a role that may add documents *at that moment*.
   A member demoted to client after approving gets `403 forbidden`, and the run fails.

### 7. Limits and failure modes

Per task (configurable): 12 steps, 6 model calls, $0.20 (in micro-dollars, from the gateway's new
`X-Enclave-Cost-Microusd` header). A limit ends the run as `failed` with the reason.

| Failure | Run status | What the owner can do |
|---|---|---|
| Access revoked, a limit reached, no relevant documents, a refused action | `failed` | start a new task |
| MCP server, gateway or Core API unreachable; agent process restarted | `interrupted` | Resume (a fresh token is minted) |
| Agent service down | `unavailable` (task still listed) | Resume later |
| Cancelled | `cancelled` (recorded in `agent_tasks.cancelled_at`) | nothing |

## Consequences

- A task can wait for approval indefinitely at no cost: nothing runs while it waits, and its
  state is one checkpoint.
- The agent service is stateless apart from Postgres; it can be restarted at any time.
- Two stores describe one task (Core API rows, agent checkpoints). The Core API's rows win where
  they disagree (a cancelled task shows `cancelled` whatever the checkpoint says).
- `agent_checkpoints` grows with every step. A cleanup of finished threads is left for later.
- Adding a second write action means: a policy entry, an MCP tool for agent tokens only, a
  Core API endpoint that checks the hash, and an idempotency key for its side effect.
