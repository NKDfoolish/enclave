"""Report every Python function, method and class that has no docstring.

The repo rule (docs/conventions.md) is that every function, public or private, starts with a
short docstring saying what it does. ruff's pydocstyle rules only check public names, so this
small script covers the rest. ``__init__`` is exempt: its arguments are described in the class
docstring (Google style). Generated code (any ``gen`` directory) and tests are skipped.

Usage: python3 scripts/pydoccheck.py [dir ...]   (default: .)
"""

import ast
import sys
from pathlib import Path

SKIPPED_DIRS = {"gen", ".venv", "__pycache__", "tests"}


def python_files(root: Path) -> list[Path]:
    """Return the hand-written Python files under root."""
    return [
        path
        for path in sorted(root.rglob("*.py"))
        if not SKIPPED_DIRS.intersection(path.parts) and not path.name.startswith("test_")
    ]


def undocumented(path: Path) -> list[str]:
    """Return "file:line: name" for each function or class in path without a docstring."""
    tree = ast.parse(path.read_text(), filename=str(path))
    missing = []
    for node in ast.walk(tree):
        if not isinstance(node, ast.FunctionDef | ast.AsyncFunctionDef | ast.ClassDef):
            continue
        if node.name == "__init__":
            continue
        if ast.get_docstring(node) is None:
            missing.append(f"{path}:{node.lineno}: {node.name}")
    return missing


def main() -> int:
    """Check every directory given on the command line and return the exit status."""
    roots = [Path(arg) for arg in sys.argv[1:]] or [Path()]
    missing = [line for root in roots for path in python_files(root) for line in undocumented(path)]
    for line in missing:
        print(line)
    if missing:
        print(f"pydoccheck: {len(missing)} definitions without a docstring", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
