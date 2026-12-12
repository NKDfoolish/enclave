package transport

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"enclave/api/internal/workspace/app"
	"enclave/api/internal/workspace/domain"
	"enclave/internal/platform/httpserver"
)

type aiSettingsResponse struct {
	ExternalProviders []string `json:"external_providers"`
	MCPClientsAllowed bool     `json:"mcp_clients_allowed"`
	RedactPII         bool     `json:"redact_pii"`
	// MonthlyBudgetMicroUSD is null when the workspace has no cap.
	MonthlyBudgetMicroUSD  *int64 `json:"monthly_budget_microusd"`
	SpentThisMonthMicroUSD int64  `json:"spent_this_month_microusd"`
	// AvailableExternalProviders lets the UI offer every provider an admin could allow.
	AvailableExternalProviders []string `json:"available_external_providers"`
	// UpdatedAt is null while the workspace still uses the default.
	UpdatedAt *time.Time `json:"updated_at"`
}

// newAISettingsResponse converts AI settings into their JSON shape.
func newAISettingsResponse(settings domain.AISettings) aiSettingsResponse {
	response := aiSettingsResponse{
		ExternalProviders:          providerNames(settings.ExternalProviders),
		MCPClientsAllowed:          settings.MCPClientsAllowed,
		RedactPII:                  settings.RedactPII,
		MonthlyBudgetMicroUSD:      settings.MonthlyBudgetMicroUSD,
		SpentThisMonthMicroUSD:     settings.SpentThisMonthMicroUSD,
		AvailableExternalProviders: providerNames(domain.ExternalProviders()),
	}
	if !settings.UpdatedAt.IsZero() {
		response.UpdatedAt = &settings.UpdatedAt
	}
	return response
}

// providerNames converts providers to their string names.
func providerNames(providers []domain.ExternalProvider) []string {
	names := make([]string, len(providers))
	for i, provider := range providers {
		names[i] = string(provider)
	}
	return names
}

// getAISettings handles GET .../ai-settings.
func (h *Handler) getAISettings(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}

	settings, err := h.service.GetAISettings(r.Context(), caller(r), workspaceID)
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, newAISettingsResponse(settings))
}

// updateAISettings handles PUT .../ai-settings.
func (h *Handler) updateAISettings(w http.ResponseWriter, r *http.Request) {
	workspaceID, ok := pathID(w, r, "workspaceID")
	if !ok {
		return
	}
	var body struct {
		ExternalProviders []string `json:"external_providers"`
		// MCPClientsAllowed is optional: omitted keeps the current value.
		MCPClientsAllowed *bool `json:"mcp_clients_allowed"`
		// RedactPII is optional: omitted keeps the current value.
		RedactPII *bool `json:"redact_pii"`
		// MonthlyBudgetMicroUSD is optional: omitted keeps the current cap, null removes it.
		// Raw, because a *int64 cannot tell an omitted field from null.
		MonthlyBudgetMicroUSD json.RawMessage `json:"monthly_budget_microusd"`
	}
	if err := httpserver.ReadJSON(w, r, &body); err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	budget, err := parseBudgetChange(body.MonthlyBudgetMicroUSD)
	if err != nil {
		httpserver.WriteError(w, r, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	settings, err := h.service.UpdateAISettings(r.Context(), caller(r), workspaceID, app.AISettingsChange{
		ExternalProviders: body.ExternalProviders,
		MCPClientsAllowed: body.MCPClientsAllowed,
		RedactPII:         body.RedactPII,
		MonthlyBudget:     budget,
	})
	if err != nil {
		h.writeError(w, r, err)
		return
	}
	httpserver.WriteJSON(w, http.StatusOK, newAISettingsResponse(settings))
}

// parseBudgetChange reads the optional monthly_budget_microusd field: nil when it was omitted,
// a change with no cap for null, otherwise the whole number it holds.
func parseBudgetChange(raw json.RawMessage) (*app.BudgetChange, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if string(raw) == "null" {
		return &app.BudgetChange{}, nil
	}
	var microUSD int64
	if err := json.Unmarshal(raw, &microUSD); err != nil {
		return nil, errors.New("monthly_budget_microusd must be a whole number or null")
	}
	return &app.BudgetChange{MicroUSD: &microUSD}, nil
}
