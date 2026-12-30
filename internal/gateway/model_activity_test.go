package gateway

import (
	"cmp"
	"encoding/csv"
	"fmt"
	"maps"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func TestModelRecordSelection(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		record := func(id, model, asked, result string, a ...meter.Attempt) {
			recordRequests(t, e, meter.Row{Time: at, RequestID: id, User: "bob", Capability: model, RequestedModel: asked, Status: result, Attempts: a})
			at = at.Add(time.Minute)
		}
		call := meter.Attempt{Status: "ok", ConnectionID: "west", LatencyMS: 1300, Stream: new(true), FirstByteMS: new(int64(300)), Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 10}}}
		record("stream", "model:managed/gpt-6", "tollarch/coding", "ok", call)
		record("similar", "model:managed/gpt-6-luna", "gpt-6-luna", "ok", call)
		record("test", meter.ProbeCapability+"d", "gpt-6", "ok", meter.Attempt{Status: "ok", Test: true})
		record("failed", "model:managed/gpt-6", "", "error", meter.Attempt{Status: "error", HTTPStatus: 429, FailureClass: "rate_limited", ConnectionID: "west"})
		record("denied", "model:managed/gpt-6", "", "denied")
		record("unknown", "model:managed/gpt-6", "", "unknown")
		call.Stream = new(false)
		record("plain", "model:gpt-6", "gpt-6", "ok", call)
		for i := range 520 {
			record(fmt.Sprintf("other-%d", i), "model:gpt-6-luna", "", "ok", call)
		}
		for extra, want := range map[string][]string{
			"":                                {"plain", "unknown", "denied", "failed", "stream"},
			"&sample=total":                   {"plain", "stream"},
			"&sample=streaming":               {"stream"},
			"&sample=non_stream":              {"plain"},
			"&status=unanswered":              {"unknown", "failed"},
			"&status=unsent":                  {"denied"},
			"&cause=uncertain":                {"unknown"},
			"&cause=rate_limited":             {"failed"},
			"&status=unanswered&account=west": {"failed"},
			"&status=unanswered&user=carol":   {},
		} {
			query := "resolved_model=gpt-6&from=2026-12-01&to=2026-12-01" + extra
			got := listRequests(t, e, query)
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want) || got.Matched != len(want) || got.Summary.Calls != len(want) {
				t.Errorf("%s: matched=%d summary=%d, want %v", query, got.Matched, got.Summary.Calls, want)
			}
			code, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if code != 200 || err != nil || len(lines) == 0 {
				t.Fatalf("CSV HTTP %d %v", code, err)
			}
			idColumn := slices.Index(lines[0], "request_id")
			var exported []string
			for _, line := range lines[1:] {
				exported = append(exported, line[idColumn])
			}
			if !slices.Equal(exported, want) {
				t.Errorf("%s: exported %d, want %v", query, len(exported), want)
			}
		}
		if got := listRequests(t, e, "model=tollarch%2Fcoding"); !slices.Equal(requestIDs(got.Rows), []string{"stream"}) {
			t.Error("requested name lost")
		}
	})
}

func TestModelActivityAccess(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	const path = "model?model=gpt-6"
	for _, profile := range []string{"demo", "selfhost"} {
		e.g.Cfg.Profile = profile
		getStats(t, e, path, "", "", 401, nil)
		getStats(t, e, path, "bob", "", 403, nil)
		getStats(t, e, path, "", "ka", 403, nil)
		getStats(t, e, path, "alice", "ka", 403, nil)
		getStats(t, e, "model", "alice", "", 400, nil)
		getStats(t, e, path+"&period=999d", "alice", "", 400, nil)
		getStats(t, e, path, "alice", "", 200, nil)
	}
}

func TestModelActivityCounts(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	now := time.Now().UTC()
	for i := range 1011 {
		row := meter.Row{Time: now.Add(-time.Duration(1011-i) * time.Minute), RequestID: fmt.Sprintf("call-%d", i), User: "alice", Capability: "model:managed/gpt-6", RequestedModel: "tollarch/coding", Status: "ok"}
		a := meter.Attempt{Status: "ok", ConnectionID: "west", LatencyMS: 3100, Stream: new(i < 14), FirstByteMS: new(int64(220)), ProviderRequestID: "PRIVATE_STATS_MARKER", Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 48}}}
		if i >= 919 {
			row.Status = "error"
			a.Status = "error"
			a.FailureClass = "rate_limited"
			a.HTTPStatus = 429
			a.Dims = nil
		} else if i < 908 {
			row.Microdollars = new(int64(9550))
			row.Currency = "USD"
			row.PriceSource = "rate_card"
		}
		row.Attempts = []meter.Attempt{a}
		recordRequests(t, e, row)
	}
	var got struct {
		From, To         time.Time
		Requests, Failed int
		Total            *int64 `json:"total_p50_ms"`
		P95              *int64 `json:"total_p95_ms"`
		Samples          *int   `json:"speed_samples"`
		Speed            string `json:"speed_status"`
		Rows             []meter.Row
		Buckets          []auditBucket
		Members          []struct {
			User     string
			Requests int
		}
		Causes []struct {
			Cause    string
			Requests int
		}
	}
	getStats(t, e, "model?model=gpt-6", "alice", "", 200, &got)
	if got.Requests != 1011 || got.Failed != 92 || !got.From.Equal(got.To.Truncate(24*time.Hour).AddDate(0, 0, -6)) || len(got.Buckets) != 7 || len(got.Rows) != 10 || got.Rows[0].RequestID != "call-1010" {
		t.Fatalf("requests=%d failed=%d buckets=%d recent=%d", got.Requests, got.Failed, len(got.Buckets), len(got.Rows))
	}
	if got.Samples == nil || *got.Samples != 14 || got.Speed != "few" || got.Total == nil || *got.Total != 3100 || got.P95 == nil || *got.P95 != 3100 {
		t.Error("missing activity timing or stream denominator")
	}
	if len(got.Members) != 1 || got.Members[0].Requests != 1011 || len(got.Causes) != 1 || got.Causes[0].Cause != "rate_limited" || got.Causes[0].Requests != 92 {
		t.Error("wrong member or failure groups")
	}
}

func TestResolvedModelIdentity(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		for i, c := range []struct{ cap, asked, account, protocol string }{
			{"model:managed/team/old", "tollarch/coding", "west", "anthropic"},
			{"model:managed/team/old", "provider/team/old", "east", "openai-responses"},
			{"model:managed/team/old", "team/old", "east", "openai-chat"},
			{"model:managed/team/new", "team/old", "east", "openai-embeddings"},
			{"model:managed/old", "team/old", "west", "openai-chat"},
			{"tool:web-search", "team/old", "west", "anthropic"},
			{"model:managed/team/old-beta", "team/old", "west", "openai-chat"},
		} {
			a := meter.Attempt{Status: "ok", ConnectionID: c.account, AccountName: "Same name", Protocol: c.protocol, UpstreamModel: "team/old"}
			recordRequests(t, e, meter.Row{Time: start.Add(time.Duration(i) * time.Second), RequestID: fmt.Sprint(i), User: "alice", Status: "ok", Capability: c.cap, RequestedModel: c.asked, Attempts: []meter.Attempt{a}})
		}
		for suffix, want := range map[string][]string{
			"resolved_model=team%2Fold":                   {"2", "1", "0"},
			"resolved_model=team%2Fold&account=west":      {"0"},
			"resolved_model=team%2Fold&account=east":      {"2", "1"},
			"resolved_model=team%2Fold&account=Same+name": {},
			"resolved_model=team%2Fold&model=team%2Fold":  {"2"},
			"resolved_model=team%2Fnew":                   {"3"},
			"model=team%2Fold":                            {"6", "4", "3", "2"},
			"resolved_model=old":                          {"4"},
			"resolved_model=%25":                          {},
		} {
			got := listRequests(t, e, suffix)
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want) || got.Matched != len(want) {
				t.Errorf("%s: got=%v want=%v", suffix, ids, want)
			}
		}
	})
}

func TestModelActivityProviderFallback(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		dims := []meter.Dim{{Dim: "input_tokens", Quantity: 50, Currency: "USD", PriceStatus: "known", Cost: 0.002}, {Dim: "output_tokens", Quantity: 10, Currency: "USD", PriceStatus: "known", Cost: 0.003}}
		first := meter.Attempt{ConnectionID: "west", AccountName: "Same name", Status: "error", HTTPStatus: 429, FailureClass: "rate_limited", LatencyMS: 120}
		second := meter.Attempt{ConnectionID: "east", AccountName: "Same name", Status: "ok", HTTPStatus: 200, LatencyMS: 1200, Stream: new(true), FirstByteMS: new(int64(200)), Dims: dims}
		recordRequests(t, e, meter.Row{Time: time.Now().Add(-time.Hour), RequestID: "switched", User: "alice", Status: "ok", Capability: "model:managed/gpt-6", RequestedModel: "tollarch/coding", LatencyMS: 1500,
			Currency: "USD", PriceSource: "rate_card", Microdollars: new(int64(5000)), Dims: dims, Attempts: []meter.Attempt{first, second}})
		for extra, want := range map[string]int{
			"attempt_account=west&status=provider_failure": 1,
			"attempt_account=west&cause=rate_limited":      1,
			"attempt_account=west&status=ok":               0,
			"attempt_account=west&cost=known":              0,
			"attempt_account=west&cost=not_billed":         1,
			"attempt_account=west&sample=streaming":        0,
			"attempt_account=east&sample=streaming":        1,
			"attempt_account=east&status=provider_failure": 0,
			"attempt_account=east&cost=known":              1,
			"account=west&status=ok":                       1,
			"account=east&status=ok":                       1,
		} {
			got := listRequests(t, e, "resolved_model=gpt-6&"+extra)
			if got.Matched != want || len(got.Rows) != want || got.Summary.Calls != want {
				t.Errorf("%s: got %d want %d", extra, got.Matched, want)
			}
			if len(got.Rows) > 0 && (got.Rows[0].Status != "ok" || len(got.Rows[0].Attempts) != 2) {
				t.Errorf("%s changed the recorded history", extra)
			}
		}
		statsSession(t, e)
		for _, id := range []string{"west", "east"} {
			var got map[string]any
			getStats(t, e, "model?model=gpt-6&attempt_account="+id, "alice", "", 200, &got)
			costs, _ := got["cost"].(map[string]any)
			if got["requests"] != 1.0 {
				t.Errorf("%s requests %v", id, got["requests"])
			}
			if id == "west" && (got["failed"] != 1.0 || got["successful"] != 0.0 || got["total_p50_ms"] != nil || len(costs) > 0 || got["pending_cost_rows"] != 0.0) {
				t.Error("the refused provider received the next provider's success, duration or cost")
			}
			if id == "east" && (got["failed"] != 0.0 || got["successful"] != 1.0 || got["total_p50_ms"] != 1200.0 || costs["USD"] != 0.005) {
				t.Error("lost the successful provider's result")
			}
		}
	})
}
func TestModelActivityPeriods(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		now := time.Now().UTC()
		for index, hours := range []int{-1, 1, 25, 168 + 1, 30*24 + 1} {
			a := meter.Attempt{ConnectionID: "gone", Status: "ok", Stream: new(false), LatencyMS: 100 + int64(index), ProviderRequestID: "PRIVATE_STATS_MARKER"}
			row := meter.Row{Time: now.Add(-time.Duration(hours) * time.Hour), User: "alice", RequestID: fmt.Sprint(index), Status: "ok", Capability: "model:managed/team/old", Attempts: []meter.Attempt{a}, CostPending: true}
			if index == 2 {
				row.User = "bob"
				row.Status = "unknown"
				row.Attempts[0].Status = "unknown"
			}
			if index == 3 {
				row.User = "bob"
				row.Status = "denied"
				row.Attempts = nil
			}
			recordRequests(t, e, row)
		}
		recordRequests(t, e, meter.Row{Time: now.Add(-time.Minute), RequestID: "test", User: "alice", Origin: meter.OriginTest, Status: "ok", Capability: meter.ProbeCapability + "gone", RequestedModel: "team/old", Attempts: []meter.Attempt{{Status: "ok", Test: true, ConnectionID: "gone"}}})
		statsSession(t, e)
		for _, c := range []struct {
			period                            string
			buckets, requests, failed, unsent int
		}{
			{"24h", 24, 1, 0, 0}, {"7d", 7, 2, 1, 0}, {"30d", 30, 3, 1, 1},
		} {
			var got modelActivity
			getStats(t, e, "model?model=team%2Fold&period="+c.period, "alice", "", 200, &got)
			if len(got.Buckets) != c.buckets || got.Requests != c.requests || got.Failed != c.failed || got.Unsent != c.unsent || len(got.Rows) != c.requests || len(got.FailedRows) != c.failed {
				t.Errorf("period %s requests %d failed %d unsent %d buckets %d", c.period, got.Requests, got.Failed, got.Unsent, len(got.Buckets))
			}
			if got.TotalP95 != nil || got.MedianCost != nil || got.CacheShare != nil || got.PendingCostRows < 1 || len(got.Cost) > 0 {
				t.Errorf("period %s invented samples or costs", c.period)
			}
			n := 0
			for _, b := range got.Buckets {
				n += b.Calls
			}
			if n != c.requests || !got.Buckets[0].Time.Equal(got.From) || !got.Buckets[len(got.Buckets)-1].End.Equal(got.To) {
				t.Error("chart and period disagree")
			}
		}
	})
}
func TestModelActivityEvidence(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		now := time.Now().UTC()
		for i := range 22 {
			row := meter.Row{Time: now.Add(-time.Duration(22-i) * time.Minute), RequestID: fmt.Sprint(i), User: "alice", Status: "ok", Capability: "model:managed/team/old", RequestedModel: "tollarch/coding"}
			row.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 30}, {Dim: "output_tokens", Quantity: 20}, {Dim: "cache_read_tokens", Quantity: 10}}
			if i < 20 {
				row.Microdollars = new(int64(10 + i))
				row.Currency = "USD"
				row.PriceSource = "catalog"
			} else {
				row.Dims = nil
				row.CostPending = true
			}
			row.Attempts = []meter.Attempt{{Status: "ok", ConnectionID: "gone", Stream: new(false), LatencyMS: 1200, Dims: row.Dims}}
			if i == 21 {
				row.Attempts[0].Status = "unknown"
				row.Status = "unknown"
			}
			recordRequests(t, e, row)
		}
		for example, want := range map[string]int{"sample=cache": 20, "sample=median_cost": 20, "sample=spend": 20, "status=unanswered": 1, "sample=non_stream": 20, "cost=unknown": 2, "sample=total": 21} {
			got := listRequests(t, e, "resolved_model=team%2Fold&"+example)
			if got.Matched != want || got.Summary.Calls != want || len(got.Rows) != want {
				t.Errorf("%s got %d want %d", example, got.Matched, want)
			}
		}
		statsSession(t, e)
		var got modelActivity
		getStats(t, e, "model?model=team%2Fold", "alice", "", 200, &got)
		if got.Requests != 22 || got.Successful != 21 || got.Failed != 1 || got.PendingCostRows != 2 || got.MedianCost == nil || *got.MedianCost != 19.5 || got.CacheShare == nil || *got.CacheShare != 0.25 || got.NonStreamTPSP50 == nil {
			t.Errorf("wrong activity counters %d success %d failed %d pending %d", got.Requests, got.Successful, got.Failed, got.PendingCostRows)
		}
		var empty modelActivity
		getStats(t, e, "model?model=team%2Fold-luna", "alice", "", 200, &empty)
		if empty.Requests != 0 || empty.Cost == nil || empty.Buckets[0].Cost == nil || empty.MedianCost != nil || empty.TotalP50 != nil || empty.CacheShare != nil || empty.Rows == nil || empty.FailedRows == nil {
			t.Fatal("invalid or misleading empty state")
		}
	})
}

// numbers has the counts of the model page and the status that opens each.
func (a modelActivity) numbers(failed string) map[string]int {
	return map[string]int{"answered": a.Successful, failed: a.Failed, "canceled": a.Canceled, "rejected": a.Rejected, "unsent": a.Unsent, "pending": a.Running}
}

// The page reads a request as the verdict on the providers does (docs/api.md,
// "Health of the providers"), and each number opens exactly its requests.
func TestModelNumbersFollowTheVerdictOnTheProviders(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		lost := meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply, EndedBy: meter.EndedByGateway}
		h.record(20, time.Hour, "ok", at("a", answered))
		h.record(3, 2*time.Hour, "ok", at("a", down), at("b", answered)) // the backup answered
		h.record(4, 3*time.Hour, "error", at("a", down))
		h.record(2, 4*time.Hour, "error", at("a", down), at("b", down))
		h.record(1, 5*time.Hour, "unknown", at("a", lost)) // not known, so the provider did not deliver
		h.record(5, 6*time.Hour, "aborted", at("a", left))
		h.record(2, 7*time.Hour, "error", at("a", refused))
		h.record(3, 8*time.Hour, "denied")
		h.record(1, 9*time.Hour, "aborted", at("a", down), at("b", left)) // a had failed before the client left
		h.record(1, 10*time.Hour, "aborted", at("a", answered))
		h.record(1, 12*time.Hour, "aborted", at("a", meter.Attempt{Status: "error", FailureStage: model.StageNoReply})) // from before a call said who ended it
		h.record(1, time.Minute, "pending")
		recordRequests(t, e, meter.Row{Time: h.now.Add(-11 * time.Hour), RequestID: "left-early", User: "bob", Capability: "model:managed/pool", Status: "error", Error: "context canceled"})
		for account, want := range map[string]map[string]int{
			"":  {"answered": 24, "unanswered": 8, "canceled": 6, "rejected": 2, "unsent": 4, "pending": 1},
			"a": {"answered": 21, "provider_failure": 11, "canceled": 6, "rejected": 2, "unsent": 0, "pending": 0},
			"b": {"answered": 3, "provider_failure": 2, "canceled": 1, "rejected": 0, "unsent": 0, "pending": 0},
		} {
			failed := "unanswered"
			if account != "" {
				failed = "provider_failure"
			}
			var got modelActivity
			getStats(t, e, "model?model=pool&attempt_account="+account, "alice", "", 200, &got)
			numbers, total := got.numbers(failed), 0
			for _, n := range numbers {
				total += n
			}
			if !maps.Equal(numbers, want) || total != got.Requests {
				t.Errorf("account %q: %d requests, %v, want %v", account, got.Requests, numbers, want)
			}
			open := func(filter string) int {
				list := listRequests(t, e, fmt.Sprintf("resolved_model=pool&from=%s&to=%s&attempt_account=%s&%s", got.From.Format(time.RFC3339Nano), got.To.Format(time.RFC3339Nano), account, filter))
				if list.Matched != list.Summary.Calls {
					t.Errorf("%s: the list has %d and its summary %d", filter, list.Matched, list.Summary.Calls)
				}
				return list.Matched
			}
			for status, n := range numbers {
				if opened := open("status=" + status); opened != n {
					t.Errorf("account %q: %s counts %d and opens %d", account, status, n, opened)
				}
			}
			// The line above the list counts them as the page does, and so do its bars.
			line, bar := listRequests(t, e, fmt.Sprintf("resolved_model=pool&attempt_account=%s&from=%s&to=%s", account, got.From.Format(time.RFC3339Nano), got.To.Format(time.RFC3339Nano))).Summary, auditBucket{}
			for _, b := range line.Buckets {
				bar.Failed, bar.Stopped, bar.Unknown = bar.Failed+b.Failed, bar.Stopped+b.Stopped, bar.Unknown+b.Unknown
			}
			if stopped := got.Canceled + got.Rejected + got.Unsent; line.Failed != got.Failed || line.Stopped != stopped || line.Unknown != got.Running || bar.Failed != got.Failed || bar.Stopped != stopped || bar.Unknown != got.Running {
				t.Errorf("account %q: the line has %d failed, %d stopped and %d unknown, its bars %+v, the page %v", account, line.Failed, line.Stopped, line.Unknown, bar, numbers)
			}
			causes, bars := 0, 0
			for _, c := range got.Causes {
				causes += c.Requests
				if opened := open("status=" + failed + "&cause=" + c.Cause); opened != c.Requests {
					t.Errorf("account %q: %s counts %d and opens %d", account, c.Cause, c.Requests, opened)
				}
			}
			for _, b := range got.Buckets {
				bars += b.Failed
			}
			if causes != got.Failed || bars != got.Failed || len(got.FailedRows) != min(10, got.Failed) {
				t.Errorf("account %q: %d failed, %d by cause, %d in the chart, %d listed", account, got.Failed, causes, bars, len(got.FailedRows))
			}
		}
	})
}

// A crash leaves a request without a call on record. The provider may have it, so
// it counts as not answered everywhere, and never as a request that was not sent.
func TestAnInterruptedRequestIsNotUnsent(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		h.record(20, time.Hour, "ok", at("a", answered))
		h.record(2, 2*time.Hour, "denied")
		h.record(1, time.Minute, "pending")
		for i := range 20 { // as AttachStore leaves them
			recordRequests(t, e, meter.Row{Time: h.now.Add(-3*time.Hour - time.Duration(i)*time.Second), RequestID: fmt.Sprint("crash-", i), User: "bob", Capability: "model:managed/pool", RequestedModel: "pool",
				Plugin: "channel-a", DeploymentID: "a", Status: "unknown", Error: "settlement_interrupted", CostPending: true})
		}
		var page modelActivity
		getStats(t, e, "model?model=pool&period=30d", "alice", "", 200, &page)
		if want := map[string]int{"answered": 20, "unanswered": 20, "canceled": 0, "rejected": 0, "unsent": 2, "pending": 1}; !maps.Equal(page.numbers("unanswered"), want) {
			t.Errorf("the page has %v, want %v", page.numbers("unanswered"), want)
		}
		if want := []activityCause{{causeUncertain, 20}}; !slices.Equal(page.Causes, want) || len(page.FailedRows) != 10 || page.FailedRows[0].Cause != causeUncertain {
			t.Errorf("causes %v, records %+v", page.Causes, page.FailedRows)
		}
		for status, want := range map[string]int{"unanswered&cause=uncertain": 20, "unsent": 2, "failure": 20} {
			if got := listRequests(t, e, "resolved_model=pool&status="+status); got.Matched != want {
				t.Errorf("status=%s lists %d, want %d", status, got.Matched, want)
			}
		}
		var directory struct {
			Models map[string]adminModelSummary `json:"model_summaries"`
		}
		readAsAdmin(t, e, "channels", &directory)
		if got := directory.Models["pool"].SuccessRate30d; got == nil || *got != 0.5 {
			t.Errorf("the list has the success rate %v", *cmp.Or(got, new(-1.0)))
		}
		var flows struct {
			flowStatsResult
			Verdict healthVerdict `json:"health_verdict"`
		}
		getStats(t, e, "flows?window=24h", "alice", "", 200, &flows)
		outcomes := map[string]int{}
		for _, f := range flows.Flows {
			outcomes[f.Outcome] += f.Calls
		}
		if want := map[string]int{"ok": 20, "error": 20, "unsent": 2, "running": 1}; !maps.Equal(outcomes, want) || flows.Verdict.UnsentRequests != 2 {
			t.Errorf("the flows have %v and the verdict %d unsent, want %v", outcomes, flows.Verdict.UnsentRequests, want)
		}
	})
}

// The page shows names without asking for the directory of the members. Who is
// not in it any more has none.
func TestModelPageNamesItsMembers(t *testing.T) {
	h := healthEnv(t, setup(t))
	h.e.g.Cfg.Users["bob"] = config.User{Name: "Robin Example", Groups: []string{"eng"}}
	h.record(2, time.Hour, "ok", at("a", answered))
	h.record(1, 2*time.Hour, "error", at("a", down))
	recordRequests(t, h.e, meter.Row{Time: h.now.Add(-3 * time.Hour), RequestID: "gone", User: "left-the-team", Capability: "model:managed/pool", Status: "error", Attempts: []meter.Attempt{at("a", down)}})
	var got modelActivity
	getStats(t, h.e, "model?model=pool", "alice", "", 200, &got)
	names := map[string][]string{}
	for _, m := range got.Members {
		names["members"] = append(names["members"], m.User+"="+m.Name)
	}
	for list, rows := range map[string][]activityRecord{"rows": got.Rows, "failed_rows": got.FailedRows} {
		for _, r := range rows {
			names[list] = append(names[list], r.User+"="+r.Name)
		}
	}
	bob, gone := "bob=Robin Example", "left-the-team="
	if want := map[string][]string{"members": {bob, gone}, "rows": {bob, bob, bob, gone}, "failed_rows": {bob, gone}}; !reflect.DeepEqual(names, want) {
		t.Errorf("names %v, want %v", names, want)
	}
}

// The list of the models and the page of one count the same requests.
func TestTheModelListAgreesWithTheModelPage(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		h.record(30, time.Hour, "ok", at("a", answered))
		h.record(4, 2*time.Hour, "ok", at("a", down), at("b", answered))
		h.record(6, 3*time.Hour, "error", at("a", down))
		h.record(1, 210*time.Minute, "aborted", at("a", down), at("b", left))
		h.record(5, 4*time.Hour, "aborted", at("a", left))
		h.record(2, 5*time.Hour, "error", at("a", refused))
		h.record(7, 6*time.Hour, "denied")
		h.record(1, time.Minute, "pending")
		h.record(3, 7*time.Hour, "error", at("removed", down))                                        // by a provider that is gone
		h.record(9, 29*24*time.Hour+13*time.Hour, "ok", at("a", answered))                            // the day before the first of the 30
		for i, name := range []string{"model:managed/before", "model:managed/before", "model:pool"} { // a served another name then
			recordRequests(t, e, meter.Row{Time: h.now.Add(-8 * time.Hour), RequestID: fmt.Sprint("name-", i), User: "bob", Capability: name, Status: "ok", Attempts: []meter.Attempt{at("a", answered)}})
		}
		var page modelActivity
		getStats(t, e, "model?model=pool&period=30d", "alice", "", 200, &page)
		var directory struct {
			Models map[string]adminModelSummary `json:"model_summaries"`
		}
		readAsAdmin(t, e, "channels", &directory)
		list := directory.Models["pool"]
		if page.Requests != 60 || page.Successful != 35 || page.Failed != 10 {
			t.Errorf("the page has %d requests, %d answered and %d failed", page.Requests, page.Successful, page.Failed)
		}
		if list.Requests30d == nil || *list.Requests30d != page.Requests {
			t.Errorf("the list has %d requests and the page %d", *cmp.Or(list.Requests30d, new(-1)), page.Requests)
		}
		if page.Failovers != 5 || list.Failovers30d == nil || *list.Failovers30d != page.Failovers {
			t.Errorf("switched to a backup %d times, in the list %d", page.Failovers, *cmp.Or(list.Failovers30d, new(-1)))
		}
		for account, want := range map[string]int{"a": 5, "b": 0} {
			var one modelActivity
			if getStats(t, e, "model?model=pool&period=30d&attempt_account="+account, "alice", "", 200, &one); one.Failovers != want {
				t.Errorf("switched away from %s %d times, want %d", account, one.Failovers, want)
			}
		}
		if want := rateRatio(page.Successful, page.Successful+page.Failed); list.SuccessRate30d == nil || *list.SuccessRate30d != *want {
			t.Errorf("the list has the success rate %v and the page %v", *cmp.Or(list.SuccessRate30d, new(-1.0)), *want)
		}
	})
}

// The bars are days of the reader. The period stays the one of the model list.
func TestModelBarsFollowTheDaysOfTheReader(t *testing.T) {
	h := healthEnv(t, setup(t))
	h.record(1, 14*time.Hour, "ok", at("a", answered))   // 22 December 22:00 UTC
	h.record(1, 17*time.Hour, "error", at("a", down))    // 22 December 19:00 UTC
	h.record(1, 6*24*time.Hour, "ok", at("a", answered)) // 17 December 12:00 UTC
	shanghai := url.Values{"model": {"pool"}}
	for day := 14; day <= 24; day++ {
		shanghai.Add("day_start", fmt.Sprintf("2026-12-%dT00:00:00.000+08:00", day))
	}
	bars := func(query string) (out []string) {
		t.Helper()
		var got modelActivity
		getStats(t, h.e, "model?"+query, "alice", "", 200, &got)
		if from := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC); got.Requests != 3 || !got.From.Equal(from) || !got.To.Equal(h.now) {
			t.Errorf("%d requests from %v to %v", got.Requests, got.From, got.To)
		}
		for i, b := range got.Buckets {
			if i > 0 && !b.Time.Equal(got.Buckets[i-1].End) || !b.End.After(b.Time) {
				t.Errorf("bar %d is from %v to %v", i, b.Time, b.End)
			}
			out = append(out, fmt.Sprintf("%s %d/%d", b.Time.UTC().Format("02T15"), b.Calls, b.Failed))
		}
		if !got.Buckets[0].Time.Equal(got.From) || !got.Buckets[len(got.Buckets)-1].End.Equal(got.To) {
			t.Error("the bars do not cover the period")
		}
		return out
	}
	if got, want := bars("model=pool"), []string{"17T00 1/0", "18T00 0/0", "19T00 0/0", "20T00 0/0", "21T00 0/0", "22T00 2/1", "23T00 0/0"}; !slices.Equal(got, want) {
		t.Errorf("UTC days: %v", got)
	}
	if got, want := bars(shanghai.Encode()), []string{"17T00 1/0", "17T16 0/0", "18T16 0/0", "19T16 0/0", "20T16 0/0", "21T16 0/0", "22T16 2/1"}; !slices.Equal(got, want) {
		t.Errorf("days in UTC+8: %v", got)
	}
	starts := shanghai["day_start"]
	for name, bad := range map[string][]string{
		"no first day": starts[5:], "a day is missing": slices.Concat(starts[:6], starts[7:]), "no last day": starts[:7], "not a time": {"today"},
	} {
		getStats(t, h.e, "model?"+url.Values{"model": {"pool"}, "day_start": bad}.Encode(), "alice", "", 400, nil)
		if t.Failed() {
			t.Fatal(name)
		}
	}
}

// As for a task session, a few reports say nothing about the share of cached input.
func TestModelCacheShareNeedsReports(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		usage := func(dims ...meter.Dim) {
			h.next++
			a := at("a", answered)
			a.Dims = dims
			recordRequests(t, e, meter.Row{Time: h.now.Add(-time.Hour), RequestID: fmt.Sprint("cache-", h.next), User: "bob", Capability: "model:managed/pool", Status: "ok", Attempts: []meter.Attempt{a}, Dims: dims})
		}
		read := func() (got modelActivity, opened int) {
			getStats(t, e, "model?model=pool", "alice", "", 200, &got)
			return got, listRequests(t, e, "resolved_model=pool&sample=cache").Matched
		}
		usage(meter.Dim{Dim: "input_tokens", Quantity: 100})                                                 // no word about the cache
		usage(meter.Dim{Dim: "input_tokens", Quantity: 0}, meter.Dim{Dim: "cache_read_tokens", Quantity: 0}) // nothing to have a share of
		for range 4 {
			usage(meter.Dim{Dim: "input_tokens", Quantity: 60}, meter.Dim{Dim: "cache_read_tokens", Quantity: 40})
		}
		if got, opened := read(); got.CacheShare != nil || got.CacheInputReports != 4 || opened != 4 {
			t.Errorf("4 reports: share %v, %d counted, %d opened", got.CacheShare, got.CacheInputReports, opened)
		}
		usage(meter.Dim{Dim: "input_tokens", Quantity: 60}, meter.Dim{Dim: "cache_read_tokens", Quantity: 40})
		if got, opened := read(); got.CacheShare == nil || *got.CacheShare != 0.4 || got.CacheInputReports != 5 || opened != 5 {
			t.Errorf("5 reports: share %v, %d counted, %d opened", got.CacheShare, got.CacheInputReports, opened)
		}
	})
}
