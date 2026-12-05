"""Actions the agent may take that change something, and the policy that guards them.

Reading (search, get_document) needs no approval: the MCP token already limits it to what the
task's owner may read. An action that writes is proposed, shown to the owner, and runs only
with the exact inputs they approved. The Core API checks that again before executing, so this
policy is a first line, not the only one.
"""

import hashlib
from dataclasses import dataclass

ACTION_SAVE_DRAFT = "save_draft"

# The code policy: which actions need a human decision. Not configurable on purpose, so a
# prompt or a setting cannot switch approval off.
_APPROVAL_REQUIRED = {ACTION_SAVE_DRAFT: True}


@dataclass(frozen=True)
class DraftArgs:
    """The inputs of save_draft: the document title and its markdown text."""

    title: str
    content: str


def requires_approval(action: str) -> bool:
    """Report whether action needs the owner's approval; unknown actions always do."""
    return _APPROVAL_REQUIRED.get(action, True)


def args_hash(action: str, args: DraftArgs) -> str:
    """Return the hex SHA-256 an approval binds to.

    Must equal domain.ArgsHash in api/internal/agent/domain (both tests pin the same value):
    the fields joined with NUL bytes, which cannot appear in them.
    """
    joined = f"{action}\x00{args.title}\x00{args.content}".encode()
    return hashlib.sha256(joined).hexdigest()
