"""Exercise a complete schedule without contacting GitHub or the demo."""
import contextlib
import io
import unittest
from unittest.mock import patch

import deploy_demo as demo

SHA = "b" * 40
ENV = {"GITHUB_REPOSITORY": demo.REPO, "GITHUB_REF": "refs/heads/main",
       "GITHUB_EVENT_NAME": "schedule", "GITHUB_RUN_ATTEMPT": "1", "GITHUB_SHA": SHA}


class DemoTest(unittest.TestCase):
    def setUp(self):
        self.run_info = dict(event="push", head_branch="main", head_sha=SHA, id=41,
                             head_repository={"full_name": demo.REPO}, conclusion="success",
                             status="completed", path=".github/workflows/ci.yml", run_attempt=2)
        self.jobs = [dict(name="check-main", run_id=41, head_sha=SHA, conclusion="success")]
        self.branch = "a" * 40
        self.heads = [SHA, SHA]
        self.versions = ["aaaaaaaa", SHA[:8]]
        self.ready = 200
        self.writes = []
        self.reads = []

    def github(self, path, body=None):
        if body is not None:
            self.writes.append((path, body))
            return {"object": {"sha": body["sha"]}}
        self.reads.append(path)
        if path == "git/ref/heads/main":
            return {"object": {"sha": self.heads.pop(0)}}
        if path == "git/ref/heads/demo-verified":
            return {"object": {"sha": self.branch}}
        if "ci.yml/runs?" in path:
            self.assertIn("head_sha=" + SHA, path)
            return {"workflow_runs": [self.run_info]}
        if path == "actions/runs/41/attempts/2/jobs":
            return {"jobs": self.jobs}
        self.fail("unexpected GitHub path")

    def get(self, path):
        self.reads.append(path)
        if path == "/readyz":
            return self.ready, b"ready"
        self.assertEqual(path, "/")
        version = self.versions.pop(0) if len(self.versions) > 1 else self.versions[0]
        return 200, f'<head><meta name="tollarch-public-demo" content="dev ({version})">'.encode()

    def invoke(self, **changes):
        with patch.object(demo, "github", self.github), patch.object(demo, "get", self.get), \
                patch.object(demo.time, "sleep"), contextlib.redirect_stdout(io.StringIO()):
            return demo.main({**ENV, **changes})

    def test_pins_checked_commit_and_waits_for_it(self):
        self.assertEqual(self.invoke(), 0)
        self.assertEqual(self.writes, [("git/refs/heads/demo-verified", {"sha": SHA, "force": False})])
        self.assertEqual(self.reads.count("/"), 2)
        self.assertIn("/readyz", self.reads)

    def test_disabled_on_fork_wrong_event_rerun_or_missing_sha(self):
        for key, value in (("GITHUB_REPOSITORY", "example/tollarch"), ("GITHUB_EVENT_NAME", "pull_request"),
                           ("GITHUB_REF", "refs/heads/other"), ("GITHUB_RUN_ATTEMPT", "2"),
                           ("GITHUB_SHA", "main")):
            self.assertEqual(self.invoke(**{key: value}), 1)
        self.assertFalse(self.reads)
        self.assertFalse(self.writes)

    def test_wrong_run_or_skipped_check_is_not_evidence(self):
        for key, value in (("event", "pull_request"), ("head_branch", "other"),
                           ("head_sha", "a" * 40), ("head_repository", {"full_name": "other/tollarch"}),
                           ("status", "in_progress"),
                           ("conclusion", "failure"), ("path", ".github/workflows/other.yml")):
            with patch.dict(self.run_info, {key: value}):
                self.heads = [SHA, SHA]
                self.assertEqual(self.invoke(), 1)
        for jobs in ([], [{**self.jobs[0], "conclusion": "skipped"}]):
            self.heads = [SHA, SHA]
            self.jobs = jobs
            self.assertEqual(self.invoke(), 1)
        self.assertFalse(self.writes)

    def test_no_write_for_current_or_superseded_revision(self):
        self.branch = SHA
        self.versions = [SHA[:8]]
        self.assertEqual(self.invoke(), 0)
        self.branch = "a" * 40
        self.heads = [SHA, "c" * 40]
        self.assertEqual(self.invoke(), 0)
        self.assertFalse(self.writes)

    def test_readiness_alone_does_not_prove_a_deploy(self):
        self.versions = ["aaaaaaaa"]
        self.assertEqual(self.invoke(), 1)
        self.assertEqual(len(self.writes), 1)

    def test_no_redeployment_when_host_is_stale_or_unready(self):
        self.branch = SHA
        self.versions = ["aaaaaaaa"]
        self.assertEqual(self.invoke(), 1)
        self.heads = [SHA, SHA]
        self.versions = [SHA[:8]]
        self.ready = 503
        self.assertEqual(self.invoke(), 1)
        self.assertFalse(self.writes)

    def test_ref_update_denied_never_follows_a_redirect_or_retries(self):
        for status in (302, 403, 422):
            with self.subTest(status=status), patch.dict(demo.os.environ, GITHUB_TOKEN="fixture"), \
                    patch.object(demo, "request", return_value=(status, b"fixture")) as request:
                with self.assertRaises(RuntimeError) as error:
                    demo.github("git/refs/heads/demo-verified", {"sha": SHA, "force": False})
                request.assert_called_once()
                host, path, method, _, _ = request.call_args.args
                self.assertEqual(host, "api.github.com")
                self.assertEqual(method, "PATCH")
                self.assertEqual(path, "/repos/caoergou/tollarch/git/refs/heads/demo-verified")
                self.assertNotIn("fixture", str(error.exception))
