package catalog

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	syncIssue = `{"number":7,"title":"Update the bundled models.dev snapshot","user":{"login":"github-actions[bot]"}}`
	syncPull  = `{"number":9,"head":{"ref":"bot/catalog-snapshot","repo":{"full_name":"owner/repo"}}}`
	// A gh that answers the two lists from files, applies --jq and writes down every other call.
	fakeGH = `#!/usr/bin/env bash
set -euo pipefail
[ ! -e "$FAKE/gh-fails" ] || { echo "HTTP 503" >&2; exit 1; }
call="$*" filter= body=
while [ $# -gt 0 ]; do
  case $1 in
    --jq) filter=$2; shift ;;
    body=@*) body=${1#body=@} ;;
  esac
  shift
done
case $call in
  *"/issues?"*) jq -r "$filter" "$FAKE/issues" ;;
  *"/pulls?"*) jq -r "$filter" "$FAKE/pulls" ;;
  *)
    echo "$call" >>"$FAKE/calls"
    [ -z "$body" ] || cat "$body" >>"$FAKE/texts"
    [ -z "$filter" ] || echo '{"number":12}' | jq -r "$filter" ;;
esac
`
	// The generator reads a recorded answer in place of models.dev.
	fakePython = `#!/usr/bin/env bash
case $1 in
  *gen_catalog_snapshot.py) exec "$PYTHON" "$@" --input "$FAKE/api.json" --prices-input "$FAKE/prices.json" --captured-at 2026-12-29 ;;
esac
exec "$PYTHON" "$@"
`
	syncBefore = `{"lab":{"models":{"model-1":{"type":"chat","name":"One","cost":{"text":{"input":{"price":1},"output":{"price":2}}}}}}}`
	syncAfter  = `{"lab":{"models":{"model-1":{"type":"chat","name":"One","cost":{"text":{"input":{"price":3},"output":{"price":2}}}}}}}`
)

// catalogSync is a checkout of main with a remote, and what GitHub answers.
type catalogSync struct {
	t                    *testing.T
	fake, remote, folder string
	env                  []string
}

func newCatalogSync(t *testing.T, upstream, issues, pulls string) *catalogSync {
	t.Helper()
	root := t.TempDir()
	s := &catalogSync{t: t, fake: filepath.Join(root, "fake"), remote: filepath.Join(root, "remote.git"), folder: filepath.Join(root, "checkout")}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	s.env = append(os.Environ(), "FAKE="+s.fake, "PYTHON="+python, "PATH="+filepath.Join(s.fake, "bin")+":"+os.Getenv("PATH"),
		"HOME="+root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GITHUB_REPOSITORY=owner/repo", "GITHUB_SERVER_URL=https://github.example", "GITHUB_RUN_ID=5")
	s.write("bin/gh", fakeGH)
	s.write("bin/python3", fakePython)
	s.write("issues", issues)
	s.write("pulls", pulls)
	s.write("api.json", `{"lab":{"name":"Lab","models":{"model-1":{"name":"One"}}}}`)
	s.write("prices.json", syncBefore)

	seed := filepath.Join(root, "seed")
	s.run(root, "mkdir", "-p", seed+"/scripts", seed+"/internal/catalog")
	s.run(root, "cp", s.path("../../scripts/gen_catalog_snapshot.py"), s.path("../../scripts/catalog_snapshot_diff.py"), s.path("../../scripts/catalog_sync.sh"), seed+"/scripts")
	s.run(root, "cp", s.path("free_models.json"), seed+"/internal/catalog")
	s.run(seed, "python3", "scripts/gen_catalog_snapshot.py")
	s.run(seed, "cp", "scripts/catalog_sync.sh", "README")
	s.run(seed, "git", "init", "-q", "-b", "main")
	s.run(seed, "git", "add", ".")
	s.run(seed, "git", "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-q", "-m", "main")
	s.run(root, "git", "init", "-q", "--bare", "-b", "main", s.remote)
	// The branch of an earlier run, which is not on top of main.
	s.run(seed, "git", "push", "-q", s.remote, "main")
	s.run(seed, "git", "-c", "user.name=x", "-c", "user.email=x@example.com", "commit", "-q", "--amend", "-m", "an earlier run")
	s.run(seed, "git", "push", "-q", s.remote, "main:bot/catalog-snapshot")
	s.run(root, "git", "clone", "-q", "--depth=1", "file://"+s.remote, s.folder)
	s.write("prices.json", upstream)
	return s
}

func (s *catalogSync) path(name string) string {
	path, err := filepath.Abs(name)
	if err != nil {
		s.t.Fatal(err)
	}
	return path
}

func (s *catalogSync) write(name, text string) {
	s.t.Helper()
	path := filepath.Join(s.fake, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o700); err != nil {
		s.t.Fatal(err)
	}
}

func (s *catalogSync) command(dir, name string, args ...string) (string, error) {
	if name == "python3" {
		name = filepath.Join(s.fake, "bin/python3")
	}
	command := exec.Command(name, args...)
	command.Dir, command.Env = dir, s.env
	out, err := command.CombinedOutput()
	return string(out), err
}

func (s *catalogSync) run(dir, name string, args ...string) string {
	s.t.Helper()
	out, err := s.command(dir, name, args...)
	if err != nil {
		s.t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(out)
}

func (s *catalogSync) script(step string) (string, error) {
	return s.command(s.folder, "bash", "scripts/catalog_sync.sh", step, filepath.Join(s.fake, "work"))
}

// sync runs both steps and returns the calls that write to GitHub and their texts.
func (s *catalogSync) sync() (calls, texts string) {
	s.t.Helper()
	for _, step := range []string{"build", "publish"} {
		if out, err := s.script(step); err != nil {
			s.t.Fatalf("%s: %v\n%s", step, err, out)
		}
	}
	return s.read("calls"), s.read("texts")
}

func (s *catalogSync) read(name string) string {
	raw, err := os.ReadFile(filepath.Join(s.fake, name))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return string(raw)
}

func (s *catalogSync) branch() string {
	s.t.Helper()
	return s.run(s.remote, "git", "log", "-1", "--format=%s", "bot/catalog-snapshot")
}

// checkProposal checks that the branch is main with one commit, which changes the snapshot only.
func (s *catalogSync) checkProposal() {
	s.t.Helper()
	if got := s.run(s.remote, "git", "log", "--format=%an: %s", "main..bot/catalog-snapshot"); got != "github-actions[bot]: chore(catalog): update the models.dev snapshot to 2026-12-29" {
		s.t.Errorf("commits on top of main: %q", got)
	}
	if got := s.run(s.remote, "git", "merge-base", "main", "bot/catalog-snapshot"); got != s.run(s.remote, "git", "rev-parse", "main") {
		s.t.Errorf("the branch does not start at main")
	}
	if got := s.run(s.remote, "git", "diff", "--name-only", "main", "bot/catalog-snapshot"); got != "internal/catalog/models_dev_snapshot.json" {
		s.t.Errorf("changed files: %q", got)
	}
}

func TestCatalogSyncWithoutAChange(t *testing.T) {
	s := newCatalogSync(t, syncBefore, "[]", "[]")
	if calls, _ := s.sync(); calls != "" || s.branch() != "an earlier run" {
		t.Errorf("wrote %q, branch %q", calls, s.branch())
	}
	s = newCatalogSync(t, syncBefore, "["+syncIssue+"]", "[]")
	calls, texts := s.sync()
	if strings.Count(calls, "\n") != 2 || !strings.Contains(calls, "api repos/owner/repo/issues/7/comments ") || !strings.Contains(calls, "PATCH repos/owner/repo/issues/7 -f state=closed") {
		t.Errorf("the open issue must get a comment and be closed: %q", calls)
	}
	if !strings.Contains(texts, "nothing to update") || s.branch() != "an earlier run" {
		t.Errorf("text %q, branch %q", texts, s.branch())
	}
}

func TestCatalogSyncProposesAChange(t *testing.T) {
	s := newCatalogSync(t, syncAfter, "[]", "[]")
	s.run(s.folder, "cp", "/dev/null", "README") // a change that is not for the commit
	calls, texts := s.sync()
	s.checkProposal()
	if strings.Count(calls, "\n") != 2 || !strings.HasPrefix(calls, "api repos/owner/repo/issues -f title=Update the bundled models.dev snapshot ") || !strings.Contains(calls, "PATCH repos/owner/repo/issues/12 ") {
		t.Errorf("the issue must be opened, then get its number: %q", calls)
	}
	for _, want := range []string{"input: 1 → 3 (+200.0%)", "https://github.example/owner/repo/compare/main...bot/catalog-snapshot?expand=1", "`Closes #12`", "https://github.example/owner/repo/actions/runs/5"} {
		if !strings.Contains(texts, want) {
			t.Errorf("no %q in:\n%s", want, texts)
		}
	}
}

func TestCatalogSyncUpdatesItsIssue(t *testing.T) {
	s := newCatalogSync(t, syncAfter, "["+syncIssue+"]", "[]")
	calls, texts := s.sync()
	s.checkProposal()
	if strings.Count(calls, "\n") != 1 || !strings.Contains(calls, "PATCH repos/owner/repo/issues/7 ") || !strings.Contains(texts, "`Closes #7`") {
		t.Errorf("calls %q, texts:\n%s", calls, texts)
	}
}

// A push would replace reviewed commits and the fixes of a maintainer.
func TestCatalogSyncLeavesTheBranchOfAnOpenPullRequest(t *testing.T) {
	for issues, want := range map[string]string{
		"[" + syncIssue + "]": "api repos/owner/repo/issues/7/comments ",
		"[]":                  "api repos/owner/repo/issues -f title=",
	} {
		s := newCatalogSync(t, syncAfter, issues, "["+syncPull+"]")
		calls, texts := s.sync()
		if s.branch() != "an earlier run" {
			t.Errorf("replaced the branch with %q", s.branch())
		}
		if strings.Count(calls, "\n") != 1 || !strings.HasPrefix(calls, want) || !strings.Contains(texts, "pull request #9 is open from it") {
			t.Errorf("calls %q, texts:\n%s", calls, texts)
		}
	}
}

// Anybody can open an issue with the same title, or a pull request from a branch
// of the same name in a fork.
func TestCatalogSyncIgnoresWhatOthersOpened(t *testing.T) {
	issues := `[` + strings.Replace(syncIssue, "github-actions[bot]", "github-actions", 1) + `,` +
		strings.Replace(syncIssue, "Update", "Please update", 1) + `,` +
		strings.Replace(syncIssue, `"number":7`, `"number":8,"pull_request":{}`, 1) + `]`
	pulls := `[` + strings.Replace(syncPull, "owner/repo", "somebody/repo", 1) + `,{"number":10,"head":{"ref":"bot/catalog-snapshot","repo":null}},` + strings.Replace(syncPull, "bot/catalog-snapshot", "other", 1) + `]`
	s := newCatalogSync(t, syncAfter, issues, pulls)
	calls, _ := s.sync()
	s.checkProposal()
	if strings.Count(calls, "\n") != 2 || strings.Contains(calls, "issues/7") || strings.Contains(calls, "issues/8") || !strings.Contains(calls, "issues/12") {
		t.Errorf("calls %q", calls)
	}
}

func TestCatalogSyncFailsWithoutAnEffect(t *testing.T) {
	for name, breakIt := range map[string]func(*catalogSync){
		"no models.dev": func(s *catalogSync) { s.run(s.fake, "rm", "prices.json") },
		"refused input": func(s *catalogSync) { s.write("api.json", "{}") },
		"no summary":    func(s *catalogSync) { s.run(s.folder, "cp", "/dev/null", "internal/catalog/models_dev_snapshot.json") },
	} {
		s := newCatalogSync(t, syncAfter, "["+syncIssue+"]", "[]")
		breakIt(s)
		out, err := s.script("build")
		if err == nil {
			t.Errorf("%s: the build passes:\n%s", name, out)
		}
		// The workflow stops here. The second step refuses the leftovers as well.
		if out, err := s.script("publish"); err == nil {
			t.Errorf("%s: published:\n%s", name, out)
		}
		if s.read("calls") != "" || s.branch() != "an earlier run" {
			t.Errorf("%s: wrote %q, branch %q", name, s.read("calls"), s.branch())
		}
	}
	s := newCatalogSync(t, syncAfter, "["+syncIssue+"]", "[]")
	s.write("gh-fails", "")
	if out, err := s.script("build"); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := s.script("publish"); err == nil || s.branch() != "an earlier run" {
		t.Errorf("GitHub does not answer: error %v, branch %q\n%s", err, s.branch(), out)
	}
}

// The runner obeys a line of the log that starts with "::", and the generator
// prints names from models.dev as they are.
func TestCatalogSyncLogGivesNoCommands(t *testing.T) {
	s := newCatalogSync(t, strings.ReplaceAll(syncAfter, "model-1", `x\n::error::evil`), "[]", "[]")
	s.write("prices.json", strings.Replace(s.read("prices.json"), `"price":3`, `"price":0`, 1))
	for _, broken := range []bool{false, true} {
		if broken {
			s.write("api.json", "{}")
		}
		out, err := s.script("build")
		if (err != nil) != broken {
			t.Fatalf("build: %v\n%s", err, out)
		}
		if !broken && !strings.Contains(out, "\n::error::evil") {
			t.Fatalf("the test has no such line:\n%s", out)
		}
		marks := regexp.MustCompile(`(?s)^::stop-commands::([0-9a-f]{32})\n.*\n::([0-9a-f]{32})::\n$`).FindStringSubmatch(out)
		if marks == nil || marks[1] != marks[2] {
			t.Errorf("commands are not off for the whole log:\n%s", out)
		}
	}
}
