# Agent flows (Part 7)

A member gives the agent a goal; the agent service (`agent/`, Python, LangGraph) searches and
reads documents through the MCP server with a task-scoped token, compares them, drafts a
response, and pauses until the member approves saving it. The Core API (`api/internal/agent`)
owns tasks and approvals and checks permissions; the agent service owns runs and their
checkpoints. Decisions: [ADR 0009](../adr/0009-agent.md). Concepts:
[Part 7 learnings](../learnings/part-7-agent.md). Index of all flows: [README.md](README.md).

- [56. Start a task](#56-start-a-task)
- [57. A run executes](#57-a-run-executes)
- [58. Approve, edit or reject the proposed action](#58-approve-edit-or-reject-the-proposed-action)
- [59. Execute the approved action](#59-execute-the-approved-action)
- [60. Resume after a crash or outage](#60-resume-after-a-crash-or-outage)
- [61. Cancel a task](#61-cancel-a-task)
- [62. Agent evaluation](#62-agent-evaluation)

---

### 56. Start a task

`api/internal/agent/app/service.go` `StartTask`; agent `agent/src/agent/transport/http.py`
`start`, `agent/src/agent/app/runs.py` `Runs.start`. Behind the session cookie (flow 8). Every
member may start a task; what it can read is what they can read.

```mermaid
sequenceDiagram
    autonumber
    actor M as Member (browser)
    participant H as agent transport
    participant S as agent app
    participant W as workspace app
    participant T as mcpaccess app
    participant PG as Postgres
    participant AG as Agent service

    M->>H: POST /v1/workspaces/{ws}/agent/tasks {goal}
    H->>S: StartTask(caller, ws, goal)
    S->>W: MemberRole(caller, ws)
    alt not a member
        S-->>H: ErrNotFound
        H-->>M: 404 not_found
    end
    S->>S: CleanGoal (1-2000 chars)
    alt empty or too long
        H-->>M: 400 invalid_input
    end
    S->>PG: INSERT agent_tasks (owner = caller)
    S->>T: CreateAgentToken(caller, ws, task)
    T->>PG: INSERT mcp_tokens (kind 'agent', task_id, expires in 30 min)
    T-->>S: enc_mcp_... (secret, only in memory)
    S->>AG: POST /runs {task_id, workspace_id, goal, mcp_token} + service token
    alt agent unreachable or answers an error
        AG--xS: ErrAgentUnavailable
        H-->>M: 201 {task, started: false} (resume later, flow 60)
    else accepted
        AG->>AG: Runs.start: no checkpoint yet, launch a background run (flow 57)
        AG-->>S: 202
        H-->>M: 201 {task, started: true}
    end
    loop every 1.5 s while running
        M->>H: GET .../agent/tasks/{task}
        H->>S: GetTask: own task? then Runner.Run
        S->>AG: GET /runs/{task}
        AG-->>S: status, steps, sources, draft, pending_action, usage
        H-->>M: 200 {task, run}
    end
```

### 57. A run executes

`agent/src/agent/app/graph.py` (`build_graph`, `_Agent`), `agent/src/agent/infra/mcp_tools.py`,
`agent/src/agent/infra/gateway.py`. Each step is checkpointed before the next starts
(`durability="sync"`). A `RunFailedError` (limit reached, access revoked, nothing found) ends the
run as `failed`; a `TransientError` stops it as `interrupted` (flow 60). A `RateLimitedError` (the
gateway's per-workspace limit, from a model call or a tool) first runs the step again after about
2, 4 and 8 seconds (LangGraph `RetryPolicy`, flow 63), and only then interrupts the run.

```mermaid
sequenceDiagram
    autonumber
    participant R as Runs (background task)
    participant G as Graph step
    participant CP as Postgres (agent_checkpoints)
    participant MCP as MCP server
    participant API as Core API (mcpaccess)
    participant GW as LLM Gateway

    R->>G: ainvoke(initial state, thread = task, context = {task, tools(token)})
    G->>G: plan: count step — model call allowed? (calls, cost)
    G->>GW: chat-fast, X-Enclave-Workspace-ID
    GW-->>G: {"queries": [...]} + X-Enclave-Cost-Microusd
    G->>CP: checkpoint (queries, usage)
    loop each query
        G->>MCP: search_documents (Bearer agent token)
        MCP->>API: GET /v1/mcp/session, POST /v1/mcp/search
        API->>API: token live? member? role now -> visibilities
        API-->>G: passages the owner may read
    end
    alt no passages
        G->>CP: status failed, "no documents relevant..."
    end
    G->>CP: checkpoint (top 4 sources)
    loop each source
        G->>MCP: get_document (max 12,000 chars)
        MCP->>API: GET /v1/mcp/documents/{id}
        alt unshared or deleted since the search
            API-->>G: tool error "not found" -> RunFailedError -> failed
        end
    end
    G->>CP: checkpoint (documents)
    G->>GW: compare (documents)
    G->>CP: checkpoint (comparison)
    G->>GW: write (goal, comparison, documents)
    G->>CP: checkpoint (draft)
    G->>G: propose: policy says save_draft needs approval
    G->>CP: checkpoint (pending_action {action_id, args, args_hash})
    G->>G: approval: interrupt(pending_action)
    G->>CP: checkpoint with an interrupt -> status waiting_approval
    alt any step past a limit (steps 12, model calls 6, cost $0.20)
        G->>CP: status failed, "... limit reached"
    end
```

### 58. Approve, edit or reject the proposed action

`api/internal/agent/app/service.go` `Decide`; agent `Runs.resume`, graph step `approval`. The
form shows the proposed title and draft; the member may edit both before approving.

```mermaid
sequenceDiagram
    autonumber
    actor M as Member (browser)
    participant S as agent app
    participant PG as Postgres
    participant T as mcpaccess app
    participant AG as Agent service
    participant G as Graph (approval step)

    M->>S: POST .../agent/tasks/{task}/decision {action_id, decision, title, content}
    S->>S: own task? not cancelled?
    alt cancelled
        S-->>M: 409 task_cancelled
    end
    S->>AG: GET /runs/{task}
    alt not waiting, or another action_id is pending
        S-->>M: 409 action_changed (nothing recorded)
    end
    S->>S: args = sent title/content (or the proposal if both empty)
    S->>S: hash = sha256(action 0 title 0 content)
    S->>PG: INSERT agent_approvals (task, action_id, hash, approved|rejected, decided_by)
    S->>T: CreateAgentToken (still a member?)
    alt removed from the workspace
        S-->>M: 404 not_found
    end
    S->>AG: POST /runs/{task}/resume {mcp_token, decision {action_id, approved, args, args_hash}}
    AG->>AG: status must be waiting_approval, else 409
    AG->>G: Command(resume = decision), new token in context
    G->>G: interrupt() returns the decision
    G->>G: action_id matches? args_hash == sha256(args)?
    alt mismatch
        G->>G: failed "the decision's inputs do not match its hash"
    else rejected
        G->>G: status rejected, END (nothing is saved)
    else approved (as proposed or edited)
        G->>G: approved_action = pending with the approved args -> execute (flow 59)
    end
    S-->>M: 202
```

### 59. Execute the approved action

Graph step `execute` → MCP tool `save_draft` (agent tokens only) →
`api/internal/mcpaccess/app/service.go` `SaveDraft` → `agent/app/service.go`
`ExecuteApprovedDraft` → `document/app/service.go` `SaveText`.

```mermaid
sequenceDiagram
    autonumber
    participant G as Graph (execute step)
    participant MCP as MCP server
    participant MA as mcpaccess app
    participant A as agent app
    participant D as document app
    participant PG as Postgres
    participant OS as Object storage

    G->>MCP: save_draft {task_id, action_id, title, content}
    MCP->>MA: POST /v1/mcp/drafts (Bearer agent token)
    MA->>MA: Authenticate: token live, member, kind agent
    alt client token, or another task's token
        MA-->>G: 403 agent_only
    end
    MA->>A: ExecuteApprovedDraft(owner, ws, task, action_id, args)
    A->>PG: task cancelled?
    alt cancelled
        A-->>G: 409 task_cancelled
    end
    A->>PG: SELECT agent_approvals WHERE task, action_id, args_hash = sha256(args)
    alt no row, or the row is a rejection
        A-->>G: 403 approval_required (changed inputs need a fresh approval)
    end
    alt executed_at already set
        A-->>G: {document_id, replayed: true}
    end
    A->>D: SaveText(owner, ws, id = uuid5(task, action_id), title, content)
    D->>D: requireManager: role allows adding documents now?
    alt demoted to client since approving
        A-->>G: 403 forbidden -> run failed
    end
    D->>PG: document exists? (a crash after an earlier save)
    alt exists and no longer uploading
        D-->>A: the same document (replay)
    else new or still uploading
        D->>PG: INSERT documents (draft.md, internal, uploading)
        D->>OS: PUT the markdown
        D->>PG: status processing + outbox job document.validate_upload (flow 20)
    end
    A->>PG: UPDATE agent_approvals SET executed_at, document_id
    MCP-->>G: {document_id, replayed}
    G->>G: finish: status completed
```

### 60. Resume after a crash or outage

`api/internal/agent/app/service.go` `ResumeTask`; agent `Runs.resume`, `Runs.status_of`.
A run stops without finishing when the agent process restarts, or when the MCP server, Core
API or gateway is unreachable. Its last checkpoint still lists a next step, so it reports
`interrupted`.

```mermaid
sequenceDiagram
    autonumber
    actor M as Member (browser)
    participant S as agent app
    participant T as mcpaccess app
    participant AG as Agent service
    participant CP as Postgres (agent_checkpoints)
    participant G as Graph

    M->>S: POST .../agent/tasks/{task}/resume
    S->>S: own task? not cancelled?
    S->>AG: GET /runs/{task}
    alt not_started (agent was down at start)
        S->>T: CreateAgentToken
        S->>AG: POST /runs (flow 56)
    else interrupted
        S->>T: CreateAgentToken (permissions checked again)
        S->>AG: POST /runs/{task}/resume {mcp_token}
        AG->>CP: latest checkpoint: next = the step that did not finish
        AG->>G: ainvoke(None): run that step again, then continue
        Note over G: If the crash came after save_draft succeeded but before its checkpoint,<br/>execute runs again and gets the same document (replayed, flow 59).
    else running, waiting_approval or finished
        S-->>M: 409 not_resumable
    end
    S-->>M: 202
```

### 61. Cancel a task

`api/internal/agent/app/service.go` `CancelTask`; agent `Runs.cancel`.

```mermaid
sequenceDiagram
    autonumber
    actor M as Member (browser)
    participant S as agent app
    participant PG as Postgres
    participant T as mcpaccess app
    participant AG as Agent service

    M->>S: POST .../agent/tasks/{task}/cancel
    S->>PG: UPDATE agent_tasks SET cancelled_at WHERE owner AND not cancelled
    alt already cancelled
        S-->>M: 409 task_cancelled
    end
    S->>T: RevokeTaskTokens(ws, task)
    T->>PG: UPDATE mcp_tokens SET revoked_at WHERE task_id
    Note over T: From now on every MCP call of this run gets 401,<br/>and save_draft also checks cancelled_at.
    S->>AG: POST /runs/{task}/cancel
    AG->>AG: cancel the background run (best effort — the agent may be down)
    S-->>M: 204
    Note over S: GET .../agent/tasks/{task} now always shows cancelled.
```

### 62. Agent evaluation

`agent/eval/run.py` (`make agent-eval`). Runs the fixed cases in `agent/eval/cases.json` through
the public API as real members and writes `agent/eval/results/latest.json`.

```mermaid
sequenceDiagram
    autonumber
    participant E as eval/run.py
    participant API as Core API
    participant AG as Agent service (with MCP, gateway, RAG)

    E->>API: register admin, staff and client, create a workspace, invite
    E->>API: upload the five sample policies — share four with clients
    E->>API: poll until every document is indexed
    loop each case
        E->>API: POST .../agent/tasks {goal} as the case's role
        API->>AG: start (flow 56, 57)
        E->>API: poll until the run stops (time to proposal)
        alt a proposal is pending
            E->>API: POST .../decision approve | approve edited | reject (flow 58)
            E->>API: poll until the run stops (total time)
        end
        E->>E: score: expected status (+ saved document), source recall,<br/>expected facts in the draft, no internal facts for a client
    end
    E->>E: summary: task success, source recall, draft quality, safety,<br/>median latencies, mean model calls, total cost
```
