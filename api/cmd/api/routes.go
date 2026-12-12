package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"

	agentapp "enclave/api/internal/agent/app"
	agentdomain "enclave/api/internal/agent/domain"
	agenttransport "enclave/api/internal/agent/transport"
	auditapp "enclave/api/internal/audit/app"
	audittransport "enclave/api/internal/audit/transport"
	chatapp "enclave/api/internal/chat/app"
	chattransport "enclave/api/internal/chat/transport"
	"enclave/api/internal/config"
	"enclave/api/internal/diagnostics"
	documentapp "enclave/api/internal/document/app"
	documenttransport "enclave/api/internal/document/transport"
	identityapp "enclave/api/internal/identity/app"
	identitytransport "enclave/api/internal/identity/transport"
	mcpaccessapp "enclave/api/internal/mcpaccess/app"
	mcpaccesstransport "enclave/api/internal/mcpaccess/transport"
	workspaceapp "enclave/api/internal/workspace/app"
	workspacetransport "enclave/api/internal/workspace/transport"
	"enclave/internal/platform/httpserver"
	"enclave/internal/platform/telemetry"
	"enclave/web"
)

// services are the dependencies the HTTP layer exposes, built once in run().
type services struct {
	audit     *auditapp.Service
	identity  *identityapp.Service
	workspace *workspaceapp.Service
	document  *documentapp.Service
	chat      *chatapp.Service
	mcpaccess *mcpaccessapp.Service
	agent     *agentapp.Service
	rag       diagnostics.RAGPinger
}

// routes is the single place to see every endpoint the Core API exposes.
func routes(cfg config.Config, logger *slog.Logger, svc services, registry prometheus.Registerer) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", diagnostics.Health)
	if cfg.EnableDebugRoutes {
		mux.Handle("GET /v1/debug/rag-ping", diagnostics.RAGPing(logger, svc.rag))
	}

	identity := identitytransport.NewHandler(svc.identity, logger, cfg.SecureCookies)
	identity.RegisterRoutes(mux)
	workspacetransport.NewHandler(svc.workspace, logger).RegisterRoutes(mux, identity.RequireAuth)
	documenttransport.NewHandler(svc.document, logger).RegisterRoutes(mux, identity.RequireAuth)
	chattransport.NewHandler(svc.chat, logger).RegisterRoutes(mux, identity.RequireAuth)
	mcpaccesstransport.NewHandler(svc.mcpaccess, logger).RegisterRoutes(mux, identity.RequireAuth)
	agenttransport.NewHandler(svc.agent, logger).RegisterRoutes(mux, identity.RequireAuth)
	audittransport.NewHandler(svc.audit, logger).RegisterRoutes(mux, identity.RequireAuth)

	// Unknown /v1 paths get a JSON 404 instead of falling through to the web UI.
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		httpserver.WriteError(w, r, http.StatusNotFound, "not_found", "not found")
	})
	// Not "GET /": it would conflict with "/v1/" under Go 1.22 pattern rules.
	// web.Handler rejects methods other than GET and HEAD itself.
	mux.Handle("/", web.Handler(origin(cfg.ObjectStore.PublicEndpoint)))

	// Outermost first: every request gets an ID, a trace span, is logged, and panics become
	// logged 500s. Tracing sits inside RequestID (which copies the request) and metrics next to
	// the mux, so both see the route pattern the mux matched.
	return httpserver.Chain(mux,
		// First, so logs, traces and the failed-login limits see the client behind a proxy.
		httpserver.TrustedProxies(cfg.TrustedProxies),
		httpserver.RequestID,
		telemetry.HTTPTracing,
		httpserver.AccessLog(logger),
		httpserver.Recover(logger),
		telemetry.HTTPMetrics(registry),
	)
}

// origin returns scheme://host of endpoint: the web UI may send presigned uploads there.
func origin(endpoint string) string {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// newAgent builds the agent context and connects it to MCP access in both directions: the agent
// mints task tokens there, and the MCP save_draft endpoint executes approved drafts here.
func newAgent(mcp *mcpaccessapp.Service, workspaces agentapp.Memberships, documents agentapp.Documents, runner agentapp.Runner, repo agentapp.Repository) *agentapp.Service {
	agent := agentapp.NewService(workspaces, mcp, documents, runner, repo)
	mcp.SetDrafts(draftsAdapter{agent: agent})
	return agent
}

// draftsAdapter lets the mcpaccess context call the agent context without importing it.
type draftsAdapter struct {
	agent *agentapp.Service
}

// ExecuteApprovedDraft converts the MCP call into the agent's input.
func (a draftsAdapter) ExecuteApprovedDraft(ctx context.Context, in mcpaccessapp.DraftInput) (uuid.UUID, bool, error) {
	return a.agent.ExecuteApprovedDraft(ctx, agentapp.ExecuteDraftInput{
		UserID:      in.UserID,
		WorkspaceID: in.WorkspaceID,
		TaskID:      in.TaskID,
		ActionID:    in.ActionID,
		Args:        agentdomain.DraftArgs{Title: in.Title, Content: in.Content},
	})
}
