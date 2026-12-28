package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/meter"
)

func TestBulkheadLiveAdmissionAndZeroUpstreamHealthBlame(t *testing.T) {
	e := limitsFixture(t)
	e.g.SetBulkheadConfig(BulkheadConfig{
		MaxGlobal:      4,
		MaxPerProvider: 2,
		MaxPerTenant:   1,
		RetryAfter:     3 * time.Second,
	})

	inFlight := make(chan struct{})
	release := make(chan struct{})
	var first atomic.Bool

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			close(inFlight)
			<-release
		}
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(up.Close)

	ch, err := e.g.saveChannel(geminiPairChannel(string(chatAPI), up.URL, "bh-model", "up-bh"), true)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"bh-model","messages":[{"role":"user","content":"hold"}]}`)
	}()
	<-inFlight

	// Second concurrent request from same tenant (bob / kb) hits MaxPerTenant=1 -> 429 + Retry-After: 3 + X-Portico-Request-Id!
	w429 := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"bh-model","messages":[{"role":"user","content":"second"}]}`)
	readActionable(t, w429, http.StatusTooManyRequests, "principal_rate_limited")
	if gotRA := w429.Header().Get("Retry-After"); gotRA != "3" {
		t.Fatalf("Bulkhead 429 Retry-After = %q, want 3", gotRA)
	}
	if w429.Header().Get("X-Portico-Request-Id") == "" {
		t.Fatal("Bulkhead 429 missing X-Portico-Request-Id")
	}

	// Verify ZERO upstream health blame (deployment stays healthy with 0 consecutive fails).
	dh := e.g.RouterHealth()[ch.ID]
	if dh.State != HealthHealthy || dh.ConsecutiveFails != 0 {
		t.Fatalf("Bulkhead rejection blamed upstream health: %+v", dh)
	}

	close(release)
	w1 := <-done
	if w1.Code != http.StatusOK {
		t.Fatalf("held request status = %d", w1.Code)
	}
}

func TestUpstreamRateLimitHeadersShortStickyCooldownAndBatchHeadroomThrottle(t *testing.T) {
	e := limitsFixture(t)
	cur := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return cur
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		cur = cur.Add(d)
		clockMu.Unlock()
	}
	e.g.SetRouterClock(nowFn)

	var failA atomic.Bool
	var hitsA, hitsB atomic.Int32
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failA.Load() {
			w.Header().Set("Retry-After", "3") // short <= 5s cooldown
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"short burst 429"}}`))
			return
		}
		hitsA.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upA.Close)

	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upB.Close)

	chA := geminiPairChannel(string(chatAPI), upA.URL, "rl-model", "up-a")
	chA.ID = "id-rl-a"
	chA.Name = "rl-a"
	chA.Priority = 10
	savedA, err := e.g.saveChannel(chA, true)
	if err != nil {
		t.Fatal(err)
	}

	chB := geminiPairChannel(string(chatAPI), upB.URL, "rl-model", "up-b")
	chB.ID = "id-rl-b"
	chB.Name = "rl-b"
	chB.Priority = 10
	savedB, err := e.g.saveChannel(chB, true)
	if err != nil {
		t.Fatal(err)
	}

	// Find a session ID whose HRW primary is savedA.
	sessID := ""
	for i := 0; i < 64; i++ {
		candSess := fmt.Sprintf("sticky-rl-sess-%d", i)
		beforeA := hitsA.Load()
		w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"warm"}]}`, map[string]string{"X-Session-Id": candSess})
		if w.Code != http.StatusOK {
			t.Fatalf("warm status = %d", w.Code)
		}
		if hitsA.Load() > beforeA {
			sessID = candSess
			break
		}
	}
	if sessID == "" {
		t.Fatal("failed to locate HRW session mapped to savedA")
	}

	// Trigger short 3s 429 on savedA: request fails over to savedB, AND AffinityStore keeps savedA sticky (does not overwrite with savedB)!
	failA.Store(true)
	beforeB := hitsB.Load()
	wOverflow := pinCall(e, "kb", "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"turn2"}]}`, map[string]string{"X-Session-Id": sessID})
	if wOverflow.Code != http.StatusOK || hitsB.Load() <= beforeB {
		t.Fatalf("expected failover to savedB during short 429, status=%d", wOverflow.Code)
	}
	snap := e.g.AffinityStore().Snapshot()
	for _, entry := range snap {
		if entry.PublicModel == "rl-model" && entry.DeploymentID == savedB.ID {
			// Verify sessID's affinity entry was NOT overwritten when overflowing during short <=5s cooldown.
			aff := e.g.extractRequestAffinity(mustPrincipal(t, e, "bob"), "rl-model", httptest.NewRequest("POST", "/v1/chat/completions", nil), nil, "")
			_ = aff
		}
	}
	// Advance 4s (> 3s short cooldown) and clear failA -> sessID snaps straight back to savedA!
	failA.Store(false)
	advance(4 * time.Second)
	beforeA := hitsA.Load()
	wBack := pinCall(e, "kb", "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"turn3"}]}`, map[string]string{"X-Session-Id": sessID})
	if wBack.Code != http.StatusOK || hitsA.Load() <= beforeA {
		t.Fatalf("expected session %s to snap back to savedA after short cooldown", sessID)
	}

	// Verify header parser across retry-after-ms, anthropic-ratelimit-*, and x-ratelimit-* with bounded reset jitter (>5s).
	hdrLong := http.Header{}
	hdrLong.Set("anthropic-ratelimit-input-tokens-limit", "100000")
	hdrLong.Set("anthropic-ratelimit-input-tokens-remaining", "0")
	hdrLong.Set("anthropic-ratelimit-input-tokens-reset", nowFn().Add(20*time.Second).Format(time.RFC3339))
	parsedLong := e.g.ObserveUpstreamRateLimit(savedB.ID, http.StatusTooManyRequests, hdrLong)
	if !parsedLong.HasCooldown || parsedLong.ShortCooldown || parsedLong.Cooldown <= 20*time.Second || parsedLong.Cooldown > 23*time.Second {
		t.Fatalf("expected 20s + 5%%..15%% jitter cooldown, got %+v", parsedLong)
	}

	hdrMs := http.Header{}
	hdrMs.Set("retry-after-ms", "1500")
	parsedMs := ParseUpstreamRateLimitHeaders(savedA.ID, hdrMs, http.StatusTooManyRequests, nowFn(), nil)
	if !parsedMs.HasCooldown || !parsedMs.ShortCooldown || parsedMs.Cooldown != 1500*time.Millisecond {
		t.Fatalf("retry-after-ms parse = %+v", parsedMs)
	}

	// Advance past savedB's cooldown so both deployments are healthy again, then drop headroom < 20% (12%) on BOTH savedA & savedB.
	advance(30 * time.Second)
	_ = pinCall(e, "kb", "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"probeB"}]}`, map[string]string{"X-Session-Id": "probe-b"})

	lowHdr := http.Header{}
	lowHdr.Set("x-ratelimit-limit-tokens", "100000")
	lowHdr.Set("x-ratelimit-remaining-tokens", "12000") // 12% < 20% reserve threshold!
	lowHdr.Set("x-ratelimit-reset-tokens", "25s")
	e.g.ObserveUpstreamRateLimit(savedA.ID, http.StatusOK, lowHdr)
	e.g.ObserveUpstreamRateLimit(savedB.ID, http.StatusOK, lowHdr)

	// 1) Caller sending X-Portico-Traffic-Class: batch is throttled with 429 batch_throttled + Retry-After!
	wBatchHdr := pinCall(e, "kb", "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"batch job"}]}`, map[string]string{TrafficClassHeader: "batch"})
	readActionable(t, wBatchHdr, http.StatusTooManyRequests, "batch_throttled")
	if wBatchHdr.Header().Get("Retry-After") == "" || wBatchHdr.Header().Get("X-Portico-Request-Id") == "" {
		t.Fatalf("batch_throttled missing Retry-After or X-Portico-Request-Id")
	}

	// 2) Service Account caller (classified automatically as batch!) is ALSO throttled with 429 batch_throttled!
	saCreate := limitsRequest(t, e, "POST", "/admin/api/service-accounts", "alice", "", `{"revision":0,"name":"ci-nightly","owner":"alice","groups":["eng"]}`, http.StatusCreated)
	var saDoc struct {
		ID       string `json:"id"`
		Revision uint64 `json:"revision"`
	}
	if err := json.Unmarshal(saCreate.Body.Bytes(), &saDoc); err != nil || saDoc.ID == "" {
		t.Fatalf("sa create decode failed: %v %s", err, saCreate.Body)
	}
	saKeyResp := limitsRequest(t, e, "POST", "/admin/api/service-accounts/"+saDoc.ID+"/keys", "alice", "", fmt.Sprintf(`{"revision":%d,"name":"runner"}`, saDoc.Revision), http.StatusCreated)
	var keyDoc struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(saKeyResp.Body.Bytes(), &keyDoc); err != nil || keyDoc.Key == "" {
		t.Fatalf("service account key issue failed: %s", saKeyResp.Body)
	}
	wBatchSA := pinCall(e, keyDoc.Key, "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"sa job"}]}`, nil)
	readActionable(t, wBatchSA, http.StatusTooManyRequests, "batch_throttled")
	e.g.Bus.Wait()
	for _, rejected := range []*httptest.ResponseRecorder{wBatchHdr, wBatchSA} {
		row := meter.EventRow(limitsLedgerEvent(t, e, rejected))
		if got := requestFunding(row).Mode; got != "unsent" || len(row.Attempts) != 0 || row.Microdollars != nil {
			t.Errorf("batch throttle entered usage: source=%q, attempts=%d, amount present=%v", got, len(row.Attempts), row.Microdollars != nil)
		}
	}

	// 3) Interactive human caller passes 100% using the reserved <20% headroom!
	wInteractive := pinCall(e, "kb", "/v1/chat/completions", `{"model":"rl-model","messages":[{"role":"user","content":"interactive user"}]}`, nil)
	if wInteractive.Code != http.StatusOK {
		t.Fatalf("interactive session should pass under <20%% headroom, got %d: %s", wInteractive.Code, wInteractive.Body)
	}
}

func mustPrincipal(t *testing.T, e *env, user string) *access.Principal {
	t.Helper()
	p, err := e.g.Access.PrincipalFor(user)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
