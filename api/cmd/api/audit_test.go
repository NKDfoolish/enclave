package main

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"enclave/api/internal/auditlog"
)

func TestAuditTrail(t *testing.T) {
	env := newTestEnv(t)
	admin := env.newUser(t, "admin")
	staff := env.newUser(t, "staff")
	outsider := env.newUser(t, "outsider")
	workspaceID := admin.createWorkspace("Audited")
	admin.addMember(workspaceID, staff, "staff") // invitation.created, member.joined
	path := "/v1/workspaces/" + workspaceID + "/audit-events"

	status, body := admin.do(http.MethodPatch, "/v1/workspaces/"+workspaceID+"/members/"+staff.ID, map[string]string{"role": "client"})
	wantStatus(t, "change role", status, http.StatusNoContent, body)
	status, body = admin.do(http.MethodPut, "/v1/workspaces/"+workspaceID+"/ai-settings", map[string]any{"external_providers": []string{"nvidia"}})
	wantStatus(t, "change ai settings", status, http.StatusOK, body)
	status, body = admin.do(http.MethodPatch, "/v1/workspaces/"+workspaceID+"/members/"+staff.ID, map[string]string{"role": "nobody"})
	wantStatus(t, "refused change", status, http.StatusBadRequest, body)

	t.Run("nothing is visible before the outbox jobs run", func(t *testing.T) {
		status, body := admin.do(http.MethodGet, path, nil)
		wantStatus(t, "list", status, http.StatusOK, body)
		if events := body["events"].([]any); len(events) != 0 {
			t.Fatalf("events = %v; audit rows are written by the outbox worker", events)
		}
	})

	env.runJobs(t)

	t.Run("admins see every change, newest first, and refused changes leave no trace", func(t *testing.T) {
		status, body := admin.do(http.MethodGet, path, nil)
		wantStatus(t, "list", status, http.StatusOK, body)
		events := body["events"].([]any)
		var actions []string
		for _, event := range events {
			actions = append(actions, event.(map[string]any)["action"].(string))
		}
		want := []string{"ai_settings.changed", "member.role_changed", "member.joined", "invitation.created"}
		if len(actions) != len(want) {
			t.Fatalf("actions = %v, want %v", actions, want)
		}
		for i := range want {
			if actions[i] != want[i] {
				t.Fatalf("actions = %v, want %v", actions, want)
			}
		}
		roleChange := events[1].(map[string]any)
		if roleChange["actor_id"] != admin.ID || roleChange["target_id"] != staff.ID || roleChange["details"].(map[string]any)["role"] != "client" {
			t.Fatalf("role change event = %v", roleChange)
		}
	})

	t.Run("pages follow the cursor", func(t *testing.T) {
		status, body := admin.do(http.MethodGet, path+"?limit=3", nil)
		wantStatus(t, "first page", status, http.StatusOK, body)
		cursor, _ := body["next_cursor"].(string)
		if len(body["events"].([]any)) != 3 || cursor == "" {
			t.Fatalf("first page = %v", body)
		}
		status, body = admin.do(http.MethodGet, path+"?limit=3&cursor="+cursor, nil)
		wantStatus(t, "second page", status, http.StatusOK, body)
		events := body["events"].([]any)
		if len(events) != 1 || events[0].(map[string]any)["action"] != "invitation.created" || body["next_cursor"] != nil {
			t.Fatalf("second page = %v", body)
		}
		status, body = admin.do(http.MethodGet, path+"?cursor=garbage", nil)
		wantStatus(t, "bad cursor", status, http.StatusBadRequest, body)
	})

	t.Run("only admins can read it; outsiders cannot tell it exists", func(t *testing.T) {
		status, body := staff.do(http.MethodGet, path, nil)
		wantStatus(t, "former staff, now client", status, http.StatusForbidden, body)
		status, body = outsider.do(http.MethodGet, path, nil)
		wantStatus(t, "outsider", status, http.StatusNotFound, body)
	})

	t.Run("recording is idempotent and rows cannot be edited", func(t *testing.T) {
		ctx := context.Background()
		// A finished job is deleted, so replay one by hand: same event ID, as a retried job would.
		var event auditlog.Event
		if err := env.pool.QueryRow(ctx, `SELECT id, workspace_id, action, occurred_at FROM audit_events WHERE workspace_id = $1 LIMIT 1`, workspaceID).
			Scan(&event.ID, &event.WorkspaceID, &event.Action, &event.OccurredAt); err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		if err := env.audit.Record(ctx, payload); err != nil {
			t.Fatalf("recording the same event again: %v", err)
		}
		var count int
		if err := env.pool.QueryRow(ctx, `SELECT count(*) FROM audit_events WHERE workspace_id = $1`, workspaceID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 4 {
			t.Fatalf("%d rows, want 4", count)
		}
		if _, err := env.pool.Exec(ctx, `UPDATE audit_events SET action = 'nothing' WHERE workspace_id = $1`, workspaceID); err == nil {
			t.Fatal("audit_events accepted an UPDATE")
		}
	})
}
