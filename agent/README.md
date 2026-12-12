# agent — Enclave's agent service (Part 7)

Give the agent a goal, for example *"Find the relevant policies, summarize the differences, and
prepare a response for review"*. It searches and reads the workspace's documents **with your
access**, compares them, drafts the response, and **waits for you to approve it** before saving
it as an internal document. You can edit the draft before approving.

```text
plan → search → read → compare → write → propose → approval (waits for you) → execute → finish
```

Why it is built this way: [ADR 0009](../docs/adr/0009-agent.md). Step by step:
[flows 56–62](../docs/flows/agent.md). Concepts (graph workflows, durable execution,
interrupts, idempotency, approval binding): [Part 7 learnings](../docs/learnings/part-7-agent.md).

```text
agent/
├── src/agent/
│   ├── domain/actions.py     approval policy, args_hash (same as Go's ArgsHash)
│   ├── domain/run.py         statuses, limits, RunFailedError / TransientError
│   ├── app/graph.py          the LangGraph graph and its steps
│   ├── app/prompts.py        one prompt per model step
│   ├── app/runs.py           start / resume / cancel / view, background execution
│   ├── infra/checkpoints.py  AsyncPostgresSaver in schema agent_checkpoints
│   ├── infra/mcp_tools.py    MCP client with the task's token
│   ├── infra/gateway.py      chat calls through the LLM Gateway, cost header
│   ├── transport/http.py     internal API for the Core API (service token)
│   ├── config.py, main.py    settings (AGENT_*), wiring
├── tests/                    graph, runs, HTTP API, hash (no network)
└── eval/                     sample policies, fixed cases, end-to-end runner, baseline
```

## 1. Run it

The agent needs the rest of the stack: `make up`, `make migrate-up`, `ollama serve`,
`make run-gateway`, `make run-rag`, `make run-rag-worker`, `make run-api`, `make run-mcp`. Then:

```bash
make setup
```

```bash
make run-agent
```

Open the web app, enter a workspace, and use **Agent tasks**. A task needs documents the RAG
worker has indexed. Saving a draft needs a role that manages documents (admin or staff). Any
member can start a task.

Settings (see `.env.example`; the Makefile has development defaults):

| Variable | Default | Meaning |
|---|---|---|
| `AGENT_URL` (Core API) | `http://localhost:8060` in the Makefile; empty in the binary = agent off | where the Core API finds the agent |
| `AGENT_SERVICE_TOKEN` | dev value | shared by the Core API and the agent; at least 16 characters |
| `AGENT_HTTP_LISTEN` | `127.0.0.1:8060` | keep it private: only the Core API should reach it |
| `AGENT_MCP_URL` | `http://localhost:8070/mcp` | the MCP server |
| `AGENT_GATEWAY_TOKEN` | dev value | must match the `agent=` entry of `GATEWAY_SERVICE_TOKENS` |
| `AGENT_CHAT_MODEL` | `chat-fast` | gateway alias for every model step |
| `AGENT_MAX_STEPS`, `AGENT_MAX_MODEL_CALLS`, `AGENT_MAX_COST_MICROUSD` | 12, 6, 200000 ($0.20) | per-task limits |

If your own `.env` sets `GATEWAY_SERVICE_TOKENS`, add `agent=<AGENT_GATEWAY_TOKEN>` to it,
or the gateway will refuse the agent's calls (401).

## 2. What you see, and what you can do

| Status | Meaning | Buttons |
|---|---|---|
| working… | a step is running; the page refreshes every 1.5 s | Cancel |
| waiting for your approval | the draft is shown, editable | Approve and save, Reject, Cancel |
| interrupted | the agent restarted, a service was down mid-run, or the workspace stayed over the gateway's rate limit after a step was retried for about 15 s; finished steps are kept | Resume, Cancel |
| agent unavailable | the agent service is down; the task is kept | (Resume once it is back) |
| completed / rejected / failed / cancelled | finished; `failed` shows the reason (a limit, revoked access, nothing relevant) | — |

## 3. Guarantees, and how they are kept

| Guarantee | Mechanism |
|---|---|
| Reads no more than you can | a 30-minute MCP token for you and this task, minted on every start/resume/decision; every call re-reads your role |
| Saves only what you approved | approval row keyed by `sha256(action ‖ 0 ‖ title ‖ 0 ‖ content)`; the Core API refuses any other input |
| Saves at most once | document ID = UUIDv5(task, action); a repeat returns the same document (`replayed`) |
| Survives restarts | a Postgres checkpoint after every step (`durability="sync"`) |
| Cannot run away | step, model-call and cost limits in the checkpointed state |
| Cancel is immediate | the Core API revokes the task's tokens before telling the agent to stop |

## 4. Development

```bash
cd agent && uv run pytest
```

```bash
make agent-eval
```

`make lint`, `make fmt` and `make test` include this directory. The evaluation needs the whole
stack running. It writes `eval/results/latest.json`; compare it with `eval/results/baseline.json`
before and after a change (model, prompts, graph).

The agent's own HTTP API (called by `api/internal/agent/infra/runner.go`):

| Route | Body | Answers |
|---|---|---|
| `POST /runs` | `{task_id, workspace_id, goal, mcp_token}` | 202, 409 if it exists |
| `GET /runs/{task_id}` | — | 200 run, 404 never started |
| `POST /runs/{task_id}/resume` | `{mcp_token, decision?: {action_id, approved, args: {title, content}, args_hash}}` | 202, 409 if not waiting / not interrupted |
| `POST /runs/{task_id}/cancel` | — | 202 |
| `GET /healthz` | — | 200, no token needed |
