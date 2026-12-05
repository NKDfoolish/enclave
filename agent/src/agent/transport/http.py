"""The internal HTTP API the Core API calls (api/internal/agent/infra/runner.go).

    POST /runs                      start {task_id, workspace_id, goal, mcp_token} -> 202 | 409
    GET  /runs/{task_id}            the run -> 200 | 404 (never started)
    POST /runs/{task_id}/resume     {mcp_token, decision?} -> 202 | 409
    POST /runs/{task_id}/cancel     -> 202
    GET  /healthz

Every route but /healthz needs the service token. The service listens on localhost (or a private
network) only: browsers and MCP clients never reach it, the Core API does on their behalf after
checking who they are.
"""

import hmac
from uuid import UUID

from fastapi import APIRouter, Depends, FastAPI, Header, HTTPException
from pydantic import BaseModel, Field

from agent.app.runs import RunConflictError, Runs


class StartBody(BaseModel):
    """A request to start a run."""

    task_id: UUID
    workspace_id: UUID
    goal: str = Field(min_length=1, max_length=2000)
    mcp_token: str = Field(min_length=1)


class DraftArgsBody(BaseModel):
    """The save_draft inputs the owner approved."""

    title: str
    content: str


class DecisionBody(BaseModel):
    """The owner's decision on the pending action."""

    action_id: str
    approved: bool
    args: DraftArgsBody
    args_hash: str


class ResumeBody(BaseModel):
    """A request to resume a run, with a decision if it waits for one."""

    mcp_token: str = Field(min_length=1)
    decision: DecisionBody | None = None


def create_app(runs: Runs, service_token: str) -> FastAPI:
    """Build the HTTP app around runs, guarded by service_token."""
    app = FastAPI(title="Enclave agent", docs_url=None, redoc_url=None, openapi_url=None)
    expected = f"Bearer {service_token}".encode()

    def authorize(authorization: str = Header(default="")) -> None:
        """Reject a request without the service token (constant-time comparison)."""
        if not hmac.compare_digest(authorization.encode(), expected):
            raise HTTPException(status_code=401, detail="invalid service token")

    router = APIRouter(dependencies=[Depends(authorize)])

    @router.post("/runs", status_code=202)
    async def start(body: StartBody, x_request_id: str = Header(default="")) -> None:
        """Start a run in the background."""
        try:
            await runs.start(
                str(body.task_id), str(body.workspace_id), body.goal, body.mcp_token, x_request_id
            )
        except RunConflictError as exc:
            raise HTTPException(status_code=409, detail=str(exc)) from exc

    @router.get("/runs/{task_id}")
    async def view(task_id: UUID) -> dict:
        """Return the run's status, progress, pending action and usage."""
        run = await runs.view(str(task_id))
        if run is None:
            raise HTTPException(status_code=404, detail="no run for this task")
        return run

    @router.post("/runs/{task_id}/resume", status_code=202)
    async def resume(
        task_id: UUID, body: ResumeBody, x_request_id: str = Header(default="")
    ) -> None:
        """Resume a run with the owner's decision or after an interruption."""
        decision = body.decision.model_dump() if body.decision else None
        try:
            await runs.resume(str(task_id), body.mcp_token, decision, x_request_id)
        except RunConflictError as exc:
            raise HTTPException(status_code=409, detail=str(exc)) from exc

    @router.post("/runs/{task_id}/cancel", status_code=202)
    async def cancel(task_id: UUID) -> None:
        """Stop a run."""
        await runs.cancel(str(task_id))

    @app.get("/healthz")
    async def healthz() -> dict:
        """Report that the process is up."""
        return {"status": "ok"}

    app.include_router(router)
    return app
