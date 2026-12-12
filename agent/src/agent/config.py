"""Settings for the agent service, read from environment variables.

Every problem is collected and reported at once, so a misconfigured process fails at startup.
"""

import os
from dataclasses import dataclass

from agent.domain.run import Limits


class ConfigError(Exception):
    """Raised when the environment holds missing or invalid settings."""


@dataclass(frozen=True)
class Config:
    """Settings for the agent service."""

    http_host: str
    http_port: int
    # Where Prometheus scrapes the agent, host:port.
    metrics_listen: str
    # Postgres for checkpoints (schema agent_checkpoints).
    database_url: str
    # The shared secret the Core API sends; nothing else may call this service.
    service_token: str
    # Enclave's MCP server, which the agent reads and writes through.
    mcp_url: str
    # The LLM Gateway's OpenAI-format base URL and this service's gateway token.
    gateway_url: str
    gateway_token: str
    chat_model: str
    # The safety model's alias; empty turns the goal check off.
    guard_model: str
    max_answer_tokens: int
    limits: Limits


def load() -> Config:
    """Read the config and raise ConfigError listing every invalid setting at once."""
    errors: list[str] = []

    def required(key: str) -> str:
        """Return the variable key, recording an error if it is empty."""
        value = os.environ.get(key, "")
        if not value:
            errors.append(f"{key} is required")
        return value

    def integer(key: str, default: int) -> int:
        """Return key as a positive integer, recording an error and using default if invalid."""
        raw = os.environ.get(key, str(default))
        try:
            value = int(raw)
        except ValueError:
            errors.append(f"{key}: {raw!r} is not a number")
            return default
        if value < 1:
            errors.append(f"{key} must be at least 1")
            return default
        return value

    host, _, port = os.environ.get("AGENT_HTTP_LISTEN", "127.0.0.1:8060").rpartition(":")
    config = Config(
        http_host=host or "127.0.0.1",
        http_port=int(port) if port.isdigit() else 8060,
        metrics_listen=os.environ.get("AGENT_METRICS_LISTEN", "127.0.0.1:9106"),
        database_url=required("DATABASE_URL"),
        service_token=required("AGENT_SERVICE_TOKEN"),
        mcp_url=os.environ.get("AGENT_MCP_URL", "http://localhost:8070/mcp"),
        gateway_url=os.environ.get("GATEWAY_URL", "http://localhost:8090/v1"),
        gateway_token=required("AGENT_GATEWAY_TOKEN"),
        chat_model=os.environ.get("AGENT_CHAT_MODEL", "chat-fast"),
        guard_model=os.environ.get("AGENT_GUARD_MODEL", "guard-local"),
        max_answer_tokens=integer("AGENT_MAX_ANSWER_TOKENS", 2000),
        limits=Limits(
            max_steps=integer("AGENT_MAX_STEPS", 12),
            max_model_calls=integer("AGENT_MAX_MODEL_CALLS", 6),
            max_cost_microusd=integer("AGENT_MAX_COST_MICROUSD", 200_000),
        ),
    )
    if config.service_token and len(config.service_token) < 16:
        errors.append("AGENT_SERVICE_TOKEN must be at least 16 characters")
    if errors:
        raise ConfigError("; ".join(errors))
    return config
