"""Check the public documentation against the checkout. This does not measure indexing."""
from concurrent.futures import ThreadPoolExecutor
from html.parser import HTMLParser
from pathlib import Path
import re
import sys
from urllib.request import urlopen
import xml.etree.ElementTree as ET

DOCS = Path(__file__).resolve().parents[2] / "docs"
BASE = "https://eric.run.place/tollarch/"


class Head(HTMLParser):
    def __init__(self):
        super().__init__()
        self.canonicals = []
        self.blocked = False

    def handle_starttag(self, name, attributes):
        attrs = dict(attributes)
        if name == "link" and attrs.get("rel") == "canonical":
            self.canonicals.append(attrs.get("href"))
        if name == "meta" and attrs.get("name", "").lower() == "robots":
            self.blocked |= "noindex" in attrs.get("content", "").lower()


def urls(text):
    return [node.text for node in ET.fromstring(text).findall("{*}url/{*}loc")]


def sources(text):
    return re.findall(r"^- \[[^\]]+\]\((https://[^)]+\.md)\)", text, re.M)


def expected():
    indices = ["llms.txt", "zh/llms.txt"]
    paths = {BASE + x for x in indices + ["sitemap.xml", "llms-full.txt", "zh/llms-full.txt"]}
    paths.update(urls((DOCS / "sitemap.xml").read_text(encoding="utf-8")))
    for index in indices:
        paths.update(sources((DOCS / index).read_text(encoding="utf-8")))
    if not all(url.startswith(BASE) for url in paths):
        raise ValueError("Unexpected origin in the local site")
    return sorted(paths)


def check(url):
    try:
        with urlopen(url, timeout=15) as r:
            if r.status != 200 or r.url != url:
                return "unexpected status or redirect"
            if "noindex" in r.headers.get("X-Robots-Tag", "").lower():
                return "noindex header"
            body = r.read().decode()
        if not body.strip():
            return "empty"
        path = url.removeprefix(BASE)
        if path == "sitemap.xml" or path.endswith("llms.txt"):
            extract = urls if path == "sitemap.xml" else sources
            local = (DOCS / path).read_text(encoding="utf-8")
            if sorted(extract(local)) != sorted(extract(body)):
                return "published links differ"
        elif path.endswith((".md", ".txt")):
            if body.lstrip().startswith("<") or not re.search(r"^# ", body, re.M):
                return "expected Markdown"
        else:
            page = Head()
            page.feed(body)
            if page.blocked or page.canonicals != [url]:
                return "noindex or incorrect canonical"
        return "ok"
    except (OSError, ValueError, ET.ParseError) as error:
        return f"{type(error).__name__} {getattr(error, 'code', '')}".strip()


def main():
    paths = expected()
    with ThreadPoolExecutor(max_workers=4) as workers:
        results = list(workers.map(check, paths))
    for url, result in zip(paths, results):
        if result != "ok":
            print(f"- {url} — {result}")
    print(f"Published pages and files verified: {results.count('ok')}/{len(paths)}")
    return int(any(result != "ok" for result in results))


if __name__ == "__main__":
    sys.exit(main())
