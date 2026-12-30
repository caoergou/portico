package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

// The first-run guide and the request records answer by one rule (#637).
func TestFirstRequestAgreesWithTheRequestRecords(t *testing.T) {
	ledgers := map[string]func(*testing.T) *meter.Ledger{
		"memory": func(*testing.T) *meter.Ledger { return meter.New() },
		"sqlite": func(t *testing.T) *meter.Ledger {
			st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			l, err := meter.NewWithStore(st)
			if err != nil {
				t.Fatal(err)
			}
			return l
		},
		"postgres": func(t *testing.T) *meter.Ledger { return postgresFixture(t, postgresTestDSN(t)).g.Ledger },
	}
	ok := []meter.Attempt{{DeploymentID: "d", Status: "ok", HTTPStatus: 200}}
	broken := []meter.Attempt{{DeploymentID: "d", Status: "error", HTTPStatus: 500}}
	for name, open := range ledgers {
		t.Run(name, func(t *testing.T) {
			g := &Gateway{Ledger: open(t)}
			at, n := time.Now().Add(-time.Hour), 0
			record := func(capability, origin, status string, attempts []meter.Attempt) string {
				t.Helper()
				n++
				id := "first-" + strconv.Itoa(n)
				if err := g.Ledger.Record(meter.Row{RequestID: id, User: "u", Capability: capability, Origin: origin, Status: status,
					Attempts: attempts, Time: at.Add(time.Duration(n) * time.Second)}); err != nil {
					t.Fatal(err)
				}
				return id
			}
			ask := func() (out firstRequest) {
				t.Helper()
				w := httptest.NewRecorder()
				g.handleFirstRequest(w, httptest.NewRequest("GET", "/admin/api/first-request", nil))
				if w.Code != http.StatusOK {
					t.Fatalf("status %d: %s", w.Code, w.Body)
				}
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				f, err := parseAudit(httptest.NewRequest("GET", "/admin/api/audit?origin=client&type=model&status=answered", nil), 1)
				if err != nil {
					t.Fatal(err)
				}
				page, err := g.audit(t.Context(), f)
				if err != nil {
					t.Fatal(err)
				}
				if out.Answered != (page.matched > 0) {
					t.Fatalf("answered %v, the request records have %d", out.Answered, page.matched)
				}
				return out
			}
			latest := func(id, outcome string, canceled, answered bool) {
				t.Helper()
				got := ask()
				if got.Latest == nil || *got.Latest != (latestRequest{id, outcome, canceled}) || got.Answered != answered {
					t.Fatalf("got %+v %+v, want %s %s canceled=%v answered=%v", got, got.Latest, id, outcome, canceled, answered)
				}
			}

			record("model:m", meter.OriginTrial, "ok", ok)
			record("model:m", "", "ok", ok)
			record(meter.ProbeCapability+"d", meter.OriginTest, "ok", ok)
			record("mcp:tool", meter.OriginClient, "ok", ok)
			if got := ask(); got.Answered || got.Latest != nil {
				t.Fatalf("no client model request yet: %+v", got)
			}
			latest(record("model:m", meter.OriginClient, "error", broken), statusUnanswered, false, false)
			latest(record("model:m", meter.OriginClient, "aborted", nil), statusUnsent, true, false)
			answered := record("model:m", meter.OriginClient, "ok", ok)
			latest(answered, statusAnswered, false, true)
			// An older answer stays one behind newer failures, more than one read holds.
			var id string
			for range 12 {
				id = record("model:m", meter.OriginClient, "error", broken)
			}
			latest(id, statusUnanswered, false, true)
		})
	}
}

func TestFirstRequestDoesNotCallUnreadRecordsUnanswered(t *testing.T) {
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	(&Gateway{Ledger: l}).handleFirstRequest(w, httptest.NewRequest("GET", "/admin/api/first-request", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
}

func TestFirstRunConfigurationOnly(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	now := time.Now()
	e.g.SetRouterClock(func() time.Time { return now })
	v := oneVerdict(t, e)
	if len(v.Providers) != 2 || v.Providers[1].State != supplierUntested || !v.Providers[0].FromConfig || v.Providers[0].State != supplierUntested || v.State != "insufficient_samples" {
		t.Fatalf("before a request: %+v", v)
	}
	unknown := e.g.currentHealth(nil, nil, nil, now, 0)
	if unknown.of(t, v.Providers[0].Connection).State != supplierUnknown || unknown.State != supplierUnknown {
		t.Fatalf("unread records: %+v", unknown)
	}
}

func TestFirstRunPriceBlockOnlyForAdministrator(t *testing.T) {
	e := limitsFixture(t)
	e.g.SetPlugins(nil)
	addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	read := func(user string, blocked bool) {
		t.Helper()
		w := limitsRequest(t, e, "GET", "/portal/api/models", user, "", "", 200)
		var body struct {
			Reason       *string           `json:"price_block_reason"`
			PriceBlocked *bool             `json:"price_blocked"`
			Models       []portalModelCard `json:"models"`
		}
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || (body.Reason != nil) != blocked || (body.PriceBlocked != nil) != blocked || blocked && (!*body.PriceBlocked || len(body.Models) != 0) {
			t.Fatalf("%s: %s", user, w.Body)
		}
	}
	read("alice", false)
	for _, user := range []string{"alice", "bob"} {
		limitsRequest(t, e, "PUT", limitsMember+user, "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
		read(user, user == "alice")
	}
	pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	read("alice", false)
}

func TestFirstRunFollowsAnAnswerAcrossAdministrators(t *testing.T) {
	e := limitsFixture(t)
	check := func(open bool) string {
		t.Helper()
		w := limitsResponse(e, "GET", "/admin/api/first-request", "alice", "", "")
		var got firstRequest
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.GuideOpen != open || got.Preference == "" {
			t.Fatalf("guide: %s", w.Body)
		}
		return got.Preference
	}
	pref := check(true)
	if err := e.g.Ledger.Record(meter.Row{RequestID: "old", User: "bob", Capability: "model:m", Origin: meter.OriginClient, Status: "ok", Attempts: []meter.Attempt{{DeploymentID: "d", Status: "ok", HTTPStatus: 200}}, Time: time.Now().Add(-90 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if check(false) != pref {
		t.Fatal("preference changed between visits")
	}
	g := &Gateway{}
	g.firstAnswered.Store(e.g.firstAnswered.Load())
	w := httptest.NewRecorder()
	g.handleFirstRequest(w, httptest.NewRequest("GET", "/admin/api/first-request?guide=1", nil))
	var cached firstRequest
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cached) != nil || cached.GuideOpen || !cached.Answered {
		t.Fatalf("closed guide read ledger: %s", w.Body)
	}
}

func TestFirstRunLegacyAnswer(t *testing.T) {
	for _, stored := range []bool{false, true} {
		e := limitsFixture(t)
		if !stored {
			e.g.Ledger = meter.New()
		}
		check := func(open bool) {
			w := limitsResponse(e, "GET", "/admin/api/first-request", "alice", "", "")
			var out firstRequest
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.GuideOpen != open || out.Answered || out.Latest != nil {
				t.Fatalf("stored=%v: %s", stored, w.Body)
			}
		}
		check(true)
		for _, origin := range []string{meter.OriginTrial, ""} {
			if err := e.g.Ledger.Record(meter.Row{RequestID: "old" + origin, User: "bob", Capability: "model:m", Origin: origin, Status: "ok", Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200}}, Time: time.Now().Add(-90 * 24 * time.Hour)}); err != nil {
				t.Fatal(err)
			}
			check(origin != "")
		}
		e.g.Ledger = meter.New()
		check(false)
	}
}

func TestFirstRunConfiguredHistory(t *testing.T) {
	for _, tc := range []struct {
		age          time.Duration
		status, want string
		attempt      meter.Attempt
		missing      bool
	}{
		{48 * time.Hour, "ok", supplierWorking, answered, false},
		{48 * time.Hour, "error", providerCredentialError, down, true},
		{48 * time.Hour, "ok", providerCredentialError, answered, true},
		{time.Hour, "ok", providerCredentialError, answered, true},
		{48 * time.Hour, "error", supplierFailing, down, false},
		{time.Hour, "error", supplierFailing, down, false},
		{31 * 24 * time.Hour, "ok", "", answered, true},
	} {
		h := healthEnv(t, setup(t))
		m := h.e.g.plugin("model-mock")
		if tc.missing {
			m.Upstream.Protocol = "openai-chat"
			m.Supply = map[string]any{"api_key": map[string]any{"secret": true}}
			m.SecretFunc = func(string) string { return "" }
		}
		a := tc.attempt
		a.Plugin = m.ID
		h.record(30, tc.age, tc.status, a)
		v := oneVerdict(t, h.e)
		got := ""
		for _, p := range v.Providers {
			if p.Connection == m.ID {
				got = p.State
				if tc.age > 24*time.Hour && p.Requests != 0 {
					t.Fatal(p)
				}
			}
		}
		if got != tc.want {
			t.Fatalf("%v %s missing=%v: got %q, want %q", tc.age, tc.status, tc.missing, got, tc.want)
		}
	}
}

func TestFirstRunPriceReasons(t *testing.T) {
	e := newPriceEnv(t)
	limitsRequest(t, e.env, "PUT", limitsMember+"alice", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	check := func(want string) {
		t.Helper()
		w := limitsResponse(e.env, "GET", "/portal/api/models", "alice", "", "")
		var out struct {
			Reason  string `json:"price_block_reason"`
			Blocked *bool  `json:"price_blocked"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Reason != want || (out.Blocked != nil) != (want != "") {
			t.Fatalf("want %q: %s", want, w.Body)
		}
	}
	check("")
	e.g.SetPlugins(nil)
	check("price")
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000,"cache_read_microdollars_per_1m":1500000}}`, 200)
	check("exchange_rate")
	e.rates(0, `{"CNY":0.14}`)
	check("")
	e = priceEnv{limitsFixture(t)}
	e.g.plugin("model-mock").Meter = nil
	limitsRequest(t, e.env, "PUT", limitsMember+"alice", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	check("config_price")
}

func TestFirstRunOneRecentFailure(t *testing.T) {
	h := healthEnv(t, setup(t))
	ok, bad := answered, down
	ok.Plugin, bad.Plugin = "model-mock", "model-mock"
	h.record(30, 48*time.Hour, "ok", ok, at("a", answered))
	h.record(1, time.Hour, "error", bad, at("a", down))
	v := oneVerdict(t, h.e)
	if v.of(t, "model-mock").State != supplierWorking || v.of(t, "a").State != supplierWorking {
		t.Fatal(v)
	}
}

func TestFirstRunGuideCache(t *testing.T) {
	for name, open := range map[string]func(*testing.T) *env{
		"memory":   func(t *testing.T) *env { e := limitsFixture(t); e.g.Ledger = meter.New(); return e },
		"sqlite":   limitsFixture,
		"postgres": func(t *testing.T) *env { return postgresFixture(t, postgresTestDSN(t)) },
	} {
		t.Run(name, func(t *testing.T) {
			e := open(t)
			ask := func(guide, open bool, answer string) {
				t.Helper()
				path := "/admin/api/first-request"
				if guide {
					path += "?guide=1"
				}
				w := limitsResponse(e, "GET", path, "alice", "", "")
				var out struct {
					Open       *bool           `json:"guide_open"`
					Answered   json.RawMessage `json:"answered"`
					Preference string          `json:"preference"`
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Open == nil || *out.Open != open || string(out.Answered) != answer {
					t.Fatalf("%s: %s", path, w.Body)
				}
			}
			record := func(id, origin string) {
				if err := e.g.Ledger.Record(meter.Row{RequestID: id, Origin: origin, User: "bob", Capability: "model:m", Status: "ok", Time: time.Now().Add(-time.Hour), Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200}}}); err != nil {
					t.Fatal(err)
				}
			}
			// A second caller waits for the in-flight scan, and can leave
			// without starting its own scan or canceling the first caller.
			pending := &guideCall[bool]{done: make(chan struct{})}
			e.g.legacySearch.pending = pending
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := e.g.checkLegacy(ctx, true); err != context.Canceled || e.g.legacySearch.pending != pending || !e.g.legacySearch.missed.IsZero() {
				t.Fatalf("waiter started a scan: %v", err)
			}
			close(pending.done)
			e.g.legacySearch.pending = nil
			if name != "memory" {
				if _, err := e.g.scanLegacy(ctx); err == nil || !e.g.legacySearch.missed.IsZero() {
					t.Fatalf("failed read recorded a miss: %v", err)
				}
			}
			ask(true, true, "false")
			record("legacy", "")
			ask(true, true, "false")
			e.g.legacySearch.missed = time.Now().Add(-time.Minute)
			ask(true, false, "false")
			record("new", meter.OriginClient)
			ask(true, false, "")
			ask(false, false, "true")
			ask(true, false, "true")
			var profile struct {
				Pref string `json:"guide_preference"`
			}
			w := limitsResponse(e, "GET", "/portal/api/me", "alice", "", "")
			if json.Unmarshal(w.Body.Bytes(), &profile) != nil || profile.Pref != guidePreference("alice") {
				t.Fatal("missing preference")
			}
		})
	}
}

func TestConcurrentClientReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var search clientSearch
		gate := make(chan struct{})
		calls := 0
		find := func(context.Context) (firstRequest, error) {
			calls++
			<-gate
			return firstRequest{Answered: true}, nil
		}
		for range 2 {
			go func() {
				out, err := search.read(t.Context(), find)
				if err != nil || !out.Answered {
					t.Errorf("shared read: %v %v", out, err)
				}
			}()
			synctest.Wait()
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := search.read(ctx, find); err != context.Canceled {
			t.Fatalf("waiter: %v", err)
		}
		close(gate)
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("concurrent reads: %d", calls)
		}
		search.read(t.Context(), find)
		if calls != 2 {
			t.Fatal("cached the client read")
		}
	})
}

func TestLegacyPanicReleasesReaders(t *testing.T) {
	g := new(Gateway)
	defer func() {
		if recover() == nil || g.legacySearch.pending != nil || !g.legacySearch.missed.IsZero() {
			t.Fatal("panic left a pending scan or cached a miss")
		}
	}()
	_ = g.checkLegacy(t.Context(), true) // No ledger: force a panic during the scan.
}

func TestClientReadSurvivesOwnerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var search clientSearch
		ctx, cancel := context.WithCancel(t.Context())
		gate := make(chan struct{})
		calls := 0
		find := func(owner context.Context) (firstRequest, error) {
			calls++
			select {
			case <-owner.Done():
				return firstRequest{}, owner.Err()
			case <-gate:
				return firstRequest{Answered: true}, nil
			}
		}
		go func() {
			if _, err := search.read(ctx, find); err != context.Canceled {
				t.Errorf("owner: %v", err)
			}
		}()
		synctest.Wait()
		for range 3 {
			go func() {
				out, err := search.read(t.Context(), find)
				if err != nil || !out.Answered {
					t.Errorf("waiter: %v %v", out, err)
				}
			}()
		}
		synctest.Wait()
		cancel()
		synctest.Wait()
		close(gate)
		synctest.Wait()
		if calls != 2 {
			t.Fatalf("wanted one replacement read, got %d total reads", calls)
		}
		if _, err := search.read(ctx, find); err != context.Canceled || calls != 2 {
			t.Fatal("a canceled caller started another read")
		}
	})
}

func TestClientReadStoreCancellationIsNotRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var search clientSearch
		gate := make(chan struct{})
		calls := 0
		find := func(context.Context) (firstRequest, error) {
			calls++
			<-gate
			return firstRequest{}, context.Canceled
		}
		for range 2 {
			go func() {
				if _, err := search.read(t.Context(), find); err != context.Canceled {
					t.Errorf("store: %v", err)
				}
			}()
		}
		synctest.Wait()
		close(gate)
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("retried a store error %d times", calls-1)
		}
	})
}
