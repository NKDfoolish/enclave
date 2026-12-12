package main

import (
	"context"
	"fmt"
	"net/http"
	"testing"
)

func TestAISettings(t *testing.T) {
	env := newTestEnv(t)
	admin := env.newUser(t, "admin")
	staff := env.newUser(t, "staff")
	client := env.newUser(t, "client")
	outsider := env.newUser(t, "outsider")
	workspaceID := admin.createWorkspace("AI settings")
	admin.addMember(workspaceID, staff, "staff")
	admin.addMember(workspaceID, client, "client")
	path := "/v1/workspaces/" + workspaceID + "/ai-settings"

	t.Run("new workspace allows no external provider", func(t *testing.T) {
		status, body := admin.do(http.MethodGet, path, nil)
		wantStatus(t, "get settings", status, http.StatusOK, body)
		if got := body["external_providers"].([]any); len(got) != 0 {
			t.Fatalf("external_providers = %v, want none by default", got)
		}
		if body["updated_at"] != nil {
			t.Fatalf("updated_at = %v, want null for the default", body["updated_at"])
		}
		if body["redact_pii"] != true {
			t.Fatalf("redact_pii = %v, want on by default", body["redact_pii"])
		}
		if got := body["available_external_providers"].([]any); len(got) != 3 {
			t.Fatalf("available_external_providers = %v", got)
		}
	})

	t.Run("admin allows providers; list is sorted without duplicates", func(t *testing.T) {
		status, body := admin.do(http.MethodPut, path, map[string]any{
			"external_providers": []string{"nvidia", "anthropic", "nvidia"},
		})
		wantStatus(t, "update settings", status, http.StatusOK, body)
		got := body["external_providers"].([]any)
		if len(got) != 2 || got[0] != "anthropic" || got[1] != "nvidia" {
			t.Fatalf("external_providers = %v, want [anthropic nvidia]", got)
		}
		if body["updated_at"] == nil {
			t.Fatal("updated_at must be set once an admin saved the settings")
		}
	})

	t.Run("redaction can be turned off and an omitted field keeps its value", func(t *testing.T) {
		status, body := admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{"nvidia"}, "redact_pii": false})
		wantStatus(t, "turn redaction off", status, http.StatusOK, body)
		if body["redact_pii"] != false {
			t.Fatalf("redact_pii = %v", body["redact_pii"])
		}
		status, body = admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{"anthropic", "nvidia"}})
		wantStatus(t, "change providers only", status, http.StatusOK, body)
		if body["redact_pii"] != false {
			t.Fatalf("redact_pii = %v; an omitted field must keep its value", body["redact_pii"])
		}
	})

	t.Run("monthly budget: set, kept when omitted, removed with null, spend shown", func(t *testing.T) {
		if _, err := env.pool.Exec(context.Background(), `INSERT INTO llm_usage (workspace_id, caller, request_id, kind, model_alias, provider, provider_model, attempt, status, cost_microusd, latency_ms)
			VALUES ($1, 'test', 'r1', 'chat', 'chat-smart', 'anthropic', 'm', 1, 'ok', 2500, 1)`, workspaceID); err != nil {
			t.Fatal(err)
		}
		status, body := admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{"anthropic"}, "monthly_budget_microusd": 5_000_000})
		wantStatus(t, "set budget", status, http.StatusOK, body)
		if body["monthly_budget_microusd"] != float64(5_000_000) || body["spent_this_month_microusd"] != float64(2500) {
			t.Fatalf("budget %v spent %v", body["monthly_budget_microusd"], body["spent_this_month_microusd"])
		}
		status, body = admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{"anthropic"}})
		wantStatus(t, "omit budget", status, http.StatusOK, body)
		if body["monthly_budget_microusd"] != float64(5_000_000) {
			t.Fatalf("budget = %v; an omitted field must keep its value", body["monthly_budget_microusd"])
		}
		status, body = admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{"anthropic"}, "monthly_budget_microusd": nil})
		wantStatus(t, "remove budget", status, http.StatusOK, body)
		if body["monthly_budget_microusd"] != nil {
			t.Fatalf("budget = %v, want null", body["monthly_budget_microusd"])
		}
		for _, bad := range []any{-1, 1.5, "ten"} {
			status, body = admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{}, "monthly_budget_microusd": bad})
			wantStatus(t, fmt.Sprintf("budget %v", bad), status, http.StatusBadRequest, body)
		}
	})

	t.Run("staff can read but not change; clients and outsiders cannot read", func(t *testing.T) {
		status, body := staff.do(http.MethodGet, path, nil)
		wantStatus(t, "staff reads", status, http.StatusOK, body)
		status, body = staff.do(http.MethodPut, path, map[string]any{"external_providers": []string{}})
		wantStatus(t, "staff updates", status, http.StatusForbidden, body)
		status, body = client.do(http.MethodGet, path, nil)
		wantStatus(t, "client reads", status, http.StatusForbidden, body)
		status, body = outsider.do(http.MethodGet, path, nil)
		wantStatus(t, "outsider reads", status, http.StatusNotFound, body)
	})

	t.Run("unknown provider is rejected", func(t *testing.T) {
		status, body := admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{"ollama"}})
		wantStatus(t, "unknown provider", status, http.StatusBadRequest, body)
	})

	t.Run("empty list goes back to local providers only", func(t *testing.T) {
		status, body := admin.do(http.MethodPut, path, map[string]any{"external_providers": []string{}})
		wantStatus(t, "clear settings", status, http.StatusOK, body)
		if got := body["external_providers"].([]any); len(got) != 0 {
			t.Fatalf("external_providers = %v, want none", got)
		}
	})
}
