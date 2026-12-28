package subscription

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func allowanceFixture(now time.Time) Report {
	return Report{Plugin: "example.usage", Resource: "research", Observed: now, ValidUntil: now.Add(time.Hour), Overage: "off", State: "ok",
		Windows: []Window{{ID: "short", Kind: "fixed", Unit: "credits", Used: new(100.), Total: new(100.), Start: new(now.Add(-time.Hour)), End: new(now.Add(4 * time.Hour))}, {ID: "week", Kind: "fixed", Unit: "requests", Used: new(100.), Total: new(100.), Start: new(now.Add(-24 * time.Hour)), End: new(now.Add(6 * 24 * time.Hour))}},
		Resets:  []Grant{{ID: "gift", Count: new(1), Available: new(true), Covers: []string{"short"}}}}
}

func TestReadingConflict(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "reports"), 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	r := allowanceFixture(now)
	var s Samples
	read := func(accept bool) {
		t.Helper()
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "reports", "team.usage.json"), body, 0600); err != nil {
			t.Fatal(err)
		}
		v, err := s.Read(dir, "team", r.Plugin, r.Resource, now)
		if (err == nil) != accept || !accept && (v.State == "ok" || v.Windows != nil) {
			t.Errorf("observation %v accepted=%v, want %v", r.Observed, err == nil, accept)
		}
	}
	read(true)
	read(true)
	r.Windows[1].Used = new(10.)
	read(false)
	// The original reading cannot resolve a conflict at the same instant.
	r.Windows[1].Used = new(100.)
	read(false)
	r.Observed = now.Add(-time.Second)
	read(false)
	r.Observed = now.Add(time.Second)
	read(true)
}

func TestGrantChangeBreaksConsumptionTrend(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	r.Windows[0].Used = new(70.)
	previous := allowanceFixture(now)
	previous.Observed = now.Add(-10 * time.Minute)
	previous.Windows[0].Used = new(60.)
	if r.Snapshot(previous, now).Windows[0].Rate == nil {
		t.Fatal("comparable readings need a rate")
	}
	previous.Resets[0].Count = new(2)
	if got := r.Snapshot(previous, now).Windows[0]; got.Rate != nil || got.Exhaustion != nil {
		t.Fatal("projected consumption through a reset grant change")
	}
}

func TestCanonicalSupplierFacts(t *testing.T) {
	now := time.Now().UTC()
	a, b := allowanceFixture(now), allowanceFixture(now)
	b.Plugin, b.Resource, b.Origin = "other.reader", "alias", "provider_api"
	b.ValidUntil = now.Add(2 * time.Hour)
	b.Windows[0], b.Windows[1] = b.Windows[1], b.Windows[0]
	b.Windows[1].Start = new(b.Windows[1].Start.In(time.FixedZone("offset", 3600)))
	b.Resets[0].Usable = new(1)
	if a.Receipt() == b.Receipt() || a.AllowanceReceipt() != b.AllowanceReceipt() || b.Windows[0].ID != "week" {
		t.Fatal("reader metadata changed shared evidence or report order")
	}
	b.Resets[0].Covers = []string{"week", "short"}
	if a.AllowanceReceipt() == b.AllowanceReceipt() {
		t.Fatal("missed a change in reset terms")
	}
}

func TestWithdrawalAndReaderFailure(t *testing.T) {
	now := time.Now().UTC()
	r := Report{State: "unavailable", Plugin: "example.usage", Resource: "team", Origin: "import", Overage: "unknown",
		Observed: now.Add(-time.Hour), ValidUntil: now.Add(-time.Minute), Entitlement: "credit-example", Allowance: "limit_11111111111111111111111111111111"}
	if !r.valid(now) || r.SharedEvidence(now) {
		t.Fatal("reader failure withdrew other readers")
	}
	r.Withdrawn = true
	if !r.valid(now) || !r.SharedEvidence(now) || r.Snapshot(Report{}, now).State != "stale" {
		t.Fatal("lost verified withdrawal after display expiry")
	}
	r.Origin = "local_estimate"
	if r.valid(now) || r.SharedEvidence(now) {
		t.Fatal("estimate withdrew supply")
	}
}

func TestPackageChangeBreaksConsumptionTrend(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	r.Entitlement = "credit-b"
	r.Windows[0].Used = new(70.)
	for _, old := range []string{"credit-a", "", "credit-b"} {
		previous := allowanceFixture(now)
		previous.Observed = now.Add(-10 * time.Minute)
		previous.Windows[0].Used = new(60.)
		previous.Entitlement = old
		if old == r.Entitlement {
			previous.Allowance = "limit_11111111111111111111111111111111"
		}
		w := r.Snapshot(previous, now).Windows[0]
		if w.Remaining == nil || *w.Remaining != 30 || w.Rate != nil || w.Exhaustion != nil {
			t.Fatalf("carried trend across entitlement or allowance change from %q", old)
		}
	}
}

func TestLinkedAllowanceHasOneSubject(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	r.Windows[0].Scope = "account"
	r.Windows[0].Subject = "acct_11111111111111111111111111111111"
	if !r.valid(now) {
		t.Fatal("standalone report may describe mixed scopes")
	}
	r.Entitlement = "credit-a"
	r.Allowance = "limit_11111111111111111111111111111111"
	if r.valid(now) {
		t.Fatal("mixed personal and shared readings compete for the same receipt")
	}
	r.Windows[1].Scope = "account"
	if r.valid(now) {
		t.Fatal("unknown account in linked receipt")
	}
	r.Windows[1].Subject = "acct_22222222222222222222222222222222"
	if r.valid(now) {
		t.Fatal("different account in linked receipt")
	}
	r.Windows[1].Subject = r.Windows[0].Subject
	if !r.valid(now) {
		t.Fatal("rejected known subject")
	}
}

func TestUnknownOriginCannotSupersedeSharedEvidence(t *testing.T) {
	now := time.Now().UTC()
	r := allowanceFixture(now)
	r.Allowance = "limit_11111111111111111111111111111111"
	r.Entitlement = "credit-a"
	if !r.valid(now) || r.SharedEvidence(now) {
		t.Fatal("unknown origin is display only")
	}
	r.State, r.Withdrawn, r.Windows, r.Resets = "unavailable", true, nil, nil
	if r.valid(now) || r.SharedEvidence(now) {
		t.Fatal("unknown origin withdrew a shared reading")
	}
	r.Origin = "provider_api"
	if !r.valid(now) || !r.SharedEvidence(now) {
		t.Fatal("explicit supplier withdrawal lost")
	}
}
