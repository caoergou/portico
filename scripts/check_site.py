#!/usr/bin/env python3
"""Compare docs/ with what `make site` writes. It changes no file in the repository."""

from __future__ import annotations

import sys
import tempfile
from pathlib import Path

# gen_site reads the repository from the same first argument.
import gen_site

HELP_SOURCE = """\
differs, missing: the file and its source do not agree.
  If you edited the file itself, move the edit to its source first: the
  Markdown file in docs/, or scripts/gen_site.py. The build overwrites the file.
  Then build and commit the result:
      python3 -m pip install -r scripts/requirements-site.txt
      make site"""
HELP_EXTRA = """\
not built: the build does not write this page, and the site publishes every
  file in docs/. Delete the page, or add it to scripts/gen_site.py."""


def built_files() -> dict[str, bytes]:
    """The files of one build, made in a temporary directory, by their path in the repository."""
    with tempfile.TemporaryDirectory() as tmp:
        root = Path(tmp)
        (root / "docs").mkdir()
        gen_site.main(root)
        return {
            path.relative_to(root).as_posix(): path.read_bytes()
            for path in sorted(root.rglob("*"))
            if path.is_file()
        }


def main(repo: Path = gen_site.REPO) -> int:
    built = built_files()
    found: list[tuple[str, str]] = []
    for name, content in built.items():
        path = repo / name
        if not path.is_file():
            found.append(("missing", name))
        elif path.read_bytes() != content:
            found.append(("differs", name))
    for page in sorted((repo / "docs").rglob("*.html")):
        name = page.relative_to(repo).as_posix()
        if name not in built:
            found.append(("not built", name))
    if not found:
        print(f"check-site: OK. docs/ has the {len(built)} files that the build writes and no other HTML page.")
        return 0
    print("check-site: FAIL. docs/ is not what the build writes:")
    for reason, name in found:
        print(f"  {reason:<10}{name}")
    reasons = {reason for reason, _ in found}
    if reasons & {"differs", "missing"}:
        print(HELP_SOURCE)
    if "not built" in reasons:
        print(HELP_EXTRA)
    print("This check changed no file.")
    return 1


if __name__ == "__main__":
    sys.exit(main())
