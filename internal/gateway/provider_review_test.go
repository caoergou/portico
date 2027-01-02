package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/provider"
)

const reviewPath = "/admin/api/provider-changes"

func TestProviderReview(t *testing.T) {
	e := newPriceEnv(t)
	e.g.Cfg.Profile = "selfhost"
	e.g.channels.mu.Lock()
	e.g.channels.connections[connectionIndex(e.g.channels.connections, "a")].AutoSync = true
	e.g.channels.mu.Unlock()
	for _, method := range []string{"GET", "PUT"} {
		for _, tc := range []struct {
			user, key string
			want      int
		}{{"", "", 401}, {"bob", "", 403}, {"", "kb", 403}, {"", "ka", 403}} {
			limitsRequest(t, e.env, method, reviewPath, tc.user, tc.key, "{}", tc.want)
		}
	}
	e.listed(quoteUSD(4800000, 0, 0))
	e.listed(quoteUSD(5280000, 0, 0))
	e.listed(quoteUSD(5280000, 0, 0))
	now := time.Now().UTC()
	for i := range 101 {
		k, user := access.PrincipalKindService, "job"
		if i%2 == 0 {
			k, user = "human", "bob"
		}
		a := meter.Attempt{ConnectionID: "a", UpstreamModel: "a-deployment", Status: "ok", Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1000000, Currency: "USD"}, {Dim: "output_tokens", Currency: "USD"}}}
		r := meter.Row{RequestID: fmt.Sprint(i), Time: now, User: user, PrincipalKind: &k, Status: "ok", Capability: "model:managed/pool", Attempts: []meter.Attempt{a}, Dims: a.Dims, Currency: "USD", Microdollars: new(int64(4800000)), PriceSource: "provider"}
		if i == 100 {
			r.Time = now.Add(-31 * 24 * time.Hour)
		}
		if err := e.g.Ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []changeImpact {
		w := e.get(reviewPath+"?model=pool", "alice", "")
		var out struct{ Items []changeImpact }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Items
	}
	items := read()
	if len(items) != 1 {
		t.Fatalf("items %+v", items)
	}
	p := items[0]
	if !p.Applies || p.Estimate == nil || *p.Estimate != (changeEstimate{"USD", 480000000, 528000000, 48000000}) || len(p.Callers) != 2 || p.Callers[0].Requests != 50 || p.Callers[1].Requests != 50 || p.Callers[0].Service == p.Callers[1].Service || !slices.Contains(p.Groups, "eng") {
		t.Fatalf("impact %+v estimate %+v", p, p.Estimate)
	}
	if !strings.Contains(e.get("/admin/api/pending", "alice", "").Body.String(), p.ID) {
		t.Fatal("missing pending item")
	}
	decide := func(id, decision string, status int) {
		limitsRequest(t, e.env, "PUT", reviewPath, "alice", "", fmt.Sprintf(`{"id":%q,"decision":%q}`, id, decision), status)
	}
	decide(p.ID, "later", 200)
	later := read()[0].Later
	if later == nil || later.Before(now.Add(24*time.Hour)) || later.After(time.Now().Add(24*time.Hour)) {
		t.Fatal("wrong delay")
	}
	if due, _ := e.g.providerReviews(*later); len(due) != 1 || due[0].Deferred {
		t.Fatal("still deferred")
	}
	if !read()[0].Deferred {
		t.Fatal("did not defer")
	}
	decide(p.ID, "accept", 409)
	prior := read()[0]
	e.listed(quoteUSD(6000000, 0, 0))
	decide(prior.ID, "accept", 409)
	decide(read()[0].ID, "accept", 200)
	e.listed(quoteUSD(6000000, 0, 0))
	if len(read()) != 0 || *e.adminPrice().Input != 6 {
		t.Fatal("review changed billing or returned")
	}
	for _, action := range []string{"accept", "later"} {
		events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{Action: "provider_change." + action, From: now.Add(-time.Hour), To: now.Add(time.Hour), Limit: 10})
		if err != nil || len(events) != 1 || events[0].Actor != "alice" {
			t.Fatalf("audit %v %+v", err, events)
		}
	}
}

func TestProviderReviewCandidate(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	models := []string{"baseline"}
	status := 200
	srv, hits := syncTestUpstream(t, func() []string { return models }, func() int { return status })
	createSyncTestConnection(t, e, admin, "trial", srv.URL+"/v1", "test-p8r4-1t293-9", true, nil)
	e.g.runAutoSync(context.Background())
	if items, _ := e.g.providerReviews(time.Now()); len(items) != 0 {
		t.Fatal("first read created a candidate")
	}
	models = append(models, "candidate")
	e.g.runAutoSync(context.Background())
	code, _, raw := e.doAdminCookie("GET", reviewPath, admin, nil)
	var got struct{ Items []changeImpact }
	if err := json.Unmarshal([]byte(raw), &got); err != nil || code != 200 || hits.Load() != 2 || len(got.Items) != 1 || got.Items[0].Kind != "addition" || got.Items[0].Model != "candidate" {
		t.Fatalf("candidate: %d %s", code, raw)
	}
	status = 403
	e.g.runAutoSync(t.Context())
	if items, unknown := e.g.providerReviews(time.Now()); len(items) != 1 || items[0].Kind != "addition" || len(unknown) != 1 {
		t.Errorf("failed reading: %+v %v", items, unknown)
	}
	c, _ := e.g.findConnection("trial")
	if len(c.Deployments) != 0 {
		t.Fatal("automatically published")
	}
}

func TestProviderReviewUnknown(t *testing.T) {
	e := newPriceEnv(t)
	for _, dims := range [][]meter.Dim{nil, {{Dim: "input_tokens", Currency: "USD"}}, {{Dim: "input_tokens"}, {Dim: "output_tokens"}}, {{Dim: "input_tokens", Currency: "CNY"}, {Dim: "output_tokens", Currency: "USD"}}} {
		p := changeImpact{providerChange: providerChange{Kind: "price", Before: quoteUSD(1, 2, 3), After: quoteUSD(2, 3, 4)}}
		p.prepare(nil, e.g, nil, nil)
		p.priceAttempt(dims)
		if p.Estimate != nil {
			t.Fatalf("guessed from %+v", dims)
		}
	}
	e.limitEng()
	e.listed(quoteUSD(1, 2, 3))
	e.readList(map[string]provider.ModelCard{"a-deployment": {PriceStated: true}})
	e.refused()
}

func TestProviderReviewUsageCache(t *testing.T) {
	e := newPriceEnv(t)
	e.g.channels.connections[connectionIndex(e.g.channels.connections, "a")].AutoSync = true
	e.g.Ledger = meter.New()
	e.listed(quoteUSD(1, 2, 3))
	e.listed(quoteUSD(3, 4, 5))
	// Keep the reporting window far from the clock that ages the cache.
	e.g.DemoTime = time.Now().UTC()
	synctest.Test(t, func(t *testing.T) {
		checkReviewUsageCache(t, e)
	})
}

func checkReviewUsageCache(t *testing.T, e priceEnv) {
	read := func(count int) string {
		var out struct{ Items []changeImpact }
		if err := json.Unmarshal(e.get(reviewPath, "alice", "").Body.Bytes(), &out); err != nil || len(out.Items) != 1 || len(out.Items[0].Callers) != count {
			t.Fatalf("expected %d callers, got %+v: %v", count, out, err)
		}
		return out.Items[0].ID
	}
	record := func(user string, at time.Time) {
		if err := e.g.Ledger.Record(meter.Row{Time: at, User: user, RequestID: user, Attempts: []meter.Attempt{{ConnectionID: "a", UpstreamModel: "a-deployment", Status: "ok"}}}); err != nil {
			t.Fatal(err)
		}
	}
	id := read(0)
	record("bob", e.g.DemoTime)
	read(0)
	limitsRequest(t, e.env, "PUT", reviewPath, "alice", "", fmt.Sprintf(`{"id":%q,"decision":"later"}`, id), 200)
	read(1)
	record("alice", e.g.DemoTime.Add(-time.Hour))
	record("future", e.g.DemoTime.Add(time.Second))
	record("old", e.g.DemoTime.Add(-31*24*time.Hour))
	read(1)
	time.Sleep(30*time.Second - time.Nanosecond)
	read(1)
	time.Sleep(time.Nanosecond)
	read(2)
	items, _ := e.g.providerReviews(e.g.shownTime())
	items[0].prepare(nil, e.g, nil, nil)
	if err := e.g.loadReviewUsage(t.Context(), items, e.g.shownTime()); err != nil || len(items[0].Callers) != 2 {
		t.Fatalf("cache not expired: %+v %v", items, err)
	}
	record("charlie", e.g.DemoTime)
	e.listed(quoteUSD(3, 4, 5))
	read(3)
}
