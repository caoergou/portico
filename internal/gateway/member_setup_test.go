package gateway

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func checkMemberSetup(t *testing.T, e *env, key string, want bool) {
	t.Helper()
	code, daily, _ := e.do("GET", "/portal/api/usage/daily", key, nil)
	if got := daily["has_external_request"]; code != http.StatusOK || got != want {
		t.Errorf("member daily status %d, has_external_request = %v, want %v", code, got, want)
	}
}

func TestMemberSetupCountsAnyClientOutsideTheConsole(t *testing.T) {
	for _, agent := range []string{"openai-python/1.0", "anthropic-sdk/2.0", "custom-tool", ""} {
		t.Run(agent, func(t *testing.T) {
			e := setup(t)
			// Even a trial authenticated by a key on the demo profile is a
			// console request. Its User-Agent cannot turn it into a tool.
			callFrom(t, e, "192.0.2.1", agent, "kb", "/portal/api/try/chat/completions", echoChat, 200)
			callFrom(t, e, "192.0.2.1", agent, "kb", "/portal/api/try", `{"model":"mock/echo"}`, 200)
			checkMemberSetup(t, e, "kb", false)
			external := callFrom(t, e, "192.0.2.1", agent, "kb", "/v1/chat/completions", echoChat, 200)
			checkMemberSetup(t, e, "kb", true)
			if got := listRequests(t, e, "client=Tollarch"); len(got.Rows) != 2 {
				t.Errorf("console filter returned %d rows, want both trials", len(got.Rows))
			} else {
				for _, row := range got.Rows {
					if row.ClientIP != "192.0.2.1" || agent == "openai-python/1.0" && row.ClientVersion != "1.0" {
						t.Errorf("lost source details on console trial: address %q, version %q", row.ClientIP, row.ClientVersion)
					}
				}
			}
			if agent == "openai-python/1.0" {
				got := requestIDs(listRequests(t, e, "client=openai-sdk").Rows)
				if len(got) != 1 || got[0] != external {
					t.Errorf("SDK filter returned %v, want only %s", got, external)
				}
			}
		})
	}
}

func TestMemberSetupDistinguishesPortalAndExternalSkillReads(t *testing.T) {
	e := setup(t)
	for _, path := range []string{"/portal/api/skills/demo-skill", "/v1/skills/demo-skill"} {
		if code, _, _ := e.do("GET", path, "ka", nil); code != http.StatusOK {
			t.Fatalf("%s status %d", path, code)
		}
		e.g.Bus.Wait()
		checkMemberSetup(t, e, "ka", path == "/v1/skills/demo-skill")
	}
}

func TestMemberSetupUsesAllPersonalHistory(t *testing.T) {
	e := setup(t)
	record := func(user, key, capability, status string, at time.Time) {
		t.Helper()
		if err := e.g.Ledger.Record(meter.Row{RequestID: newID(), User: user, KeyID: key,
			Time: at, Capability: capability, Status: status}); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	checkMemberSetup(t, e, "kb", false)
	record("alice", "elsewhere", "model:a", "ok", now)
	record("bob", "own", "model:a", "denied", now)
	record("bob", "own", "model:a", "error", now)
	record("bob", "own", "model:a", "unknown", now)
	record("bob", "own", meter.ProbeCapability+"test", "ok", now)
	record("bob", "", "model:a", "ok", now)
	checkMemberSetup(t, e, "kb", false)
	record("bob", "revoked", "model:a", "ok", now.AddDate(0, -3, 0))
	for range 6 {
		record("bob", "", "model:a", "ok", now)
	}
	checkMemberSetup(t, e, "kb", true)
}

func TestMemberSetupDoesNotGuessOnLedgerFailure(t *testing.T) {
	e := setup(t)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
	fail := false
	if err := e.g.Ledger.AttachStore(unreadableStore{e.g.Access.Store(), &fail}); err != nil {
		t.Fatal(err)
	}
	callFrom(t, e, "192.0.2.1", "curl/8", "kb", "/portal/api/try", `{"model":"mock/echo"}`, 200)
	checkMemberSetup(t, e, "kb", false)
	callFrom(t, e, "192.0.2.1", "Tollarch", "kb", "/v1/chat/completions", echoChat, 200)
	checkMemberSetup(t, e, "kb", true)
	fail = true
	code, daily, _ := e.do("GET", "/portal/api/usage/daily", "kb", nil)
	if _, present := daily["has_external_request"]; code != http.StatusServiceUnavailable || present {
		t.Fatalf("ledger failure returned status %d, verdict present = %t", code, present)
	}
}
