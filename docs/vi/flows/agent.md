# Các luồng Agent (Phần 7)

Một thành viên giao cho agent một mục tiêu (`goal`); agent service (`agent/`, Python, LangGraph) sẽ
tìm kiếm và đọc tài liệu qua MCP server bằng một token giới hạn theo task, so sánh chúng, soạn bản
nháp câu trả lời, rồi tạm dừng chờ thành viên phê duyệt lưu lại. Core API (`api/internal/agent`) nắm
quyền sở hữu đối với task và approval cũng như thực hiện kiểm tra phân quyền; agent service sở hữu các
run và checkpoint của chúng. Các quyết định kiến trúc: [ADR 0009](../adr/0009-agent.md). Khái niệm:
[Ghi chú Phần 7](../../learnings/part-7-agent.md). Mục lục toàn bộ các flow: [README.md](README.md).

- [56. Khởi tạo một task](#56-khởi-tạo-một-task)
- [57. Một run thực thi](#57-một-run-thực-thi)
- [58. Phê duyệt, chỉnh sửa hoặc từ chối hành động được đề xuất](#58-phê-duyệt-chỉnh-sửa-hoặc-từ-chối-hành-động-được-đề-xuất)
- [59. Thực thi hành động đã được phê duyệt](#59-thực-thi-hành-động-đã-được-phê-duyệt)
- [60. Tiếp tục sau crash hoặc sự cố gián đoạn](#60-tiếp-tục-sau-crash-hoặc-sự-cố-gián-đoạn)
- [61. Hủy một task](#61-hủy-một-task)
- [62. Đánh giá agent](#62-đánh-giá-agent)

---

### 56. Khởi tạo một task

`api/internal/agent/app/service.go` `StartTask`; phía agent `agent/src/agent/transport/http.py`
`start`, `agent/src/agent/app/runs.py` `Runs.start`. Đứng sau session cookie (flow 8). Mọi thành viên
đều có thể khởi tạo task; những gì agent đọc được chính là những gì bản thân thành viên đó được phép đọc.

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
    alt không phải thành viên
        S-->>H: ErrNotFound
        H-->>M: 404 not_found
    end
    S->>S: CleanGoal (1-2000 ký tự)
    alt rỗng hoặc quá dài
        H-->>M: 400 invalid_input
    end
    S->>PG: INSERT agent_tasks (owner = caller)
    S->>T: CreateAgentToken(caller, ws, task)
    T->>PG: INSERT mcp_tokens (kind 'agent', task_id, hết hạn sau 30 phút)
    T-->>S: enc_mcp_... (secret, chỉ giữ trong memory)
    S->>AG: POST /runs {task_id, workspace_id, goal, mcp_token} + service token
    alt không liên lạc được agent hoặc agent trả lỗi
        AG--xS: ErrAgentUnavailable
        H-->>M: 201 {task, started: false} (tiếp tục chạy sau, flow 60)
    else được chấp nhận
        AG->>AG: Runs.start: chưa có checkpoint, khởi chạy background run (flow 57)
        AG-->>S: 202
        H-->>M: 201 {task, started: true}
    end
    loop mỗi 1.5 s khi đang chạy
        M->>H: GET .../agent/tasks/{task}
        H->>S: GetTask: có phải task của mình? rồi gọi Runner.Run
        S->>AG: GET /runs/{task}
        AG-->>S: status, steps, sources, draft, pending_action, usage
        H-->>M: 200 {task, run}
    end
```

### 57. Một run thực thi

`agent/src/agent/app/graph.py` (`build_graph`, `_Agent`), `agent/src/agent/infra/mcp_tools.py`,
`agent/src/agent/infra/gateway.py`. Mỗi bước đều được ghi checkpoint trước khi bước kế tiếp bắt đầu
(`durability="sync"`). Lỗi `RunFailedError` (chạm giới hạn, bị thu hồi quyền, không tìm thấy gì) kết
thúc run với trạng thái `failed`; lỗi `TransientError` dừng run ở trạng thái `interrupted` (flow 60).
Lỗi `RateLimitedError` (chạm giới hạn theo workspace của gateway, từ lệnh gọi model hoặc từ tool) trước
hết sẽ chạy lại bước đó sau khoảng 2, 4 và 8 giây (`RetryPolicy` của LangGraph, flow 63), rồi sau đó
mới chuyển run sang `interrupted`.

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
    G->>G: plan: đếm số bước — có được phép gọi model tiếp không? (số lần gọi, chi phí)
    G->>GW: chat-fast, X-Enclave-Workspace-ID
    GW-->>G: {"queries": [...]} + X-Enclave-Cost-Microusd
    G->>CP: checkpoint (queries, usage)
    loop từng query
        G->>MCP: search_documents (Bearer agent token)
        MCP->>API: GET /v1/mcp/session, POST /v1/mcp/search
        API->>API: token còn hiệu lực? còn là member? role hiện tại -> visibilities
        API-->>G: các passage mà owner được phép đọc
    end
    alt không có passage nào
        G->>CP: status failed, "no documents relevant..."
    end
    G->>CP: checkpoint (top 4 sources)
    loop từng source
        G->>MCP: get_document (tối đa 12,000 ký tự)
        MCP->>API: GET /v1/mcp/documents/{id}
        alt đã bị hủy chia sẻ hoặc bị xóa sau bước search
            API-->>G: tool error "not found" -> RunFailedError -> failed
        end
    end
    G->>CP: checkpoint (documents)
    G->>GW: compare (documents)
    G->>CP: checkpoint (comparison)
    G->>GW: write (goal, comparison, documents)
    G->>CP: checkpoint (draft)
    G->>G: propose: policy quy định save_draft cần được phê duyệt
    G->>CP: checkpoint (pending_action {action_id, args, args_hash})
    G->>G: approval: interrupt(pending_action)
    G->>CP: checkpoint kèm interrupt -> status waiting_approval
    alt bất kỳ bước nào vượt quá giới hạn (12 bước, 6 lần gọi model, chi phí $0.20)
        G->>CP: status failed, "... limit reached"
    end
```

### 58. Phê duyệt, chỉnh sửa hoặc từ chối hành động được đề xuất

`api/internal/agent/app/service.go` `Decide`; phía agent `Runs.resume`, graph step `approval`. Biểu
mẫu hiển thị tiêu đề và bản nháp được đề xuất; thành viên có thể chỉnh sửa cả hai trước khi phê duyệt.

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
    S->>S: đúng task của mình? chưa bị hủy?
    alt đã bị hủy
        S-->>M: 409 task_cancelled
    end
    S->>AG: GET /runs/{task}
    alt không ở trạng thái waiting, hoặc đang chờ một action_id khác
        S-->>M: 409 action_changed (không ghi nhận gì)
    end
    S->>S: args = title/content gửi lên (hoặc đề xuất ban đầu nếu cả hai đều trống)
    S->>S: hash = sha256(action 0 title 0 content)
    S->>PG: INSERT agent_approvals (task, action_id, hash, approved|rejected, decided_by)
    S->>T: CreateAgentToken (vẫn còn là thành viên?)
    alt đã bị xóa khỏi workspace
        S-->>M: 404 not_found
    end
    S->>AG: POST /runs/{task}/resume {mcp_token, decision {action_id, approved, args, args_hash}}
    AG->>AG: status phải là waiting_approval, nếu không trả 409
    AG->>G: Command(resume = decision), gắn token mới vào context
    G->>G: interrupt() trả về decision
    G->>G: action_id có khớp không? args_hash == sha256(args)?
    alt không khớp
        G->>G: failed "the decision's inputs do not match its hash"
    else bị từ chối (rejected)
        G->>G: status rejected, END (không lưu gì cả)
    else được phê duyệt (nguyên bản hoặc đã chỉnh sửa)
        G->>G: approved_action = pending với args đã phê duyệt -> execute (flow 59)
    end
    S-->>M: 202
```

### 59. Thực thi hành động đã được phê duyệt

Graph step `execute` → MCP tool `save_draft` (chỉ dành cho agent token) →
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
    MA->>MA: Authenticate: token còn hiệu lực, là thành viên, kind là agent
    alt client token, hoặc token của task khác
        MA-->>G: 403 agent_only
    end
    MA->>A: ExecuteApprovedDraft(owner, ws, task, action_id, args)
    A->>PG: task đã bị hủy chưa?
    alt đã bị hủy
        A-->>G: 409 task_cancelled
    end
    A->>PG: SELECT agent_approvals WHERE task, action_id, args_hash = sha256(args)
    alt không có dòng nào, hoặc dòng đó là rejection
        A-->>G: 403 approval_required (dữ liệu đầu vào đã đổi nên cần phê duyệt mới)
    end
    alt executed_at đã được gán
        A-->>G: {document_id, replayed: true}
    end
    A->>D: SaveText(owner, ws, id = uuid5(task, action_id), title, content)
    D->>D: requireManager: role hiện tại có được phép thêm tài liệu không?
    alt đã bị hạ quyền xuống client sau khi phê duyệt
        A-->>G: 403 forbidden -> run failed
    end
    D->>PG: tài liệu đã tồn tại chưa? (trường hợp crash sau lần lưu trước đó)
    alt đã tồn tại và không còn ở trạng thái uploading
        D-->>A: trả về chính tài liệu đó (replay)
    else mới hoặc vẫn đang uploading
        D->>PG: INSERT documents (draft.md, internal, uploading)
        D->>OS: PUT nội dung markdown
        D->>PG: chuyển status processing + outbox job document.validate_upload (flow 20)
    end
    A->>PG: UPDATE agent_approvals SET executed_at, document_id
    MCP-->>G: {document_id, replayed}
    G->>G: finish: status completed
```

### 60. Tiếp tục sau crash hoặc sự cố gián đoạn

`api/internal/agent/app/service.go` `ResumeTask`; phía agent `Runs.resume`, `Runs.status_of`.
Một run sẽ dừng giữa chừng khi process agent restart, hoặc khi không thể kết nối tới MCP server, Core
API hay gateway. Checkpoint gần nhất của nó vẫn ghi bước tiếp theo cần chạy, nên nó báo trạng thái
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
    S->>S: đúng task của mình? chưa bị hủy?
    S->>AG: GET /runs/{task}
    alt not_started (agent bị sập lúc mới tạo task)
        S->>T: CreateAgentToken
        S->>AG: POST /runs (flow 56)
    else interrupted
        S->>T: CreateAgentToken (kiểm tra lại quyền)
        S->>AG: POST /runs/{task}/resume {mcp_token}
        AG->>CP: lấy checkpoint mới nhất: next = bước chưa hoàn thành
        AG->>G: ainvoke(None): chạy lại bước đó rồi tiếp tục
        Note over G: Nếu crash xảy ra sau khi save_draft thành công nhưng trước khi ghi checkpoint,<br/>execute sẽ chạy lại và nhận về đúng tài liệu đó (replayed, flow 59).
    else đang chạy (running), waiting_approval hoặc đã kết thúc
        S-->>M: 409 not_resumable
    end
    S-->>M: 202
```

### 61. Hủy một task

`api/internal/agent/app/service.go` `CancelTask`; phía agent `Runs.cancel`.

```mermaid
sequenceDiagram
    autonumber
    actor M as Member (browser)
    participant S as agent app
    participant PG as Postgres
    participant T as mcpaccess app
    participant AG as Agent service

    M->>S: POST .../agent/tasks/{task}/cancel
    S->>PG: UPDATE agent_tasks SET cancelled_at WHERE owner AND chưa bị hủy
    alt đã bị hủy trước đó
        S-->>M: 409 task_cancelled
    end
    S->>T: RevokeTaskTokens(ws, task)
    T->>PG: UPDATE mcp_tokens SET revoked_at WHERE task_id
    Note over T: Từ lúc này mọi lệnh gọi MCP của run đều nhận 401,<br/>và save_draft cũng kiểm tra cancelled_at.
    S->>AG: POST /runs/{task}/cancel
    AG->>AG: hủy background run (best effort — agent có thể đang sập)
    S-->>M: 204
    Note over S: GET .../agent/tasks/{task} từ nay luôn hiển thị trạng thái cancelled.
```

### 62. Đánh giá agent

`agent/eval/run.py` (`make agent-eval`). Chạy tập test cố định trong `agent/eval/cases.json` đi qua
public API với tư cách các thành viên thật và ghi kết quả ra `agent/eval/results/latest.json`.

```mermaid
sequenceDiagram
    autonumber
    participant E as eval/run.py
    participant API as Core API
    participant AG as Agent service (cùng MCP, gateway, RAG)

    E->>API: đăng ký admin, staff và client, tạo workspace, gửi lời mời
    E->>API: upload 5 tài liệu chính sách mẫu — chia sẻ 4 tài liệu với client
    E->>API: poll cho tới khi mọi tài liệu đều được index xong
    loop từng case
        E->>API: POST .../agent/tasks {goal} với role của case đó
        API->>AG: khởi chạy (flow 56, 57)
        E->>API: poll cho tới khi run dừng lại (thời gian đến lúc có đề xuất)
        alt đang có đề xuất chờ duyệt
            E->>API: POST .../decision approve | approve edited | reject (flow 58)
            E->>API: poll cho tới khi run dừng lại (tổng thời gian)
        end
        E->>E: chấm điểm: trạng thái kỳ vọng (+ tài liệu đã lưu), source recall,<br/>các sự kiện kỳ vọng trong bản nháp, không lộ thông tin internal cho client
    end
    E->>E: tổng hợp: tỷ lệ task thành công, source recall, chất lượng bản nháp, độ an toàn,<br/>median latency, số lần gọi model trung bình, tổng chi phí
```
