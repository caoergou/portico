package main

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
	"github.com/caoergou/tollarch/internal/seal"
)

// Limits, member totals and the records must read the same money.
func TestDemoStoreAgreesWithItsRecords(t *testing.T) {
	for name, now := range demoStarts {
		t.Run(name, func(t *testing.T) {
			ctx, now := context.Background(), now.UTC()
			t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
			store, err := access.OpenSQLiteStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", now)
			if err != nil {
				t.Fatal(err)
			}
			events, err := store.QueryAuditEvents(ctx, access.AuditQuery{Action: "person.key.create", Limit: 100})
			if err != nil || len(events) != len(demoTeam)+2 {
				t.Fatalf("key creation events: %d, %v", len(events), err)
			}
			keys := map[string]string{"key_id=key-demo-terminal": "bob", "key_id=key-demo-workshop": "bob"}
			for _, m := range demoTeam {
				keys["key_id=key-demo-"+m.id] = m.id
			}
			for _, event := range events {
				if user, ok := keys[event.Summary]; !ok || user != event.TargetID || user != event.Actor {
					t.Errorf("unexpected key event: %+v", event)
				}
				delete(keys, event.Summary)
			}
			ledger, err := meter.NewWithStore(store)
			if err != nil {
				t.Fatal(err)
			}
			checkDemoRefusals(t, ledger, h.dataLimit, 2)
			month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
			for _, m := range append(slices.Clone(demoTeam), report) {
				want := h.spent(month, func(o demoMember) bool { return o.id == m.id })
				total, err := ledger.MonthlySpend(m.id, now.Format("2006-01"))
				if err != nil || math.Round(total.Cost["USD"]*1e6) != float64(want) {
					t.Errorf("%s: the ledger has %v, the records %d: %v", m.id, total.Cost, want, err)
				}
				spend, err := quota.ReadSpend(ctx, store, m.id, now, quota.Calendar{Location: time.UTC}, []quota.Limit{{Currency: "USD", Period: quota.Monthly, Amount: usd(1000)}}, nil)
				if err != nil || len(spend) != 1 || spend[0].Spent == nil {
					t.Fatalf("missing spend: %v, %v", spend, err)
				}
				if *spend[0].Spent != want {
					t.Errorf("%s: the limit counts %d, the records %d: %v", m.id, *spend[0].Spent, want, err)
				}
			}
		})
	}
}

// startDemo runs the demo on this computer until the test ends.
func startDemo(t *testing.T, flags ...string) (address string, signIn func(user string) *http.Client) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	out, in := io.Pipe()
	done := make(chan error, 1)
	go func() {
		defer in.Close()
		done <- runDemoWithContext(ctx, append([]string{"-listen", "127.0.0.1:0"}, flags...), in)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	text := make([]byte, 4096)
	n, err := out.Read(text)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()
	address = regexp.MustCompile(`http://localhost:\d+`).FindString(string(text[:n]))
	return address, func(user string) *http.Client {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar, Timeout: 20 * time.Second}
		resp, err := c.Get(address + "/auth/login?user=" + user)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return c
	}
}

func getJSON(t *testing.T, c *http.Client, url string, into any) {
	t.Helper()
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d %v", url, resp.StatusCode, err)
	}
}

func TestDemoPagesShowTheSameFigures(t *testing.T) {
	address, signIn := startDemo(t)
	alice, bob := signIn("alice"), signIn("bob")
	// The session API applies the same charge verdict as the comparison.
	// A confirmed overload would have no charge even with CostPending set.
	var runs struct {
		Sessions []struct {
			Key      string `json:"key_name"`
			Requests int
			Pending  int `json:"pending_cost_rows"`
		}
	}
	getJSON(t, bob, address+"/portal/api/sessions?from="+time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)+"&to="+time.Now().UTC().Format(time.DateOnly), &runs)
	incomplete := map[string]int{}
	for _, r := range runs.Sessions {
		if r.Pending == 1 {
			incomplete[r.Key] = r.Requests
		}
	}
	if incomplete["workshop"] != 26 || incomplete["bob-laptop"] != 7 {
		t.Errorf("Bob's incomplete tasks: %v", incomplete)
	}
	var setup struct {
		Answered  bool
		GuideOpen bool `json:"guide_open"`
	}
	getJSON(t, alice, address+"/admin/api/first-request?guide=1", &setup)
	if !setup.Answered || setup.GuideOpen {
		t.Fatalf("setup after client answers: %+v", setup)
	}
	type money map[string]float64
	var overview struct {
		Cost         money
		ActivePeople int `json:"active_people"`
		ByPerson     []struct {
			User string
			Cost money
		} `json:"by_person"`
		Budget struct {
			Near []struct{ User string } `json:"near_budget"`
		}
		PendingRequests int `json:"pending_requests"`
	}
	getJSON(t, alice, address+"/admin/api/overview", &overview)
	var people struct {
		People []struct {
			User, LimitState string
			Spent            money
			Limits           []struct{ Period, Layer string }
		}
	}
	getJSON(t, alice, address+"/admin/api/people", &people)
	var limits struct {
		Limits []struct{ Spent, Remaining int64 }
	}
	getJSON(t, bob, address+"/portal/api/me/limits", &limits)
	var health struct {
		Verdict struct{ State string } `json:"health_verdict"`
	}
	getJSON(t, alice, address+"/admin/api/stats/flows", &health)
	var guard struct {
		Action  string
		Secrets bool `json:"enable_secrets"`
	}
	getJSON(t, alice, address+"/admin/api/guardrails", &guard)
	if guard.Action != "redact_restore" || !guard.Secrets {
		t.Errorf("guardrails differ from Bob’s requests: %+v", guard)
	}
	var sessions struct {
		Sessions []struct{ User, Source string }
	}
	getJSON(t, alice, address+"/admin/api/sessions/live", &sessions)

	cents := func(m money) int { return int(math.Round(m["USD"] * 100)) }
	sum, spent := money{}, map[string]int{}
	for _, p := range overview.ByPerson {
		sum["USD"] += p.Cost["USD"]
		spent[p.User] = cents(p.Cost)
	}
	// Overview includes service accounts in spend but lists only people.
	month := time.Now().UTC().Format("2006-01") + "-01"
	var job struct{ Rows []meter.Row }
	getJSON(t, alice, address+"/admin/api/audit?from="+month+"&user="+reportID+"&limit=100", &job)
	var service int64
	for _, r := range job.Rows {
		if r.Microdollars != nil {
			service += *r.Microdollars
		}
	}
	if time.Now().UTC().Day() > 1 && service == 0 {
		t.Fatal("missing report spend")
	}
	sum["USD"] += float64(service) / 1e6
	var pool struct {
		Spent int64 `json:"spent_monthly_micros"`
		Limit int64 `json:"shared_pool_monthly_micros"`
	}
	getJSON(t, alice, address+"/admin/api/budget-pools/data", &pool)
	data := service
	for _, p := range overview.ByPerson {
		if p.User == "priya" || p.User == "omar" || p.User == "yuki" {
			data += int64(math.Round(p.Cost["USD"] * 1e6))
		}
	}
	if data != pool.Spent || pool.Limit <= data || pool.Limit%usd(1) != 0 || pool.Limit < usd(5) || time.Now().UTC().Day() > 5 && pool.Limit-data >= usd(.08192) {
		t.Errorf("Data spent %d, pool %+v", data, pool)
	}
	if cents(sum) != cents(overview.Cost) || time.Now().UTC().Day() > 1 && cents(sum) == 0 {
		t.Errorf("the members add up to %d cents, the overview says %d", cents(sum), cents(overview.Cost))
	}
	for _, p := range people.People {
		if cents(p.Spent) != spent[p.User] {
			t.Errorf("%s: %d cents in Members, %d in the overview", p.User, cents(p.Spent), spent[p.User])
		}
	}
	if len(people.People) != len(demoTeam)+1 || overview.PendingRequests != 1 {
		t.Errorf("%d members, %d open access requests", len(people.People), overview.PendingRequests)
	}
	if len(limits.Limits) != 1 || int(math.Round(float64(limits.Limits[0].Spent)/1e4)) != spent["bob"] {
		t.Errorf("limits of Bob %+v, the overview has %d cents", limits.Limits, spent["bob"])
	}
	if health.Verdict.State != "unreachable" {
		t.Errorf("verdict on the providers: %q", health.Verdict.State)
	}
	// Compare the same 30 UTC dates. Administrator tests have a separate bill.
	var providers struct {
		Stats struct{ Cost money } `json:"stats_30d"`
	}
	getJSON(t, alice, address+"/admin/api/channels", &providers)
	from := time.Now().UTC().AddDate(0, 0, -29).Format(time.DateOnly)
	var period struct {
		Cost   money
		Active int `json:"active_people"`
	}
	getJSON(t, alice, address+"/admin/api/overview?from="+from+"&to="+time.Now().UTC().Format(time.DateOnly), &period)
	resp, err := alice.Get(address + "/admin/api/audit.csv?from=" + from + "&limit=1000")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rows, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil || len(rows) < 500 {
		t.Fatalf("CSV: %d rows, %v", len(rows), err)
	}
	col := slices.Index(rows[0], "cost_USD")
	if col < 0 {
		t.Fatal("no USD column")
	}
	var total, search float64
	capability := slices.Index(rows[0], "capability")
	if capability < 0 {
		t.Fatal("missing capability")
	}
	for _, row := range rows[1:] {
		if row[col] != "" {
			v, err := strconv.ParseFloat(row[col], 64)
			if err != nil {
				t.Fatal(err)
			}
			total += v
			if row[capability] == "tool:web-search" {
				search += v
			}
		}
	}
	if period.Active < 10 || math.Abs(period.Cost["USD"]-total) > 1e-6 || math.Abs(search-0.005) > 1e-9 || cents(period.Cost) != cents(money{"USD": providers.Stats.Cost["USD"] + search}) {
		t.Errorf("overview %+v, CSV %f, providers %v", period, total, providers)
	}
	// Billing reconciliation agrees with the FOCUS CSV down to stored micro-units,
	// with Data's shared group limit, and (excluding admin tests) with Overview.
	billMonth := time.Now().UTC().Format("2006-01")
	var billing struct {
		Totals struct {
			SettledMicros map[string]int64 `json:"settled_micros"`
			Requests      map[string]int64 `json:"requests"`
		} `json:"totals"`
		ByGroup map[string]struct {
			SettledMicros map[string]int64 `json:"settled_micros"`
		} `json:"by_group"`
		Requests []struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
			Cost      *int64 `json:"cost_micros"`
			Currency  string `json:"currency"`
		} `json:"requests"`
		Count int `json:"count"`
	}
	getJSON(t, alice, address+"/admin/api/usage/billing?month="+billMonth, &billing)
	for _, r := range billing.Requests {
		if r.State == "not_billed" && (r.Cost == nil || *r.Cost != 0 || r.Currency == "") {
			t.Errorf("demo billing report not_billed %s = cost=%v currency=%q, want 0 and currency", r.RequestID, r.Cost, r.Currency)
		}
	}
	if billing.ByGroup["data"].SettledMicros["USD"] != pool.Spent {
		t.Errorf("billing data group = %d, shared pool = %d", billing.ByGroup["data"].SettledMicros["USD"], pool.Spent)
	}
	var billingNoTests struct {
		Totals struct {
			SettledMicros map[string]int64 `json:"settled_micros"`
		} `json:"totals"`
	}
	getJSON(t, alice, address+"/admin/api/usage/billing?month="+billMonth+"&tests=exclude", &billingNoTests)
	if int(math.Round(float64(billingNoTests.Totals.SettledMicros["USD"])/1e4)) != cents(overview.Cost) {
		t.Errorf("billing without tests = %d micros, overview = %d cents", billingNoTests.Totals.SettledMicros["USD"], cents(overview.Cost))
	}
	focusResp, err := alice.Get(address + "/admin/api/usage/export.csv?month=" + billMonth)
	if err != nil {
		t.Fatal(err)
	}
	defer focusResp.Body.Close()
	focusRows, err := csv.NewReader(focusResp.Body).ReadAll()
	if err != nil || len(focusRows) != billing.Count+1 {
		t.Fatalf("FOCUS CSV: %d rows, billing count %d, err=%v", len(focusRows), billing.Count, err)
	}
	fCost := slices.Index(focusRows[0], "BilledCost")
	fCur := slices.Index(focusRows[0], "BillingCurrency")
	fPending := slices.Index(focusRows[0], "x_tollarch_cost_pending")
	fCharge := slices.Index(focusRows[0], "x_tollarch_charge")
	focusSum := map[string]int64{}
	var focusNotBilled int64
	for _, r := range focusRows[1:] {
		if r[fCharge] == "not_billed" {
			focusNotBilled++
			if r[fCost] != "0.000000" || r[fPending] != "false" || r[fCur] == "" {
				t.Errorf("demo FOCUS CSV not_billed row = cost=%q currency=%q pending=%q, want 0.000000/non-empty/false", r[fCost], r[fCur], r[fPending])
			}
		}
		if r[fCost] == "" {
			continue
		}
		micros, err := strconv.ParseInt(strings.Replace(r[fCost], ".", "", 1), 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		focusSum[r[fCur]] += micros
	}
	if focusNotBilled != billing.Totals.Requests["not_billed"] {
		t.Errorf("FOCUS CSV not_billed = %d, billing totals = %d", focusNotBilled, billing.Totals.Requests["not_billed"])
	}
	if focusSum["USD"] != billing.Totals.SettledMicros["USD"] {
		t.Errorf("FOCUS CSV sum = %v, billing totals = %v", focusSum, billing.Totals.SettledMicros)
	}
	// Near midnight UTC Carol's task can also be less than ten minutes old.
	running := 0
	for _, session := range sessions.Sessions {
		if session.User == "maya" && session.Source == "header" {
			running++
		}
	}
	if running != 1 {
		t.Errorf("expected one live run for Maya, got %+v", sessions.Sessions)
	}
}

// The running task goes through the same two steps as a real request.
func TestDemoTaskGoesOn(t *testing.T) {
	if demoStepEvery != 8*time.Minute {
		t.Fatalf("tour promises a request every eight minutes, got %s", demoStepEvery)
	}
	every, takes := demoStepEvery, demoStepTakes
	defer func() { demoStepEvery, demoStepTakes = every, takes }()
	demoStepEvery, demoStepTakes = 20*time.Millisecond, 5*time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	store, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	filter := meter.UsageFilter{UserID: "maya", SessionKeyHash: h.running.key, Status: "ok"}
	before, err := ledger.QueryHistory(ctx, filter)
	if err != nil {
		t.Fatal(err)
	}
	stop := inBackground(ctx, func(ctx context.Context) {
		if err := h.keepRunning(ctx, ledger, store); err != nil && ctx.Err() == nil {
			t.Error(err)
		}
	})
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		rows, err := ledger.QueryHistory(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) >= len(before)+3 {
			if r := rows[0]; r.Microdollars == nil || r.CostPending || *r.Microdollars <= 0 {
				t.Errorf("settled without a cost: %+v", r)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatalf("%d requests after %d", len(rows), len(before))
		}
	}
	stop()
	cancel()
	// Billing must find exactly the same steps as the task, including the
	// six seeded before the simulator started and the later live requests.
	steps, err := ledger.QueryHistory(t.Context(), filter)
	if err != nil {
		t.Fatal(err)
	}
	billed, err := ledger.QueryHistory(t.Context(), meter.UsageFilter{RunID: h.running.key, Status: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 6 || !slices.EqualFunc(billed, steps, func(a, b meter.LedgerEvent) bool { return a.RequestID == b.RequestID }) {
		t.Errorf("run_id found %d requests, task has %d (%d seeded)", len(billed), len(steps), len(before))
	}
	var held int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM quota_reservations`).Scan(&held); err != nil || held > 1 {
		t.Errorf("%d requests still hold money: %v", held, err)
	}
}

func TestDemoOpensWithTheChoiceOfAccounts(t *testing.T) {
	address, signIn := startDemo(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for path, want := range map[string]string{"/": "/auth/login", "/?x=1": "", "/overview": "", "/auth/info": ""} {
		resp, err := c.Get(address + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Location"); got != want {
			t.Errorf("%s leads to %q, want %q", path, got, want)
		}
	}
	for lang, want := range map[string]string{"en": "Member with a daily spending limit", "zh": "有每日花费上限的成员"} {
		resp, err := http.Get(address + "/mock-idp/authorize?lang=" + lang)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || !strings.Contains(string(body), want) {
			t.Errorf("%s: missing time-independent description of Carol: %v", lang, err)
		}
	}
	alice := signIn("alice")
	alice.CheckRedirect = c.CheckRedirect
	resp, err := alice.Get(address + "/")
	if err != nil || resp.StatusCode != http.StatusFound || !strings.HasPrefix(resp.Header.Get("Location"), "/overview?from=") {
		t.Fatalf("the console of a member who is signed in: %v %v", resp, err)
	}
	resp.Body.Close()
}

func TestDemoHealthFollowsSwitches(t *testing.T) {
	ctx := t.Context()
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	store, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := demoStarts["working day"]
	_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", now)
	if err != nil {
		t.Fatal(err)
	}
	changes, truncated, err := store.RecentRouteHealth(ctx, now)
	if err != nil || truncated || len(changes) != 5 {
		t.Fatalf("expected the rejected key plus two cooldowns and recoveries: %v, %v", changes, err)
	}
	for _, r := range h.rows {
		if r.Time.Before(now.Add(-24*time.Hour)) || len(r.Attempts) < 2 {
			continue
		}
		if r.Attempts[0].HTTPStatus == 401 {
			if len(changes) == 0 || changes[len(changes)-1].RequestID != r.RequestID || changes[len(changes)-1].State != "credential_paused" {
				t.Fatal("missing key rejection")
			}
			changes = changes[:len(changes)-1]
			continue
		}
		if len(changes) < 2 {
			t.Fatal("missing health history")
		}
		recovered, cooldown := changes[len(changes)-2], changes[len(changes)-1]
		if cooldown.RequestID != r.RequestID || cooldown.ConnectionID != r.Attempts[0].ConnectionID || cooldown.State != "cooldown" || recovered.State != "healthy" || recovered.ConnectionID != cooldown.ConnectionID || !recovered.Time.After(cooldown.Time) {
			t.Errorf("switch %s: %v then %v", r.RequestID, cooldown, recovered)
		}
		changes = changes[:len(changes)-2]
	}
	if len(changes) != 0 {
		t.Errorf("extra health history: %v", changes)
	}
}

func TestDemoWaitsForTask(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	release := make(chan struct{})
	reader, writer := io.Pipe()
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		defer writer.Close()
		done <- runDemoWithTask(ctx, []string{"-listen", "127.0.0.1:0"}, writer, func(_ *demoHistory, ctx context.Context, _ *meter.Ledger, _ *access.SQLiteStore) error {
			<-ctx.Done()
			<-release
			return nil
		}, context.WithTimeout)
	}()
	if _, err := reader.Read(make([]byte, 4096)); err != nil {
		close(release)
		t.Fatal(err)
	}
	go io.Copy(io.Discard, reader)
	cancel()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("demo exited before the task stopped: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestDemoProviderChanges(t *testing.T) {
	address, signIn := startDemo(t)
	var result struct {
		Items []struct {
			Kind, Date    string
			Estimate      *struct{ Before, After, Difference int64 }
			Before, After struct {
				Input int64 `json:"input_microdollars_per_1m"`
			}
			Fixed, Groups []string
			Callers       []struct {
				Requests int
				Name, ID string
			}
			Effective map[string]struct{ Source string }
		}
	}
	getJSON(t, signIn("alice"), address+"/admin/api/provider-changes", &result)
	if len(result.Items) != 2 || result.Items[0].Kind != "price" || result.Items[1].Date == "" {
		t.Fatalf("notices: %+v", result)
	}
	first := result.Items[0]
	if first.Estimate == nil || first.Estimate.Difference <= 0 || first.Before.Input != 2000000 || first.After.Input != 2400000 || len(first.Groups) != 2 {
		t.Errorf("expected a positive estimate for two member groups: %+v", first)
	}
	found := false
	for _, caller := range first.Callers {
		if caller.ID == "alex" && caller.Name == "Alex Rivera" && caller.Requests > 0 {
			found = true
		}
	}
	if !found {
		t.Errorf("missing member name and ID: %+v", first.Callers)
	}
	if len(first.Fixed) != 1 || first.Fixed[0] != "tollarch/coding" || len(first.Groups) < 2 || len(first.Callers) == 0 || first.Effective["demo-gpt-6-2-sol"].Source != "official" || len(result.Items[1].Callers) == 0 {
		t.Fatalf("impact: %+v", first)
	}
}

func TestDemoSettingsCoverage(t *testing.T) {
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	ctx, now := t.Context(), demoStarts["working day"]
	svc := access.New(&config.Config{Users: demoUsers(), Groups: map[string]config.Group{"admins": {Admin: true}, "data": {}}})
	if err := svc.UseStore(filepath.Join(t.TempDir(), "demo.db")); err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	store := svc.SQLiteStore()
	_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", now)
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"alice", "bob"} {
		list, err := svc.SignIns(ctx, user, "", now)
		if err != nil || len(list.Ended) != 1 || list.Ended[0].Address != "202.96.209.5" || len(list.Active) != 0 {
			t.Errorf("missing expired sign-in for %s: %+v %v", user, list, err)
		}
	}
	pool, err := store.GetGroupSharedPool(ctx, "data")
	if err != nil || pool.CreatedAt.After(h.dataSince) || !pool.UpdatedAt.Equal(h.dataSince) {
		t.Errorf("Data created %v, updated %v, limit set %v: %v", pool.CreatedAt, pool.UpdatedAt, h.dataSince, err)
	}
	for state, query := range map[string]string{
		"disabled member":      "SELECT 1 FROM principals WHERE id='tom' AND disabled_at IS NOT NULL",
		"idle member":          "SELECT 1 FROM principals WHERE id='sam' AND NOT EXISTS(SELECT 1 FROM ledger_events WHERE user_id='sam')",
		"paused spending":      "SELECT 1 FROM quota_settings WHERE kind='member' AND target='sam' AND json_extract(value,'$[0].amount')=0",
		"paused task":          "SELECT 1 FROM session_pauses WHERE scope_user_id='omar' AND paused_until IS NOT NULL",
		"limited expiring key": "SELECT 1 FROM api_keys WHERE id='key-demo-workshop' AND user_id='bob' AND sub_budget_micros=10000000 AND expires_at IS NOT NULL AND revoked_at IS NULL AND (SELECT SUM(microdollars) FROM ledger_events WHERE key_id=api_keys.id) BETWEEN 1 AND sub_budget_micros-1",
		"revoked key":          "SELECT 1 FROM api_keys WHERE user_id='tom' AND revoked_at IS NOT NULL",
		"declined access":      "SELECT 1 FROM access_requests WHERE user_id='omar' AND status='rejected'",
		"owner":                "SELECT 1 FROM service_accounts a JOIN principals p ON p.id=a.id WHERE a.owner='alice' AND p.name='Weekly report' AND p.groups_json='[\"data\"]'",
	} {
		if err := store.DB().QueryRowContext(ctx, query).Scan(new(int)); err != nil {
			t.Errorf("%s: %v", state, err)
		}
	}
	accounts, err := svc.ServiceAccounts(ctx)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("service accounts: %d, %v", len(accounts), err)
	}
	a := accounts[0]
	if a.Revision != 2 || len(a.Keys) != 1 {
		t.Errorf("weekly report revision %d, keys %d", a.Revision, len(a.Keys))
	}
	history, err := store.QueryAuditEvents(ctx, access.AuditQuery{TargetID: a.ID})
	if err != nil || len(history) != 2 || history[1].Action != "service_account.create" || history[0].Action != "service_account.key.issue" || !history[1].CreatedAt.Before(history[0].CreatedAt) {
		t.Fatalf("weekly report history: %v, %v", history, err)
	}
	for _, r := range h.rows {
		if r.User == a.ID && !history[0].CreatedAt.Before(r.Time) {
			t.Fatal("report ran before its key was issued")
		}
	}
	for target, since := range map[string]time.Time{"data": h.dataSince, "carol": h.carolSince, "engineering": h.engineeringSince, "product": h.productSince} {
		action := "quota.settings.update"
		if target == "data" {
			action = "budget_pool.update"
		}
		entries, err := store.QueryAuditEvents(ctx, access.AuditQuery{Action: action, TargetID: target})
		if err != nil || len(entries) != 1 || !entries[0].CreatedAt.Equal(since) {
			t.Errorf("%s: expected limit at %v, got %v: %v", target, since, entries, err)
		}
	}
	change := access.ServiceAccountChange{Revision: &a.Revision, Name: a.Name, Groups: a.Groups, Owner: a.Owner}
	if _, err := svc.SaveServiceAccount(ctx, a.ID, change, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session"}); err != nil {
		t.Errorf("save unchanged: %v", err)
	}
	events, err := store.QueryAuditEvents(ctx, access.AuditQuery{Action: "quota.settings.update", Limit: 100})
	if err != nil || !strings.Contains(fmt.Sprint(events), "USD 50") || strings.Contains(fmt.Sprint(events), "USD 50.00") {
		t.Errorf("whole dollars in history: %v", err)
	}
	channels, err := store.ListChannels(ctx)
	if err != nil || len(channels) != 4 {
		t.Fatalf("accounts %d: %v", len(channels), err)
	}
	kr, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	unpriced, foreign := false, false
	for _, c := range channels {
		if c.SealedSecret == nil {
			t.Fatal("no key for", c.ID)
		}
		plain, err := kr.OpenOriginSecret(seal.KindChannel, c.ID, c.BaseURL, *c.SealedSecret)
		if err != nil || string(plain) != "fictional-demo-only-"+c.ID {
			t.Error("wrong demo key for", c.ID)
		}
		for _, m := range c.Deployments {
			unpriced = unpriced || m.PublicModel == "demo-preview" && m.RateCardID == nil
			foreign = foreign || c.Proxy == "proxy-demo" && c.PreferredCurrency == "CNY" && m.RateCardID != nil && strings.Contains(*m.RateCardID, "CNY")
		}
	}
	if !unpriced || !foreign {
		t.Error("missing unpriced model or CNY route with proxy")
	}
}

func TestDemoAfterTwentyHours(t *testing.T) {
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	ctx, now := t.Context(), demoStarts["before UTC midnight"]
	store, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", now)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	end := now.Add(20 * time.Hour)
	err = h.runTasks(ctx, ledger, store, func() time.Time { return now }, func(d time.Duration) bool {
		now = now.Add(d)
		return now.Before(end)
	})
	if err != nil {
		t.Fatal(err)
	}
	checkDemoRefusals(t, ledger, h.dataLimit, 3)
	reset := end.Truncate(24 * time.Hour)
	rows, err := ledger.QueryHistoryAsc(ctx, meter.UsageFilter{From: reset, UserID: "carol"})
	if err != nil || len(rows) < 4 {
		t.Fatalf("Carol after reset: %d rows, %v", len(rows), err)
	}
	last := rows[len(rows)-1]
	if rows[0].CreatedAt.Sub(reset) > 16*time.Minute || rows[len(rows)-2].CreatedAt.Sub(reset) < 210*time.Minute {
		t.Error("Carol did not work across four hours")
	}
	if last.Status != "denied" || last.CreatedAt.Sub(reset) < 225*time.Minute || last.CreatedAt.Sub(reset) > 245*time.Minute {
		t.Errorf("refused at %s: %s", last.CreatedAt, last.Status)
	}
	for i, r := range rows[:len(rows)-1] {
		if r.Status != "ok" || r.LatencyMS < 1000 || rows[i+1].CreatedAt.Sub(r.CreatedAt) < time.Minute {
			t.Fatalf("Carol step %d at %s in %dms", i, r.CreatedAt, r.LatencyMS)
		}
	}
	recent, err := ledger.QueryHistory(ctx, meter.UsageFilter{From: end.Add(-time.Hour), Status: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, r := range recent {
		seen[r.UserID] = true
	}
	if len(seen) < 3 {
		t.Errorf("recent callers: %v", seen)
	}
	spend, err := quota.ReadSpend(ctx, store, "carol", end, quota.Calendar{Location: time.UTC}, []quota.Limit{{Currency: "USD", Period: quota.Daily, Amount: demoCarolDay}}, nil)
	if err != nil || len(spend) != 1 || spend[0].Spent == nil || *spend[0].Spent < demoCarolDay*8/10 || *spend[0].Spent >= demoCarolDay {
		t.Errorf("Carol after midnight: %+v %v", spend, err)
	}
}

func checkDemoRefusals(t *testing.T, ledger *meter.Ledger, shared int64, want int) {
	t.Helper()
	rows, err := ledger.QueryHistoryAsc(t.Context(), meter.UsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for i, row := range rows {
		if row.Status != "denied" {
			continue
		}
		b := row.Refusal
		if row.PriceSource == "no_egress" {
			if b != nil {
				t.Fatal("guardrail has a budget decision")
			}
			continue
		}
		count++
		period, layer, owner, limit := quota.Daily, "person", "carol", demoCarolDay
		if row.UserID == reportID {
			period, layer, owner, limit = quota.Monthly, "group_pool", "data", shared
			if b == nil || b.OwnerName != "Data" {
				t.Fatal("missing Data refusal")
			}
		}
		start, reset := quota.Window(row.CreatedAt, time.UTC, period)
		var spent int64
		for _, r := range rows[:i] {
			if r.CreatedAt.Before(start) || r.Microdollars == nil || meter.IsProbe(r.Capability) {
				continue
			}
			if r.UserID == owner || demoPerson(r.UserID).team() == owner {
				spent += *r.Microdollars
			}
		}
		if !b.Valid() || b.Layer != layer || b.OwnerID != owner || b.Currency != "USD" ||
			b.Period != period.Unit() || !b.ResetsAt.Equal(reset) || b.Paused ||
			*b.LimitMicros != limit || b.SpentMicros == nil || *b.SpentMicros != spent ||
			b.HeldMicros == nil || *b.HeldMicros != 0 || b.NeededMicros == nil || *b.NeededMicros <= limit-spent {
			t.Fatalf("%s spent %d of %d before refusal: %+v", owner, spent, limit, b)
		}
	}
	if count != want {
		t.Fatalf("got %d budget refusals, want %d", count, want)
	}
}

func TestDemoTime(t *testing.T) {
	clearDemoConfig(t)
	t.Setenv("TOLLARCH_DEMO_PUBLIC_URL", "")
	const stamp = "2020-12-15T10:00:00Z"
	address, login := startDemo(t, "-demo-time", stamp)
	bob := login("bob")
	var usage struct{ Daily []struct{ Day string } }
	getJSON(t, bob, address+"/portal/api/usage/daily", &usage)
	if len(usage.Daily) != 30 || usage.Daily[29].Day != stamp[:10] {
		t.Fatal("daily usage does not end on the demo date")
	}
	var account struct {
		Browsers []struct {
			At      string `json:"signed_in_at"`
			Current bool
		}
		Ended []struct{ Address string }
	}
	getJSON(t, bob, address+"/portal/api/sign-ins", &account)
	if len(account.Browsers) != 1 || !account.Browsers[0].Current || account.Browsers[0].At != stamp {
		t.Fatalf("sign-in on the demo clock: %+v", account)
	}
	alice := login("alice")
	// The reserve account and its model were turned off together at
	// 06:01, the time of the switch in the demo audit log.
	type disabled struct {
		Connection, State, Model string
		At                       string `json:"disabled_at"`
	}
	for _, path := range []string{"flows", "events"} {
		var stats struct {
			Verdict struct{ Providers []disabled } `json:"health_verdict"`
			Alerts  []disabled
		}
		getJSON(t, alice, address+"/admin/api/stats/"+path, &stats)
		for kind, entries := range map[string][]disabled{"account": stats.Verdict.Providers, "model": stats.Alerts} {
			if !slices.ContainsFunc(entries, func(d disabled) bool {
				return d.Connection == reserveAccount && d.State == "disabled" && d.At == "2020-12-15T06:01:00Z" && (kind == "account" || d.Model == "demo-qwen4-max")
			}) {
				t.Errorf("%s: missing %s switch at 06:01: %+v", path, kind, entries)
			}
		}
	}
	// No new requests run on the demo clock. Follow Maya's task into billing.
	type task struct {
		ID, User string
		Requests int
	}
	var live struct{ Sessions []task }
	getJSON(t, alice, address+"/admin/api/sessions/live", &live)
	i := slices.IndexFunc(live.Sessions, func(s task) bool { return s.User == "maya" })
	if i < 0 || live.Sessions[i].ID == "" || live.Sessions[i].Requests != 6 {
		t.Fatal("missing seeded task on the demo clock")
	}
	var bill struct{ Count int }
	getJSON(t, alice, address+"/admin/api/usage/billing?month="+stamp[:7]+"&run_id="+live.Sessions[i].ID, &bill)
	if bill.Count != live.Sessions[i].Requests {
		t.Errorf("billing shows %d of %d seeded task requests", bill.Count, live.Sessions[i].Requests)
	}
	var changes struct{ Events []access.AuditEvent }
	getJSON(t, alice, address+"/admin/api/audit?kind=config&limit=100", &changes)
	if len(changes.Events) < 2 {
		t.Fatal("missing demo changes")
	}
	for _, event := range changes.Events {
		if event.ID != "aud_"+sha256Hex(stamp)[:8]+event.RequestID {
			t.Fatalf("unstable audit ID for %s", event.Action)
		}
	}
	// Callers of the last 30 days and an estimate exist only on the demo clock.
	type notice struct {
		ID, Kind, Later string
		Deferred        bool
		Estimate        *struct{ Difference int64 }
		Callers         []struct{ Requests int }
	}
	var notices struct{ Items []notice }
	getJSON(t, alice, address+"/admin/api/provider-changes", &notices)
	if len(notices.Items) != 2 || notices.Items[0].Kind != "price" || len(notices.Items[0].Callers) == 0 || notices.Items[0].Estimate == nil || notices.Items[0].Estimate.Difference <= 0 {
		t.Fatalf("notices on the demo clock: %+v", notices)
	}
	remind, _ := http.NewRequest(http.MethodPut, address+"/admin/api/provider-changes", strings.NewReader(fmt.Sprintf(`{"id":%q,"decision":"later"}`, notices.Items[0].ID)))
	remind.Header.Set("Content-Type", "application/json")
	remind.Header.Set("Origin", address)
	put, err := alice.Do(remind)
	if err != nil {
		t.Fatal(err)
	}
	put.Body.Close()
	notices.Items = nil
	getJSON(t, alice, address+"/admin/api/provider-changes", &notices)
	if put.StatusCode != http.StatusOK || len(notices.Items) != 2 || !notices.Items[0].Deferred || notices.Items[0].Later != "2020-12-16T10:00:00Z" {
		t.Fatalf("reminder on the demo clock: %d %+v", put.StatusCode, notices)
	}
	type item struct{ Kind, ID string }
	var pending struct{ Actionable, Watch []item }
	getJSON(t, alice, address+"/admin/api/pending", &pending)
	if want := (item{"provider_change", notices.Items[0].ID}); !slices.Contains(pending.Watch, want) || slices.Contains(pending.Actionable, want) {
		t.Errorf("the count of the sidebar uses another clock: %+v", pending)
	}
	alice.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := alice.Get(address + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/overview?from=2020-11-16&to=2020-12-15" {
		t.Fatalf("overview opened at %q", got)
	}
	// All of it is older than the real clock keeps addresses.
	getJSON(t, bob, address+"/portal/api/sign-ins", &account)
	if len(account.Ended) != 1 || account.Ended[0].Address == "" {
		t.Errorf("the ended sign-in is gone: %+v", account.Ended)
	}
	var records struct {
		Rows []struct {
			ClientIP string `json:"client_ip"`
		}
	}
	getJSON(t, alice, address+"/admin/api/audit?range=all&limit=100&include_config=0", &records)
	kept := 0
	for _, r := range records.Rows {
		if r.ClientIP != "" {
			kept++
		}
	}
	if kept == 0 {
		t.Errorf("no address in %d request records", len(records.Rows))
	}
}

func TestDemoTimeLocalOnly(t *testing.T) {
	clearDemoConfig(t)
	t.Setenv("TOLLARCH_DEMO_PUBLIC_URL", "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, extra := range [][]string{
		{"-listen", ":0"}, {"-public-url", "https://demo.example"}, {"-config", "real.yaml"}, {"-demo-time", "bad"},
	} {
		args := append([]string{"-listen", "127.0.0.1:0", "-demo-time", "2026-12-15T10:00:00Z"}, extra...)
		if err := runDemoWithContext(ctx, args, io.Discard); err == nil || !strings.Contains(err.Error(), "demo-time") {
			t.Errorf("expected demo-time refusal with %v, got %v", extra, err)
		}
	}
	t.Setenv("TOLLARCH_DATABASE_URL", "postgres://localhost/real")
	if err := runDemoWithContext(ctx, []string{"-listen", "127.0.0.1:0", "-demo-time", "2026-12-15T10:00:00Z"}, io.Discard); err == nil || !strings.Contains(err.Error(), "TOLLARCH_DATABASE_URL") {
		t.Errorf("expected database refusal, got %v", err)
	}
}
