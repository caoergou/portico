#!/usr/bin/env python3
"""Compare docs/ with what `make site` writes. It changes nothing in the repository."""

from __future__ import annotations

import sys
import tempfile
from pathlib import Path

# Python would write a cache of gen_site beside the scripts.
sys.dont_write_bytecode = True

# gen_site reads the repository from the same first argument.
import gen_site

# A page is a file with one of these endings, in capitals too.
PAGE_SUFFIXES = (".html", ".htm")

# In the order of the output.
MEANING = {
    "differs": "differs: the file is not what the build writes from its source.",
    "missing": "missing: the build writes this file, and it is not here.",
    "extra": (
        "extra: the build does not write this page, and the site publishes what is in\n"
        "  docs/. Delete the page, or add it to scripts/gen_site.py."
    ),
}
HOW_TO_BUILD = """\
  If you edited a generated file itself, move the edit to its source first:
  the Markdown file in docs/, or scripts/gen_site.py. The build overwrites the
  file. Then build and commit the result:
      python3 -m pip install -r scripts/requirements-site.txt
      make site"""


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


def compare(repo: Path, built: dict[str, bytes]) -> dict[str, list[str]]:
    found: dict[str, list[str]] = {reason: [] for reason in MEANING}
    for name, content in built.items():
        path = repo / name
        if not path.is_file():
            found["missing"].append(name)
        elif path.read_bytes() != content:
            found["differs"].append(name)
    for page in sorted((repo / "docs").rglob("*")):
        name = page.relative_to(repo).as_posix()
        if page.is_file() and page.suffix.lower() in PAGE_SUFFIXES and name not in built:
            found["extra"].append(name)
    return {reason: names for reason, names in found.items() if names}


def main(repo: Path = gen_site.REPO) -> int:
    built = built_files()
    found = compare(repo, built)
    if not found:
        print(f"check-site: OK. docs/ has the {len(built)} files that the build writes and no other HTML page.")
        return 0
    print("check-site: FAIL. docs/ is not what the build writes:\n")
    for reason, names in found.items():
        for name in names:
            print(f"  {reason:<10}{name}")
    print()
    for reason in ("differs", "missing"):
        if reason in found:
            print(MEANING[reason])
    if "differs" in found or "missing" in found:
        print(HOW_TO_BUILD + "\n")
    if "extra" in found:
        print(MEANING["extra"] + "\n")
    print("This check changed nothing in the repository.")
    return 1


if __name__ == "__main__":
    sys.exit(main())
