package app

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"enclave/api/internal/auditlog"
	"enclave/api/internal/authn"
	"enclave/api/internal/workspace/domain"
)

// GetAISettings returns the workspace's AI policy to admins and staff.
func (s *Service) GetAISettings(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID) (domain.AISettings, error) {
	membership, err := s.membership(ctx, caller, workspaceID)
	if err != nil {
		return domain.AISettings{}, err
	}
	if !membership.Role.CanViewAISettings() {
		return domain.AISettings{}, domain.ErrForbidden
	}

	settings, err := s.repo.AISettings(ctx, workspaceID)
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("load ai settings of workspace %s: %w", workspaceID, err)
	}
	return settings, nil
}

// AISettingsChange is what an admin sends to change the AI policy.
type AISettingsChange struct {
	// ExternalProviders replaces the allowed list; empty means local providers only.
	ExternalProviders []string
	// MCPClientsAllowed turns MCP access on or off; nil keeps the current value.
	MCPClientsAllowed *bool
	// RedactPII turns PII redaction for external providers on or off; nil keeps the current value.
	RedactPII *bool
	// MonthlyBudget changes the monthly cap; nil keeps the current one.
	MonthlyBudget *BudgetChange
}

// BudgetChange is a new monthly budget: MicroUSD is the cap in millionths of a US dollar, or nil
// to remove the cap.
type BudgetChange struct {
	MicroUSD *int64
}

// UpdateAISettings replaces the list of external providers allowed to receive the workspace's
// content and, when given, whether MCP clients may connect, whether PII is redacted and the
// monthly budget. An empty list sends everything back
// to local providers only. The gateway and the MCP endpoints read the policy on every call, so
// a removal takes effect on the next call.
func (s *Service) UpdateAISettings(ctx context.Context, caller authn.Principal, workspaceID uuid.UUID, change AISettingsChange) (domain.AISettings, error) {
	membership, err := s.membership(ctx, caller, workspaceID)
	if err != nil {
		return domain.AISettings{}, err
	}
	if !membership.Role.CanManageAISettings() {
		return domain.AISettings{}, domain.ErrForbidden
	}

	providers, err := parseExternalProviders(change.ExternalProviders)
	if err != nil {
		return domain.AISettings{}, err
	}
	current, err := s.repo.AISettings(ctx, workspaceID)
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("load ai settings of workspace %s: %w", workspaceID, err)
	}
	next := current
	next.ExternalProviders = providers
	if change.MCPClientsAllowed != nil {
		next.MCPClientsAllowed = *change.MCPClientsAllowed
	}
	if change.RedactPII != nil {
		next.RedactPII = *change.RedactPII
	}
	if change.MonthlyBudget != nil {
		budget := change.MonthlyBudget.MicroUSD
		if budget != nil && (*budget < 0 || *budget > domain.MaxMonthlyBudgetMicroUSD) {
			return domain.AISettings{}, invalidInput("monthly_budget_microusd must be between 0 and 1000000000000, or null for no cap")
		}
		next.MonthlyBudgetMicroUSD = budget
	}
	audit, err := auditlog.NewJob(auditlog.Event{
		WorkspaceID: workspaceID, ActorID: caller.UserID, Action: auditlog.ActionAISettingsChanged,
		TargetType: "workspace", TargetID: workspaceID.String(), Details: aiSettingsDetails(next),
	})
	if err != nil {
		return domain.AISettings{}, err
	}
	settings, err := s.repo.SaveAISettings(ctx, workspaceID, next, caller.UserID, audit)
	if err != nil {
		return domain.AISettings{}, fmt.Errorf("save ai settings of workspace %s: %w", workspaceID, err)
	}
	settings.SpentThisMonthMicroUSD = current.SpentThisMonthMicroUSD
	return settings, nil
}

// aiSettingsDetails summarises settings for the audit trail.
func aiSettingsDetails(settings domain.AISettings) map[string]string {
	providers := make([]string, len(settings.ExternalProviders))
	for i, provider := range settings.ExternalProviders {
		providers[i] = string(provider)
	}
	budget := "none"
	if settings.MonthlyBudgetMicroUSD != nil {
		budget = strconv.FormatInt(*settings.MonthlyBudgetMicroUSD, 10)
	}
	return map[string]string{
		"external_providers":      strings.Join(providers, ","),
		"mcp_clients_allowed":     strconv.FormatBool(settings.MCPClientsAllowed),
		"redact_pii":              strconv.FormatBool(settings.RedactPII),
		"monthly_budget_microusd": budget,
	}
}

// parseExternalProviders validates every name and returns them sorted without duplicates.
func parseExternalProviders(rawProviders []string) ([]domain.ExternalProvider, error) {
	providers := make([]domain.ExternalProvider, 0, len(rawProviders))
	for _, raw := range rawProviders {
		provider, ok := domain.ParseExternalProvider(raw)
		if !ok {
			return nil, invalidInput(fmt.Sprintf("unknown provider %q; known providers: %s", raw, knownProviderNames()))
		}
		providers = append(providers, provider)
	}
	slices.Sort(providers)
	return slices.Compact(providers), nil
}

// knownProviderNames lists the external providers an admin may choose, for error messages.
func knownProviderNames() string {
	var names []string
	for _, provider := range domain.ExternalProviders() {
		names = append(names, string(provider))
	}
	return strings.Join(names, ", ")
}

// MCPClientsAllowed reports whether the workspace lets MCP clients connect. It checks no role:
// the MCP access context calls it after authenticating a token, for any member.
func (s *Service) MCPClientsAllowed(ctx context.Context, workspaceID uuid.UUID) (bool, error) {
	settings, err := s.repo.AISettings(ctx, workspaceID)
	if err != nil {
		return false, fmt.Errorf("load ai settings of workspace %s: %w", workspaceID, err)
	}
	return settings.MCPClientsAllowed, nil
}
