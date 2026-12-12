package main

import (
	"context"
	"encoding/hex"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	agentapp "enclave/api/internal/agent/app"
	agentdomain "enclave/api/internal/agent/domain"
)

// fakeRunner stands in for the agent service. It records the tokens and decisions the Core API
// sends and returns whatever run state a test sets.
type fakeRunner struct {
	mu          sync.Mutex
	runs        map[uuid.UUID]agentapp.Run
	tokens      map[uuid.UUID]string
	decisions   []agentapp.RunDecision
	starts      int
	cancelled   []uuid.UUID
	unavailable bool
}

func (f *fakeRunner) Start(_ context.Context, req agentapp.StartRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unavailable {
		return agentdomain.ErrAgentUnavailable
	}
	f.starts++
	f.remember(req.TaskID, req.MCPToken)
	f.runs[req.TaskID] = agentapp.Run{Status: agentapp.RunRunning}
	return nil
}

func (f *fakeRunner) Run(_ context.Context, taskID uuid.UUID) (agentapp.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unavailable {
		return agentapp.Run{}, agentdomain.ErrAgentUnavailable
	}
	run, ok := f.runs[taskID]
	if !ok {
		return agentapp.Run{Status: agentapp.RunNotStarted}, nil
	}
	return run, nil
}

func (f *fakeRunner) Resume(_ context.Context, req agentapp.ResumeRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remember(req.TaskID, req.MCPToken)
	if req.Decision != nil {
		f.decisions = append(f.decisions, *req.Decision)
	}
	f.runs[req.TaskID] = agentapp.Run{Status: agentapp.RunRunning}
	return nil
}

func (f *fakeRunner) Cancel(_ context.Context, taskID uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cancelled = append(f.cancelled, taskID)
	return nil
}

// remember keeps the latest token sent for a task; the caller holds the lock.
func (f *fakeRunner) remember(taskID uuid.UUID, token string) {
	if f.tokens == nil {
		f.tokens = map[uuid.UUID]string{}
	}
	f.tokens[taskID] = token
}

// set makes the agent report run for the task.
func (f *fakeRunner) set(taskID string, run agentapp.Run) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[uuid.MustParse(taskID)] = run
}

// token returns the latest MCP token the Core API gave the agent for a task.
func (f *fakeRunner) token(taskID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokens[uuid.MustParse(taskID)]
}

// lastDecision returns the latest decision forwarded to the agent.
func (f *fakeRunner) lastDecision() agentapp.RunDecision {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.decisions[len(f.decisions)-1]
}

// setUnavailable makes every call fail as if the agent service were down.
func (f *fakeRunner) setUnavailable(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unavailable = down
}

// startTask starts the agent on a goal and returns the task ID.
func (u *testUser) startTask(workspaceID, goal string) string {
	u.t.Helper()
	status, body := u.do(http.MethodPost, "/v1/workspaces/"+workspaceID+"/agent/tasks", map[string]any{"goal": goal})
	wantStatus(u.t, "start task", status, http.StatusCreated, body)
	return body["task"].(map[string]any)["id"].(string)
}

// proposeDraft makes the fake agent wait for approval of a save_draft with these arguments.
func (env *testEnv) proposeDraft(taskID, actionID, title, content string) {
	args := agentdomain.DraftArgs{Title: title, Content: content}
	env.runner.set(taskID, agentapp.Run{
		Status: agentapp.RunWaitingApproval,
		PendingAction: &agentapp.Action{
			ActionID: actionID,
			Action:   agentdomain.ActionSaveDraft,
			Args:     args,
			ArgsHash: hex.EncodeToString(agentdomain.ArgsHash(agentdomain.ActionSaveDraft, args)),
		},
	})
}

// saveDraft calls the MCP save_draft endpoint the way the MCP server does for the agent.
func (env *testEnv) saveDraft(t *testing.T, token, taskID, actionID, title, content string) (int, map[string]any) {
	t.Helper()
	return env.mcpCall(t, token, http.MethodPost, "/v1/mcp/drafts", map[string]any{
		"task_id": taskID, "action_id": actionID, "title": title, "content": content,
	})
}

func TestAgentTasks(t *testing.T) {
	env := newTestEnv(t)
	admin := env.newUser(t, "admin")
	staff := env.newUser(t, "staff")
	other := env.newUser(t, "other")
	workspaceID := admin.createWorkspace("Agent")
	admin.addMember(workspaceID, staff, "staff")
	admin.addMember(workspaceID, other, "staff")
	tasksPath := "/v1/workspaces/" + workspaceID + "/agent/tasks"

	taskID := staff.startTask(workspaceID, "Compare the refund policies and draft a reply")
	agentToken := env.runner.token(taskID)

	t.Run("the agent gets a task-scoped token even when MCP clients are off", func(t *testing.T) {
		status, body := env.mcpCall(t, agentToken, http.MethodGet, "/v1/mcp/session", nil)
		wantStatus(t, "agent session", status, http.StatusOK, body)
		if body["kind"] != "agent" || body["task_id"] != taskID || body["user_id"] != staff.ID || body["role"] != "staff" {
			t.Fatalf("session = %v", body)
		}
		status, body = staff.do(http.MethodGet, "/v1/workspaces/"+workspaceID+"/mcp-tokens", nil)
		wantStatus(t, "list tokens", status, http.StatusOK, body)
		if n := len(body["tokens"].([]any)); n != 0 {
			t.Fatalf("token list shows %d tokens, want agent tokens hidden", n)
		}
	})

	t.Run("only the owner sees and steers a task", func(t *testing.T) {
		status, body := other.do(http.MethodGet, tasksPath+"/"+taskID, nil)
		wantStatus(t, "other member get", status, http.StatusNotFound, body)
		status, body = other.do(http.MethodPost, tasksPath+"/"+taskID+"/cancel", nil)
		wantStatus(t, "other member cancel", status, http.StatusNotFound, body)
		status, body = other.do(http.MethodGet, tasksPath, nil)
		wantStatus(t, "other member list", status, http.StatusOK, body)
		if n := len(body["tasks"].([]any)); n != 0 {
			t.Fatalf("other member lists %d tasks, want 0", n)
		}
		status, body = staff.do(http.MethodGet, tasksPath+"/"+taskID, nil)
		wantStatus(t, "owner get", status, http.StatusOK, body)
		if got := body["run"].(map[string]any)["status"]; got != "running" {
			t.Fatalf("run status = %v, want running", got)
		}
	})

	t.Run("an empty goal is rejected", func(t *testing.T) {
		status, body := staff.do(http.MethodPost, tasksPath, map[string]any{"goal": "   "})
		wantStatus(t, "empty goal", status, http.StatusBadRequest, body)
	})

	t.Run("save_draft needs an agent token for the same task", func(t *testing.T) {
		admin.setMCPAllowed(workspaceID, true)
		_, clientToken := staff.createMCPToken(workspaceID, "laptop")
		status, body := env.saveDraft(t, clientToken, taskID, "a1", "Reply", "Hello")
		wantStatus(t, "client token", status, http.StatusForbidden, body)
		if errorCode(body) != "agent_only" {
			t.Fatalf("code = %q, want agent_only", errorCode(body))
		}

		secondTask := staff.startTask(workspaceID, "Another goal")
		status, body = env.saveDraft(t, env.runner.token(secondTask), taskID, "a1", "Reply", "Hello")
		wantStatus(t, "other task's token", status, http.StatusForbidden, body)
	})

	t.Run("save_draft without an approval is refused", func(t *testing.T) {
		status, body := env.saveDraft(t, agentToken, taskID, "a1", "Reply", "Hello")
		wantStatus(t, "unapproved", status, http.StatusForbidden, body)
		if errorCode(body) != "approval_required" {
			t.Fatalf("code = %q, want approval_required", errorCode(body))
		}
	})

	env.proposeDraft(taskID, "a1", "Reply", "Proposed text")

	t.Run("a decision on an action that is not pending is a conflict", func(t *testing.T) {
		status, body := staff.do(http.MethodPost, tasksPath+"/"+taskID+"/decision", map[string]any{
			"action_id": "a0", "decision": "approve",
		})
		wantStatus(t, "stale action", status, http.StatusConflict, body)
		if errorCode(body) != "action_changed" {
			t.Fatalf("code = %q, want action_changed", errorCode(body))
		}
	})

	var documentID string
	t.Run("an approval binds to the exact (edited) inputs", func(t *testing.T) {
		status, body := staff.do(http.MethodPost, tasksPath+"/"+taskID+"/decision", map[string]any{
			"action_id": "a1", "decision": "approve", "title": "Reply", "content": "Edited text",
		})
		wantStatus(t, "approve edited", status, http.StatusAccepted, body)
		edited := agentdomain.DraftArgs{Title: "Reply", Content: "Edited text"}
		decision := env.runner.lastDecision()
		if !decision.Approved || decision.Args != edited ||
			decision.ArgsHash != hex.EncodeToString(agentdomain.ArgsHash(agentdomain.ActionSaveDraft, edited)) {
			t.Fatalf("decision sent to the agent = %+v", decision)
		}
		resumedToken := env.runner.token(taskID)
		if resumedToken == agentToken {
			t.Fatal("resume must mint a fresh token")
		}

		status, body = env.saveDraft(t, resumedToken, taskID, "a1", "Reply", "Proposed text")
		wantStatus(t, "original inputs", status, http.StatusForbidden, body)

		status, body = env.saveDraft(t, resumedToken, taskID, "a1", "Reply", "Edited text")
		wantStatus(t, "approved inputs", status, http.StatusOK, body)
		documentID = body["document_id"].(string)
		if want := agentdomain.DraftDocumentID(uuid.MustParse(taskID), "a1").String(); documentID != want || body["replayed"] != false {
			t.Fatalf("save = %v, want document %s not replayed", body, want)
		}
	})

	t.Run("running the approved action again creates nothing new", func(t *testing.T) {
		status, body := env.saveDraft(t, env.runner.token(taskID), taskID, "a1", "Reply", "Edited text")
		wantStatus(t, "replay", status, http.StatusOK, body)
		if body["document_id"] != documentID || body["replayed"] != true {
			t.Fatalf("replay = %v, want the same document, replayed", body)
		}
		count := 0
		for _, id := range staff.listIDs(workspaceID) {
			if id == documentID {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("draft listed %d times, want once", count)
		}
	})

	t.Run("a rejected action cannot run", func(t *testing.T) {
		rejected := staff.startTask(workspaceID, "Draft something")
		env.proposeDraft(rejected, "a1", "Reply", "Text")
		status, body := staff.do(http.MethodPost, tasksPath+"/"+rejected+"/decision", map[string]any{
			"action_id": "a1", "decision": "reject",
		})
		wantStatus(t, "reject", status, http.StatusAccepted, body)
		if env.runner.lastDecision().Approved {
			t.Fatal("agent was told the action was approved")
		}
		status, body = env.saveDraft(t, env.runner.token(rejected), rejected, "a1", "Reply", "Text")
		wantStatus(t, "after reject", status, http.StatusForbidden, body)
	})

	t.Run("an interrupted run resumes; a running one does not", func(t *testing.T) {
		resumable := staff.startTask(workspaceID, "Resume me")
		status, body := staff.do(http.MethodPost, tasksPath+"/"+resumable+"/resume", nil)
		wantStatus(t, "resume running", status, http.StatusConflict, body)
		env.runner.set(resumable, agentapp.Run{Status: agentapp.RunInterrupted})
		status, body = staff.do(http.MethodPost, tasksPath+"/"+resumable+"/resume", nil)
		wantStatus(t, "resume interrupted", status, http.StatusAccepted, body)
	})

	t.Run("a task created while the agent is down starts on resume", func(t *testing.T) {
		env.runner.setUnavailable(true)
		status, body := staff.do(http.MethodPost, tasksPath, map[string]any{"goal": "Later"})
		wantStatus(t, "start while down", status, http.StatusCreated, body)
		if body["started"] != false {
			t.Fatalf("started = %v, want false", body["started"])
		}
		pending := body["task"].(map[string]any)["id"].(string)
		status, body = staff.do(http.MethodGet, tasksPath+"/"+pending, nil)
		wantStatus(t, "get while down", status, http.StatusOK, body)
		if got := body["run"].(map[string]any)["status"]; got != "unavailable" {
			t.Fatalf("status = %v, want unavailable", got)
		}
		env.runner.setUnavailable(false)
		status, body = staff.do(http.MethodPost, tasksPath+"/"+pending+"/resume", nil)
		wantStatus(t, "resume not started", status, http.StatusAccepted, body)
		if env.runner.token(pending) == "" {
			t.Fatal("resume did not start the run")
		}
	})

	t.Run("a demoted owner's approved action is refused at execution", func(t *testing.T) {
		demoted := other.startTask(workspaceID, "Draft as other")
		env.proposeDraft(demoted, "a1", "Reply", "Text")
		status, body := other.do(http.MethodPost, tasksPath+"/"+demoted+"/decision", map[string]any{
			"action_id": "a1", "decision": "approve",
		})
		wantStatus(t, "approve as proposed", status, http.StatusAccepted, body)
		status, body = admin.do(http.MethodPatch, "/v1/workspaces/"+workspaceID+"/members/"+other.ID, map[string]string{"role": "client"})
		wantStatus(t, "demote", status, http.StatusNoContent, body)
		status, body = env.saveDraft(t, env.runner.token(demoted), demoted, "a1", "Reply", "Text")
		wantStatus(t, "save after demotion", status, http.StatusForbidden, body)
		if errorCode(body) != "forbidden" {
			t.Fatalf("code = %q, want forbidden", errorCode(body))
		}
	})

	t.Run("cancel revokes the task's tokens and stops decisions", func(t *testing.T) {
		cancelled := staff.startTask(workspaceID, "Cancel me")
		token := env.runner.token(cancelled)
		env.proposeDraft(cancelled, "a1", "Reply", "Text")
		status, body := staff.do(http.MethodPost, tasksPath+"/"+cancelled+"/cancel", nil)
		wantStatus(t, "cancel", status, http.StatusNoContent, body)

		status, body = env.mcpCall(t, token, http.MethodGet, "/v1/mcp/session", nil)
		wantStatus(t, "token after cancel", status, http.StatusUnauthorized, body)
		status, body = staff.do(http.MethodGet, tasksPath+"/"+cancelled, nil)
		wantStatus(t, "get cancelled", status, http.StatusOK, body)
		run := body["run"].(map[string]any)
		if run["status"] != "cancelled" || run["pending_action"] != nil {
			t.Fatalf("run = %v, want cancelled with nothing pending", run)
		}
		status, body = staff.do(http.MethodPost, tasksPath+"/"+cancelled+"/decision", map[string]any{
			"action_id": "a1", "decision": "approve",
		})
		wantStatus(t, "decide after cancel", status, http.StatusConflict, body)
		status, body = staff.do(http.MethodPost, tasksPath+"/"+cancelled+"/cancel", nil)
		wantStatus(t, "cancel twice", status, http.StatusConflict, body)
	})
}
