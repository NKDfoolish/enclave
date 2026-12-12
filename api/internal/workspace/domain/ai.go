package domain

import (
	"slices"
	"time"
)

// ExternalProvider is an AI provider that runs outside Enclave. Sending it a question or a
// document excerpt means the workspace's content leaves the system, so only an admin may
// allow it. Providers that run inside Enclave (a local Ollama) need no approval.
type ExternalProvider string

const (
	ProviderAnthropic ExternalProvider = "anthropic"
	ProviderNVIDIA    ExternalProvider = "nvidia"
	ProviderOpenAI    ExternalProvider = "openai"
)

// ExternalProviders lists every external provider an admin can allow, sorted by name.
func ExternalProviders() []ExternalProvider {
	return []ExternalProvider{ProviderAnthropic, ProviderNVIDIA, ProviderOpenAI}
}

// ParseExternalProvider converts s to an ExternalProvider and reports whether it is known.
func ParseExternalProvider(s string) (ExternalProvider, bool) {
	provider := ExternalProvider(s)
	return provider, slices.Contains(ExternalProviders(), provider)
}

// AISettings is a workspace's AI policy. The LLM Gateway reads it on every call: it never
// sends the workspace's content to an external provider that is not listed here.
type AISettings struct {
	// ExternalProviders is sorted and has no duplicates. Empty means local providers only.
	ExternalProviders []ExternalProvider
	// MCPClientsAllowed lets members connect MCP clients (Claude Desktop, an IDE, the agent) to
	// the workspace with personal tokens. Off by default: a token is a credential that lives
	// outside the browser, so an admin opts in.
	MCPClientsAllowed bool
	// RedactPII makes the gateway replace e-mail addresses, card, ID and phone numbers with
	// placeholders before content goes to an external provider. On by default.
	RedactPII bool
	// MonthlyBudgetMicroUSD caps what the workspace's model calls may cost per calendar month
	// (UTC), in millionths of a US dollar; nil means no cap. Over it, the gateway uses only free
	// models.
	MonthlyBudgetMicroUSD *int64
	// SpentThisMonthMicroUSD is what model calls have cost this month so far. Read-only: the
	// gateway records it.
	SpentThisMonthMicroUSD int64
	// UpdatedAt is zero while the workspace still uses the default (no external providers).
	UpdatedAt time.Time
}

// DefaultAISettings is the policy of a workspace whose admin never changed it: local providers
// only, no MCP clients, PII redacted should an external provider be allowed later.
func DefaultAISettings() AISettings {
	return AISettings{ExternalProviders: []ExternalProvider{}, RedactPII: true}
}

// MaxMonthlyBudgetMicroUSD bounds the cap an admin can set (one million US dollars), so a typo
// cannot overflow the sums.
const MaxMonthlyBudgetMicroUSD int64 = 1_000_000 * 1_000_000

// CanManageAISettings reports whether the role may change AI settings: choosing where content may
// be sent is an admin decision.
func (r Role) CanManageAISettings() bool {
	return r == RoleAdmin
}

// CanViewAISettings reports whether the role may read AI settings: staff see the policy so they
// know which models their questions reach.
func (r Role) CanViewAISettings() bool {
	return r == RoleAdmin || r == RoleStaff
}
