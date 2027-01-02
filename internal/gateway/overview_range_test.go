package gateway

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestParseDayRange(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, query      string
		ok               bool
		from, to, bucket string
		days             int
	}{
		{"default is the month to date", "", true, "2026-12-01", "2026-12-11", "day", 11},
		{"one day", "from=2026-12-11&to=2026-12-11", true, "2026-12-11", "2026-12-11", "day", 1},
		{"across a month end", "from=2026-11-28&to=2026-12-03", true, "2026-11-28", "2026-12-03", "day", 6},
		{"sixty days stay daily", "from=2026-10-13&to=2026-12-11", true, "2026-10-13", "2026-12-11", "day", 60},
		{"sixty-one days turn weekly", "from=2026-10-12&to=2026-12-11", true, "2026-10-12", "2026-12-11", "week", 61},
		{"five calendar years are accepted", "from=2021-12-11&to=2026-12-11", true, "2021-12-11", "2026-12-11", "week", 1827},
		{"one day past five years is refused", "from=2021-12-10&to=2026-12-11", false, "", "", "", 0},
		{"a leap-heavy five years is accepted", "from=2020-01-01&to=2025-01-01", true, "2020-01-01", "2025-01-01", "week", 1828},
		{"a leap-heavy five years and a day is refused", "from=2019-12-31&to=2025-01-01", false, "", "", "", 0},
		{"from without to", "from=2026-12-01", false, "", "", "", 0},
		{"to without from", "to=2026-12-01", false, "", "", "", 0},
		{"from after to", "from=2026-12-02&to=2026-12-01", false, "", "", "", 0},
		{"not a date", "from=2026-13-01&to=2026-12-01", false, "", "", "", 0},
		{"a timestamp is not a date", "from=2026-12-01T00:00:00Z&to=2026-12-02", false, "", "", "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query, err := url.ParseQuery(tc.query)
			if err != nil {
				t.Fatal(err)
			}
			span, ok := parseDayRange(query, now)
			if ok != tc.ok {
				t.Fatalf("parseDayRange(%q) ok = %t, want %t", tc.query, ok, tc.ok)
			}
			if !ok {
				return
			}
			if span.fromDay() != tc.from || span.toDay() != tc.to || span.bucketName() != tc.bucket || span.Days != tc.days {
				t.Fatalf("parseDayRange(%q) = %s..%s %s %d days, want %s..%s %s %d days",
					tc.query, span.fromDay(), span.toDay(), span.bucketName(), span.Days, tc.from, tc.to, tc.bucket, tc.days)
			}
		})
	}
}

func TestDayRangeBuckets(t *testing.T) {
	span, ok := parseDayRange(url.Values{"from": {"2026-09-01"}, "to": {"2026-09-16"}}, time.Now())
	if !ok {
		t.Fatal("range refused")
	}
	daily := span.buckets()
	if len(daily) != 16 || daily[0].Format(dayLayout) != "2026-09-01" {
		t.Fatalf("daily buckets: %d starting %s", len(daily), daily[0])
	}
	weekly, ok := parseDayRange(url.Values{"from": {"2026-09-01"}, "to": {"2026-12-11"}}, time.Now())
	if !ok || !weekly.weekly() {
		t.Fatal("a 102 day range must bucket by week")
	}
	buckets := weekly.buckets()
	if buckets[0].Format(dayLayout) != "2026-08-31" || buckets[1].Format(dayLayout) != "2026-09-07" {
		t.Fatalf("weekly buckets must start on Monday: %s, %s", buckets[0], buckets[1])
	}
	if last := buckets[len(buckets)-1]; last.After(weekly.To) || last.Format(dayLayout) != "2026-12-07" {
		t.Fatalf("last weekly bucket %s must cover the end of the range", last)
	}
	if got := weekly.bucketStart(time.Date(2026, 9, 9, 23, 59, 59, 0, time.UTC)); got.Format(dayLayout) != "2026-09-07" {
		t.Fatalf("a Wednesday belongs to the week of 2026-09-07, got %s", got)
	}
	if got := span.bucketStart(time.Date(2026, 9, 9, 23, 59, 59, 0, time.UTC)); got.Format(dayLayout) != "2026-09-09" {
		t.Fatalf("a daily range keeps the day, got %s", got)
	}
}

func TestDayRangeTrendBuckets(t *testing.T) {
	now := time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC)
	// Without from and to the trend keeps the fixed window it always drew,
	// which reaches back past the start of the month the figures cover.
	def, ok := parseDayRange(url.Values{}, now)
	if !ok {
		t.Fatal("the default range is refused")
	}
	buckets := def.trendBuckets()
	if len(buckets) != overviewClassicTrendDays {
		t.Fatalf("the classic trend has %d buckets, got %d", overviewClassicTrendDays, len(buckets))
	}
	if buckets[0].Format(dayLayout) != "2026-11-28" || buckets[len(buckets)-1].Format(dayLayout) != "2026-12-11" {
		t.Fatalf("the classic trend runs from %s to %s", buckets[0].Format(dayLayout), buckets[len(buckets)-1].Format(dayLayout))
	}
	if def.fromDay() != "2026-12-01" {
		t.Fatalf("the figures still cover the month to date, got %s", def.fromDay())
	}
	if got := def.scanFrom(); !got.Equal(buckets[0]) {
		t.Fatalf("a reader starts at the oldest trend bucket %s, got %s", buckets[0], got)
	}
	// A named range drives the trend as well as the figures.
	asked, ok := parseDayRange(url.Values{"from": {"2026-12-01"}, "to": {"2026-12-11"}}, now)
	if !ok {
		t.Fatal("a named range is refused")
	}
	if got := asked.trendBuckets(); len(got) != 11 || got[0].Format(dayLayout) != "2026-12-01" {
		t.Fatalf("a named range draws its own buckets: %v", got)
	}
	if got := asked.scanFrom(); !got.Equal(asked.From) {
		t.Fatalf("a named range reads from its own start %s, got %s", asked.From, got)
	}
}

func overviewRow(at time.Time, id string, usd float64) meter.Row {
	return meter.Row{Time: at, RequestID: id, User: "bob", Capability: "model:managed/chat", Status: "ok",
		Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: usd}}}
}

func TestOverviewRangeBoundsAndCrossMonth(t *testing.T) {
	e := setup(t)
	for _, row := range []meter.Row{
		overviewRow(time.Date(2026, 11, 30, 23, 59, 59, 0, time.UTC), "before", 9),
		overviewRow(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "first-day", 1),
		overviewRow(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC), "last-day", 2),
		overviewRow(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC), "after", 7),
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	status, overview, body := e.do("GET", "/admin/api/overview?from=2026-12-01&to=2026-12-03", "ka", nil)
	if status != 200 {
		t.Fatalf("overview: %d %s", status, body)
	}
	if overview["from"] != "2026-12-01" || overview["to"] != "2026-12-03" || overview["bucket"] != "day" {
		t.Fatalf("range echo: %s", body)
	}
	if overview["calls"] != 2.0 || overview["cost"].(map[string]any)["USD"] != 3.0 {
		t.Fatalf("both ends are inclusive and nothing outside counts: %s", body)
	}
	days := overview["daily"].([]any)
	if len(days) != 3 {
		t.Fatalf("one bucket per day, got %d: %s", len(days), body)
	}
	for i, want := range []struct {
		day   string
		calls float64
	}{{"2026-12-01", 1}, {"2026-12-02", 0}, {"2026-12-03", 1}} {
		got := days[i].(map[string]any)
		if got["day"] != want.day || got["calls"] != want.calls {
			t.Fatalf("bucket %d = %v, want %s with %v calls", i, got, want.day, want.calls)
		}
	}
	if ppl := overview["by_person"].([]any); len(ppl) != 1 || ppl[0].(map[string]any)["calls"] != 2.0 {
		t.Fatalf("by_person follows the range: %s", body)
	}
	if _, leaked := overview["month"]; leaked {
		t.Fatalf("budget figures must not sit among the range fields: %s", body)
	}
	budget, ok := overview["budget"].(map[string]any)
	if !ok || budget["month"] != time.Now().UTC().Format("2006-01") || budget["near_budget"] == nil {
		t.Fatalf("budget keeps the calendar month: %s", body)
	}
}

func TestOverviewWeeklyBuckets(t *testing.T) {
	e := setup(t)
	for _, row := range []meter.Row{
		overviewRow(time.Date(2026, 9, 1, 8, 0, 0, 0, time.UTC), "week-one", 1),
		overviewRow(time.Date(2026, 9, 9, 8, 0, 0, 0, time.UTC), "week-two", 2),
		overviewRow(time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC), "last-week", 4),
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	status, overview, body := e.do("GET", "/admin/api/overview?from=2026-09-01&to=2026-12-11", "ka", nil)
	if status != 200 || overview["bucket"] != "week" {
		t.Fatalf("a range over 60 days buckets by week: %d %s", status, body)
	}
	if overview["calls"] != 3.0 {
		t.Fatalf("every row in the range counts: %s", body)
	}
	byDay := map[string]float64{}
	for _, raw := range overview["daily"].([]any) {
		bucket := raw.(map[string]any)
		byDay[bucket["day"].(string)] = bucket["calls"].(float64)
	}
	for day, want := range map[string]float64{"2026-08-31": 1, "2026-09-07": 1, "2026-12-07": 1} {
		if byDay[day] != want {
			t.Fatalf("bucket %s = %v calls, want %v: %s", day, byDay[day], want, body)
		}
	}
	if len(byDay) != 15 {
		t.Fatalf("every week of the range has a bucket, got %d: %s", len(byDay), body)
	}
}

func TestOverviewDefaultsToTheMonthAndRefusesBadRanges(t *testing.T) {
	e := setup(t)
	now := time.Now().UTC()
	firstOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, row := range []meter.Row{
		overviewRow(now, "this-month", 1),
		overviewRow(firstOfMonth.Add(-time.Second), "last-month", 5),
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	status, overview, body := e.do("GET", "/admin/api/overview", "ka", nil)
	if status != 200 || overview["calls"] != 1.0 || overview["from"] != firstOfMonth.Format(dayLayout) ||
		overview["to"] != now.Format(dayLayout) || overview["bucket"] != "day" {
		t.Fatalf("without parameters the overview stays on the current month: %d %s", status, body)
	}
	// The trend is the fixed window the classic portal draws, whatever day of
	// the month it is.
	days := overview["daily"].([]any)
	if len(days) != overviewClassicTrendDays {
		t.Fatalf("without parameters daily still has %d buckets, got %d: %s", overviewClassicTrendDays, len(days), body)
	}
	if days[0].(map[string]any)["day"] != now.AddDate(0, 0, -(overviewClassicTrendDays-1)).Format(dayLayout) {
		t.Fatalf("the trend starts %d days back: %s", overviewClassicTrendDays-1, body)
	}
	// The row before the month still lands in the trend and stays out of the figures.
	if got := days[len(days)-1].(map[string]any); got["day"] != now.Format(dayLayout) || got["calls"] != 1.0 {
		t.Fatalf("today's bucket holds this month's request: %s", body)
	}
	if overview["cost"].(map[string]any)["USD"] != 1.0 {
		t.Fatalf("the figures still cover the month only: %s", body)
	}
	for _, query := range []string{"?from=2026-12-01", "?to=2026-12-01", "?from=2026-12-02&to=2026-12-01",
		"?from=yesterday&to=2026-12-01", "?from=2019-01-01&to=2026-12-01"} {
		if code, _, raw := e.do("GET", "/admin/api/overview"+query, "ka", nil); code != 400 {
			t.Fatalf("%s should be refused with 400, got %d: %s", query, code, raw)
		}
	}
	if code, _, _ := e.do("GET", "/admin/api/overview?from=2026-12-01&to=2026-12-02", "kb", nil); code != 403 {
		t.Fatalf("the range is still administrator only, got %d", code)
	}
}

// The store filters the start of the range in SQL and the handler filters its
// end, so both read paths have to answer the same range.
func TestOverviewRangeOnBothLedgerPaths(t *testing.T) {
	now := time.Now().UTC()
	rows := []meter.Row{
		overviewRow(now.AddDate(0, 0, -20), "long-before", 9),
		overviewRow(now.AddDate(0, 0, -3), "first-day", 1),
		overviewRow(now, "last-day", 2),
		overviewRow(now.AddDate(0, 0, 2), "after", 7),
	}
	from, to := now.AddDate(0, 0, -3).Format(dayLayout), now.Format(dayLayout)
	for _, attached := range []bool{false, true} {
		t.Run(map[bool]string{false: "in memory", true: "sqlite"}[attached], func(t *testing.T) {
			e := setup(t)
			if attached {
				if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
					t.Fatal(err)
				}
				if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
					t.Fatal(err)
				}
			}
			for _, row := range rows {
				if err := e.g.Ledger.Record(row); err != nil {
					t.Fatal(err)
				}
			}
			status, overview, body := e.do("GET", "/admin/api/overview?from="+from+"&to="+to, "ka", nil)
			if status != 200 {
				t.Fatalf("overview: %d %s", status, body)
			}
			if overview["calls"] != 2.0 || overview["cost"].(map[string]any)["USD"] != 3.0 {
				t.Fatalf("only the rows inside the range count: %s", body)
			}
			if days := overview["daily"].([]any); len(days) != 4 {
				t.Fatalf("one bucket per day of the range, got %d: %s", len(days), body)
			}
		})
	}
}

// A ledger that cannot be read answers 503 with a request ID on both readers.
func TestOverviewAndFlowsRefuseAnUnreadableLedger(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	fail := false
	if err := e.g.Ledger.AttachStore(unreadableStore{e.g.Access.Store(), &fail}); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.Record(overviewRow(time.Now().UTC(), "kept", 1)); err != nil {
		t.Fatal(err)
	}
	fail = true
	getStats(t, e, "flows", "alice", "", 503, nil)
	getStats(t, e, "flows?from=2026-12-01&to=2026-12-03", "alice", "", 503, nil)
	req := httptest.NewRequest(http.MethodGet, "/admin/api/overview", nil)
	s := httptest.NewRecorder()
	setSession(e.g, s, "alice", time.Hour)
	for _, cookie := range s.Result().Cookies() {
		req.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, req)
	if w.Code != 503 || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("an unreadable ledger must answer 503 with a request ID: %d %v %s", w.Code, w.Header(), w.Body)
	}
	// A range the handler refuses still carries the ID (INV-05).
	fail = false
	for _, query := range []string{"?from=2026-12-01", "?from=2026-12-02&to=2026-12-01"} {
		req := httptest.NewRequest(http.MethodGet, "/admin/api/overview"+query, nil)
		for _, cookie := range s.Result().Cookies() {
			req.AddCookie(cookie)
		}
		bad := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(bad, req)
		if bad.Code != 400 || bad.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("%s must answer 400 with a request ID: %d %v", query, bad.Code, bad.Header())
		}
	}
	getStats(t, e, "flows?window=7d&from=2026-12-01&to=2026-12-03", "alice", "", 400, nil)
}

// unreadableStore lets a test fail every ledger read after the store is set up.
type unreadableStore struct {
	meter.LedgerStore
	fail *bool
}

func (s unreadableStore) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if *s.fail {
		return errors.New("ledger unavailable")
	}
	return s.LedgerStore.WithTx(ctx, fn)
}
