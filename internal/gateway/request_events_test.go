package gateway

import (
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestRequestEventsAccess(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	for _, profile := range []string{"", "selfhost"} {
		e.g.Cfg.Profile = profile
		getStats(t, e, "events", "", "", 401, nil)
		getStats(t, e, "events", "bob", "", 403, nil)
		getStats(t, e, "events", "", "kb", 403, nil)
		getStats(t, e, "events", "", "ka", 403, nil)
		getStats(t, e, "events", "alice", "ka", 403, nil)
		var got map[string]any
		getStats(t, e, "events", "alice", "", 200, &got)
		if got["events"] == nil || got["alerts"] == nil || got["as_of"] == nil || got["truncated"] != false {
			t.Fatalf("expected empty snapshot: %+v", got)
		}
	}
}

func TestRequestEventsSwitch(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":{"message":"PRIVATE_STATS_MARKER"}}`)
	})
	backup := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	id, _ := protocolRequest(t, e, string(chatAPI), "pool", "kb", false)
	var got requestEvents
	getStats(t, e, "events", "alice", "", 200, &got)
	if len(got.Alerts) != 1 || got.Alerts[0].State != HealthCooldown || got.Alerts[0].Name != "provider-a" ||
		got.Alerts[0].MembersAffected || got.Alerts[0].RemainingSeconds <= 0 || len(got.Events) != 1 {
		t.Fatalf("expected cooldown with standby and one event: %+v", got)
	}
	ev := got.Events[0]
	if ev.RequestID != id || ev.Model != "pool" || ev.Kind != "failover" || ev.Status != "ok" ||
		len(ev.Attempts) != 2 || ev.Attempts[0].HTTPStatus != 429 || ev.Attempts[0].Name != "provider-a" ||
		ev.Attempts[1].HTTPStatus != 200 || ev.Attempts[1].Name != "provider-b" ||
		ev.Pending || len(ev.Cost) != 1 || math.Abs(ev.Cost["USD"]-0.000018) > 1e-12 {
		t.Fatalf("incorrect switch or single request total: %+v", ev)
	}
	if ev.Cause != "" {
		t.Fatalf("a request that succeeded after a switch has no failure cause: %q", ev.Cause)
	}
	if primary.Load() != 1 || backup.Load() != 1 || len(mustLedgerRecent(t, e.g.Ledger, "bob", 10)) != 1 {
		t.Fatal("reading events must not replay or record the request")
	}
}

func TestRequestEventsRefused(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	hits, _ := limitsModelUpstream(t, e, true)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1}]}`, 200)
	blocked := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
	_, probes := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(401)
	})
	probe := limitsRequest(t, e, "POST", "/admin/api/channels/a/probe", "alice", "", "{}", 502)
	var got requestEvents
	getStats(t, e, "events", "alice", "", 200, &got)
	byID := map[string]requestEvent{}
	for _, event := range got.Events {
		byID[event.RequestID] = event
	}
	denied := byID[blocked.Header().Get("X-Tollarch-Request-Id")]
	failed := byID[probe.Header().Get("X-Tollarch-Request-Id")]
	if hits.Load() != 0 || !denied.Unbilled || denied.Pending || !failed.Unbilled || failed.Pending || denied.Kind != "quota" || denied.Status != "denied" || denied.Attempts == nil || len(denied.Attempts) != 0 ||
		probes.Load() != 1 || failed.Kind != "probe" || failed.Status != "error" || failed.Model != "pool" {
		t.Fatalf("refusal or probe misclassified: %+v", got)
	}
	// The status page explains a failure with the gateway's cause.
	if denied.Cause != causeLimit || failed.Cause != causeKeyInvalid {
		t.Fatalf("causes: refused %q, probe %q", denied.Cause, failed.Cause)
	}
}

func TestRequestEventsBounded(t *testing.T) {
	t.Parallel()
	e := setup(t)
	statsSession(t, e)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	record := func(row meter.Row) {
		t.Helper()
		if row.Time.IsZero() {
			row.Time = now
		}
		if row.Capability == "" {
			row.Capability = "model:m"
		}
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	record(meter.Row{RequestID: "old", Time: now.Add(-24*time.Hour - time.Second), Status: "error"})
	record(meter.Row{RequestID: "future", Time: now.Add(time.Second), Status: "error"})
	record(meter.Row{RequestID: "other", Capability: "mcp:m", Status: "error"})
	record(meter.Row{RequestID: "probe-ok", Capability: "channel:probe/x", Status: "ok"})
	record(meter.Row{Status: "error"})
	record(meter.Row{RequestID: "pending", Status: "pending"})
	record(meter.Row{RequestID: "retry", Status: "ok", Attempts: []meter.Attempt{{ConnectionID: "a", Status: "error"}, {ConnectionID: "a", Status: "ok"}}})
	record(meter.Row{RequestID: "skipped", Status: "ok", Skipped: []meter.SkippedChannel{{ConnectionID: "a"}}, Attempts: []meter.Attempt{{ConnectionID: "b", Status: "ok"}}})
	record(meter.Row{RequestID: "denied", Status: "denied", Error: "not entitled: PRIVATE_STATS_MARKER"})
	record(meter.Row{RequestID: "unknown", Status: "unknown", Key: "PRIVATE_STATS_MARKER", Attempts: []meter.Attempt{
		{SupplierName: "vendor", Status: "unknown", ProviderRequestID: "PRIVATE_STATS_MARKER", LatencyMS: 37},
	}})
	record(meter.Row{RequestID: "boundary", Status: "error", Time: now.Add(-24 * time.Hour)})
	var got requestEvents
	getStats(t, e, "events", "alice", "", 200, &got)
	if len(got.Events) != 3 || got.Truncated || got.Events[0].Kind != "denied" || got.Events[2].RequestID != "boundary" {
		t.Fatalf("wrong window, order or classification: %+v", got)
	}
	unknown := got.Events[1]
	if unknown.Status != "unknown" || unknown.Kind != "failure" || !unknown.Pending || unknown.Cost == nil || len(unknown.Cost) != 0 ||
		len(unknown.Attempts) != 1 || unknown.Attempts[0] != (eventAttempt{Name: "vendor", Status: "unknown", LatencyMS: 37}) {
		t.Fatalf("wrong pending cost or attempt: %+v", unknown)
	}
	for i := 97; i >= 1; i-- {
		record(meter.Row{Time: now.Add(-time.Duration(i) * time.Minute), RequestID: fmt.Sprint(i), Status: "error"})
	}
	for i := range 101 {
		record(meter.Row{RequestID: fmt.Sprintf("ordinary-%d", i), Status: "ok"})
	}
	getStats(t, e, "events", "alice", "", 200, &got)
	if len(got.Events) != 100 || got.Truncated || got.Events[99].RequestID != "boundary" {
		t.Fatal("only matching events count toward truncation")
	}
	record(meter.Row{RequestID: "additional", Status: "denied", Error: "quota exhausted: input_tokens 8/8 per day"})
	getStats(t, e, "events", "alice", "", 200, &got)
	if len(got.Events) != 100 || !got.Truncated || got.Events[0].Kind != "quota" || got.Events[99].RequestID != "97" {
		t.Fatal("expected newest 100 events with deterministic request ID tie break")
	}
}

func TestRequestEventsUnavailable(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	if _, err := e.g.Access.SQLiteStore().DB().Exec("DROP TABLE ledger_events"); err != nil {
		t.Fatal(err)
	}
	getStats(t, e, "events", "alice", "", 503, nil)
}

// The primary was contacted, but a new quota can prevent the standby attempt.
func TestRequestEventsQuotaBeforeStandby(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	entered, release := make(chan struct{}, 1), make(chan struct{})
	primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		select {
		case <-release:
			w.WriteHeader(http.StatusTooManyRequests)
		case <-r.Context().Done():
		}
	})
	backup := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	done := startPoolLimitCall(t, e, entered)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":0}]}`, 200)
	close(release)
	w := <-done
	e.g.Bus.Wait()
	if w.Code != 402 || primary.Load() != 1 || backup.Load() != 0 {
		t.Fatalf("expected quota block before standby, got %d, attempts %d/%d", w.Code, primary.Load(), backup.Load())
	}
	var got requestEvents
	getStats(t, e, "events", "alice", "", 200, &got)
	if len(got.Events) != 1 {
		t.Fatalf("expected one event: %+v", got)
	}
	ev := got.Events[0]
	if ev.Kind != "quota" || ev.Status != "error" || !ev.Unbilled || ev.Pending || len(ev.Attempts) != 1 || ev.Attempts[0].HTTPStatus != 429 {
		t.Fatalf("quota block must preserve the primary attempt, whose HTTP 429 costs nothing: %+v", ev)
	}
}

func TestRequestEventsStoredOrdering(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "events.sqlite")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.g.Access.Close() })
	st := e.g.Access.SQLiteStore()
	if err := e.g.Ledger.AttachStore(st); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	const layout = "2006-01-02T15:04:05.000000000Z"
	previous := 0
	const every = 5
	for _, matches := range []int{25, 100, 101, 250} {
		n := matches * every
		// Newer successes precede every failure. The failures all share
		// a timestamp and the time index returns them in reverse ID order.
		_, err := st.DB().Exec(`
			WITH RECURSIVE seq(i) AS (SELECT ? UNION ALL SELECT i+1 FROM seq WHERE i < ?),
			samples AS (SELECT i, i%?=0 AS failed FROM seq)
			INSERT INTO ledger_events (id,request_id,capability,status,created_at,attempts_json,raw_json)
			SELECT printf('id-%06d',i), printf('mock-%06d',i), 'model:x',
				CASE WHEN failed THEN 'error' ELSE 'ok' END,
				CASE WHEN failed THEN ? ELSE ? END,
				CASE WHEN failed THEN '[{"status":"error"}]' ELSE '[{"status":"ok"}]' END, ?
			FROM samples`, previous+1, n, every, now.Add(-24*time.Hour).Format(layout), now.Format(layout), strings.Repeat("x", 1024))
		if err != nil {
			t.Fatal(err)
		}
		previous = n
		var got requestEvents
		getStats(t, e, "events", "alice", "", 200, &got)
		if len(got.Events) != min(matches, 100) || got.Truncated != (matches > 100) {
			t.Fatalf("%d rows: got %d events, truncated=%t", n, len(got.Events), got.Truncated)
		}
		for i, event := range got.Events {
			if event.RequestID != fmt.Sprintf("mock-%06d", (i+1)*every) || event.Kind != "failure" {
				t.Fatalf("%d rows: event %d = %+v", n, i, event)
			}
		}
	}
}

func TestRequestEventsStoredCosts(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	zero, legacyAmount := int64(0), int64(810000)
	for _, row := range []meter.Row{
		{Time: now, RequestID: "free", Capability: "model:x", Status: "denied", Microdollars: &zero, Currency: "EUR", PriceSource: "rate_card"},
		{Time: now, RequestID: "multi-dims", Capability: "model:x", Status: "error", Microdollars: &legacyAmount,
			Currency: "USD", PriceSource: "dims", Dims: []meter.Dim{{Currency: "EUR", Cost: 0.75}}},
		{Time: now, RequestID: "partial", Capability: "model:y", Status: "failed", Dims: []meter.Dim{
			{Currency: "USD", Cost: 0.25}, {Currency: "EUR", Cost: 0.5}, {PriceStatus: "unknown"},
		}},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	var got requestEvents
	getStats(t, e, "events", "alice", "", 200, &got)
	if len(got.Events) != 3 {
		t.Fatalf("got %+v", got)
	}
	free, legacy, partial := got.Events[0], got.Events[1], got.Events[2]
	// A refusal sent nothing, so it reads "not billed" as in My usage; its recorded zero stays.
	if v, ok := free.Cost["EUR"]; !ok || math.Abs(v) > 1e-12 || !free.Unbilled || free.Pending || free.Kind != "denied" {
		t.Fatalf("recorded zero lost: %+v", free)
	}
	if len(legacy.Cost) != 1 || math.Abs(legacy.Cost["EUR"]-0.75) > 1e-12 {
		t.Fatalf("legacy total must come from billed dimensions: %+v", legacy)
	}
	if !partial.Pending || partial.Unbilled || len(partial.Cost) != 2 || math.Abs(partial.Cost["USD"]-0.25) > 1e-12 || math.Abs(partial.Cost["EUR"]-0.5) > 1e-12 {
		t.Fatalf("known costs or pending flag lost: %+v", partial)
	}
}

func TestRequestEventsInvalidSnapshot(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	for _, id := range []string{"older", "newer"} {
		at := now
		if id == "older" {
			at = at.Add(-time.Minute)
		}
		if err := e.g.Ledger.Record(meter.Row{Time: at, RequestID: id, Capability: "model:x", Status: "error"}); err != nil {
			t.Fatal(err)
		}
	}
	older := now.Add(-time.Minute).Format("2006-01-02T15:04:05.000000000Z")
	for _, tc := range []struct{ dims, attempts, created string }{
		{"PRIVATE_STATS_MARKER", "[]", older},
		{"[]", "PRIVATE_STATS_MARKER", older},
		{"[]", "[]", older + "PRIVATE_STATS_MARKER"},
	} {
		_, err := e.g.Access.SQLiteStore().DB().Exec(`
			UPDATE ledger_events SET dims_json=?, attempts_json=?, created_at=? WHERE request_id='older'`,
			tc.dims, tc.attempts, tc.created)
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]map[string]string
		getStats(t, e, "events", "alice", "", 503, &body)
		if len(body) != 1 || body["error"]["type"] != "ledger_unavailable" {
			t.Fatalf("partial event snapshot: %+v", body)
		}
	}
}

// The list names who asked and with which client. A database once returned
// neither, although the documentation and the page have them.
func TestRequestEventsNameTheCaller(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		statsSession(t, e)
		e.g.Cfg.Users["bob"] = config.User{Name: "Robin Example", Groups: []string{"eng"}}
		now := e.g.router().nowTime()
		account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: "Night build", Owner: "alice", Groups: []string{"eng"}}, access.AuditEvent{Actor: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		kind := access.PrincipalKindService
		row := func(id, user, client string, kind *string) meter.Row {
			return meter.Row{Time: now.Add(-time.Minute), RequestID: id, User: user, PrincipalKind: kind, Client: client, Capability: "model:pool", RequestedModel: "pool", Status: "error",
				Attempts: []meter.Attempt{{ID: "a", ConnectionID: "a", Status: "error", HTTPStatus: 502}}}
		}
		recordRequests(t, e, row("member", "bob", "codex", nil), row("service", account.ID, "claude-code", &kind), row("left", "zoe", "", nil))
		var got struct{ Events []map[string]any }
		getStats(t, e, "events", "alice", "", 200, &got)
		events := map[string]map[string]any{}
		for _, ev := range got.Events {
			events[ev["request_id"].(string)] = ev
		}
		want := func(id string, fields map[string]any) {
			t.Helper()
			for key, value := range fields {
				if !reflect.DeepEqual(events[id][key], value) {
					t.Errorf("%s: %s is %v, not %v", id, key, events[id][key], value)
				}
			}
		}
		want("member", map[string]any{"user": "bob", "user_name": "Robin Example", "client": "codex", "service_account": nil})
		// Nobody has this ID any more, so the page can say that instead of showing it.
		want("left", map[string]any{"user": "zoe", "user_name": nil, "client": nil, "service_account": nil})
		want("service", map[string]any{"user": account.ID, "user_name": nil, "client": "claude-code", "service_account": map[string]any{"name": "Night build"}})
		getStats(t, e, "events", "bob", "", 403, nil)
	})
}
