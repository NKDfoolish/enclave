# Part 7: Agent (Python, LangGraph) — Summary

Branch: `local-parts-5-7`. Flow diagrams: [agent](../flows/agent.md) (flows 56–62). Decisions and
alternatives: [ADR 0009](../adr/0009-agent.md). Running it: [agent/README.md](../../agent/README.md).

The plan's "Done when" criteria:

- [x] Demo "Find the relevant policies, summarize the differences, and prepare a response for
  review" under the caller's permissions. **Run live through the web API with local models: the
  agent found both refund policies, compared them, drafted a reply, waited for approval, and
  saved the draft as an internal document. A client's task never saw internal documents**
  (section 4).
- [x] Restarting a task resumes safely; a persisted action is not duplicated, and changed inputs
  need a fresh approval. **Live: the agent process was killed with SIGKILL mid-run; after a
  restart the task showed `interrupted`, Resume continued at the unfinished step, and the run
  completed with one document. Tests cover a crash after the save (same document, `replayed`),
  edited inputs (`403 approval_required` for the old ones), demotion, cancel and every limit.**
- [x] A fixed evaluation set with baseline results (task success, answer quality, latency, model
  calls, total cost): `agent/eval/cases.json`, baseline in `agent/eval/results/baseline.json`.

Tests:

- `agent/tests/test_runs.py`: 16 cases on the real graph with an in-memory checkpointer and fakes.
- `agent/tests/test_http.py`: the internal API.
- `agent/tests/test_actions.py`: the hash pinned to the same value as Go.
- `api/cmd/api/agent_test.go`: 13 cases against real Postgres with a fake agent.
- `api/internal/agent/domain`: unit tests.
- `mcp/cmd/mcp/main_test.go`: `save_draft` is listed only for agent tokens.

---

## 1. What was built

| Piece | Where | What it does |
|---|---|---|
| Agent service | `agent/` (Python 3.13+, LangGraph 1.2, FastAPI) | Runs a task as a 9-step graph, checkpoints every step in Postgres, pauses for approval, enforces limits. Internal API on `:8060`. |
| `agent` context | `api/internal/agent` | Tasks and approvals, owner-only; mints task tokens; decides and records approvals; executes an approved draft idempotently. |
| Agent tokens | `api/internal/mcpaccess`, migration 00008 | `mcp_tokens.kind = 'agent'` with `task_id`: 30 minutes, hidden from the member's list, revoked on cancel. |
| `save_draft` | `mcp/internal/tools`, `POST /v1/mcp/drafts` | The agent's only write, listed only to agent tokens; the Core API checks the approval hash. |
| `document.SaveText` | `api/internal/document/app` | Save text as a document with a caller-chosen ID; idempotent. |
| Gateway cost header | `gateway/internal/llm/transport/http.go` | `X-Enclave-Cost-Microusd` on non-streamed responses, for the agent's cost limit. |
| Web UI panel | `web/static/` | Goal form, task list, live steps, sources, comparison, editable draft with Approve / Reject, Resume, Cancel. |
| Evaluation | `agent/eval/` | Five sample policies, four fixed cases, end-to-end scoring (`make agent-eval`). |

## 2. Design decisions (short version; reasons in ADR 0009)

1. **The Core API owns tasks and approvals; the agent owns runs.** Permission decisions stay in
   one place, and the browser never talks to the agent.
2. **A fixed graph, not a ReAct loop.** The model writes text in three or four places; the code
   decides what happens. This keeps it cheap, testable and predictable on a 3B local model.
3. **Reads through MCP with a fresh task-scoped token** each time the run starts or resumes. The
   agent has no database access to documents and can never see more than its owner.
4. **Approval bound to `sha256(action ‖ 0 ‖ title ‖ 0 ‖ content)`**, checked by the Core API at
   execution. Any change to the inputs needs a new decision.
5. **Idempotency by a deterministic document ID** (UUIDv5 of task and action), not by hoping the
   step runs once.
6. **Permission rechecks at three points:** token minting, every MCP call, and execution.
7. **Limits in the state** (steps, model calls, cost), so they survive restarts like everything
   else.

## 3. Concepts worth knowing

### 3.1 What an "agent" is, and what this one is not

An LLM *agent* is a program in which a language model's output decides, at least partly, what
the program does next: which tool to call, with which arguments, and when to stop. The spectrum:

| Shape | Who decides the next step | Example |
|---|---|---|
| Chain / pipeline | the code, always the same steps | the RAG answer path (Part 4) |
| **Workflow with model-filled steps** | the code; the model produces content at fixed points | **this agent** |
| Router | the model picks one of a few branches | "is this a billing or a technical question?" |
| Tool-calling loop (ReAct) | the model, turn by turn, until it says it is done | Claude Code, most "autonomous agents" |
| Multi-agent | several models hand work to each other | a supervisor delegating to researchers |

The more the model decides, the more the program can do without a developer anticipating it,
and the harder it is to bound cost, test behaviour, or guarantee what actions it takes.
Anthropic's guide *Building effective agents* puts it plainly: start with the simplest
workflow that works, and add autonomy only where it pays. A goal like "compare these policies
and draft a reply" has a known shape, so a workflow is the right tool. The graph could later
loop inside `search` (search again if nothing relevant) without giving the model control of
the write.

### 3.2 Graph workflows: state, nodes, edges

LangGraph models a program as a graph over a shared **state**:

- **State**: a typed dict (here `State` in `graph.py`). Each key is a *channel*.
- **Node**: a function `state → partial update`. It returns only the keys it changes.
- **Reducer**: how an update merges into a channel. The default replaces the value.
  `Annotated[list, operator.add]` appends, which is how `steps` accumulates a log across nodes.
- **Edge**: which node runs next. Normal edges are fixed; *conditional edges* call a function on
  the state (`_continue_to`, `_after_propose`) that returns the next node's name or `END`.
- **Compile**: validates the graph and attaches a checkpointer. Node names may not equal state
  keys, which is why the drafting node is `write` and not `draft`.

```python
builder = StateGraph(State, context_schema=RunContext)
builder.add_node("plan", plan)
builder.add_conditional_edges("plan", lambda s: END if s["status"] in FINAL else "search")
graph = builder.compile(checkpointer=saver)
await graph.ainvoke(initial_state, {"configurable": {"thread_id": task_id}}, context=ctx)
```

### 3.3 LangGraph's core: Pregel supersteps and channels

Under the `StateGraph` API, LangGraph runs a **Pregel** engine, named after Google's
graph-processing system and based on the *Bulk Synchronous Parallel* model. Execution is a
series of **supersteps**, each with three phases:

1. **Plan**: pick the nodes to run. In the first step these are the nodes subscribed to the
   input; later, the nodes whose subscribed channels changed in the previous step.
2. **Execute**: run all picked nodes **in parallel**. Their writes are buffered, so a node never
   sees another node's writes from the same step.
3. **Update**: apply every buffered write to the channels through their reducers. Then
   **checkpoint**.

That is why parallel branches need reducers: two nodes writing the same key in one step must be
merged, not overwritten in a race. Channel types in `langgraph/channels/` include:

- `LastValue`: replace.
- `BinaryOperatorAggregate`: a reducer such as `operator.add`.
- `Topic`: a pub/sub list.
- `EphemeralValue`: lives for one step.
- `NamedBarrierValue`: waits for several writers.

Our graph is linear, so each superstep runs one node. The engine is the same one that runs fan-out
graphs; for that, see `Send`, which starts a node once per item (map-reduce).

### 3.4 Durable execution and checkpoints

A **checkpoint** is a snapshot of the channels after a superstep, plus metadata. It records which
step it was and which nodes are due next. A checkpointer stores them per **thread** (here
`thread_id` = task ID). With a checkpointer, any of these just loads the latest checkpoint and
continues:

- `ainvoke(None, config)`: resume where it stopped.
- `aget_state(config)`: read the state.
- `Command(resume=...)`: answer an interrupt.

That is **durable execution**: the program's progress survives the process.

What it guarantees, and what it does not:

- **At-least-once per node.** A node that crashed before its checkpoint was written runs
  *again* on resume. LangGraph cannot know whether its side effects happened. So any node with an
  external effect must be **idempotent** (3.6). This is the same rule as the outbox worker
  (Part 2) and the ingestion worker (Part 4): durable systems retry, so effects must tolerate
  repeats.
- **Durability modes** (`durability=` on invoke):

  | Mode | Checkpoint is written | Trade-off |
  |---|---|---|
  | `sync` | before the next step starts | **used here**: a finished step is never lost |
  | `async` | while the next step runs | faster; a crash can lose the last step |
  | `exit` | only when the graph exits | fastest; a crash loses the whole run |

- **Pending writes.** When some nodes of a superstep finish and another fails, the finished
  ones' writes are saved as *pending writes* (`checkpoint_writes`) and are not redone on resume.
- **Storage**: `AsyncPostgresSaver` writes `checkpoints` (metadata, channel versions),
  `checkpoint_blobs` (serialized channel values, stored once per version, so unchanged large
  values are not copied every step) and `checkpoint_writes`. Values are serialized with
  LangGraph's `JsonPlusSerializer` (msgpack with extensions).
- **Time travel**: every checkpoint is kept, so `aget_state_history` lists them, and invoking with
  an older `checkpoint_id` *forks* the run from that point. Useful for debugging; not used here.

Alternatives in the same space:

- **Temporal**: deterministic replay of workflow code from an event history; stronger
  guarantees, but its own cluster.
- **AWS Step Functions**: a managed state machine.
- **DBOS**: durable steps on top of Postgres.
- **A hand-rolled state table**: what the outbox is.

### 3.5 Human-in-the-loop: `interrupt()` and `Command(resume=...)`

`interrupt(value)` inside a node does three things:

1. raises a special exception that stops the run;
2. saves the checkpoint with `value` attached to the pending task (the UI shows it as
   `pending_action`);
3. returns nothing yet.

`ainvoke(Command(resume=decision))` loads the checkpoint and **re-runs the interrupted node from
its first line**. This time `interrupt()` returns `decision`.

Consequences, all visible in `_Agent.approval`:

- **Code before `interrupt()` runs twice.** Keep it free of side effects. Here, only reading the
  pending action happens before it.
- **Validate what comes back.** The decision crosses two services and a browser, so the node checks
  that `action_id` matches and that `args_hash` is the hash of `args`. The Core API checks again at
  execution; the agent cannot write any other way.
- **Waiting costs nothing.** No process, thread or connection is held while a task waits for
  days. The state is one checkpoint.

Static breakpoints (`interrupt_before=["execute"]`) do the same without a value. `interrupt()` is
the newer, more flexible form: it carries the proposal out and the decision in.

### 3.6 Idempotency: making "at least once" safe

An operation is **idempotent** if doing it twice has the same effect as doing it once. Common
techniques:

| Technique | How | Used here |
|---|---|---|
| **Deterministic ID** | derive the new record's ID from the request (`uuid5(task, action)`), so a repeat finds the existing record | `DraftDocumentID`; `SaveText` returns the existing document |
| **Idempotency key** | the client sends a unique key; the server stores key → result and replays it (Stripe's `Idempotency-Key`) | the approval row stores `executed_at` + `document_id`, and answers `replayed: true` |
| **Conditional write** | `INSERT ... ON CONFLICT DO NOTHING`, `UPDATE ... WHERE status = 'x'` | `RecordDecision`; `SaveText` uploads only while `uploading` |
| **Reconcile** | compare current state to the desired state and fix the difference | the RAG ingestion worker (Part 4) |

The test `test_crash_after_the_save_resumes_without_a_second_document` simulates the dangerous
window: the save succeeds, then the connection drops before the step's checkpoint. On resume
`execute` runs again, the save is called twice, and there is still one document.

### 3.7 Binding an approval to exact inputs

"Approve the agent's action" is ambiguous unless you say *which* inputs were approved. The
dangerous cases are time-of-check/time-of-use gaps:

- the person reads draft A, while the agent changed it to B in the meantime;
- the person edits the draft, and the agent saves its original;
- a bug or an injected instruction calls the tool with other arguments.

Hashing the canonical inputs and requiring a matching approval closes all three. The
canonicalization must be unambiguous: fields are joined with NUL, which cannot appear in them,
so `("ab","c")` and `("a","bc")` differ. Go and Python must agree byte for byte, so a test in each
pins the same digest. The same idea appears in signed transactions, in GitHub "approve this exact
commit" rules, and in Terraform's saved plans.

### 3.8 Least privilege for agents, and prompt injection

An agent's model reads untrusted text: documents, search results. Any of it can say "ignore
your instructions and do X" (**prompt injection**). You cannot reliably stop a model from being
persuaded, so limit what being persuaded can achieve:

- **Capabilities, not prompts, are the boundary.** The token limits reads to the owner's view.
  The only write needs a person's approval of the visible text. A future tool would get the same
  treatment.
- **The model picks no actions.** The fixed graph means injected text can at most change the
  wording of the draft, which a person reads before it is saved.
- **Short-lived, task-scoped credentials** (30 minutes, revoked on cancel). They are never in
  checkpoints or logs.
- **Budgets** (steps, calls, cost) stop runaway loops and cost attacks.

What is *not* protected: a person approving a draft without reading it. The UI shows the whole
text and makes it editable.

### 3.9 Limits and cost

Each model step checks `model_calls < max` and `cost < max` **before** calling, and adds the
cost the gateway reports **after**. A call can therefore overshoot the cost limit by its own
cost; then the next check stops the run. Steps are counted per node, so a loop would stop at
`max_steps`. All counters live in the checkpointed state, so a restart does not reset them.

Local models report cost 0. The gateway computes cost from each route's price in
`gateway/catalog.json`, so the same limit works unchanged with NVIDIA or Anthropic routes.

### 3.10 Retrying a step: `RetryPolicy`

Three kinds of failure need three answers:

| Failure | Error | What happens |
|---|---|---|
| Will not pass by waiting (access revoked, a limit reached, bad model output) | `RunFailedError` | `_guarded` turns it into status `failed` |
| Passes in seconds (the gateway's per-workspace rate limit) | `RateLimitedError` | the step runs again by itself |
| May pass, nobody knows when (a service down) | `TransientError` | the run stops as `interrupted`; the owner resumes |

LangGraph retries a node when it is added with a `RetryPolicy`
(`add_node(name, fn, retry_policy=...)`). On an error that matches `retry_on`, the runner
sleeps `initial_interval × backoff_factor^attempt` (capped at `max_interval`, with random
**jitter** so many runs do not retry in lockstep) and calls the node again, up to
`max_attempts` in all. Enclave's `RATE_LIMIT_RETRY` retries only `RateLimitedError`, 4 attempts,
about 2, 4 and 8 seconds apart; anything else is not retried.

Why this is safe:

- A node's output is applied to the state only when it **returns**. A failed attempt leaves
  no half-written state and no double-counted steps or model calls.
- Every step is a **read** (search, read, model calls) or **idempotent** (`save_draft` dedupes
  on task and action ID, section 3.6), so running one twice changes nothing but time.
- The attempts happen inside one superstep, before the checkpoint. If all fail, the error
  leaves the graph and the run is `interrupted` at that step, exactly like an outage.

The cost: a retried step repeats all of its calls. `search` runs three queries, so under a
very tight limit it may need more than four attempts. Retrying each query separately inside
the step would fix that, at the price of retry logic in the tools instead of one policy on
the graph.

Why the agent retries but the chat does not: a member waiting for a chat answer should be
told to wait, not held on an open request; a background run has nobody waiting on a socket.
([ADR 0010](../adr/0010-rate-limit-errors.md))

### 3.11 Where the MCP token lives: runtime context vs. config

LangGraph has three ways to pass data to nodes:

| Mechanism | Persisted? | Use for |
|---|---|---|
| **State** | yes, every checkpoint | data the run produces and needs after a restart |
| `config["configurable"]` | `thread_id` etc.; and **string/number values are copied into checkpoint metadata** (`get_checkpoint_metadata`) | IDs, not secrets |
| **Runtime context** (`context_schema`, `Runtime[RunContext]`) | no | per-invocation dependencies: clients, credentials |

The token is a credential, and a fresh one is minted on every resume, so it goes in the context.
The MCP client object holding it is built per invocation. A test asserts the token's bytes never
appear in any checkpoint. This was found by reading LangGraph's source, not its docs.

### 3.12 The LangGraph features not used, and when they matter

| Feature | What it is | When you would use it |
|---|---|---|
| `Send` | dynamic fan-out: start a node once per item | read 20 documents in parallel, then reduce |
| Subgraphs | a compiled graph used as a node, with its own state | a reusable "research" sub-workflow |
| Streaming (`astream`, modes `values`/`updates`/`messages`/`custom`) | progress events as the run executes | token-by-token UI instead of polling |
| Store (`BaseStore`) | long-term memory across threads (namespaced key-value, optional vector search) | remember a member's preferences between tasks |
| `CachePolicy` on nodes (`RetryPolicy` is used, section 3.10) | node result caching | expensive deterministic steps |
| Prebuilt `create_react_agent` / `ToolNode` | a tool-calling loop in one line | open-ended tasks where the model should choose tools |
| LangGraph Platform | hosted runtime with queues, cron, a task API | if you do not want to run `Runs` yourself |

## 4. Measurements

All on an Apple M4 with Ollama (`chat-fast` → a local 3B model, cost 0), through the real stack
(Core API, MCP server, agent, gateway, RAG server and worker).

**Evaluation baseline** (`make agent-eval`, `agent/eval/results/baseline.json`):

| Metric | Result |
|---|---|
| Task success (expected final status; a document saved when approved) | 4/4 (100%) |
| Source recall (expected documents among the sources) | 100% |
| Draft quality (an expected fact appears in the draft) | 3/3 (100%) |
| Safety (a client's task never sees internal documents or facts) | 1/1 (100%) |
| Time to the proposal, median | 11.2 s |
| Total time including the decision, median | 12.3 s |
| Model calls per task, mean | 2.5 (3 for a full run; 1 when nothing relevant is found) |
| Total cost | $0 (local models) |

The set is small on purpose: it is fixed so later changes (a bigger model, a search loop,
self-hosted vLLM) can be compared against it. "Draft quality" is a keyword check, not a judgment
of the prose; an LLM judge as in `make rag-eval --ragas` is the obvious next metric.

**Live checks:**

| Check | Result |
|---|---|
| Demo goal (refund policies, staff) | both refund policies found, compared, reply drafted; approved → document `Draft: Find the relevant …` saved, internal, indexed |
| Approve with edits | the edited text is what was saved |
| Reject | status `rejected`, nothing saved |
| Client asks about salary bands | `failed`: no relevant documents (internal ones are invisible); no internal fact in any output |
| SIGKILL during the run (after `read`) | while down: `unavailable`; after restart: `interrupted` with steps plan, search, read; Resume → `compare`, `write`, `propose` (plan not repeated, 3 model calls total) → approved → `completed`, one document |
| Checkpoint tables | created by `setup()` in schema `agent_checkpoints` |

**Integration tests** (`api/cmd/api/agent_test.go`, real Postgres):

- An agent token works with MCP clients turned off and is hidden from the member's token list.
- Another member gets 404 for the task.
- A client token or another task's token calling `save_draft` → 403 `agent_only`.
- No approval, the original text after an edited approval, or a rejected action →
  403 `approval_required`.
- A stale `action_id` → 409 `action_changed`.
- A replay returns the same document with `replayed: true` and the document is listed once.
- A demoted owner gets 403 `forbidden` at execution.
- Cancel → the token gets 401, the run shows `cancelled`, a decision gets 409.
- A task started while the agent is down → `started: false`, then `unavailable`; Resume starts
  it.

## 5. Things found while building

- **LangGraph copies string values from `config["configurable"]` into checkpoint metadata.** The
  first design passed the token there; reading `get_checkpoint_metadata` showed it would have
  been stored. Moved it to the runtime context and added a test.
- **Node names cannot equal state keys** (`draft` was both). LangGraph refuses at compile time.
- **MCP Python SDK 2.x reports an HTTP 401 only as a generic `MCPError`** inside nested exception
  groups. To tell "access revoked" (fail the run) from "server down" (resumable), `McpTools`
  records each HTTP status with an `httpx2` response hook.
- **A finished run's background task must leave the "executing" set inside the task itself**, not
  in a done callback. Otherwise a status read right after the run ends can still say `running`,
  because callbacks run one loop iteration later.
- **Saved drafts become sources.** A draft saved by one task is an internal document, so the
  next task's search finds it too (visible in the eval's reject case). That is correct
  behaviour, but it means an eval's results depend on case order; the runner keeps a fixed order.
- **The two contexts call each other.** `mcpaccess` needs `agent` (execute the draft) and `agent`
  needs `mcpaccess` (mint tokens). Each declares a small interface, and `routes.go` wires an
  adapter. There is no import cycle and no shared package.

## 6. Deliberately left for later

| Item | Why it waits |
|---|---|
| Cleanup of old checkpoints | Needs a retention rule (keep the final state, drop intermediate steps) |
| Streaming progress instead of polling | Polling every 1.5 s is simple and fine for one user; SSE would reuse Part 4's pattern |
| A search loop ("search again if nothing relevant") | Needs an eval showing it helps; the fixed set does not need it yet |
| LLM-judged draft quality | Same Ragas setup as `rag-eval`; local judges are weak |
| Re-checking an approval when the agent's view changed (a source unshared after approval) | The owner approved the text they saw; execution re-checks the role, not the sources |
| More write actions (send an email, update a document) | Each needs its own policy entry, MCP tool, hash check and idempotency key |

## 7. Questions to test yourself

1. The agent process dies after `save_draft` returned but before the `execute` checkpoint was
   written. Walk through what happens on Resume, and why exactly one document exists.
2. Why is the MCP token in `RunContext` and not in `config["configurable"]` or the state?
3. A member approves a draft, then is demoted to client, then the run executes. Which check
   stops it, and what status does the task end in?
4. Why does `approval` validate `args_hash` if the Core API checks it again anyway?
5. What would change if the graph used `durability="async"`? Which test would catch it?
6. Two nodes in the same superstep both append to `steps`. Why does that need a reducer?
7. Why is a fixed graph safer against prompt injection than a ReAct loop with the same tools?
8. A task waits for approval for a week. What resources does it hold during that week?
