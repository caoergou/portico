package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

type listedRequests struct {
	Rows        []auditedRow `json:"rows"`
	Matched     int          `json:"matched"`
	Summary     auditSummary `json:"summary"`
	Choices     auditChoices `json:"choices"`
	CostReasons []costReason `json:"cost_reasons"`
}

func listRequests(t *testing.T, e *env, query string) listedRequests {
	t.Helper()
	code, _, raw := e.do("GET", "/admin/api/audit?"+query, "ka", nil)
	var got listedRequests
	if err := json.Unmarshal([]byte(raw), &got); code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %v %s", query, code, err, raw)
	}
	return got
}

func requestIDs(rows []auditedRow) []string {
	ids := []string{}
	for _, r := range rows {
		ids = append(ids, r.RequestID)
	}
	return ids
}

// eachLedger runs a test with the in-memory ledger, SQLite and PostgreSQL.
func eachLedger(t *testing.T, run func(t *testing.T, e *env)) {
	t.Run("memory", func(t *testing.T) { run(t, setup(t)) })
	t.Run("SQLite", func(t *testing.T) {
		e, _ := storedEnv(t)
		run(t, e)
	})
	t.Run("PostgreSQL", func(t *testing.T) { run(t, postgresFixture(t, postgresTestDSN(t))) })
}

func recordRequests(t *testing.T, e *env, rows ...meter.Row) {
	t.Helper()
	for _, r := range rows {
		if err := e.g.Ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRequestListFiltersEveryRecord(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		e.g.Cfg.Users["bob"] = config.User{Name: "Robin Example", Groups: []string{"eng"}}
		start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		via := func(accounts ...string) (out []meter.Attempt) {
			for i, id := range accounts {
				out = append(out, meter.Attempt{ID: fmt.Sprint("a", i), ConnectionID: id, SupplierName: "Supplier " + id, Status: "ok"})
			}
			return out
		}
		failed := func(accounts ...string) []meter.Attempt {
			out := via(accounts...)
			for i := range out {
				out[i].Status = "error"
			}
			return out
		}
		recordRequests(t, e,
			meter.Row{Time: start, RequestID: "old-luna", User: "carol", Capability: "model:gpt-6-luna", Status: "error", Attempts: failed("west")},
			meter.Row{Time: start.Add(time.Minute), RequestID: "old-exact", User: "bob", Capability: "model:managed/x", RequestedModel: "gpt-6", Status: "failed", Attempts: failed("west", "east")},
			meter.Row{Time: start.Add(2 * time.Minute), RequestID: "old-legacy", User: "carol", Capability: "model:managed/gpt-6", Status: "aborted", Attempts: []meter.Attempt{{ID: "a", Plugin: "model-mock", Status: "error"}}},
			meter.Row{Time: start.Add(3 * time.Minute), RequestID: "old-tool", User: "alice", Capability: "tool:web-search", Status: "ok"},
		)
		// More records than one answer may list. The ones above are the oldest.
		for i := range 520 {
			recordRequests(t, e, meter.Row{Time: start.Add(time.Hour + time.Duration(i)*time.Second), RequestID: fmt.Sprintf("new-%03d", i),
				User: "dan", Capability: "model:echo", Status: "ok", Attempts: via("east")})
		}

		for query, want := range map[string][]string{
			"model=gpt-6":                    {"old-legacy", "old-exact"},
			"model=gpt-6-luna":               {"old-luna"},
			"model=gpt":                      {},
			"account=west":                   {"old-exact", "old-luna"},
			"account=model-mock":             {"old-legacy"},
			"multiple=1":                     {"old-exact"},
			"account=east&multiple=1":        {"old-exact"}, // the second attempt
			"account=unknown":                {},
			"model=gpt-6&to=9999-12-31":      {"old-legacy", "old-exact"},
			"status=error":                   {"old-legacy", "old-exact", "old-luna"},
			"status=aborted":                 {"old-legacy"},
			"q=ROBIN+ex":                     {"old-exact"},
			"q=old-l":                        {"old-legacy", "old-luna"},
			"q=6-LUNA":                       {"old-luna"},
			"user=carol&account=west":        {"old-luna"},
			"user=bob&status=error&q=gpt":    {"old-exact"},
			"q=new-519":                      {"new-519"},
			"user=dan&status=denied":         {},
			"from=2026-12-02":                {},
			"model=gpt-6&to=2026-11-30":      {},
			"model=gpt-6&from=2026-12-01":    {"old-legacy", "old-exact"},
			"request_id=old-luna&model=echo": {},
		} {
			got := listRequests(t, e, "capability=model%3A&limit=50&"+query)
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want) || got.Matched != len(want) || got.Summary.Calls != len(want) {
				t.Errorf("%s = %v, matched %d, summary %d, want %v", query, ids, got.Matched, got.Summary.Calls, want)
			}

			// The export has the same requests.
			code, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if code != http.StatusOK || err != nil || len(lines) == 0 {
				t.Fatalf("CSV %s = %d %v %s", query, code, err, raw)
			}
			column := slices.Index(lines[0], "request_id")
			if column < 0 {
				t.Fatalf("CSV header = %v", lines[0])
			}
			exported := []string{}
			for _, line := range lines[1:] {
				exported = append(exported, line[column])
			}
			if !slices.Equal(exported, want) {
				t.Errorf("CSV %s = %v, want %v", query, exported, want)
			}
		}

		// Tool calls are only in the export.
		if got := listRequests(t, e, "capability=model%3A&user=alice"); got.Matched != 0 {
			t.Errorf("the list has %v", requestIDs(got.Rows))
		}
		if _, _, raw := e.do("GET", "/admin/api/audit.csv?user=alice", "ka", nil); !strings.Contains(raw, "old-tool") {
			t.Errorf("the export lost the tool call: %s", raw)
		}

		// The export reads more records than fit in one statement, in order.
		_, _, raw := e.do("GET", "/admin/api/audit.csv", "ka", nil)
		if lines := strings.Split(strings.TrimSpace(raw), "\n"); len(lines) != 525 || !strings.Contains(lines[1], "new-519") || !strings.Contains(lines[524], "old-luna") {
			t.Errorf("the export has %d lines", len(lines))
		}

		all := listRequests(t, e, "capability=model%3A&limit=50")
		if len(all.Rows) != 50 || all.Matched != 523 || all.Summary.Calls != 523 || all.Summary.Failed != 2 || all.Summary.Stopped != 1 || all.Rows[0].RequestID != "new-519" {
			t.Errorf("first page: %d rows from %v, matched %d, summary %+v", len(all.Rows), all.Rows[0].RequestID, all.Matched, all.Summary)
		}
		last := listRequests(t, e, "capability=model%3A&limit=50&offset=500")
		if ids := requestIDs(last.Rows); len(ids) != 23 || ids[0] != "new-019" || ids[22] != "old-luna" || last.Matched != 523 {
			t.Errorf("last page = %v, matched %d", ids, last.Matched)
		}
		if past := listRequests(t, e, "capability=model%3A&limit=50&offset=5000"); len(past.Rows) != 0 || past.Matched != 523 {
			t.Errorf("past the end: %d rows, matched %d", len(past.Rows), past.Matched)
		}
		if n := len(listRequests(t, e, "limit=100000").Rows); n != 500 {
			t.Errorf("one answer lists %d rows, want at most 500", n)
		}
	})
}

func TestRequestListWindowKeepsTheSummary(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		for i, status := range []string{"ok", "denied", "error", "ok"} {
			recordRequests(t, e, meter.Row{Time: start.Add(time.Duration(i) * time.Hour), RequestID: fmt.Sprint("r", i), User: "bob", Capability: "model:echo", Status: status,
				Attempts: []meter.Attempt{{ID: "a", ConnectionID: fmt.Sprint("c", i%2), SupplierName: "Supplier", AccountName: []string{"Main contract", ""}[i%2], Status: status}}})
		}
		full := listRequests(t, e, "")
		if len(full.Summary.Buckets) != 4 {
			t.Fatalf("summary = %+v", full.Summary)
		}
		bar := full.Summary.Buckets[1]
		window := url.Values{"since": {bar.Time.Format(time.RFC3339)}, "until": {bar.End.Format(time.RFC3339)}}
		got := listRequests(t, e, window.Encode())
		if ids := requestIDs(got.Rows); !slices.Equal(ids, []string{"r1"}) || got.Matched != 1 {
			t.Errorf("window = %v, matched %d", ids, got.Matched)
		}
		if got.Summary.Calls != 4 || got.Summary.Failed != 2 || !slices.Equal(got.Summary.Buckets, full.Summary.Buckets) {
			t.Errorf("the window changed the summary: %+v", got.Summary)
		}
		// The console sends milliseconds.
		if got := listRequests(t, e, "since=2026-12-01T10:00:00.000Z"); got.Matched != 2 {
			t.Errorf("open window matched %d", got.Matched)
		}

		// Other filters never shorten the lists of models and accounts.
		narrowed := listRequests(t, e, "account=c0&status=error")
		want := []auditChoice{{ID: "c0", Name: "Main contract"}, {ID: "c1", Name: "Supplier"}}
		if !slices.Equal(narrowed.Choices.Accounts, want) || !slices.Equal(narrowed.Choices.Models, []string{"echo"}) {
			t.Errorf("choices = %+v", narrowed.Choices)
		}
		if other := listRequests(t, e, "from=2026-12-05"); len(other.Choices.Models) != 0 || other.Choices.Accounts == nil {
			t.Errorf("choices outside the period = %+v", other.Choices)
		}

		for _, path := range []string{"/admin/api/audit?since=yesterday", "/admin/api/audit.csv?until=2026-12-01"} {
			if code, _, raw := e.do("GET", path, "ka", nil); code != http.StatusBadRequest || !strings.Contains(raw, "RFC 3339") {
				t.Errorf("GET %s = %d %s", path, code, raw)
			}
		}
	})
}

// A day in the reader's zone is sent as two exact times. The list, the counts,
// the chart, the filter choices and the export must all keep to them.
func TestRequestListExactPeriod(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		at := func(s string) time.Time {
			v, err := time.Parse(time.RFC3339Nano, s)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		// 23 December in UTC+8 is [22T16:00Z, 23T16:00Z).
		for _, r := range [][2]string{
			{"before", "2026-12-22T15:59:59.999Z"}, {"first", "2026-12-22T16:00:00Z"}, {"night", "2026-12-22T18:41:07Z"},
			{"last", "2026-12-23T15:59:59.999Z"}, {"after", "2026-12-23T16:00:00Z"},
		} {
			recordRequests(t, e, meter.Row{Time: at(r[1]), RequestID: r[0], User: "bob", Capability: "model:" + r[0], Status: "ok"})
		}
		for query, want := range map[string][]string{
			"from=2026-12-22T16:00:00Z&to=2026-12-23T16:00:00Z":                            {"last", "night", "first"},
			"from=2026-12-23T00:00:00%2B08:00&to=2026-12-24T00:00:00%2B08:00":              {"last", "night", "first"},
			"from=2026-12-22T16:00:00Z":                                                    {"after", "last", "night", "first"},
			"to=2026-12-22T16:00:00Z":                                                      {"before"},
			"from=2026-12-22T18:30:00Z&to=2026-12-23T18:30:00Z":                            {"after", "last", "night"}, // UTC+5:30
			"from=2026-12-23&to=2026-12-23":                                                {"after", "last"},
			"from=2026-12-22&to=2026-12-22":                                                {"night", "first", "before"},
			"from=2026-12-22&to=2026-12-22T18:00:00Z":                                      {"first", "before"},
			"from=2026-12-22T16:00:00Z&to=2026-12-23T16:00:00Z&since=2026-12-23T00:00:00Z": {"last"},
		} {
			got := listRequests(t, e, query)
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want) || got.Matched != len(want) {
				t.Errorf("%s = %v, matched %d, want %v", query, ids, got.Matched, want)
			}
			// The bar of the chart narrows the rows, not what describes the period.
			if !strings.Contains(query, "since=") && (got.Summary.Calls != len(want) || len(got.Choices.Models) != len(want)) {
				t.Errorf("%s: %d counted, choices %v, want %d", query, got.Summary.Calls, got.Choices.Models, len(want))
			}
			_, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if err != nil || len(lines) != len(want)+1 || lines[0][0] != "time_utc" {
				t.Fatalf("CSV %s = %v %s", query, err, raw)
			}
			for i, id := range want {
				if lines[i+1][1] != id || !strings.HasSuffix(lines[i+1][0], "Z") {
					t.Errorf("CSV %s row %d = %v, want %s in UTC", query, i, lines[i+1], id)
				}
			}
		}
		// The bars start at the midnight that starts the period.
		got := listRequests(t, e, "from=2026-12-22T18:30:00Z&to=2026-12-23T18:30:00Z")
		if first := got.Summary.Buckets[0].Time; first.Minute() != 30 {
			t.Errorf("the first bar starts at %v", first)
		}
		// Without a start they begin at the reader's midnight, which moves no request.
		got = listRequests(t, e, "day_start=2026-12-23T18:30:00Z")
		if first := got.Summary.Buckets[0].Time; first.Format(time.TimeOnly) != "18:30:00" || got.Matched != 5 {
			t.Errorf("the first bar starts at %v, matched %d", first, got.Matched)
		}
		for _, path := range []string{"/admin/api/audit?day_start=today", "/admin/api/audit?from=yesterday", "/admin/api/audit?to=2026-12-23T16:00", "/admin/api/audit.csv?from=2026-02-30"} {
			if code, _, raw := e.do("GET", path, "ka", nil); code != http.StatusBadRequest || !strings.Contains(raw, "RFC 3339") {
				t.Errorf("GET %s = %d %s", path, code, raw)
			}
		}
	})
}

func TestSummarizeAuditIntervals(t *testing.T) {
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	row := func(when, status string) auditMatch { return auditMatch{at: at(when), outcome: auditOutcome(status)} }

	if s := summarizeAudit(nil, time.Time{}); s.Calls != 0 || s.Buckets == nil {
		t.Errorf("empty = %+v", s)
	}
	// Empty intervals and results that are not known yet stay visible.
	s := summarizeAudit([]auditMatch{row("2026-11-13T11:00:00Z", "ok"), row("2026-11-13T14:00:00Z", "pending")}, time.Time{})
	var counts [][3]int
	for _, b := range s.Buckets {
		counts = append(counts, [3]int{b.Calls, b.Failed, b.Unknown})
	}
	if !slices.Equal(counts, [][3]int{{1, 0, 0}, {0, 0, 0}, {0, 0, 0}, {1, 0, 1}}) || s.Unknown != 1 {
		t.Errorf("hours = %v, %+v", counts, s)
	}
	for _, c := range []struct {
		first, last string
		step        time.Duration
	}{
		{"1969-12-31T23:59:30Z", "1969-12-31T23:59:30Z", time.Minute},
		{"0001-01-01T00:00:00Z", "2026-12-31T00:00:00Z", 24666 * 24 * time.Hour},
		{"2026-11-13T11:00:30Z", "2026-11-13T11:00:30Z", time.Minute},
		{"2026-11-13T11:00:30Z", "2026-11-13T11:30:30Z", time.Minute},
		{"2026-11-13T11:00:00Z", "2026-11-13T11:30:01Z", time.Hour},
		{"2026-11-13T11:00:00Z", "2026-11-14T11:00:00Z", 24 * time.Hour},
		{"2026-01-01T05:00:00Z", "2026-12-31T23:59:59Z", 13 * 24 * time.Hour},
	} {
		// The order of the rows does not matter.
		s := summarizeAudit([]auditMatch{row(c.last, "denied"), row(c.first, "ok")}, time.Time{})
		first, last := s.Buckets[0], s.Buckets[len(s.Buckets)-1]
		if first.End.Sub(first.Time) != c.step || first.Time.After(at(c.first)) || !last.End.After(at(c.last)) || len(s.Buckets) > 32 {
			t.Errorf("%s to %s: %d intervals of %v, from %v to %v", c.first, c.last, len(s.Buckets), first.End.Sub(first.Time), first.Time, last.End)
		}
		if first.Calls == 0 || last.Stopped != 1 || s.Stopped != 1 {
			t.Errorf("%s to %s lost a request: %+v", c.first, c.last, s)
		}
	}
	// Counted from the start of the selection: midnight in UTC+8, then in UTC+5:30.
	for from, second := range map[string]string{"2026-12-16T16:00:00Z": "2026-12-17T16:00:00Z", "2026-12-16T18:30:00Z": "2026-12-17T18:30:00Z"} {
		s := summarizeAudit([]auditMatch{row("2026-12-22T19:00:00Z", "ok"), row("2026-12-16T19:00:00Z", "ok")}, at(from))
		if !s.Buckets[0].Time.Equal(at(from)) || !s.Buckets[1].Time.Equal(at(second)) || len(s.Buckets) != 7 {
			t.Errorf("from %s: %d intervals, the first from %v to %v", from, len(s.Buckets), s.Buckets[0].Time, s.Buckets[0].End)
		}
	}
}

// A tool records no calls, so its status decides.
func TestAuditResultOfTools(t *testing.T) {
	for status, want := range map[string][3]int{"ok": {}, "error": {1, 0, 0}, "denied": {0, 1, 0}, "aborted": {0, 1, 0}, "unknown": {1, 0, 0}, "pending": {0, 0, 1}} {
		s := summarizeAudit([]auditMatch{{outcome: auditResult(meter.Row{Capability: "tool:web-search", Status: status}, "")}}, time.Time{})
		if got := [3]int{s.Failed, s.Stopped, s.Unknown}; got != want {
			t.Errorf("%s: failed, stopped, unknown = %v, want %v", status, got, want)
		}
	}
}

// A date as to includes that day, and a time is exact, wherever a period is read.
func TestDateEndIncludesItsDay(t *testing.T) {
	for raw, want := range map[string]string{
		"2026-12-22":           "2026-12-23T00:00:00Z",
		"2026-12-22T16:00:00Z": "2026-12-22T16:00:00Z",
		"0001-01-01":           "0001-01-02T00:00:00Z",
		"yesterday":            "",
	} {
		r := httptest.NewRequest("GET", "/?to="+raw, nil)
		audit, auditErr := parseAudit(r, 500)
		focus, focusErr := parseFOCUSQuery(r)
		obs, hint := parseMgmtObsQuery(r, &access.IntegrationToken{}, false)
		stats, _, statsErr := statsWindow(r, time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
		if raw == "0001-01-01" && statsErr == nil {
			t.Error("the statistics accept the zero day")
		}
		for name, got := range map[string]struct {
			to time.Time
			ok bool
		}{
			"audit": {audit.to, auditErr == nil}, "FOCUS": {focus.to, focusErr == nil}, "management": {obs.filter.To, hint == ""},
			"statistics": {stats.To, statsErr == nil},
		} {
			if name == "statistics" && raw == "0001-01-01" {
				continue
			}
			if got.ok != (want != "") || got.ok && got.to.Format(time.RFC3339) != want {
				t.Errorf("%s to=%s = %v %v, want %q", name, raw, got.to, got.ok, want)
			}
		}
	}
}
