# Runbooks

Step-by-step procedures for an operator: what to check, what to run, how to know it worked.
Alerts in [observability/alerts.yaml](../../observability/alerts.yaml) link here.

| Runbook | When |
|---|---|
| [dead-jobs.md](dead-jobs.md) | `OutboxJobsDead` or `IngestDeadLetters` fires: work ran out of retries |
| [backup-restore.md](backup-restore.md) | Taking a backup, testing it (the drill), restoring after data loss |
| [agent-checkpoints.md](agent-checkpoints.md) | Agent run state grows, or a task must be forgotten |
| [ci-locally.md](ci-locally.md) | Before pushing a change to the CI workflow: `make ci-lint`, `make ci-local JOB=...` |
