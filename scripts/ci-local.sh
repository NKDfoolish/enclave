#!/usr/bin/env bash
# Run one job of .github/workflows/ci.yml on this machine with act (`make ci-local JOB=go`).
# Runbook: docs/runbooks/ci-locally.md.
#
# Safe by default: act loads the repository's .env file into every job unless told otherwise,
# and that file holds real API keys, so this passes empty env, secret and variable files. It
# also works around three local-only differences from GitHub's runners (see the runbook):
#   - Colima: the Docker socket path on the host does not exist inside the VM;
#   - act applies a job's default working directory to its service containers, which breaks
#     the Qdrant image's ./entrypoint.sh;
#   - `needs:` would start the needed jobs in parallel, and their service ports collide.
set -euo pipefail

job="${1:?usage: scripts/ci-local.sh JOB (proto, doc-comments, go, rag, python, smoke)}"
cd "$(dirname "$0")/.."
ACT="${ACT:-go run github.com/nektos/act@v0.2.99}"
IMAGE="${CI_LOCAL_IMAGE:-catthehacker/ubuntu:act-latest}"
# Another project may already hold 6379 on this machine; GitHub's runners do not care.
REDIS_PORT="${CI_LOCAL_REDIS_PORT:-6379}"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
: > "$work/empty"

sed -e "s/- 6379:6379/- ${REDIS_PORT}:6379/" \
  -e "s#localhost:6379#localhost:${REDIS_PORT}#" \
  -e "s#^          --health-cmd \"bash -c ':> /dev/tcp/127.0.0.1/6333'\"#          --workdir /qdrant\n&#" \
  -e '/^    needs: /d' \
  .github/workflows/ci.yml > "$work/ci.yml"

# A pull_request payload: some actions (buf-action) read the repository from it.
cat > "$work/event.json" <<JSON
{"action": "opened", "number": 1,
 "repository": {"name": "enclave", "full_name": "local/enclave",
                "clone_url": "https://github.com/local/enclave.git", "default_branch": "main",
                "owner": {"login": "local"}},
 "pull_request": {"number": 1, "head": {"ref": "local", "repo": {"full_name": "local/enclave"}},
                  "base": {"ref": "main", "repo": {"full_name": "local/enclave"}}}}
JSON

# --container-daemon-socket -: do not mount the host's Docker socket into the job (Colima's
# host path does not exist in its VM, and no job here needs Docker).
$ACT pull_request -j "$job" -W "$work/ci.yml" -e "$work/event.json" \
  -P "ubuntu-latest=${IMAGE}" --container-daemon-socket - --rm \
  --env-file "$work/empty" --secret-file "$work/empty" --var-file "$work/empty"
