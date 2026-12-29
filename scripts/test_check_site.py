"""Tests of scripts/check_site.py, each on a copy of the sources in a temporary directory."""
import hashlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]
def run(script, repo):
    command = [sys.executable, str(REPO / "scripts" / script), str(repo)]
    return subprocess.run(command, capture_output=True, text=True)


def snapshot(repo):
    return {
        path.relative_to(repo).as_posix(): hashlib.sha256(path.read_bytes()).hexdigest()
        for path in sorted(repo.rglob("*"))
        if path.is_file()
    }


class CheckSite(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        # A built copy: the tests do not depend on the state of the working directory.
        cls.base = Path(tempfile.mkdtemp())
        shutil.copytree(REPO / "docs", cls.base / "docs")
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
        page = self.repo / "docs/site-docs/install.html"
        page.write_text(page.read_text(encoding="utf-8") + "<p>By hand.</p>\n", encoding="utf-8")
        out = self.assert_fails_with("  differs   docs/site-docs/install.html")
        self.assertIn("move the edit to its source first", out)
        self.assertIn("python3 -m pip install -r scripts/requirements-site.txt", out)
        self.assertNotIn("not built:", out)
        self.assertEqual(self.check().stdout, out, "a second run printed something else")

    def test_source_changed_without_the_build(self):
        with (self.repo / "docs/guide/install.md").open("a", encoding="utf-8") as source:
            source.write("\nA new sentence.\n")
        self.assert_fails_with("  differs   docs/site-docs/install.html")

    def test_build_after_a_source_change_passes(self):
        with (self.repo / "docs/guide/install.md").open("a", encoding="utf-8") as source:
            source.write("\nA new sentence.\n")
        self.assertEqual(run("gen_site.py", self.repo).returncode, 0)
        self.assertEqual(self.check().returncode, 0)

    def test_page_missing(self):
        (self.repo / "docs/zh/site-docs/install.html").unlink()
        self.assert_fails_with("  missing   docs/zh/site-docs/install.html")

    def test_page_the_build_does_not_write(self):
        (self.repo / "docs/site-docs/old-name.html").write_text("<p>old</p>\n", encoding="utf-8")
        (self.repo / "docs/zh/extra.html").write_text("<p>extra</p>\n", encoding="utf-8")
        out = self.assert_fails_with(
            "  not built docs/site-docs/old-name.html",
            "  not built docs/zh/extra.html",
        )
        self.assertIn("Delete the page, or add it to scripts/gen_site.py.", out)
        self.assertNotIn("differs, missing:", out)

    def test_line_endings_count(self):
        page = self.repo / "docs/llms.txt"
        page.write_bytes(page.read_bytes().replace(b"\n", b"\r\n"))
        self.assert_fails_with("  differs   docs/llms.txt")


if __name__ == "__main__":
    unittest.main()
