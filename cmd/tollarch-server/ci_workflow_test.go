package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// A tag must run the same workflow from the same commit, with no alternate
// path to the job that has permission to publish.
func TestReleaseRequiresMainCIGate(t *testing.T) {
	read := func(name string, dst any) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := yaml.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}

	var ci struct {
		On map[string]struct {
			Branches []string
			Types    []string
		}
		Jobs map[string]struct {
			If    string
			Needs []string
		}
	}
	read("ci.yml", &ci)
	for _, event := range []string{"workflow_call", "workflow_dispatch", "push", "pull_request"} {
		if _, ok := ci.On[event]; !ok {
			t.Errorf("ci.yml cannot run on %s", event)
		}
	}
	for _, event := range []string{"push", "pull_request"} {
		if branches := ci.On[event].Branches; !slices.Equal(branches, []string{"main"}) {
			t.Errorf("ci.yml %s branches = %q, want main", event, branches)
		}
	}
	types := ci.On["pull_request"].Types
	slices.Sort(types)
	if !slices.Equal(types, []string{"opened", "ready_for_review", "reopened", "synchronize"}) {
		t.Errorf("unexpected pull request triggers %q", types)
	}
	check := ci.Jobs["check-main"]
	if check.If != "always()" {
		t.Error("check-main must also run on drafts and after failed or skipped jobs")
	}
	for _, part := range []string{"web", "static", "test-packages", "test-gateway-1", "test-gateway-2", "test-gateway-3", "test-gateway-4", "multi-replica", "image"} {
		if _, ok := ci.Jobs[part]; !ok || !slices.Contains(check.Needs, part) {
			t.Errorf("check-main does not require %s", part)
		} else if ci.Jobs[part].If != "github.event_name != 'pull_request' || !github.event.pull_request.draft" {
			t.Errorf("%s must run on main, release tags and non-draft pull requests", part)
		}
	}

	var release struct {
		On map[string]struct {
			Tags []string
		}
		Permissions map[string]string
		Jobs        map[string]struct {
			Uses, Needs, If string
			Permissions     map[string]string
		}
	}
	read("release.yml", &release)
	if len(release.On) != 1 || !slices.Equal(release.On["push"].Tags, []string{"v*.*.*", "!*-*"}) {
		t.Error("only release tags should trigger publication")
	}
	gate, publish := release.Jobs["gate"], release.Jobs["release"]
	if gate.Uses != "./.github/workflows/ci.yml" || gate.If != "" || publish.Needs != "gate" || publish.If != "" {
		t.Error("release must depend on successful completion of this commit's ci.yml")
	}
	if len(gate.Permissions) != 0 || len(release.Permissions) != 1 || release.Permissions["contents"] != "read" {
		t.Error("the release gate must inherit read-only contents access")
	}
}
