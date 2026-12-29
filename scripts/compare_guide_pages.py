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

# What scripts/gen_site.py makes of plain Markdown: each tag with the one
# attribute it may carry and the values of that attribute.
PLAIN: Final = ("", "")
HEADING: Final = ("id", r"\S+")
PROSE: Final[dict[str, tuple[str, str]]] = {
    "p": PLAIN, "br": PLAIN, "hr": PLAIN, "strong": PLAIN, "em": PLAIN, "blockquote": PLAIN,
    "h1": HEADING, "h2": HEADING, "h3": HEADING, "h4": HEADING,
    "a": ("href", r".*"),
    "pre": PLAIN, "code": ("class", r"language-[\w+-]+"),
    "ul": PLAIN, "ol": ("start", r"\d+"), "li": PLAIN,
    "table": PLAIN, "thead": PLAIN, "tbody": PLAIN, "tr": PLAIN, "th": PLAIN, "td": PLAIN,
}
VOID: Final = frozenset("area base br col embed hr img input link meta source track wbr".split())

Attrs = list[tuple[str, "str | None"]]
Item = tuple[str, str]  # Where it is, what it is


class Unreadable(Exception):
    pass


def holds_prose(tag: str, attrs: Attrs) -> bool:
    """Whether the words directly inside this element are the text of the guide."""
    classes = (dict(attrs).get("class") or "").split()
    return (tag in ("details", "summary") or (tag == "article" and "docs-article" in classes)
            or (tag == "div" and classes == ["toc"]))


class Skeleton(HTMLParser):
    """Everything in a page except its prose, in order."""

    def __init__(self, html: str) -> None:
        super().__init__(convert_charrefs=False)
        self.items: list[Item] = []
        self.open: list[tuple[str, bool]] = [("", False)]  # Tag, and whether prose may stand in it
        self.has_article = False
        self.feed(html)
        self.close()
        if len(self.open) > 1:
            raise Unreadable(f"<{self.open[-1][0]}> is not closed")
        if not self.has_article:
            raise Unreadable("no guide article")

    def add(self, what: str) -> None:
        self.items.append((">".join(tag for tag, _ in self.open[1:]), what))

    def handle_starttag(self, tag: str, attrs: Attrs) -> None:
        in_prose = self.open[-1][1]
        name, values = PROSE.get(tag, PLAIN)
        plain = not attrs or (len(attrs) == 1 and attrs[0][0] == name
                              and re.fullmatch(values, attrs[0][1] or "", re.S) is not None)
        # An empty <a id> is a link target. The stylesheet folds one that has content.
        target = tag == "a" and [key for key, _ in attrs] == ["id"]
        prose = in_prose and tag in PROSE and (plain or target)
        if not prose:
            self.add("<" + " ".join([tag, *(key if value is None else f'{key}="{value}"' for key, value in attrs)]) + ">")
        self.has_article |= tag == "article" and holds_prose(tag, attrs)
        if tag not in VOID:
            self.open.append((tag, (prose and not target) or holds_prose(tag, attrs)))

    def handle_startendtag(self, tag: str, attrs: Attrs) -> None:
        # A browser ignores the slash, so <strong/> stays open.
        if tag not in VOID:
            raise Unreadable(f"<{tag}/> is not closed")
        self.handle_starttag(tag, attrs)

    def handle_endtag(self, tag: str) -> None:
        if len(self.open) == 1 or self.open[-1][0] != tag:
            raise Unreadable(f"</{tag}> closes nothing")
        self.open.pop()

    def handle_data(self, data: str) -> None:
        if not self.open[-1][1]:
            if data.strip():
                self.add("text: " + " ".join(data.split()))
        elif "<" in data:
            raise Unreadable("a tag that cannot be parsed")

    def handle_entityref(self, name: str) -> None:
        self.handle_data(f"&{name};")

    def handle_charref(self, name: str) -> None:
        self.handle_data(f"&#{name};")

    def handle_comment(self, data: str) -> None:
        self.add(f"<!--{data}-->")

    def handle_decl(self, decl: str) -> None:
        self.add(f"<!{decl}>")

    def handle_pi(self, data: str) -> None:
        self.add(f"<?{data}>")

    def unknown_decl(self, data: str) -> None:
        self.add(f"<![{data}]>")


def skeleton(html: bytes) -> list[Item]:
    try:
        return Skeleton(html.decode("utf-8")).items
    except (Unreadable, UnicodeDecodeError, AssertionError, ValueError) as err:
        raise Unreadable(f"cannot be read as a guide page: {err}") from err


def short(text: str) -> str:
    text = " ".join(text.split())
    return text if len(text) <= 120 else text[:117] + "..."


def first_difference(base: list[Item], head: list[Item]) -> str:
    if base == head:
        return ""
    for kind, b, _, h, _ in SequenceMatcher(None, base, head, autojunk=False).get_opcodes():
        if kind == "insert":
            return f"new: {short(head[h][1])}"
        if kind == "delete":
            return f"removed: {short(base[b][1])}"
        if kind == "replace" and base[b][1] == head[h][1]:
            return f"moved: {short(head[h][1])}"
        if kind == "replace":
            return f"was {short(base[b][1])}, is now {short(head[h][1])}"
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
