package main

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

// The hours at which data placed relative to now goes wrong first.
var demoStarts = map[string]time.Time{
	"sixth":                      time.Date(2027, 1, 6, 23, 58, 0, 0, time.UTC),
	"seventh":                    time.Date(2027, 1, 7, 0, 2, 0, 0, time.UTC),
	"first half hour":            time.Date(2027, 1, 1, 0, 30, 0, 0, time.UTC),
	"first morning":              time.Date(2027, 1, 1, 6, 0, 0, 0, time.UTC),
	"second":                     time.Date(2027, 1, 2, 6, 0, 0, 0, time.UTC),
	"before UTC midnight":        time.Date(2026, 12, 31, 23, 58, 0, 0, time.UTC),
	"after UTC midnight":         time.Date(2027, 1, 1, 0, 2, 0, 0, time.UTC),
	"working day":                time.Date(2026, 12, 23, 14, 30, 0, 0, time.UTC),
	"end of a long month":        time.Date(2026, 12, 31, 23, 59, 59, 0, time.UTC),
	"first minutes of a month":   time.Date(2027, 1, 1, 0, 4, 0, 0, time.UTC),
	"first second of a month":    time.Date(2027, 3, 1, 0, 0, 1, 0, time.UTC), // a Monday: day, week and month start together
	"right after midnight":       time.Date(2026, 12, 16, 0, 0, 30, 0, time.UTC),
	"Sunday evening":             time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC),
	"next day already, UTC+14":   time.Date(2026, 10, 1, 1, 0, 0, 0, time.FixedZone("", 14*3600)),
	"still the day before, -11":  time.Date(2026, 9, 30, 18, 0, 0, 0, time.FixedZone("", -11*3600)),
	"short month after leap day": time.Date(2028, 3, 1, 8, 0, 0, 0, time.UTC),
}

var testDemoCatalog = sync.OnceValue(catalog.NewEmbedded)

func demoRows(t *testing.T, now time.Time) *demoHistory {
	t.Helper()
	h, err := newDemoHistory(testDemoCatalog(), "http://127.0.0.1:1", now)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestDemoDataTellsTheSameStoryAtAnyTime(t *testing.T) {
	for name, now := range demoStarts {
		t.Run(name, func(t *testing.T) {
			h := demoRows(t, now)
			if !reflect.DeepEqual(h.rows, demoRows(t, now).rows) {
				t.Error("two starts at the same time differ")
			}
			if n := len(h.rows); n < 500 || n > 1000 {
				t.Errorf("%d requests", n)
			}
			seen, asked := map[string]bool{}, map[string]bool{}
			var switched, canceled, refused, failed int
			calls, failures := map[string]int{}, map[string]int{}
			lastAnswer := map[string]int64{}
			for i, r := range h.rows {
				if r.Status == "ok" {
					end := r.Time.Add(time.Duration(r.LatencyMS) * time.Millisecond)
					if r.LatencyMS < 1000 || end.After(now) || end.Unix() == lastAnswer[r.User] {
						t.Errorf("%s: implausible answer at %s in %dms", r.User, r.Time, r.LatencyMS)
					}
					lastAnswer[r.User] = end.Unix()
				}
				if r.Time.After(now) || r.Time.Before(now.AddDate(0, 0, -37)) || i > 0 && r.Time.Before(h.rows[i-1].Time) {
					t.Fatalf("request %d of %s is at %s", i, r.User, r.Time)
				}
				if seen[r.RequestID] {
					t.Fatalf("request ID %s twice", r.RequestID)
				}
				seen[r.RequestID], asked[r.User] = true, true
				switch r.Status {
				case "aborted":
					canceled++
				case "denied":
					refused++
				case "error":
					failed++
				}
				if r.PriceSource == "no_egress" {
					if r.Status != "denied" || r.Microdollars == nil || *r.Microdollars != 0 || len(r.Attempts) > 0 {
						t.Error("invalid blocked request")
					}
				} else if r.Status != "ok" && r.Microdollars != nil || r.Status == "ok" && (r.Microdollars == nil || *r.Microdollars <= 0) {
					t.Errorf("%s request with the cost %v", r.Status, r.Microdollars)
				}
				if r.Microdollars != nil {
					var sum float64
					for _, d := range r.Dims {
						sum += d.Cost
					}
					if math.Abs(sum*1e6-float64(*r.Microdollars)) > 1 {
						t.Errorf("a cost of %d with parts of %f", *r.Microdollars, sum)
					}
				}
				if len(r.Attempts) == 2 && r.Status == "ok" {
					switched++
				}
				for _, a := range r.Attempts {
					if seen[a.ID] {
						t.Fatalf("attempt ID %s twice", a.ID)
					}
					seen[a.ID] = true
					if r.Time.After(now.Add(-24 * time.Hour)) {
						calls[a.ConnectionID]++
						if a.Status != "ok" {
							failures[a.ConnectionID]++
						}
					}
				}
			}
			if canceled != 1 || refused != 3 || failed != 3 || switched != 5 || len(asked) != len(demoTeam)+1 {
				t.Errorf("%d canceled, %d refused, %d failed, %d switched, %d members", canceled, refused, failed, switched, len(asked))
			}
			// From here on the console gives a verdict on a provider, and a good one.
			for _, a := range demoAccounts {
				if a.id == reserveAccount {
					if calls[a.id] != 1 || failures[a.id] != 1 {
						t.Error("missing rejected key")
					}
				} else if calls[a.id] < 25 || failures[a.id]*20 >= calls[a.id] {
					t.Errorf("%s: %d of %d calls failed in the last day", a.id, failures[a.id], calls[a.id])
				}
			}
		})
	}
}

// The workshop key keeps its total limit across calendar resets.
func TestDemoLimitsMatchTheRecords(t *testing.T) {
	for name, now := range demoStarts {
		t.Run(name, func(t *testing.T) {
			h, now := demoRows(t, now), now.UTC()
			month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
			carolMonth, dataMonth := h.monthlyLimits()
			of := func(id string) func(demoMember) bool { return func(m demoMember) bool { return m.id == id } }
			day := now.Truncate(24 * time.Hour)
			today := h.spent(day, of("carol"))
			if now.Sub(day) >= 2*time.Minute && today < demoCarolDay*8/10 || today >= demoCarolDay {
				t.Errorf("Carol spent %d today", today)
			}
			carol := map[string]int64{}
			for _, r := range h.rows {
				if r.User == "carol" && r.Microdollars != nil {
					carol[r.Time.Format(time.DateOnly)] += *r.Microdollars
				}
			}
			for day, spent := range carol {
				if spent > demoCarolDay {
					t.Errorf("Carol spent %d on %s, more than her limit", spent, day)
				}
			}
			for _, m := range demoTeam {
				limit := map[string]int64{"engineering": demoEngineeringMonth, "product": demoProductMonth, "data": dataMonth}[m.team()]
				if m.id == "carol" {
					limit = carolMonth
				}
				if spent := h.spent(month, of(m.id)); spent >= limit {
					t.Errorf("%s spent %d of %d", m.id, spent, limit)
				}
			}
			if spent := h.spent(month, func(m demoMember) bool { return m.team() == "data" }); spent >= dataMonth {
				t.Errorf("the data group spent %d of %d", spent, dataMonth)
			}
		})
	}
}

// The tour in docs/demo.md follows this task.
func TestDemoTaskOfBobHasOneExpensiveStep(t *testing.T) {
	h := demoRows(t, demoStarts["working day"])
	last := slices.IndexFunc(h.rows, func(r meter.Row) bool { return r.Status == "aborted" })
	var costs []int64
	switched := false
	for _, r := range h.rows {
		if r.SessionKeyHash == h.rows[last].SessionKeyHash {
			switched = switched || len(r.Attempts) == 2
			if r.Microdollars != nil {
				costs = append(costs, *r.Microdollars)
			}
		}
	}
	slices.Sort(costs)
	if n := len(costs); h.rows[last].User != "bob" || n != demoBobSteps-1 || !switched || costs[n-1] < 5*costs[n-2] {
		t.Errorf("task of %s with the costs %v, switched: %v", h.rows[last].User, costs, switched)
	}
}

func TestDemoTour(t *testing.T) {
	data := 0
	for _, m := range demoTeam {
		if m.team() == "data" {
			data++
		}
	}
	if len(demoTeam) != 10 || data != 3 || demoCarolDay != usd(5) {
		t.Fatal("team or limits differ from the tour")
	}
	for name, now := range demoStarts {
		t.Run(name, func(t *testing.T) {
			h := demoRows(t, now)
			carol, shared := h.monthlyLimits()
			start, _ := quota.Window(h.now, time.UTC, quota.Monthly)
			data := func(m demoMember) bool { return m.team() == "data" }
			var refused time.Time
			var refusedRun, searchRun string
			var paid, priya, job int64
			for _, r := range h.rows {
				if r.User == reportID && r.Status == "denied" {
					refused = r.Time
					refusedRun = r.SessionKeyHash
				}
				if r.User == reportID && r.Capability == "tool:web-search" {
					searchRun = r.SessionKeyHash
					if r.RequestedModel != "" || r.Status != "ok" || r.Microdollars == nil || *r.Microdollars != 5000 || r.CostPending {
						t.Fatal(r)
					}
				} else if r.User == reportID && r.Status == "ok" {
					in, out, read, _ := meter.TokenCounts(r.Dims)
					tokens := *in + *out
					if read != nil {
						tokens += *read
					}
					if tokens > int64(h.cards[demoModelNamed(r.RequestedModel).deployment()].Context) {
						t.Fatal("report exceeds context")
					}
				}
			}
			if searchRun == "" || searchRun != refusedRun {
				t.Fatal("search and refusal must belong to the same weekly report")
			}
			var paidSteps int
			since, _ := quota.Window(refused, time.UTC, quota.Monthly)
			for _, r := range h.rows {
				if data(demoPerson(r.User)) && !r.Time.Before(since) && r.Time.Before(refused) && r.Microdollars != nil {
					paid += *r.Microdollars
					if r.SessionKeyHash == refusedRun && *r.Microdollars > 0 {
						paidSteps++
					}
					switch r.User {
					case "priya":
						priya += *r.Microdollars
					case reportID:
						job += *r.Microdollars
					}
				}
			}
			if paidSteps != 8 {
				t.Errorf("expected one search and seven paid files, got %d paid steps", paidSteps)
			}
			if priya == 0 || job == 0 {
				t.Errorf("missing shared use at refusal: priya %d, report %d", priya, job)
			}
			left := shared - paid
			maxOutput, _, _ := pricing.ComputeMicrodollars(h.rates[demoModelNamed("demo-gpt-6-2-sol").deployment()], pricing.Usage{"input_tokens": 0, "output_tokens": demoMaxOutput})
			if carol < usd(10) || shared < usd(5) || shared%usd(1) != 0 || left <= 0 || maxOutput == nil || left >= *maxOutput {
				t.Errorf("monthly limits: %d, %d, left %d", carol, shared, left)
			}
			if (h.now.Day() <= 5) != refused.Before(start) {
				t.Errorf("wrong refusal month %v", refused)
			}
			t.Logf("%s Data %d/%d denied %s at %d Carol %d/%d", h.now, h.spent(start, data), shared, refused, paid, h.spent(h.now.Truncate(24*time.Hour), func(m demoMember) bool { return m.id == "carol" }), demoCarolDay)
			var run string
			for _, r := range h.rows {
				if r.User == "bob" && r.Status == "aborted" {
					run = r.SessionKeyHash
				}
			}
			var steps []meter.Row
			var total int64
			for _, r := range h.rows {
				if r.Origin != meter.OriginClient {
					if r.RunID != nil {
						t.Error("browser trial or administrator test belongs to a client run")
					}
					if r.SessionKeyHash != "" || r.KeyID != "" {
						t.Error("browser request has client credentials")
					}
					continue
				}
				if r.SessionKeyHash == "" || r.SessionSource != "header" {
					t.Fatal("missing run ID")
				}
				if r.RunID == nil || *r.RunID != r.SessionKeyHash {
					t.Fatal("billing and task records disagree on the run ID")
				}
				if r.SessionKeyHash == run {
					steps = append(steps, r)
					if r.Microdollars != nil {
						total += *r.Microdollars
					}
				}
			}
			if len(steps) != 26 {
				t.Fatalf("Bob has %d steps", len(steps))
			}
			if !slices.ContainsFunc(h.rows, func(r meter.Row) bool {
				return r.User == "bob" && r.SessionKeyHash != run && r.Status == "error" && r.CostPending && r.Microdollars == nil && r.Time.After(now.Add(-24*time.Hour)) && r.Time.Before(steps[0].Time)
			}) {
				t.Error("no earlier incomplete task to compare")
			}
			if a := steps[8].Attempts; len(a) != 2 || a[0].HTTPStatus != 429 || a[1].HTTPStatus != 200 || a[0].ConnectionID == a[1].ConnectionID {
				t.Error("step 9 did not switch after 429")
			}
			cost := *steps[16].Microdollars
			in, _, read, write := meter.TokenCounts(steps[16].Dims)
			if math.Round(float64(cost)/1e4) != 129 || math.Round(1000*float64(cost)/float64(total)) != 491 || in == nil || write == nil || *in+*write != 488180 || read != nil && *read != 0 {
				t.Errorf("step 17: %d of %d, %v", cost, total, steps[16].Dims)
			}
			if r := steps[21]; r.Status != "aborted" || !r.CostPending || r.Microdollars != nil {
				t.Error("step 22 must be canceled with pending cost")
			}
		})
	}
}

func TestDemoCoverage(t *testing.T) {
	for name, now := range demoStarts {
		t.Run(name, func(t *testing.T) {
			h := demoRows(t, now)
			faults := map[string]time.Time{}
			people, states, runs := map[string]bool{}, map[string]bool{}, map[string]int{}
			for _, r := range h.rows {
				if r.Time.Before(h.now.Truncate(24*time.Hour).AddDate(0, 0, -29)) {
					continue
				}
				if r.PrincipalKind != nil && *r.PrincipalKind == "human" {
					people[r.User] = true
				}
				if r.Status == "error" && len(r.Attempts) == 1 && r.Attempts[0].HTTPStatus == 503 {
					faults[r.SessionKeyHash] = r.Time
				}
				if at, ok := faults[r.SessionKeyHash]; ok && r.Status == "ok" && r.Time.Sub(at) < 5*time.Minute {
					states["recovered"] = true
				}
				if r.NativeCurrency == "CNY" && r.Currency == "USD" && r.FXRateBps == 1400 && r.NativeCostMicros > 0 {
					states["converted"] = true
				}
				states[r.Origin] = true
				if r.PrincipalKind != nil && *r.PrincipalKind == "service" {
					if r.Client != "openai-sdk" {
						t.Error(r.Client)
					}
					if r.Capability == "tool:web-search" {
						if states["report search"] || r.SessionKeyHash == "" {
							t.Fatal("expected one search in a report")
						}
						states["report search"] = true
					} else {
						runs[r.SessionKeyHash]++
					}
					if r.Status == "ok" && r.Time.After(h.now.Add(-24*time.Hour)) {
						states["recent report"] = true
					}
					if r.Status == "denied" && len(r.Attempts) == 0 && r.Microdollars == nil && strings.Contains(r.Error, "data monthly shared") && !r.Time.Before(h.now.Truncate(24*time.Hour).AddDate(0, 0, -6)) {
						states["shared limit"] = true
					}
				}
				if r.PriceSource == "no_egress" && r.Error == "secret_detected:GITHUB_TOKEN" && len(r.Attempts) == 0 && r.Microdollars != nil && *r.Microdollars == 0 {
					states["blocked"] = true
				}
				for _, a := range r.Attempts {
					if slices.Contains(a.Warnings, "guardrail:redact_restore:1:GITHUB_TOKEN=1") {
						states["restored"] = true
					}
					if a.HTTPStatus == 401 && r.Status == "ok" && len(r.Attempts) == 2 && r.Attempts[1].ConnectionID != a.ConnectionID {
						states["backup"] = true
					}
				}
			}
			if len(people) < 10 || len(runs) < 3 {
				t.Errorf("%d callers, %d report runs", len(people), len(runs))
			}
			for _, n := range runs {
				if n < 4 || n > 8 {
					t.Errorf("report has %d steps", n)
				}
			}
			for _, key := range []string{"trial", "test", "report search", "recent report", "shared limit", "blocked", "restored", "backup", "recovered", "converted"} {
				if !states[key] {
					t.Error("missing", key)
				}
			}
		})
	}
}

func TestDemoLimitPeriods(t *testing.T) {
	first := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	for day := first; day.Before(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)); day = day.AddDate(0, 0, 1) {
		for _, seconds := range []int{1, 119, 121, 14 * 3600, 24*3600 - 60} {
			h := demoRows(t, day.Add(time.Duration(seconds)*time.Second))
			carol, data := h.monthlyLimits()
			for _, since := range []time.Time{h.carolSince, h.dataSince, h.engineeringSince, h.productSince} {
				if since.After(h.now) || since.Before(h.now.AddDate(0, 0, -40)) {
					t.Fatalf("start %v: invalid limit date %v", h.now, since)
				}
			}
			type window struct {
				scope string
				start time.Time
			}
			sums := map[window]int64{}
			check := func(scope string, period, at, since time.Time, amount, limit int64) {
				k := window{scope, period}
				// Count the whole period, even when the limit was set partway through.
				sums[k] += amount
				if !at.Before(since) && sums[k] > limit {
					t.Fatalf("%s: %s since %s, spent %d > %d in %s", h.now, scope, since, sums[k], limit, period)
				}
			}
			for _, r := range h.rows {
				if r.Microdollars == nil {
					continue
				}
				month, _ := quota.Window(r.Time, time.UTC, quota.Monthly)
				cost := *r.Microdollars
				switch demoPerson(r.User).team() {
				case "data":
					check("Data", month, r.Time, h.dataSince, cost, data)
				case "engineering":
					check(r.User, month, r.Time, h.engineeringSince, cost, demoEngineeringMonth)
				case "product":
					if r.User == "carol" {
						check("Carol", month, r.Time, h.carolSince, cost, carol)
						check("Carol daily", r.Time.Truncate(24*time.Hour), r.Time, h.carolSince, cost, demoCarolDay)
					} else {
						check(r.User, month, r.Time, h.productSince, cost, demoProductMonth)
					}
				}
				if r.KeyID == "key-demo-workshop" {
					check("workshop", time.Time{}, r.Time, h.now.AddDate(0, 0, -40), cost, demoWorkshopLimit)
				}
			}
		}
	}
}

func TestDemoWorkshopReservations(t *testing.T) {
	h := demoRows(t, demoStarts["working day"])
	var spent int64
	for _, r := range h.rows {
		if r.KeyID != "key-demo-workshop" {
			continue
		}
		var tokens int64
		in, _, read, write := meter.TokenCounts(r.Dims)
		// The canceled step has no usage. Use the 170k cache ceiling plus a full 20k new tokens.
		if r.Status == "aborted" {
			tokens = 190_000
		}
		for _, n := range []*int64{in, read, write} {
			if n != nil {
				tokens += *n
			}
		}
		for _, a := range r.Attempts {
			hold, err := quota.ManagedAmount(h.rates[a.DeploymentID], 4*tokens, demoMaxOutput, 1)
			if err != nil || spent+hold > demoWorkshopLimit {
				t.Errorf("%d tokens: %d settled + %d reserved, limit %d: %v", tokens, spent, hold, demoWorkshopLimit, err)
			}
		}
		if r.Microdollars != nil {
			spent += *r.Microdollars
		}
	}
}

func TestDemoCatalogExamples(t *testing.T) {
	h := demoRows(t, demoStarts["working day"])
	cat := catalog.NewEmbedded()
	demoCatalog(cat)
	for _, id := range []string{"demo-sonnet-5-6", "demo-haiku-5-5", "demo-opus-5-6", "demo-gpt-6-2-sol", "demo-gpt-6-luna", "demo-gpt-6-3-astra", "demo-gemini-4-hydrogen", "demo-qwen4-max"} {
		i := slices.IndexFunc(demoModels, func(m demoModel) bool { return m.public == id })
		if i < 0 {
			t.Fatalf("missing %s", id)
		}
		m := demoModels[i]
		card, ok := cat.Lookup(m.provider().providerID(), m.upstream)
		if !ok || card.Reasoning == nil || !*card.Reasoning || card.MaxOutput < 65536 || card.Context < 1_000_000 || !strings.Contains(card.Name, "Demo") || !strings.Contains(card.ID, "demo") {
			t.Errorf("missing capabilities for %s", id)
		}
		if id == "demo-gemini-4-hydrogen" && !slices.Equal(card.Modalities.Input, []string{"text", "image", "video", "audio", "pdf"}) {
			t.Error("missing Gemini inputs")
		}
		if !slices.ContainsFunc(h.rows, func(r meter.Row) bool { return r.Status == "ok" && r.Capability == "model:managed/"+id }) {
			t.Errorf("no answer from %s", id)
		}
	}
	if !slices.ContainsFunc(h.rows, func(r meter.Row) bool {
		return r.RequestedModel == "demo-gpt-6-3-astra" && r.ContextTierApplied == 272000 && r.Microdollars != nil && *r.Microdollars == usd(4.86)
	}) {
		t.Error("missing long-context Astra charge")
	}
	rates := h.rates[demoModelNamed("demo-gpt-6-3-astra").deployment()]
	if len(rates.Tiers) != 1 || rates.Tiers[0].AboveTokens != 272000 || *rates.Tiers[0].InputMicrodollarsPer1M != usd(16) || *rates.Tiers[0].OutputMicrodollarsPer1M != usd(60) {
		t.Errorf("Astra rates: %+v", rates)
	}
}

func TestDemoCacheWriteDuration(t *testing.T) {
	h := demoRows(t, demoStarts["working day"])
	count := 0
	for _, row := range h.rows {
		for _, dim := range row.Dims {
			if dim.Dim != "cache_write_tokens" || dim.Quantity <= 0 {
				continue
			}
			count++
			if row.Microdollars == nil || row.CostPending || dim.CacheWrite == nil || dim.CacheWrite.FiveMinuteTokens != int64(dim.Quantity) || dim.CacheWrite.OneHourTokens != 0 {
				t.Fatal("the demo must explicitly report its five-minute writes")
			}
		}
	}
	if count == 0 {
		t.Fatal("no synthetic cache writes exercised")
	}
}
