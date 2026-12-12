# Checkpoint của agent run: lưu giữ và dọn dẹp

Công cụ: `make agent-cleanup` (`agent/src/agent/cleanup.py`). Luồng liên quan: [74](../flows/operations.md#74-dọn-dẹp-checkpoint-của-agent). Bảng dữ liệu: [schema agent_checkpoints](../database.md#schema-agent_checkpoints).

LangGraph lưu lại một checkpoint sau mỗi bước của một run. Service chỉ đọc checkpoint mới nhất của run (để resume hoặc hiển thị trạng thái), vì vậy toàn bộ lịch sử cũ trở thành dữ liệu thừa ngay khi run ngừng thực thi. Đo đạc ở môi trường local: 28 run từng có tới 244 checkpoint; sau khi dọn dẹp chỉ còn 28.

```bash
make agent-cleanup ARGS=--dry-run            # xem trước những gì sẽ được thực hiện
make agent-cleanup                           # thời gian lưu giữ mặc định 30 ngày
make agent-cleanup ARGS="--retention-days 7"
```

- Một run ở trạng thái nhàn rỗi quá 10 phút sẽ chỉ giữ lại checkpoint mới nhất (`aprune keep_latest`). Mười phút dài hơn bất kỳ bước xử lý nào, nên một run đang chạy sẽ không bao giờ bị đụng tới.
- Một run nhàn rỗi vượt quá thời hạn lưu giữ (retention) sẽ bị xóa (`aprune delete`). Task của nó không thể resume được nữa: một task đang chờ phê duyệt mà không ai xử lý cũng sẽ hết hạn theo. Core API vẫn liệt kê task đó; nếu thử resume, hệ thống sẽ báo rằng run không còn tồn tại.

Hãy chạy lệnh này hằng ngày (qua cron hoặc scheduled ECS task). Để xóa ngay lập tức một task cụ thể (khi người dùng yêu cầu xóa dữ liệu của họ), hãy xóa thread tương ứng của nó: thread ID chính là task ID.
