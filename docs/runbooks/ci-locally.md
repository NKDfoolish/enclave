# Run CI locally (actionlint and act)

The workflow [`.github/workflows/ci.yml`](../../.github/workflows/ci.yml) runs on every push to
`main` and every pull request. Two tools check it before anything is pushed.

## Jobs

| Job | What it checks | Services |
|---|---|---|
| `proto` | `buf lint`, generated gRPC code is committed and current | — |
| `doc-comments` | every Go function and Python function has its doc comment (`scripts/doccheck`, `scripts/pydoccheck.py`) | — |
| `go` | golangci-lint, `sqlc diff`, migrations on an empty database, `go test -race ./...` | Postgres, Redis, RustFS |
| `rag` | ruff, `pytest` including the Postgres, Redis and Qdrant integration tests | Postgres, Redis, Qdrant |
| `python` | ruff and `pytest` for `agent` and `inference` (a matrix of two) | — |
| `smoke` | builds the API and gateway, starts them with the RAG server, checks they answer | Postgres, Redis, RustFS |

## 1. Static check: actionlint

```bash
make ci-lint
```

[actionlint](https://github.com/rhysd/actionlint) type-checks the workflow: unknown keys, wrong
`needs`, expressions like `${{ matrix.pakage }}` that name nothing, and — when `shellcheck` is
installed — the shell in every `run:`. It runs in a second and needs no Docker.

## 2. Run a job: act

```bash
make ci-local JOB=go            # or rag, python, proto, doc-comments, smoke
```

[act](https://github.com/nektos/act) reads the workflow and runs each job in a Docker container
that imitates GitHub's `ubuntu-latest` (`catthehacker/ubuntu:act-latest`, about 1.5 GB on first
use), with the job's service containers next to it. `scripts/ci-local.sh` wraps it with safe
defaults:

- **No local secrets.** act loads the repository's `.env` into every job by default, and that
  file holds real API keys. The script passes empty env, secret and variable files. Never run
  plain `act` in this repository.
- **One job at a time.** `needs:` is removed, because act would start the needed jobs in
  parallel and their services would fight over ports 5432, 6379 and 9000.
- **A pull-request event file**: `buf-action` reads the repository from the event payload.
- **Colima**: `--container-daemon-socket -`, since the host's socket path does not exist inside
  Colima's VM (error: `mkdir .../docker.sock: operation not supported`).
- **Qdrant**: act applies the job's `defaults.run.working-directory` to service containers too,
  so the Qdrant image cannot find `./entrypoint.sh`; the script adds `--workdir /qdrant`.

Jobs with services publish the same ports as `make up`: stop the local stack first
(`make down`; data volumes are kept), and if another project holds 6379, set
`CI_LOCAL_REDIS_PORT=6391`.

## What act cannot tell you

- Runner differences: the act image lacks tools GitHub's image has (the AWS CLI, for one — the
  smoke job creates its bucket with boto3 for that reason) and runs arm64 on Apple silicon.
- Caches, artifacts, `GITHUB_TOKEN` permissions, branch protection and required checks.
- Network flakiness: a timeout fetching a schema or a package in act is not a workflow bug;
  run again before changing anything.

Last full local run (2026-12-07, act 0.2.99, Colima): all six jobs passed.
