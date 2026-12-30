package meter

import (
	"errors"
	"reflect"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSlotSettlementCapability(t *testing.T) {
	const primary, fallback = "model:managed/a", "model:managed/b"
	intent := AttemptIntent{
		RequestID: "request", UserID: "member", KeyID: "key", RequestedModel: "tollarch/coding", SlotRevision: 7,
		Capability: primary, DeploymentID: "dep-a", Plugin: "plugin-a", UpstreamModel: "up-a",
	}
	a := Attempt{ID: "a", DeploymentID: "dep-a", Plugin: "plugin-a", UpstreamModel: "up-a", HTTPStatus: 429, Status: "error"}
	b := Attempt{ID: "b", DeploymentID: "dep-b", Plugin: "plugin-b", UpstreamModel: "up-b", HTTPStatus: 200, Status: "ok"}
	charge := int64(42)
	for _, tc := range []struct {
		name       string
		settlement AttemptSettlement
		want       string
	}{
		{"fallback_sent", AttemptSettlement{
			Capability: fallback, DeploymentID: b.DeploymentID, Plugin: b.Plugin, UpstreamModel: b.UpstreamModel,
			Status: "ok", Microdollars: &charge, Currency: "USD", PriceSource: "rate_card", Attempts: []Attempt{a, b},
		}, fallback},
		{"fallback_refused", AttemptSettlement{
			Status: "error", PriceSource: "unknown", CostPending: true, Attempts: []Attempt{a},
		}, primary},
	} {
		for _, mode := range []string{"memory", "sqlite"} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				ctx := t.Context()
				s := tc.settlement
				last := s.Attempts[len(s.Attempts)-1]
				check := func(l *Ledger) {
					t.Helper()
					err := l.SettleAttempt(ctx, AttemptSettlement{ID: s.ID, Status: "unknown", Capability: "model:managed/c"})
					if !errors.Is(err, ErrAttemptAlreadySettled) {
						t.Fatalf("second settlement returned %v", err)
					}
					events, err := l.QueryHistory(ctx, UsageFilter{})
					if err != nil || len(events) != 1 {
						t.Fatalf("history = %+v, %v", events, err)
					}
					ev := events[0]
					if ev.ID != s.ID || ev.RequestID != intent.RequestID || ev.UserID != intent.UserID || ev.KeyID != intent.KeyID ||
						ev.RequestedModel != intent.RequestedModel || ev.SlotRevision != intent.SlotRevision ||
						ev.Capability != tc.want || ev.DeploymentID != last.DeploymentID || ev.Plugin != last.Plugin || ev.UpstreamModel != last.UpstreamModel ||
						ev.Status != s.Status || !reflect.DeepEqual(ev.Microdollars, s.Microdollars) || ev.CostPending != s.CostPending {
						t.Fatalf("want %s on the original slot and request, got %+v", tc.want, ev)
					}
					// Read the settled row via Recent (SQLite when attached, memory otherwise).
					rows := mustRecent(t, l, intent.UserID, 2)
					if len(rows) != 1 || rows[0].Capability != tc.want || rows[0].SlotRevision != intent.SlotRevision ||
						rows[0].MemberCapability() != "model:"+intent.RequestedModel || !reflect.DeepEqual(rows[0].Attempts, s.Attempts) {
						t.Fatalf("cached slot attribution = %+v", rows)
					}
				}
				dir := t.TempDir()
				run := func(restart bool) {
					t.Helper()
					var store LedgerStore
					if mode == "sqlite" {
						st, err := access.OpenSQLiteStore(dir)
						if err != nil {
							t.Fatal(err)
						}
						defer st.Close()
						if !restart {
							seedMeterSlot(t, st, intent.RequestedModel, "a", 0, intent.SlotRevision)
						}
						store = st
					}
					l, err := NewWithStore(store)
					if err != nil {
						t.Fatal(err)
					}
					defer l.Close()
					if !restart {
						s.ID, err = l.BeginAttempt(ctx, intent)
						if err != nil {
							t.Fatal(err)
						}
						if err := l.SettleAttempt(ctx, s); err != nil {
							t.Fatal(err)
						}
					}
					check(l)
				}
				run(false)
				if mode == "sqlite" {
					run(true)
				}
			})
		}
	}
}
