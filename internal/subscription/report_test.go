package subscription

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	since, end, expiry := now.Add(-2*time.Hour), now.Add(3*time.Hour), now.Add(time.Hour)
	used, firstUsed, total := 65.0, 45.0, 100.0
	n := 2
	r := Report{Plugin: "example.usage", Resource: "team", State: "ok", Observed: now, ValidUntil: expiry, Overage: "unknown",
		Windows: []Window{{ID: "short", Kind: "fixed", Unit: "credits", Start: &since, End: &end, Used: &used, Total: &total}},
		Resets:  []Grant{{ID: "gift", Count: &n, Covers: []string{"short"}, Expires: &expiry}}}
	previous := r
	previous.Observed = now.Add(-30 * time.Minute)
	previous.Windows = append([]Window{}, r.Windows...)
	previous.Windows[0].Used = &firstUsed
	if !r.valid(now) {
		t.Fatal("unusable fixture")
	}
	s := r.Snapshot(previous, now)
	w := s.Windows[0]
	if *s.Count != 2 || *w.Remaining != 35 || *w.Pace != 25 || *w.Rate != 40 || !w.Exhaustion.Equal(now.Add(52*time.Minute+30*time.Second)) {
		t.Fatalf("balance=%+v", w)
	}
	if s := r.Snapshot(previous, expiry); s.State != "stale" || s.Count != nil || s.Windows != nil {
		t.Fatal("stale reported as usable")
	}
	r.ValidUntil = end.Add(time.Hour)
	s = r.Snapshot(previous, end)
	if !s.Windows[0].Expired || s.Windows[0].Remaining != nil || *s.Count != 0 {
		t.Fatal("expiry misrepresented")
	}
	r.Resets = append(r.Resets, r.Resets...)
	if r.valid(now) {
		t.Fatal("double counted grant")
	}
	r.Resets = nil
	r.Windows[0].Kind = "rolling"
	r.Windows[0].Start = nil
	r.Windows[0].End = nil
	s = r.Snapshot(previous, now)
	if !r.valid(now) || s.Count != nil || s.Windows[0].Pace != nil || s.Windows[0].Rate != nil {
		t.Fatal("invented reset or prediction")
	}
	r.Windows[0].Used = nil
	if r.valid(now) {
		t.Fatal("missing quantity")
	}
}

func TestSourceScope(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	r := Report{Plugin: "example.usage", Resource: "team", State: "reauth", Observed: now, ValidUntil: now.Add(time.Minute), Overage: "unknown"}
	data, _ := json.Marshal(r)
	if err := os.WriteFile(filepath.Join(dir, "reports", "team.usage.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var samples Samples
	if got, err := samples.Read(dir, "team", "example.usage", "team", now); err != nil || got.State != "reauth" || got.Count != nil {
		t.Fatalf("expected reauth: %+v", got)
	}
	for _, pair := range [][3]string{{"../team", "example.usage", "team"}, {"team", "example.usage", "other"}, {"team", "other.usage", "team"}} {
		if _, err := samples.Read(dir, pair[0], pair[1], pair[2], now); err == nil {
			t.Fatalf("wrong source accepted %v", pair)
		}
	}
	if _, err := samples.Read(dir, "missing", "example.usage", "team", now); !errors.Is(err, ErrReportUnreadable) {
		t.Fatalf("missing report err = %v, want ErrReportUnreadable", err)
	}
	if _, err := samples.Read(dir, "../team", "example.usage", "team", now); errors.Is(err, ErrReportUnreadable) || err == nil {
		t.Fatalf("invalid source err = %v, want invalid (not ErrReportUnreadable)", err)
	}
}

func TestAvailableResets(t *testing.T) {
	now := time.Now()
	yes, no := true, false
	n, other := 2, 1
	r := Report{State: "ok", ValidUntil: now.Add(time.Hour), Resets: []Grant{
		{Count: &n, Available: &yes, Covers: []string{"monthly", "daily"}},
		{Count: &other, Available: &no}, {Count: &other, Expires: &now},
	}}
	s := r.Snapshot(Report{}, now)
	if s.Available == nil || *s.Available != 2 || *s.Count != 3 {
		t.Fatalf("incorrect reset summary: %+v", s)
	}
	r.Resets[1].Available = nil
	if s := r.Snapshot(Report{}, now); s.Available != nil || *s.Count != 3 {
		t.Fatalf("unknown availability turned into a count: %+v", s)
	}
	r.Resets = []Grant{}
	if s := r.Snapshot(Report{}, now); s.Available == nil || *s.Available != 0 {
		t.Fatal("reported zero should remain zero")
	}
	r.Resets = nil
	if s := r.Snapshot(Report{}, now); s.Available != nil {
		t.Fatal("missing report became a count")
	}
}

func TestSubscriptionReportsKeepIndependentCountersAndDeadlines(t *testing.T) {
	now := time.Now().UTC()
	end := now.Add(30 * time.Second)
	used, total := 2.0, 10.0
	for _, tc := range []struct{ kind, unit string }{
		{"resetting", "input-tokens"}, {"resetting", "images"}, {"expiring", "credits"},
	} {
		t.Run(tc.kind+"-"+tc.unit, func(t *testing.T) {
			w := Window{ID: "one", Kind: tc.kind, Unit: tc.unit, Used: &used, Total: &total, End: &end}
			r := Report{Plugin: "reader.usage", Resource: "account", State: "ok", Observed: now, ValidUntil: now.Add(time.Minute), Overage: "unknown", Windows: []Window{w}}
			if !r.valid(now) {
				t.Fatal("rejected a reported allowance with a known end and unknown start")
			}
			b := r.Snapshot(Report{}, now).Windows[0]
			if b.Remaining == nil || *b.Remaining != 8 || b.Pace != nil || b.Rate != nil || b.Exhaustion != nil || b.Start != nil || b.Next != nil {
				t.Fatalf("invented a period or a rate: %+v", b)
			}
			if b := r.Snapshot(Report{}, end).Windows[0]; !b.Expired || b.Remaining != nil {
				t.Fatalf("retained old capacity: %+v", b)
			}
			for _, mutate := range []func(*Window){
				func(w *Window) { w.End = nil }, func(w *Window) { w.Start = &now }, func(w *Window) { w.Total = nil }, func(w *Window) { w.Next = &end },
			} {
				r.Windows[0] = w
				mutate(&r.Windows[0])
				if r.valid(now) {
					t.Fatal("accepted a malformed deadline")
				}
			}
		})
	}
}
