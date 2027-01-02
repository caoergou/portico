package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestTaskRequestSettlementAndDenial(t *testing.T) {
	e := limitsFixture(t)
	const marker = "local-private-task-510"
	a := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Tollarch-Session-Id") != "" {
			t.Error("task header forwarded upstream")
		}
		w.WriteHeader(429)
	})
	b := slotRoute(t, e, "beta", 2_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":0}`, 200)
	send := func(key, header, body string, want int) meter.LedgerEvent {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+key)
		if header != "" {
			r.Header.Set(header, marker)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != want {
			t.Fatalf("request %d want %d: %s", w.Code, want, w.Body)
		}
		row := limitsLedgerEvent(t, e, w)
		raw, err := json.Marshal(row)
		if err != nil || strings.Contains(string(raw), marker) || strings.Contains(w.Body.String(), marker) {
			t.Fatal("raw marker in ledger or response")
		}
		return row
	}
	first := send("kb", "X-Tollarch-Session-Id", slotChat, 200)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"beta","fallback_models":[],"revision":1}`, 200)
	second := send("kb", "X-Tollarch-Run-Id", slotChat, 200)
	if len(first.SessionKeyHash) != 64 || first.SessionSource != "header" || second.SessionKeyHash != first.SessionKeyHash || first.RequestID == second.RequestID || second.SlotRevision != 2 || first.SlotRevision != 1 || first.Capability != "model:managed/beta" || first.Microdollars == nil || *first.Microdollars != 36 {
		t.Fatalf("session or billing lost on fallback: %+v %+v", first, second)
	}
	denied := send("kc", "X-Tollarch-Session-Id", slotChat, 403)
	if len(denied.SessionKeyHash) != 64 || denied.SessionSource != "header" || denied.SessionKeyHash == first.SessionKeyHash || denied.Microdollars == nil || *denied.Microdollars != 0 || a.Load() != 1 || b.Load() != 2 {
		t.Fatalf("denied session or charge: %+v", denied)
	}
	hint := strings.Replace(slotChat, `"messages"`, `"prompt_cache_key":"`+marker+`","messages"`, 1)
	native := send("kb", "Session-Id", hint, 200)
	again := send("kb", "Session-Id", slotChat, 200)
	if native.SessionKeyHash == first.SessionKeyHash || native.SessionSource != "client_native" || len(native.SessionKeyHash) != 64 || native.SessionKeyHash != again.SessionKeyHash {
		t.Fatal("native session not isolated or unstable")
	}
	for _, body := range []string{slotChat, hint} {
		if row := send("kb", "", body, 200); row.SessionKeyHash != "" || row.SessionSource != "" || row.Microdollars == nil || *row.Microdollars == 0 {
			t.Fatalf("invented session or lost charge: %+v", row)
		}
	}
}

func TestTaskSecretFromSetup(t *testing.T) {
	e := limitsFixture(t)
	secret := strings.Repeat("s", 32)
	if err := e.g.PrepareSetup(t.Context(), t.TempDir(), secret, ""); err != nil {
		t.Fatal(err)
	}
	if e.g.traceKey != deriveTraceKey(secret) {
		t.Fatal("setup did not install persistent trace key")
	}
}
