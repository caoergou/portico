package meter

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestTaskLedgerUpgradeAndRefusalImport(t *testing.T) {
	dir := t.TempDir()
	state, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := NewWithStore(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.Record(Row{RequestID: "legacy", User: "alice", Status: "denied", Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := state.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	hash := strings.Repeat("a", 64)
	lines := []string{
		`{"time":"2026-12-01T00:00:00Z","user":"alice","request_id":"refused","capability":"model:managed/a","status":"denied","price_source":"no_egress","microdollars":0,"session_source":"header","session_key_hash":"` + hash + `"}`,
		`{"time":"2026-12-01T00:00:01Z","user":"alice","request_id":"missing","capability":"model:managed/a","status":"denied"}`,
	}
	ledger, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, rawLine := range lines {
		var r Row
		if err := json.Unmarshal([]byte(rawLine), &r); err != nil {
			t.Fatal(err)
		}
		if err := ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"legacy", "refused", "missing"} {
		rows, err := ledger.QueryHistory(t.Context(), UsageFilter{RequestID: id})
		if err != nil || len(rows) != 1 {
			t.Fatalf("%s: %+v %v", id, rows, err)
		}
		enc, err := json.Marshal(rows[0])
		if err != nil {
			t.Fatal(err)
		}
		row := rows[0]
		if id == "refused" {
			if !strings.Contains(string(enc), hash) || !strings.Contains(string(enc), `"session_source":"header"`) || row.Microdollars == nil || *row.Microdollars != 0 || row.CostPending || row.PriceSource != "no_egress" {
				t.Fatalf("lost task refusal: %s", enc)
			}
		} else if strings.Contains(string(enc), "session_") || row.Microdollars != nil {
			t.Fatalf("invented task or cost: %s", enc)
		}
	}
}

func TestTaskLedgerPendingSettlementAndRecovery(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	hash := strings.Repeat("b", 64)
	seedMeterSlot(t, st, "tollarch/coding", "alpha", 0, 3)
	id, err := ledger.BeginAttempt(ctx, AttemptIntent{RequestID: "started", UserID: "alice", Capability: "model:managed/alpha", RequestedModel: "tollarch/coding", SlotRevision: 3, SessionSource: "header", SessionKeyHash: hash})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := ledger.QueryHistory(ctx, UsageFilter{RequestID: "started"})
	if err != nil || len(pending) != 1 || pending[0].SessionKeyHash != hash || pending[0].Status != "pending" {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	if err := ledger.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "ok", Capability: "model:managed/beta"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: "interrupted", UserID: "alice", SessionSource: "header", SessionKeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Record(Row{RequestID: "rejected", User: "alice", Status: "denied", SessionSource: "header", SessionKeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	restored, err := NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.QueryUsageHistory(ctx, access.UsageFilter{UserID: "alice"})
	if err != nil || len(rows) != 3 {
		t.Fatalf("restart: %v, %v", rows, err)
	}
	states := map[string]string{"started": "ok", "interrupted": "unknown", "rejected": "denied"}
	for _, row := range rows {
		if row.SessionKeyHash != hash || row.SessionSource != "header" || row.Status != states[row.RequestID] || row.RequestID == "started" && (row.SlotRevision != 3 || row.Capability != "model:managed/beta") {
			t.Fatalf("restart: %+v", row)
		}
		delete(states, row.RequestID)
	}
	if len(states) != 0 {
		t.Fatalf("missing: %v", states)
	}
	recent := mustRecent(t, restored, "alice", 10)
	if len(recent) != 3 {
		t.Fatalf("missing recent data: %v", recent)
	}
	for _, row := range recent {
		if row.SessionKeyHash != hash || row.SessionSource != "header" {
			t.Fatalf("rehydrated: %+v", row)
		}
	}
}
