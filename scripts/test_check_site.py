"""Tests of scripts/check_site.py, each on a copy of the sources and of the scripts in a temporary directory."""
import hashlib
import json
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
import xml.etree.ElementTree as ET
from html.parser import HTMLParser
from pathlib import Path
from urllib.parse import urljoin, urlsplit

REPO = Path(__file__).resolve().parents[1]


def run(script, repo):
    """Run the copy of a script that is in the copy of the repository."""
    command = [sys.executable, str(repo / "scripts" / script), str(repo)]
    return subprocess.run(command, capture_output=True, text=True)


def catalog():
    """Read the build inputs without loading gen_site with the test runner's arguments."""
    code = """import gen_site, json
print(json.dumps([gen_site.SITE, [(e.slug, e.src_en, e.src_zh) for e in gen_site.DOCS_CATALOG]]))"""
    command = [sys.executable, "-B", "-c", code]
    out = subprocess.run(command, cwd=REPO / "scripts", capture_output=True, text=True, check=True)
    return json.loads(out.stdout)


SITE, GUIDES = catalog()
SLUG, SOURCE, _ = GUIDES[0]
PAGE = f"docs/site-docs/{SLUG}.html"
PAGE_ZH = f"docs/zh/site-docs/{SLUG}.html"


class HeadLinks(HTMLParser):
    def __init__(self, file):
        super().__init__()
        self.links = []
        self.feed(file.read_text(encoding="utf-8").split("</head>")[0])

    def handle_starttag(self, tag, attrs):
        if tag == "link":
            self.links.append(dict(attrs))


def snapshot(repo):
    """Content and time of the last change of every file."""
    return {
        path.relative_to(repo).as_posix(): (hashlib.sha256(path.read_bytes()).hexdigest(), path.stat().st_mtime_ns)
        for path in sorted(repo.rglob("*"))
        if path.is_file()
    }


class CheckSite(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # A built copy: the tests do not depend on the state of the working directory.
        # The scripts are in it, so that a file written beside them shows in the snapshot.
        cls.base = Path(tempfile.mkdtemp())
        shutil.copytree(REPO / "docs", cls.base / "docs")
        (cls.base / "docs/sitemap.xml").unlink(missing_ok=True)
        (cls.base / "scripts").mkdir()
        for script in ("gen_site.py", "check_site.py"):
            shutil.copy(REPO / "scripts" / script, cls.base / "scripts" / script)
        (cls.base / "web/public").mkdir(parents=True)
        shutil.copy(REPO / "web/public/tollarch.svg", cls.base / "web/public/tollarch.svg")
        built = run("gen_site.py", cls.base)
        assert built.returncode == 0, built.stderr

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.base)

    def setUp(self):
        self.repo = Path(tempfile.mkdtemp()) / "repo"
        shutil.copytree(self.base, self.repo)
        self.addCleanup(shutil.rmtree, self.repo.parent)

    def check(self):
        return run("check_site.py", self.repo)

    def assert_fails_with(self, *lines):
        before = snapshot(self.repo)
        result = self.check()
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        for line in lines:
            self.assertIn(line, result.stdout.splitlines())
        self.assertEqual(snapshot(self.repo), before, "the check changed a file")
        return result.stdout

    def test_built_pages_pass(self):
        before = snapshot(self.repo)
        result = self.check()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("check-site: OK.", result.stdout)
        self.assertEqual(snapshot(self.repo), before)

    def test_canonicals_and_reciprocal_language_links(self):
        pages = [("", True)] + [(f"site-docs/{slug}.html", en != zh) for slug, en, zh in GUIDES]
        for path, translated in pages:
            en_url, zh_url = SITE + path, SITE + "zh/" + path
            expected = [("en", en_url), ("zh-CN", zh_url)] if translated else []
            for folder, canonical in [("", en_url), ("zh/", zh_url if translated else en_url)]:
                file = self.repo / "docs" / folder / (path or "index.html")
                with self.subTest(page=file.relative_to(self.repo)):
                    links = HeadLinks(file).links
                    self.assertEqual([a["href"] for a in links if a.get("rel") == "canonical"], [canonical])
                    self.assertCountEqual([(a["hreflang"], a["href"]) for a in links
                                           if a.get("rel") == "alternate" and "hreflang" in a], expected)
                    self.assertEqual([a["href"] for a in links if a.get("rel") == "sitemap"], [SITE + "sitemap.xml"])

    def test_sitemap_footer_links(self):
        docs = self.repo / "docs"
        for page in docs.rglob("*.html"):
            with self.subTest(page=page.relative_to(docs)):
                label = "网站地图" if (docs / "zh") in page.parents else "Sitemap"
                footer = page.read_text(encoding="utf-8").partition("<footer")[2].partition("</footer>")[0]
                links = re.findall(r'<a [^>]*href="([^"]+)"[^>]*>([^<]*)</a>', footer)
                # Resolve from the local page to catch domain- and root-relative links.
                self.assertEqual([urljoin(page.as_uri(), href) for href, text in links if text == label],
                                 [(docs / "sitemap.xml").as_uri()])

    def test_sitemap_lists_every_canonical_once(self):
        expected = set()
        for page in (self.repo / "docs").rglob("*.html"):
            canonical, = [a["href"] for a in HeadLinks(page).links if a.get("rel") == "canonical"]
            expected.add(canonical)
        ns = "{http://www.sitemaps.org/schemas/sitemap/0.9}"
        root = ET.parse(self.repo / "docs/sitemap.xml").getroot()
        self.assertEqual(root.tag, ns + "urlset")
        urls = []
        for item in root:
            self.assertEqual(item.tag, ns + "url")
            loc, = item.findall(ns + "loc")
            url = urlsplit(loc.text)
            self.assertEqual(url.scheme, "https")
            self.assertTrue(url.hostname)
            self.assertFalse(url.query or url.fragment)
            urls.append(loc.text)
        self.assertCountEqual(urls, expected)

    def test_sitemap_is_checked_for_drift(self):
        sitemap = self.repo / "docs/sitemap.xml"
        sitemap.write_text("<urlset/>", encoding="utf-8")
        self.assert_fails_with("  differs   docs/sitemap.xml")
        sitemap.unlink()
        self.assert_fails_with("  missing   docs/sitemap.xml")

    def test_page_edited_by_hand(self):
        page = self.repo / PAGE
        page.write_text(page.read_text(encoding="utf-8") + "<p>By hand.</p>\n", encoding="utf-8")
        out = self.assert_fails_with(f"  differs   {PAGE}")
        self.assertIn("move the edit to its source first", out)
        self.assertIn("python3 -m pip install -r scripts/requirements-site.txt", out)
        self.assertNotIn("extra:", out)
        self.assertNotIn("missing:", out)
        self.assertEqual(self.check().stdout, out, "a second run printed something else")

    def test_source_changed_without_the_build(self):
        with (self.repo / SOURCE).open("a", encoding="utf-8") as source:
            source.write("\nA new sentence.\n")
        self.assert_fails_with(f"  differs   {PAGE}")

    def test_build_after_a_source_change_passes(self):
        with (self.repo / SOURCE).open("a", encoding="utf-8") as source:
            source.write("\nA new sentence.\n")
        self.assertEqual(run("gen_site.py", self.repo).returncode, 0)
        self.assertEqual(self.check().returncode, 0)

    def test_page_missing(self):
        (self.repo / PAGE_ZH).unlink()
        out = self.assert_fails_with(f"  missing   {PAGE_ZH}")
        self.assertIn("missing: the build writes this file, and it is not here.", out)
        self.assertIn("make site", out)
        self.assertNotIn("differs:", out)

    def test_directory_in_the_place_of_a_page(self):
        (self.repo / PAGE_ZH).unlink()
        (self.repo / PAGE_ZH).mkdir()
        self.assert_fails_with(f"  missing   {PAGE_ZH}")

    def test_page_the_build_does_not_write(self):
        (self.repo / "docs/site-docs/old-name.html").write_text("<p>old</p>\n", encoding="utf-8")
        (self.repo / "docs/zh/extra.html").write_text("<p>extra</p>\n", encoding="utf-8")
        (self.repo / "docs/site-docs/CAPITALS.HTML").write_text("<p>capitals</p>\n", encoding="utf-8")
        (self.repo / "docs/short.htm").write_text("<p>short</p>\n", encoding="utf-8")
        out = self.assert_fails_with(
            "  extra     docs/site-docs/old-name.html",
            "  extra     docs/zh/extra.html",
            "  extra     docs/site-docs/CAPITALS.HTML",
            "  extra     docs/short.htm",
        )
        self.assertIn("Delete the page, or add it to scripts/gen_site.py.", out)
        self.assertNotIn("differs:", out)
        self.assertNotIn("make site", out)

    def test_directory_with_the_name_of_a_page_is_no_page(self):
        directory = self.repo / "docs/examples.html"
        directory.mkdir()
        (directory / "sample.txt").write_text("text\n", encoding="utf-8")
        self.assertEqual(self.check().returncode, 0)

    def test_line_endings_count(self):
        page = self.repo / "docs/llms.txt"
        page.write_bytes(page.read_bytes().replace(b"\n", b"\r\n"))
        self.assert_fails_with("  differs   docs/llms.txt")


if __name__ == "__main__":
    unittest.main()
