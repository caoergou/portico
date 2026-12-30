package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/pricing"
)

const acceptanceBound = 2 * time.Second

type acceptanceResponse struct {
	status   int
	body, id string
	replica  string
}

func acceptanceCall(t *testing.T, client *http.Client, base, key, body, session string) acceptanceResponse {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", base+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return acceptanceResponse{}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("X-Session-Id", session)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Error(err)
		return acceptanceResponse{}
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Error(err)
	}
	return acceptanceResponse{resp.StatusCode, string(b), resp.Header.Get("X-Tollarch-Request-Id"), resp.Header.Get("X-Acceptance-Replica")}
}

func acceptanceBalancer(t *testing.T, replicas []*env) *httptest.Server {
	t.Helper()
	var turns atomic.Uint64
	backends := make([]*httputil.ReverseProxy, len(replicas))
	for i, replica := range replicas {
		target, err := url.Parse(replica.srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		backends[i] = httputil.NewSingleHostReverseProxy(target)
	}
	lb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := (turns.Add(1) - 1) % uint64(len(backends))
		w.Header().Set("X-Acceptance-Replica", fmt.Sprint(i))
		backends[i].ServeHTTP(w, r)
	}))
	t.Cleanup(lb.Close)
	return lb
}

func TestPostgresReplicaAcceptance(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	db := admin.g.Access.SQLiteStore().DB()
	var version string
	if err := db.QueryRow("SHOW server_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	var upstreamHits, burstLeft atomic.Int32
	var reserved atomic.Int64
	var burst atomic.Bool
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		if burst.Load() {
			var holds int
			var amount int64
			if err := db.QueryRow("SELECT COUNT(*), COALESCE(SUM(amount),0) FROM quota_reservations").Scan(&holds, &amount); err != nil || holds != 1 {
				t.Errorf("reservations at egress: count=%d amount=%d err=%v", holds, amount, err)
			}
			reserved.Store(amount)
			deadline := time.Now().Add(5 * time.Second)
			for burstLeft.Load() > 1 && time.Now().Before(deadline) {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(5 * time.Millisecond):
				}
			}
		}
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(provider.Close)
	postgresChannel(t, admin, provider.URL)
	setModelGroups(t, admin, "pg-fixture", "design")
	faultDSN, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := faultDSN.Query()
	q.Set("application_name", "acceptance-fault")
	faultDSN.RawQuery = q.Encode()
	replicas := []*env{admin, postgresFixture(t, dsn), postgresFixture(t, faultDSN.String())}
	lb := acceptanceBalancer(t, replicas)
	client := lb.Client()
	client.Timeout = 8 * time.Second
	t.Logf("replicas=%d PostgreSQL=%s load_balancer=round_robin_http", len(replicas), version)
	callAll := func(key, body string) []acceptanceResponse {
		out := make([]acceptanceResponse, len(replicas))
		for i := range out {
			out[i] = acceptanceCall(t, client, lb.URL, key, body, "")
		}
		return out
	}
	requireAll := func(responses []acceptanceResponse, status int, code string) {
		t.Helper()
		seen := make(map[string]bool)
		for _, r := range responses {
			if r.status != status || !strings.Contains(r.body, code) || r.id == "" || r.replica == "" || seen[r.replica] {
				t.Errorf("replica %q: HTTP %d (%s), want unique replica, HTTP %d %q", r.replica, r.status, r.body, status, code)
			}
			seen[r.replica] = true
		}
	}
	ev := access.AuditEvent{Actor: "alice", AuthMethod: "test"}
	personal, meta, err := admin.g.Access.CreateKey("bob", "acceptance")
	if err != nil {
		t.Fatal(err)
	}
	account, err := admin.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: "fixture", Owner: "alice", Groups: []string{"eng"}}, ev)
	if err != nil {
		t.Fatal(err)
	}
	rev, _, service, err := admin.g.Access.IssueServiceKey(t.Context(), account.ID, access.ServiceAccountChange{Name: "fixture", Revision: &account.Revision}, ev)
	if err != nil {
		t.Fatal(err)
	}
	transition := func(t *testing.T, name, key, body string, status int, code string, mutate func()) {
		t.Helper()
		requireAll(callAll(key, body), 200, "")
		mutate()
		start := time.Now()
		before := upstreamHits.Load()
		responses := callAll(key, body)
		requireAll(responses, status, code)
		elapsed := time.Since(start)
		if elapsed > acceptanceBound || upstreamHits.Load() != before {
			t.Errorf("%s: duration=%s, upstream calls=%d", name, elapsed, upstreamHits.Load()-before)
		}
		t.Logf("%s: first responses in %s, HTTP %d/%d/%d, upstream calls=%d", name, elapsed, responses[0].status, responses[1].status, responses[2].status, upstreamHits.Load()-before)
	}
	t.Run("access", func(t *testing.T) {
		// No poller tick is needed after an access write.
		transition(t, "grant withdrawal", "kc", pgChat, 403, "", func() { setModelGroups(t, admin, "pg-fixture") })
		transition(t, "service account disable", service, pgChat, 401, "", func() {
			if _, err := admin.g.Access.SetServiceAccountDisabled(t.Context(), account.ID, &rev, true, ev); err != nil {
				t.Fatal(err)
			}
		})
		transition(t, "key revocation", personal, pgChat, 401, "", func() {
			if ok, err := admin.g.Access.RevokeKey("bob", meta.ID, ev); err != nil || !ok {
				t.Fatalf("revoke key: %v", err)
			}
		})
	})
	t.Run("guardrails", func(t *testing.T) {
		probe := strings.Replace(pgChat, "\"hi\"", "\"acceptance-block-marker\"", 1)
		const pattern = "acceptance-block-marker"
		from := putGuardrails(t, admin, "alice", fmt.Sprintf(`{"action":"audit","custom_patterns":[%q]}`, pattern), 200)
		transition(t, fmt.Sprintf("guardrail tightening %d->%d", from.Revision, from.Revision+1), "kb", probe, 400, "", func() {
			to := putGuardrails(t, admin, "alice", fmt.Sprintf(`{"revision":%d,"action":"block","custom_patterns":[%q]}`, from.Revision, pattern), 200)
			if from.Revision < 1 || to.Revision != from.Revision+1 {
				t.Fatalf("guardrail revisions: %d -> %d", from.Revision, to.Revision)
			}
		})
		requireAll(callAll("kb", pgChat), 200, "")
		// Keep every other setting readable, including for the affected replica.
		if _, err := db.Exec("ALTER TABLE quota_settings RENAME TO acceptance_settings; CREATE VIEW quota_settings AS SELECT kind, target, revision, CASE WHEN kind='guardrails_policy' AND current_setting('application_name')='acceptance-fault' THEN current_setting('tollarch.acceptance_missing') ELSE value END AS value FROM acceptance_settings"); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec("DROP VIEW quota_settings; ALTER TABLE acceptance_settings RENAME TO quota_settings"); err != nil {
				t.Error(err)
			}
		}()
		before := upstreamHits.Load()
		responses := callAll("kb", pgChat)
		for _, r := range responses {
			want := 200
			if r.replica == "2" {
				want = 503
			}
			if r.status != want || (want == 503 && !strings.Contains(r.body, "guardrail_policy_unavailable")) {
				t.Errorf("policy read failure: replica=%s status=%d expected=%d", r.replica, r.status, want)
			}
		}
		if got := upstreamHits.Load() - before; got != 2 {
			t.Errorf("policy read failure: provider calls=%d want 2", got)
		}
		t.Logf("policy read failure: statuses=%d/%d/%d upstream=%d", responses[0].status, responses[1].status, responses[2].status, upstreamHits.Load()-before)
	})
	t.Run("spend", func(t *testing.T) {
		const requests = 12
		var singleReservation int64
		rev := 0
		for _, n := range []int{1, len(replicas)} {
			var spent int64
			if err := db.QueryRow("SELECT COALESCE(SUM(microdollars),0) FROM ledger_events WHERE user_id='bob'").Scan(&spent); err != nil {
				t.Fatal(err)
			}
			limitsRequest(t, admin, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf("{\"revision\":%d,\"limits\":[{\"period\":\"monthly\",\"currency\":\"USD\",\"amount\":%d}]}", rev, spent+200), 200)
			rev++
			before := upstreamHits.Load()
			reserved.Store(0)
			burstLeft.Store(requests)
			burst.Store(true)
			base := admin.srv.URL
			if n > 1 {
				base = lb.URL
			}
			start := make(chan struct{})
			out := make(chan acceptanceResponse, requests)
			var wg sync.WaitGroup
			for range requests {
				wg.Go(func() {
					<-start
					out <- acceptanceCall(t, client, base, "kb", pgChat, "")
					burstLeft.Add(-1)
				})
			}
			close(start)
			wg.Wait()
			close(out)
			burst.Store(false)
			ok, refused := 0, 0
			seen := make(map[string]bool)
			for r := range out {
				seen[r.replica] = true
				switch {
				case r.status == 200:
					ok++
					rows, err := admin.g.Access.QueryUsageHistory(t.Context(), access.UsageFilter{RequestID: r.id})
					if err != nil || len(rows) != 1 || rows[0].Microdollars == nil || *rows[0].Microdollars != 18 || rows[0].CostPending {
						t.Errorf("spend settlement: %+v, %v", rows, err)
					}
					var holds int
					if err := db.QueryRow("SELECT COUNT(*) FROM quota_reservations WHERE request_id=?", r.id).Scan(&holds); err != nil || holds != 0 {
						t.Errorf("settled holds=%d err=%v", holds, err)
					}
				case r.status == 402 && strings.Contains(r.body, "budget_exhausted"):
					refused++
				default:
					t.Errorf("unexpected limit verdict HTTP %d (%s)", r.status, r.body)
				}
			}
			if ok != 1 || refused != requests-1 || upstreamHits.Load()-before != 1 || len(seen) != n {
				t.Errorf("spend: admitted=%d refused=%d upstream=%d replicas=%d", ok, refused, upstreamHits.Load()-before, len(seen))
			}
			amount := reserved.Load()
			if n == 1 {
				singleReservation = amount
			}
			if amount == 0 || amount != singleReservation {
				t.Errorf("reservation=%d, single replica=%d", amount, singleReservation)
			}
			t.Logf("spend on %d replicas: admitted=%d refused=%d upstream=%d reservation=%d charge=18 USD micros", n, ok, refused, upstreamHits.Load()-before, amount)
		}
		limitsRequest(t, admin, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf("{\"revision\":%d,\"limits\":[]}", rev), 200)
	})
	t.Run("affinity", func(t *testing.T) {
		measureReplicaAffinity(t, replicas, lb, client)
	})
}

func measureReplicaAffinity(t *testing.T, replicas []*env, lb *httptest.Server, client *http.Client) {
	t.Helper()
	const sessions, turns = 12, 6
	type routeCache struct {
		mu     sync.Mutex
		warm   map[string]bool
		hits   int
		misses int
	}
	var routes [2]routeCache
	for i := range routes {
		route := &routes[i]
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var prompt struct {
				Messages json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&prompt); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			cached := 0
			route.mu.Lock()
			if route.warm[string(prompt.Messages)] {
				cached = 80
				route.hits++
			} else {
				route.warm[string(prompt.Messages)] = true
				route.misses++
			}
			route.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, "{\"id\":\"fixture\",\"object\":\"chat.completion\",\"choices\":[{\"index\":0,\"message\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":7,\"prompt_tokens_details\":{\"cached_tokens\":%d}}}", cached)
		}))
		t.Cleanup(provider.Close)
		id := fmt.Sprintf("cache-route-%d", i)
		rate := int64(1_000_000)
		ch := Channel{ID: id, Name: id, Protocol: string(chatAPI), BaseURL: provider.URL + "/v1",
			PublicModel: "cache-fixture", UpstreamModel: "cache-fixture", Enabled: true,
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
		if status, _, raw := replicas[0].do("POST", "/admin/api/channels", "ka", ch); status != http.StatusCreated {
			t.Fatalf("create route: %d %s", status, raw)
		}
	}
	for _, replica := range replicas {
		if err := replica.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{1, len(replicas)} {
		for i := range routes {
			route := &routes[i]
			route.mu.Lock()
			route.warm, route.hits, route.misses = make(map[string]bool), 0, 0
			route.mu.Unlock()
		}
		sticky, requests := make([]int, n), make([]int, n)
		var reportedCacheHits int
		base := replicas[0].srv.URL
		if n > 1 {
			base = lb.URL
		}
		for session := range sessions {
			prompt := fmt.Sprintf("cache fixture %d", session)
			body := fmt.Sprintf(`{"model":"cache-fixture","max_tokens":64,"messages":[{"role":"user","content":%q}]}`, prompt)
			for range turns {
				r := acceptanceCall(t, client, base, "kb", body, fmt.Sprintf("cache-%d-%d", n, session))
				if r.status != http.StatusOK {
					t.Fatalf("cache fixture: HTTP %d (%s)", r.status, r.body)
				}
				index := 0
				if n > 1 {
					var err error
					index, err = strconv.Atoi(r.replica)
					if err != nil || index < 0 || index >= n {
						t.Fatalf("invalid replica: %q", r.replica)
					}
				}
				requests[index]++
				var reply struct {
					Usage struct {
						Details struct {
							Cached int `json:"cached_tokens"`
						} `json:"prompt_tokens_details"`
					} `json:"usage"`
				}
				if err := json.Unmarshal([]byte(r.body), &reply); err != nil {
					t.Fatal(err)
				}
				if reply.Usage.Details.Cached == 80 {
					reportedCacheHits++
				}
				event, ok := replicas[index].g.SessionAffinityEventForRequest(r.id)
				if !ok {
					t.Fatal("missing affinity verdict")
				}
				if event.Reason == AffinityReasonReused {
					sticky[index]++
				}
			}
		}
		var affinityHits, cacheHits, cacheMisses int
		for i := range sticky {
			if requests[i] != sessions*turns/n || sticky[i] != sessions*(turns/n-1) {
				t.Errorf("replica %d/%d: affinity hits=%d/%d", i, n, sticky[i], requests[i])
			}
			affinityHits += sticky[i]
			t.Logf("affinity on %d replicas: process %d hits=%d/%d (%.1f%%)", n, i, sticky[i], requests[i], 100*float64(sticky[i])/float64(requests[i]))
		}
		for i := range routes {
			route := &routes[i]
			route.mu.Lock()
			if route.hits == 0 || route.misses == 0 {
				t.Errorf("route %d on %d replicas: hits=%d misses=%d", i, n, route.hits, route.misses)
			}
			t.Logf("cache on %d replicas: route %d hits=%d misses=%d", n, i, route.hits, route.misses)
			cacheHits += route.hits
			cacheMisses += route.misses
			route.mu.Unlock()
		}
		total := sessions * turns
		if cacheHits != reportedCacheHits || cacheHits+cacheMisses != total || cacheMisses < sessions || n == 1 && cacheMisses != sessions {
			t.Errorf("cache on %d replicas: hits=%d misses=%d reported_hits=%d for %d requests, %d distinct prompts", n, cacheHits, cacheMisses, reportedCacheHits, total, sessions)
		}
		t.Logf("affinity on %d replicas: affinity hits=%d/%d (%.1f%%), prompt-cache hits=%d/%d (%.1f%%)", n, affinityHits, total, 100*float64(affinityHits)/float64(total), cacheHits, total, 100*float64(cacheHits)/float64(total))
	}
}

func TestPostgresReplicaGuardrailCancellation(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("request reached upstream while its policy read was stalled")
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, admin, upstream.URL)
	putGuardrails(t, admin, "alice", `{"action":"audit"}`, http.StatusOK)

	faultDSN, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := faultDSN.Query()
	q.Set("application_name", "acceptance-cancel")
	faultDSN.RawQuery = q.Encode()
	replica := postgresFixture(t, faultDSN.String())
	replica.g.refreshGuardrailsFromStore(t.Context())

	// Keep the healthy replica's ledger lookback open for this request.
	admin.g.guardrails.mu.Lock()
	admin.g.guardrails.validSince = time.Now().Add(-2 * DefaultRevisionPollInterval)
	admin.g.guardrails.mu.Unlock()
	db := admin.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`
		CREATE FUNCTION acceptance_slow_policy(v text) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(5); RETURN v; END $$;
		ALTER TABLE quota_settings RENAME TO acceptance_settings;
		CREATE VIEW quota_settings AS
			SELECT kind, target, revision, CASE
				WHEN kind='guardrails_policy' AND current_setting('application_name')='acceptance-cancel'
				THEN acceptance_slow_policy(value) ELSE value END AS value
			FROM acceptance_settings
	`); err != nil {
		t.Fatal(err)
	}
	since := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	req := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(pgChat))
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("Content-Type", "application/json")
	done := make(chan struct{})
	go func() {
		defer close(done)
		replica.g.Handler().ServeHTTP(httptest.NewRecorder(), req)
	}()
	defer func() {
		cancel()
		<-done
	}()
	waitCtx, stop := context.WithTimeout(t.Context(), acceptanceBound)
	defer stop()
	for {
		var reading bool
		if err := db.QueryRowContext(waitCtx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE application_name='acceptance-cancel'
			AND wait_event='PgSleep' AND query LIKE '%quota_settings%'
		)`).Scan(&reading); err != nil {
			t.Fatalf("waiting for guardrail policy read: %v", err)
		}
		if reading {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	replica.g.Bus.Wait()
	replica.g.guardrails.mu.RLock()
	problem, loaded := replica.g.guardrails.problem, replica.g.guardrails.loadedStore == replica.g.configRepo()
	replica.g.guardrails.mu.RUnlock()
	failed, err := admin.g.Ledger.FailedSince(t.Context(), since, errGuardrailPolicyUnread.Error(), errGuardrailPolicyUnavailable.Error())
	alert := admin.g.GuardrailAlert(t.Context())
	t.Logf("cancel during PostgreSQL policy read: problem=%q loaded=%t ledger_policy_failure=%t healthy_alert=%+v", problem, loaded, failed, alert)
	if problem != "" || !loaded || failed || alert != nil || err != nil {
		t.Fatalf("client cancellation poisoned guardrail state or ledger: %v", err)
	}

	w := limitsRequest(t, replica, "POST", "/v1/chat/completions", "", "kb", pgChat, http.StatusServiceUnavailable)
	if !strings.Contains(w.Body.String(), "guardrail_policy_unavailable") {
		t.Fatalf("internal read timeout: %s", w.Body)
	}
	failed, err = admin.g.Ledger.FailedSince(t.Context(), since, errGuardrailPolicyUnread.Error())
	alert = admin.g.GuardrailAlert(t.Context())
	t.Logf("internal policy read timeout: HTTP %d ledger_policy_failure=%t healthy_alert=%+v", w.Code, failed, alert)
	if err != nil || !failed || alert == nil || alert.Enforced != "blocked" || !alert.OtherProcess {
		t.Fatalf("internal timeout did not record a refused attempt: %v", err)
	}
}

func TestPostgresReplicaGuardrailRevisionDrop(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, admin, upstream.URL)
	const audit = `{"action":"audit","custom_patterns":["revision-drop-marker"]}`
	putGuardrails(t, admin, "alice", audit, http.StatusOK)
	old := putGuardrails(t, admin, "alice", audit, http.StatusOK)
	other := postgresFixture(t, dsn)
	replicas := []*env{admin, other}
	probe := strings.Replace(pgChat, `"hi"`, `"revision-drop-marker"`, 1)
	for _, replica := range replicas {
		limitsRequest(t, replica, "POST", "/v1/chat/completions", "", "kb", probe, http.StatusOK)
	}
	if old.Revision <= 1 || hits.Load() != 2 {
		t.Fatalf("warm audit policy: revision=%d upstream=%d", old.Revision, hits.Load())
	}
	db := admin.g.Access.SQLiteStore().DB()
	if _, err := db.Exec("DELETE FROM quota_settings WHERE kind=$1 AND target=$2", guardrailsSettingKind, guardrailsSettingTarget); err != nil {
		t.Fatal(err)
	}
	for _, replica := range replicas {
		w := limitsRequest(t, replica, "POST", "/v1/chat/completions", "", "kb", probe, http.StatusServiceUnavailable)
		if !strings.Contains(w.Body.String(), "guardrail_policy_unavailable") {
			t.Fatalf("missing policy: %s", w.Body)
		}
	}
	saved := putGuardrails(t, admin, "alice", `{"revision":0,"action":"block","custom_patterns":["revision-drop-marker"]}`, http.StatusOK)
	active := admin.g.EgressGuard().Policy().Action
	var statuses [2]int
	for i, replica := range replicas {
		w := limitsResponse(replica, "POST", "/v1/chat/completions", "", "kb", probe)
		statuses[i] = w.Code
	}
	t.Logf("revision drop: audit revision %d, deleted=503/503, PUT=200 revision %d active=%s, after=%d/%d upstream=%d",
		old.Revision, saved.Revision, active, statuses[0], statuses[1], hits.Load()-2)
	if saved.Revision != 1 || active != guardrails.ActionBlock || statuses != [2]int{400, 400} || hits.Load() != 2 {
		t.Fatal("recreated block policy was not enforced immediately on both replicas")
	}
}

func TestPostgresReplicaGuardrailConflictingReads(t *testing.T) {
	for _, tc := range []struct {
		name string
		rev  int64
	}{
		{"lower revision", 1},
		{"missing row", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := postgresTestDSN(t)
			admin := postgresFixture(t, dsn)
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				poolReply(chatAPI)(w, r)
			}))
			t.Cleanup(upstream.Close)
			postgresChannel(t, admin, upstream.URL)

			const audit = `{"action":"audit","custom_patterns":["revision-drop-marker"]}`
			for range 4 {
				saveOldPolicy(t, admin, audit)
			}
			caller := postgresFixture(t, dsn)
			store := caller.g.configRepo()
			if _, rev := caller.g.GuardrailPolicy(); rev != 4 {
				t.Fatalf("warm revision=%d, want 4", rev)
			}

			// Capture revisions 5 and 6 as their database operations would
			// see them. Delay activating either one on the caller.
			type snapshot struct {
				doc savedGuardrailPolicy
				raw json.RawMessage
				rev int64
			}
			var delayed [2]snapshot
			for i := range delayed {
				saveOldPolicy(t, admin, audit)
				s := &delayed[i]
				var err error
				s.rev, err = store.ReadSetting(t.Context(), guardrailsSettingKind, guardrailsSettingTarget, &s.raw)
				if err != nil || s.rev != int64(5+i) {
					t.Fatalf("read pending revision %d, want %d: %v", s.rev, 5+i, err)
				}
				if err := json.Unmarshal(s.raw, &s.doc); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := admin.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
				"DELETE FROM quota_settings WHERE kind=$1 AND target=$2", guardrailsSettingKind, guardrailsSettingTarget); err != nil {
				t.Fatal(err)
			}
			if tc.rev == 1 {
				saveOldPolicy(t, admin, `{"action":"block","custom_patterns":["revision-drop-marker"]}`)
			}

			var reads []int64
			ctx := context.WithValue(t.Context(), guardrailReadObserverKey{}, func(rev int64) {
				reads = append(reads, rev)
				if len(reads) == 1 || len(reads) > 3 {
					return
				}
				// The read has completed, but its generation check has yet to
				// run. Resume one pending activation before that check.
				s := delayed[len(reads)-2]
				st := &caller.g.guardrails
				st.mu.Lock()
				defer st.mu.Unlock()
				if err := caller.g.activateGuardrailsLocked(store, s.doc, s.rev, string(s.raw)); err != nil {
					t.Error(err)
				}
			})
			probe := strings.Replace(pgChat, `"hi"`, `"revision-drop-marker"`, 1)
			req := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(probe))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			caller.g.Handler().ServeHTTP(w, req)
			caller.g.Bus.Wait()
			if !slices.Equal(reads, []int64{tc.rev, tc.rev, tc.rev}) ||
				w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "guardrail_policy_unavailable") ||
				w.Header().Get(retryHeader) != "true" || hits.Load() != 0 {
				t.Fatalf("policy reads=%v HTTP=%d upstream=%d, want three reads of %d, retryable 503 guardrail_policy_unavailable and no egress",
					reads, w.Code, hits.Load(), tc.rev)
			}

			// Include the refusal in the alert lookback, even though the
			// delayed activations have just set validSince.
			caller.g.guardrails.mu.Lock()
			caller.g.guardrails.validSince = time.Now().Add(-time.Minute)
			caller.g.guardrails.mu.Unlock()
			alert := shownAlert(t, caller)
			if tc.rev == 0 {
				if alert == nil || alert.State != "unreadable" || alert.Enforced != "blocked" {
					t.Fatalf("missing policy did not raise an unreadable alert: %+v", alert)
				}
			} else {
				if alert != nil {
					t.Fatalf("a healthy store with overlapping reads raised an alert: %+v", alert)
				}
				readActionable(t, limitsResponse(caller, "POST", "/v1/chat/completions", "", "kb", probe), 400, "secret_detected")
				if hits.Load() != 0 {
					t.Fatal("the request reached a provider after the policy was confirmed")
				}
			}
		})
	}
}

func TestPostgresReplicaGuardrailConcurrentChange(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, admin, upstream.URL)
	putGuardrails(t, admin, "alice", `{"action":"audit"}`, http.StatusOK)

	// The absent schema lets replica initialization use the public tables.
	slowDSN, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := slowDSN.Query()
	q.Set("search_path", "acceptance_slow,public")
	slowDSN.RawQuery = q.Encode()
	replica := postgresFixture(t, slowDSN.String())
	db := admin.g.Access.SQLiteStore().DB()
	if _, err := db.ExecContext(t.Context(), `
		CREATE SCHEMA acceptance_slow;
		CREATE FUNCTION acceptance_slow.policy_value(v text) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(0.05); RETURN v; END $$;
		CREATE VIEW acceptance_slow.quota_settings AS
			SELECT kind, target, revision, CASE WHEN kind='guardrails_policy'
				THEN acceptance_slow.policy_value(value) ELSE value END AS value
			FROM public.quota_settings
	`); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, replica, "POST", "/v1/chat/completions", "", "kb", pgChat, http.StatusOK)
	_, warmRev := replica.g.GuardrailPolicy()
	if warmRev != 1 {
		t.Fatalf("warm replica revision=%d, want 1", warmRev)
	}

	client := replica.srv.Client()
	client.Timeout = 8 * time.Second
	wave := func(requests int, body string, want int, code string) {
		t.Helper()
		start := make(chan struct{})
		responses := make([]acceptanceResponse, requests)
		var wg sync.WaitGroup
		for i := range responses {
			wg.Go(func() {
				<-start
				responses[i] = acceptanceCall(t, client, replica.srv.URL, "kb", body, "")
			})
		}
		close(start)
		wg.Wait()
		statuses := make(map[int]int)
		matched := 0
		for _, r := range responses {
			statuses[r.status]++
			if r.status == want && strings.Contains(r.body, code) {
				matched++
			}
		}
		t.Logf("policy wave: requests=%d statuses=%v matching=%d", requests, statuses, matched)
		if matched != requests {
			t.Errorf("matched %d/%d, want HTTP %d %q", matched, requests, want, code)
		}
	}

	saved := putGuardrails(t, admin, "alice", `{"revision":1,"action":"audit","custom_patterns":["concurrent-policy-marker"]}`, http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("saved revision=%d, want 2", saved.Revision)
	}
	// Make refusals during the audit waves visible in the admin's alert lookback.
	admin.g.guardrails.mu.Lock()
	admin.g.guardrails.validSince = time.Now().Add(-2 * DefaultRevisionPollInterval)
	admin.g.guardrails.mu.Unlock()
	wave(40, pgChat, http.StatusOK, "")
	wave(40, pgChat, http.StatusOK, "")
	replica.g.Bus.Wait()
	replica.g.guardrails.mu.RLock()
	problem := replica.g.guardrails.problem
	replica.g.guardrails.mu.RUnlock()
	var failures int
	if err := db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM ledger_events WHERE error_code IN ($1, $2)`,
		errGuardrailPolicyUnread.Error(), errGuardrailPolicyUnavailable.Error()).Scan(&failures); err != nil {
		t.Fatal(err)
	}
	alert := admin.g.GuardrailAlert(t.Context())
	t.Logf("audit waves: problem=%q ledger_policy_failures=%d alert=%+v", problem, failures, alert)
	if problem != "" || failures != 0 || alert != nil {
		t.Error("concurrent policy reload degraded the replica or recorded a policy refusal")
	}

	putGuardrails(t, admin, "alice", `{"revision":2,"action":"block","custom_patterns":["concurrent-policy-marker"]}`, http.StatusOK)
	probe := strings.Replace(pgChat, `"hi"`, `"concurrent-policy-marker"`, 1)
	before := hits.Load()
	wave(20, probe, http.StatusBadRequest, "secret_detected")
	if calls := hits.Load() - before; calls != 0 {
		t.Errorf("blocked wave sent %d calls upstream", calls)
	}

	// Force a revision rollback and pause its confirmation read. The lock
	// check then depends on a database wait, rather than on burst timing.
	if _, err := db.ExecContext(t.Context(), `
		UPDATE public.quota_settings SET revision=1 WHERE kind='guardrails_policy' AND target='gateway';
		CREATE SEQUENCE acceptance_slow.policy_reads;
		CREATE OR REPLACE FUNCTION acceptance_slow.policy_value(v text) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('acceptance_slow.policy_reads') = 2 THEN
				PERFORM pg_advisory_xact_lock_shared(718);
			END IF;
			RETURN v;
		END $$;
	`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), "SELECT pg_advisory_xact_lock(718)"); err != nil {
		t.Fatal(err)
	}
	// Drive the confirmation loop with a test deadline so observing the
	// database wait and checking the mutex do not race the API's read budget.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan struct{})
	var loadErr error
	go func() {
		defer close(done)
		_, loadErr = replica.g.readGuardrails(ctx, ctx, replica.g.configRepo(), true)
	}()
	defer func() {
		_ = tx.Rollback()
		<-done
	}()
	for {
		var waiting bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND objid=718
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
		)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-done:
			t.Fatalf("policy load finished before the confirmation read was paused: %v", loadErr)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if replica.g.guardrails.mu.TryRLock() {
		replica.g.guardrails.mu.RUnlock()
	} else {
		t.Error("guardrail state locked during PostgreSQL confirmation")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	<-done
	if loadErr != nil {
		t.Fatalf("confirm lower revision: %v", loadErr)
	}
}

func TestPostgresReplicaCountTokensOffKindsTightening(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			fmt.Fprint(w, `{"input_tokens":11}`)
		case strings.HasSuffix(r.URL.Path, ":countTokens"):
			fmt.Fprint(w, `{"totalTokens":11}`)
		default:
			t.Error("unexpected upstream token count path")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	for _, protocol := range []modelAPI{messagesAPI, geminiAPI} {
		id := "count-" + string(protocol)
		ch := Channel{ID: id, Name: id, Protocol: string(protocol), BaseURL: upstream.URL,
			PublicModel: id, UpstreamModel: id, Enabled: true}
		if status, _, raw := admin.do("POST", "/admin/api/channels", "ka", ch); status != http.StatusCreated {
			t.Fatalf("create %s channel: HTTP %d %s", protocol, status, raw)
		}
	}
	// This policy format can only come from an earlier version.
	saveOldPolicy(t, admin, `{"action":"audit","enable_secrets":false,"off_kinds":["STRIPE_KEY"]}`)
	_, rev := admin.g.GuardrailPolicy()
	anthropicMessages := fmt.Sprintf(`"messages":[{"role":"user","content":%q}]`, kindOff)
	calls := []struct{ name, path, body string }{
		{"Anthropic without model", "/v1/messages/count_tokens", "{" + anthropicMessages + "}"},
		{"Anthropic with model", "/v1/messages/count_tokens", `{"model":"count-` + string(messagesAPI) + `",` + anthropicMessages + `}`},
		{"Gemini", "/v1beta/models/count-" + string(geminiAPI) + ":countTokens",
			fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, kindOff)},
	}
	// Give each entry point a replica that has seen only the old policy.
	replicas := make([]*env, len(calls))
	for i, call := range calls {
		replicas[i] = postgresFixture(t, dsn)
		limitsRequest(t, replicas[i], "POST", call.path, "", "kb", call.body, http.StatusOK)
	}
	if hits.Load() != 2 {
		t.Fatalf("warm count requests reached upstream %d times, want 2", hits.Load())
	}

	putGuardrails(t, admin, "alice", fmt.Sprintf(`{"revision":%d,"action":"audit","enable_secrets":false,"off_kinds":[]}`, rev), http.StatusOK)
	before := hits.Load()
	for i, call := range calls {
		w := limitsResponse(replicas[i], "POST", call.path, "", "kb", call.body)
		t.Logf("%s after tightening: HTTP %d", call.name, w.Code)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "secret_detected") {
			t.Errorf("%s: HTTP %d, want 400 secret_detected", call.name, w.Code)
		}
	}
	if calls := hits.Load() - before; calls != 0 {
		t.Errorf("count requests sent %d calls upstream after tightening", calls)
	}
}

func TestPostgresReplicaGuardrailCountTokensEstimateRetryAdvice(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		retry  string
		failed int // the answer when the provider's result rules out an estimate
		after  string
	}{
		{"accepted_with_usage", http.StatusOK, `{"type":"message","usage":{"input_tokens":5,"output_tokens":1}}`, "false", 0, ""},
		{"damaged_200", http.StatusOK, `{"input_tokens":`, "false", http.StatusBadGateway, ""},
		{"server_error", http.StatusInternalServerError, `{"error":{}}`, "", http.StatusInternalServerError, "7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := postgresFixture(t, postgresTestDSN(t))
			putGuardrails(t, e, "alice", `{"action":"block"}`, http.StatusOK)
			db := e.g.Access.SQLiteStore().DB()
			_, first := addPoolDeployment(t, e, "count-unsupported", messagesAPI, 20, answer(http.StatusNotFound, `{}`))
			_, second := addPoolDeployment(t, e, "count-failed", messagesAPI, 1, func(w http.ResponseWriter, r *http.Request) {
				// Both native attempts passed the policy check. Make only the estimate's read fail.
				if _, err := db.ExecContext(r.Context(), "DELETE FROM quota_settings WHERE kind=$1 AND target=$2",
					guardrailsSettingKind, guardrailsSettingTarget); err != nil {
					t.Errorf("remove policy before estimate: %v", err)
				}
				answer(tc.status, tc.body, "Retry-After", "7")(w, r)
			})
			third := new(atomic.Int32)
			if tc.status == http.StatusOK {
				_, third = addPoolDeployment(t, e, "count-unused", messagesAPI, 0, answer(http.StatusOK, `{"input_tokens":11}`))
			}

			const body = `{"model":"pool","messages":[{"role":"user","content":"hi"}]}`
			got := limitsResponse(e, "POST", "/v1/messages/count_tokens", "", "kb", body)
			if first.Load() != 1 || second.Load() != 1 || third.Load() != 0 {
				t.Fatalf("native calls: first=%d second=%d third=%d, want 1/1/0", first.Load(), second.Load(), third.Load())
			}
			if tc.failed != 0 {
				// A failed provider never reaches the estimate's policy check.
				if got.Code != tc.failed || !strings.Contains(got.Body.String(), "upstream_error") ||
					got.Header().Get(tokenCountSourceHeader) != "" {
					t.Fatalf("expected HTTP %d without an estimate, got HTTP %d: %s", tc.failed, got.Code, got.Body)
				}
				checkRetryHeaders(t, got, tc.retry, tc.after)
				return
			}
			readActionable(t, got, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
			checkRetryHeaders(t, got, tc.retry, "")
		})
	}
}

func TestPostgresReplicaGuardrailCountTokensRetryTightening(t *testing.T) {
	testCountTokensRetryTightening(t, func(t *testing.T) (*env, *env) {
		dsn := postgresTestDSN(t)
		return postgresFixture(t, dsn), postgresFixture(t, dsn)
	})
}

func TestPostgresAdminProbesConfirmStoredPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, sql, retry string
	}{
		{"unread", "DELETE FROM quota_settings WHERE kind=$1 AND target=$2", "true"},
		{"damaged", "UPDATE quota_settings SET value='{\"action\":\"invalid\"}', revision=revision+1 WHERE kind=$1 AND target=$2", "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := postgresFixture(t, postgresTestDSN(t))
			up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("a probe used the warm policy and reached the provider")
			}))
			t.Cleanup(up.Close)
			channel := savedProbeChannel(t, e.g, testChannel(up.URL))
			saveToolProbe(t, e, channel.ID, "passed", "tool_roundtrip_ok")
			setKinds(t, e, guardrails.Policy{Action: guardrails.ActionAudit, EnableSecrets: true})
			db := e.g.Access.SQLiteStore().DB()
			if _, err := db.ExecContext(t.Context(), tc.sql, guardrailsSettingKind, guardrailsSettingTarget); err != nil {
				t.Fatal(err)
			}
			base := "/admin/api/channels/" + channel.ID
			w := limitsResponse(e, "POST", base+"/probe", "alice", "", "{}")
			checkProbeDenied(t, e, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
			checkRetryHeaders(t, w, tc.retry, "")
			body := fmt.Sprintf(`{"protocol":"openai-chat","feature":"tool_call","revision":%d}`, channel.Revision)
			w = limitsResponse(e, "POST", base+"/feature-probes", "alice", "", body)
			checkProbeDenied(t, e, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
			checkRetryHeaders(t, w, tc.retry, "")
			checkSavedToolProbe(t, e, channel.ID)
		})
	}
}

func TestPostgresCountEstimateRefusalKeepsTheDecidingWait(t *testing.T) {
	e := postgresFixture(t, postgresTestDSN(t))
	setKinds(t, e, guardrails.Policy{Action: guardrails.ActionAudit, EnableSecrets: true})
	db := e.g.Access.SQLiteStore().DB()
	_, busy := addPoolDeployment(t, e, "busy", messagesAPI, 20, answer(429, `{"error":{}}`, "Retry-After", "7"))
	_, unsupported := addPoolDeployment(t, e, "unsupported", messagesAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		if _, err := db.ExecContext(r.Context(), "DELETE FROM quota_settings WHERE kind=$1 AND target=$2", guardrailsSettingKind, guardrailsSettingTarget); err != nil {
			t.Errorf("remove policy before estimating: %v", err)
		}
		answer(404, `{}`, "Retry-After", "86400")(w, r)
	})
	call := tokenCountCalls()[0]
	w := limitsResponse(e, "POST", call.path, "", "kb", call.body)
	if busy.Load() != 1 || unsupported.Load() != 1 || w.Header().Get(tokenCountSourceHeader) != "" {
		t.Fatalf("calls %d/%d, HTTP %d, count source %q; the policy should block the estimate",
			busy.Load(), unsupported.Load(), w.Code, w.Header().Get(tokenCountSourceHeader))
	}
	readActionable(t, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
	checkRetryHeaders(t, w, "true", "7")
}

// A change on this replica overlaps a read: the read that started first may not
// put its result over the change, and the change may not hide a later read.
func TestPostgresReplicaGuardrailChangeOverlapsARead(t *testing.T) {
	e := postgresFixture(t, postgresTestDSN(t))
	store, st := e.g.configRepo(), &e.g.guardrails
	save := func(during func(), pattern string) int64 {
		t.Helper()
		_, rev, err := e.g.updateGuardrailPolicy(t.Context(), func(p guardrails.Policy) (guardrails.Policy, error) {
			if during != nil {
				during()
			}
			p.Action, p.CustomPatterns = guardrails.ActionBlock, []string{pattern}
			return p, nil
		}, nil, false, e.g.defaultAuditActor())
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	inForce := func(when, pattern string, rev int64) {
		t.Helper()
		st.mu.RLock()
		defer st.mu.RUnlock()
		if st.problem != "" || st.loadedStore != store || st.revision != rev || !slices.Equal(st.policy.CustomPatterns, []string{pattern}) {
			t.Errorf("%s: problem %q, revision %d, patterns %q; want revision %d with %q", when, st.problem, st.revision, st.policy.CustomPatterns, rev, pattern)
		}
	}
	save(nil, "rev-1")
	failing, cancel := context.WithCancel(t.Context())
	cancel()

	var reads int
	var rev int64
	observed := context.WithValue(t.Context(), guardrailReadObserverKey{}, func(int64) {
		if reads++; reads == 1 {
			rev = save(nil, "rev-2")
		}
	})
	guard, err := e.g.readGuardrails(observed, failing, store, true)
	if guardRev(guard) != 2 || err != nil || reads != 1 {
		t.Errorf("a failed read from before the change: policy %d after %d reads, %v; want the policy of the change", guardRev(guard), reads, err)
	}
	inForce("after a failed read from before the change", "rev-2", rev)

	reads = 0
	observed = context.WithValue(t.Context(), guardrailReadObserverKey{}, func(int64) {
		if reads++; reads == 1 {
			rev = save(nil, "rev-3")
		}
	})
	guard, err = e.g.readGuardrails(observed, t.Context(), store, true)
	if guardRev(guard) != 3 || err != nil || reads != 1 {
		t.Errorf("a read from before the change: policy %d after %d reads, %v; want the policy of the change", guardRev(guard), reads, err)
	}
	inForce("after a read from before the change", "rev-3", rev)

	rev = save(func() {
		if _, err := e.g.readGuardrails(t.Context(), failing, store, true); err != errGuardrailPolicyUnread {
			t.Errorf("failing read inside the change: %v", err)
		}
	}, "rev-4")
	inForce("after a failed read inside the change", "rev-4", rev)
	rev = save(func() {
		if guard, err := e.g.loadGuardrails(t.Context(), store); err != nil || guardRev(guard) != 4 {
			t.Errorf("read inside the change: policy %d, %v", guardRev(guard), err)
		}
	}, "rev-5")
	inForce("after a read inside the change", "rev-5", rev)
}

// Two replicas read the policy as fast as they can, first undisturbed, then
// while an administrator saves one change after the other on the first replica.
// How often a request is refused then is logged, not asserted. A machine that
// stands still can cost a request its second at any time, which is logged too.
func TestPostgresReplicaGuardrailReadsUnderLoad(t *testing.T) {
	dsn := postgresTestDSN(t)
	replicas := []*env{postgresFixture(t, dsn), postgresFixture(t, dsn)}
	var saved atomic.Int64 // the last change that is certainly committed
	change := func(ctx context.Context) {
		n := saved.Load() + 1
		if _, _, err := replicas[0].g.updateGuardrailPolicy(ctx, func(p guardrails.Policy) (guardrails.Policy, error) {
			p.Action, p.CustomPatterns = guardrails.ActionBlock, []string{fmt.Sprintf("rev-%d", n)}
			return p, nil
		}, nil, false, replicas[0].g.defaultAuditActor()); err != nil {
			t.Errorf("change %d: %v", n, err)
			return
		}
		saved.Store(n)
	}
	change(t.Context())

	for _, phase := range []struct {
		name     string
		length   time.Duration
		changing bool
	}{
		{"no change", time.Second, false},
		{"changes on replica 0", 3 * time.Second, true},
	} {
		type counts struct{ attempts, served, overlapped, unread, stale, reads atomic.Int64 }
		var got [2]counts
		counted := func(i int) context.Context { // every read has the observer of the caller that started it
			return context.WithValue(t.Context(), guardrailReadObserverKey{}, func(int64) { got[i].reads.Add(1) })
		}
		before, end := saved.Load(), time.Now().Add(phase.length)
		var wg sync.WaitGroup
		if phase.changing {
			wg.Go(func() {
				for ctx := counted(0); time.Now().Before(end) && !t.Failed(); {
					change(ctx)
				}
			})
		}
		for i, replica := range replicas {
			store := replica.g.configRepo()
			for range 16 {
				wg.Go(func() {
					for ctx := counted(i); time.Now().Before(end); {
						want := saved.Load()
						guard, err := replica.g.loadGuardrails(ctx, store)
						got[i].attempts.Add(1)
						switch {
						case errors.Is(err, errGuardrailPolicyChanged):
							got[i].overlapped.Add(1)
						case errors.Is(err, errGuardrailPolicyUnread):
							got[i].unread.Add(1)
						case err != nil:
							t.Errorf("%s, replica %d: %v", phase.name, i, err)
							return
						case guardRev(guard) < want:
							got[i].stale.Add(1)
						default:
							got[i].served.Add(1)
						}
					}
				})
			}
		}
		wg.Wait()
		for i := range got {
			c := &got[i]
			attempts, reads := c.attempts.Load(), c.reads.Load()
			t.Logf("%s, replica %d: changes=%d attempts=%d served=%d refused after three overlapping reads=%d refused without a read in time=%d reads=%d reads per attempt=%.3f",
				phase.name, i, saved.Load()-before, attempts, c.served.Load(), c.overlapped.Load(), c.unread.Load(), reads, float64(reads)/float64(attempts))
			if c.stale.Load() != 0 {
				t.Errorf("%s, replica %d: %d attempts got a policy older than the last change before them", phase.name, i, c.stale.Load())
			}
			if c.served.Load() == 0 || reads >= attempts {
				t.Errorf("%s, replica %d: %d reads for %d attempts, %d served", phase.name, i, reads, attempts, c.served.Load())
			}
			if !phase.changing && c.overlapped.Load() != 0 {
				t.Errorf("%s, replica %d: %d attempts refused for overlapping changes, although nobody changed the policy", phase.name, i, c.overlapped.Load())
			}
		}
		if phase.changing && saved.Load() == before {
			t.Error("no change was saved")
		}
	}
}

// A read that starts during a change on this replica and fails says more than the
// change does: only another read may end the problem that it recorded.
func TestPostgresReplicaGuardrailChangeKeepsALaterProblem(t *testing.T) {
	e := postgresFixture(t, postgresTestDSN(t))
	store, db := e.g.configRepo(), e.g.Access.SQLiteStore().DB()
	failing, cancel := context.WithCancel(t.Context())
	cancel()
	away, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer away.Close()
	locked := make(chan error, 1)
	_, rev, err := e.g.updateGuardrailPolicy(t.Context(), func(p guardrails.Policy) (guardrails.Policy, error) {
		if _, err := e.g.readGuardrails(t.Context(), failing, store, true); err != errGuardrailPolicyUnread {
			t.Errorf("a failing read inside the change: %v", err)
		}
		// The lock waits for the end of the change and then holds up every read.
		go func() {
			_, err := away.ExecContext(t.Context(), "BEGIN; LOCK TABLE quota_settings IN ACCESS EXCLUSIVE MODE")
			locked <- err
		}()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			var waiting bool
			if err := db.QueryRowContext(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE mode='AccessExclusiveLock' AND NOT granted
				AND relation='quota_settings'::regclass)`).Scan(&waiting); err != nil || time.Now().After(end) {
				t.Errorf("waiting for the lock: %v", err)
				break
			}
			if waiting {
				break
			}
		}
		p.Action, p.CustomPatterns = guardrails.ActionBlock, []string{"rev-1"}
		return p, nil
	}, nil, false, e.g.defaultAuditActor())
	if err != nil || rev != 1 {
		t.Fatalf("the change: revision %d, %v", rev, err)
	}
	if problem := guardrailProblem(e.g); problem != guardrailsUnread {
		t.Errorf("problem %q although no read succeeded since it was recorded", problem)
	}
	if err := <-locked; err != nil {
		t.Fatal(err)
	}
	if _, err := away.ExecContext(t.Context(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if guard, err := e.g.loadGuardrails(t.Context(), store); err != nil || guardRev(guard) != 1 || guardrailProblem(e.g) != "" {
		t.Errorf("after a read that succeeds: policy %d, %v, problem %q", guardRev(guard), err, guardrailProblem(e.g))
	}
}

// Every read of this replica succeeds, but too slowly for the requests that wait
// for two of them, while another process refuses requests as well.
func TestPostgresReplicaGuardrailAlertOfSlowReads(t *testing.T) {
	dsn := postgresTestDSN(t)
	admin := postgresFixture(t, dsn)
	upstream := httptest.NewServer(poolReply(chatAPI))
	t.Cleanup(upstream.Close)
	postgresChannel(t, admin, upstream.URL)
	putGuardrails(t, admin, "alice", `{"action":"audit"}`, http.StatusOK)
	slowDSN, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := slowDSN.Query()
	q.Set("search_path", "slow,public")
	slowDSN.RawQuery = q.Encode()
	replica := postgresFixture(t, slowDSN.String())
	replica.g.refreshGuardrailsFromStore(t.Context())
	db := admin.g.Access.SQLiteStore().DB()
	if _, err := db.ExecContext(t.Context(), `
		CREATE SCHEMA slow;
		CREATE FUNCTION slow.policy_value(v text) RETURNS text LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(0.6); RETURN v; END $$;
		CREATE VIEW slow.quota_settings AS
			SELECT kind, target, revision, CASE WHEN kind='guardrails_policy'
				THEN slow.policy_value(value) ELSE value END AS value
			FROM public.quota_settings
	`); err != nil {
		t.Fatal(err)
	}

	st := &replica.g.guardrails
	var polls sync.WaitGroup
	for range 8 { // the second read has no time left for those that wait for it
		polls.Go(func() { replica.g.refreshGuardrailsFromStore(t.Context()) })
	}
	polls.Wait()
	st.mu.Lock()
	if !st.refusedAt.IsZero() || !st.lateAt.IsZero() {
		t.Error("the poller counts as a refused request")
	}
	st.validSince = time.Now().Add(-time.Minute)
	st.mu.Unlock()

	var wg sync.WaitGroup
	var served, late atomic.Int64
	refuse := func(n int) { // as another process does
		if _, err := db.ExecContext(t.Context(), `INSERT INTO ledger_events (id, request_id, status, error_code, created_at) VALUES ($1, $1, 'denied', $2, $3)`,
			fmt.Sprintf("elsewhere-%d", n), errGuardrailPolicyUnread.Error(), time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")); err != nil {
			t.Error(err)
		}
	}
	samples, missing := 0, 0
	for i := range 100 { // five seconds
		wg.Go(func() {
			switch r := acceptanceCall(t, replica.srv.Client(), replica.srv.URL, "kb", pgChat, ""); r.status {
			case http.StatusOK:
				served.Add(1)
			case http.StatusServiceUnavailable:
				late.Add(1)
			default:
				t.Errorf("HTTP %d: %s", r.status, r.body)
			}
		})
		if i%10 == 0 {
			refuse(i)
		}
		if late.Load() > 0 && i%5 == 0 {
			samples++
			if a := replica.g.GuardrailAlert(t.Context()); a == nil || a.State != "unreadable" || a.Enforced != "blocked" {
				missing++
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	wg.Wait()
	replica.g.Bus.Wait()
	t.Logf("requests while each read takes 0.6 s: served=%d refused=%d problem=%q, alert missing in %d of %d samples",
		served.Load(), late.Load(), guardrailProblem(replica.g), missing, samples)
	if samples == 0 || missing != 0 {
		t.Errorf("no alert in %d of %d samples while requests are refused here and elsewhere", missing, samples)
	}
	// Only the other process goes on refusing. This one says so three seconds later.
	quiet := time.Now()
	for i := 100; ; i++ {
		refuse(i)
		a := replica.g.GuardrailAlert(t.Context())
		if a == nil {
			t.Fatalf("no alert %s after the last refusal here", time.Since(quiet))
		}
		if a.OtherProcess {
			break
		}
		if time.Since(quiet) > 10*time.Second {
			t.Fatalf("the other process is not named: %+v", a)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// 两个 PostgreSQL 副本共读第 1 代旧策略时，不写库且在每次请求确认、count-tokens、GET 与 dry-run 上均一致保持新四类关闭。
func TestPostgresReplicaGuardrailLegacyGeneration(t *testing.T) {
	dsn := postgresTestDSN(t)
	r1 := postgresFixture(t, dsn)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			fmt.Fprint(w, `{"input_tokens":11}`)
		default:
			poolReply(chatAPI)(w, r)
		}
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, r1, upstream.URL)
	ch := Channel{ID: "count-anthropic", Name: "count-anthropic", Protocol: string(messagesAPI), BaseURL: upstream.URL,
		PublicModel: "count-anthropic", UpstreamModel: "count-anthropic", Enabled: true}
	if status, _, raw := r1.do("POST", "/admin/api/channels", "ka", ch); status != http.StatusCreated {
		t.Fatalf("create count channel: HTTP %d %s", status, raw)
	}

	// 写入不含 kinds_version 的第 1 代旧策略。
	saveOldPolicy(t, r1, `{"action":"block","enable_secrets":true,"enable_pii":true,"exempt_private_channel":true}`)
	var rawBefore json.RawMessage
	revBefore, err := r1.g.configRepo().ReadSetting(t.Context(), guardrailsSettingKind, guardrailsSettingTarget, &rawBefore)
	if err != nil {
		t.Fatal(err)
	}

	r2 := postgresFixture(t, dsn)
	wantNewOff := []string{"IBAN", "INTL_PHONE", "US_PHONE", "US_SSN"}

	for idx, rep := range []*env{r1, r2} {
		name := fmt.Sprintf("replica-%d", idx+1)
		// 1. GET 一致返回新四类关闭。
		got := getGuardrails(t, rep)
		if !slices.Equal(got.OffKinds, wantNewOff) {
			t.Errorf("%s GET off_kinds = %v, want %v", name, got.OffKinds, wantNewOff)
		}
		// 2. dry-run 只命中旧类，不命中新四类。
		dry := dryRunGuardrails(t, rep, `{"text":"alice@example.com 123-45-6789 DE89 3704 0044 0532 0130 00"}`)
		if dry.Count != 1 || !slices.Equal(dry.MatchedCategories, []string{"EMAIL"}) {
			t.Errorf("%s dry-run = %+v", name, dry)
		}
		// 3. 每次请求确认：旧个人信息被拦截，新四类放行。
		for _, oldSample := range []string{"alice@example.com", "13900000000"} {
			body := fmt.Sprintf(`{"model":"pg-fixture","max_tokens":64,"messages":[{"role":"user","content":%q}]}`, oldSample)
			w := limitsResponse(rep, "POST", "/v1/chat/completions", "", "kb", body)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "secret_detected") {
				t.Errorf("%s legacy PII %q: HTTP %d %s", name, oldSample, w.Code, w.Body.String())
			}
		}
		for _, newSample := range []string{"+44 20 7946 0958", "(415) 555-0123", "123-45-6789", "DE89 3704 0044 0532 0130 00"} {
			body := fmt.Sprintf(`{"model":"pg-fixture","max_tokens":64,"messages":[{"role":"user","content":%q}]}`, newSample)
			w := limitsResponse(rep, "POST", "/v1/chat/completions", "", "kb", body)
			if w.Code != http.StatusOK {
				t.Errorf("%s new PII %q should pass on gen-1 policy: HTTP %d %s", name, newSample, w.Code, w.Body.String())
			}
		}
		// 4. count_tokens 确认：放行新四类文本，拦截旧个人信息与密钥。
		okCount := `{"model":"count-anthropic","messages":[{"role":"user","content":"+44 20 7946 0958 (415) 555-0123 123-45-6789 DE89 3704 0044 0532 0130 00"}]}`
		limitsRequest(t, rep, "POST", "/v1/messages/count_tokens", "", "kb", okCount, http.StatusOK)
		for _, blocked := range []string{"alice@example.com", kindOn} {
			badCount := fmt.Sprintf(`{"model":"count-anthropic","messages":[{"role":"user","content":%q}]}`, blocked)
			w := limitsResponse(rep, "POST", "/v1/messages/count_tokens", "", "kb", badCount)
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "secret_detected") {
				t.Errorf("%s count_tokens %q: HTTP %d %s", name, blocked, w.Code, w.Body.String())
			}
		}
	}

	// 读取不得改写数据库中的策略行。
	var rawAfter json.RawMessage
	revAfter, err := r1.g.configRepo().ReadSetting(t.Context(), guardrailsSettingKind, guardrailsSettingTarget, &rawAfter)
	if err != nil || revAfter != revBefore || string(rawAfter) != string(rawBefore) {
		t.Fatalf("read modified stored policy: rev %d->%d raw=%s", revBefore, revAfter, rawAfter)
	}
}
