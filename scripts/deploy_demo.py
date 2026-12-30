"""Advance only the disposable public demo, once per daily schedule."""
import http.client
import json
import os
import re
import sys
import time

REPO = "caoergou/portico" if os.environ.get("GITHUB_REPOSITORY") == "caoergou/portico" else "caoergou/tollarch"
DEMO = "portico-demo-1jbz.onrender.com"
BRANCH = "demo-verified"


def request(host, path, method="GET", body=None, headers=None):
    # One HTTPS request, without redirects or retries, especially for the PATCH.
    conn = http.client.HTTPSConnection(host, timeout=30)
    try:
        conn.request(method, path, body, headers or {})
        response = conn.getresponse()
        data = response.read(1024 * 1024)
        return response.status, data
    finally:
        conn.close()


def github(path, body=None):
    headers = {"User-Agent": "tollarch-demo", "Content-Type": "application/json",
               "Authorization": "Bearer " + os.environ["GITHUB_TOKEN"]}
    status, data = request("api.github.com", f"/repos/{REPO}/{path}",
                           "PATCH" if body else "GET", json.dumps(body) if body else None, headers)
    if status != 200:
        raise RuntimeError(f"GitHub returned HTTP {status} for {path}")
    return json.loads(data)


def checked(sha):
    runs = github("actions/workflows/ci.yml/runs?branch=main&event=push&per_page=1&head_sha=" + sha)
    if not runs["workflow_runs"]:
        return False
    run = runs["workflow_runs"][0]
    if (run["event"] != "push" or run["head_branch"] != "main" or run["head_sha"] != sha
            or run["head_repository"]["full_name"] != REPO or run["path"] != ".github/workflows/ci.yml"
            or run["status"] != "completed" or run["conclusion"] != "success"):
        return False
    jobs = github(f"actions/runs/{run['id']}/attempts/{run['run_attempt']}/jobs")
    return any(job["name"] == "check-main" and job["run_id"] == run["id"]
               and job["head_sha"] == sha and job["conclusion"] == "success" for job in jobs["jobs"])


def get(path):
    return request(DEMO, path)


def serving(sha):
    # The public demo exposes RENDER_GIT_COMMIT's first eight digits, even before sign-in.
    try:
        status, page = get("/")
        marker = re.search(rb'<meta name="tollarch-public-demo" content="[^"]* \(([0-9a-f]{8})\)">', page)
        return (status == 200 and marker is not None and marker[1].decode() == sha[:8]
                and get("/readyz")[0] == 200)
    except (OSError, http.client.HTTPException):
        return False


def main(env):
    sha = env.get("GITHUB_SHA", "")
    if (env.get("GITHUB_REPOSITORY") != REPO or env.get("GITHUB_EVENT_NAME") != "schedule"
            or env.get("GITHUB_REF") != "refs/heads/main" or env.get("GITHUB_RUN_ATTEMPT") != "1"
            or not re.fullmatch("[0-9a-f]{40}", sha)):
        print("Expected the first scheduled attempt on the upstream main branch.")
        return 1

    if github("git/ref/heads/main")["object"]["sha"] != sha:
        print("The scheduled revision has been superseded.")
        return 0
    current = github("git/ref/heads/" + BRANCH)["object"]["sha"]
    if current != sha:
        if not checked(sha):
            print(f"No successful push CI and check-main for {sha}. Keeping the existing demo.")
            return 1
        if github("git/ref/heads/main")["object"]["sha"] != sha:
            print("Main changed during verification. Keeping the existing demo.")
            return 0
        updated = github("git/refs/heads/" + BRANCH, {"sha": sha, "force": False})
        if updated["object"]["sha"] != sha:
            print("GitHub did not confirm the requested revision.")
            return 1
        print(f"Advanced {BRANCH} to {sha}. Waiting for Render.")

    for attempt in range(16):
        if attempt:
            time.sleep(20)
        if serving(sha):
            print(f"Demo serves {sha[:8]} and is ready.")
            return 0
    print(f"Could not verify {sha[:8]} and /readyz. Inspect Render before retrying manually.")
    return 1


if __name__ == "__main__":
    sys.exit(main(os.environ))
