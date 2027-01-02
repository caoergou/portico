package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestTestGoScriptFailsWhenDiscoveryExitsNonZero(t *testing.T) {
	scriptPath, err := filepath.Abs(filepath.Join("..", "..", "scripts", "test_go.sh"))
	if err != nil {
		t.Fatalf("resolve test_go.sh: %v", err)
	}

	writeStub := func(dir, name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatalf("write stub %s: %v", name, err)
		}
		return p
	}

	run := func(t *testing.T, part, goListExit, goListOut, testListExit, testListOut string) (int, string) {
		t.Helper()
		work := t.TempDir()
		binDir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(work, "internal", "gateway"), 0o755); err != nil {
			t.Fatalf("mkdir internal/gateway: %v", err)
		}

		gatewayStub := fmt.Sprintf(`#!/bin/sh
if [ "${1-}" = "-test.list" ]; then
  printf '%%b' %q
  exit %s
fi
printf '=== RUN   TestOne\n--- PASS: TestOne (0.00s)\n=== RUN   TestTwo\n--- PASS: TestTwo (0.00s)\nPASS\n'
exit 0
`, testListOut, testListExit)
		gatewayStubPath := writeStub(binDir, "gateway-stub", gatewayStub)

		goStub := fmt.Sprintf(`#!/bin/sh
if [ "${1-}" = "list" ]; then
  printf '%%b' %q
  exit %s
fi
if [ "${1-}" = "test" ]; then
  shift
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -o)
        cp %q "$2"
        chmod 755 "$2"
        exit 0
        ;;
    esac
    shift
  done
  exit 0
fi
exit 0
`, goListOut, goListExit, gatewayStubPath)
		writeStub(binDir, "go", goStub)

		cmd := exec.Command("sh", scriptPath)
		cmd.Dir = work
		cmd.Env = []string{
			"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"PART=" + part,
			"SHARDS=1",
			"SHARD_JOBS=1",
		}
		out, err := cmd.CombinedOutput()
		if err == nil {
			return 0, string(out)
		}
		exitErr, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("run test_go.sh: %v", err)
		}
		return exitErr.ExitCode(), string(out)
	}

	cases := []struct {
		name         string
		part         string
		goListExit   string
		goListOut    string
		testListExit string
		testListOut  string
		wantZero     bool
	}{
		{
			name:         "happy path",
			part:         "all",
			goListExit:   "0",
			goListOut:    "example.com/tollarch/cmd/tollarch-server\nexample.com/tollarch/internal/gateway\n",
			testListExit: "0",
			testListOut:  "TestOne\nTestTwo\n",
			wantZero:     true,
		},
		{
			name:         "go list partial output exits 7 PART=others",
			part:         "others",
			goListExit:   "7",
			goListOut:    "example.com/tollarch/cmd/tollarch-server\n",
			testListExit: "0",
			testListOut:  "TestOne\nTestTwo\n",
			wantZero:     false,
		},
		{
			name:         "go list partial output exits 7 PART=all",
			part:         "all",
			goListExit:   "7",
			goListOut:    "example.com/tollarch/cmd/tollarch-server\n",
			testListExit: "0",
			testListOut:  "TestOne\nTestTwo\n",
			wantZero:     false,
		},
		{
			name:         "gateway.test -test.list partial output exits 7 PART=gateway",
			part:         "gateway",
			goListExit:   "0",
			goListOut:    "example.com/tollarch/cmd/tollarch-server\nexample.com/tollarch/internal/gateway\n",
			testListExit: "7",
			testListOut:  "TestOne\nTestTwo\n",
			wantZero:     false,
		},
		{
			name:         "gateway.test -test.list partial output exits 7 PART=all",
			part:         "all",
			goListExit:   "0",
			goListOut:    "example.com/tollarch/cmd/tollarch-server\nexample.com/tollarch/internal/gateway\n",
			testListExit: "7",
			testListOut:  "TestOne\nTestTwo\n",
			wantZero:     false,
		},
		{
			name:         "gateway.test -test.list empty output exits non-zero",
			part:         "gateway",
			goListExit:   "0",
			goListOut:    "example.com/tollarch/cmd/tollarch-server\nexample.com/tollarch/internal/gateway\n",
			testListExit: "0",
			testListOut:  "",
			wantZero:     false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := run(t, tc.part, tc.goListExit, tc.goListOut, tc.testListExit, tc.testListOut)
			if tc.wantZero && code != 0 {
				t.Fatalf("expected exit 0, got %d:\n%s", code, out)
			}
			if !tc.wantZero && code == 0 {
				t.Fatalf("expected non-zero exit when lister failed, got 0:\n%s", out)
			}
		})
	}

	t.Run("go list empty output exits non-zero", func(t *testing.T) {
		code, out := run(t, "others", "0", "", "0", "TestOne\nTestTwo\n")
		if code == 0 {
			t.Fatalf("expected non-zero exit for empty package list, got 0:\n%s", out)
		}
		if !strings.Contains(out, "no packages outside") {
			t.Fatalf("expected clear empty-package error, got:\n%s", out)
		}
	})
}

// A Go timeout prints the stacks of a test that hangs. It has to come before the
// limit of the CI job, with room for the setup and the build before the tests.
func TestPackageTimeoutComesBeforeTheJobLimit(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "scripts", "test_go.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\s*go test \$race -timeout (\d+)m `).FindSubmatch(script)
	if m == nil {
		t.Fatal("test_go.sh sets no timeout in minutes for the other packages")
	}
	timeout, _ := strconv.Atoi(string(m[1]))
	raw, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var ci struct {
		Jobs map[string]struct {
			Limit int `yaml:"timeout-minutes"`
		}
	}
	if err := yaml.Unmarshal(raw, &ci); err != nil {
		t.Fatal(err)
	}
	if limit := ci.Jobs["test-packages"].Limit; timeout > limit-10 {
		t.Fatalf("go test stops after %dm, the job after %dm: want at least 10m between them", timeout, limit)
	}
}
