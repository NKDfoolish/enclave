# Chạy CI ở môi trường local (actionlint và act)

Workflow [`.github/workflows/ci.yml`](../../../.github/workflows/ci.yml) chạy trên mỗi lần push vào `main` và mỗi pull request. Có hai công cụ giúp kiểm tra nó trước khi push bất cứ thứ gì lên.

## Các job

| Job | Kiểm tra gì | Services |
|---|---|---|
| `proto` | `buf lint`, đảm bảo gRPC code sinh ra đã được commit và là mới nhất | — |
| `doc-comments` | mọi hàm Go và hàm Python đều có doc comment (`scripts/doccheck`, `scripts/pydoccheck.py`) | — |
| `go` | golangci-lint, `sqlc diff`, chạy migrations trên database trống, `go test -race ./...` | Postgres, Redis, RustFS |
| `rag` | ruff, `pytest` bao gồm các integration test với Postgres, Redis và Qdrant | Postgres, Redis, Qdrant |
| `python` | ruff và `pytest` cho `agent` và `inference` (matrix gồm 2 mục) | — |
| `smoke` | build API và gateway, khởi động chúng cùng RAG server, kiểm tra chúng phản hồi bình thường | Postgres, Redis, RustFS |

## 1. Kiểm tra tĩnh: actionlint

```bash
make ci-lint
```

[actionlint](https://github.com/rhysd/actionlint) thực hiện kiểm tra kiểu (type-check) cho workflow: phát hiện key không hợp lệ, `needs` bị sai, các biểu thức như `${{ matrix.pakage }}` không trỏ tới đâu, và — khi có cài `shellcheck` — kiểm tra cả đoạn shell trong mọi bước `run:`. Công cụ này chạy trong một giây và không cần Docker.

## 2. Chạy từng job: act

```bash
make ci-local JOB=go            # hoặc rag, python, proto, doc-comments, smoke
```

[act](https://github.com/nektos/act) đọc workflow và chạy từng job bên trong một Docker container mô phỏng `ubuntu-latest` của GitHub (`catthehacker/ubuntu:act-latest`, nặng khoảng 1.5 GB ở lần chạy đầu tiên), cùng với các service container đi kèm của job đó. Script `scripts/ci-local.sh` bọc công cụ này với các giá trị mặc định an toàn:

- **Không lộ secret local.** Mặc định act nạp file `.env` của repo vào mọi job, mà file đó chứa các API key thật. Script truyền vào các file env, secret và variable rỗng. Tuyệt đối không chạy trực tiếp lệnh `act` trần trong repo này.
- **Mỗi lần chạy một job.** Phần `needs:` được gỡ bỏ, vì nếu giữ nguyên thì act sẽ khởi chạy song song các job phụ thuộc và service container của chúng sẽ tranh chấp cổng 5432, 6379 và 9000.
- **Một file pull-request event**: `buf-action` đọc tên repository từ event payload.
- **Colima**: thêm `--container-daemon-socket -`, vì đường dẫn socket trên máy host không tồn tại bên trong VM của Colima (lỗi: `mkdir .../docker.sock: operation not supported`).
- **Qdrant**: act áp dụng `defaults.run.working-directory` của job lên cả các service container, khiến image Qdrant không tìm thấy `./entrypoint.sh`; script đã bổ sung `--workdir /qdrant`.

Các job có dùng service sẽ publish trùng các cổng với `make up`: hãy dừng stack local trước (`make down`; các data volume vẫn được giữ nguyên), và nếu một dự án khác đang chiếm cổng 6379, hãy đặt `CI_LOCAL_REDIS_PORT=6391`.

## Những điều act không thể cho bạn biết

- Khác biệt giữa các runner: image của act thiếu một số công cụ có sẵn trên image của GitHub (ví dụ AWS CLI — đó là lý do job smoke tạo bucket bằng boto3) và chạy kiến trúc arm64 trên máy Apple silicon.
- Cache, artifact, quyền hạn của `GITHUB_TOKEN`, branch protection và required checks.
- Mạng chập chờn: một lỗi timeout khi tải schema hoặc package trong act không phải lỗi workflow; hãy chạy lại trước khi sửa đổi gì.

Lần chạy đầy đủ gần nhất ở local (2026-12-07, act 0.2.99, Colima): cả sáu job đều pass.
