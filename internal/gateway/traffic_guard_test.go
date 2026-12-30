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

	"github.com/caoergou/tollarch/internal/meter"
)

func TestBulkheadDefaultAdmission(t *testing.T) {
	e := limitsFixture(t)
	_, hits := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	// Fill Bob's default allowance without opening 64 simultaneous HTTP requests.
	var releaseOne func()
	for range 64 {
		release, err := e.g.Bulkhead().Acquire(t.Context(), "", "bob")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(release)
		releaseOne = release
	}
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", pinChat, http.StatusTooManyRequests)
	readActionable(t, w, http.StatusTooManyRequests, "principal_rate_limited")
	if got := w.Header().Get("Retry-After"); got != "1" || hits.Load() != 0 {
		t.Fatalf("Retry-After = %q, provider calls = %d", got, hits.Load())
	}
	releaseOne()
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", pinChat, http.StatusOK)
	if hits.Load() != 1 {
		t.Fatalf("provider calls after release = %d, want 1", hits.Load())
	}
}

func setTestBulkhead(g *Gateway, cfg BulkheadConfig) {
	b := NewBulkhead(cfg)
	g.traffic.mu.Lock()
	g.traffic.bulkhead = b
	g.traffic.mu.Unlock()
}

func TestBulkheadLiveAdmissionAndZeroUpstreamHealthBlame(t *testing.T) {
	e := limitsFixture(t)
	setTestBulkhead(e.g, BulkheadConfig{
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

	// Second concurrent request from same tenant (bob / kb) hits MaxPerTenant=1 -> 429 + Retry-After: 3 + X-Tollarch-Request-Id!
	w429 := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"bh-model","messages":[{"role":"user","content":"second"}]}`)
	readActionable(t, w429, http.StatusTooManyRequests, "principal_rate_limited")
	if gotRA := w429.Header().Get("Retry-After"); gotRA != "3" {
		t.Fatalf("Bulkhead 429 Retry-After = %q, want 3", gotRA)
	}
	if w429.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatal("Bulkhead 429 missing X-Tollarch-Request-Id")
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

func TestUpstreamRateLimitShortStickyCooldown(t *testing.T) {
	e := limitsFixture(t)
	clock := newHealthClock(e)
	var failA atomic.Bool
	_, hitsA := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		if failA.Load() {
			w.Header().Set("Retry-After", "3")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"short burst 429"}}`))
			return
		}
		poolReply(chatAPI)(w, r)
	})
	_, hitsB := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))

	// Find a session whose primary is A, then let B cover a short cooldown.
	session := map[string]string{}
	for i := 0; i < 64 && hitsA.Load() == 0; i++ {
		session["X-Session-Id"] = fmt.Sprintf("sticky-rl-sess-%d", i)
		if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, session); w.Code != http.StatusOK {
			t.Fatalf("warm status = %d", w.Code)
		}
	}
	if hitsA.Load() == 0 {
		t.Fatal("failed to locate a session mapped to A")
	}
	failA.Store(true)
	beforeB := hitsB.Load()
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, session); w.Code != http.StatusOK || hitsA.Load() != 2 || hitsB.Load() != beforeB+1 {
		t.Fatalf("expected failover to B, got HTTP %d with A=%d B=%d", w.Code, hitsA.Load(), hitsB.Load())
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || !h.CooldownUntil.Equal(clock.at().Add(3*time.Second)) || !e.g.isDeploymentInShortCooldown("a") {
		t.Fatalf("expected three-second short cooldown: %+v", h)
	}
	failA.Store(false)
	clock.advance(4 * time.Second)
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, session); w.Code != http.StatusOK || hitsA.Load() != 3 || hitsB.Load() != beforeB+1 {
		t.Fatalf("session should return to A after cooldown: HTTP %d A=%d B=%d", w.Code, hitsA.Load(), hitsB.Load())
	}
}

func TestUpstreamRateLimitCooldownHeaders(t *testing.T) {
	for _, name := range []string{"reset", "milliseconds"} {
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			clock := newHealthClock(e)
			hdr := http.Header{}
			short := name == "milliseconds"
			if short {
				hdr.Set("retry-after-ms", "1500")
			} else {
				hdr.Set("anthropic-ratelimit-input-tokens-limit", "100000")
				hdr.Set("anthropic-ratelimit-input-tokens-remaining", "0")
				hdr.Set("anthropic-ratelimit-input-tokens-reset", clock.at().Add(20*time.Second).Format(time.RFC3339))
			}
			parsed := ParseUpstreamRateLimitHeaders("a", hdr, http.StatusTooManyRequests, clock.at())
			if !parsed.HasCooldown || parsed.ShortCooldown != short ||
				short && parsed.Cooldown != 1500*time.Millisecond ||
				!short && (parsed.Cooldown < 21*time.Second || parsed.Cooldown > 23*time.Second) {
				t.Fatalf("want 1500ms or 20s plus 5-15%% jitter, got %+v", parsed)
			}
			_, hits := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
				for k := range hdr {
					w.Header().Set(k, hdr.Get(k))
				}
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			})
			w := pinnedChatRequest(t, e, "a")
			for k := range hdr {
				if w.Header().Get(k) != "" {
					t.Errorf("exposed upstream header %s", k)
				}
			}
			if h := e.g.RouterHealth()["a"]; hits.Load() != 1 || h.State != HealthCooldown || !h.CooldownUntil.Equal(parsed.CooldownUntil) || e.g.isDeploymentInShortCooldown("a") != short {
				t.Fatalf("expected provider cooldown %v, got %+v", parsed.Cooldown, h)
			}
		})
	}
}

func TestBatchHeadroomFromProviderReplies(t *testing.T) {
	e := limitsFixture(t)
	clock := newHealthClock(e)
	low := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit-Tokens", "100000")
		w.Header().Set("X-RateLimit-Remaining-Tokens", "12000")
		w.Header().Set("X-RateLimit-Reset-Tokens", "25s")
		poolReply(chatAPI)(w, r)
	}
	_, a := addPoolDeployment(t, e, "a", chatAPI, 20, low)
	_, b := addPoolDeployment(t, e, "b", chatAPI, 10, low)
	batch := map[string]string{TrafficClassHeader: "batch"}
	// The first success leaves A at 12%. B still has room for a batch.
	for n := int32(0); n < 2; n++ {
		w := pinCall(e, "kb", "/v1/chat/completions", pinChat, batch)
		if w.Code != http.StatusOK || a.Load() != 1 || b.Load() != n {
			t.Fatalf("batch %d: HTTP %d A=%d B=%d", n+1, w.Code, a.Load(), b.Load())
		}
		for _, header := range []string{"X-RateLimit-Limit-Tokens", "X-RateLimit-Remaining-Tokens", "X-RateLimit-Reset-Tokens"} {
			if w.Header().Get(header) != "" {
				t.Errorf("exposed upstream header %s", header)
			}
		}
	}

	// Both deployments have now reported less than 20% left.
	wBatchHdr := pinCall(e, "kb", "/v1/chat/completions", pinChat, batch)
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
	wBatchSA := pinCall(e, keyDoc.Key, "/v1/chat/completions", pinChat, nil)
	for _, rejected := range []*httptest.ResponseRecorder{wBatchHdr, wBatchSA} {
		readActionable(t, rejected, http.StatusTooManyRequests, "batch_throttled")
		if rejected.Header().Get("Retry-After") != "25" || rejected.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatal("expected 25s retry advice and a request ID")
		}
		row := meter.EventRow(limitsLedgerEvent(t, e, rejected))
		if got := requestFunding(row).Mode; got != "unsent" || len(row.Attempts) != 0 || row.Microdollars != nil {
			t.Errorf("batch throttle entered usage: source=%q, attempts=%d, amount present=%v", got, len(row.Attempts), row.Microdollars != nil)
		}
	}
	if a.Load() != 1 || b.Load() != 1 {
		t.Fatalf("throttled calls reached a provider: A=%d B=%d", a.Load(), b.Load())
	}
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, nil); w.Code != http.StatusOK || a.Load()+b.Load() != 3 {
		t.Fatalf("interactive request under reserve: HTTP %d A=%d B=%d", w.Code, a.Load(), b.Load())
	}
	clock.advance(25 * time.Second)
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, batch); w.Code != http.StatusOK || a.Load()+b.Load() != 4 {
		t.Fatalf("batch after reset: HTTP %d A=%d B=%d", w.Code, a.Load(), b.Load())
	}
}

func TestBatchHeadroomDoesNotFollowAReplacement(t *testing.T) {
	e := setup(t)
	clock := newHealthClock(e)
	ch, hits := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit-Requests", "100")
		w.Header().Set("X-RateLimit-Remaining-Requests", "1")
		w.Header().Set("X-RateLimit-Reset-Requests", "24h")
		poolReply(chatAPI)(w, r)
	})
	batch := map[string]string{TrafficClassHeader: "batch"}
	call := func() *httptest.ResponseRecorder { return pinCall(e, "kb", "/v1/chat/completions", pinChat, batch) }
	if w := call(); w.Code != http.StatusOK {
		t.Fatalf("first call: HTTP %d", w.Code)
	}
	readActionable(t, call(), http.StatusTooManyRequests, "batch_throttled")
	clock.advance(MaxCooldownDuration)
	if w := call(); w.Code != http.StatusOK || hits.Load() != 2 {
		t.Fatalf("headroom did not expire: HTTP %d hits=%d", w.Code, hits.Load())
	}
	replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A remaining count without a limit must not inherit the old limit.
		w.Header().Set("X-RateLimit-Remaining-Requests", "1")
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(replacement.Close)
	ch.BaseURL = replacement.URL + "/v1"
	if _, err := e.g.saveChannel(ch, false); err != nil {
		t.Fatal(err)
	}
	batch["X-RateLimit-Limit-Requests"] = "100"
	batch["X-RateLimit-Remaining-Requests"] = "0"
	for i := range 2 {
		if w := call(); w.Code != http.StatusOK || hits.Load() != 2 {
			t.Fatalf("replacement request %d: HTTP %d old hits=%d", i+1, w.Code, hits.Load())
		}
	}
}

func TestBatchHeadroomKeepsEachProviderWindow(t *testing.T) {
	e := setup(t)
	clock := newHealthClock(e)
	var calls atomic.Int32
	_, hits := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		switch calls.Add(1) {
		case 1:
			h.Set("X-RateLimit-Limit-Requests", "100")
			h.Set("X-RateLimit-Remaining-Requests", "1")
			h.Set("X-RateLimit-Reset-Requests", "25s")
		case 2:
			h.Set("X-RateLimit-Limit-Tokens", "500")
		case 3:
			h.Set("X-RateLimit-Remaining-Tokens", "100") // Exactly 20% is still usable.
			h.Set("X-RateLimit-Reset-Tokens", "90s")
		}
		poolReply(chatAPI)(w, r)
	})
	batch := map[string]string{TrafficClassHeader: "batch"}
	for i := range 3 {
		if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, nil); w.Code != http.StatusOK {
			t.Fatalf("interactive call %d: HTTP %d", i+1, w.Code)
		}
		if i > 0 {
			w := pinCall(e, "kb", "/v1/chat/completions", pinChat, batch)
			readActionable(t, w, http.StatusTooManyRequests, "batch_throttled")
			if w.Header().Get("Retry-After") != "20" || hits.Load() != int32(i+1) {
				t.Fatalf("unrelated token update changed request quota: retry %q hits %d", w.Header().Get("Retry-After"), hits.Load())
			}
		} else {
			clock.advance(5 * time.Second)
		}
	}
	clock.advance(20 * time.Second)
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, batch); w.Code != http.StatusOK || hits.Load() != 4 {
		t.Fatalf("expired request quota kept batch out: HTTP %d hits %d", w.Code, hits.Load())
	}
}

func TestBatchHeadroomCompletesPartialQuotaBeforeReset(t *testing.T) {
	e := setup(t)
	clock := newHealthClock(e)
	var replies atomic.Int32
	_, hits := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		switch replies.Add(1) {
		case 1:
			w.Header().Set("X-RateLimit-Remaining-Requests", "1")
			w.Header().Set("X-RateLimit-Reset-Requests", "15s")
		case 2:
			w.Header().Set("X-RateLimit-Limit-Requests", "100")
		}
		poolReply(chatAPI)(w, r)
	})
	call := func() *httptest.ResponseRecorder {
		return pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{TrafficClassHeader: "batch"})
	}
	if w := call(); w.Code != http.StatusOK {
		t.Fatalf("first call: HTTP %d", w.Code)
	}
	clock.advance(10 * time.Second)
	if w := call(); w.Code != http.StatusOK {
		t.Fatalf("cannot infer a ratio from a remaining count alone: HTTP %d", w.Code)
	}
	w := call()
	readActionable(t, w, http.StatusTooManyRequests, "batch_throttled")
	if hits.Load() != 2 || w.Header().Get("Retry-After") != "5" {
		t.Fatalf("second reply must complete the original window: hits %d retry %q", hits.Load(), w.Header().Get("Retry-After"))
	}
	clock.advance(5 * time.Second)
	if w := call(); w.Code != http.StatusOK || hits.Load() != 3 {
		t.Fatalf("quota outlived its reset: HTTP %d hits %d", w.Code, hits.Load())
	}
}

func TestBatchHeadroomUsesHeaderArrival(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, reset string
		slowError                  bool
		want                       int
	}{
		{"absolute reset during response", "1", "", "5s", false, http.StatusOK},
		{"429 expires during response", "0", "", "relative", true, http.StatusOK},
		{"older 429 cannot shorten a newer cooldown", "0", "30", "relative", true, http.StatusServiceUnavailable},
		{"older 429 cannot extend a newer cooldown", "0", "2", "30s", true, http.StatusServiceUnavailable},
		{"older 429 cannot undo recovery", "0", "1", "30s", true, http.StatusOK},
		{"two 429 replies in the same clock tick", "0", "30", "same tick", true, http.StatusServiceUnavailable},
		{"relative reset during response", "1", "", "relative", false, http.StatusOK},
		{"late high does not release newer reserve", "90", "1", "30s", false, http.StatusTooManyRequests},
		{"late low does not hide recovered quota", "1", "90", "30s", false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			clock := newHealthClock(e)
			reset := "5s"
			if tc.reset != "relative" && tc.reset != "same tick" {
				d, err := time.ParseDuration(tc.reset)
				if err != nil {
					t.Fatal(err)
				}
				reset = clock.at().Add(d).Format(time.RFC3339)
			}
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			var calls atomic.Int32
			_, hits := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				left := tc.second
				if n == 1 {
					left = tc.first
				}
				if n == 2 && tc.slowError && tc.second != "" {
					w.Header().Set("Retry-After", tc.second)
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
					return
				}
				if left != "" {
					w.Header().Set("X-RateLimit-Limit-Requests", "100")
					w.Header().Set("X-RateLimit-Remaining-Requests", left)
					w.Header().Set("X-RateLimit-Reset-Requests", reset)
				}
				if n == 1 {
					w.Header().Set("Content-Type", "application/json")
					if tc.slowError {
						w.WriteHeader(http.StatusTooManyRequests)
					}
					w.(http.Flusher).Flush()
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				if tc.slowError && n == 1 {
					_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
					return
				}
				poolReply(chatAPI)(w, r)
			})
			call := func(headers map[string]string) int {
				return pinCall(e, "kb", "/v1/chat/completions", pinChat, headers).Code
			}
			done := make(chan int, 1)
			go func() { done <- call(nil) }()
			// Synchronize on the gateway reading the headers. A flush on
			// the server alone does not guarantee the client has read them.
			rs := e.g.router()
			deadline := time.Now().Add(5 * time.Second)
			for {
				rs.mu.Lock()
				seen := rs.headroom["a"] != nil
				rs.mu.Unlock()
				if seen {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("no headroom while response body was in flight")
				}
				time.Sleep(time.Millisecond)
			}
			if tc.reset != "same tick" {
				clock.advance(8 * time.Second)
			}
			firstStatus := http.StatusOK
			if tc.slowError {
				firstStatus = http.StatusTooManyRequests
			}
			if tc.second != "" && call(nil) != firstStatus {
				t.Fatal("unexpected status from newer interactive request")
			}
			recoverFirst := tc.slowError && tc.second != "" && tc.want == http.StatusOK
			if recoverFirst {
				clock.advance(time.Second)
				if call(nil) != http.StatusOK || hits.Load() != 3 {
					t.Fatal("recovery probe failed")
				}
			}
			unblock()
			if status := <-done; status != firstStatus {
				t.Fatalf("slow response: HTTP %d", status)
			}
			if recoverFirst {
				if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || call(nil) != http.StatusOK || hits.Load() != 4 {
					t.Fatalf("late 429 undid successful recovery: %+v, hits=%d", h, hits.Load())
				}
				return
			}
			if tc.slowError && tc.second != "" {
				wait, err := time.ParseDuration(tc.second + "s")
				if err != nil {
					t.Fatal(err)
				}
				want := clock.at().Add(wait)
				if h := e.g.RouterHealth()["a"]; !h.CooldownUntil.Equal(want) || call(nil) != tc.want || hits.Load() != 2 {
					t.Fatalf("late 429 left cooldown %v, want %v and two provider calls, got %d", h.CooldownUntil, want, hits.Load())
				}
				return
			}
			status := call(map[string]string{TrafficClassHeader: "batch"})
			if status != tc.want {
				t.Fatalf("batch HTTP %d want %d, provider calls %d", status, tc.want, hits.Load())
			}
		})
	}
}
