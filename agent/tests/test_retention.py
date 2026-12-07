from datetime import UTC, datetime, timedelta

from agent.domain.retention import ThreadActivity, cleanup_plan

NOW = datetime(2026, 12, 7, 12, 0, tzinfo=UTC)
RETENTION = timedelta(days=30)


def thread(thread_id: str, idle: timedelta, checkpoints: int = 5) -> ThreadActivity:
    return ThreadActivity(thread_id, NOW - idle, checkpoints)


def test_old_threads_are_deleted_and_idle_ones_compacted():
    plan = cleanup_plan(
        [
            thread("expired", timedelta(days=31)),
            thread("idle", timedelta(hours=2)),
            thread("running", timedelta(minutes=1)),
            thread("already-compact", timedelta(days=3), checkpoints=1),
        ],
        NOW,
        RETENTION,
    )

    assert plan.delete == ["expired"]
    assert plan.compact == ["idle"]


def test_a_thread_just_inside_retention_is_kept():
    plan = cleanup_plan([thread("t", timedelta(days=30))], NOW, RETENTION)

    assert plan.delete == []
