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

# The parents of the two places that hold prose, each with its class.
SHELL: Final = (("html", ""), ("body", ""), ("div", "docs-shell"))
ARTICLES: Final = ((*SHELL, ("article", "docs-article")), (*SHELL, ("article", "docs-article task-guide")))
OUTLINE: Final = (*SHELL, ("aside", "docs-toc"), ("div", "toc"))

Attrs = list[tuple[str, "str | None"]]
Item = tuple[tuple[str, ...], tuple]  # The open tags around it; its kind and content


class Unreadable(Exception):
    pass


class Skeleton(HTMLParser):
    """Everything in a page except its prose, in order and as the parser gives it."""

    def __init__(self, html: str) -> None:
        super().__init__(convert_charrefs=False)
        self.items: list[Item] = []
        self.path: list[tuple[str, str]] = []  # The open elements, each with its class
        self.prose = [False]  # For the page and each open element: whether prose may stand in it
        self.has_article = False
        self.lines = html.split("\n")
        self.feed(html)
        self.close()
        if self.path:
            raise Unreadable(f"<{self.path[-1][0]}> is not closed")
        if not self.has_article:
            raise Unreadable("no guide article")

    def add(self, *what: object) -> None:
        self.items.append((tuple(tag for tag, _ in self.path), what))

    def handle_starttag(self, tag: str, attrs: Attrs) -> None:
        name, values = PROSE.get(tag, PLAIN)
        plain = not attrs or (len(attrs) == 1 and attrs[0][0] == name
                              and re.fullmatch(values, attrs[0][1] or "", re.S) is not None)
        # An empty <a id> is a link target. The stylesheet folds one that has content.
        target = tag == "a" and [key for key, _ in attrs] == ["id"]
        prose = self.prose[-1] and tag in PROSE and (plain or target)
        if not prose:
            self.add("tag", tag, tuple(attrs))
        if tag in VOID:
            return
        parent = self.path[-1][0] if self.path else ""
        self.path.append((tag, next((value or "" for key, value in attrs if key == "class"), "")))
        article = tuple(self.path) in ARTICLES
        self.has_article |= article
        # Folded steps stand in the article or in another folded step.
        step = self.prose[-1] and (tag, parent) in (("details", "article"), ("details", "details"), ("summary", "details"))
        self.prose.append((prose and not target) or article or step or tuple(self.path) == OUTLINE)

    def handle_startendtag(self, tag: str, attrs: Attrs) -> None:
        # A browser ignores the slash, so <strong/> stays open.
        if tag not in VOID:
            raise Unreadable(f"<{tag}/> is not closed")
        self.handle_starttag(tag, attrs)

    def handle_endtag(self, tag: str) -> None:
        if not self.path or self.path[-1][0] != tag:
            raise Unreadable(f"</{tag}> closes nothing")
        self.path.pop()
        self.prose.pop()

    def handle_data(self, data: str) -> None:
        if not self.prose[-1]:
            self.add("text", data)
        elif "<" in data:
            raise Unreadable("a tag that cannot be parsed")

    def handle_entityref(self, name: str) -> None:
        # The parser does not say whether the semicolon is there, and it matters: &notit; or &notit
        line, column = self.getpos()
        closed = self.lines[line - 1].startswith(f"&{name};", column)
        self.handle_data(f"&{name};" if closed else f"&{name}")

    def handle_charref(self, name: str) -> None:
        self.handle_entityref("#" + name)

    def handle_comment(self, data: str) -> None:
        self.add("markup", f"<!--{data}-->")

    def handle_decl(self, decl: str) -> None:
        self.add("markup", f"<!{decl}>")

    def handle_pi(self, data: str) -> None:
        self.add("markup", f"<?{data}>")

    def unknown_decl(self, data: str) -> None:
        self.add("markup", f"<![{data}]>")


def skeleton(html: bytes) -> list[Item]:
    try:
        return Skeleton(html.decode("utf-8")).items
    except (Unreadable, UnicodeDecodeError, AssertionError, ValueError) as err:
        raise Unreadable(f"cannot be read as a guide page: {err}") from err


def show(what: tuple, skip: int = 0) -> str:
    """For the message only. Nothing is compared in this form."""
    if what[0] == "tag":
        text = " ".join(["<" + what[1], *(key if value is None else f'{key}="{value}"' for key, value in what[2])]) + ">"
        text = " ".join(text.split())
    else:
        text = what[1] if what[0] == "markup" else f"text {what[1][skip:]!r}"
        text = text.replace("\n", " ")
    return text if len(text) <= 120 else text[:117] + "..."


def pick(items: list[Item]) -> tuple:
    """The item that tells a reader most: not the white space between two tags."""
    return next((what for _, what in items if what[0] != "text" or what[1].strip()), items[0][1])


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
            # Long texts are shown from shortly before the place where they differ.
            skip = max(0, len(os.path.commonprefix([old[1], new[1]])) - 20) if old[0] == new[0] == "text" else 0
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
