// Package app runs model calls: it resolves an alias to its routes, keeps only the routes
// the workspace allows, applies the rate limit, then tries the routes in order. It falls
// back to the next route only while nothing has reached the caller yet, and records the
// usage and cost of every attempt.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"enclave/gateway/internal/llm/domain"
)

// tracer names the spans this package starts. otel.Tracer is a no-op until cmd/ installs a
// provider, so tests need no setup.
var tracer = otel.Tracer("enclave/gateway/llm")

// ChatStream is a provider's answer while it is being generated.
type ChatStream interface {
	// Next blocks until the next chunk, and returns io.EOF once the answer is complete.
	Next() (domain.Chunk, error)
	// Close releases the connection. Closing before io.EOF stops the generation.
	Close() error
}

// ChatProvider is a provider adapter for chat. StreamChat returns once the provider has
// accepted the request; failures before that are returned as *domain.ProviderError.
type ChatProvider interface {
	StreamChat(ctx context.Context, model string, req domain.ChatRequest) (ChatStream, error)
}

// Embedder is a provider adapter for embeddings.
type Embedder interface {
	Embed(ctx context.Context, model string, req domain.EmbeddingRequest) (domain.Embeddings, error)
}

// Policies reads a workspace's AI settings, or returns domain.ErrWorkspaceNotFound.
type Policies interface {
	Policy(ctx context.Context, workspaceID uuid.UUID) (domain.Policy, error)
}

// RateLimiter takes one request from the workspace's budget. When the budget is empty it
// returns allowed=false and how long until a request will be accepted again.
type RateLimiter interface {
	Allow(ctx context.Context, workspaceID uuid.UUID) (allowed bool, retryAfter time.Duration, err error)
}

// UsageRecorder stores one usage record per provider call.
type UsageRecorder interface {
	Record(ctx context.Context, record domain.UsageRecord) error
}

// EmbeddingCache keeps vectors by domain.EmbeddingCacheKey. Vectors returns one entry per key,
// nil for a miss.
type EmbeddingCache interface {
	Vectors(ctx context.Context, keys []string) ([][]float32, error)
	Store(ctx context.Context, keys []string, vectors [][]float32) error
}

// Metrics counts what the service does, for dashboards and alerts. Labels are aliases,
// providers and outcomes, never workspaces or content.
type Metrics interface {
	ObserveCall(record domain.UsageRecord)
	ObserveFallback(alias string)
	ObserveRateLimited(kind domain.ModelKind)
	// ObserveRedactions counts personal identifiers replaced before an external call.
	ObserveRedactions(kind domain.ModelKind, count int)
	// ObserveEmbeddingCache counts embedding inputs answered from the cache and sent on.
	ObserveEmbeddingCache(hits, misses int)
	// ObserveOverBudget counts requests of an over-budget workspace: "free_only" when they were
	// kept to free routes, "refused" when the alias had none.
	ObserveOverBudget(kind domain.ModelKind, outcome string)
}

// ChatOutput receives the answer. Begin is called exactly once, before the first chunk, with
// the route that answers. From then on the gateway is committed to that route: an error can
// only be reported to the caller mid-answer, never retried on another provider.
type ChatOutput interface {
	Begin(route domain.Route) error
	Write(chunk domain.Chunk) error
}

type Options struct {
	Catalog       domain.Catalog
	ChatProviders map[string]ChatProvider
	Embedders     map[string]Embedder
	Policies      Policies
	Limiter       RateLimiter
	Usage         UsageRecorder
	// Metrics may be nil (tests); then nothing is counted.
	Metrics Metrics
	Logger  *slog.Logger
	// FirstTokenTimeout bounds the wait for a provider's first output. It is short enough
	// that a stuck provider leaves time to fall back to the next route.
	FirstTokenTimeout time.Duration
	// RequestTimeout bounds a whole request, fallbacks included.
	RequestTimeout time.Duration
	// EmbeddingCache may be nil: every input then goes to the provider.
	EmbeddingCache EmbeddingCache
}

type Service struct {
	catalog           domain.Catalog
	chatProviders     map[string]ChatProvider
	embedders         map[string]Embedder
	policies          Policies
	limiter           RateLimiter
	usage             UsageRecorder
	metrics           Metrics
	logger            *slog.Logger
	firstTokenTimeout time.Duration
	requestTimeout    time.Duration
	embeddingCache    EmbeddingCache
	now               func() time.Time
}

// NewService builds the gateway service from opts.
func NewService(opts Options) *Service {
	metrics := opts.Metrics
	if metrics == nil {
		metrics = noMetrics{}
	}
	return &Service{
		catalog:           opts.Catalog,
		chatProviders:     opts.ChatProviders,
		embedders:         opts.Embedders,
		policies:          opts.Policies,
		limiter:           opts.Limiter,
		usage:             opts.Usage,
		metrics:           metrics,
		logger:            opts.Logger,
		firstTokenTimeout: opts.FirstTokenTimeout,
		requestTimeout:    opts.RequestTimeout,
		embeddingCache:    opts.EmbeddingCache,
		now:               time.Now,
	}
}

// Catalog returns the aliases the gateway serves.
func (s *Service) Catalog() domain.Catalog {
	return s.catalog
}

// Chat answers req through the first route that works and writes the answer to out.
func (s *Service) Chat(ctx context.Context, call domain.Call, req domain.ChatRequest, out ChatOutput) error {
	if err := req.Validate(); err != nil {
		return err
	}
	alias, err := s.catalog.Alias(req.Model, domain.KindChat)
	if err != nil {
		return err
	}
	routes, policy, err := s.allowedRoutes(ctx, call.WorkspaceID, alias, s.hasChatProvider)
	if err != nil {
		return err
	}
	if err := s.takeRateLimit(ctx, call.WorkspaceID, domain.KindChat); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()

	var lastErr error
	for i, route := range routes {
		routeReq := req
		if policy.RedactsFor(route.Provider) {
			var redactions int
			routeReq.Messages, redactions = domain.RedactMessages(req.Messages)
			s.metrics.ObserveRedactions(domain.KindChat, redactions)
		}
		began, err := s.chatAttempt(ctx, call, alias, route, i+1, routeReq, out)
		if err == nil {
			return nil
		}
		// After output began, or when the whole request is over (caller gone, request
		// timeout), another route cannot help.
		if began || ctx.Err() != nil || !domain.IsRetryable(err) {
			return err
		}
		lastErr = err
		if i+1 < len(routes) {
			s.metrics.ObserveFallback(alias.Name)
			s.logger.WarnContext(ctx, "falling back to next provider",
				slog.String("request_id", call.RequestID),
				slog.String("model", alias.Name),
				slog.String("failed_provider", route.Provider.Name),
				slog.String("next_provider", routes[i+1].Provider.Name),
				slog.Any("err", err),
			)
		}
	}
	return fmt.Errorf("%w: %w", domain.ErrAllProvidersFailed, lastErr)
}

// chatAttempt runs req on one route and reports whether any output reached the caller.
// It records exactly one usage record, however the attempt ends.
func (s *Service) chatAttempt(ctx context.Context, call domain.Call, alias domain.Alias, route domain.Route, attempt int, req domain.ChatRequest, out ChatOutput) (began bool, err error) {
	started := s.now()
	counter := newTokenCounter(req)
	var firstToken *time.Duration
	ctx, span := startModelSpan(ctx, "chat", alias, route, attempt)
	defer span.End()
	defer func() {
		usage, estimated := counter.usage(began)
		s.record(ctx, span, domain.UsageRecord{
			Call:         call,
			Kind:         domain.KindChat,
			Alias:        alias.Name,
			Route:        route,
			Attempt:      attempt,
			Status:       attemptStatus(ctx, began, err),
			ErrorCode:    errorCode(err),
			Usage:        usage,
			Estimated:    estimated,
			CostMicroUSD: route.Price.Cost(usage),
			Latency:      s.now().Sub(started),
			FirstToken:   firstToken,
		})
	}()

	// The first-token timer cancels the attempt (not the whole request) with a cause, so a
	// silent provider can be told apart from the caller hanging up.
	attemptCtx, cancelAttempt := context.WithCancelCause(ctx)
	defer cancelAttempt(nil)
	firstTokenTimer := time.AfterFunc(s.firstTokenTimeout, func() { cancelAttempt(domain.ErrFirstTokenTimeout) })
	defer firstTokenTimer.Stop()

	stream, err := s.chatProviders[route.Provider.Name].StreamChat(attemptCtx, route.Model, req)
	if err != nil {
		return false, explainCancel(attemptCtx, err)
	}
	defer func() { _ = stream.Close() }()

	for {
		chunk, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return began, explainCancel(attemptCtx, err)
		}
		if !began {
			firstTokenTimer.Stop()
			elapsed := s.now().Sub(started)
			firstToken = &elapsed
			began = true
			if err := out.Begin(route); err != nil {
				return true, err
			}
		}
		counter.add(chunk)
		if err := out.Write(chunk); err != nil {
			return true, err
		}
	}

	if !began { // the provider finished without a single chunk: an empty answer
		began = true
		if err := out.Begin(route); err != nil {
			return true, err
		}
	}
	return true, nil
}

// Embed embeds req.Inputs through the alias's single route. Inputs whose vector is cached are
// answered from the cache; only the others reach the provider and count against the rate limit.
func (s *Service) Embed(ctx context.Context, call domain.Call, req domain.EmbeddingRequest) (domain.Embeddings, domain.Route, error) {
	if err := req.Validate(); err != nil {
		return domain.Embeddings{}, domain.Route{}, err
	}
	alias, err := s.catalog.Alias(req.Model, domain.KindEmbedding)
	if err != nil {
		return domain.Embeddings{}, domain.Route{}, err
	}
	routes, policy, err := s.allowedRoutes(ctx, call.WorkspaceID, alias, s.hasEmbedder)
	if err != nil {
		return domain.Embeddings{}, domain.Route{}, err
	}
	route := routes[0] // embedding aliases have exactly one route (see domain.NewCatalog)
	inputs := s.providerInputs(route, policy, req)

	keys := make([]string, len(inputs))
	for i, input := range inputs {
		keys[i] = domain.EmbeddingCacheKey(call.WorkspaceID, route, req.InputType, input)
	}
	vectors := s.cachedVectors(ctx, keys)
	var missing []int
	for i, vector := range vectors {
		if vector == nil {
			missing = append(missing, i)
		}
	}
	s.metrics.ObserveEmbeddingCache(len(inputs)-len(missing), len(missing))
	if len(missing) == 0 {
		return domain.Embeddings{Vectors: vectors}, route, nil
	}

	if err := s.takeRateLimit(ctx, call.WorkspaceID, domain.KindEmbedding); err != nil {
		return domain.Embeddings{}, domain.Route{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()

	missingInputs := make([]string, len(missing))
	for j, i := range missing {
		missingInputs[j] = inputs[i]
	}
	result, err := s.embedAttempt(ctx, call, alias, route, req, missingInputs)
	if err != nil {
		return domain.Embeddings{}, domain.Route{}, err
	}
	missingKeys := make([]string, len(missing))
	for j, i := range missing {
		vectors[i] = result.Vectors[j]
		missingKeys[j] = keys[i]
	}
	s.storeVectors(ctx, missingKeys, result.Vectors)
	return domain.Embeddings{Vectors: vectors, InputTokens: result.InputTokens}, route, nil
}

// providerInputs returns the texts the route's provider receives: redacted when the route is
// external and the workspace asks for it, then with the route's input-type prefix.
func (s *Service) providerInputs(route domain.Route, policy domain.Policy, req domain.EmbeddingRequest) []string {
	inputs := req.Inputs
	if policy.RedactsFor(route.Provider) {
		var redactions int
		inputs, redactions = domain.RedactInputs(req.Inputs)
		s.metrics.ObserveRedactions(domain.KindEmbedding, redactions)
	}
	return route.PrefixInputs(inputs, req.InputType)
}

// cachedVectors returns the cached vector for each key, nil for a miss. Without a cache, or
// when it cannot be read, everything is a miss: the cache only ever saves work.
func (s *Service) cachedVectors(ctx context.Context, keys []string) [][]float32 {
	if s.embeddingCache == nil {
		return make([][]float32, len(keys))
	}
	vectors, err := s.embeddingCache.Vectors(ctx, keys)
	if err != nil {
		s.logger.WarnContext(ctx, "embedding cache unavailable", slog.Any("err", err))
		return make([][]float32, len(keys))
	}
	return vectors
}

// storeVectors caches freshly computed vectors; a failure is logged and otherwise ignored.
func (s *Service) storeVectors(ctx context.Context, keys []string, vectors [][]float32) {
	if s.embeddingCache == nil {
		return
	}
	if err := s.embeddingCache.Store(ctx, keys, vectors); err != nil {
		s.logger.WarnContext(ctx, "store embedding cache", slog.Any("err", err))
	}
}

// embedAttempt sends inputs, already in the provider's form, to route and records the usage.
func (s *Service) embedAttempt(ctx context.Context, call domain.Call, alias domain.Alias, route domain.Route, req domain.EmbeddingRequest, inputs []string) (domain.Embeddings, error) {
	ctx, span := startModelSpan(ctx, "embeddings", alias, route, 1)
	defer span.End()
	providerReq := req
	providerReq.Inputs = inputs
	started := s.now()
	result, err := s.embedders[route.Provider.Name].Embed(ctx, route.Model, providerReq)
	if err == nil && len(result.Vectors) != len(inputs) {
		err = fmt.Errorf("provider %s returned %d vectors for %d inputs", route.Provider.Name, len(result.Vectors), len(inputs))
	}

	usage := domain.Usage{InputTokens: result.InputTokens}
	estimated := false
	if err == nil && usage.InputTokens == 0 { // answered without reporting usage
		usage.InputTokens = domain.EstimateTokens(totalRunes(inputs))
		estimated = true
	}
	s.record(ctx, span, domain.UsageRecord{
		Call:         call,
		Kind:         domain.KindEmbedding,
		Alias:        alias.Name,
		Route:        route,
		Attempt:      1,
		Status:       attemptStatus(ctx, false, err),
		ErrorCode:    errorCode(err),
		Usage:        usage,
		Estimated:    estimated,
		CostMicroUSD: route.Price.Cost(usage),
		Latency:      s.now().Sub(started),
	})
	if err != nil {
		return domain.Embeddings{}, err
	}
	return result, nil
}

// allowedRoutes keeps the alias's routes whose provider is configured on this gateway and
// allowed by the workspace's AI settings, in catalog order, and returns those settings. Once
// the workspace is over its monthly budget only free routes are kept, or ErrBudgetExceeded
// is returned when there are none.
func (s *Service) allowedRoutes(ctx context.Context, workspaceID uuid.UUID, alias domain.Alias, isConfigured func(string) bool) ([]domain.Route, domain.Policy, error) {
	policy, err := s.policies.Policy(ctx, workspaceID)
	if err != nil {
		return nil, domain.Policy{}, fmt.Errorf("load ai policy: %w", err)
	}
	var routes []domain.Route
	for _, route := range alias.Routes {
		if isConfigured(route.Provider.Name) && policy.Allows(route.Provider) {
			routes = append(routes, route)
		}
	}
	if len(routes) == 0 {
		return nil, domain.Policy{}, fmt.Errorf("%w: no route of %q is both configured and allowed by the workspace's AI settings", domain.ErrNoAllowedProvider, alias.Name)
	}
	if !policy.IsOverBudget() {
		return routes, policy, nil
	}
	freeRoutes := slices.DeleteFunc(routes, func(route domain.Route) bool { return !route.Price.IsFree() })
	if len(freeRoutes) == 0 {
		s.metrics.ObserveOverBudget(alias.Kind, "refused")
		return nil, domain.Policy{}, fmt.Errorf("%w: %q has no free route", domain.ErrBudgetExceeded, alias.Name)
	}
	s.metrics.ObserveOverBudget(alias.Kind, "free_only")
	return freeRoutes, policy, nil
}

// takeRateLimit takes one request from the workspace's rate limit, or returns a RateLimitError.
func (s *Service) takeRateLimit(ctx context.Context, workspaceID uuid.UUID, kind domain.ModelKind) error {
	allowed, retryAfter, err := s.limiter.Allow(ctx, workspaceID)
	if err != nil {
		// Fail closed: without the limiter nothing stops one workspace from running up cost.
		return fmt.Errorf("check rate limit: %w", err)
	}
	if !allowed {
		s.metrics.ObserveRateLimited(kind)
		return &domain.RateLimitError{RetryAfter: retryAfter}
	}
	return nil
}

// startModelSpan starts the client span of one provider call, named and labelled after the
// OpenTelemetry GenAI conventions ("chat llama3.2:3b"). It never holds prompt or answer text.
func startModelSpan(ctx context.Context, operation string, alias domain.Alias, route domain.Route, attempt int) (context.Context, trace.Span) {
	return tracer.Start(ctx, operation+" "+route.Model,
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("gen_ai.operation.name", operation),
			attribute.String("gen_ai.provider.name", route.Provider.Name),
			attribute.String("gen_ai.request.model", route.Model),
			attribute.String("enclave.model_alias", alias.Name),
			attribute.Bool("enclave.provider_external", route.Provider.External),
			attribute.Int("enclave.attempt", attempt),
		),
	)
}

// hasChatProvider reports whether a chat client is configured for the named provider.
func (s *Service) hasChatProvider(name string) bool {
	_, ok := s.chatProviders[name]
	return ok
}

// hasEmbedder reports whether an embedding client is configured for the named provider.
func (s *Service) hasEmbedder(name string) bool {
	_, ok := s.embedders[name]
	return ok
}

// record stores a usage record even when the caller has gone away: the provider may already
// have charged for the tokens. It logs the attempt without any prompt or answer text, counts
// it in the metrics and adds the outcome to the attempt's span.
func (s *Service) record(ctx context.Context, span trace.Span, record domain.UsageRecord) {
	span.SetAttributes(
		attribute.String("enclave.status", string(record.Status)),
		attribute.Int("gen_ai.usage.input_tokens", record.Usage.InputTokens),
		attribute.Int("gen_ai.usage.output_tokens", record.Usage.OutputTokens),
		attribute.Bool("enclave.tokens_estimated", record.Estimated),
		attribute.Int64("enclave.cost_microusd", record.CostMicroUSD),
	)
	if record.Status != domain.AttemptOK {
		span.SetStatus(codes.Error, record.ErrorCode)
	}
	s.metrics.ObserveCall(record)

	level := slog.LevelInfo
	if record.Status != domain.AttemptOK {
		level = slog.LevelWarn
	}
	s.logger.Log(ctx, level, "model call",
		slog.String("request_id", record.Call.RequestID),
		slog.String("caller", record.Call.Caller),
		slog.String("workspace_id", record.Call.WorkspaceID.String()),
		slog.String("model", record.Alias),
		slog.String("provider", record.Route.Provider.Name),
		slog.String("provider_model", record.Route.Model),
		slog.Int("attempt", record.Attempt),
		slog.String("status", string(record.Status)),
		slog.String("error_code", record.ErrorCode),
		slog.Int("input_tokens", record.Usage.InputTokens),
		slog.Int("output_tokens", record.Usage.OutputTokens),
		slog.Bool("tokens_estimated", record.Estimated),
		slog.Int64("latency_ms", record.Latency.Milliseconds()),
	)

	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.usage.Record(recordCtx, record); err != nil {
		s.logger.ErrorContext(ctx, "store usage record", slog.String("request_id", record.Call.RequestID), slog.Any("err", err))
	}
}

// noMetrics is used when no Metrics were given.
type noMetrics struct{}

// ObserveCall does nothing.
func (noMetrics) ObserveCall(domain.UsageRecord) {}

// ObserveFallback does nothing.
func (noMetrics) ObserveFallback(string) {}

// ObserveRateLimited does nothing.
func (noMetrics) ObserveRateLimited(domain.ModelKind) {}

// ObserveRedactions does nothing.
func (noMetrics) ObserveRedactions(domain.ModelKind, int) {}

// ObserveEmbeddingCache does nothing.
func (noMetrics) ObserveEmbeddingCache(int, int) {}

// ObserveOverBudget does nothing.
func (noMetrics) ObserveOverBudget(domain.ModelKind, string) {}
