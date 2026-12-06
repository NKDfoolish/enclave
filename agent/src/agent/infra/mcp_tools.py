"""The agent's documents, through Enclave's MCP server (Part 6) with the task's token.

The agent is an MCP client like any other: it holds no database access and no service
credentials for documents. The token the Core API minted for the task lets it see exactly what
the task's owner may see now, and save_draft only works for the action the owner approved.

Each call opens a short MCP session (the server is stateless), so a token sent on resume is
used from the next call on.
"""

import httpx2
from mcp import Client
from mcp.client.streamable_http import streamable_http_client
from mcp_types import Implementation
from opentelemetry import propagate

from agent.domain.actions import DraftArgs
from agent.domain.run import RateLimitedError, RunFailedError, TransientError

_CLIENT_INFO = Implementation(name="enclave-agent", version="0.7.0")


class McpTools:
    """Implements app.graph.DocumentTools with MCP tool calls to the server at url."""

    def __init__(self, url: str, token: str, timeout_seconds: float = 60):
        self._url = url
        self._token = token
        self._timeout = timeout_seconds

    async def search(self, query: str, limit: int) -> list[dict]:
        """Return passages relevant to query, best first."""
        result = await self._call("search_documents", {"query": query, "limit": limit})
        return result.get("passages") or []

    async def read(self, document_id: str, max_chars: int) -> dict:
        """Return a document's text as sections."""
        return await self._call(
            "get_document", {"document_id": document_id, "max_chars": max_chars}
        )

    async def save_draft(self, task_id: str, action_id: str, args: DraftArgs) -> str:
        """Save the approved draft and return its document ID."""
        result = await self._call(
            "save_draft",
            {
                "task_id": task_id,
                "action_id": action_id,
                "title": args.title,
                "content": args.content,
            },
        )
        return result["document_id"]

    async def _call(self, tool: str, arguments: dict) -> dict:
        """Call one tool and return its structured result.

        Raises RunFailedError when access is gone (401/403) or the tool refuses the call,
        RateLimitedError when the workspace hit the rate limit, and TransientError when the
        server or something behind it is unreachable.
        """
        statuses: list[int] = []

        async def record_status(response: httpx2.Response) -> None:
            """Remember each HTTP status: the MCP client reports a 401 only as a generic error."""
            statuses.append(response.status_code)

        http = httpx2.AsyncClient(
            headers={"Authorization": f"Bearer {self._token}"},
            timeout=self._timeout,
            event_hooks={"request": [_send_trace], "response": [record_status]},
        )
        try:
            async with (
                http,
                Client(
                    streamable_http_client(self._url, http_client=http),
                    mode="legacy",
                    client_info=_CLIENT_INFO,
                ) as client,
            ):
                result = await client.call_tool(tool, arguments)
        except Exception as exc:
            if any(status in (401, 403) for status in statuses):
                raise RunFailedError("access to the workspace was revoked or expired") from exc
            raise TransientError(f"the MCP server is unavailable ({tool})") from exc

        if result.is_error:
            message = " ".join(getattr(c, "text", "") for c in result.content).strip()
            # The MCP server passes the Core API's message on as the tool's text; these words
            # are how the Core API words a pause (api/internal/mcpaccess/domain).
            if "rate limit" in message:
                raise RateLimitedError(f"{tool}: {message}")
            if "unavailable" in message:
                raise TransientError(f"{tool}: {message}")
            raise RunFailedError(f"{tool}: {message or 'the tool refused the call'}")
        return result.structured_content or {}


async def _send_trace(request: httpx2.Request) -> None:
    """Add the current trace's traceparent, so the MCP server continues the run's trace.

    Done by hand: the OpenTelemetry httpx instrumentation does not patch httpx2.
    """
    propagate.inject(request.headers)
