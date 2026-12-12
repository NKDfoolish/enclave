"""The Postgres checkpointer: LangGraph saves each run's state there after every step.

Its tables live in their own schema, agent_checkpoints (created by migration 00008), and are
created and upgraded by the library's own setup(), not by goose: their layout belongs to
langgraph-checkpoint-postgres and changes with it. Nothing else reads them.
"""

from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

from langgraph.checkpoint.postgres.aio import AsyncPostgresSaver
from psycopg.rows import dict_row
from psycopg_pool import AsyncConnectionPool

SCHEMA = "agent_checkpoints"


@asynccontextmanager
async def open_checkpointer(database_url: str) -> AsyncIterator[AsyncPostgresSaver]:
    """Open a connection pool, create or upgrade the checkpoint tables, and yield the saver."""
    pool = AsyncConnectionPool(
        database_url,
        min_size=1,
        max_size=5,
        open=False,
        # What AsyncPostgresSaver requires: autocommit, dict rows, and no server-side prepared
        # statements (they break behind PgBouncer-style poolers). search_path puts its tables
        # in their own schema.
        kwargs={
            "autocommit": True,
            "prepare_threshold": None,
            "row_factory": dict_row,
            "options": f"-c search_path={SCHEMA}",
        },
    )
    async with pool:
        saver = AsyncPostgresSaver(pool)
        await saver.setup()
        yield saver
