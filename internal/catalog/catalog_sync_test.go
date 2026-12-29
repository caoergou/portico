package catalog

import (
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	syncIssue = `{"number":7,"title":"Update the bundled models.dev snapshot","user":{"login":"github-actions[bot]"}}`
	// A gh that knows only the calls that the script should make: every argument,
	// their number and their order. Anything else fails the test: see newCatalogSync.
	// It keeps the list of open issues, as GitHub does.
	fakeGH = `#!/usr/bin/env bash
set -euo pipefail
work=$RUNNER_TEMP/catalog
call=$(printf '[%s]' "${@//$work/WORK}")
refuse() { echo "$1: $call" >>"$FAKE/refused"; exit 1; }
[ "${GH_TOKEN:-}" = secret ] || refuse "no token"
fails() { if [ -e "$FAKE/$1-fails" ]; then echo "HTTP 502" >&2; exit 1; fi; }
change() { jq -c "$1" "$FAKE/issues" >"$FAKE/issues.new" && mv "$FAKE/issues.new" "$FAKE/issues"; }
if [ $# = 5 ] && [[ $call == '[api][--paginate][repos/owner/repo/issues?state=open&per_page=100][--jq]['* ]]; then
  fails read
  jq -r "$5" "$FAKE/issues"
  exit
fi
if [ "$call" = '[api][repos/owner/repo/issues][-f][title=Update the bundled models.dev snapshot][-F][body=@WORK/text.md][--jq][.number]' ]; then
  fails write
  change '. + [{number: 12, title: "Update the bundled models.dev snapshot", user: {login: "github-actions[bot]"}}]'
  cp "$work/text.md" "$FAKE/text"
  echo open >>"$FAKE/calls"
  echo 12
  exit
fi
for n in 7 12; do
  case $call in
    "[api][-X][PATCH][repos/owner/repo/issues/$n][-F][body=@WORK/text.md][--silent]") what=edit ;;
    "[api][repos/owner/repo/issues/$n/comments][-F][body=@WORK/text.md][--silent]") what=comment ;;
    "[api][-X][PATCH][repos/owner/repo/issues/$n][-f][state=closed][-f][state_reason=completed][--silent]") what=close ;;
    *) continue ;;
  esac
  fails write
  fails "$what"
  if [ "$what" = close ]; then change "map(select(.number != $n))"; else cp "$work/text.md" "$FAKE/text"; fi
  echo "$what $n" >>"$FAKE/calls"
  exit
done
refuse "not a call of the script"
`
	// The generator reads a recorded answer in place of models.dev.
	fakePython = `#!/usr/bin/env bash
case $1 in
  *gen_catalog_snapshot.py) exec "$PYTHON" "$@" --input "$FAKE/api.json" --prices-input "$FAKE/prices.json" --captured-at 2026-12-29 ;;
esac
exec "$PYTHON" "$@"
`
	botName, botEmail = "github-actions[bot]", "41898282+github-actions[bot]@users.noreply.github.com"
	branchRef         = "refs/heads/bot/catalog-snapshot"
	madeByTheRun      = "chore(catalog): update the models.dev snapshot to 2026-12-29"
	snapshotFile      = "internal/catalog/models_dev_snapshot.json"
)

type syncStep struct {
	Uses, Run string
	With, Env map[string]string
}

type syncWorkflow struct {
	Permissions map[string]string
	Env         map[string]string
	Jobs        map[string]struct {
		Permissions map[string]string
		Env         map[string]string
		Steps       []syncStep
	}
}

func readSyncWorkflow(t *testing.T) (syncWorkflow, string) {
	t.Helper()
	raw, err := os.ReadFile("../../.github/workflows/catalog-sync.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow syncWorkflow
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	return workflow, string(raw)
}

func readSteps(t *testing.T) []syncStep {
	t.Helper()
	workflow, _ := readSyncWorkflow(t)
	return workflow.Jobs["sync"].Steps
}

// catalogSync is a repository on a git server that takes a push only with the
// token, and what GitHub answers about issues. The bundled price is 1.
type catalogSync struct {
	t                  *testing.T
	fake, remote, seed string
	url                string
	env                []string
	steps              []syncStep
	runs               int

	mu sync.Mutex
	// The two moments in which somebody else can be faster than a push: before
	// git asks for the branches, and after that.
	beforePush, duringPush func()
}

func (s *catalogSync) once(f *func()) {
	s.mu.Lock()
	run := *f
	*f = nil
	s.mu.Unlock()
	if run != nil {
		run()
	}
}

func newCatalogSync(t *testing.T) *catalogSync {
	t.Helper()
	root := t.TempDir()
	s := &catalogSync{t: t, fake: root + "/fake", remote: root + "/server/owner/repo", seed: root + "/seed"}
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
		if strings.Contains(r.URL.String(), "git-receive-pack") {
			if user, password, _ := r.BasicAuth(); user != "x-access-token" || password != "secret" {
				w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodGet {
				s.once(&s.beforePush)
			} else {
				s.once(&s.duringPush)
			}
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	s.url = server.URL + "/owner/repo"
	s.env = append(os.Environ(), "FAKE="+s.fake, "PYTHON="+python, "PATH="+s.fake+"/bin:"+os.Getenv("PATH"),
		"HOME="+root, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GH_TOKEN=", "GITHUB_TOKEN=", "RUNNER_TEMP="+s.fake+"/temp",
		"GITHUB_REPOSITORY=owner/repo", "GITHUB_SERVER_URL="+server.URL, "GITHUB_RUN_ID=5")
	s.write("bin/gh", fakeGH)
	s.write("bin/python3", fakePython)
	s.write("temp/x", "")
	s.write("issues", "[]")
	s.write("api.json", `{"lab":{"name":"Lab","models":{"model-1":{"name":"One"}}}}`)
	s.upstream(1)
	s.steps = readSteps(t)

	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	s.run(root, "mkdir", "-p", s.seed+"/scripts", s.seed+"/internal/catalog")
	for _, script := range []string{"gen_catalog_snapshot.py", "catalog_snapshot_diff.py", "catalog_sync.sh"} {
		s.run(here, "cp", "../../scripts/"+script, s.seed+"/scripts")
	}
	s.run(here, "cp", "free_models.json", s.seed+"/internal/catalog")
	s.run(s.seed, "python3", "scripts/gen_catalog_snapshot.py")
	s.run(s.seed, "git", "init", "-q", "-b", "main")
	s.run(s.seed, "git", "config", "user.name", "y")
	s.run(s.seed, "git", "config", "user.email", "y@example.com")
	s.run(s.seed, "git", "add", ".")
	s.run(s.seed, "git", "commit", "-q", "-m", "main")
	s.run(root, "git", "init", "-q", "--bare", "-b", "main", s.remote)
	s.run(s.seed, "git", "push", "-q", s.remote, "main")
	t.Cleanup(func() {
		if refused := s.read("refused"); refused != "" {
			t.Errorf("gh got a call that it must not get: %s", refused)
		}
	})
	return s
}

// upstream sets the price that models.dev answers.
func (s *catalogSync) upstream(price int) {
	s.t.Helper()
	s.write("prices.json", fmt.Sprintf(`{"lab":{"models":{"model-1":{"type":"chat","name":"One","cost":{"text":{"input":{"price":%d},"output":{"price":2}}}}}}}`, price))
}

// commit writes a price and a day into the snapshot of the seed.
func (s *catalogSync) commit(price int, day, subject string) {
	s.t.Helper()
	path := s.seed + "/" + snapshotFile
	raw, err := os.ReadFile(path)
	if err != nil {
		s.t.Fatal(err)
	}
	raw = regexp.MustCompile(`"i":[0-9]+`).ReplaceAll(raw, fmt.Appendf(nil, `"i":%d`, price))
	raw = regexp.MustCompile(`"captured_at":"[^"]*"`).ReplaceAll(raw, []byte(`"captured_at":"`+day+`"`))
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.run(s.seed, "git", "commit", "-q", "--allow-empty", "-am", subject)
}

// land puts a price on main.
func (s *catalogSync) land(price int, day string) {
	s.t.Helper()
	s.run(s.seed, "git", "switch", "-q", "main")
	s.commit(price, day, "main")
	s.run(s.seed, "git", "push", "-q", s.remote, "main")
}

// propose makes the branch at main, with a price in one commit.
func (s *catalogSync) propose(price int) {
	s.t.Helper()
	s.run(s.seed, "git", "switch", "-q", "-C", "proposal", "main")
	s.commit(price, "2026-12-25", "a proposal")
	s.push()
}

func (s *catalogSync) push() {
	s.t.Helper()
	s.run(s.seed, "git", "push", "-qf", s.remote, "HEAD:"+branchRef)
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

func (s *catalogSync) read(name string) string {
	raw, err := os.ReadFile(filepath.Join(s.fake, name))
	if err != nil && !os.IsNotExist(err) {
		s.t.Fatal(err)
	}
	return string(raw)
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

// try runs the steps of the workflow as they are written there, in a new
// checkout, up to the first that fails. It returns the output of each.
func (s *catalogSync) try() ([]string, error) {
	s.t.Helper()
	s.runs++
	folder := fmt.Sprintf("%s/checkout-%d", s.fake, s.runs)
	depth := []string{"clone", "-q", "--depth=1"}
	if s.steps[0].With["fetch-depth"] == "0" {
		depth = []string{"clone", "-q"}
	}
	s.run(s.fake, "git", append(depth, s.url, folder)...)
	s.write("calls", "")
	s.write("text", "")
	var logs []string
	for _, step := range s.steps[1:] {
		args := []string{"GH_TOKEN="}
		for name, value := range step.Env {
			args = append(args, name+"="+strings.ReplaceAll(value, "${{ github.token }}", "secret"))
		}
		out, err := s.command(folder, "env", append(args, "bash", "-e", "-c", step.Run)...)
		logs = append(logs, out)
		if err != nil {
			return logs, err
		}
	}
	return logs, nil
}

// sync is a run that must pass. It returns the writes to GitHub, the last text
// of the issue or comment, and the log.
func (s *catalogSync) sync() (calls, text, log string) {
	s.t.Helper()
	logs, err := s.try()
	log = strings.Join(logs, "")
	if err != nil {
		s.t.Fatalf("%v\n%s", err, log)
	}
	return s.read("calls"), s.read("text"), log
}

// tip is the last commit of the branch, or nothing.
func (s *catalogSync) tip() string {
	s.t.Helper()
	return s.run(s.remote, "git", "for-each-ref", "--format=%(objectname)", branchRef)
}

func (s *catalogSync) deleteBranch() {
	s.t.Helper()
	s.run(s.remote, "git", "update-ref", "-d", branchRef)
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

// Row 2 of the table in CONTRIBUTING.md, and then row 3.
func TestCatalogSyncMakesTheBranchOnce(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	if calls, _, _ := s.sync(); calls != "" || s.tip() != "" {
		t.Fatalf("nothing differs: calls %q, branch %q", calls, s.tip())
	}
	s.upstream(3)
	calls, text, log := s.sync()
	tip := s.tip()
	if got := s.run(s.remote, "git", "log", "--format=%an <%ae> %P %s", "main.."+branchRef); got != botName+" <"+botEmail+"> "+s.run(s.remote, "git", "rev-parse", "main")+" "+madeByTheRun {
		t.Errorf("the branch must be main and one commit: %q", got)
	}
	if got := s.run(s.remote, "git", "diff", "--name-only", "main", branchRef); got != snapshotFile {
		t.Errorf("changed files: %q", got)
	}
	if calls != "open\n" {
		t.Errorf("calls %q", calls)
	}
	contains(t, log, "input: 1 → 3 (+200.0%)")
	contains(t, text, "input: 1 → 3 (+200.0%)", "`"+tip[:7], "/owner/repo/compare/main...bot/catalog-snapshot?expand=1", "Write `Closes #` with the number of this issue",
		"/owner/repo/actions/runs/5", "/owner/repo/branches/all?query=bot/catalog-snapshot", "do not merge", "Squash and merge")
	if regexp.MustCompile("Closes #[0-9<]").MatchString(text) {
		t.Errorf("the text has a number or a gap for it:\n%s", text)
	}
	// GitHub takes 65,536 characters, and the list may have 60,000 bytes.
	if around := len(text) - len(s.read("temp/catalog/summary.md")); around > 5_000 {
		t.Errorf("%d bytes around the list", around)
	}

	// models.dev moves on, then back to what main has. The branch waits, and so does its text.
	for _, price := range []int{4, 1} {
		s.upstream(price)
		calls, text, log = s.sync()
		if s.tip() != tip || calls != "edit 12\n" {
			t.Errorf("models.dev at %d: calls %q, branch replaced: %t", price, calls, s.tip() != tip)
		}
		contains(t, text, "input: 1 → 3 (+200.0%)")
		contains(t, log, "input: 1 → 3 (+200.0%)")
		if strings.Contains(text+log, "→ 4") {
			t.Errorf("the report is not about the branch:\n%s", text)
		}
	}
}

// Nothing about a branch makes a run change it: not its author, not its last
// commit, not a pull request. The fake gh refuses a question about those.
func TestCatalogSyncNeverChangesABranch(t *testing.T) {
	t.Parallel()
	forged := func(s *catalogSync) {
		s.run(s.seed, "git", "-c", "user.name="+botName, "-c", "user.email="+botEmail, "commit", "-q", "--amend", "--reset-author", "-m", madeByTheRun)
		s.push()
	}
	for name, tc := range map[string]struct {
		make func(*catalogSync)
		when string
	}{
		"of somebody else":        {func(s *catalogSync) { s.propose(5) }, "before the run"},
		"signed as this workflow": {func(s *catalogSync) { s.propose(5); forged(s) }, "before the run"},
		"with a correction": {func(s *catalogSync) {
			s.propose(5)
			s.run(s.seed, "git", "commit", "-q", "--allow-empty", "-m", "a correction")
			s.push()
		}, "before the run"},
		"made before the push": {func(s *catalogSync) { s.propose(5) }, "before the push"},
		"made during the push": {func(s *catalogSync) { s.propose(5) }, "during the push"},
	} {
		s := newCatalogSync(t)
		s.upstream(3)
		tip := ""
		somebody := func() { tc.make(s); tip = s.tip() }
		switch tc.when {
		case "before the run":
			somebody()
		case "before the push":
			s.beforePush = somebody
		case "during the push":
			s.duringPush = somebody
		}
		calls, text, _ := s.sync()
		if tip == "" || s.tip() != tip {
			t.Errorf("%s: the branch was at %q and is at %q", name, tip, s.tip())
		}
		if calls != "open\n" {
			t.Errorf("%s: calls %q", name, calls)
		}
		contains(t, text, "input: 1 → 5 (+400.0%)", "`"+tip[:7])
	}

	// A branch without a commit of its own: an ordinary push would move it forward.
	s := newCatalogSync(t)
	s.upstream(3)
	s.beforePush = func() { s.run(s.remote, "git", "update-ref", branchRef, "main") }
	s.sync()
	if s.tip() != s.run(s.remote, "git", "rev-parse", "main") {
		t.Error("a push moved the branch of somebody else")
	}
}

// Row 3 of the table in CONTRIBUTING.md. main can get another price while the
// branch waits. The pull request still shows the change from where the branch left
// main, and so do the issue and the log, whatever models.dev has.
func TestCatalogSyncReportsTheBranchAndNotMain(t *testing.T) {
	t.Parallel()
	for _, upstream := range []int{4, 9} {
		s := newCatalogSync(t)
		base := s.run(s.remote, "git", "rev-parse", "main")
		s.propose(3)
		tip := s.tip()
		s.land(4, "2026-12-26")
		s.upstream(upstream)
		calls, text, log := s.sync()
		if calls != "open\n" || s.tip() != tip {
			t.Errorf("calls %q, branch replaced: %t", calls, s.tip() != tip)
		}
		contains(t, text, "`"+tip[:7], "`"+base[:7])
		for _, report := range []string{text, log} {
			contains(t, report, "input: 1 → 3 (+200.0%)")
			if strings.Contains(report, "input: 4") || strings.Contains(report, "→ 9") {
				t.Errorf("compared with the end of main or models.dev:\n%s", report)
			}
		}
	}
}

// The issue says 1 → 3, the run makes a branch with 1 → 2, and GitHub refuses
// the text. Whatever happens in between, the next run writes the text again.
func TestCatalogSyncRepairsAnIssueThatFailed(t *testing.T) {
	t.Parallel()
	for name, issues := range map[string]string{"old text": "[" + syncIssue + "]", "no issue": "[]"} {
		s := newCatalogSync(t)
		s.write("issues", issues)
		s.upstream(2)
		s.write("write-fails", "")
		if logs, err := s.try(); err == nil || s.read("calls") != "" || s.tip() == "" {
			t.Fatalf("%s: the run must fail after the push: %v\n%s", name, err, logs)
		}
		s.run(s.fake, "rm", "write-fails")
		tip := s.tip()
		calls, text, _ := s.sync()
		if want := map[string]string{"old text": "edit 7\n", "no issue": "open\n"}[name]; calls != want || s.tip() != tip {
			t.Errorf("%s: calls %q, want %q, branch replaced: %t", name, calls, want, s.tip() != tip)
		}
		contains(t, text, "input: 1 → 2 (+100.0%)")
	}
}

// Row 1: there is no branch, and main has the data of models.dev.
func TestCatalogSyncClosesTheIssueWithoutABranch(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	s.write("issues", "["+syncIssue+"]")
	// The issue stays open when GitHub refuses that part, and the next run closes it.
	s.write("close-fails", "")
	if _, err := s.try(); err == nil || s.read("calls") != "comment 7\n" {
		t.Errorf("the run must fail: %v, calls %q", err, s.read("calls"))
	}
	s.run(s.fake, "rm", "close-fails")
	calls, text, _ := s.sync()
	if calls != "comment 7\nclose 7\n" || s.tip() != "" || strings.Contains(text, "--delete") {
		t.Errorf("calls %q, branch %q, text %q", calls, s.tip(), text)
	}
	contains(t, text, "there is nothing to update")
	if calls, _, _ := s.sync(); calls != "" {
		t.Errorf("no issue is open: calls %q", calls)
	}
}

// mainHasHad gives the ways in which main has had the data of the branch, which has
// the price 3. Each returns the price that main has now and the commit that had it.
// A squash leaves the branch where it was, so git alone does not know about it.
func mainHasHad() map[string]func(*catalogSync) (int, string) {
	land := func(s *catalogSync, price int, day string) string {
		s.land(price, day)
		return s.run(s.remote, "git", "rev-parse", "main")
	}
	return map[string]func(*catalogSync) (int, string){
		"squash":                 func(s *catalogSync) (int, string) { return 3, land(s, 3, "2026-12-25") },
		"same data, another day": func(s *catalogSync) (int, string) { return 3, land(s, 3, "2026-12-28") },
		"main went on": func(s *catalogSync) (int, string) {
			commit := land(s, 3, "2026-12-25")
			s.land(4, "2026-12-27")
			s.land(5, "2026-12-28")
			return 5, commit
		},
		"main went back": func(s *catalogSync) (int, string) {
			commit := land(s, 3, "2026-12-25")
			s.land(1, "2026-12-28")
			return 1, commit
		},
		"no change on the branch": func(s *catalogSync) (int, string) {
			s.run(s.remote, "git", "update-ref", branchRef, "main")
			return 1, s.run(s.remote, "git", "rev-parse", "main")
		},
	}
}

// Row 4: main has had the data of the branch, and has the data of models.dev.
func TestCatalogSyncClosesTheIssueWhenMainHasHadTheBranch(t *testing.T) {
	t.Parallel()
	for name, land := range mainHasHad() {
		s := newCatalogSync(t)
		s.propose(3)
		price, commit := land(s)
		tip := s.tip()
		s.write("issues", "["+syncIssue+"]")
		s.upstream(price)
		calls, text, _ := s.sync()
		if calls != "comment 7\nclose 7\n" || s.tip() != tip {
			t.Errorf("%s: calls %q, branch replaced: %t", name, calls, s.tip() != tip)
		}
		contains(t, text, "there is nothing to update", "`"+tip[:7], "`"+commit[:7], "git push origin --delete bot/catalog-snapshot")
		if calls, _, _ := s.sync(); calls != "" {
			t.Errorf("%s, no issue is open: calls %q", name, calls)
		}
	}
}

// Row 5: main has had the data of the branch, and models.dev has other data. The
// branch keeps the workflow from a proposal, and nobody would know.
func TestCatalogSyncAsksToDeleteABranchThatMainHasHad(t *testing.T) {
	t.Parallel()
	for name, land := range mainHasHad() {
		for issues, want := range map[string]string{"[]": "open\n", "[" + syncIssue + "]": "edit 7\n"} {
			s := newCatalogSync(t)
			s.propose(3)
			_, commit := land(s)
			tip := s.tip()
			s.write("issues", issues)
			s.upstream(9)
			calls, text, log := s.sync()
			if calls != want || s.tip() != tip {
				t.Errorf("%s: calls %q, want %q, branch replaced: %t", name, calls, want, s.tip() != tip)
			}
			contains(t, text, "Please delete the branch [`bot/catalog-snapshot`]", "ends with commit `"+tip[:7], "commit [`"+commit[:7], "makes no new proposal while it exists",
				"models.dev differs from the snapshot on `main` now", "\ngit push origin --delete bot/catalog-snapshot\n", "the next run makes a new branch and writes the new proposal into this issue")
			if strings.Contains(text+log, "input: ") || strings.Contains(text+log, "nothing left") {
				t.Errorf("%s: says more than it knows:\n%s\n%s", name, text, log)
			}
		}
	}
}

func TestCatalogSyncProposesAgainAfterTheBranchIsDeleted(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	s.propose(3)
	s.land(3, "2026-12-25")
	s.upstream(9)
	if calls, text, _ := s.sync(); calls != "open\n" || !strings.Contains(text, "Please delete the branch") {
		t.Fatalf("calls %q, text:\n%s", calls, text)
	}
	for _, price := range []int{9, 10} { // the second time, a proposal was waiting
		s.deleteBranch()
		s.upstream(price)
		calls, text, _ := s.sync()
		if calls != "edit 12\n" {
			t.Errorf("the proposal belongs into the same issue: calls %q", calls)
		}
		if got := s.run(s.remote, "git", "log", "--format=%an %s", "main.."+branchRef); got != botName+" "+madeByTheRun {
			t.Errorf("the new branch: %q", got)
		}
		contains(t, text, fmt.Sprintf("input: 3 → %d ", price))
		if strings.Contains(text, "Please delete") {
			t.Errorf("the old text is still there:\n%s", text)
		}
	}
}

// What cannot be computed is neither "the same" nor "different".
func TestCatalogSyncFailsWhenItCannotCompare(t *testing.T) {
	t.Parallel()
	inSeed := func(args ...string) func(*catalogSync) {
		return func(s *catalogSync) { s.run(s.seed, args[0], args[1:]...) }
	}
	step := func(i int, shell string) func(*catalogSync) {
		return func(s *catalogSync) { s.steps[i].Run += "\n" + strings.ReplaceAll(shell, "REMOTE", s.remote) }
	}
	for name, tc := range map[string]struct {
		branch, setup func(*catalogSync)
		want          string
	}{
		"no snapshot on the branch": {inSeed("git", "rm", "-q", snapshotFile), nil, "there is no snapshot in commit "},
		"no JSON on the branch":     {inSeed("cp", "scripts/catalog_sync.sh", snapshotFile), nil, "cannot be compared with the one in commit "},
		"no common commit":          {inSeed("git", "switch", "-q", "--orphan", "other"), nil, "it has no commit in common with main"},
		"history is cut off":        {nil, func(s *catalogSync) { s.steps[0].With = nil }, "does not have the whole history of main"},
		"no snapshot on main for a time": {nil, func(s *catalogSync) {
			s.run(s.seed, "git", "switch", "-q", "main")
			s.run(s.seed, "git", "rm", "-q", snapshotFile)
			s.run(s.seed, "git", "commit", "-q", "-m", "gone")
			s.run(s.seed, "git", "checkout", "-q", "HEAD~1", "--", snapshotFile)
			s.land(1, "2026-12-26")
		}, "there is no snapshot in commit "},
		"nothing to fetch from":         {nil, step(2, `mv "REMOTE" "REMOTE.gone"`), "main could not be fetched"},
		"branch goes between two steps": {nil, step(2, `git push -q "REMOTE" --delete `+branchRef), "the branch is not there"},
	} {
		s := newCatalogSync(t)
		s.write("issues", "["+syncIssue+"]")
		s.upstream(3)
		s.propose(3)
		if tc.branch != nil {
			tc.branch(s)
			s.run(s.seed, "git", "commit", "-q", "--allow-empty", "-am", "broken")
			s.push()
		}
		s.steps = append([]syncStep{}, s.steps...)
		if tc.setup != nil {
			tc.setup(s)
		}
		logs, err := s.try()
		if err == nil || len(logs) != 3 || s.read("calls") != "" {
			t.Errorf("%s: error %v after %d steps, calls %q", name, err, len(logs), s.read("calls"))
		}
		contains(t, logs[len(logs)-1], "Cannot describe the branch bot/catalog-snapshot: ", tc.want, "No issue was changed")
	}
}

// The steps with the token hand files on. They run nothing that is in them.
func TestCatalogSyncTakesFilesAsData(t *testing.T) {
	t.Parallel()
	const evil = `$(touch "$FAKE/evil"); touch "$FAKE/evil"`
	s := newCatalogSync(t)
	s.upstream(3)
	s.write("evil-text", evil)
	s.steps = append([]syncStep{}, s.steps...)
	s.steps[1].Run += "\ncp \"$FAKE/evil-text\" \"$RUNNER_TEMP/catalog/message\""
	s.steps[3].Run += "\ncp \"$FAKE/evil-text\" \"$RUNNER_TEMP/catalog/text.md\""
	_, text, _ := s.sync()
	if got := s.run(s.remote, "git", "log", "-1", "--format=%s", branchRef); got != evil || text != evil {
		t.Errorf("commit %q, text %q", got, text)
	}
	for i, name := range map[int]string{1: "upstream", 3: "action"} {
		s.deleteBranch()
		s.steps = append([]syncStep{}, readSteps(t)...)
		s.steps[i].Run += "\ncp \"$FAKE/evil-text\" \"$RUNNER_TEMP/catalog/" + name + "\""
		if _, err := s.try(); err == nil || s.read("calls") != "" {
			t.Errorf("%s: error %v, calls %q", name, err, s.read("calls"))
		}
	}
	if _, err := os.Stat(s.fake + "/evil"); err == nil {
		t.Error("a step ran what a file says")
	}
}

func TestCatalogSyncFailsWithoutAnEffect(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		step    int // the one that fails
		breakIt func(*catalogSync)
	}{
		"no models.dev": {1, func(s *catalogSync) { s.run(s.fake, "rm", "prices.json") }},
		"refused input": {1, func(s *catalogSync) { s.write("api.json", "{}") }},
		"GitHub refuses the push": {2, func(s *catalogSync) {
			hook := s.remote + "/hooks/pre-receive"
			s.write("hook", "#!/bin/sh\nexit 1\n")
			s.run(s.fake, "mkdir", "-p", s.remote+"/hooks")
			s.run(s.fake, "cp", "hook", hook)
		}},
	} {
		s := newCatalogSync(t)
		s.write("issues", "["+syncIssue+"]")
		s.upstream(3)
		tc.breakIt(s)
		if logs, err := s.try(); err == nil || len(logs) != tc.step || s.read("calls") != "" || s.tip() != "" {
			t.Errorf("%s: error %v in step %d, calls %q, branch %q\n%s", name, err, len(logs), s.read("calls"), s.tip(), logs)
		}
	}
	// The issues cannot be read: a second issue would be wrong.
	s := newCatalogSync(t)
	s.upstream(3)
	s.write("read-fails", "")
	if logs, err := s.try(); err == nil || s.read("calls") != "" {
		t.Errorf("error %v, calls %q\n%s", err, s.read("calls"), logs)
	}
}

// Anybody can open an issue with the same title.
func TestCatalogSyncIgnoresIssuesOfOthers(t *testing.T) {
	t.Parallel()
	for name, issue := range map[string]string{
		"another author": strings.Replace(syncIssue, "github-actions[bot]", "github-actions", 1),
		"another title":  strings.Replace(syncIssue, "Update", "Please update", 1),
		"a pull request": strings.Replace(syncIssue, `"number":7`, `"number":7,"pull_request":{}`, 1),
	} {
		s := newCatalogSync(t)
		s.write("issues", "["+issue+"]")
		s.upstream(3)
		if calls, _, _ := s.sync(); calls != "open\n" {
			t.Errorf("%s: calls %q", name, calls)
		}
	}
}

// The steps that read data from models.dev have no token: not in their
// environment, and not in the checkout, where actions/checkout leaves it by default.
func TestCatalogSyncWorkflowKeepsTheTokenFromTheData(t *testing.T) {
	t.Parallel()
	workflow, raw := readSyncWorkflow(t)
	job := workflow.Jobs["sync"]
	if len(workflow.Jobs) != 1 || len(job.Steps) != 5 || len(workflow.Env)+len(job.Env) != 0 || workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Fatalf("workflow %+v", workflow)
	}
	if p := job.Permissions; len(p) != 2 || p["contents"] != "write" || p["issues"] != "write" {
		t.Errorf("permissions %v", p)
	}
	if with := job.Steps[0].With; with["persist-credentials"] != "false" || with["ref"] != "main" {
		t.Errorf("checkout %v", with)
	}
	for i, want := range []struct {
		step  string
		token bool
	}{{"build", false}, {"branch", true}, {"describe", false}, {"issue", true}} {
		step := job.Steps[i+1]
		if step.Run != "bash scripts/catalog_sync.sh "+want.step+` "$RUNNER_TEMP/catalog"` {
			t.Errorf("step %d runs %q", i+1, step.Run)
		}
		if want.token && (len(step.Env) != 1 || step.Env["GH_TOKEN"] != "${{ github.token }}") || !want.token && len(step.Env) != 0 {
			t.Errorf("%s: environment %v", want.step, step.Env)
		}
	}
	if got := strings.Count(raw, "github.token") + strings.Count(raw, "secrets."); got != 2 {
		t.Errorf("the token is named %d times", got)
	}
}

// The runner obeys a line of the log that starts with "::", and the generator
// prints names from models.dev as they are.
func TestCatalogSyncLogGivesNoCommands(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	s.upstream(0)
	s.write("prices.json", strings.ReplaceAll(s.read("prices.json"), "model-1", `x\n::error::evil`))
	good, err := s.try()
	if err != nil {
		t.Fatalf("%v\n%s", err, good)
	}
	contains(t, good[0], "\n::error::evil")
	s.write("api.json", "{}")
	broken, err := s.try()
	if err == nil {
		t.Fatal("the generator takes an empty answer")
	}
	for name, log := range map[string]string{"build": good[0], "describe": good[2], "build that fails": broken[0]} {
		marks := regexp.MustCompile(`(?s)^::stop-commands::([0-9a-f]{32})\n.*\n::([0-9a-f]{32})::\n$`).FindStringSubmatch(log)
		if marks == nil || marks[1] != marks[2] {
			t.Errorf("%s: commands are not off for the whole log:\n%s", name, log)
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
	takeOver, remove := blocks[0][1], blocks[1][1]
	const correct = "echo corrected > test && git add test && git -c user.name=y -c user.email=y@example.com commit -q -m 'a correction'\n"
	if strings.Count(takeOver, "# correct the test and commit it, then:\n") != 1 {
		t.Fatalf("commands:\n%s", takeOver)
	}
	s := newCatalogSync(t)
	s.upstream(3)
	_, text, _ := s.sync()
	for _, line := range strings.Split(strings.TrimSpace(takeOver+remove), "\n") {
		contains(t, text, strings.TrimSpace(line)) // the issue has the same commands
	}
	tip := s.tip()
	for _, depth := range []string{"--no-single-branch", "--depth=1"} {
		clone := s.fake + "/clone" + depth
		s.run(s.fake, "git", "clone", "-q", depth, s.url, clone)
		s.run(clone, "git", "config", "credential.helper", `!f() { echo username=x-access-token; echo password=secret; }; f`)
		// Twice: the second time with an old local branch of the same name.
		for range 2 {
			s.run(clone, "bash", "-ec", strings.Replace(takeOver, "# correct the test and commit it, then:\n", correct, 1))
			if got := s.run(s.remote, "git", "log", "-1", "--format=%s %P", branchRef); got != "a correction "+tip {
				t.Fatalf("%s: branch %q", depth, got)
			}
			s.run(clone, "git", "switch", "-q", "main")
			s.run(clone, "git", "branch", "-f", "bot/catalog-snapshot", "main")
			s.run(s.remote, "git", "update-ref", branchRef, tip)
		}
		s.run(clone, "bash", "-ec", remove)
		if s.tip() != "" {
			t.Errorf("%s: the branch is still there", depth)
		}
		s.run(s.remote, "git", "update-ref", branchRef, tip)
	}
}
