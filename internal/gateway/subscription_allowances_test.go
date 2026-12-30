package gateway

import (
	"fmt"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/subscription"
)

func TestAllowanceAcrossReaders(t *testing.T) {
	e := newConsentEnv(t)
	now := time.Now().UTC()
	ref := "limit_0123456789abcdef0123456789abcdef"
	var members []allowanceMember
	var ids []string
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("account-%d", i)
		ids = append(ids, id)
		members = append(members, allowanceMember{nil, false, id, id, "project", "s17", "studio", "m", "credit-test", i < 18})
	}
	members = append(members, members[0])
	report := func(at time.Time, used float64) subscription.Report {
		return subscription.Report{Resource: "team", Allowance: ref, State: "ok", Origin: "provider_api",
			Observed: at, ValidUntil: now.Add(time.Hour), Overage: "off", Windows: []subscription.Window{
				{ID: "short", Kind: "fixed", Unit: "credits", Start: new(now.Add(-time.Hour)), End: new(now.Add(4 * time.Hour)), Total: new(100.), Used: new(20.)},
				{ID: "weekly", Kind: "fixed", Unit: "credits", Start: new(now.Add(-time.Hour)), End: new(now.Add(166 * time.Hour)), Total: new(100.), Used: &used},
			}, Resets: []subscription.Grant{{ID: "reset", Count: new(1), Available: new(true), Covers: []string{"short"}}}}
	}
	read := func(a, b subscription.Report, want int) {
		t.Helper()
		rows := []reportView{
			{claim: ref, entitlement: "credit-test", Source: "east", AccountIDs: ids[:8], Usage: a.Snapshot(subscription.Report{}, now), observed: a.Observed, receipt: a.AllowanceReceipt()},
			{claim: ref, entitlement: "credit-test", Source: "west", AccountIDs: ids[8:], Usage: b.Snapshot(subscription.Report{}, now), observed: b.Observed, receipt: b.AllowanceReceipt()},
			{claim: ref, entitlement: "credit-test", Source: "unrelated", AccountIDs: []string{"outside"}, Usage: b.Snapshot(subscription.Report{}, now), observed: b.Observed, receipt: b.AllowanceReceipt()},
		}
		e.g.combineAllowances(t.Context(), rows, map[string][]allowanceMember{ref: members})
		if rows[2].Usage.State != "unverified" {
			t.Fatal("another account claimed the allowance")
		}
		if want < 0 {
			for _, row := range rows[:2] {
				if row.Usage.State != "conflict" || row.Usage.Windows != nil || row.Models != nil || row.Usage.Count != nil {
					t.Fatal("replayed an ambiguous or older observation")
				}
			}
			return
		}
		if len(rows[0].Models) != 1 || len(rows[0].Subscriptions) != 1 || rows[1].SharedWith != "east" || rows[1].Usage.Windows != nil || rows[1].Usage.Count != nil {
			t.Fatalf("duplicate allowance: %+v", rows)
		}
		m := rows[0].Models[0]
		if m.Total != 20 || m.Enabled != 18 || m.Available == nil || *m.Available != want || want == 0 && (m.Limit.Primary != "weekly" || *m.Limit.Covering != 0) {
			t.Fatalf("availability %+v, want %d", m, want)
		}
	}
	earlier := report(now.Add(-time.Minute), 10)
	spent := report(now, 100)
	read(earlier, earlier, 18)
	read(spent, spent, 0)
	read(earlier, earlier, -1)
	read(spent, report(now, 0), -1)
	read(spent, spent, -1)
	restored := report(now.Add(time.Second), 0)
	read(restored, restored, 18)
}

func TestAllowanceEvidencePrecedence(t *testing.T) {
	e := newConsentEnv(t)
	now := time.Now().UTC()
	ref := "limit_0123456789abcdef0123456789abcdef"
	members := map[string][]allowanceMember{ref: {
		{nil, false, "a", "one", "team", "s17", "studio", "m", "credit-test", true},
		{nil, false, "b", "two", "team", "s17", "studio", "m", "credit-test", true},
	}}
	read := func(at time.Time, origin string, n float64) reportView {
		r := subscription.Report{State: "ok", Observed: at, Origin: origin, ValidUntil: now.Add(time.Hour),
			Windows: []subscription.Window{{Kind: "fixed", ID: "week", Total: new(20.), Used: &n, Start: new(now.Add(-time.Hour)), End: new(now.Add(time.Hour))}}}
		return reportView{claim: ref, entitlement: "credit-test", Source: "reader", AccountIDs: []string{"a"}, observed: at, receipt: r.AllowanceReceipt(), Usage: r.Snapshot(subscription.Report{}, now)}
	}
	reconcile := func(rows ...reportView) reportView {
		e.g.combineAllowances(t.Context(), rows, members)
		return rows[0]
	}
	a := read(now, "provider_api", 5.)
	if v := reconcile(a, read(now.Add(time.Minute), "local_estimate", 20)); v.Reference != ref || len(v.Models) != 1 || v.Models[0].Total != 2 || *v.Models[0].Available != 2 {
		t.Fatal("local estimate obscured official evidence or a disconnected reader shrank the denominator")
	}
	b := read(now, "import", 6.)
	b.Usage = subscription.Snapshot{State: "conflict"}
	b.AccountIDs = []string{"b"}
	if reconcile(a, b).Usage.State != "conflict" || reconcile(a).Usage.State != "conflict" {
		t.Fatal("disputed reading survived on the other account")
	}
	next := read(now.Add(time.Second), "provider_api", 7.)
	next.previous = fmt.Sprintf("%x", a.receipt)
	next.Usage.Windows[0].Rate = new(10.)
	next.Usage.Windows[0].Exhaustion = new(now.Add(time.Minute))
	if v := reconcile(next); v.Usage.State != "ok" || v.Usage.Windows[0].Rate != nil || v.Usage.Windows[0].Exhaustion != nil {
		t.Fatal("trend crossed disputed supplier evidence")
	}
	later := read(now.Add(2*time.Second), "provider_api", 8.)
	later.previous = fmt.Sprintf("%x", next.receipt)
	later.Usage.Windows[0].Rate = new(3.)
	if v := reconcile(later); v.Usage.Windows[0].Rate == nil {
		t.Fatal("valid trend erased")
	}
}

func TestApprovedAllowanceOwnership(t *testing.T) {
	e := newConsentEnv(t)
	dir := t.TempDir()
	t.Setenv("TOLLARCH_SUBSCRIPTION_DIR", dir)
	e.g.agreements = nil
	var ref string
	for i, id := range []string{"first", "second"} {
		e.account(id, "subscription_quota", "studio", i+1)
		e.mustEnable(id, map[string]any{"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": 100, "output_microdollars_per_1m": 200}})
		recordInstance(t, e, dir, id, "s17")
		e.approve(id)
		c, _ := e.g.findConnection(id)
		saved, err := e.g.subscriptionConsent(id, c.subscriptionPlan())
		if err != nil || saved.Attribution == nil || len(saved.Attribution.Allowances) != 1 {
			t.Fatal("missing approved allowance")
		}
		ref = saved.Attribution.Allowances[0]
	}
	view := reportView{AccountIDs: []string{"first"}, claim: ref, entitlement: "private-weekly"}
	check := func(n int) {
		t.Helper()
		rows, err := e.g.configRepo().ListChannels(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := e.g.allowanceMembers(t.Context(), []reportView{view}, reportAccounts(rows))
		if len(got[ref]) != n {
			t.Fatalf("%d matched consumers, want %d", len(got[ref]), n)
		}
	}
	check(2)
	// A second replica still has the first revision and no second row.
	func() {
		g := e.g
		g.channels.mu.Lock()
		old := g.channels.connections
		g.channels.connections = []Connection{old[0].clone()}
		g.channels.connections[0].Revision++
		g.channels.mu.Unlock()
		defer func() { g.channels.mu.Lock(); g.channels.connections = old; g.channels.mu.Unlock() }()
		check(2)
	}()
	recordInstance(t, e, dir, "second", "s42")
	check(1)
	e.revoke("first")
	check(0)
}

func TestVerifiedPackageCannotBeReplacedByAnotherReader(t *testing.T) {
	e := newConsentEnv(t)
	now := time.Now().UTC()
	members := map[string][]allowanceMember{"ref": {{nil, false, "id", "acct", "project", "sub", "model", "m", "package-a", true}}}
	read := func(at time.Time, entitlement, state string) reportView {
		r := subscription.Report{Entitlement: entitlement, State: state, Observed: at, ValidUntil: now.Add(time.Hour)}
		return reportView{Source: entitlement, entitlement: entitlement, claim: "ref", AccountIDs: []string{"id"}, observed: at, receipt: r.AllowanceReceipt(), Usage: r.Snapshot(subscription.Report{}, now)}
	}
	accepted := read(now, "package-a", "ok")
	other := read(now.Add(time.Second), "package-b", "ok")
	rows := []reportView{accepted, other}
	e.g.combineAllowances(t.Context(), rows, members)
	if rows[0].Reference != "ref" || rows[1].Usage.State != "unverified" {
		t.Fatalf("newer alien package replaced the approved one: %+v", rows)
	}
	wrongSubject := read(now.Add(time.Minute), "package-a", "ok")
	wrongSubject.subject = "other"
	rows = []reportView{accepted, wrongSubject}
	e.g.combineAllowances(t.Context(), rows, members)
	if rows[0].Reference != "ref" || rows[1].Usage.State != "unverified" {
		t.Fatal("report for a different subject poisoned the verified reading")
	}
	revoked := read(now.Add(2*time.Second), "package-a", "unavailable")
	rows = []reportView{accepted, revoked}
	e.g.combineAllowances(t.Context(), rows, members)
	if rows[0].Reference != "ref" {
		t.Fatal("missing evidence was taken for a supplier withdrawal")
	}
	revoked.withdrawn = true
	rows = []reportView{accepted, revoked}
	e.g.combineAllowances(t.Context(), rows, members)
	if rows[0].Usage.State == "ok" || rows[1].Usage.State != "unavailable" || rows[1].Models != nil {
		t.Fatal("published headroom after withdrawal")
	}
	rows = []reportView{accepted}
	e.g.combineAllowances(t.Context(), rows, members)
	if rows[0].Usage.State == "ok" {
		t.Fatal("withdrawing the reader resurrected old balance")
	}
}

func TestMultiResourceReadiness(t *testing.T) {
	e := newConsentEnv(t)
	now := time.Now().UTC()
	m := allowanceMember{Connection: "a", Account: "acct", Project: "project", Subscription: "plan", Model: "studio", Upstream: "m", Entitlement: "short", Enabled: true, Required: []string{"short", "weekly"}, Simultaneous: true}
	read := func(ref string, n float64, d time.Duration) reportView {
		r := subscription.Report{Resource: ref, Entitlement: ref, State: "ok", Observed: now.Add(d), ValidUntil: now.Add(time.Hour), Windows: []subscription.Window{{ID: "quota", Kind: "fixed", Unit: "credits", Total: new(100.), Used: &n, End: new(now.Add(time.Hour)), Start: new(now.Add(-time.Hour))}}}
		return reportView{Source: ref + "-reader", claim: ref, entitlement: ref, AccountIDs: []string{"a"}, observed: r.Observed, receipt: r.AllowanceReceipt(), Usage: r.Snapshot(subscription.Report{}, now)}
	}
	check := func(known bool, want *int, rows ...reportView) {
		t.Helper()
		m.Simultaneous = known
		members := map[string][]allowanceMember{"short": {m}}
		other := m
		other.Entitlement = "weekly"
		members["weekly"] = []allowanceMember{other}
		e.g.combineAllowances(t.Context(), rows, members)
		for _, row := range rows {
			if len(row.Models) != 1 {
				t.Fatalf("missing model for %s: %+v", row.Source, row)
			}
			got := row.Models[0]
			if (got.Available == nil) != (want == nil) || want != nil && *want != *got.Available {
				t.Fatalf("%s availability %+v want %v", row.Source, got, want)
			}
			if want != nil && *want == 0 && row.claim == "short" && got.Limit.Source != "weekly-reader" {
				t.Fatalf("wrong blocking source: %+v", got)
			}
		}
	}
	short := read("short", 20, 0)
	weekly := read("weekly", 100, 0)
	check(false, nil, short, weekly)
	check(true, nil, short)
	check(true, new(0), short, weekly)
	check(true, new(1), read("weekly", 20, time.Second), short)
}

func TestVerifiedModelSpecificLimit(t *testing.T) {
	now := time.Now().UTC()
	read := func(ref string, models []string) *reportView {
		r := subscription.Report{State: "ok", ValidUntil: now.Add(time.Hour), Origin: "provider_api", Windows: []subscription.Window{{ID: "weekly", Kind: "fixed", Start: new(now.Add(-time.Hour)), End: new(now.Add(time.Hour)), Unit: "credits", Models: models, Used: new(1.), Total: new(100.)}}}
		return &reportView{Source: ref + "-source", Reference: ref, Usage: r.Snapshot(subscription.Report{}, now)}
	}
	week, special := read("week", nil), read("short", []string{"m"})
	m := allowanceMember{Model: "studio", Upstream: "n", Enabled: true, Required: []string{"week", "short"}, Simultaneous: true}
	heads := map[string]*reportView{"week": week, "short": special}
	if c := m.constraint(week, heads); c.Unknown || c.Blocked {
		t.Fatal("model m's independent restriction affected n")
	}
	modelAvailability(special, []allowanceMember{m}, heads)
	if len(special.Models) > 0 {
		t.Fatal("displayed an unrelated model for the short window")
	}
	m.Upstream = "m"
	special.Usage.Windows[0].Blocked = true
	if !m.constraint(week, heads).Blocked {
		t.Fatal("explicit model exemption spread to m")
	}
	special.Usage.Windows = nil
	if !m.constraint(week, heads).Unknown {
		t.Fatal("missing evidence treated as exemption")
	}
}

func TestRecheckEachHeadInOneSnapshot(t *testing.T) {
	e := newConsentEnv(t)
	now := time.Now().UTC()
	m := allowanceMember{Model: "studio", Upstream: "n", Connection: "a", Enabled: true, Required: []string{"week", "short"}, Simultaneous: true}
	members := map[string][]allowanceMember{"week": {m}, "short": {m}}
	record := func(ref string, at time.Time, n float64) *reportView {
		member := m
		member.Entitlement = ref
		r := subscription.Report{State: "ok", Entitlement: ref, Observed: at, ValidUntil: now.Add(time.Hour), Origin: "provider_api", Windows: []subscription.Window{{ID: "left", Kind: "fixed", Start: new(now.Add(-time.Hour)), End: new(now.Add(time.Hour)), Unit: "credits", Used: &n, Total: new(100.)}}}
		rows := []reportView{{Source: ref, claim: ref, entitlement: ref, AccountIDs: []string{"a"}, Usage: r.Snapshot(subscription.Report{}, now), observed: at, receipt: r.AllowanceReceipt()}}
		e.g.combineAllowances(t.Context(), rows, map[string][]allowanceMember{ref: {member}})
		if rows[0].Reference == "" {
			t.Fatal("missing test reading")
		}
		rows[0].Models = nil
		return &rows[0]
	}
	// Reader 1 takes a copy of the short reading. Reader 2 observes short
	// exhaustion before the week becomes available. The pair was never usable.
	record("week", now, 100)
	old := record("short", now, 1)
	record("short", now.Add(time.Second), 100)
	current := record("week", now.Add(2*time.Second), 1)
	e.g.publishAllowances(t.Context(), map[string][]*reportView{"short": {old}, "week": {current}}, map[string]*reportView{"short": old, "week": current}, members)
	if old.Usage.State != "conflict" || old.Reference != "" || len(current.Models) != 1 || current.Models[0].Available != nil {
		t.Fatal("reconciled readings which were never current together")
	}
}
