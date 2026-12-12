# Runbooks

Quy trình từng bước cho người vận hành (operator): cần kiểm tra gì, chạy lệnh gì, và làm sao biết đã xử lý thành công. Các cảnh báo (alert) trong [observability/alerts.yaml](../../../observability/alerts.yaml) đều trỏ về đây.

| Runbook | Khi nào dùng |
|---|---|
| [dead-jobs.md](dead-jobs.md) | Khi cảnh báo `OutboxJobsDead` hoặc `IngestDeadLetters` kích hoạt: tác vụ đã hết số lần retry |
| [backup-restore.md](backup-restore.md) | Khi thực hiện backup, kiểm tra bản backup (restore drill), hoặc khôi phục sau khi mất dữ liệu |
| [agent-checkpoints.md](agent-checkpoints.md) | Khi trạng thái các agent run phình to, hoặc cần xóa hẳn dữ liệu của một task |
| [ci-locally.md](ci-locally.md) | Trước khi push thay đổi đối với CI workflow: `make ci-lint`, `make ci-local JOB=...` |
