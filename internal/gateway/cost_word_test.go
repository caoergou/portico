package gateway

import (
	"encoding/csv"
	"encoding/json"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
)

var taskHash = strings.Repeat("c", 64)

// wordRows are requests of one task, by the verdict on their cost. Refusals are
// recorded in every way that the gateway has used for them.
func wordRows(at time.Time) (rows []meter.Row, charges map[string]string) {
	cents := int64(20_000)
	counted := []meter.Dim{{Dim: "input_tokens", Quantity: 3, PriceStatus: "unknown"}, {Dim: "output_tokens", Quantity: 1, PriceStatus: "unknown"}}
	priced := []meter.Dim{{Dim: "input_tokens", Quantity: 3, Currency: "USD", Cost: 0.02, PriceStatus: "known"}}
	charges = map[string]string{}
	add := func(id, charge string, r meter.Row) {
		charges[id] = charge
		r.RequestID, r.User, r.KeyID, r.Client = id, "bob", "key1", "codex"
		r.Time = at.Add(time.Duration(len(rows)) * time.Second)
		r.Capability, r.RequestedModel = "model:managed/echo", "echo"
		r.SessionKeyHash, r.SessionSource = taskHash, "header"
		r.CostPending = r.Microdollars == nil
		rows = append(rows, r)
	}
	add("known", "", meter.Row{Status: "ok", Microdollars: &cents, Currency: "USD", PriceSource: "rate_card", Dims: priced, Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200, Dims: priced}}})
	add("canceled", chargePending, meter.Row{Status: "aborted", Error: "context canceled",
		Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 200, FailureStage: model.StageReading, EndedBy: meter.EndedByClient}}})
	add("lost", chargePending, meter.Row{Status: "unknown", Error: model.ErrAcceptanceUnknown.Error(), Attempts: []meter.Attempt{{Status: "unknown"}}})
	add("no-usage", chargePending, meter.Row{Status: "ok", Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200}}})
	add("running", chargePending, meter.Row{Status: "pending"})
	add("unpriced", chargeUnpriced, meter.Row{Status: "ok", Dims: counted, Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200, Dims: counted}}})
	add("limit", chargeNotBilled, meter.Row{Status: "denied", Error: access.ErrBudget.Error()})
	add("rate-limit", chargeNotBilled, meter.Row{Status: "denied", Error: "principal_rate_limited"})
	add("no-price", chargeNotBilled, meter.Row{Status: "denied", Error: quota.ErrUnpriced.Error()})
	add("imported", chargeNotBilled, meter.Row{Status: "denied", PriceSource: priceNoEgress, Microdollars: new(int64)})
	// Only the skipped provider tells that nothing was sent.
	add("cooling", chargeNotBilled, meter.Row{Status: "error", Error: errModelFailure.Error(), Skipped: []meter.SkippedChannel{{DeploymentID: "d", Reason: "rate_limited"}}})
	add("provider-429", chargeNotBilled, meter.Row{Status: "error", Error: errModelFailure.Error(), Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429}}})
	return rows, charges
}

// The pages translate the charge and nothing else, so it has to be the same in
// every answer about one request.
func TestOneChargeOnEveryPage(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		statsSession(t, e)
		rows, want := wordRows(time.Now().UTC().Add(-time.Hour))
		recordRequests(t, e, rows...)
		type record struct {
			ID      string `json:"request_id"`
			Charge  string `json:"charge"`
			Pending bool   `json:"cost_pending"`
		}
		check := func(page string, list []record, expected ...string) {
			t.Helper()
			seen := []string{}
			for _, r := range list {
				seen = append(seen, r.ID)
				if r.Charge != want[r.ID] {
					t.Errorf("%s: %s has charge %q, want %q", page, r.ID, r.Charge, want[r.ID])
				}
			}
			slices.Sort(expected)
			slices.Sort(seen)
			if !slices.Equal(seen, expected) {
				t.Errorf("%s shows %v, want %v", page, seen, expected)
			}
		}
		read := func(path, user string, out any) {
			t.Helper()
			w := limitsResponse(e, "GET", path, user, "", "")
			if err := json.Unmarshal(w.Body.Bytes(), out); w.Code != 200 || err != nil {
				t.Fatalf("%s: HTTP %d, %v", path, w.Code, err)
			}
		}
		all := slices.Collect(maps.Keys(want))

		var usage struct{ Recent []record }
		read("/portal/api/usage?n=50", "bob", &usage)
		check("My usage", usage.Recent, all...)

		var audit struct{ Rows []record }
		read("/admin/api/audit?limit=50", "alice", &audit)
		check("request records", audit.Rows, all...)

		var health struct{ Events []record }
		read("/admin/api/stats/events", "alice", &health)
		check("System health", health.Events, "canceled", "lost", "limit", "rate-limit", "no-price", "imported", "cooling", "provider-429")

		var activity struct {
			Rows   []record `json:"rows"`
			Failed []record `json:"failed_rows"`
		}
		read("/admin/api/stats/model?model=echo", "alice", &activity)
		for _, r := range slices.Concat(activity.Rows, activity.Failed) {
			if r.Charge != want[r.ID] {
				t.Errorf("model page: %s has charge %q, want %q", r.ID, r.Charge, want[r.ID])
			}
		}
		if len(activity.Rows) != 10 {
			t.Errorf("model page shows %d requests, want the newest 10", len(activity.Rows))
		}

		for path, user := range map[string]string{"/portal/api/sessions/": "bob", "/admin/api/sessions/": "alice"} {
			var task struct {
				Session struct {
					Pending  int              `json:"pending_cost_rows"`
					Unpriced int              `json:"unpriced_rows"`
					Denied   int              `json:"denied"`
					Cost     map[string]int64 `json:"cost_microdollars"`
				}
				Steps []record
			}
			read(path+taskHash, user, &task)
			check(path, task.Steps, all...)
			for _, r := range task.Steps {
				if unknown := want[r.ID] == chargePending || want[r.ID] == chargeUnpriced; r.Pending != unknown {
					t.Errorf("%s: %s has cost_pending %v", path, r.ID, r.Pending)
				}
			}
			if s := task.Session; s.Pending != 5 || s.Unpriced != 1 || s.Denied != 4 || !maps.Equal(s.Cost, map[string]int64{"USD": 20_000}) {
				t.Errorf("%s: totals %+v", path, s)
			}
		}

		if !e.g.Ledger.HasStore() {
			return // the export reads the store alone
		}
		raw := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv", "alice", "", "", 200).Body.String()
		lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
		if err != nil || len(lines) == 0 {
			t.Fatalf("export: %v %s", err, raw)
		}
		cols := indexCSVColumns(lines[0])
		exported := []record{}
		for _, line := range lines[1:] {
			id := line[cols["x_tollarch_request_id"]]
			exported = append(exported, record{ID: id, Charge: line[cols["x_tollarch_charge"]]})
			amount, pending := line[cols["BilledCost"]], line[cols["x_tollarch_cost_pending"]]
			switch want[id] {
			case "":
				if amount == "" || pending != "false" {
					t.Errorf("export: %v settled row missing amount or still pending", line)
				}
			case chargeNotBilled:
				if amount != "0.000000" || pending != "false" {
					t.Errorf("export: %v unbilled row has amount %q pending %q, want 0.000000/false", line, amount, pending)
				}
			default:
				if amount != "" || pending != "true" {
					t.Errorf("export: %v unknown-cost row has amount %q pending %q, want empty/true", line, amount, pending)
				}
			}
		}
		check("export", exported, all...)
	})
}

// A refusal never had an amount: a task costs the same with and without it.
func TestRefusalsLeaveTheMoneyOfATaskAlone(t *testing.T) {
	rows, charges := wordRows(time.Now().UTC())
	partial := []meter.Dim{{Dim: "input_tokens", Quantity: 3, Currency: "EUR", Cost: 0.5, PriceStatus: "known"}, {Dim: "output_tokens", Quantity: 1, PriceStatus: "unknown"}}
	rows = append(rows, meter.Row{RequestID: "partial", Capability: "model:managed/echo", Status: "ok", CostPending: true, Dims: partial, Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200, Dims: partial}}})
	e := setup(t)
	recordRequests(t, e, rows...)
	events, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{})
	if err != nil || len(events) != len(rows) {
		t.Fatalf("%d events, %v", len(events), err)
	}
	var with, without sessionTotals
	refused := 0
	for _, ev := range events {
		addSessionEvent(t, &with, ev)
		if charges[ev.RequestID] == chargeNotBilled {
			refused++
			continue
		}
		addSessionEvent(t, &without, ev)
	}
	with.finish()
	without.finish()
	if want := map[string]int64{"USD": 20_000, "EUR": 500_000}; !maps.Equal(with.CostMicrodollars, want) || !maps.Equal(without.CostMicrodollars, want) {
		t.Errorf("cost with refusals %v, without %v, want %v", with.CostMicrodollars, without.CostMicrodollars, want)
	}
	if refused != 6 || with.Requests != without.Requests+refused || with.PendingCostRows != without.PendingCostRows || with.UnpricedRows != without.UnpricedRows ||
		!maps.Equal(with.MostExpensiveRequestID, without.MostExpensiveRequestID) {
		t.Errorf("with %d refusals %+v, without %+v", refused, with, without)
	}
}

// A zero that a record holds for a request without a charge is no amount: it adds
// no currency and never ranks as the most expensive request.
func TestNotBilledAddsNoCurrencyToATask(t *testing.T) {
	var s sessionTotals
	for _, ev := range []meter.LedgerEvent{
		{RequestID: "never-sent", Status: "error", Capability: "model:m", ErrorCode: "route_cooling_down", Microdollars: new(int64), Currency: "CNY", PriceSource: "rate_card"},
		{RequestID: "refused", Status: "denied", Capability: "model:m", ErrorCode: "principal_rate_limited", Microdollars: new(int64), Currency: "EUR", PriceSource: priceNoEgress},
		{RequestID: "rejected", Status: "error", Capability: "model:m", Microdollars: new(int64), Currency: "GBP", PriceSource: "rate_card", AttemptsJSON: `[{"status":"error","http_status":429}]`},
	} {
		if step := addSessionEvent(t, &s, ev); step.Charge != chargeNotBilled || step.Microdollars != nil || step.Currency != "" || step.CostPending {
			t.Errorf("%s: %+v", ev.RequestID, step)
		}
	}
	free := meter.LedgerEvent{RequestID: "free", Status: "ok", Capability: "model:m", Microdollars: new(int64), Currency: "USD", PriceSource: "rate_card"}
	addSessionEvent(t, &s, free)
	s.finish()
	if !maps.Equal(s.CostMicrodollars, map[string]int64{"USD": 0}) || !maps.Equal(s.MostExpensiveRequestID, map[string]string{"USD": "free"}) || s.PendingCostRows != 0 {
		t.Errorf("totals %+v", s)
	}
}

// Every mix of the columns that say what a request cost gets one verdict and one
// amount, whichever answer reads it. Each row is written as it is, because old
// versions and copied databases do not have what today's writers guarantee.
func TestOneVerdictForEveryStoredCost(t *testing.T) {
	e, _ := storedEnv(t)
	statsSession(t, e)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	want := map[string]string{} // the amount in USD, or no entry
	n := 0
	for _, status := range []string{"ok", "error", "unknown"} {
		for _, micros := range []any{nil, int64(0), int64(250_000), int64(-5)} {
			for _, currency := range []string{"", "usd", "??"} {
				for _, source := range []string{"", "rate_card", "unknown"} {
					for pending := range 2 {
						n++
						id := strings.Join([]string{"r", strconv.Itoa(n)}, "-")
						if (status != "unknown") && pending == 0 && source != "unknown" && currency != "??" && (micros == int64(0) || micros == int64(250_000)) {
							want[id] = map[any]string{int64(0): "0.000000", int64(250_000): "0.250000"}[micros]
						}
						if _, err := e.g.Access.SQLiteStore().DB().Exec(`INSERT INTO ledger_events (id, request_id, user_id, key_id, capability, requested_model, session_key_hash, session_source,
							status, microdollars, currency, price_source, cost_pending, attempts_json, created_at) VALUES (?, ?, 'bob', 'key1', 'model:managed/echo', 'echo', ?, 'header', ?, ?, ?, ?, ?, '[{"status":"ok","http_status":200}]', ?)`,
							id, id, taskHash, status, micros, currency, source, pending, at.Add(time.Duration(n)*time.Second).Format("2006-01-02T15:04:05.000000000Z")); err != nil {
							t.Fatal(err)
						}
					}
				}
			}
		}
	}
	type record struct {
		ID     string             `json:"request_id"`
		Charge string             `json:"charge"`
		Cost   map[string]float64 `json:"cost"`
		Micros *int64             `json:"microdollars"`
		// Only the administrator's answers and the steps name it.
		Currency string `json:"currency"`
	}
	seen := 0
	check := func(page, id, charge, amount string, hasAmount bool) {
		t.Helper()
		seen++
		known := want[id]
		if (charge == "") != (known != "") || known != "" && (!hasAmount || amount != known) {
			t.Errorf("%s: %s has charge %q and amount %q, want amount %q", page, id, charge, amount, known)
		}
	}
	read := func(path, user string, out any) {
		t.Helper()
		if w := limitsResponse(e, "GET", path, user, "", ""); w.Code != 200 || json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("%s: HTTP %d %s", path, w.Code, w.Body)
		}
	}
	var usage struct{ Recent []record }
	read("/portal/api/usage?n=500", "bob", &usage)
	for _, r := range usage.Recent {
		v, ok := r.Cost["USD"]
		check("My usage", r.ID, r.Charge, strconv.FormatFloat(v, 'f', 6, 64), ok)
	}
	var audit struct{ Rows []record }
	read("/admin/api/audit?limit=500", "alice", &audit)
	for _, r := range audit.Rows {
		micros := int64(-1)
		if r.Micros != nil {
			micros = *r.Micros
		}
		// The page needs the currency beside the amount.
		check("request records", r.ID, r.Charge, formatMicrodollarsUSD(micros), r.Micros != nil && r.Currency == "USD")
	}
	total := int64(0)
	for offset := 0; offset < n; offset += 100 {
		var task struct {
			Session struct {
				Cost map[string]int64 `json:"cost_microdollars"`
			}
			Steps []record
		}
		read("/portal/api/sessions/"+taskHash+"?limit=100&offset="+strconv.Itoa(offset), "bob", &task)
		for _, r := range task.Steps {
			amount := ""
			if r.Micros != nil {
				amount = formatMicrodollarsUSD(*r.Micros)
			}
			check("task session", r.ID, r.Charge, amount, r.Micros != nil)
		}
		total = task.Session.Cost["USD"]
	}
	raw := limitsResponse(e, "GET", "/admin/api/usage/export.csv", "alice", "", "").Body.String()
	lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil || len(lines) == 0 {
		t.Fatalf("export: %v", err)
	}
	cols := indexCSVColumns(lines[0])
	for _, line := range lines[1:] {
		amount := line[cols["BilledCost"]]
		check("export", line[cols["x_tollarch_request_id"]], line[cols["x_tollarch_charge"]], amount, amount != "")
		if pending := line[cols["x_tollarch_cost_pending"]] == "true"; pending != (amount == "") {
			t.Errorf("export: pending %v beside the amount %q", pending, amount)
		}
	}
	if seen != 4*n || total != 8*250_000 {
		t.Errorf("%d of %d records checked, the task cost %d", seen, 4*n, total)
	}
}

// Most rows of an export and of a task are settled. Their verdict decodes nothing.
func TestVerdictOnASettledCostDecodesNothing(t *testing.T) {
	list := `[{"status":"ok","http_status":200}]`
	ev := meter.LedgerEvent{Status: "ok", Capability: "model:m", Microdollars: new(int64), Currency: "USD", PriceSource: "rate_card", AttemptsJSON: list, DimsJSON: list, SkippedJSON: list}
	if n := testing.AllocsPerRun(50, func() {
		if _, charge := eventCharge(ev); charge != "" {
			t.Fatal(charge)
		}
	}); n != 0 {
		t.Errorf("%v allocations for a settled row", n)
	}
}

func TestAttemptCost(t *testing.T) {
	usage := []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: 0.01}, {Dim: "output_tokens", Currency: "USD", Cost: 0.02}}
	for _, tc := range []struct {
		name    string
		attempt meter.Attempt
		settled bool
		unknown int
		usd     float64
	}{
		{"success", meter.Attempt{Status: "ok", Dims: usage}, false, 0, 0.03},
		{"success without usage", meter.Attempt{Status: "ok"}, false, 1, 0},
		{"success without usage in a settled request", meter.Attempt{Status: "ok"}, true, 0, 0},
		{"lost call beside a settled one", meter.Attempt{Status: "unknown"}, true, 1, 0},
		{"unconfirmed call with usage", meter.Attempt{Status: "unknown", Dims: usage}, false, 1, 0.03},
		{"input only", meter.Attempt{Status: "error", HTTPStatus: 200, Dims: usage[:1]}, false, 1, 0.01},
		{"amount without a currency", meter.Attempt{Status: "ok", Dims: []meter.Dim{{Dim: "input_tokens", Cost: 1}, {Dim: "output_tokens"}}}, false, 1, 0},
		{"refusal", meter.Attempt{Status: "error", HTTPStatus: 429}, false, 0, 0},
		{"refusal with usage", meter.Attempt{Status: "error", HTTPStatus: 429, Dims: usage}, false, 0, 0.03},
	} {
		got := attemptCost(tc.attempt, tc.settled)
		if got.PendingCostRows != tc.unknown || math.Abs(got.Cost["USD"]-tc.usd) > 1e-9 {
			t.Errorf("%s: %+v, want %d unknown and USD %v", tc.name, got, tc.unknown, tc.usd)
		}
	}
}

// One request can visit two providers. The refused attempt adds neither a
// charge nor an unknown amount, including on the account it switched away from.
func TestAttemptChargesAcrossPages(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-key-gpt-fo-0001")
	for _, id := range []string{"primary", "backup"} {
		if _, err := e.g.saveChannel(Channel{
			ID: id, ConnectionID: id, Name: id, Protocol: "openai-chat",
			BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			PublicModel: "gpt-fo", UpstreamModel: id, Enabled: true, Priority: 10,
		}, true); err != nil {
			t.Fatal(err)
		}
	}
	paid := meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: 0.01}, {Dim: "output_tokens", Currency: "USD"}}}
	free := meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: []meter.Dim{{Dim: "input_tokens", Currency: "EUR"}, {Dim: "output_tokens", Currency: "EUR"}}}
	unpriced := meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: []meter.Dim{{Dim: "input_tokens", PriceStatus: "unknown"}, {Dim: "output_tokens", PriceStatus: "unknown"}}}
	stream := true
	cases := []struct {
		id, status, charge string
		attempts           []meter.Attempt
	}{
		{"switch", "ok", "", []meter.Attempt{{Status: "error", HTTPStatus: 429}, paid}},
		{"refused", "error", chargeNotBilled, []meter.Attempt{{Status: "error", HTTPStatus: 503, FailureClass: "overloaded"}}},
		{"unconfirmed", "error", chargePending, []meter.Attempt{{Status: "error", HTTPStatus: 503}}},
		{"after-content", "error", chargePending, []meter.Attempt{{Status: "error", HTTPStatus: 200, Stream: &stream, FailureClass: "overloaded", FirstByteMS: new(int64)}}},
		{"cancel", "aborted", chargePending, []meter.Attempt{{Status: "error", HTTPStatus: 200, FailureStage: model.StageReading, EndedBy: meter.EndedByClient}}},
		{"timeout", "unknown", chargePending, []meter.Attempt{{Status: "unknown", TimedOut: true, SentMS: new(int64)}}},
		{"interrupted", "error", chargePending, []meter.Attempt{{Status: "error", HTTPStatus: 200, Stream: &stream, FailureStage: model.StageReading}}},
		{"uncertain", "unknown", chargePending, []meter.Attempt{{Status: "unknown", HTTPStatus: 503, ReplyBytes: 100}}},
		{"no-usage", "ok", chargePending, []meter.Attempt{{Status: "ok", HTTPStatus: 200}}},
		{"no-price", "ok", chargeUnpriced, []meter.Attempt{unpriced}},
		{"free", "ok", "", []meter.Attempt{free}},
		{"denied", "denied", chargeNotBilled, nil},
		{"paid", "ok", "", []meter.Attempt{paid}},
	}
	want := map[string]string{}
	unknown := 0
	for i, tc := range cases {
		want[tc.id] = tc.charge
		pending := tc.charge == chargePending || tc.charge == chargeUnpriced
		if pending {
			unknown++
		}
		r := meter.Row{
			Time: now.Add(-time.Duration(i+1) * time.Minute), RequestID: tc.id, User: "bob", KeyID: "key1",
			Capability: "model:managed/gpt-fo", RequestedModel: "gpt-fo", Status: tc.status,
			Attempts: tc.attempts, CostPending: tc.charge != "",
		}
		for j := range r.Attempts {
			a := &r.Attempts[j]
			a.ConnectionID = []string{"primary", "backup"}[j]
			a.DeploymentID = a.ConnectionID
			r.Dims = a.Dims
		}
		recordRequests(t, e, r)
	}
	type record struct {
		ID     string `json:"request_id"`
		Charge string `json:"charge"`
	}
	check := func(page string, rows []record) {
		got := map[string]string{}
		for _, r := range rows {
			got[r.ID] = r.Charge
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s charges %v, want %v", page, got, want)
		}
	}
	var audit struct{ Rows []record }
	readAsAdmin(t, e, "audit", &audit)
	check("Request records", audit.Rows)
	var usage struct {
		Recent  []record
		Summary memberUsageSummary
	}
	w := limitsRequest(t, e, "GET", "/portal/api/usage?limit=50", "bob", "", "", 200)
	if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	check("My usage", usage.Recent)
	type totals struct {
		Pending int `json:"pending_cost_rows"`
	}
	var overview totals
	readAsAdmin(t, e, "overview", &overview)
	var people struct {
		People []struct {
			User string
			totals
		}
	}
	readAsAdmin(t, e, "people", &people)
	member := -1
	for _, p := range people.People {
		if p.User == "bob" {
			member = p.Pending
		}
	}
	var channels struct {
		Models  map[string]adminModelSummary `json:"model_summaries"`
		Overall adminModelsOverview30d       `json:"stats_30d"`
	}
	readAsAdmin(t, e, "channels", &channels)
	modelPending := channels.Models["gpt-fo"].PendingCostRows30d
	if modelPending == nil || channels.Overall.PendingCostRows == nil {
		t.Fatal("missing model totals")
	}
	var providers struct{ Upstreams []statsUpstream }
	readAsAdmin(t, e, "stats/upstreams", &providers)
	if len(providers.Upstreams) != 2 {
		t.Fatalf("providers: %+v", providers.Upstreams)
	}
	counts := map[string]int{
		"Overview": overview.Pending, "Members": member,
		"My usage": usage.Summary.PendingCostRows + usage.Summary.UnpricedRows,
		"Models":   *modelPending, "All models": *channels.Overall.PendingCostRows,
	}
	for _, u := range providers.Upstreams {
		counts["Providers"] += u.PendingCostRows
		if u.ID == "backup" && (u.PendingCostRows != 0 || u.Requests != 1) {
			t.Errorf("backup: %+v", u)
		}
	}
	for page, n := range counts {
		if n != unknown {
			t.Errorf("%s: %d unknown, want %d", page, n, unknown)
		}
	}
}
