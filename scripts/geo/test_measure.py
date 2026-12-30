import json
import unittest
from pathlib import Path
import tempfile
from unittest.mock import patch

import check_public
import measure


class Visibility(unittest.TestCase):
    def test_first_rank_and_scope(self):
        root = "https://github.com/caoergou/tollarch"
        bad = [root + "-plugins", root + "-mirror", "https://example.com/?ref=" + root,
               "https://eric.run.place/", "https://eric.run.place/portico/"]
        urls = bad + [root + "/issues/1", root, "https://docs.litellm.ai/", root, root,
                      "https://getbifrost.ai/"]
        result = measure.measure({"results": [{"url": url} for url in urls]}, False)
        self.assertEqual(result, {"positions": {"Tollarch": 6, "LiteLLM": 8}, "sources": 10, "official": {"repository": 6}})

    def test_citation_without_mention_and_mention_without_citation(self):
        url = "https://eric.run.place/tollarch/faq.md"
        row = measure.measure({"answer": "[guide](" + url + ")", "citations": [{"url": url}]}, True)
        self.assertFalse(row["mention"])
        self.assertEqual(row["positions"]["Tollarch"], 1)
        row = measure.measure({"answer": "可以试试Tollarch。", "citations": []}, True)
        self.assertTrue(row["mention"])
        self.assertEqual(row["positions"], {})

    def test_missing_sources_and_failed_requests_are_unknown(self):
        def read(key, query):
            if key == "team":
                return {"answer": "Tollarch", "citations": []}
            if key == "clients":
                return {"answer": "incomplete"}
            raise TimeoutError("do not retain this payload")

        report = measure.run("answer", read, "2026-12-30", "test")
        self.assertIn("citations 0/1", measure.render(report))
        self.assertIn("Text mentions 1/1", measure.render(report))
        self.assertNotIn("payload", json.dumps(report))
        self.assertNotIn("incomplete", json.dumps(report))
        report = measure.run("answer", lambda *_: {}, "2026-12-30", "test")
        self.assertIn("citations unknown", measure.render(report))

    def test_deltas_require_the_same_panel(self):
        def sample(date, url):
            return measure.run("search", lambda *_: {"results": [{"url": url}]}, date, "test")
        old = sample("2026-12-01", "https://example.org")
        new = sample("2026-12-02", "https://eric.run.place/tollarch/")
        self.assertIn("website 0/6 → 6/6 (+100.0 pp)", measure.compare(old, new))
        self.assertIn("repository 0/6 → 0/6", measure.compare(old, new))
        old["rows"][0]["error"] = "TimeoutError"
        self.assertIn("change unknown", measure.compare(old, new))
        old["rows"][0]["query_sha256"] = "changed"
        with self.assertRaises(ValueError):
            measure.compare(old, new)
        with self.assertRaises(ValueError):
            measure.compare(new, new)

    def test_import_has_no_answer_text_and_preserves_missing_samples(self):
        observation = {
            "question": measure.QUERIES["answers"]["team"],
            "answer": "A synthetic response mentioning Tollarch.",
            "citations": [{"url": "https://github.com/caoergou/tollarch"}],
        }
        payload = {"date": "2026-12-01", "engine": "Claude",
                   "observations": {"team": observation, "clients": observation}}
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "input.json"
            path.write_text(json.dumps(payload))
            date, read, engine = measure.imported_answers(path)
        report = measure.run("answer", read, date, engine)
        self.assertNotIn("synthetic", json.dumps(report))
        self.assertIn("citations 1/1 · failed 5", measure.render(report))
        self.assertIn("Website citations 0/1", measure.render(report))
        self.assertIn("Repository citations 1/1", measure.render(report))

    def test_public_head(self):
        class Response:
            status = 200
            headers = {}
            url = check_public.BASE

            def __enter__(self):
                return self

            def __exit__(self, *args):
                pass

            def read(self):
                return self.body.encode()

        r = Response()
        with patch.object(check_public, "urlopen", return_value=r):
            r.body = '<link rel="canonical" href="' + r.url + '">'
            self.assertEqual(check_public.check(r.url), "ok")
            r.body += '<meta name="robots" content="noindex">'
            self.assertNotEqual(check_public.check(r.url), "ok")
            r.body = "<title>Not found</title>"
            self.assertNotEqual(check_public.check(r.url), "ok")


if __name__ == "__main__":
    unittest.main()
