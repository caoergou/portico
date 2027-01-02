package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func statsSession(t *testing.T, e *env) {
	t.Helper()
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://tollarch.test"})
	if err != nil {
		t.Fatal(err)
	}
	e.g.Auth = mgr
}

func getStats(t *testing.T, e *env, path, user, key string, want int, out any) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/admin/api/stats/"+path, nil)
	if user != "" {
		s := httptest.NewRecorder()
		setSession(e.g, s, user, time.Hour)
		for _, cookie := range s.Result().Cookies() {
			r.AddCookie(cookie)
		}
	}
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	if w.Code != want || w.Header().Get("X-Tollarch-Request-Id") == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: HTTP %d, headers %v, body %s", path, w.Code, w.Header(), w.Body)
	}
	for _, marker := range []string{"PRIVATE_STATS_MARKER", `"attempt_id"`, `"provider_request_id"`, `"credential_env"`, `"raw_json"`} {
		if strings.Contains(w.Body.String(), marker) {
			t.Fatalf("%s exposed %s: %s", path, marker, w.Body)
		}
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("decode %s: %v (%s)", path, err, w.Body)
		}
	}
}

func TestStatsAuthz(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	for _, profile := range []string{"selfhost", "demo"} {
		e.g.Cfg.Profile = profile
		for _, path := range []string{"upstreams", "routing"} {
			for _, tc := range []struct {
				name, user, key string
				status          int
			}{
				{"anon", "", "", 401}, {"member", "bob", "", 403}, {"member-key", "", "kb", 403},
				{"admin-key", "", "ka", 403}, {"admin", "alice", "", 200},
			} {
				t.Run(profile+"/"+path+"/"+tc.name, func(t *testing.T) {
					getStats(t, e, path, tc.user, tc.key, tc.status, nil)
				})
			}
			getStats(t, e, path+"?from=PRIVATE_STATS_MARKER", "alice", "", 400, nil)
		}
	}
}

func TestStatsPerUpstreamAndRoutingFlow(t *testing.T) {
	t.Parallel()
	e := setup(t)
	attachTempSQLiteStore(t, e, true)
	var status atomic.Int32
	status.Store(429)
	_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(3 * time.Millisecond)
		w.WriteHeader(int(status.Load()))
		fmt.Fprint(w, `{"error":{"message":"PRIVATE_STATS_MARKER"}}`)
	})
	_, backup := addPoolDeployment(t, e, "b", chatAPI, 5, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Millisecond)
		poolReply(chatAPI)(w, r)
	})
	clock := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return clock })
	first, _ := protocolRequest(t, e, string(chatAPI), "pool", "kb", false)
	clock = clock.Add(time.Hour)
	status.Store(504)
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"PRIVATE_STATS_MARKER"}]}`))
	request.Header.Set("Authorization", "Bearer kb")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, request)
	e.g.Bus.Wait()
	second := w.Header().Get("X-Tollarch-Request-Id")
	if w.Code != 504 || second == "" || primary.Load() != 2 || backup.Load() != 1 {
		t.Fatalf("expected timeout without replay: HTTP %d, primary/backup %d/%d, %s", w.Code, primary.Load(), backup.Load(), w.Body)
	}
	ledger := map[string][]meter.Attempt{}
	for _, row := range mustLedgerRecent(t, e.g.Ledger, "bob", 10) {
		ledger[row.RequestID] = row.Attempts
	}
	if len(ledger[first]) != 2 || len(ledger[second]) != 1 {
		t.Fatalf("unexpected ledger attempts: %+v", ledger)
	}
	a, b, timeout := ledger[first][0], ledger[first][1], ledger[second][0]
	if a.ConnectionID == "" || b.ConnectionID == "" || a.ConnectionID != timeout.ConnectionID || a.HTTPStatus != 429 || b.Status != "ok" || timeout.HTTPStatus != 504 {
		t.Fatalf("unexpected ledger identity or outcome: %+v", ledger)
	}
	statsSession(t, e)
	e.g.Cfg.Profile = "selfhost"
	var summary struct {
		Upstreams []statsUpstream `json:"upstreams"`
	}
	getStats(t, e, "upstreams", "alice", "", 200, &summary)
	byID := map[string]statsUpstream{}
	for _, u := range summary.Upstreams {
		byID[u.ID] = u
	}
	pa, pb := byID[a.ConnectionID], byID[b.ConnectionID]
	if pa.Requests != len(ledger[second])+1 || pb.Requests != len(ledger[first])-1 || pa.FailoversOut != 1 || pb.FailoversOut != 0 ||
		pa.SuccessRate == nil || *pa.SuccessRate != 0 || pb.SuccessRate == nil || *pb.SuccessRate != 1 ||
		pa.P50 == nil || *pa.P50 != min(a.LatencyMS, timeout.LatencyMS) || pa.P95 == nil || *pa.P95 != max(a.LatencyMS, timeout.LatencyMS) ||
		pb.P50 == nil || *pb.P50 != b.LatencyMS || pb.P95 == nil || *pb.P95 != b.LatencyMS ||
		pa.CooldownState == nil || *pa.CooldownState != HealthCooldown || pa.CooldownUntil == nil || !pa.CooldownUntil.After(clock) ||
		!reflect.DeepEqual(pa.ByModel, map[string]int{a.UpstreamModel: 2}) ||
		!reflect.DeepEqual(pa.TopFailures, []statsReason{{"rate_limited", 1}, {"timeout", 1}}) ||
		!reflect.DeepEqual(pa.RecentFailed, []string{second, first}) {
		t.Fatalf("per_upstream disagrees with ledger or live cooldown: %+v; %+v", pa, pb)
	}
	var flow struct {
		Pairs []statsEdge `json:"pairs"`
	}
	getStats(t, e, "routing", "alice", "", 200, &flow)
	want := []statsEdge{{From: a.ConnectionID, To: b.ConnectionID, Count: 1, Reasons: map[string]int{"rate_limited": 1}, Unbilled: 1}}
	if !reflect.DeepEqual(flow.Pairs, want) {
		t.Fatalf("routing_flow: got %+v, want %+v", flow.Pairs, want)
	}
}

func TestStatsStreamRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stream bool
	}{{"non_stream", false}, {"stream", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			attachTempSQLiteStore(t, e, true)
			checkForwarded := func(r *http.Request) {
				var body struct{ Stream *bool }
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Stream == nil || *body.Stream != tc.stream {
					t.Errorf("upstream stream = %v, want recorded %t (decode error: %v)", body.Stream, tc.stream, err)
				}
			}
			_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
				checkForwarded(r)
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"busy"}}`)
			})
			_, backup := addPoolDeployment(t, e, "b", chatAPI, 5, func(w http.ResponseWriter, r *http.Request) {
				checkForwarded(r)
				if !tc.stream {
					poolReply(chatAPI)(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"}}]}\n\n")
				w.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond)
				fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7}}\n\ndata: [DONE]\n\n")
			})
			id, _ := protocolRequest(t, e, string(chatAPI), "pool", "kb", tc.stream)
			e.g.Bus.Wait()
			var attempts []meter.Attempt
			now := time.Now()
			if err := e.g.Ledger.VisitAttempts(context.Background(), now.Add(-time.Hour), now, func(_ time.Time, requestID string, row []meter.Attempt) {
				if requestID == id {
					attempts = row
				}
			}); err != nil {
				t.Fatal(err)
			}
			if primary.Load() != 1 || backup.Load() != 1 || len(attempts) != 2 || attempts[0].HTTPStatus != 429 || attempts[1].Status != "ok" {
				t.Fatalf("wanted one failover: got %+v", attempts)
			}
			for i, a := range attempts {
				if a.Stream == nil || *a.Stream != tc.stream {
					t.Errorf("attempt %d has stream %v, want recorded %t", i, a.Stream, tc.stream)
				}
			}
			statsSession(t, e)
			var raw json.RawMessage
			getStats(t, e, "upstreams", "alice", "", 200, &raw)
			if tc.stream {
				var result struct{ Upstreams []statsUpstream }
				if err := json.Unmarshal(raw, &result); err != nil {
					t.Fatal(err)
				}
				for _, u := range result.Upstreams {
					if u.ID == attempts[1].ConnectionID && u.SpeedSamples != nil && *u.SpeedSamples == 1 {
						t.Logf("history JSON: %s", raw)
						return
					}
				}
				t.Fatalf("mock stream did not produce a speed sample: %s", raw)
			}
		})
	}
}

func TestStatsSpeedPerModel(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	now := time.Now().UTC().Truncate(time.Second)
	e.g.SetRouterClock(func() time.Time { return now })
	stream := true
	for i, tc := range []struct {
		model string
		ttft  int64
		out   float64
		age   time.Duration
	}{
		{"slow", 200, 100, time.Minute}, {"fast", 100, 200, time.Minute}, {"slow", 300, 50, time.Minute},
		{"unknown", 400, 0, time.Minute}, {"fast", 900, 900, 2 * time.Hour},
	} {
		a := meter.Attempt{ConnectionID: "one", UpstreamModel: tc.model, Status: "ok", Stream: &stream,
			FirstByteMS: &tc.ttft, LatencyMS: tc.ttft + 1000, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: tc.out}}}
		if err := e.g.Ledger.Record(meter.Row{Time: now.Add(-tc.age), RequestID: fmt.Sprint(i), Attempts: []meter.Attempt{a}}); err != nil {
			t.Fatal(err)
		}
	}
	var result struct{ Upstreams []statsUpstream }
	query := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}}
	getStats(t, e, "upstreams?"+query.Encode(), "alice", "", 200, &result)
	if len(result.Upstreams) != 1 || len(result.Upstreams[0].Models) != 3 {
		t.Fatalf("unexpected model groups: %+v", result)
	}
	u := result.Upstreams[0]
	check := func(s statsSpeed, n int, ttft50, ttft95 int64, tps50, tps95 float64) {
		t.Helper()
		if !reflect.DeepEqual(s, statsSpeed{&ttft50, &ttft95, &tps50, &tps95, &n}) {
			got, _ := json.Marshal(s)
			t.Errorf("speed = %s; want %d samples, TTFT %d/%d, TPS %g/%g", got, n, ttft50, ttft95, tps50, tps95)
		}
	}
	check(u.statsSpeed, 3, 200, 300, 100, 200)
	if u.Models[0].UpstreamModel != "fast" || u.Models[1].UpstreamModel != "slow" || u.Models[2].UpstreamModel != "unknown" {
		t.Fatalf("unexpected model order: %+v", u.Models)
	}
	check(u.Models[0].statsSpeed, 1, 100, 100, 200, 200)
	check(u.Models[1].statsSpeed, 2, 200, 300, 50, 100)
	if u.Models[2].statsSpeed != (statsSpeed{}) {
		t.Errorf("model without a sample got %+v", u.Models[2])
	}
}

func TestStatsSpeedExcluded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*meter.Attempt)
	}{
		{"non_stream", func(a *meter.Attempt) { *a.Stream = false }},
		{"failure", func(a *meter.Attempt) { a.Status = "error" }},
		{"no_first_byte", func(a *meter.Attempt) { a.FirstByteMS = nil }},
		{"no_output", func(a *meter.Attempt) { a.Dims[0].Dim = "input_tokens" }},
		{"zero_output", func(a *meter.Attempt) { a.Dims[0].Quantity = 0 }},
		{"legacy", func(a *meter.Attempt) { a.Stream = nil }},
		{"zero_duration", func(a *meter.Attempt) { a.LatencyMS = *a.FirstByteMS }},
		{"negative_duration", func(a *meter.Attempt) { a.LatencyMS = *a.FirstByteMS - 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			statsSession(t, e)
			stream, ttft := true, int64(200)
			a := meter.Attempt{ConnectionID: "one", UpstreamModel: "model", Status: "ok", Stream: &stream,
				FirstByteMS: &ttft, LatencyMS: 1200, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 100}}}
			tc.change(&a)
			if err := e.g.Ledger.Record(meter.Row{Time: time.Now().Add(-time.Second), RequestID: "one", Attempts: []meter.Attempt{a}}); err != nil {
				t.Fatal(err)
			}
			var result struct{ Upstreams []map[string]json.RawMessage }
			getStats(t, e, "upstreams", "alice", "", 200, &result)
			if len(result.Upstreams) != 1 {
				t.Fatalf("wanted one upstream: %+v", result)
			}
			u := result.Upstreams[0]
			var models []map[string]json.RawMessage
			if err := json.Unmarshal(u["models"], &models); err != nil || len(models) != 1 {
				t.Fatalf("wanted one model: %s (%v)", u["models"], err)
			}
			for _, row := range []map[string]json.RawMessage{u, models[0]} {
				for _, field := range []string{"ttft_p50_ms", "ttft_p95_ms", "output_tps_p50", "output_tps_p95", "speed_samples"} {
					if string(row[field]) != "null" {
						t.Errorf("%s = %q, want explicit null", field, row[field])
					}
				}
			}
		})
	}
}

func TestStatsUnknownNotZeroAndDaily(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return at })
	main := meter.Attempt{ConnectionID: "main", DeploymentID: "one", Status: "ok", HTTPStatus: 200}
	missingUsage := main
	missingPrice := main
	missingPrice.LatencyMS = 20
	missingPrice.Dims = []meter.Dim{{Dim: "input_tokens", PriceStatus: "unknown"}, {Dim: "output_tokens", Cost: 1, Currency: "USD"}}
	free := main
	free.LatencyMS = 50
	free.Dims = []meter.Dim{{Dim: "input_tokens", Currency: "CNY"}, {Dim: "output_tokens", Currency: "CNY"}}
	unconfirmed := free
	unconfirmed.Status = "unknown"
	unconfirmed.LatencyMS = 0
	for i, row := range []meter.Row{
		{Time: at.AddDate(0, 0, -29), Attempts: []meter.Attempt{main}},
		{Time: at.Add(-3 * time.Hour), Attempts: []meter.Attempt{missingUsage}},
		{Time: at.Add(-3 * time.Hour), Attempts: []meter.Attempt{missingUsage}},
		{Time: at.Add(-2 * time.Hour), Attempts: []meter.Attempt{missingPrice}},
		{Time: at.Add(-time.Hour), Attempts: []meter.Attempt{free, unconfirmed}},
		{Time: at, Attempts: []meter.Attempt{main}},
		{Time: at.Add(-time.Hour), ChannelID: "not-an-attempt", Skipped: []meter.SkippedChannel{{ConnectionID: "not-an-attempt"}}},
	} {
		row.RequestID = fmt.Sprint(i)
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	var result struct {
		DailyFrom string          `json:"daily_from"`
		Upstreams []statsUpstream `json:"upstreams"`
	}
	query := url.Values{"from": {at.Add(-3 * time.Hour).Format(time.RFC3339)}, "to": {at.Format(time.RFC3339)}}
	getStats(t, e, "upstreams?"+query.Encode(), "alice", "", 200, &result)
	if len(result.Upstreams) != 1 || result.DailyFrom != "2026-11-06" {
		t.Fatalf("wrong upstreams or daily origin: %+v", result)
	}
	u := result.Upstreams[0]
	wantDaily := [30]int{0: 1, 29: 5}
	if u.ID != "main" || u.Requests != 5 || u.PendingCostRows != 4 || !reflect.DeepEqual(u.Cost, map[string]float64{"USD": 1, "CNY": 0}) ||
		u.P50 == nil || *u.P50 != 20 || u.P95 == nil || *u.P95 != 50 || u.Daily != wantDaily || u.CooldownState != nil {
		t.Fatalf("unknown_not_zero or daily mismatch: %+v", u)
	}
}

func TestStatsReasonsAndBilling(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	for i, tc := range []struct {
		status int
		dims   []meter.Dim
	}{
		{401, nil}, {403, nil}, {429, nil}, {408, nil}, {504, nil}, {503, nil}, {0, nil},
		{429, []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: 1}}},
		{429, []meter.Dim{{Dim: "input_tokens", PriceStatus: "unknown"}}},
	} {
		if err := e.g.Ledger.Record(meter.Row{Time: time.Now().Add(-time.Second), RequestID: fmt.Sprint(i), Attempts: []meter.Attempt{
			{ConnectionID: "a", DeploymentID: "one", Status: "error", HTTPStatus: tc.status, Dims: tc.dims},
			{ConnectionID: "a", DeploymentID: "two", Status: "error", HTTPStatus: tc.status, Dims: tc.dims},
			{ConnectionID: "b", Status: "ok"},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	var flow struct {
		Pairs []statsEdge `json:"pairs"`
	}
	getStats(t, e, "routing", "alice", "", 200, &flow)
	// A 408 refuses like 401, 403 and 429. Nothing confirms the 503.
	want := []statsEdge{{From: "a", To: "b", Count: 9, Unbilled: 4, Billed: 1, Unknown: 4,
		Reasons: map[string]int{"credential_rejected": 2, "rate_limited": 3, "timeout": 2, "5xx": 1, "other": 1}}}
	if !reflect.DeepEqual(flow.Pairs, want) {
		t.Fatalf("routing_flow reasons/billing: got %+v, want %+v", flow.Pairs, want)
	}
}

type statsWriteRecorder struct {
	*httptest.ResponseRecorder
	beforeHeader func()
}

func (r statsWriteRecorder) WriteHeader(code int) {
	r.beforeHeader()
	r.ResponseRecorder.WriteHeader(code)
}

func TestStatsReleasesLocksBeforeResponse(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	s := httptest.NewRecorder()
	setSession(e.g, s, "alice", time.Hour)
	r := httptest.NewRequest(http.MethodGet, "/admin/api/stats/upstreams", nil)
	for _, cookie := range s.Result().Cookies() {
		r.AddCookie(cookie)
	}
	w := statsWriteRecorder{httptest.NewRecorder(), func() {
		if !e.g.channels.mu.TryLock() {
			t.Fatal("channel lock held while writing statistics")
		}
		e.g.channels.mu.Unlock()
		rs := e.g.router()
		if !rs.mu.TryLock() {
			t.Fatal("router lock held while writing statistics")
		}
		rs.mu.Unlock()
	}}
	e.g.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("HTTP %d, want 200: %s", w.Code, w.Body)
	}
}

func TestStatsUnreadableLedger(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	store := e.g.Access.Store()
	if err := e.g.Ledger.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now().Add(-time.Second), RequestID: "stats-corrupted"}); err != nil {
		t.Fatal(err)
	}
	if err := store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE ledger_events SET attempts_json = 'PRIVATE_STATS_MARKER' WHERE request_id = 'stats-corrupted'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"upstreams", "routing"} {
		getStats(t, e, path, "alice", "", 503, nil)
	}
}

type liveStatsResult struct {
	statsRange
	BucketSeconds int64          `json:"bucket_seconds"`
	Overall       []statsBucket  `json:"overall"`
	Upstreams     []liveUpstream `json:"upstreams"`
}

func TestLiveStatsCallerCancellation(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		noReply := left
		noReply.EndedBy = "" // Older records only say who canceled at the request level.
		h.record(1, time.Second, "aborted", at("a", down), at("b", noReply))
		h.record(1, 2*time.Second, "aborted", at("b", left))
		h.record(1, 3*time.Second, "unknown", at("b", noReply))
		h.record(1, 4*time.Second, "ok", at("b", answered))
		recordRequests(t, e, meter.Row{Time: h.now.Add(-5 * time.Second), RequestID: "caller-left", User: "bob", Capability: "model:managed/pool",
			Status: "error", Error: "context canceled", Attempts: []meter.Attempt{at("b", noReply)}})

		checkLiveAndHistory(t, e, statsBucket{Requests: 5, Errors: 2, Failovers: 1}, statsBucket{Requests: 6, Errors: 2, Failovers: 1},
			map[string]statsBucket{"a": {Requests: 1, Errors: 1, Failovers: 1}, "b": {Requests: 5, Errors: 1}})
	})
}

// A complete rejection can be the last call on record if the client leaves
// before the backup is sent. The request ended, but the rejection still counts.
func TestLiveStatsCancellationBetweenCalls(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		rejected := meter.Attempt{Status: "error", HTTPStatus: 429, FailureClass: "rate_limited"}
		recordRequests(t, e, meter.Row{Time: h.now.Add(-time.Second), RequestID: "before-backup", User: "bob", Capability: "model:managed/pool",
			Status: "aborted", Error: "context canceled", Attempts: []meter.Attempt{at("a", rejected)}})
		rejected.EndedBy = meter.EndedByClient
		h.record(1, 2*time.Second, "aborted", at("b", rejected))
		checkLiveAndHistory(t, e, statsBucket{Requests: 2}, statsBucket{Requests: 2, Errors: 1},
			map[string]statsBucket{"a": {Requests: 1, Errors: 1}, "b": {Requests: 1}})
	})
}

// The retrieval handler records an oversized reply as unknown before
// settlement. A cancellation at settlement cannot undo that observation.
func TestLiveStatsCancellationAfterOversizedReply(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		oversized := meter.Attempt{
			Stream: streamFlag(false), Status: "unknown", HTTPStatus: 200,
			RequestLine: "POST https://example.test/v1/embeddings", RepliedMS: new(int64(32)),
			ReplyFormat: "json", ReplyBytes: maxEmbeddingRerankResponseBytes + 1,
		}
		recordRequests(t, e, meter.Row{Time: h.now.Add(-time.Second), RequestID: "after-reply", User: "bob", Capability: "model:managed/pool",
			Status: "aborted", Error: model.ErrAcceptanceUnknown.Error(), Attempts: []meter.Attempt{at("a", oversized)}})
		oversized.EndedBy = meter.EndedByClient
		h.record(1, 2*time.Second, "aborted", at("b", oversized))
		checkLiveAndHistory(t, e, statsBucket{Requests: 2}, statsBucket{Requests: 2, Errors: 1},
			map[string]statsBucket{"a": {Requests: 1, Errors: 1}, "b": {Requests: 1}})
	})
}

// Search records a read error as a stage but does not keep model exchange
// timings. A bad HTTP 200 read in full can precede a canceled settlement.
func TestLiveStatsSearchCancellation(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		statsSession(t, e)
		now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		for _, tc := range []struct{ id, stage string }{{"invalid", ""}, {"interrupted", model.StageReading}} {
			recordRequests(t, e, meter.Row{Time: now.Add(-time.Second), RequestID: tc.id, User: "bob", Capability: access.WebSearch,
				Status: "aborted", Error: model.ErrAcceptanceUnknown.Error(), CostPending: true,
				Attempts: []meter.Attempt{{ID: tc.id, Plugin: tc.id, Status: "unknown", HTTPStatus: 200, FailureStage: tc.stage}}})
		}
		checkLiveAndHistory(t, e, statsBucket{Requests: 2}, statsBucket{Requests: 2, Errors: 1},
			map[string]statsBucket{"plugin:invalid": {Requests: 1, Errors: 1}, "plugin:interrupted": {Requests: 1}})

		// The request itself was canceled in both cases. Only the completed
		// unusable reply belongs in the list of provider failures.
		const query = "type=search&status=provider_failure"
		var got listedRequests
		readAsAdmin(t, e, "audit?"+query, &got)
		if ids := requestIDs(got.Rows); !reflect.DeepEqual(ids, []string{"invalid"}) || got.Matched != 1 || got.Summary.Calls != 1 || got.Summary.Failed != 0 {
			t.Errorf("provider failures %v, matched %d, calls %d, failed requests %d", ids, got.Matched, got.Summary.Calls, got.Summary.Failed)
		}
		csv := limitsResponse(e, http.MethodGet, "/admin/api/audit.csv?"+query, "alice", "", "")
		exported, _ := failureReconciliationCSVRows(t, csv, "request_id")
		if len(exported) != 1 || exported["invalid"] == nil {
			t.Errorf("exported provider failures %v, want only invalid", exported)
		}
		for filter, want := range map[string]int{
			"status=canceled": 2, "cause=canceled": 2,
			"status=unanswered": 0, "cause=provider": 0, "status=failure": 0,
		} {
			var records listedRequests
			readAsAdmin(t, e, "audit?type=search&"+filter, &records)
			if records.Matched != want || len(records.Rows) != want || records.Summary.Stopped != want {
				t.Errorf("%s: %v, matched %d, stopped %d, want %d", filter, requestIDs(records.Rows), records.Matched, records.Summary.Stopped, want)
			}
		}
	})
}

func checkLiveAndHistory(t *testing.T, e *env, requests, attempts statsBucket, want map[string]statsBucket) {
	t.Helper()
	var live struct {
		liveStatsResult
		Requests []statsBucket
	}
	getStats(t, e, "upstreams?window=1m", "alice", "", 200, &live)
	if !reflect.DeepEqual(live.Requests, []statsBucket{requests}) || !reflect.DeepEqual(live.Overall, []statsBucket{attempts}) {
		t.Errorf("requests %+v, want %+v, attempts %+v, want %+v", live.Requests, requests, live.Overall, attempts)
	}
	var history struct{ Upstreams []statsUpstream }
	getStats(t, e, "upstreams?from="+live.From.Format(time.RFC3339)+"&to="+live.To.Format(time.RFC3339), "alice", "", 200, &history)
	gotLive, gotHistory := map[string]statsBucket{}, map[string]statsBucket{}
	for _, u := range live.Upstreams {
		if len(u.Buckets) != 1 {
			t.Fatalf("unexpected buckets for %s: %+v", u.ID, u.Buckets)
		}
		gotLive[u.ID] = u.Buckets[0]
	}
	for _, u := range history.Upstreams {
		gotHistory[u.ID] = statsBucket{Requests: u.Requests, Errors: u.Failed, Failovers: u.FailoversOut}
	}
	if !reflect.DeepEqual(gotLive, want) || !reflect.DeepEqual(gotHistory, want) {
		t.Errorf("live %+v, history %+v, want %+v", gotLive, gotHistory, want)
	}
}

func TestLiveStatsBucketBoundaries(t *testing.T) {
	t.Parallel()
	e := setup(t)
	attachTempSQLiteStore(t, e, true)
	_, _ = addPoolDeployment(t, e, "live", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
	})
	now := time.Now().UTC().Truncate(time.Minute).Add(time.Minute)
	e.g.SetRouterClock(func() time.Time { return now })
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"test"}]}`))
	r.Header.Set("Authorization", "Bearer kb")
	cooling := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(cooling, r)
	e.g.Bus.Wait()
	if cooling.Code != 429 {
		t.Fatalf("seed cooldown: HTTP %d: %s", cooling.Code, cooling.Body)
	}
	statsSession(t, e)
	var coolingID string
	for _, conn := range e.g.listConnections() {
		coolingID = conn.ID
	}
	first := now.Add(-time.Hour)
	boundary := first.Add(time.Minute)
	for i, at := range []time.Time{first.Add(-time.Nanosecond), first, boundary.Add(-time.Nanosecond), boundary, now} {
		if err := e.g.Ledger.Record(meter.Row{Time: at, RequestID: fmt.Sprintf("boundary-%d", i), Attempts: []meter.Attempt{
			{ConnectionID: "a", Status: "error", HTTPStatus: 429}, {ConnectionID: "b", Status: "ok"},
		}}); err != nil {
			t.Fatal(err)
		}
	}
	var got liveStatsResult
	getStats(t, e, "upstreams?window=1h&bucket=1m", "alice", "", 200, &got)
	if !got.From.Equal(first) || !got.To.Equal(now) || got.BucketSeconds != 60 || len(got.Overall) != 60 || len(got.Upstreams) != 3 {
		t.Fatalf("unexpected window or series sizes: %+v", got)
	}
	for i, bucket := range got.Overall {
		var a, b, cooled statsBucket
		switch i {
		case 0:
			a, b = statsBucket{2, 2, 2}, statsBucket{Requests: 2}
		case 1:
			a, b = statsBucket{1, 1, 1}, statsBucket{Requests: 1}
		case 59:
			cooled = statsBucket{Requests: 1, Errors: 1}
		}
		want := statsBucket{a.Requests + b.Requests + cooled.Requests, a.Errors + cooled.Errors, a.Failovers}
		if bucket != want {
			t.Errorf("bucket %d: got %+v, want %+v", i, bucket, want)
		}
		byID := map[string]statsBucket{"a": a, "b": b, coolingID: cooled}
		for _, u := range got.Upstreams {
			if expected, ok := byID[u.ID]; !ok || len(u.Buckets) != 60 || u.Buckets[i] != expected {
				t.Fatalf("unexpected upstream bucket %d for %s", i, u.ID)
			}
			if u.ID == coolingID && (u.CooldownRemainingSeconds == nil || *u.CooldownRemainingSeconds != 60) {
				t.Fatalf("want 60 seconds remaining, got %+v", u.CooldownRemainingSeconds)
			}
		}
	}
}

// 包含 runtime.GC() 与墙钟预算断言，保持串行避免与重型并行用例争抢 CPU。
// 带 race 时空闲机器约 6s，机器繁忙时到过 20s，因此预算留到 60s。
func TestStatsHistoryLargeLedger(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
		t.Fatal(err)
	}
	store := e.g.Access.Store()
	if err := e.g.Ledger.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	const layout = "2006-01-02T15:04:05.000000000Z"
	const budget = 60 * time.Second
	rows := 50000
	if os.Getenv("TOLLARCH_STATS_COMPARE_500K") == "1" {
		rows = 500000
	}
	if err := store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < ?)
		INSERT INTO ledger_events (id,request_id,status,created_at,attempts_json,raw_json)
		SELECT printf('r%d',n),printf('r%d',n),'ok',?, ?, ? FROM seq`, rows, now.Add(-time.Hour).Format(layout),
			`[{"connection_id":"a","status":"ok","latency_ms":10}]`, strings.Repeat("x", 1024))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rows == 500000 {
		start := time.Now()
		events, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{From: now.AddDate(0, 0, -29), To: now})
		if err != nil || len(events) != rows {
			t.Fatalf("baseline read: %d rows, %v", len(events), err)
		}
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		runtime.KeepAlive(events)
		t.Logf("old full-row read: %s, heap in use %.0f MiB", time.Since(start), float64(mem.HeapInuse)/(1<<20))
	}
	runtime.GC()
	start := time.Now()
	var got struct {
		Upstreams []statsUpstream `json:"upstreams"`
	}
	getStats(t, e, "upstreams", "alice", "", 200, &got)
	elapsed := time.Since(start)
	t.Logf("streamed history HTTP: %d rows in %s", rows, elapsed)
	if elapsed > budget || len(got.Upstreams) != 1 || got.Upstreams[0].Requests != rows {
		t.Fatalf("history exceeded %s budget or did not count %d attempts: %s, %+v", budget, rows, elapsed, got)
	}
}

func TestStatsHistoryRangeCap(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	for _, path := range []string{"upstreams", "routing"} {
		getStats(t, e, path+"?from=2026-01-01T00:00:00Z&to=2026-04-01T00:00:00Z", "alice", "", 200, nil)
		getStats(t, e, path+"?from=2026-01-01T00:00:00Z&to=2026-04-01T00:00:00.000000001Z", "alice", "", 400, nil)
		getStats(t, e, path+"?from=2026-04-02T00:00:00Z&to=2026-04-01T00:00:00Z", "alice", "", 400, nil)
	}
}

func TestLiveStatsMemoryStoreSuccessDoesNotFailOver(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	if e.g.Ledger.HasStore() {
		t.Fatal("expected no attached store")
	}
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	if err := e.g.Ledger.Record(meter.Row{Time: now.Add(-time.Second), RequestID: "two-successes", Attempts: []meter.Attempt{
		{ConnectionID: "a", Status: "ok"}, {ConnectionID: "b", Status: "ok"},
	}}); err != nil {
		t.Fatal(err)
	}
	var got liveStatsResult
	getStats(t, e, "upstreams?window=1m", "alice", "", 200, &got)
	if !reflect.DeepEqual(got.Overall, []statsBucket{{Requests: 2}}) || len(got.Upstreams) != 2 {
		t.Fatalf("successful attempts must not count as failovers: %+v", got)
	}
	for _, upstream := range got.Upstreams {
		if !reflect.DeepEqual(upstream.Buckets, []statsBucket{{Requests: 1}}) {
			t.Fatalf("unexpected upstream: %+v", upstream)
		}
	}
	var flow struct {
		Pairs []statsEdge `json:"pairs"`
	}
	getStats(t, e, "routing", "alice", "", 200, &flow)
	if len(flow.Pairs) != 0 {
		t.Fatalf("unexpected failover: %+v", flow.Pairs)
	}
}

func TestLiveStatsEmptyAndCap(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	var got liveStatsResult
	getStats(t, e, "upstreams?window=24h", "alice", "", 200, &got)
	if got.To.Sub(got.From) != 24*time.Hour || len(got.Overall) != 1440 || got.Upstreams == nil || len(got.Upstreams) != 0 {
		t.Fatal("empty 24h window did not return 1440 buckets and an empty upstream array")
	}
	for i, bucket := range got.Overall {
		if bucket != (statsBucket{}) {
			t.Fatalf("empty bucket %d = %+v", i, bucket)
		}
	}
	for _, query := range []string{"window=24h1m", "window=1h&bucket=30s", "window=4m&bucket=3m", "window=1h&from=2026-12-05", "bucket=1m"} {
		getStats(t, e, "upstreams?"+query, "alice", "", 400, nil)
	}
}

func TestStatsLatencyPercentile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ n, p50, p95 int }{{0, 0, 0}, {1, 1, 1}, {2, 1, 2}, {20, 10, 19}, {100, 50, 95}} {
		ms := make([]int64, tc.n)
		for i := range ms {
			ms[i] = int64(i + 1)
		}
		for p, want := range map[int]int{50: tc.p50, 95: tc.p95} {
			t.Run(fmt.Sprintf("n%d/p%d", tc.n, p), func(t *testing.T) {
				got := statsPercentile(ms, p)
				if want == 0 && got == nil {
					return
				}
				if got == nil || *got != int64(want) {
					t.Fatalf("got %v, want rank %d", got, want)
				}
			})
		}
	}
}

func TestModelSpeedReasonsAndTiming(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	stream, plain := true, false
	first := int64(200)
	call := meter.Attempt{Status: "ok", LatencyMS: 2000, Stream: &plain, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 276}}}
	paired := meter.Attempt{Status: "ok", LatencyMS: 1200, FirstByteMS: &first, Stream: &stream, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 80}}}
	channels := make(map[string]Channel)
	count := 0
	record := func(name string, n int, a meter.Attempt) {
		t.Helper()
		a.UpstreamModel, a.ConnectionID, a.DeploymentID = name, "team", name
		channels[name] = Channel{ID: name, PublicModel: name, UpstreamModel: name}
		for range n {
			count++
			row := meter.Row{Time: now.Add(-time.Minute), RequestID: fmt.Sprint(count), Status: a.Status, Capability: "model:managed/" + name, Attempts: []meter.Attempt{a}}
			if err := e.g.Ledger.Record(row); err != nil {
				t.Fatal(err)
			}
		}
	}
	record("plain", 800, call)
	record("short", 19, call)
	record("mixed", 20, call)
	record("mixed", 19, paired)
	record("ready", 40, call)
	record("ready", 20, paired)
	record("few", 7, paired)
	record("usage", 20, meter.Attempt{Stream: &stream, Status: "ok", LatencyMS: 1500, FirstByteMS: &first})
	record("old", 25, meter.Attempt{Status: "ok", LatencyMS: 1250, Dims: call.Dims})
	record("zero", 25, meter.Attempt{Stream: &stream, Status: "ok", LatencyMS: 1200, FirstByteMS: &first, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 0}}})
	record("failed", 25, meter.Attempt{Status: "error", LatencyMS: 60, Stream: &plain})
	// A plain 5xx is recorded as an unknown outcome.
	record("outage", 25, meter.Attempt{Status: "unknown", LatencyMS: 60, Stream: &plain})
	record("hiccup", 25, call)
	record("hiccup", 1, meter.Attempt{Status: "unknown", LatencyMS: 60, Stream: &plain})
	record("refused", 30, meter.Attempt{Status: "error", LatencyMS: 60, Stream: &stream})
	record("refused", 1, call)
	record("silent", 25, meter.Attempt{Status: "ok", LatencyMS: 1200, Stream: &plain, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 0}}})
	record("durations", 1, call)
	record("durations", 2, paired)
	record("durations", 10, meter.Attempt{Status: "error", LatencyMS: 2, Stream: &plain})
	record("durations", 20, meter.Attempt{Status: "ok", LatencyMS: 1, Stream: &plain, Test: true, Dims: call.Dims})
	record("durations", 20, meter.Attempt{Status: "ok", LatencyMS: 0, Stream: &plain, Dims: call.Dims})

	var result struct {
		Upstreams []struct{ Models []map[string]any }
	}
	getStats(t, e, "upstreams", "alice", "", 200, &result)
	byProvider := map[string]map[string]any{}
	for _, row := range result.Upstreams[0].Models {
		byProvider[row["upstream_model"].(string)] = row
	}
	var routes []Channel
	for _, ch := range channels {
		routes = append(routes, ch)
	}
	summaries, _, _, _, _ := e.g.adminModelSummaries(t.Context(), routes, nil, now)
	data, err := json.Marshal(summaries)
	if err != nil {
		t.Fatal(err)
	}
	var byModel map[string]map[string]any
	if err = json.Unmarshal(data, &byModel); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state                  string
		total, average, samples, tps any
	}{
		{"plain", "no_stream", 2000., 138., nil, nil},
		{"short", "no_stream", 2000., nil, nil, nil},
		{"few", "few", 1200., nil, 7., 80.},
		{"mixed", "few", 2000., 138., 19., 80.},
		{"ready", "known", 2000., nil, 20., 80.},
		{"usage", "missing_usage", 1500., nil, nil, nil},
		{"old", "unmeasured", 1250., nil, nil, nil},
		{"zero", "unmeasured", 1200., nil, nil, nil},
		{"failed", "no_success", nil, nil, nil, nil},
		{"outage", "no_success", nil, nil, nil, nil},
		{"hiccup", "no_stream", 2000., 138., nil, nil},
		{"refused", "stream_failed", 2000., nil, nil, nil},
		{"silent", "no_stream", 1200., nil, nil, nil},
		{"durations", "few", 1200., nil, 2., 80.},
	} {
		for resource, rows := range map[string]map[string]map[string]any{"channels": byModel, "upstreams": byProvider} {
			got := rows[tc.name]
			for field, want := range map[string]any{"speed_status": tc.state, "total_p50_ms": tc.total, "non_stream_tps_p50": tc.average, "speed_samples": tc.samples, "output_tps_p50": tc.tps} {
				if got[field] != want {
					t.Errorf("%s %s %s = %v, want %v", resource, tc.name, field, got[field], want)
				}
			}
		}
	}
}
