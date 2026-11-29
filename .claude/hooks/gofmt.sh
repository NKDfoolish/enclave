#!/usr/bin/env bash
# PostToolUse hook for Edit|Write: run gofmt on the Go file Claude just changed, so the code
# is always formatted the way CI's linter expects. Other files are left alone.
set -euo pipefail

file=$(jq -r '.tool_input.file_path // empty')

case "$file" in
  *.go) gofmt -w "$file" ;;
esac
