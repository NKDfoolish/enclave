package infra

import (
	"github.com/prometheus/client_golang/prometheus"

	"enclave/gateway/internal/llm/domain"
)

// Metrics are the gateway's Prometheus series. Labels are aliases, providers and outcomes;
// a workspace label would make one series per tenant, so per-workspace numbers stay in
// llm_usage, where SQL can sum them.
type Metrics struct {
	calls       *prometheus.CounterVec
	tokens      *prometheus.CounterVec
	cost        *prometheus.CounterVec
	duration    *prometheus.HistogramVec
	firstToken  *prometheus.HistogramVec
	fallbacks   *prometheus.CounterVec
	rateLimited *prometheus.CounterVec
	redactions  *prometheus.CounterVec
	embedCache  *prometheus.CounterVec
	overBudget  *prometheus.CounterVec
}

// NewMetrics creates the gateway's series and registers them with registry.
func NewMetrics(registry prometheus.Registerer) *Metrics {
	m := &Metrics{
		calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_model_calls_total",
			Help: "Provider calls, one per attempt, by outcome.",
		}, []string{"kind", "alias", "provider", "status", "error_code"}),
		tokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_model_tokens_total",
			Help: "Tokens sent to and received from providers (estimated when a provider did not report them).",
		}, []string{"alias", "provider", "direction"}),
		cost: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_model_cost_microusd_total",
			Help: "What provider calls cost, in millionths of a US dollar, from catalog prices.",
		}, []string{"alias", "provider"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gateway_model_call_duration_seconds",
			Help:    "Time a provider call took, streaming included.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 20, 30, 60, 120},
		}, []string{"kind", "alias", "provider"}),
		firstToken: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "gateway_model_first_token_seconds",
			Help:    "Time until a provider's first output (chat only): what a member waits before text appears.",
			Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10, 30},
		}, []string{"alias", "provider"}),
		fallbacks: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_fallbacks_total",
			Help: "Times a chat request moved on to the next route of its alias.",
		}, []string{"alias"}),
		rateLimited: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_rate_limited_total",
			Help: "Requests refused because the workspace was over its rate limit.",
		}, []string{"kind"}),
		redactions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_pii_redactions_total",
			Help: "Personal identifiers replaced with placeholders before content went to an external provider.",
		}, []string{"kind"}),
		embedCache: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_embedding_cache_inputs_total",
			Help: "Embedding inputs by result: hit (answered from the cache) or miss (sent to the provider).",
		}, []string{"result"}),
		overBudget: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gateway_over_budget_requests_total",
			Help: "Requests of workspaces over their monthly budget: free_only (kept to free routes) or refused.",
		}, []string{"kind", "outcome"}),
	}
	registry.MustRegister(m.calls, m.tokens, m.cost, m.duration, m.firstToken, m.fallbacks, m.rateLimited, m.redactions, m.embedCache, m.overBudget)
	return m
}

// ObserveCall counts one provider call: its outcome, tokens, cost and timings.
func (m *Metrics) ObserveCall(record domain.UsageRecord) {
	provider := record.Route.Provider.Name
	m.calls.WithLabelValues(string(record.Kind), record.Alias, provider, string(record.Status), record.ErrorCode).Inc()
	m.tokens.WithLabelValues(record.Alias, provider, "input").Add(float64(record.Usage.InputTokens))
	m.tokens.WithLabelValues(record.Alias, provider, "output").Add(float64(record.Usage.OutputTokens))
	m.cost.WithLabelValues(record.Alias, provider).Add(float64(record.CostMicroUSD))
	m.duration.WithLabelValues(string(record.Kind), record.Alias, provider).Observe(record.Latency.Seconds())
	if record.FirstToken != nil {
		m.firstToken.WithLabelValues(record.Alias, provider).Observe(record.FirstToken.Seconds())
	}
}

// ObserveFallback counts a move to the next route of alias.
func (m *Metrics) ObserveFallback(alias string) {
	m.fallbacks.WithLabelValues(alias).Inc()
}

// ObserveRateLimited counts a request refused by the rate limit.
func (m *Metrics) ObserveRateLimited(kind domain.ModelKind) {
	m.rateLimited.WithLabelValues(string(kind)).Inc()
}

// ObserveRedactions counts identifiers replaced before an external call.
func (m *Metrics) ObserveRedactions(kind domain.ModelKind, count int) {
	m.redactions.WithLabelValues(string(kind)).Add(float64(count))
}

// ObserveEmbeddingCache counts embedding inputs answered from the cache and sent on.
func (m *Metrics) ObserveEmbeddingCache(hits, misses int) {
	m.embedCache.WithLabelValues("hit").Add(float64(hits))
	m.embedCache.WithLabelValues("miss").Add(float64(misses))
}

// ObserveOverBudget counts a request of an over-budget workspace by outcome.
func (m *Metrics) ObserveOverBudget(kind domain.ModelKind, outcome string) {
	m.overBudget.WithLabelValues(string(kind), outcome).Inc()
}
