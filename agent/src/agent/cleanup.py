"""Clean up run checkpoints: `make agent-cleanup` (ARGS="--retention-days 30 --dry-run").

Runs as a one-off command (cron, a scheduled task) next to the agent service. Deleting a thread
means its task can no longer be resumed; the retention period says how long an untouched run,
one waiting for approval included, stays resumable.
"""

import argparse
import asyncio
import logging
import os
from datetime import UTC, datetime, timedelta

from agent.domain.retention import ThreadActivity, cleanup_plan
from agent.infra.checkpoints import open_checkpointer

log = logging.getLogger("agent.cleanup")

# checkpoint_ns '' is the top-level graph; subgraphs would have their own namespaces.
_THREADS_SQL = """
SELECT thread_id,
       max((checkpoint->>'ts')::timestamptz) AS last_checkpoint_at,
       count(*) AS checkpoints
FROM checkpoints
WHERE checkpoint_ns = ''
GROUP BY thread_id
"""


async def clean(database_url: str, retention: timedelta, dry_run: bool) -> None:
    """Delete threads idle longer than retention and compact the other idle ones."""
    async with open_checkpointer(database_url) as saver:
        async with saver.conn.connection() as conn, conn.cursor() as cur:
            await cur.execute(_THREADS_SQL)
            threads = [
                ThreadActivity(row["thread_id"], row["last_checkpoint_at"], row["checkpoints"])
                for row in await cur.fetchall()
            ]
        plan = cleanup_plan(threads, datetime.now(UTC), retention)
        dropped = sum(t.checkpoints for t in threads if t.thread_id in plan.delete)
        dropped += sum(t.checkpoints - 1 for t in threads if t.thread_id in plan.compact)
        log.info(
            "%d threads: delete %d, compact %d, %d checkpoints to drop%s",
            len(threads),
            len(plan.delete),
            len(plan.compact),
            dropped,
            " (dry run)" if dry_run else "",
        )
        if dry_run:
            return
        await saver.aprune(plan.delete, strategy="delete")
        await saver.aprune(plan.compact, strategy="keep_latest")
        log.info("done")


def main() -> None:
    """Parse the arguments and clean up."""
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--retention-days", type=int, default=30)
    parser.add_argument("--dry-run", action="store_true")
    args = parser.parse_args()
    if args.retention_days < 1:
        parser.error("--retention-days must be at least 1")
    logging.basicConfig(level=logging.INFO, format="%(message)s")
    asyncio.run(
        clean(os.environ["DATABASE_URL"], timedelta(days=args.retention_days), args.dry_run)
    )


if __name__ == "__main__":
    main()
