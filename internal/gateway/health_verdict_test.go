package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func TestFailureRateLevels(t *testing.T) {
	for _, tc := range []struct {
		requests, failures int
		level, state       string
	}{
		{0, 0, "", "insufficient_samples"},
		{19, 19, "", "insufficient_samples"},
		{20, 0, supplierWorking, "healthy"},
		{100, 4, supplierWorking, "healthy"},
		{20, 1, supplierWarning, supplierWarning}, // exactly 5%
		{100, 19, supplierWarning, supplierWarning},
		{20, 4, supplierDegraded, supplierDegraded}, // exactly 20%
	} {
		if level, state := failureLevel(tc.requests, tc.failures), rateState(tc.requests, tc.failures); level != tc.level || state != tc.state {
			t.Errorf("%d of %d: %q, %q", tc.failures, tc.requests, level, state)
		}
	}
}

// One rule says what a call showed about the provider.
func TestWhatACallShows(t *testing.T) {
	for name, tc := range map[string]struct {
		attempt  meter.Attempt
		canceled bool
		want     callResult
	}{
		"answered":                        {meter.Attempt{Status: "ok", HTTPStatus: 200}, false, callAnswered},
		"answered before the client left": {meter.Attempt{Status: "ok", HTTPStatus: 200}, true, callAnswered},
		"server error":                    {meter.Attempt{Status: "error", HTTPStatus: 502}, false, callFailed},
		"rate limit":                      {meter.Attempt{Status: "error", HTTPStatus: 429}, false, callFailed},
		"rejected key":                    {meter.Attempt{Status: "error", HTTPStatus: 401}, false, callFailed},
		"no balance, sent as 400":         {meter.Attempt{Status: "error", HTTPStatus: 400, FailureClass: "balance_exhausted"}, false, callFailed},
		"not reached":                     {meter.Attempt{Status: "error", FailureStage: model.StageConnect}, false, callFailed},
		"broke off":                       {meter.Attempt{Status: "unknown", HTTPStatus: 200, FailureStage: model.StageReading, EndedBy: meter.EndedByProvider}, false, callFailed},
		"timeout":                         {meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply, EndedBy: meter.EndedByGateway}, false, callFailed},
		"unusable answer":                 {meter.Attempt{Status: "error", HTTPStatus: 200}, false, callFailed},
		"nothing recorded":                {meter.Attempt{Status: "error"}, false, callFailed},
		"invalid request":                 {meter.Attempt{Status: "error", HTTPStatus: 400}, false, callSilent},
		"too long":                        {meter.Attempt{Status: "error", HTTPStatus: 400, FailureClass: "context_too_long"}, false, callSilent},
		"refused content":                 {meter.Attempt{Status: "error", HTTPStatus: 400, FailureClass: "content_refused"}, false, callSilent},
		"never left the gateway":          {meter.Attempt{Status: "error", FailureStage: model.StageNotSent}, false, callSilent},
		"ended by the client":             {meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply, EndedBy: meter.EndedByClient}, false, callSilent},
		"left after a complete 429":       {meter.Attempt{Status: "error", HTTPStatus: 429, FailureClass: "rate_limited"}, true, callFailed},
		"left while reading a 429":        {meter.Attempt{Status: "error", HTTPStatus: 429, EndedBy: meter.EndedByClient}, true, callSilent},
		"left after provider hung up":     {meter.Attempt{Status: "unknown", FailureStage: model.StageReading, EndedBy: meter.EndedByProvider}, true, callFailed},
		"left after gateway timeout":      {meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply, EndedBy: meter.EndedByGateway}, true, callFailed},
		"old interrupted reply":           {meter.Attempt{Status: "error", HTTPStatus: 502, FailureStage: model.StageReading}, true, callSilent},
		"left after connection failed":    {meter.Attempt{Status: "error", FailureStage: model.StageConnect}, true, callFailed},
		"left during connection":          {meter.Attempt{Status: "error", FailureStage: model.StageConnect, EndedBy: meter.EndedByClient}, true, callSilent},
		"left after DNS failed":           {meter.Attempt{Status: "error", FailureStage: model.StageDNS}, true, callFailed},
		"left after a 200 refusal":        {meter.Attempt{Status: "error", HTTPStatus: 200, FailureClass: "rate_limited"}, true, callFailed},
		"left after a 400 refusal":        {meter.Attempt{Status: "error", HTTPStatus: 400, FailureClass: "content_refused"}, true, callSilent},
		"left before dispatch":            {meter.Attempt{Status: "error", FailureStage: model.StageNotSent}, true, callSilent},
		"left after unusable reply":       {meter.Attempt{Status: "error", HTTPStatus: 200, RepliedMS: new(int64(32)), ReplyFormat: "other", ReplyBytes: 64, ClientProtocol: "responses", RequestLine: "POST https://example.test/v1/responses"}, true, callFailed},
		"left during old 200 stream":      {meter.Attempt{Status: "unknown", HTTPStatus: 200, RepliedMS: new(int64(30)), FailureStage: model.StageReading}, true, callSilent},
		"left after recorded timeout":     {meter.Attempt{Status: "error", TimedOut: true, FailureStage: model.StageNoReply}, true, callFailed},
		"left after just headers":         {meter.Attempt{Status: "unknown", HTTPStatus: 200, RepliedMS: new(int64(30))}, true, callSilent},
		"old error, only headers":         {meter.Attempt{Status: "error", HTTPStatus: 200, RepliedMS: new(int64(30))}, true, callSilent},
		"old stream, no stage":            {meter.Attempt{Status: "unknown", HTTPStatus: 200, RepliedMS: new(int64(30)), ReplyFormat: "stream"}, true, callSilent},
		"old reply with no bytes":         {meter.Attempt{Status: "error", HTTPStatus: 200, RepliedMS: new(int64(30)), ReplyFormat: "empty"}, true, callSilent},
		"old reply, only a prefix":        {meter.Attempt{Status: "error", HTTPStatus: 200, RepliedMS: new(int64(30)), ReplyFormat: "other", ReplyBytes: 5}, true, callSilent},
		"left after a failed event":       {meter.Attempt{Status: "error", HTTPStatus: 200, RepliedMS: new(int64(30)), ReplyFormat: "stream", ReplyBytes: 124, ClientProtocol: "responses", RequestLine: "POST https://example.test/v1/responses"}, true, callFailed},
		"left during a stream":            {meter.Attempt{Status: "error", HTTPStatus: 200, RepliedMS: new(int64(30)), ReplyFormat: "stream", ReplyBytes: 124, ClientProtocol: "responses", RequestLine: "POST https://example.test/v1/responses", EndedBy: meter.EndedByClient}, true, callSilent},
		"interrupted 200 reply":           {meter.Attempt{Status: "unknown", HTTPStatus: 200, RepliedMS: new(int64(30)), ReplyFormat: "stream", ReplyBytes: 124, ClientProtocol: "responses", RequestLine: "POST https://example.test/v1/responses"}, true, callSilent},
		"an old canceled request":         {meter.Attempt{Status: "error", FailureStage: model.StageNoReply}, true, callSilent},
	} {
		if got := resultOf(tc.attempt, tc.canceled); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func readAsAdmin(t *testing.T, e *env, path string, into any) {
	t.Helper()
	w := limitsResponse(e, http.MethodGet, "/admin/api/"+path, "alice", "", "")
	if err := json.Unmarshal(w.Body.Bytes(), into); w.Code != http.StatusOK || err != nil {
		t.Fatalf("GET %s = %d %v %s", path, w.Code, err, w.Body)
	}
}

// healthAnswers reads the verdict everywhere it is shown.
func healthAnswers(t *testing.T, e *env) map[string]healthVerdict {
	t.Helper()
	out := map[string]healthVerdict{}
	for _, path := range []string{"channels", "stats/flows?window=30d", "stats/events"} {
		var got struct {
			V healthVerdict `json:"health_verdict"`
		}
		readAsAdmin(t, e, path, &got)
		out[path] = got.V
	}
	return out
}

// oneVerdict fails unless every answer has the same verdict.
func oneVerdict(t *testing.T, e *env) healthVerdict {
	t.Helper()
	answers := healthAnswers(t, e)
	first := answers["channels"]
	for path, v := range answers {
		if !reflect.DeepEqual(v, first) {
			t.Fatalf("%s says\n%+v\nand channels says\n%+v", path, v, first)
		}
	}
	return first
}

func (v healthVerdict) of(t *testing.T, id string) providerHealth {
	t.Helper()
	i := slices.IndexFunc(v.Providers, func(p providerHealth) bool { return p.Connection == id })
	if i < 0 {
		t.Fatalf("no verdict on %s: %+v", id, v.Providers)
	}
	return v.Providers[i]
}

type healthRows struct {
	t    *testing.T
	e    *env
	now  time.Time
	next int
}

// healthEnv has the accounts a and b with one model each, and a clock that stands.
func healthEnv(t *testing.T, e *env) *healthRows {
	t.Helper()
	for _, id := range []string{"a", "b"} {
		addPoolDeployment(t, e, id, chatAPI, 10, poolReply(chatAPI))
	}
	statsSession(t, e)
	h := &healthRows{t: t, e: e, now: time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)}
	e.g.SetRouterClock(func() time.Time { return h.now })
	return h
}

func at(account string, a meter.Attempt) meter.Attempt {
	a.ConnectionID, a.DeploymentID, a.LatencyMS = account, account, 100
	if a.UpstreamModel == "" {
		a.UpstreamModel = account + "-deployment"
	}
	return a
}

// record adds n requests, the first one at that age and each next one a second older.
func (h *healthRows) record(n int, age time.Duration, status string, attempts ...meter.Attempt) {
	h.t.Helper()
	for i := range n {
		h.next++
		recordRequests(h.t, h.e, meter.Row{Time: h.now.Add(-age - time.Duration(i)*time.Second), RequestID: fmt.Sprintf("h-%04d", h.next), User: "bob",
			Capability: "model:managed/pool", RequestedModel: "pool", Status: status, Attempts: attempts})
	}
}

var (
	answered = meter.Attempt{Status: "ok", HTTPStatus: 200}
	down     = meter.Attempt{Status: "error", HTTPStatus: 502, FailureClass: "overloaded"}
	refused  = meter.Attempt{Status: "error", HTTPStatus: 400}
	left     = meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply, EndedBy: meter.EndedByClient}
)

func earlier(a meter.Attempt) meter.Attempt { a.UpstreamModel = "earlier-model"; return a }

// listed counts the request records that a link of the console opens.
func listed(t *testing.T, e *env, v healthVerdict, more url.Values) int {
	t.Helper()
	q := url.Values{"status": {statusProviderFailure}, "type": {"model"}, "from": {v.From.Format(time.RFC3339Nano)}, "to": {v.To.Format(time.RFC3339Nano)}}
	for key, values := range more {
		q[key] = values
	}
	got := listRequests(t, e, q.Encode())
	if got.Matched != got.Summary.Calls {
		t.Fatalf("the list and its summary differ: %+v", got)
	}
	return got.Matched
}

func TestOneVerdictOnEveryProvider(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		h.record(28, time.Hour, "ok", at("a", answered))
		h.record(12, 2*time.Hour, "ok", at("a", down), at("b", answered)) // another provider answered these
		h.record(10, 3*time.Hour, "aborted", at("a", left))
		h.record(5, 4*time.Hour, "error", at("a", refused))
		h.record(3, 5*time.Hour, "denied")
		h.record(1, 6*time.Hour, "pending", at("a", down))
		h.record(30, 25*time.Hour, "error", at("b", down)) // over a day ago
		recordRequests(t, e, meter.Row{Time: h.now.Add(-7 * time.Hour), RequestID: "test", User: "alice", Capability: meter.ProbeCapability + "a", RequestedModel: "pool",
			Status: "error", Attempts: []meter.Attempt{at("a", meter.Attempt{Status: "error", HTTPStatus: 502, Test: true})}})

		v := oneVerdict(t, e)
		if v.State != supplierDegraded || !v.Reachable || !v.To.Equal(h.now) || !v.From.Equal(h.now.Add(-24*time.Hour)) || v.UnsentRequests != 3 {
			t.Fatalf("overall %+v", v)
		}
		a, b := v.Providers[0], v.Providers[1]
		if a.Connection != "a" || a.Name != "provider-a" || a.State != supplierDegraded || a.Requests != 40 || a.Failures != 12 || a.FailureRate != 0.3 ||
			a.TopCause != causeOverloaded || a.TopCauseCount != 12 || a.P50 == nil || *a.P50 != 100 || a.Models != 1 || a.Failing != 0 {
			t.Fatalf("a: %+v", a)
		}
		if b.State != supplierWorking || b.Requests != 12 || b.Failures != 0 || b.P50 != nil {
			t.Fatalf("b: %+v", b)
		}
		// Every count opens exactly the requests that it counts.
		if n := listed(t, e, v, url.Values{"account": {"a"}}); n != a.Failures {
			t.Errorf("a opens %d requests, not %d", n, a.Failures)
		}
		if n := listed(t, e, v, url.Values{"account": {"a"}, "provider_model": {"a-deployment"}}); n != a.Failures {
			t.Errorf("the model of a opens %d requests, not %d", n, a.Failures)
		}
		if n := listed(t, e, v, url.Values{"account": {"a"}, "provider_model": {"other"}}); n != 0 {
			t.Errorf("another model opens %d requests", n)
		}
		if n := listed(t, e, v, url.Values{"account": {"b"}}); n != 0 {
			t.Errorf("b opens %d requests", n)
		}
		if n := listed(t, e, v, nil); n != v.ProviderFailures || n != 12 {
			t.Errorf("all providers open %d requests, not %d", n, v.ProviderFailures)
		}
	})
}

func TestTheOverallVerdictIsTheWorstProvider(t *testing.T) {
	for name, tc := range map[string]struct {
		record func(*healthRows)
		state  string
		a, b   string
	}{
		"nothing sent": {func(h *healthRows) { h.record(50, time.Hour, "denied") }, "insufficient_samples", supplierUntested, supplierUntested},
		"all answered": {func(h *healthRows) {
			h.record(20, time.Hour, "ok", at("a", answered))
			h.record(1, time.Hour, "ok", at("b", answered))
		}, "healthy", supplierWorking, supplierWorking},
		"exactly 5 percent": {func(h *healthRows) {
			h.record(19, time.Hour, "ok", at("a", answered))
			h.record(1, 2*time.Hour, "error", at("a", down))
		}, supplierWarning, supplierWarning, supplierUntested},
		"members canceled 10 of 40": {func(h *healthRows) {
			h.record(30, time.Hour, "ok", at("a", answered))
			h.record(10, 2*time.Hour, "aborted", at("a", left))
		}, "healthy", supplierWorking, supplierUntested},
		"an outage 20 days ago": {func(h *healthRows) {
			h.record(60, time.Hour, "ok", at("a", answered))
			h.record(30, 20*24*time.Hour, "error", at("a", down))
		}, "healthy", supplierWorking, supplierUntested},
		// The latest three failed: that needs no rate.
		"it stopped answering": {func(h *healthRows) {
			h.record(3, time.Minute, "error", at("a", down))
			h.record(500, time.Hour, "ok", at("a", answered))
		}, supplierFailing, supplierFailing, supplierUntested},
		// Neither has enough requests, both together do.
		"few requests at each": {func(h *healthRows) {
			for _, id := range []string{"a", "b"} {
				h.record(8, time.Hour, "ok", at(id, answered))
				h.record(4, 2*time.Hour, "error", at(id, down))
			}
		}, supplierDegraded, supplierWorking, supplierWorking},
		"the last test failed two weeks ago": {func(h *healthRows) {
			h.record(1, 14*24*time.Hour, "error", at("b", meter.Attempt{Status: "error", HTTPStatus: 400, Test: true}))
			h.record(20, time.Hour, "ok", at("a", answered))
		}, supplierFailing, supplierWorking, supplierFailing},
		// The model that a has now was never called, but a failed all the same.
		"the model that failed was replaced": {func(h *healthRows) {
			h.record(30, time.Hour, "error", at("a", earlier(down)))
			h.record(30, time.Hour, "ok", at("b", answered))
		}, supplierDegraded, supplierDegraded, supplierWorking},
		"the model that worked was replaced": {func(h *healthRows) {
			h.record(30, time.Hour, "ok", at("a", earlier(answered)))
			h.record(30, time.Hour, "ok", at("b", answered))
		}, "healthy", supplierUntested, supplierWorking},
		"the last model was removed": {func(h *healthRows) {
			h.record(30, time.Hour, "error", at("a", down))
			h.record(30, time.Hour, "ok", at("b", answered))
			h.e.g.channels.rows = slices.DeleteFunc(slices.Clone(h.e.g.channels.rows), func(c Channel) bool { return c.ConnectionID == "a" })
		}, supplierDegraded, supplierDegraded, supplierWorking},
	} {
		t.Run(name, func(t *testing.T) {
			h := healthEnv(t, setup(t))
			tc.record(h)
			v := oneVerdict(t, h.e)
			if v.State != tc.state || v.of(t, "a").State != tc.a || v.of(t, "b").State != tc.b {
				t.Errorf("%s, a %s, b %s; want %s, %s, %s", v.State, v.of(t, "a").State, v.of(t, "b").State, tc.state, tc.a, tc.b)
			}
		})
	}
}

// A model that fails often is not hidden by the traffic of the others.
func TestTheWorstModelDecides(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	rowAccount(t, e, admin, "rows", "https://provider.example/v1")
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	h := &healthRows{t: t, e: e, now: now}
	call := func(route, model string, a meter.Attempt) meter.Attempt {
		a.ConnectionID, a.DeploymentID, a.UpstreamModel = "rows", "rows-"+route, model
		return a
	}
	h.record(500, time.Hour, "ok", call("a-chat", "model-a", answered))
	h.record(12, time.Hour, "ok", call("b-chat", "model-b", answered))
	h.record(8, 2*time.Hour, "error", call("b-chat", "model-b", down))
	var got struct {
		V healthVerdict `json:"health_verdict"`
		supplierDirectory
	}
	code, _, raw := e.doAdminCookie(http.MethodGet, "/admin/api/channels", admin, nil)
	if err := json.Unmarshal([]byte(raw), &got); code != http.StatusOK || err != nil {
		t.Fatal(code, err)
	}
	a := got.V.of(t, "rows")
	if got.V.State != supplierDegraded || a.State != supplierDegraded || a.Requests != 520 || a.Failures != 8 || a.WorstModel == nil ||
		a.WorstModel.Model != "model-b" || a.WorstModel.UpstreamModel != "model-b" || a.WorstModel.Requests != 20 || a.WorstModel.Failures != 8 {
		t.Fatalf("%s, account %+v, model %+v", got.V.State, a, a.WorstModel)
	}
	// The models read the same.
	if s := got.of(t, "rows", "model-b"); s.Status != supplierDegraded || s.Recent == nil || s.Recent.Failures != 8 {
		t.Errorf("the model reads %s, %+v", s.Status, s.Recent)
	}
	if s := got.of(t, "rows", "model-a"); s.Status != supplierWorking {
		t.Errorf("the other model reads %s", s.Status)
	}
}

// A provider of the configuration file has no account and no tests. Its requests count all the same.
func TestAProviderOfTheConfigurationFileIsJudged(t *testing.T) {
	h := healthEnv(t, setup(t))
	id := ""
	for _, m := range h.e.g.plugins {
		if m.Kind == "model" {
			id = m.ID
		}
	}
	call := func(a meter.Attempt) meter.Attempt { a.Plugin, a.UpstreamModel = id, "echo"; return a }
	h.record(15, time.Hour, "ok", call(answered))
	h.record(5, 2*time.Hour, "error", call(down))
	v := oneVerdict(t, h.e)
	if p := v.of(t, id); !p.FromConfig || p.Name == "" || p.State != supplierDegraded || p.Requests != 20 || p.Failures != 5 || v.State != supplierDegraded {
		t.Fatalf("%s: %+v", v.State, p)
	}
	if n := listed(t, h.e, v, url.Values{"account": {id}}); n != 5 {
		t.Errorf("it opens %d requests", n)
	}
	var overview struct {
		Level string `json:"failure_level"`
	}
	readAsAdmin(t, h.e, "overview", &overview)
	if overview.Level != supplierDegraded {
		t.Errorf("5 of 20 requests failed, and the overview says %q", overview.Level)
	}
}

func TestWhyNoRequestReachesAnAccount(t *testing.T) {
	soon, later := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC), time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	on, off := true, false
	for name, tc := range map[string]struct {
		enabled []bool
		states  []channelStatusEntry
		want    string
		until   *time.Time
	}{
		"no model":          {nil, nil, "", nil},
		"all in use":        {[]bool{on, on}, []channelStatusEntry{{State: "ready"}, {State: "ready"}}, "", nil},
		"all off, no key":   {[]bool{off}, []channelStatusEntry{{State: "missing_credential"}}, supplierDisabled, nil},
		"one off":           {[]bool{on, off}, []channelStatusEntry{{State: "ready"}, {State: "missing_credential"}}, "", nil},
		"a rejected key":    {[]bool{on, on}, []channelStatusEntry{{State: "cooldown"}, {State: "failed", Reason: "credential_paused"}}, providerCredentialError, nil},
		"two are cooling":   {[]bool{on, on, on}, []channelStatusEntry{{State: "ready"}, {State: "cooldown", CooldownUntil: &later}, {State: "cooldown", CooldownUntil: &soon}}, providerCooldown, &soon},
		"no outbound proxy": {[]bool{on}, []channelStatusEntry{{State: "missing_proxy"}}, "", nil}, // its models fail
	} {
		rows, statuses := []Channel{{ID: "elsewhere", ConnectionID: "other", Enabled: true}}, map[string]channelStatusEntry{"elsewhere": {State: "failed"}}
		for i, state := range tc.states {
			id := fmt.Sprint("r", i)
			rows, statuses[id] = append(rows, Channel{ID: id, ConnectionID: "a", Enabled: tc.enabled[i]}), state
		}
		if got, until := accountState("a", rows, statuses); got != tc.want || until != tc.until {
			t.Errorf("%s: %q until %v, want %q until %v", name, got, until, tc.want, tc.until)
		}
	}
}

// The pages that poll keep the long log, and still see the newest result.
func TestAKeptLogMissesNothing(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		h := healthEnv(t, e)
		h.record(1, 3*24*time.Hour, "ok", at("b", answered))
		h.record(1, time.Hour, "ok", at("a", answered))
		if v := oneVerdict(t, e); v.of(t, "a").State != supplierWorking || v.of(t, "b").State != supplierWorking {
			t.Fatalf("%+v", v.Providers)
		}
		kept := e.g.supplierLogs.at
		h.now = h.now.Add(10 * time.Minute)
		h.record(3, time.Minute, "error", at("a", down))
		events := func() healthVerdict {
			var got requestEvents
			readAsAdmin(t, e, "stats/events", &got)
			return got.HealthVerdict
		}
		if v := events(); v.of(t, "a").State != supplierFailing || v.of(t, "b").State != supplierWorking || !e.g.supplierLogs.at.Equal(kept) {
			t.Fatalf("read the long log again: %v; %+v", !e.g.supplierLogs.at.Equal(kept), v.Providers)
		}
		// The successes of a are over a day old by then, and the failures too.
		h.now = h.now.Add(25 * time.Hour)
		if v := events(); v.of(t, "a").State != supplierFailing || e.g.supplierLogs.at.Equal(kept) {
			t.Fatalf("%+v", v.Providers)
		}
	})
}

func TestUnreadableRecordsAreNotHealthy(t *testing.T) {
	h := healthEnv(t, limitsFixture(t))
	h.record(30, time.Hour, "ok", at("a", answered))
	if err := h.e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"flows", "events"} {
		getStats(t, h.e, path, "alice", "", 503, nil)
	}
	rows := h.e.g.channels.snapshot()
	v := h.e.g.judgeProviders(h.e.g.listConnections(), rows, map[string]channelStatusEntry{"a": {State: "ready"}, "b": {State: "ready"}},
		supplierViews(rows, map[string]channelStatusEntry{"a": {State: "ready"}, "b": {State: "ready"}}, nil, nil), nil, h.now, 0)
	if v.State != supplierUnknown || v.of(t, "a").State != supplierUnknown {
		t.Errorf("%s, a %s", v.State, v.of(t, "a").State)
	}
}

// One damaged record takes away the verdict, not the pages, and every page says the same.
func TestADamagedRecordLeavesTheProvidersUnknown(t *testing.T) {
	const day = 24 * time.Hour
	damage := func(h *healthRows, id, attempts string) {
		h.t.Helper()
		if _, err := h.e.g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET attempts_json = '` + attempts + `' WHERE request_id = '` + id + `'`); err != nil {
			h.t.Fatal(err)
		}
	}
	unknown := func(t *testing.T, v healthVerdict) {
		t.Helper()
		if v.State != supplierUnknown || v.of(t, "a").State != supplierUnknown || v.of(t, "b").State != supplierUnknown || v.ProviderRequests != 0 {
			t.Errorf("%s: %+v", v.State, v.Providers)
		}
	}
	for name, start := range map[string]func(*testing.T) *env{
		"SQLite":     func(t *testing.T) *env { e, _ := storedEnv(t); return e },
		"PostgreSQL": func(t *testing.T) *env { return postgresFixture(t, postgresTestDSN(t)) },
	} {
		t.Run(name, func(t *testing.T) {
			h := healthEnv(t, start(t))
			h.record(1, 10*day, "ok", at("b", answered)) // h-0001
			h.record(30, time.Hour, "ok", at("a", answered))
			damage(h, "h-0001", `[{"broken`)
			unknown(t, oneVerdict(t, h.e))

			damage(h, "h-0001", `[]`)
			h.now = h.now.Add(2 * time.Minute)
			if v := oneVerdict(t, h.e); v.State != "healthy" || v.of(t, "a").State != supplierWorking {
				t.Fatalf("after the repair %s: %+v", v.State, v.Providers)
			}
			// What was read before the damage holds as long as it is kept, on every page.
			damage(h, "h-0001", `[{"broken`)
			h.now = h.now.Add(30 * time.Minute)
			if v := oneVerdict(t, h.e); v.State != "healthy" {
				t.Errorf("with kept results %s: %+v", v.State, v.Providers)
			}
			h.now = h.now.Add(time.Hour)
			unknown(t, oneVerdict(t, h.e))

			// The list of recent failures cannot leave out a record of its own period.
			damage(h, "h-0001", `[]`)
			damage(h, "h-0002", `[{"broken`)
			h.now = h.now.Add(2 * time.Minute)
			for _, path := range []string{"channels", "stats/flows?window=30d"} {
				var got struct {
					V healthVerdict `json:"health_verdict"`
				}
				readAsAdmin(t, h.e, path, &got)
				unknown(t, got.V)
			}
			getStats(t, h.e, "events", "alice", "", 503, nil)
		})
	}
}

// Requests that the client ended, and refusals of the request itself, are on no
// side of a success rate either.
func TestSuccessRatesReadCallsAsTheVerdictDoes(t *testing.T) {
	h := healthEnv(t, limitsFixture(t))
	h.record(30, time.Hour, "ok", at("a", answered))
	h.record(10, 2*time.Hour, "aborted", at("a", left))
	h.record(10, 3*time.Hour, "error", at("a", refused))
	h.record(10, 4*time.Hour, "error", at("a", down))
	var got struct {
		Upstreams []statsUpstream `json:"upstreams"`
	}
	getStats(t, h.e, "upstreams", "alice", "", 200, &got)
	i := slices.IndexFunc(got.Upstreams, func(u statsUpstream) bool { return u.ID == "a" })
	if u := got.Upstreams[i]; u.Requests != 60 || u.SuccessRate == nil || *u.SuccessRate != 0.75 ||
		!reflect.DeepEqual(u.TopFailures, []statsReason{{"5xx", 10}}) || len(u.RecentFailed) != 10 || u.RecentFailed[0] != "h-0051" {
		t.Errorf("%+v", got.Upstreams[i])
	}
	var directory struct {
		RouteStats map[string]adminRouteStats   `json:"route_stats"`
		Models     map[string]adminModelSummary `json:"model_summaries"`
		Stats30d   adminModelsOverview30d       `json:"stats_30d"`
	}
	readAsAdmin(t, h.e, "channels", &directory)
	for name, rate := range map[string]*float64{"route": directory.RouteStats["a"].SuccessRate, "model": directory.Models["pool"].SuccessRate30d, "all": directory.Stats30d.SuccessRate} {
		if rate == nil || *rate != 0.75 {
			t.Errorf("the success rate of the %s is %v", name, rate)
		}
	}
}

func TestUnsentAndSentRequestsAreFiltered(t *testing.T) {
	f := auditFilter{status: statusUnsent}
	for _, tc := range []struct {
		row  meter.Row
		want bool
	}{
		{meter.Row{Status: "denied"}, true},
		{meter.Row{Status: "error", Attempts: []meter.Attempt{{Status: "error"}}}, false},
		{meter.Row{Status: "ok"}, false},
	} {
		if f.hasStatus(tc.row) != tc.want {
			t.Errorf("status=unsent and %+v: want %v", tc.row, tc.want)
		}
	}
}
