package subscription

import (
	"testing"
	"time"
)

func TestPlanAndResetTerms(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	w := &r.Windows[0]
	w.Schedule = "first_use"
	w.Timezone = "Asia/Shanghai"
	w.Unit, w.Currency = "currency", "CNY"
	w.Scope, w.Models = "model", []string{"provider/model"}
	r.DebitOrder = []string{"included", "shared", "bonus", "stop"}
	r.Origin = "provider_api"
	g := &r.Resets[0]
	g.Count, g.Usable, g.Automatic, g.Restarts, g.ConsumedAt = new(3), new(1), new(true), new(true), &now
	g.Covers = []string{"week", "short"}
	if !r.valid(now) {
		t.Fatal("valid terms refused")
	}
	s := r.Snapshot(Report{}, now)
	if *s.Count != 3 || *s.Available != 1 || len(s.Resets) != 1 || s.Origin != r.Origin || s.Windows[0].Currency != "CNY" {
		t.Fatal("lost shared grant, partial usability or provenance")
	}
	g.Expires = &now
	s = r.Snapshot(Report{}, now)
	if *s.Count != 0 || *s.Available != 0 || len(s.ExpiredGrants) != 1 || len(s.Resets) != 0 {
		t.Fatal("expired grant lost or available")
	}
	for i, bad := range []func(*Report){
		func(v *Report) { v.Windows[0].Schedule = "annual?" },
		func(v *Report) { v.Windows[0].Currency = "USD" },
		func(v *Report) { v.Windows[0].Scope = "model" },
		func(v *Report) { v.Windows[0].Scope = "tool" },
		func(v *Report) { v.Windows[0].Timezone = "Local" },
		func(v *Report) { v.Resets[0].Usable = new(2) },
		func(v *Report) { v.Resets[0].ConsumedAt = new(now.Add(time.Hour)) },
		func(v *Report) { v.DebitOrder = []string{"metered"} },
		func(v *Report) { v.DebitOrder = []string{"stop", "shared"} },
		func(v *Report) { v.Origin = "verified" },
	} {
		v := allowanceFixture(now)
		bad(&v)
		if v.valid(now) {
			t.Errorf("bad terms %d admitted", i)
		}
	}
}

func TestRollingReleaseIsNotTheWindowLength(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	w := &r.Windows[0]
	w.RollingSeconds = new(18000)
	if r.valid(now) {
		t.Fatal("accepted rolling duration on a fixed window")
	}
	w.Kind, w.Start, w.End, w.Next = "rolling", nil, nil, new(now.Add(10*time.Minute))
	if !r.valid(now) {
		t.Fatal("valid independent duration and release")
	}
	got := r.Snapshot(Report{}, now).Windows[0]
	if got.RollingSeconds == nil || *got.RollingSeconds != 18000 || got.Pace != nil || got.Next == nil || !got.Next.Equal(*w.Next) {
		t.Fatal("confused length with next release")
	}
	w.RollingSeconds = new(0)
	if r.valid(now) {
		t.Fatal("zero duration")
	}
}

func TestReportCapacityIsHalfOpen(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	w := &r.Windows[0]
	w.Kind = "bonus"
	w.Used = new(0.)
	w.Start = new(now.Add(30 * time.Minute))
	if r.valid(now) {
		t.Fatal("future grant is not a balance yet")
	}
	w.Start = new(now.Add(20 * time.Second))
	r.Observed = *w.Start
	if r.valid(now) {
		t.Fatal("clock skew credited a grant early")
	}
	r.Observed = now
	w.Start = &now
	if !r.valid(now) {
		t.Fatal("valid grant on its inclusive start")
	}
	b := r.Snapshot(Report{}, now).Windows[0]
	if b.Remaining == nil || *b.Remaining != 100 {
		t.Fatal("missing active grant")
	}
	w.Start = new(now.Add(-time.Hour))
	w.End = &now
	b = r.Snapshot(Report{}, now).Windows[0]
	if !b.Expired || b.Remaining != nil {
		t.Fatal("expired grant at its exclusive end")
	}
}

func TestExpiredScopeDoesNotProveModelExemption(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	for i := range r.Windows {
		r.Windows[i].Models = []string{"m"}
	}
	if !r.Snapshot(Report{}, now).Excludes("n", "") {
		t.Fatal("current model-specific windows should exempt n")
	}
	r.Windows[0].End = &now
	if r.Snapshot(Report{}, now).Excludes("n", "") {
		t.Fatal("expiry invalidates a previous exemption")
	}
}
