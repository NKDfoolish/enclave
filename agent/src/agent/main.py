"""Entry point of the agent service: wires the checkpointer, gateway, MCP tools and HTTP API.

Run with `make run-agent`. Like cmd/ in the Go services, this is the only place that builds
concrete classes.
"""

import asyncio
import logging

import uvicorn

from agent import config as agent_config
from agent.app.graph import build_graph
from agent.app.runs import Runs
from agent.infra.checkpoints import open_checkpointer
from agent.infra.gateway import Gateway
from agent.infra.mcp_tools import McpTools
from agent.transport.http import create_app

logger = logging.getLogger("agent")


async def serve(config: agent_config.Config) -> None:
    """Serve the HTTP API until stopped; executing runs are cancelled and resume later."""
    gateway = Gateway(
        config.gateway_url, config.gateway_token, config.chat_model, config.max_answer_tokens
    )
    async with open_checkpointer(config.database_url) as checkpointer:
        graph = build_graph(gateway, config.limits, checkpointer)
        runs = Runs(graph, lambda token: McpTools(config.mcp_url, token), config.limits)
        app = create_app(runs, config.service_token)
        server = uvicorn.Server(
            uvicorn.Config(app, host=config.http_host, port=config.http_port, access_log=False)
        )
        logger.info("agent listening on %s:%d", config.http_host, config.http_port)
        try:
            await server.serve()
        finally:
            await runs.close()
            await gateway.close()


def main() -> None:
    """Load the config and serve."""
    logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
    asyncio.run(serve(agent_config.load()))


if __name__ == "__main__":
    main()
