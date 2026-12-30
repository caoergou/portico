package gateway

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

type usageAnswer struct {
	Recent        []memberUsageRow    `json:"recent"`
	Matched       int                 `json:"matched"`
	Summary       memberUsageSummary  `json:"summary"`
	Buckets       []memberUsageBucket `json:"buckets"`
	Choices       memberUsageChoices  `json:"choices"`
	MostExpensive *memberUsageRow     `json:"most_expensive"`
	KeyMonth      *memberKeyMonth     `json:"key_month"`
}

func (a usageAnswer) ids() []string {
	ids := []string{}
	for _, r := range a.Recent {
		ids = append(ids, r.RequestID)
	}
	return ids
}

// myUsage reads the usage of bob.
func myUsage(t *testing.T, e *env, query url.Values) usageAnswer {
	t.Helper()
	code, _, raw := e.do("GET", "/portal/api/usage?"+query.Encode(), "kb", nil)
	var got usageAnswer
	if err := json.Unmarshal([]byte(raw), &got); code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %v %s", query.Encode(), code, err, raw)
	}
	return got
}

// usageRow is a request of bob with a known cost.
func usageRow(id string, at time.Time, micros int64, currency string) meter.Row {
	return meter.Row{Time: at, RequestID: id, User: "bob", Client: "codex", Capability: "model:mock/echo", RequestedModel: "mock/echo", Status: "ok",
		Microdollars: &micros, Currency: currency, PriceSource: "rate_card",
		Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: currency, Cost: float64(micros) / 1e6}}}
}

func TestMyUsageRefusesAPeriodItCannotDraw(t *testing.T) {
	e := setup(t)
	day := "&day_start="
	for name, query := range map[string]string{
		"a thousand years":              "from=1000-01-01T00:00:00Z&to=2026-12-26T00:00:00Z",
		"all years":                     "from=0001-01-01&to=9999-12-31",
		"five years and a day":          "from=2021-12-10&to=2026-12-11",
		"an old day_start":              "from=2026-12-01T00:00:00Z&to=2026-12-03T00:00:00Z" + day + "1000-01-01T00:00:00Z",
		"a day_start after from":        "from=2026-12-01T00:00:00Z&to=2026-12-03T00:00:00Z" + day + "2026-12-02T00:00:00Z",
		"a day_start at the end":        "from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z" + day + "2026-12-01T00:00:00Z" + day + "2026-12-02T00:00:00Z",
		"days out of order":             "from=2026-12-01T00:00:00Z&to=2026-12-04T00:00:00Z" + day + "2026-12-01T00:00:00Z" + day + "2026-12-03T00:00:00Z" + day + "2026-12-02T00:00:00Z",
		"the same date twice":           "from=2026-12-01T00:00:00Z&to=2026-12-03T00:00:00Z" + day + "2026-12-01T00:00:00Z" + day + "2026-12-01T01:00:00Z",
		"one day_start for three days":  "from=2026-12-01T00:00:00Z&to=2026-12-04T00:00:00Z" + day + "2026-12-01T00:00:00Z",
		"two days missing":              "from=2026-12-01T00:00:00Z&to=2026-12-06T00:00:00Z" + day + "2026-12-01T00:00:00Z" + day + "2026-12-04T00:00:00Z" + day + "2026-12-05T00:00:00Z",
		"a day missing in the middle":   "from=2026-12-01T00:00:00Z&to=2026-12-05T00:00:00Z" + day + "2026-12-01T00:00:00Z" + day + "2026-12-02T00:00:00Z" + day + "2026-12-04T00:00:00Z",
		"a day missing at the end":      "from=2026-12-01T00:00:00Z&to=2026-12-04T00:00:00Z" + day + "2026-12-01T00:00:00Z" + day + "2026-12-02T00:00:00Z",
		"a day of 23 hours missing":     "from=2026-03-07T05:00:00Z&to=2026-03-10T04:00:00Z" + day + "2026-03-07T00:00:00-05:00" + day + "2026-03-09T00:00:00-04:00",
		"a day_start without a period":  "limit=1" + day + "2026-12-01T00:00:00Z",
		"a day_start that is no moment": "from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z" + day + "2026-12-01",
	} {
		code, _, raw := e.do("GET", "/portal/api/usage?"+query, "kb", nil)
		if code != http.StatusBadRequest || !strings.Contains(raw, "from and to") {
			t.Errorf("%s: %d, %d bytes: %.200s", name, code, len(raw), raw)
		}
	}
	// The bound is that of the overview and the sessions, to the day.
	if got := myUsage(t, e, url.Values{"from": {"2021-12-11"}, "to": {"2026-12-11"}}); len(got.Buckets) != 1827 {
		t.Errorf("five years have %d days", len(got.Buckets))
	}
}

// The page sends where each day of the reader starts, so the gateway needs no
// rule for time zones.
func TestMyUsageDaysAreTheReadersDays(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		for _, tc := range []struct {
			zone, first string
			days        int
		}{
			{"Asia/Shanghai", "2026-12-19", 7},
			{"Pacific/Auckland", "2026-12-19", 7},
			{"Pacific/Kiritimati", "2026-12-19", 7},
			{"Pacific/Pago_Pago", "2026-12-19", 7},
			{"Asia/Kolkata", "2026-12-19", 7},
			{"America/New_York", "2026-10-28", 7}, // the clock goes back on 1 November
			{"America/New_York", "2026-11-01", 1}, // that day alone, with 25 hours
			{"America/New_York", "2026-03-05", 7}, // the clock goes forward on 8 March
			{"Africa/Cairo", "2026-04-20", 7},     // 24 April starts at 01:00
			{"Australia/Lord_Howe", "2026-04-01", 7},
			{"UTC", "2026-12-01", 31},
		} {
			zone, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			day, _ := time.ParseInLocation(dayLayout, tc.first, zone)
			query, want := url.Values{"limit": {"500"}}, map[string]int{}
			var starts []time.Time
			for i := range tc.days + 1 {
				// The first moment of the day. A day that has no midnight starts later.
				at := time.Date(day.Year(), day.Month(), day.Day()+i, 12, 0, 0, 0, zone)
				for date := at.Day(); at.Add(-time.Minute).Day() == date; at = at.Add(-time.Minute) {
				}
				starts = append(starts, at)
			}
			for i, at := range starts[:tc.days] {
				query.Add("day_start", at.Format(time.RFC3339))
				// The first and the last moment of every day.
				prefix := strings.ReplaceAll(fmt.Sprint(tc.zone, tc.first, i), "/", "-")
				recordRequests(t, e, usageRow(prefix+"a", at, 1, "USD"), usageRow(prefix+"b", starts[i+1].Add(-time.Millisecond), 1, "USD"))
				want[at.Format(dayLayout)] = 2
			}
			query.Set("from", starts[0].UTC().Format(time.RFC3339))
			query.Set("to", starts[tc.days].UTC().Format(time.RFC3339))
			got := myUsage(t, e, query)
			calls, order := map[string]int{}, []string{}
			for i, b := range got.Buckets {
				calls[b.Day] = b.Calls
				order = append(order, b.Day)
				if i < tc.days && !b.Time.Equal(starts[i]) {
					t.Errorf("%s: %s starts at %s, want %s", tc.zone, b.Day, b.Time, starts[i])
				}
			}
			// Other zones have requests in the same days: compare with the rows.
			listed := map[string]int{}
			for _, r := range got.Recent {
				listed[r.Time.In(zone).Format(dayLayout)]++
			}
			if len(got.Buckets) != tc.days || !slices.IsSorted(order) || !maps.Equal(calls, listed) {
				t.Errorf("%s from %s: chart %v, rows %v", tc.zone, tc.first, calls, listed)
			}
			for date, n := range want {
				if calls[date] < n {
					t.Errorf("%s: %s has %d requests, want at least %d", tc.zone, date, calls[date], n)
				}
			}
		}

		// The hours of a day with 25 hours, and UTC days without day_start.
		hours := myUsage(t, e, url.Values{"from": {"2026-11-01T04:00:00Z"}, "to": {"2026-11-02T05:00:00Z"}, "day_start": {"2026-11-01T00:00:00-04:00"}, "hourly": {"1"}})
		if n := len(hours.Buckets); n != 25 || hours.Buckets[0].Day != "00:00" || hours.Buckets[0].Calls == 0 || hours.Buckets[24].Calls == 0 {
			t.Errorf("a day with 25 hours has %d: %+v", n, hours.Buckets)
		}
		if utc := myUsage(t, e, url.Values{"from": {"2026-12-01"}, "to": {"2026-12-03"}}); len(utc.Buckets) != 3 || utc.Buckets[2].Day != "2026-12-03" {
			t.Errorf("UTC days = %+v", utc.Buckets)
		}
	})
}

// A sum in a currency without an exchange rate is neither more nor less than
// one in another currency, so it takes no part in the ranking and is counted.
func TestMyUsageRanksOnlyCostsThatCompare(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(i int) time.Time { return now.Add(-time.Duration(i) * time.Minute) }
	pending := usageRow("running", at(4), 0, "USD")
	pending.Microdollars, pending.CostPending, pending.Status, pending.Dims = nil, true, "pending", nil
	unpriced := usageRow("unpriced", at(5), 0, "USD")
	unpriced.Microdollars, unpriced.CostPending, unpriced.PriceSource = nil, true, "unknown"
	unpriced.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 10, PriceStatus: "unknown"}}
	refused := usageRow("refused", at(6), 0, "USD")
	refused.Microdollars, refused.Status, refused.Dims, refused.PriceSource = nil, "denied", nil, ""
	recordRequests(t, e,
		usageRow("cny-50", at(1), 50_000_000, "CNY"),
		usageRow("usd-20", at(2), 20_000_000, "USD"),
		usageRow("usd-1", at(3), 1_000_000, "USD"),
		pending, unpriced, refused)
	query := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}, "sort": {"cost"}}
	check := func(dir, most string, unranked int, want ...string) {
		t.Helper()
		query.Set("dir", dir)
		got := myUsage(t, e, query)
		if !slices.Equal(got.ids(), want) || got.MostExpensive == nil || got.MostExpensive.RequestID != most || got.Summary.UnrankedRows != unranked {
			t.Errorf("%s: %v, most expensive %+v, %d left out, want %v, %s, %d", dir, got.ids(), got.MostExpensive, got.Summary.UnrankedRows, want, most, unranked)
		}
		// The amounts stay apart and complete.
		if !maps.Equal(got.Summary.Cost, map[string]float64{"USD": 21, "CNY": 50}) {
			t.Errorf("cost = %v", got.Summary.Cost)
		}
	}
	// Requests without a comparable cost come last in both directions, newest first.
	check("desc", "usd-20", 3, "usd-20", "usd-1", "refused", "cny-50", "running", "unpriced")
	check("asc", "usd-20", 3, "refused", "usd-1", "usd-20", "cny-50", "running", "unpriced")

	setRates(t, e, 0, `{"CNY":0.5}`, "CNY")
	check("desc", "cny-50", 2, "cny-50", "usd-20", "usd-1", "refused", "running", "unpriced")
}

// Amounts of one currency compare with each other, also without an exchange rate.
func TestMyUsageRanksOneCurrencyWithoutARate(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	at := func(i int) time.Time { return now.Add(-time.Duration(i) * time.Minute) }
	pending := usageRow("running", at(4), 0, "CNY")
	pending.Microdollars, pending.CostPending, pending.Status, pending.Dims = nil, true, "pending", nil
	free := usageRow("free", at(5), 0, "USD")
	recordRequests(t, e, usageRow("cny-1", at(1), 1_000_000, "CNY"), usageRow("cny-50", at(2), 50_000_000, "CNY"), usageRow("cny-5", at(3), 5_000_000, "CNY"), pending, free)
	check := func(q url.Values, most string, unranked int, want ...string) {
		t.Helper()
		q.Set("from", now.Add(-time.Hour).Format(time.RFC3339))
		q.Set("to", now.Add(time.Hour).Format(time.RFC3339))
		q.Set("sort", "cost")
		got := myUsage(t, e, q)
		id := ""
		if got.MostExpensive != nil {
			id = got.MostExpensive.RequestID
		}
		if !slices.Equal(got.ids(), want) || id != most || got.Summary.UnrankedRows != unranked {
			t.Errorf("%v: %v, most expensive %q, %d left out, want %v, %q, %d", q, got.ids(), id, got.Summary.UnrankedRows, want, most, unranked)
		}
	}
	check(url.Values{}, "cny-50", 1, "cny-50", "cny-5", "cny-1", "free", "running")
	check(url.Values{"dir": {"asc"}}, "cny-50", 1, "free", "cny-1", "cny-5", "cny-50", "running")

	// A second currency makes the amounts without a rate incomparable again, also inside one request.
	both := usageRow("both", at(6), 3_000_000, "USD")
	both.PriceSource = "dims"
	both.Dims = []meter.Dim{
		{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 1, PriceStatus: "known"},
		{Dim: "output_tokens", Quantity: 1, Currency: "CNY", Cost: 2, PriceStatus: "known"},
	}
	recordRequests(t, e, both)
	check(url.Values{}, "", 5, "free", "cny-1", "cny-50", "cny-5", "running", "both")
	// Only the requests that match count.
	check(url.Values{"q": {"cny"}}, "cny-50", 0, "cny-50", "cny-5", "cny-1")
}

// Without the settings the exchange rates are not known, and the answer could name the wrong request.
func TestMyUsageNeedsTheExchangeRates(t *testing.T) {
	e := limitsFixture(t)
	setRates(t, e, 0, `{"CNY":0.5}`, "CNY")
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE quota_settings SET value='{' WHERE kind='gateway'`); err != nil {
		t.Fatal(err)
	}
	w := limitsResponse(e, http.MethodGet, "/portal/api/usage?limit=1", "bob", "", "")
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "ledger_unavailable") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestMyUsageFindsTheNamesOnThePage(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		now := time.Now().UTC().Truncate(time.Second)
		row := func(id, client, model string) meter.Row {
			r := usageRow(id, now.Add(-time.Minute), 1, "USD")
			r.Client, r.Capability, r.RequestedModel = client, "model:"+model, model
			return r
		}
		other := row("of-alice", "claude-code", "mock/echo")
		other.User = "alice"
		recordRequests(t, e, row("cc", "claude-code", "mock/echo"), row("sdk", "openai-sdk", "mock/echo"), row("old", "codex", "retired-vendor/gone"), other)
		period := func(more ...string) url.Values {
			q := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}
			for i := 0; i < len(more); i += 2 {
				q.Set(more[i], more[i+1])
			}
			return q
		}
		for search, want := range map[string][]string{"Claude Code": {"cc"}, "claude-code": {"cc"}, "openai sdk": {"sdk"}} {
			if got := myUsage(t, e, period("q", search)); !slices.Equal(got.ids(), want) {
				t.Errorf("search for %q = %v, want %v", search, got.ids(), want)
			}
		}

		// One request by its ID, whatever its age, and only the member's own.
		if got := myUsage(t, e, url.Values{"request_id": {"cc"}}); !slices.Equal(got.ids(), []string{"cc"}) || got.Matched != 1 {
			t.Errorf("request cc = %v", got.ids())
		}
		// The page sends the time of a step in milliseconds, to read one second and not the whole history.
		step := row("step", "codex", "mock/echo")
		step.Time = now.Add(-time.Hour + 123456789)
		recordRequests(t, e, step)
		from := step.Time.Truncate(time.Millisecond)
		second := url.Values{"request_id": {"step"}, "from": {from.Format(time.RFC3339Nano)}, "to": {from.Add(time.Second).Format(time.RFC3339Nano)}}
		if got := myUsage(t, e, second); !slices.Equal(got.ids(), []string{"step"}) {
			t.Errorf("the second of the step has %v", got.ids())
		}
		for _, id := range []string{"of-alice", "c", "unknown"} {
			if got := myUsage(t, e, url.Values{"request_id": {id}}); got.Matched != 0 || len(got.Recent) != 0 {
				t.Errorf("request %s = %v", id, got.ids())
			}
		}
	})
}

// With providers hidden, the filter offers no name that the rows do not show.
func TestMyUsageOffersNoHiddenProviderName(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	old := usageRow("old", now.Add(-time.Minute), 1, "USD")
	old.Capability, old.RequestedModel = "model:retired-vendor/gone", "retired-vendor/gone"
	recordRequests(t, e, old, usageRow("new", now.Add(-time.Minute), 1, "USD"))
	query := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}
	if got := myUsage(t, e, query); !slices.Contains(got.Choices.Models, "retired-vendor/gone") {
		t.Errorf("models with providers shown = %q", got.Choices.Models)
	}
	for _, param := range []string{"model", "q"} {
		query.Set(param, "retired-vendor/gone")
		if got := myUsage(t, e, query); !slices.Equal(got.ids(), []string{"old"}) {
			t.Errorf("%s with providers shown finds %v", param, got.ids())
		}
		query.Del(param)
	}
	if _, err := e.g.updateMemberVisibility(t.Context(), false, 0, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	if got := myUsage(t, e, query); got.Matched != 2 || len(got.Choices.Models) != 1 || strings.Contains(got.Choices.Models[0], "/") {
		t.Errorf("models with providers hidden = %q of %d requests", got.Choices.Models, got.Matched)
	}
	// Nor do the filter and the search tell that the name exists.
	for _, param := range []string{"model", "q"} {
		query.Set(param, "retired-vendor/gone")
		if got := myUsage(t, e, query); got.Matched != 0 {
			t.Errorf("%s finds %v by a hidden name", param, got.ids())
		}
		query.Del(param)
	}
}

// The page sends the UTC month for the month of a key, which the list of keys counts.
func TestMyUsageOfAKeyThisMonthEqualsTheKeyList(t *testing.T) {
	e := limitsFixture(t)
	key := createMemberKey(t, e, "bob", `{"name":"laptop"}`)
	now := time.Now().UTC()
	from, to := keyMonthWindow(now)
	row := func(id string, at time.Time, change func(*meter.Row)) meter.Row {
		r := usageRow(id, at, 1_500_000, "USD")
		r.KeyID, r.Key = key, "laptop"
		if change != nil {
			change(&r)
		}
		return r
	}
	recordRequests(t, e,
		row("before", from.Add(-time.Millisecond), nil), // still this month in zones west of UTC
		row("first", from, nil),
		row("yen", from.Add(time.Millisecond), func(r *meter.Row) { r.Currency = "JPY" }),
		row("refused", from.Add(time.Millisecond), func(r *meter.Row) { r.Status, r.Microdollars, r.Dims = "denied", nil, nil }),
		row("running", from.Add(time.Millisecond), func(r *meter.Row) { r.Status, r.CostPending, r.Microdollars, r.Dims = "pending", true, nil, nil }),
		row("test", from.Add(time.Millisecond), func(r *meter.Row) { r.Capability = meter.ProbeCapability + "x" }),
		row("last", to.Add(-time.Millisecond), nil),
		row("after", to, nil),
	)
	listed, _ := listMemberKeys(t, e, "bob")
	month := listed[key].Month
	got := myUsage(t, e, url.Values{"key": {key}, "from": {from.Format(time.RFC3339)}, "to": {to.Format(time.RFC3339)}})
	if month == nil || month.Calls != 5 || got.Summary.Calls != month.Calls || !maps.Equal(got.Summary.Cost, month.Cost) || got.Summary.PendingCostRows != month.PendingCostRows {
		t.Errorf("list of keys %+v, usage %+v", month, got.Summary)
	}
	// The month is in the totals already: it is not read a second time.
	if got.KeyMonth != nil {
		t.Errorf("the answer reads the month again: %+v", got.KeyMonth)
	}
}
