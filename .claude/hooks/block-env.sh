#!/usr/bin/env bash
# PreToolUse hook for Bash: refuse any shell command that names the .env file, which holds
# real API keys. .env.example (dev defaults) stays allowed. Make targets still load .env
# themselves; only commands that mention it directly are blocked.
#
# Claude Code passes the tool call as JSON on stdin. Exit 2 blocks the call and shows the
# message on stderr to Claude.
set -euo pipefail

command=$(jq -r '.tool_input.command // empty')

# ".env" as its own word: not part of ".env.example", "foo.env" or ".envrc".
if printf '%s' "$command" | grep -Eq '(^|[^A-Za-z0-9_.-])\.env($|[^A-Za-z0-9_.-])'; then
  echo "Blocked: this command reads or writes .env, which holds real secrets. Use .env.example, or ask the user." >&2
  exit 2
fi
