#!/usr/bin/env python3
"""Tell a change of wording in the generated guide pages from any other change.

Usage: compare_guide_pages.py <base commit> <head commit> < paths

Prints one line for each page that needs Before & After screenshots (rule F13).
A page without a line changed in its prose only. What this file does not know
counts as a visual change. A non-zero exit means that nothing was compared.
"""

from __future__ import annotations

import os
import re
import subprocess
import sys
from difflib import SequenceMatcher
from html.parser import HTMLParser
from typing import Final

# The source that scripts/gen_site.py writes for plain Markdown: text and
# references, end tags, and each start tag in its one form. An address or a
# name may hold anything that does not end it: neither is compared.
PROSE: Final = re.compile(r"""
    [^<]+
  | </?(?:p|strong|em|blockquote|pre|code|ul|ol|li|table|thead|tbody|tr|th|td)>
  | </(?:a|h[1-4])>
  | <[bh]r[ ]/>
  | <h[1-4][ ]id="[^"<>]+">
  | <a[ ]href="[^"<>]+">
  | <a[ ]id="[^"<>]+">(?=</a>)
  | <code[ ]class="language-[\w+-]+">
  | <ol[ ]start="[0-9]+">
""", re.X)
# The open tags around prose: the article with its folded steps, and the outline.
REGION: Final = re.compile(
    r'<html[^<>]*><body[^<>]*><div class="docs-shell">'
    r'(?:<article class="docs-article(?: task-guide)?">(?:(?:<details>)+(?:<summary>)?)?'
    r'|<aside class="docs-toc"[^<>]*><div class="toc">)')
VOID: Final = frozenset("area base br col embed hr img input link meta source track wbr".split())

Item = tuple[tuple[str, ...], str]  # The names of the open tags around it, and its source


class Unreadable(Exception):
    pass


class Skeleton(HTMLParser):
    """The source of a page except its prose, cut where the parser finds a tag or text."""

    def __init__(self, html: str) -> None:
        super().__init__(convert_charrefs=False)
        self.lines = [0, *(match.end() for match in re.finditer("\n", html))]
        self.html = html
        self.pieces: list[tuple[int, tuple[str, ...], bool]] = []  # Start, open tags, and whether it is prose
        self.path: list[tuple[str, str]] = []  # The open tags: name and source
        self.prose = [False]  # For the page and each open tag: whether prose may stand in it
        self.has_article = False
        self.feed(html)
        self.close()
        if self.path:
            raise Unreadable(f"<{self.path[-1][0]}> is not closed")
        if not self.has_article:
            raise Unreadable("no guide article")

    def items(self) -> list[Item]:
        items = []
        ends = [start for start, _, _ in self.pieces[1:]] + [len(self.html)]
        for (start, place, prose), end in zip(self.pieces, ends):
            source = self.html[start:end]
            if not prose:
                items.append((place, source))
            elif not (match := PROSE.match(self.html, start)) or match.end() < end:
                raise Unreadable(f"{source!r} in the prose")
        return items

    def start(self) -> int:
        line, column = self.getpos()
        return self.lines[line - 1] + column

    def piece(self, prose: bool) -> None:
        self.pieces.append((self.start(), tuple(tag for tag, _ in self.path), prose))

    def handle_starttag(self, tag: str, attrs: object) -> None:
        prose = self.prose[-1] and PROSE.match(self.html, self.start()) is not None
        self.piece(prose)
        if tag not in VOID:
            self.path.append((tag, self.get_starttag_text() or ""))
            region = REGION.fullmatch("".join(source for _, source in self.path)) is not None
            self.has_article |= region and tag == "article"
            self.prose.append(prose or region)

    def handle_startendtag(self, tag: str, attrs: object) -> None:
        # A browser ignores the slash, so <strong/> stays open.
        if tag not in VOID:
            raise Unreadable(f"<{tag}/> is not closed")
        self.handle_starttag(tag, attrs)

    def handle_endtag(self, tag: str) -> None:
        if not self.path or self.path[-1][0] != tag:
            raise Unreadable(f"</{tag}> closes nothing")
        # The end of a region, <details> for example, is no prose.
        self.piece(self.prose[-1] and PROSE.match(f"</{tag}>") is not None)
        self.path.pop()
        self.prose.pop()

    def handle_data(self, data: str) -> None:
        self.piece(self.prose[-1])

    handle_entityref = handle_charref = handle_data

    def handle_comment(self, data: str) -> None:
        self.piece(False)

    handle_decl = handle_pi = unknown_decl = handle_comment


def skeleton(html: bytes) -> list[Item]:
    try:
        return Skeleton(html.decode("utf-8")).items()
    except (Unreadable, UnicodeDecodeError, AssertionError, ValueError) as err:
        raise Unreadable(f"cannot be read as a guide page: {err}") from err


def pick(items: list[Item]) -> str:
    """The piece that tells a reader most: no end tag and no white space."""
    return next((source for _, source in items if source.strip() and not source.startswith("</")), items[0][1])


def show(source: str, skip: int = 0) -> str:
    text = repr(source[skip:])
    return text if len(text) <= 120 else text[:117] + "..."


def first_difference(base: list[Item], head: list[Item]) -> str:
    if base == head:
        return ""
    for kind, b, b_end, h, h_end in SequenceMatcher(None, base, head, autojunk=False).get_opcodes():
        if kind == "insert":
            return f"new: {show(pick(head[h:h_end]))}"
        if kind == "delete":
            return f"removed: {show(pick(base[b:b_end]))}"
        if kind == "replace":
            old, new = pick(base[b:b_end]), pick(head[h:h_end])
            if old == new:
                return f"moved: {show(new)}"
            # A long source is shown from shortly before the place where it differs.
            skip = max(0, len(os.path.commonprefix([old, new])) - 20) if max(len(old), len(new)) > 100 else 0
            return f"was {show(old, skip)}, is now {show(new, skip)}"
    raise AssertionError("different lists without a difference")


def read(commit: str, path: str) -> bytes | None:
    res = subprocess.run(["git", "cat-file", "blob", f"{commit}:{path}"], capture_output=True, check=False)
    return res.stdout if res.returncode == 0 else None


def compare(base: str, head: str, path: str) -> str:
    before, after = read(base, path), read(head, path)
    if before is None:
        return "new page" if after is not None else "in neither commit"
    if after is None:
        return "deleted page"
    try:
        return first_difference(skeleton(before), skeleton(after))
    except Unreadable as err:
        return str(err)


def main() -> None:
    base, head = sys.argv[1:]
    for path in os.fsdecode(sys.stdin.buffer.read()).split("\n"):
        if path and (why := compare(base, head, path)):
            sys.stdout.buffer.write(os.fsencode(f"{path} ({why})\n"))


if __name__ == "__main__":
    main()
