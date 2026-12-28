package subscription

import (
	"testing"
	"time"
)

func TestSharedLimits(t *testing.T) {
	now := time.Date(2026, 11, 30, 23, 15, 0, 0, time.UTC)
	r := allowanceFixture(now)
	limit := func() Constraint { return r.Snapshot(Report{}, now).Constraint("studio", "") }
	c := limit()
	if !c.Blocked || c.Primary != "week" || !c.Recheck.Equal(*r.Windows[1].End) || *c.Covering != 0 || c.Partial {
		t.Fatalf("short reset overruled weekly limit: %+v", c)
	}
	r.Resets[0].Covers = []string{"short", "week"}
	if got := limit(); *got.Covering != 1 {
		t.Fatal("one batch counted per window")
	}
	r.Windows[1].Used = new(50.)
	c = limit()
	if !c.Blocked || c.Primary != "short" || !c.Recheck.Equal(*r.Windows[0].End) || *c.Covering != 1 {
		t.Fatalf("weekly headroom hid exhausted short window: %+v", c)
	}
	w := &r.Windows[0]
	w.Models = []string{"studio"}
	w.Kind, w.Start, w.End, w.Next = "rolling", nil, nil, new(now.Add(time.Minute))
	if !r.valid(now) {
		t.Fatal("invalid test report")
	}
	if got := limit(); !got.Partial || !got.Recheck.Equal(*w.Next) {
		t.Fatal("rolling release was not partial")
	}
	if got := r.Snapshot(Report{}, now).Constraint("other", ""); got.Blocked || got.Primary != "week" {
		t.Fatal("model-specific limit applied to another model")
	}
	w.Next = nil
	if got := limit(); !got.Blocked || got.Recheck != nil {
		t.Fatal("invented recovery time")
	}
	w.Tool = "image"
	if got := limit(); got.Blocked {
		t.Fatal("tool-specific cap applied to text")
	}
	w.Tool = ""
	w.Used = new(20.)
	if got := limit(); got.Blocked || got.Primary != "week" || got.Recheck != nil {
		t.Fatal("wrong tightest constraint")
	}
	if got := r.Snapshot(Report{}, r.ValidUntil).Constraint("studio", ""); !got.Unknown || got.Primary != "" {
		t.Fatal("stale balance")
	}
}

func TestIndependentAllowanceSubjects(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	r.Windows[1].Used = new(10.)
	a, b := "acct_11111111111111111111111111111111", "acct_22222222222222222222222222222222"
	r.Windows[0].Scope, r.Windows[0].Subject = "account", a
	check := func(ref string) Constraint { return r.Snapshot(Report{}, now).ForConsumer("model", "", ref, "") }
	if !r.valid(now) || !check(a).Blocked || !check(b).Unknown || check(b).Blocked {
		t.Fatal("scoped exhaustion crossed accounts")
	}
	other := r.Windows[0]
	other.ID, other.Subject, other.Used = "another", b, new(5.)
	r.Windows = append(r.Windows, other)
	if check(b).Unknown || check(b).Blocked {
		t.Fatal("independent short allowance blocked")
	}
	r.Windows[1].Used = new(100.)
	r.Windows[0].Kind, r.Windows[0].Start, r.Windows[0].End, r.Windows[0].Next = "rolling", nil, nil, new(now.Add(time.Minute))
	if got := check(a); got.Primary != "week" || got.Partial || !got.Blocked {
		t.Fatal("fixed weekly cap reported as partial")
	}
	if got := check(b); !got.Blocked || got.Primary != "week" {
		t.Fatal("weekly cap did not apply")
	}
	r.Windows[0].Subject = ""
	if got := check(a); !got.Unknown || got.Covering != nil {
		t.Fatal("unknown subject permitted an unconditional reset")
	}
	r.Windows[0].Scope, r.Windows[0].Subject = "project", a
	if r.valid(now) {
		t.Fatal("wrong kind of subject")
	}
}
