# Agent run checkpoints: retention and cleanup

Tool: `make agent-cleanup` (`agent/src/agent/cleanup.py`). Flow:
[74](../flows/operations.md#74-agent-checkpoint-cleanup). Table:
[schema agent_checkpoints](../database.md#schema-agent_checkpoints).

LangGraph saves a checkpoint after every step of a run. The service only reads a run's latest
checkpoint (to resume it or show its state), so the history is dead weight once the run stops
executing. Measured locally: 28 runs had 244 checkpoints; after cleanup, 28.

```bash
make agent-cleanup ARGS=--dry-run            # what it would do
make agent-cleanup                           # retention 30 days
make agent-cleanup ARGS="--retention-days 7"
```

- A run idle more than 10 minutes keeps only its latest checkpoint (`aprune keep_latest`).
  Ten minutes is longer than any step, so a run that is executing is never touched.
- A run idle longer than the retention is deleted (`aprune delete`). Its task can no longer be
  resumed: an untouched task waiting for approval expires with it. The Core API still lists the
  task; resuming it reports that the run is gone.

Run it daily (cron, a scheduled ECS task). To forget one task at once (a user asks for their
data to be deleted), delete its thread: the thread ID is the task ID.
