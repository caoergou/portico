package catalog

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	syncIssue = `{"number":7,"state":"open","title":"Update the bundled models.dev snapshot","body":"old","user":{"login":"github-actions[bot]"}}`
	// A gh that knows only the calls that the script should make: every argument,
	// their number and their order. Anything else fails the test: see newCatalogSync.
	// It keeps the issues, as GitHub does, and counts a write before it answers.
	fakeGH = `#!/usr/bin/env bash
set -euo pipefail
work=$RUNNER_TEMP/catalog
call=$(printf '[%s]' "${@//$work/WORK}")
refuse() { echo "gh, $1: $call" >>"$FAKE/refused"; exit 1; }
[ "${GH_TOKEN:-}" = secret ] || refuse "no token"
fails() { if [ -e "$FAKE/$1-fails" ]; then echo "HTTP 502" >&2; exit 1; fi; }
answer() { if [ -e "$FAKE/answer-lost" ]; then echo "connection reset" >&2; exit 28; fi; exit 0; }
change() { jq -c --rawfile body "$work/text.md" "$1" "$FAKE/issues" >"$FAKE/issues.new" && mv "$FAKE/issues.new" "$FAKE/issues"; }
if [ $# = 5 ] && [[ $call == '[api][--paginate][repos/owner/repo/issues?state=open&per_page=100][--jq]['* ]]; then
  fails read
  jq 'map(select(.state == "open"))' "$FAKE/issues" | jq -r "$5"
  exit
fi
if [ "$call" = '[api][repos/owner/repo/issues][-f][title=Update the bundled models.dev snapshot][-F][body=@WORK/text.md][--silent]' ]; then
  echo open >>"$FAKE/writes"
  fails write
  change '. + [{number: 12, state: "open", title: "Update the bundled models.dev snapshot", $body, user: {login: "github-actions[bot]"}}]'
  answer
fi
for n in 7 12; do
  case $call in
    "[api][-X][PATCH][repos/owner/repo/issues/$n][-F][body=@WORK/text.md][--silent]") what=edit state=open ;;
    "[api][-X][PATCH][repos/owner/repo/issues/$n][-F][body=@WORK/text.md][-f][state=closed][-f][state_reason=completed][--silent]") what=close state=closed ;;
    *) continue ;;
  esac
  echo "$what $n" >>"$FAKE/writes"
  fails write
  change "map(if .number == $n then .body = \$body | .state = \"$state\" else . end)"
  answer
done
refuse "not a call of the script"
`
	// The one question that a run asks git. A push, or anything else, fails the test.
	fakeGit = `#!/usr/bin/env bash
if [ "$*" = "rev-parse --short HEAD" ]; then exec "$GIT" "$@"; fi
echo "git, not a call of the script: $*" >>"$FAKE/refused"
exit 1
`
	// The generator reads a recorded answer in place of models.dev. When there is a
	// file "generated", that is the new snapshot, and the generator does not run.
	fakePython = `#!/usr/bin/env bash
case $1 in
  *gen_catalog_snapshot.py)
    if [ -e "$FAKE/generated" ]; then exec cp "$FAKE/generated" "$3"; fi
    exec "$PYTHON" "$@" --input "$FAKE/api.json" --prices-input "$FAKE/prices.json" --captured-at "$(cat "$FAKE/day")" ;;
esac
exec "$PYTHON" "$@"
`
	snapshotFile  = "internal/catalog/models_dev_snapshot.json"
	stopCondition = "**If the last line is `changed=false`, stop here.** The list then says `No differences.` The snapshot is identical or differs only in the day or digests. Do not commit it or go on to step 3. The new branch stays local, with no new commit. The snapshot file may be unchanged."
	onFailure     = "Until step 3 sends your branch to GitHub, your changes are in your clone only. When a command of step 2 or 3 fails, find the cause and start again from step 2."
	secondTry     = "For a second try on the same day, give the branch another name: the commands stop when it is taken."
)

type syncStep struct {
	Uses, Run string
	With, Env map[string]string
}

type syncWorkflow struct {
	Permissions map[string]string
	Env         map[string]string
	Jobs        map[string]struct {
		If          string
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

// catalogSync is a repository whose bundled price is 1, and what models.dev and
// GitHub answer.
type catalogSync struct {
	t            *testing.T
	fake, remote string
	env          []string
	steps        []syncStep // without the checkout
	runs         int
}

func newCatalogSync(t *testing.T, issues ...string) *catalogSync {
	t.Helper()
	root := t.TempDir()
	s := &catalogSync{t: t, fake: root + "/fake", remote: root + "/remote"}
	tool := func(name string) string {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	s.env = append(os.Environ(), "FAKE="+s.fake, "PYTHON="+tool("python3"), "GIT="+tool("git"), "PATH="+s.fake+"/bin:"+os.Getenv("PATH"),
		"HOME="+root, "LC_ALL=C", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0", "GH_TOKEN=", "GITHUB_TOKEN=", "RUNNER_TEMP="+s.fake+"/temp",
		"GITHUB_REPOSITORY=owner/repo", "GITHUB_SERVER_URL=https://github.example", "GITHUB_RUN_ID=5")
	s.write("bin/python3", fakePython)
	s.write("run/gh", fakeGH)
	s.write("run/git", fakeGit)
	s.write("temp/x", "")
	s.write("day", "2026-12-24")
	s.write("issues", "["+strings.Join(issues, ",")+"]")
	s.write("api.json", `{"lab":{"name":"Lab","models":{"model-1":{"name":"One"}}}}`)
	s.upstream("1")
	workflow, _ := readSyncWorkflow(t)
	s.steps = workflow.Jobs["sync"].Steps[1:]

	here, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	s.run(root, "mkdir", "-p", s.remote+"/scripts", s.remote+"/internal/catalog")
	for _, script := range []string{"gen_catalog_snapshot.py", "catalog_snapshot_diff.py", "catalog_sync.sh"} {
		s.run(here, "cp", "../../scripts/"+script, s.remote+"/scripts")
	}
	s.run(here, "cp", "../../CONTRIBUTING.md", s.remote)
	s.run(here, "cp", "free_models.json", s.remote+"/internal/catalog")
	s.run(s.remote, "python3", "scripts/gen_catalog_snapshot.py")
	s.write("day", "2026-12-29")
	s.run(s.remote, "git", "init", "-q", "-b", "main")
	s.run(s.remote, "git", "config", "user.name", "y")
	s.run(s.remote, "git", "config", "user.email", "y@example.com")
	s.run(s.remote, "git", "add", ".")
	s.run(s.remote, "git", "commit", "-q", "-m", "first")
	s.run(s.remote, "git", "commit", "-q", "--allow-empty", "-m", "second")
	t.Cleanup(func() {
		if refused := s.read("refused"); refused != "" {
			t.Errorf("a call that no run may make: %s", refused)
		}
	})
	return s
}

// upstream sets the input price that models.dev answers.
func (s *catalogSync) upstream(price string) {
	s.t.Helper()
	s.write("prices.json", fmt.Sprintf(`{"lab":{"models":{"model-1":{"type":"chat","name":"One","cost":{"text":{"input":{"price":%s},"output":{"price":2}}}}}}}`, price))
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
	s.t.Helper()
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
// checkout, up to the first that fails. It returns the output of each. No run may
// write more than once.
func (s *catalogSync) try() ([]string, error) {
	s.t.Helper()
	s.runs++
	folder := fmt.Sprintf("%s/checkout-%d", s.fake, s.runs)
	s.run(s.fake, "git", "clone", "-q", "--depth=1", "file://"+s.remote, folder)
	s.write("writes", "")
	defer func() {
		if writes := s.read("writes"); strings.Count(writes, "\n") > 1 {
			s.t.Errorf("one run wrote more than once: %q", writes)
		}
	}()
	var logs []string
	for _, step := range s.steps {
		args := []string{"GH_TOKEN=", "PATH=" + s.fake + "/run:" + s.fake + "/bin:" + os.Getenv("PATH")}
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

// sync is a run that must pass. It returns the writes to GitHub and the log.
func (s *catalogSync) sync() (writes, log string) {
	s.t.Helper()
	logs, err := s.try()
	log = strings.Join(logs, "")
	if err != nil {
		s.t.Fatalf("%v\n%s", err, log)
	}
	return s.read("writes"), log
}

// issue returns the text and the state of an issue on GitHub.
func (s *catalogSync) issue(number int) (body, state string) {
	s.t.Helper()
	var issues []struct {
		Number      int
		Body, State string
	}
	if err := json.Unmarshal([]byte(s.read("issues")), &issues); err != nil {
		s.t.Fatal(err)
	}
	for _, issue := range issues {
		if issue.Number == number {
			return issue.Body, issue.State
		}
	}
	return "", "none"
}

// edit adds shell code to a step of this repository's workflow.
func (s *catalogSync) edit(step int, shell string) {
	s.steps = append([]syncStep{}, s.steps...)
	s.steps[step].Run += "\n" + shell
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in:\n%s", want, text)
		}
	}
}

// guideSection returns the part of CONTRIBUTING.md about the snapshot, as it stands there.
func guideSection(t *testing.T) string {
	t.Helper()
	guide, err := os.ReadFile("../../CONTRIBUTING.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(guide), "### Updating the bundled model catalog\n")
	section, _, _ = strings.Cut(section, "\n### ")
	return section
}

// guideCommands returns the blocks of commands in that part.
func guideCommands(t *testing.T) []string {
	t.Helper()
	var blocks []string
	for _, block := range regexp.MustCompile("(?s) *```bash\n(.*?) *```").FindAllStringSubmatch(guideSection(t), -1) {
		blocks = append(blocks, block[1])
	}
	if len(blocks) != 3 {
		t.Fatalf("%d blocks of commands", len(blocks))
	}
	return blocks
}

// Row 1 of the table in CONTRIBUTING.md: different, and the issue is open.
func TestCatalogSyncWritesTheCurrentListIntoTheOpenIssue(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t, syncIssue)
	for price, percent := range map[string]string{"3": "+200.0%", "4": "+300.0%"} {
		s.upstream(price)
		writes, log := s.sync()
		body, state := s.issue(7)
		if writes != "edit 7\n" || state != "open" {
			t.Errorf("writes %q, issue %s", writes, state)
		}
		want := "input: 1 → " + price + " (" + percent + ")"
		contains(t, body, want)
		contains(t, log, want)
		if strings.Count(body, "input: ") != 1 {
			t.Errorf("an old list is still there:\n%s", body)
		}
	}
}

// Row 2: different, and no issue is open. The text must do for somebody who sees
// only the issue.
func TestCatalogSyncOpensAnIssue(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t, strings.Replace(syncIssue, `"open"`, `"closed"`, 1))
	s.upstream("3")
	if writes, _ := s.sync(); writes != "open\n" {
		t.Fatalf("writes %q", writes)
	}
	if body, state := s.issue(7); body != "old" || state != "closed" {
		t.Errorf("the closed issue changed: %s, %q", state, body)
	}
	body, state := s.issue(12)
	if state != "open" {
		t.Errorf("issue %s", state)
	}
	contains(t, guideSection(t), "Tollarch")
	contains(t, body, "Tollarch", "input: 1 → 3 (+200.0%)", "It is scheduled for every Tuesday", "It does not open a pull request, because its token may only read the code and write issues",
		"at commit [`"+s.run(s.remote, "git", "rev-parse", "HEAD")[:7], "made on 2026-12-24, with a new one made from models.dev on 2026-12-29",
		"This reads models.dev again, so your list can differ from the one in this issue. Go by your list", stopCondition, onFailure, secondTry, "Step 4 also needs `make`, `jq` and the Go version",
		"A price that it already has for a later date takes effect on that date without an update", "Write `Closes #` with the number of this issue",
		"(https://github.example/owner/repo/actions/workflows/catalog-sync.yml) and press **Run workflow**", "https://github.example/owner/repo/actions/runs/5")
	for _, block := range guideCommands(t) {
		contains(t, body, "```bash\n"+block+"   ```\n")
	}
	// GitHub takes 65,536 characters, and the list may have 60,000 bytes.
	if around := len(body) - len(s.read("temp/catalog/summary.md")); around < 1_000 || around > 5_000 {
		t.Errorf("%d bytes around the list", around)
	}
}

// Row 3: the same data, and the issue is open.
func TestCatalogSyncClosesTheIssue(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t, syncIssue)
	writes, _ := s.sync()
	body, state := s.issue(7)
	if writes != "close 7\n" || state != "closed" {
		t.Errorf("writes %q, issue %s", writes, state)
	}
	contains(t, body, "There is nothing to update", "at commit [`"+s.run(s.remote, "git", "rev-parse", "HEAD")[:7], "made on 2026-12-24, has the same data as a new one made from models.dev on 2026-12-29")
	if writes, _ := s.sync(); writes != "" {
		t.Errorf("no issue is open: writes %q", writes)
	}
}

// Row 4: the same data, and no issue is open.
func TestCatalogSyncWritesNothingWithoutADifference(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	if writes, _ := s.sync(); writes != "" || s.read("issues") != "[]" {
		t.Errorf("writes %q, issues %s", writes, s.read("issues"))
	}
}

// GitHub refuses the one write. Nothing is half done, and the next run is an
// ordinary one. The fake gh knows no call that writes a comment.
func TestCatalogSyncRepeatsAWriteThatFailed(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ price, issues, writes string }{
		"close": {"1", syncIssue, "close 7\n"},
		"edit":  {"3", syncIssue, "edit 7\n"},
		"open":  {"3", "", "open\n"},
	} {
		s := newCatalogSync(t)
		s.write("issues", "["+tc.issues+"]")
		s.upstream(tc.price)
		s.write("write-fails", "")
		if logs, err := s.try(); err == nil || s.read("writes") != tc.writes || s.read("issues") != "["+tc.issues+"]" {
			t.Errorf("%s: error %v, writes %q, issues %s\n%s", name, err, s.read("writes"), s.read("issues"), logs)
		}
		s.run(s.fake, "rm", "write-fails")
		if writes, _ := s.sync(); writes != tc.writes {
			t.Errorf("%s, second run: writes %q", name, writes)
		}
	}
}

// GitHub takes the write, and its answer is lost. The run cannot know that, so it
// fails. The next one compares again and has at most one write to make.
func TestCatalogSyncStartsAnewAfterALostAnswer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		price, issues, writes string
		number                int
		then, want, state     string
	}{
		"close": {"1", syncIssue, "close 7\n", 7, "", "There is nothing to update", "closed"},
		"edit":  {"3", syncIssue, "edit 7\n", 7, "edit 7\n", "input: 1 → 4 (+300.0%)", "open"},
		"open":  {"3", "", "open\n", 12, "edit 12\n", "input: 1 → 4 (+300.0%)", "open"},
	} {
		s := newCatalogSync(t)
		s.write("issues", "["+tc.issues+"]")
		s.upstream(tc.price)
		s.write("answer-lost", "")
		logs, err := s.try()
		if body, _ := s.issue(tc.number); err == nil || s.read("writes") != tc.writes || body == "old" || body == "" {
			t.Errorf("%s: error %v, writes %q, text %q\n%s", name, err, s.read("writes"), body, logs)
		}
		s.run(s.fake, "rm", "answer-lost")
		if tc.price != "1" {
			s.upstream("4")
		}
		writes, _ := s.sync()
		body, state := s.issue(tc.number)
		if writes != tc.then || state != tc.state || strings.Count(s.read("issues"), `"number"`) != 1 {
			t.Errorf("%s, second run: writes %q, issue %s, all issues %s", name, writes, state, s.read("issues"))
		}
		contains(t, body, tc.want)
	}
}

// The write is the last command, and the log cannot stop it or fail the run.
func TestCatalogSyncDoesNotFailForItsLog(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ price, issues, writes string }{
		"close":   {"1", syncIssue, "close 7\n"},
		"edit":    {"3", syncIssue, "edit 7\n"},
		"open":    {"3", "", "open\n"},
		"nothing": {"1", "", ""},
	} {
		s := newCatalogSync(t)
		s.write("issues", "["+tc.issues+"]")
		s.upstream(tc.price)
		s.steps = append([]syncStep{}, s.steps...)
		s.steps[1].Run += " >&-" // A write to the log fails even on hosts without /dev/full.
		if logs, err := s.try(); err != nil || s.read("writes") != tc.writes {
			t.Errorf("%s: error %v, writes %q\n%s", name, err, s.read("writes"), logs)
		}
	}
	script, err := os.ReadFile("../../scripts/catalog_sync.sh")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(regexp.MustCompile(`(?m)^      gh api .* --silent\n      ;;$`).FindAllString(string(script), -1)); got != 3 {
		t.Errorf("%d of 3 writes are the last command of their case", got)
	}
}

// A run that cannot compare or cannot read the issues writes nothing: that is
// neither "the same" nor "different".
func TestCatalogSyncFailsWithoutAnEffect(t *testing.T) {
	t.Parallel()
	bundled := func(shell string) func(*catalogSync) {
		return func(s *catalogSync) {
			s.run(s.remote, "bash", "-ec", shell)
			s.run(s.remote, "git", "commit", "-q", "-am", "broken")
		}
	}
	for name, tc := range map[string]struct {
		steps   int    // that run
		says    string // in the log, so that it is known what refused
		breakIt func(*catalogSync)
	}{
		"no models.dev": {1, "gen_catalog_snapshot.py", func(s *catalogSync) { s.run(s.fake, "rm", "prices.json") }},
		"refused input": {1, "gen_catalog_snapshot.py", func(s *catalogSync) { s.write("api.json", "{}") }},
		"a field of another type": {1, "model lab/model-1 has invalid tool_call", func(s *catalogSync) {
			s.write("api.json", `{"lab":{"name":"Lab","models":{"model-1":{"name":"One","tool_call":1}}}}`)
		}},
		"no number in the new snapshot": {1, "Infinity is no number in JSON", func(s *catalogSync) {
			raw, err := os.ReadFile(s.remote + "/" + snapshotFile)
			if err != nil || strings.Count(string(raw), `"i":1,`) != 1 {
				t.Fatalf("%v, snapshot:\n%s", err, raw)
			}
			s.write("generated", strings.Replace(string(raw), `"i":1,`, `"i":Infinity,`, 1))
		}},
		"no JSON on main":           {1, "catalog_snapshot_diff.py: ", bundled("echo x >" + snapshotFile)},
		"another schema on main":    {1, "catalog_snapshot_diff.py: ", bundled("sed -i.old 's/\"schema_version\":1/\"schema_version\":2/' " + snapshotFile)},
		"no commands in the guide":  {1, "changed=true", bundled("echo x >CONTRIBUTING.md")},
		"the issues cannot be read": {2, "HTTP 502", func(s *catalogSync) { s.write("read-fails", "") }},
		"no result":                 {2, "result", func(s *catalogSync) { s.edit(0, `rm "$RUNNER_TEMP/catalog/result"`) }},
		"an unknown result":         {2, "unexpected result of the comparison", func(s *catalogSync) { s.edit(0, `echo x >"$RUNNER_TEMP/catalog/result"`) }},
	} {
		for _, issues := range []string{"[]", "[" + syncIssue + "]"} {
			s := newCatalogSync(t)
			s.write("issues", issues)
			s.upstream("3")
			tc.breakIt(s)
			if logs, err := s.try(); err == nil || len(logs) != tc.steps || !strings.Contains(logs[len(logs)-1], tc.says) || s.read("writes") != "" || s.read("issues") != issues {
				t.Errorf("%s: error %v after %d steps, writes %q\n%s", name, err, len(logs), s.read("writes"), logs)
			}
		}
	}
}

// The step with the token hands a file on. It runs nothing that is in it.
func TestCatalogSyncTakesFilesAsData(t *testing.T) {
	t.Parallel()
	const evil = `$(touch "$FAKE/evil"); touch "$FAKE/evil"`
	s := newCatalogSync(t, syncIssue)
	s.upstream("3")
	s.write("evil-text", evil)
	s.edit(0, `cp "$FAKE/evil-text" "$RUNNER_TEMP/catalog/text.md"`)
	s.sync()
	if body, _ := s.issue(7); body != evil {
		t.Errorf("text %q", body)
	}
	s.edit(0, `cp "$FAKE/evil-text" "$RUNNER_TEMP/catalog/result"`)
	if _, err := s.try(); err == nil || s.read("writes") != "" {
		t.Errorf("error %v, writes %q", err, s.read("writes"))
	}
	if _, err := os.Stat(s.fake + "/evil"); err == nil {
		t.Error("the step ran what a file says")
	}
}

// Anybody can open an issue with the same title. Of its own, a run takes the first.
func TestCatalogSyncFindsItsOwnIssue(t *testing.T) {
	t.Parallel()
	second := strings.Replace(syncIssue, `"number":7`, `"number":12`, 1)
	for name, tc := range map[string]struct{ issues, writes string }{
		"another author": {strings.Replace(syncIssue, "github-actions[bot]", "github-actions", 1), "open\n"},
		"another title":  {strings.Replace(syncIssue, "Update", "Please update", 1), "open\n"},
		"a pull request": {strings.Replace(syncIssue, `"number":7`, `"number":7,"pull_request":{}`, 1), "open\n"},
		"two of its own": {second + "," + syncIssue, "edit 7\n"},
	} {
		s := newCatalogSync(t, tc.issues)
		s.upstream("3")
		if writes, _ := s.sync(); writes != tc.writes {
			t.Errorf("%s: writes %q", name, writes)
		}
	}
}

// A run asks git for one commit and nothing else: see fakeGit, which every test
// here uses. The token could not do more either.
func TestCatalogSyncChangesNothingInTheRepository(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	refs := s.run(s.remote, "git", "for-each-ref")
	for _, price := range []string{"3", "3", "1", "1"} {
		s.upstream(price)
		s.sync()
		checkout := fmt.Sprintf("%s/checkout-%d", s.fake, s.runs)
		if got := s.run(checkout, "git", "status", "--porcelain") + s.run(checkout, "git", "log", "--format=%s"); got != "second" {
			t.Errorf("the checkout changed: %q", got)
		}
	}
	if got := s.run(s.remote, "git", "for-each-ref"); got != refs {
		t.Errorf("branches before:\n%s\nafter:\n%s", refs, got)
	}
	script, err := os.ReadFile("../../scripts/catalog_sync.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, workflow := readSyncWorkflow(t)
	for _, word := range []string{"push", "merge-base", "bot/catalog-snapshot", "/comments"} {
		if strings.Contains(string(script)+workflow, word) {
			t.Errorf("%q is in the script or the workflow", word)
		}
	}
}

// The runner evaluates the job condition before any of the tested steps run.
func TestCatalogSyncRunsOnlyInUpstream(t *testing.T) {
	workflow, _ := readSyncWorkflow(t)
	if got := workflow.Jobs["sync"].If; got != "github.repository == 'caoergou/tollarch'" {
		t.Fatalf("unexpected repository guard: %q", got)
	}
}

// The step that reads data from models.dev has no token: not in its environment,
// and not in the checkout, where actions/checkout leaves it by default.
func TestCatalogSyncWorkflowKeepsTheTokenFromTheData(t *testing.T) {
	t.Parallel()
	workflow, raw := readSyncWorkflow(t)
	job := workflow.Jobs["sync"]
	if len(workflow.Jobs) != 1 || len(job.Steps) != 3 || len(workflow.Env)+len(job.Env) != 0 || workflow.Permissions == nil || len(workflow.Permissions) != 0 {
		t.Fatalf("workflow %+v", workflow)
	}
	if p := job.Permissions; len(p) != 2 || p["contents"] != "read" || p["issues"] != "write" || strings.Contains(raw, "contents: write") {
		t.Errorf("permissions %v", p)
	}
	if with := job.Steps[0].With; len(with) != 2 || with["persist-credentials"] != "false" || with["ref"] != "main" {
		t.Errorf("checkout %v", with)
	}
	build, issue := job.Steps[1], job.Steps[2]
	if build.Run != `bash scripts/catalog_sync.sh build "$RUNNER_TEMP/catalog"` || len(build.Env) != 0 {
		t.Errorf("first step %+v", build)
	}
	if issue.Run != `bash scripts/catalog_sync.sh issue "$RUNNER_TEMP/catalog"` || len(issue.Env) != 1 || issue.Env["GH_TOKEN"] != "${{ github.token }}" {
		t.Errorf("second step %+v", issue)
	}
	if got := strings.Count(raw, "github.token") + strings.Count(raw, "secrets."); got != 1 {
		t.Errorf("the token is named %d times", got)
	}
}

// The runner obeys a line of the log that starts with "::", and the generator
// prints names from models.dev as they are.
func TestCatalogSyncLogGivesNoCommands(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	s.upstream("0")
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
	for name, log := range map[string]string{"build": good[0], "build that fails": broken[0]} {
		marks := regexp.MustCompile(`(?s)^::stop-commands::([0-9a-f]{32})\n.*\n::([0-9a-f]{32})::\n$`).FindStringSubmatch(log)
		if marks == nil || marks[1] != marks[2] {
			t.Errorf("%s: commands are not off for the whole log:\n%s", name, log)
		}
	}
}

func TestCatalogSyncGuideWithIdenticalSnapshot(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	s.write("day", "2026-12-24")
	clone := s.fake + "/identical"
	s.run(s.fake, "git", "clone", "-q", "file://"+s.remote, clone)
	out := s.run(clone, "bash", "-c", guideCommands(t)[0])
	if !strings.HasSuffix(out, "\nchanged=false") || s.run(clone, "git", "status", "--porcelain") != "" {
		t.Fatalf("expected an unchanged snapshot, got %s", out)
	}
	contains(t, guideSection(t), stopCondition)
}

// The commands of CONTRIBUTING.md, letter by letter, in both kinds of clone. Only
// models.dev, the date, "gh pr create" and the tests of the gate are not the real ones.
func TestCatalogSyncStepsOfTheGuide(t *testing.T) {
	t.Parallel()
	blocks := guideCommands(t)
	contains(t, guideSection(t), stopCondition, onFailure, secondTry, "Step 4 also needs `make`, `jq` and the Go version under [Build and run](#build-and-run)",
		"A price that the snapshot already has for a later date takes effect on that date without an update")
	s := newCatalogSync(t)
	s.write("bin/gh", "#!/bin/sh\necho \"gh $*\" >>\"$FAKE/called\"\n")
	s.write("bin/make", "#!/bin/sh\necho \"make $*\" >>\"$FAKE/called\"\n")
	s.write("bin/date", "#!/bin/sh\n[ \"$*\" = \"-u +%F\" ] && echo 2026-12-29\n")
	s.upstream("3")
	const branch = "catalog-snapshot-2026-12-29"
	for _, depth := range []string{"--no-single-branch", "--depth=1"} {
		s.write("called", "")
		clone := s.fake + "/clone" + depth
		s.run(s.fake, "git", "clone", "-q", depth, "file://"+s.remote, clone)
		s.run(clone, "git", "config", "user.name", "y")
		s.run(clone, "git", "config", "user.email", "y@example.com")

		// Only the day is new, and the text says to stop. What it says about the clone is so.
		refs := s.run(s.remote, "git", "for-each-ref")
		s.upstream("1")
		if out := s.run(clone, "bash", "-c", blocks[0]); !strings.Contains(out, "\nNo differences.\n") || !strings.HasSuffix(out, "\nchanged=false") {
			t.Errorf("%s: no difference gives:\n%s", depth, out)
		}
		state := func() string {
			return s.run(clone, "git", "branch", "--show-current") + " " + s.run(clone, "git", "log", "-1", "--format=%s") + " " + s.run(clone, "git", "status", "--porcelain")
		}
		stopped := branch + " second M " + snapshotFile
		if got := state(); got != stopped || s.run(s.remote, "git", "for-each-ref") != refs {
			t.Errorf("%s: after the stop the clone has %q, and the remote:\n%s", depth, got, s.run(s.remote, "git", "for-each-ref"))
		}

		// A second try on the same day stops at the name of the branch.
		s.upstream("3")
		if out, err := s.command(clone, "bash", "-c", blocks[0]); err == nil || !strings.Contains(out, "already exists") || state() != stopped {
			t.Errorf("%s: a second try gives %v, %q\n%s", depth, err, state(), out)
		}
		// Under another name, models.dev does not answer. Then step 2 starts again.
		named := func(suffix string) string { return strings.Replace(blocks[0], `+%F)"`, `+%F)`+suffix+`"`, 1) }
		answer := s.read("prices.json")
		s.run(s.fake, "rm", "prices.json")
		if out, err := s.command(clone, "bash", "-c", named("-2")); err == nil || s.run(s.remote, "git", "for-each-ref") != refs {
			t.Errorf("%s: without models.dev: %v\n%s", depth, err, out)
		}
		s.write("prices.json", answer)
		if out := s.run(clone, "bash", "-c", named("-3")); !strings.Contains(out, "input: 1 → 3 (+200.0%)") || !strings.HasSuffix(out, "\nchanged=true") || s.run(s.remote, "git", "for-each-ref") != refs {
			t.Errorf("%s: a difference gives:\n%s", depth, out)
		}
		s.run(clone, "bash", "-c", blocks[1])
		if got := s.run(s.remote, "git", "diff", "--name-only", "main..."+branch+"-3"); got != snapshotFile {
			t.Errorf("%s: the branch changes %q", depth, got)
		}
		s.run(clone, "bash", "-c", "echo corrected >>CONTRIBUTING.md")
		s.run(clone, "bash", "-c", blocks[2])
		if got := s.run(s.remote, "git", "log", "--format=%s", "main.."+branch+"-3"); got != "test(catalog): follow the new published prices\nchore(catalog): update the models.dev snapshot to 2026-12-29" {
			t.Errorf("%s: commits %q", depth, got)
		}
		if got := s.read("called"); got != "gh pr create --web\nmake check-tests\n" {
			t.Errorf("%s: called %q", depth, got)
		}
		s.run(s.remote, "git", "branch", "-q", "-D", branch+"-3")
	}
}

// Commands that people copy must not throw anything away: they cannot know in which
// branch or in which state of the clone somebody runs them.
func TestCatalogSyncTextsDiscardNothing(t *testing.T) {
	t.Parallel()
	s := newCatalogSync(t)
	s.upstream("3")
	s.sync()
	open, _ := s.issue(12)
	s.upstream("1")
	s.sync()
	closed, state := s.issue(12)
	if !strings.Contains(open, "How to update") || state != "closed" {
		t.Fatalf("issue %s, first text:\n%s", state, open)
	}
	for name, text := range map[string]string{"the guide": guideSection(t), "the open issue": open, "the closed issue": closed} {
		for _, command := range []string{"branch -D", "branch -d", "git restore", "git reset", "git clean", "checkout --", "--force", "--delete"} {
			if strings.Contains(text, command) {
				t.Errorf("%s has %q", name, command)
			}
		}
	}
}
