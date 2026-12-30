package gateway

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func createMemberKey(t *testing.T, e *env, user, body string) string {
	t.Helper()
	w := limitsRequest(t, e, "POST", "/portal/api/keys", user, "", body, 201)
	var out struct {
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Meta.ID == "" {
		t.Fatalf("create key: %v %s", err, w.Body)
	}
	return out.Meta.ID
}

type listedKey struct {
	ID                string `json:"id"`
	SubBudgetMicros   *int64 `json:"sub_budget_micros"`
	SubBudgetCurrency string `json:"sub_budget_currency"`
	Month             *struct {
		Calls           int                `json:"calls"`
		Cost            map[string]float64 `json:"cost"`
		PendingCostRows int                `json:"pending_cost_rows"`
	} `json:"month"`
}

func listMemberKeys(t *testing.T, e *env, user string) (map[string]listedKey, []map[string]any) {
	t.Helper()
	w := limitsRequest(t, e, "GET", "/portal/api/keys", user, "", "", 200)
	var typed struct {
		Keys []listedKey `json:"keys"`
	}
	var raw struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &typed); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	byID := map[string]listedKey{}
	for _, k := range typed.Keys {
		byID[k.ID] = k
	}
	return byID, raw.Keys
}

// Each key carries this month's requests and spend from the ledger. Currencies
// stay apart, an unpriced request counts as a request with its cost unknown,
// and provider tests, other people and other months are left out.
func TestMemberKeyListShowsThisMonthPerKey(t *testing.T) {
	e := limitsFixture(t)
	busy := createMemberKey(t, e, "bob", `{"name":"laptop"}`)
	quiet := createMemberKey(t, e, "bob", `{"name":"desktop"}`)
	unused := createMemberKey(t, e, "bob", `{"name":"spare"}`)

	now := time.Now().UTC()
	lastMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).Add(-time.Hour)
	micros := func(v int64) *int64 { return &v }
	tokens := func(currency string, cost float64) []meter.Dim {
		return []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: currency, Cost: cost}, {Dim: "output_tokens", Quantity: 5, Currency: currency}}
	}
	rows := []meter.Row{
		{Time: now, User: "bob", KeyID: busy, Capability: "model:mock/echo", Status: "ok", Microdollars: micros(1_500_000), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", 1.5)},
		{Time: now, User: "bob", KeyID: busy, Capability: "model:mock/echo", Status: "ok", Microdollars: micros(6_000_000), Currency: "CNY", PriceSource: "rate_card", Dims: tokens("CNY", 6)},
		{Time: now, User: "bob", KeyID: busy, Capability: "model:mock/echo", Status: "ok", CostPending: true},
		{Time: now, User: "bob", KeyID: busy, Capability: meter.ProbeCapability + "alpha", Status: "ok", Microdollars: micros(9_000_000), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", 9)},
		{Time: now, User: "alice", KeyID: busy, Capability: "model:mock/echo", Status: "ok", Microdollars: micros(9_000_000), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", 9)},
		{Time: lastMonth, User: "bob", KeyID: busy, Capability: "model:mock/echo", Status: "ok", Microdollars: micros(9_000_000), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", 9)},
		{Time: now, User: "bob", KeyID: quiet, Capability: "model:mock/echo", Status: "denied", Microdollars: micros(0), PriceSource: priceNoEgress},
	}
	for i, row := range rows {
		row.RequestID = "req-month-" + string(rune('a'+i))
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}

	byID, raw := listMemberKeys(t, e, "bob")
	got := byID[busy].Month
	if got == nil || got.Calls != 3 || got.PendingCostRows != 1 ||
		!reflect.DeepEqual(got.Cost, map[string]float64{"USD": 1.5, "CNY": 6}) {
		t.Fatalf("busy key month = %+v", got)
	}
	if m := byID[quiet].Month; m == nil || m.Calls != 1 || m.PendingCostRows != 0 || m.Cost["USD"] != 0 || len(m.Cost) > 1 {
		t.Fatalf("refused request month = %+v", m)
	}
	if m := byID[unused].Month; m == nil || m.Calls != 0 || m.Cost == nil {
		t.Fatalf("unused key month = %+v", m)
	}

	allowed := map[string]bool{"id": true, "name": true, "prefix": true, "created": true, "last_used": true, "last_client": true,
		"last_used_ip": true, "last_used_ip_location": true, "last_used_ua": true, "expires_at": true, "allowed_models": true, "sub_budget_micros": true, "sub_budget_currency": true,
		"ip_allowlist_cidr": true, "month": true}
	for _, k := range raw {
		var extra []string
		for field := range k {
			if !allowed[field] {
				extra = append(extra, field)
			}
		}
		sort.Strings(extra)
		if len(extra) > 0 {
			t.Fatalf("member key carries fields outside the allowlist: %v", extra)
		}
	}
}

// A ledger that cannot be read leaves the month unknown, never zero.
func TestMemberKeyListMonthUnknownWithoutLedger(t *testing.T) {
	g := &Gateway{}
	out := g.memberKeyList(context.Background(), "bob", []access.StoredKey{{ID: "k1", Name: "laptop"}}, time.Now())
	b, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"month":{`) || !strings.Contains(string(b), `"month_unavailable":true`) {
		t.Fatalf("unknown month must be absent and flagged: %s", b)
	}
}

// A limit entered in another currency keeps its native amount and currency across
// exchange-rate changes; a currency without a rate is refused instead of being read as dollars.
func TestKeyLimitFollowsTheEnteredCurrency(t *testing.T) {
	e := limitsFixture(t)
	setRates(t, e, 0, `{"CNY":0.14}`, "CNY")
	cny := createMemberKey(t, e, "bob", `{"name":"cny","sub_budget_micros":300000000,"sub_budget_currency":"CNY"}`)
	usd := createMemberKey(t, e, "bob", `{"name":"usd","sub_budget_micros":5000000}`)
	// Change the exchange rate afterwards: 300 CNY must still read 300 CNY!
	setRates(t, e, 1, `{"CNY":0.125}`, "CNY")
	byID, _ := listMemberKeys(t, e, "bob")
	if v, cur := byID[cny].SubBudgetMicros, byID[cny].SubBudgetCurrency; v == nil || *v != 300_000_000 || cur != "CNY" {
		t.Fatalf("CNY 300 limit after rate change = (%v, %q), want (300000000, CNY)", v, cur)
	}
	if v, cur := byID[usd].SubBudgetMicros, byID[usd].SubBudgetCurrency; v == nil || *v != 5_000_000 || cur != "USD" {
		t.Fatalf("USD limit = (%v, %q), want (5000000, USD)", v, cur)
	}
	before := len(e.g.Access.ListKeys("bob"))
	limitsRequest(t, e, "POST", "/portal/api/keys", "bob", "", `{"name":"eur","sub_budget_micros":1000000,"sub_budget_currency":"EUR"}`, 400)
	if after := len(e.g.Access.ListKeys("bob")); after != before {
		t.Fatalf("a refused limit still created a key: %d -> %d", before, after)
	}
}

// My usage filtered by a key answers from the gateway with the key list's
// month figures, however many requests the key made, and only the key's rows.
func TestMyUsageForOneKeyMatchesTheKeyList(t *testing.T) {
	e := limitsFixture(t)
	busy := createMemberKey(t, e, "bob", `{"name":"laptop"}`)
	other := createMemberKey(t, e, "bob", `{"name":"desktop"}`)
	now := time.Now().UTC()
	from, to := keyMonthWindow(now)
	micros := func(v int64) *int64 { return &v }
	var rows []meter.Row
	add := func(at time.Time, key, status string, cost int64, pending bool) {
		row := meter.Row{Time: at, RequestID: "req-key-" + strconv.Itoa(len(rows)), User: "bob", KeyID: key, Capability: "model:mock/echo", Status: status}
		if cost > 0 {
			row.Microdollars, row.Currency, row.PriceSource = micros(cost), "USD", "rate_card"
			row.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", Cost: float64(cost) / 1e6}}
		}
		row.CostPending = pending
		rows = append(rows, row)
	}
	// More than 500 of the busy key's requests this month, then newer requests by another key.
	for i := range 520 {
		add(from.Add(time.Duration(i)*time.Second), busy, "ok", 10_000, false)
	}
	add(from.Add(time.Hour), busy, "error", 0, true)        // not settled yet
	add(from.Add(time.Hour), busy, "denied", 0, false)      // never sent: not billed
	add(from.Add(-time.Hour), busy, "ok", 9_000_000, false) // last month
	for i := range 30 {
		add(now.Add(-time.Duration(i)*time.Millisecond), other, "ok", 1_000, false)
	}
	for _, row := range rows {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}

	listed, _ := listMemberKeys(t, e, "bob")
	usage := func(user, query string) string {
		t.Helper()
		w := limitsResponse(e, "GET", "/portal/api/usage?"+query, user, "", "")
		if w.Code != 200 {
			t.Fatalf("%s: HTTP %d %s", query, w.Code, w.Body)
		}
		return w.Body.String()
	}
	var got struct {
		Recent   []map[string]any           `json:"recent"`
		KeyMonth map[string]json.RawMessage `json:"key_month"`
	}
	if err := json.Unmarshal([]byte(usage("bob", "n=500&key="+busy)), &got); err != nil {
		t.Fatal(err)
	}
	var month struct {
		KeyID           string             `json:"key_id"`
		Calls           int                `json:"calls"`
		Unsuccessful    int                `json:"unsuccessful"`
		Cost            map[string]float64 `json:"cost"`
		PendingCostRows int                `json:"pending_cost_rows"`
		Daily           []dayTotal         `json:"daily"`
	}
	raw, _ := json.Marshal(got.KeyMonth)
	if err := json.Unmarshal(raw, &month); err != nil {
		t.Fatal(err)
	}
	var window struct{ From, To time.Time }
	_ = json.Unmarshal(raw, &window)
	key := listed[busy].Month
	if key == nil || month.KeyID != busy || month.Calls != 522 || key.Calls != month.Calls ||
		!reflect.DeepEqual(key.Cost, month.Cost) || key.PendingCostRows != month.PendingCostRows ||
		month.PendingCostRows != 1 || month.Unsuccessful != 2 || !window.From.Equal(from) || !window.To.Equal(to) {
		t.Fatalf("key list %+v, my usage %+v (%s)", key, month, raw)
	}
	if usd := month.Cost["USD"]; usd < 5.199999 || usd > 5.200001 {
		t.Fatalf("520 requests at $0.01: got %v", month.Cost)
	}
	// The days add up to the month, one per UTC day so far.
	calls, usd := 0, 0.0
	for _, d := range month.Daily {
		calls += d.Calls
		usd += d.Cost["USD"]
	}
	if len(month.Daily) != now.Day() || month.Daily[0].Day != from.Format("2006-01-02") || calls != month.Calls || math.Abs(usd-month.Cost["USD"]) > 1e-9 {
		t.Fatalf("daily split %d days, %d calls, $%v", len(month.Daily), calls, usd)
	}
	if len(got.Recent) != 500 {
		t.Fatalf("want the key's latest 500 rows, got %d", len(got.Recent))
	}
	for _, r := range got.Recent {
		if r["key_id"] != busy {
			t.Fatalf("a row of another key: %+v", r)
		}
	}
	allowed := map[string]bool{"key_id": true, "from": true, "to": true, "calls": true, "unsuccessful": true, "cost": true,
		"pending_cost_rows": true, "unpriced_rows": true, "daily": true}
	for field := range got.KeyMonth {
		if !allowed[field] {
			t.Fatalf("key month carries a field outside the allowlist: %s", field)
		}
	}
	// Without a key the page reads the member's latest rows and no key month.
	if strings.Contains(usage("bob", "n=500"), `"key_month"`) {
		t.Fatal("key month without a key")
	}
	// Another member's key ID shows nothing of bob's.
	var foreign struct {
		Recent   []any `json:"recent"`
		KeyMonth struct {
			Calls int `json:"calls"`
		} `json:"key_month"`
	}
	if body := usage("alice", "n=500&key="+busy); json.Unmarshal([]byte(body), &foreign) != nil || len(foreign.Recent) != 0 || foreign.KeyMonth.Calls != 0 {
		t.Fatalf("another member's key: %s", body)
	}
}
