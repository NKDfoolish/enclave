# Backup, diễn tập khôi phục (restore drill) và phục hồi dữ liệu

Công cụ: `make backup`, `make restore-drill` (`scripts/backup.sh`, `scripts/restore-drill.sh`). Luồng liên quan: [73](../flows/operations.md#73-diễn-tập-backup-và-restore). Tìm hiểu sâu: [postgres.md](../../learnings/infrastructure/postgres.md).

## Những gì được backup, và tại sao chỉ từng đó

| Kho lưu trữ | Có backup không | Lý do |
|---|---|---|
| Postgres | có, `pg_dump --format=custom` | là source of truth: users, documents, conversations, usage, audit |
| object storage (các file gốc) | có, `aws s3 sync` | không thể tái tạo lại được |
| Qdrant | không | là dữ liệu dẫn xuất (derived): `make rag-reindex` sẽ dựng lại từ Postgres và các file gốc |
| Redis | không | rate limit và cache tự dựng lại; các session bị thu hồi sẽ hết hạn trong vòng refresh TTL; ingest stream sẽ được đổ lại ở lần đồng bộ tiếp theo |

Backup dữ liệu dẫn xuất vừa tốn dung lượng vừa tạo ra một bản sao thứ hai có nguy cơ lệch với dữ liệu gốc.

## Tạo bản backup

```bash
make backup                      # → backups/<UTC time>/{postgres.dump, objects/, MANIFEST.sha256}
```

`pg_dump` đọc một snapshot nhất quán trong khi API vẫn tiếp tục hoạt động. Các file được sao chép sau khi dump xong, nên mọi tài liệu có trạng thái ready trong bản dump đều có sẵn file tương ứng. Thư mục `backups/` đã được git-ignore vì chứa dữ liệu thật; ở môi trường production, bản backup cần được đưa sang tài khoản hoặc region khác và mã hóa.

## Kiểm thử bản backup: restore drill

```bash
make restore-drill               # tạo backup mới, sau đó restore và kiểm tra
make restore-drill ARGS=backups/20261207T011309Z   # kiểm tra một bản backup có sẵn
```

Bài diễn tập sẽ kiểm tra manifest (đảm bảo không có file nào bị thay đổi trong kho lưu trữ), khôi phục dữ liệu vào một database tạm `enclave_restore_drill`, đối chiếu phiên bản schema và số lượng dòng với database đang chạy, kiểm tra xem file của mọi tài liệu ở trạng thái ready có nằm trong bản backup hay không, in ra thời gian khôi phục, rồi xóa database tạm đó. Database đang chạy chỉ bị đọc (read-only). Đo đạc ở môi trường local: 125 tài liệu, bản backup nặng 1.4 MB, database khôi phục trong khoảng 1 giây.

Hãy chạy bài diễn tập này theo lịch định kỳ. Một bản backup chưa từng có ai khôi phục thử thì chưa thể chắc chắn là dùng được.

## Phục hồi sau sự cố mất dữ liệu (local)

1. Dừng các service có ghi dữ liệu: không cần chạy `make down`; chỉ cần dừng `run-api`, gateway, RAG worker và agent.
2. Khôi phục database (thao tác này **thay thế hoàn toàn** database hiện tại):

   ```bash
   docker compose exec -T postgres dropdb -U enclave enclave
   docker compose exec -T postgres createdb -U enclave enclave
   docker compose exec -T postgres pg_restore -U enclave -d enclave --no-owner < backups/<time>/postgres.dump
   ```

3. Khôi phục các file gốc: `aws --endpoint-url http://localhost:9000 s3 sync backups/<time>/objects s3://enclave-documents`.
4. Dựng lại search index: khởi động lại các service, sau đó chạy `make rag-reindex`.
5. Người dùng chỉ cần đăng nhập lại nếu Redis cũng bị mất (danh sách revocation đã mất, còn session thì không).

Dữ liệu bị mất: toàn bộ những gì được ghi sau thời điểm backup (**RPO** chính là khoảng thời gian giữa hai lần backup). Ở môi trường production, khoảng mất mát này được thu hẹp nhờ continuous archiving (WAL shipping, point-in-time recovery, ví dụ RDS automated backups) thay vì chỉ dump hằng đêm.
