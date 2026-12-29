"""Tests of scripts/check_site.py, each on a copy of the sources and of the scripts in a temporary directory."""
import hashlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]


def run(script, repo):
    """Run the copy of a script that is in the copy of the repository."""
    command = [sys.executable, str(repo / "scripts" / script), str(repo)]
    return subprocess.run(command, capture_output=True, text=True)


def first_guide():
    """The address and the English source of the first guide, as the generator lists them."""
    code = "import gen_site; e = gen_site.DOCS_CATALOG[0]; print(e.slug); print(e.src_en)"
    command = [sys.executable, "-B", "-c", code]
    out = subprocess.run(command, cwd=REPO / "scripts", capture_output=True, text=True, check=True)
    slug, source = out.stdout.split()
    return f"docs/site-docs/{slug}.html", f"docs/zh/site-docs/{slug}.html", source


PAGE, PAGE_ZH, SOURCE = first_guide()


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
        (cls.base / "scripts").mkdir()
        for script in ("gen_site.py", "check_site.py"):
            shutil.copy(REPO / "scripts" / script, cls.base / "scripts" / script)
        (cls.base / "web/public").mkdir(parents=True)
        shutil.copy(REPO / "web/public/portico.svg", cls.base / "web/public/portico.svg")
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
