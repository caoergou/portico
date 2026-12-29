package catalog

import (
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	syncIssue = `{"number":7,"title":"Update the bundled models.dev snapshot","user":{"login":"github-actions[bot]"}}`
	syncPull  = `{"number":9,"head":{"ref":"bot/catalog-snapshot","repo":{"full_name":"owner/repo"}}}`
	// A gh that knows only the calls that the script should make, letter by letter.
	// Any other call, or one without the token, fails the test: see newCatalogSync.
	fakeGH = `#!/usr/bin/env bash
set -euo pipefail
call=${*//$WORK/WORK}
refuse() { echo "$1: $call" >>"$FAKE/refused"; exit 1; }
[ "${GH_TOKEN:-}" = secret ] || refuse "no token"
write() {
  [ ! -e "$FAKE/writes-fail" ] || { echo "HTTP 502" >&2; exit 1; }
  echo "$1" >>"$FAKE/calls"
  if [ $# -gt 1 ]; then cat "$WORK/text.md" >"$FAKE/text"; fi
}
case $call in
  "api --paginate repos/owner/repo/issues?state=open&per_page=100 --jq "*)
    [ ! -e "$FAKE/reads-fail" ] || { echo "HTTP 503" >&2; exit 1; }
    jq -r "${*: -1}" "$FAKE/issues" ;;
  "api --paginate repos/owner/repo/pulls?state=open&head=owner:bot/catalog-snapshot&per_page=100 --jq "*)
    jq -r "${*: -1}" "$FAKE/pulls"
    [ ! -e "$FAKE/meanwhile" ] || bash "$FAKE/meanwhile" >&2 ;;
  "api repos/owner/repo/issues -f title=Update the bundled models.dev snapshot -F body=@WORK/text.md --jq .number") write "open" body; echo 12 ;;
  "api -X PATCH repos/owner/repo/issues/7 -F body=@WORK/text.md --silent") write "edit 7" body ;;
  "api repos/owner/repo/issues/7/comments -F body=@WORK/text.md --silent") write "comment 7" body ;;
  "api -X PATCH repos/owner/repo/issues/7 -f state=closed -f state_reason=completed --silent") write "close 7" ;;
  *) refuse "not a call of the script" ;;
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

	botName, botEmail = "github-actions[bot]", "41898282+github-actions[bot]@users.noreply.github.com"
	branchRef         = "refs/heads/bot/catalog-snapshot"
)

// catalogSync is a checkout of main whose remote is a git server that takes a
// push only with the token, and what GitHub answers about issues and pull requests.
type catalogSync struct {
	t                          *testing.T
	fake, remote, seed, folder string
	env                        []string
}

func newCatalogSync(t *testing.T, upstream, issues, pulls string) *catalogSync {
	t.Helper()
	root := t.TempDir()
	s := &catalogSync{t: t, fake: root + "/fake", remote: root + "/server/owner/repo", seed: root + "/seed", folder: root + "/checkout"}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{"GIT_PROJECT_ROOT=" + root + "/server", "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=x"}, Stderr: io.Discard}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		if strings.Contains(r.URL.String(), "git-receive-pack") && (user != "x-access-token" || password != "secret") {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	s.env = append(os.Environ(), "FAKE="+s.fake, "WORK="+s.fake+"/work", "PYTHON="+python, "PATH="+s.fake+"/bin:"+os.Getenv("PATH"),
		"HOME="+root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GH_TOKEN=", "GITHUB_TOKEN=",
		"GITHUB_REPOSITORY=owner/repo", "GITHUB_SERVER_URL="+server.URL, "GITHUB_RUN_ID=5", "REMOTE="+s.remote, "SEED="+s.seed)
	s.write("bin/gh", fakeGH)
	s.write("bin/python3", fakePython)
	s.write("issues", issues)
	s.write("pulls", pulls)
	s.write("api.json", `{"lab":{"name":"Lab","models":{"model-1":{"name":"One"}}}}`)
	s.write("prices.json", syncBefore)

	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	s.run(root, "mkdir", "-p", s.seed+"/scripts", s.seed+"/internal/catalog")
	for _, script := range []string{"gen_catalog_snapshot.py", "catalog_snapshot_diff.py", "catalog_sync.sh"} {
		s.run(here, "cp", "../../scripts/"+script, s.seed+"/scripts")
	}
	s.run(here, "cp", "free_models.json", s.seed+"/internal/catalog")
	s.run(s.seed, "cp", "scripts/catalog_sync.sh", "README")
	s.run(s.seed, "python3", "scripts/gen_catalog_snapshot.py")
	s.run(s.seed, "git", "init", "-q", "-b", "main")
	s.run(s.seed, "git", "add", ".")
	s.commit("main", "x", "x@example.com")
	s.run(root, "git", "init", "-q", "--bare", "-b", "main", s.remote)
	s.run(s.seed, "git", "push", "-q", s.remote, "main")
	// The branch of an earlier run, which is not on top of main.
	s.run(s.seed, "git", "switch", "-q", "--orphan", "earlier")
	s.commit("an earlier run", botName, botEmail)
	s.run(s.seed, "git", "push", "-q", s.remote, "HEAD:"+branchRef)
	s.run(root, "git", "clone", "-q", "--depth=1", server.URL+"/owner/repo", s.folder)
	s.write("prices.json", upstream)
	t.Cleanup(func() {
		if refused := s.read("refused"); refused != "" {
			t.Errorf("gh got a call that it must not get: %s", refused)
		}
	})
	return s
}

func (s *catalogSync) commit(subject, name, email string) {
	s.t.Helper()
	s.run(s.seed, "git", "-c", "user.name="+name, "-c", "user.email="+email, "commit", "-q", "--allow-empty", "-m", subject)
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
		name = s.fake + "/bin/python3"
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

func (s *catalogSync) build() (string, error) {
	return s.command(s.folder, "bash", "scripts/catalog_sync.sh", "build", s.fake+"/work")
}

// publish is the only step with the token, as in the workflow.
func (s *catalogSync) publish() (string, error) {
	return s.command(s.folder, "env", "GH_TOKEN=secret", "bash", "scripts/catalog_sync.sh", "publish", s.fake+"/work")
}

// sync runs both steps and returns the writes to GitHub and the last text.
func (s *catalogSync) sync() (calls, text string) {
	s.t.Helper()
	if out, err := s.build(); err != nil {
		s.t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := s.publish(); err != nil {
		s.t.Fatalf("publish: %v\n%s", err, out)
	}
	return s.read("calls"), s.read("text")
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

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

func TestCatalogSyncWithoutAChange(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t, syncBefore, "[]", "[]")
	if calls, _ := s.sync(); calls != "" || s.branch() != "an earlier run" {
		t.Errorf("wrote %q, branch %q", calls, s.branch())
	}
	s = newCatalogSync(t, syncBefore, "["+syncIssue+"]", "[]")
	calls, text := s.sync()
	if calls != "comment 7\nclose 7\n" || !strings.Contains(text, "nothing to update") || s.branch() != "an earlier run" {
		t.Errorf("calls %q, text %q, branch %q", calls, text, s.branch())
	}
}

// The text is written once, so it asks for the number of the issue and has no
// place that a later step must fill in.
func TestCatalogSyncProposesAChangeInOneWrite(t *testing.T) {
	t.Parallel()
	for issues, want := range map[string]string{"[]": "open\n", "[" + syncIssue + "]": "edit 7\n"} {
		s := newCatalogSync(t, syncAfter, issues, "[]")
		s.run(s.folder, "cp", "/dev/null", "README") // a change that is not for the commit
		calls, text := s.sync()
		s.checkProposal()
		if calls != want {
			t.Errorf("calls %q, want %q", calls, want)
		}
		contains(t, text, "input: 1 → 3 (+200.0%)", "/owner/repo/compare/main...bot/catalog-snapshot?expand=1", "Write `Closes #` with the number of this issue",
			"/owner/repo/actions/runs/5", "bash scripts/catalog_sync.sh report", "do not merge", "Squash and merge")
		if regexp.MustCompile("Closes #[0-9<]").MatchString(text) {
			t.Errorf("the text has a number or a gap for it:\n%s", text)
		}
	}
}

func TestCatalogSyncMakesTheBranchWhenThereIsNone(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t, syncAfter, "[]", "[]")
	s.run(s.remote, "git", "update-ref", "-d", branchRef)
	if calls, _ := s.sync(); calls != "open\n" {
		t.Errorf("calls %q", calls)
	}
	s.checkProposal()
}

func TestCatalogSyncLeavesABranchThatSomebodyTookOver(t *testing.T) {
	t.Parallel()
	pushFix := `git -C "$SEED" -c user.name=y -c user.email=y@example.com commit -q --allow-empty -m "a fix" && git -C "$SEED" push -q "$REMOTE" HEAD:` + branchRef
	for name, tc := range map[string]struct {
		pulls, want string
		before      func(*catalogSync)
		tip         string
	}{
		"open pull request": {"[" + syncPull + "]", "pull request #9 is open from it.\n\n**What to do:** finish #9.", nil, "an earlier run"},
		"commit of somebody else": {"[]", "its last commit is not from this workflow.\n\n**What to do:** [open a pull request from the branch](", func(s *catalogSync) {
			s.commit("a fix", "y", "y@example.com")
			s.run(s.seed, "git", "push", "-q", s.remote, "HEAD:"+branchRef)
		}, "a fix"},
		// git keeps the author of a commit that somebody else amends.
		"amended commit": {"[]", "its last commit is not from this workflow.", func(s *catalogSync) {
			s.run(s.seed, "git", "-c", "user.name=y", "-c", "user.email=y@example.com", "commit", "-q", "--amend", "--allow-empty", "-m", "amended")
			s.run(s.seed, "git", "push", "-qf", s.remote, "HEAD:"+branchRef)
		}, "amended"},
		// The answer about pull requests is no longer true when the push starts.
		"commit during the run": {"[]", "somebody changed it during the run.\n\n**What to do:** [open a pull request from the branch](", func(s *catalogSync) { s.write("meanwhile", pushFix) }, "a fix"},
		"branch made during the run": {"[]", "somebody changed it during the run.", func(s *catalogSync) {
			s.run(s.remote, "git", "update-ref", "-d", branchRef)
			s.write("meanwhile", pushFix)
		}, "a fix"},
	} {
		for issues, call := range map[string]string{"[" + syncIssue + "]": "comment 7\n", "[]": "open\n"} {
			s := newCatalogSync(t, syncAfter, issues, tc.pulls)
			if tc.before != nil {
				tc.before(s)
			}
			calls, text := s.sync()
			if s.branch() != tc.tip {
				t.Errorf("%s: replaced the branch with %q", name, s.branch())
			}
			if calls != call {
				t.Errorf("%s: calls %q, want %q", name, calls, call)
			}
			contains(t, text, tc.want, "elete the branch", "/owner/repo/actions/runs/5")
			if hint := strings.Contains(text, "Write `Closes #` with the number of this issue"); hint != (issues == "[]") {
				t.Errorf("%s: a new issue must say how it is closed: %t\n%s", name, hint, text)
			}
		}
	}
}

// Anybody can open an issue with the same title, or a pull request from a branch
// of the same name in a fork.
func TestCatalogSyncIgnoresWhatOthersOpened(t *testing.T) {
	t.Parallel()
	for name, issue := range map[string]string{
		"another author": strings.Replace(syncIssue, "github-actions[bot]", "github-actions", 1),
		"another title":  strings.Replace(syncIssue, "Update", "Please update", 1),
		"a pull request": strings.Replace(syncIssue, `"number":7`, `"number":7,"pull_request":{}`, 1),
	} {
		s := newCatalogSync(t, syncAfter, "["+issue+"]", "[]")
		if calls, _ := s.sync(); calls != "open\n" {
			t.Errorf("%s: calls %q", name, calls)
		}
	}
	for name, pull := range map[string]string{
		"a fork":         strings.Replace(syncPull, "owner/repo", "somebody/repo", 1),
		"a deleted fork": `{"number":9,"head":{"ref":"bot/catalog-snapshot","repo":null}}`,
		"another branch": strings.Replace(syncPull, "bot/catalog-snapshot", "other", 1),
	} {
		s := newCatalogSync(t, syncAfter, "[]", "["+pull+"]")
		s.sync()
		if s.branch() == "an earlier run" {
			t.Errorf("%s keeps the branch", name)
		}
	}
}

func TestCatalogSyncFailsWithoutAnEffect(t *testing.T) {
	t.Parallel()
	for name, breakIt := range map[string]func(*catalogSync){
		"no models.dev": func(s *catalogSync) { s.run(s.fake, "rm", "prices.json") },
		"refused input": func(s *catalogSync) { s.write("api.json", "{}") },
		"no summary":    func(s *catalogSync) { s.run(s.folder, "cp", "/dev/null", "internal/catalog/models_dev_snapshot.json") },
	} {
		s := newCatalogSync(t, syncAfter, "["+syncIssue+"]", "[]")
		breakIt(s)
		if out, err := s.build(); err == nil {
			t.Errorf("%s: the build passes:\n%s", name, out)
		}
		// The workflow stops here. The second step refuses the leftovers as well.
		if out, err := s.publish(); err == nil {
			t.Errorf("%s: published:\n%s", name, out)
		}
		if s.read("calls") != "" || s.branch() != "an earlier run" {
			t.Errorf("%s: wrote %q, branch %q", name, s.read("calls"), s.branch())
		}
	}
	for name, breakIt := range map[string]func(*catalogSync){
		"GitHub does not answer": func(s *catalogSync) { s.write("reads-fail", "") },
		"GitHub refuses the push": func(s *catalogSync) {
			s.run(s.remote, "git", "config", "receive.denyNonFastForwards", "true")
		},
	} {
		s := newCatalogSync(t, syncAfter, "["+syncIssue+"]", "[]")
		breakIt(s)
		if out, err := s.build(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
		if out, err := s.publish(); err == nil || s.branch() != "an earlier run" || s.read("calls") != "" {
			t.Errorf("%s: error %v, branch %q, calls %q\n%s", name, err, s.branch(), s.read("calls"), out)
		}
	}
}

// The branch is new and the issue is not. The next run writes a whole text, also
// when somebody opened a pull request in between.
func TestCatalogSyncRepairsAnIssueThatFailed(t *testing.T) {
	t.Parallel()
	for issues, call := range map[string]string{"[]": "open\n", "[" + syncIssue + "]": "edit 7\n"} {
		s := newCatalogSync(t, syncAfter, issues, "[]")
		s.write("writes-fail", "")
		if out, err := s.build(); err != nil {
			t.Fatalf("build: %v\n%s", err, out)
		}
		if out, err := s.publish(); err == nil || s.read("calls") != "" {
			t.Fatalf("the run must fail: calls %q\n%s", s.read("calls"), out)
		}
		s.checkProposal()
		s.run(s.fake, "rm", "writes-fail")
		s.run(s.folder, "git", "reset", "-q", "--hard", "origin/main")
		calls, text := s.sync()
		s.checkProposal()
		if calls != call {
			t.Errorf("calls %q, want %q", calls, call)
		}
		contains(t, text, "input: 1 → 3 (+200.0%)")
	}
	s := newCatalogSync(t, syncAfter, "[]", "["+syncPull+"]")
	calls, text := s.sync()
	if calls != "open\n" || strings.Contains(text, "<") {
		t.Errorf("calls %q, text:\n%s", calls, text)
	}
}

// The step that reads models.dev has no token: not in its environment, and not in
// the checkout, where actions/checkout leaves it by default.
func TestCatalogSyncWorkflowKeepsTheTokenFromTheBuild(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../.github/workflows/catalog-sync.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Permissions map[string]string
		Env         map[string]string
		Jobs        map[string]struct {
			Permissions map[string]string
			Env         map[string]string
			Steps       []struct {
				Uses, Run string
				With, Env map[string]string
			}
		}
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	job := workflow.Jobs["sync"]
	if len(workflow.Jobs) != 1 || len(job.Steps) != 3 || len(workflow.Env)+len(job.Env) != 0 || workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Fatalf("workflow %+v", workflow)
	}
	if p := job.Permissions; len(p) != 3 || p["contents"] != "write" || p["issues"] != "write" || p["pull-requests"] != "read" {
		t.Errorf("permissions %v", p)
	}
	checkout, build, publish := job.Steps[0], job.Steps[1], job.Steps[2]
	if checkout.With["persist-credentials"] != "false" || checkout.With["ref"] != "main" {
		t.Errorf("checkout %+v", checkout)
	}
	if !strings.Contains(build.Run, "catalog_sync.sh build ") || len(build.Env) != 0 || strings.Contains(build.Run, "${{") {
		t.Errorf("build %+v", build)
	}
	if !strings.Contains(publish.Run, "catalog_sync.sh publish ") || len(publish.Env) != 1 || publish.Env["GH_TOKEN"] != "${{ github.token }}" {
		t.Errorf("publish %+v", publish)
	}
	if got := strings.Count(string(raw), "github.token"); got != 1 {
		t.Errorf("the token is named %d times", got)
	}

	// Without the token the push fails, so the checkout did not keep one.
	s := newCatalogSync(t, syncAfter, "[]", "[]")
	if out, err := s.command(s.folder, "git", "push", "origin", "HEAD:"+branchRef, "--force"); err == nil {
		t.Errorf("a push without the token passes:\n%s", out)
	}
}

// The runner obeys a line of the log that starts with "::", and the generator
// prints names from models.dev as they are.
func TestCatalogSyncLogGivesNoCommands(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t, strings.ReplaceAll(syncAfter, "model-1", `x\n::error::evil`), "[]", "[]")
	s.write("prices.json", strings.Replace(s.read("prices.json"), `"price":3`, `"price":0`, 1))
	for _, broken := range []bool{false, true} {
		if broken {
			s.write("api.json", "{}")
		}
		out, err := s.build()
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

// The commands of CONTRIBUTING.md, as they are written there, in both kinds of clone.
func TestCatalogSyncStepsOfTheGuide(t *testing.T) {
	t.Parallel()
	guide, err := os.ReadFile("../../CONTRIBUTING.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(guide), "### Updating the bundled model catalog\n")
	section, _, _ = strings.Cut(section, "\n### ")
	blocks := regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(section, -1)
	if len(blocks) != 2 {
		t.Fatalf("%d blocks of commands", len(blocks))
	}
	report, takeOver := blocks[0][1], blocks[1][1]
	const correct = "echo corrected > test && git add test && git -c user.name=y -c user.email=y@example.com commit -q -m 'a correction'\n"
	if strings.Count(takeOver, "# correct the test and commit it, then:\n") != 1 {
		t.Fatalf("commands:\n%s", takeOver)
	}
	for _, depth := range []string{"--no-single-branch", "--depth=1"} {
		s := newCatalogSync(t, syncAfter, "[]", "[]")
		_, text := s.sync()
		clone := s.fake + "/clone"
		s.run(s.fake, "git", "clone", "-q", depth, s.run(s.folder, "git", "remote", "get-url", "origin"), clone)
		s.run(clone, "git", "config", "credential.helper", `!f() { echo username=x-access-token; echo password=secret; }; f`)
		contains(t, s.run(clone, "bash", "-ec", report), "input: 1 → 3 (+200.0%)")
		// Twice: the second time with an old local branch of the same name.
		for range 2 {
			s.run(clone, "bash", "-ec", strings.Replace(takeOver, "# correct the test and commit it, then:\n", correct, 1))
			if s.branch() != "a correction" {
				t.Fatalf("%s: branch %q", depth, s.branch())
			}
			s.run(clone, "git", "switch", "-q", "main")
			s.run(clone, "git", "branch", "-f", "bot/catalog-snapshot", "main")
			s.run(s.remote, "git", "update-ref", branchRef, branchRef+"~1")
		}
		// The issue has the same commands.
		for _, line := range strings.Split(strings.TrimSpace(takeOver), "\n") {
			contains(t, text, strings.TrimSpace(line))
		}
	}
}
