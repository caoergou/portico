package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/seal"
)

func TestManagedEligibilityBeforeSmoothWRR(t *testing.T) {
	e := setup(t)
	text, textHits := addPoolDeployment(t, e, "a-text", chatAPI, 10, poolReply(chatAPI))
	vision, visionHits := addPoolDeployment(t, e, "b-vision", chatAPI, 10, poolReply(chatAPI))
	_, peerHits := addPoolDeployment(t, e, "c-vision", chatAPI, 10, poolReply(chatAPI))
	dResp, wrongHits := addPoolDeployment(t, e, "d-responses", responsesAPI, 10, poolReply(responsesAPI))
	for _, ch := range []Channel{text, vision, dResp} {
		ch.InputModalities = []string{"text"}
		if ch.ID == vision.ID {
			ch.InputModalities = append(ch.InputModalities, "image")
		}
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+ch.ID, "ka", ch); code != http.StatusOK {
			t.Fatalf("update input policy for %s: status=%d body=%s", ch.ID, code, raw)
		}
	}
	const body = `{"model":"pool","messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]}],"provider":{"allow_fallbacks":false}}`
	var got []string
	for range 4 {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("expected successful image route: status=%d body=%s", w.Code, w.Body.String())
		}
		got = append(got, w.Header().Get("X-Tollarch-Provider"))
	}
	rs := e.g.router()
	rs.mu.Lock()
	var ineligibleWeighted bool
	for _, bucket := range rs.wrr {
		_, hasText := bucket.current[text.ID]
		_, hasResponses := bucket.current["d-responses"]
		ineligibleWeighted = ineligibleWeighted || hasText || hasResponses
	}
	rs.mu.Unlock()
	if ineligibleWeighted || strings.Join(got, ",") != "b-vision,c-vision,b-vision,c-vision" || textHits.Load() != 0 || wrongHits.Load() != 0 || visionHits.Load() != 2 || peerHits.Load() != 2 {
		t.Fatalf("want alternating eligible peers with zero ineligible weight or hits: order=%v ineligible_weighted=%v hits=%d/%d/%d/%d", got, ineligibleWeighted, textHits.Load(), visionHits.Load(), peerHits.Load(), wrongHits.Load())
	}
	t.Logf("wrr_order=%s ineligible_weighted=false ineligible_hits=0", strings.Join(got, ","))
}

func wrrProvider(t *testing.T, e *env, content, prefs string) string {
	t.Helper()
	body := `{"model":"pool","messages":[{"role":"user","content":` + content + `}]` + prefs + `}`
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer kb")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("expected successful route: status=%d body=%s", w.Code, w.Body.String())
	}
	return w.Header().Get("X-Tollarch-Provider")
}

func TestManagedWRRInterleavedEligibility(t *testing.T) {
	e := setup(t)
	text, textHits := addPoolDeployment(t, e, "a-text", chatAPI, 10, poolReply(chatAPI))
	_, bHits := addPoolDeployment(t, e, "b-vision", chatAPI, 10, poolReply(chatAPI))
	_, cHits := addPoolDeployment(t, e, "c-vision", chatAPI, 10, poolReply(chatAPI))
	text.InputModalities = []string{"text"}
	if code, _, raw := e.do("PUT", "/admin/api/channels/"+text.ID, "ka", text); code != http.StatusOK {
		t.Fatalf("update input policy: status=%d body=%s", code, raw)
	}
	const image = `[{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]`
	var images, texts []string
	for range 6 {
		images = append(images, wrrProvider(t, e, image, ""))
		texts = append(texts, wrrProvider(t, e, `"hi"`, ""))
	}
	imageOrder, textOrder := strings.Join(images, ","), strings.Join(texts, ",")
	t.Logf("image_order=%s text_order=%s hits=%d/%d/%d", imageOrder, textOrder, textHits.Load(), bHits.Load(), cHits.Load())
	if imageOrder != "b-vision,c-vision,b-vision,c-vision,b-vision,c-vision" || textOrder != "a-text,b-vision,c-vision,a-text,b-vision,c-vision" || textHits.Load() != 2 || bHits.Load() != 5 || cHits.Load() != 5 {
		t.Fatal("interleaved requests did not preserve independent rotations")
	}
}

func TestManagedWRRResetsOnDeploymentRevision(t *testing.T) {
	e := setup(t)
	a, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	first := wrrProvider(t, e, `"hi"`, "")
	a.Name = "a-renamed"
	if code, _, raw := e.do("PUT", "/admin/api/channels/"+a.ID, "ka", a); code != http.StatusOK {
		t.Fatalf("update deployment: status=%d body=%s", code, raw)
	}
	second, third := wrrProvider(t, e, `"hi"`, ""), wrrProvider(t, e, `"hi"`, "")
	t.Logf("revision_order=%s,%s,%s hits=%d/%d", first, second, third, aHits.Load(), bHits.Load())
	if first != "provider-a" || second != "provider-a" || third != "provider-b" || aHits.Load() != 2 || bHits.Load() != 1 {
		t.Fatal("new deployment revision must start with fresh weights")
	}
}

func TestManagedWRRUnmatchedProviderOrderSharesBucket(t *testing.T) {
	e := setup(t)
	_, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))

	// 交替使用不同的未匹配 provider.order 与默认空策略，应共享同一个 WRR 桶并严格交替。
	prefsList := []string{
		`,"provider":{"order":["unknown-x"]}`,
		`,"provider":{"order":["unknown-y"]}`,
		"",
		`,"provider":{"order":["unknown-x","unknown-y"]}`,
		`,"provider":{"order":["unknown-y"]}`,
		"",
	}
	var got []string
	for _, prefs := range prefsList {
		got = append(got, wrrProvider(t, e, `"hi"`, prefs))
	}
	rs := e.g.router()
	rs.mu.Lock()
	size := len(rs.wrr)
	rs.mu.Unlock()
	order := strings.Join(got, ",")
	t.Logf("unmatched_order=%s wrr_buckets=%d hits=%d/%d", order, size, aHits.Load(), bHits.Load())
	if order != "provider-a,provider-b,provider-a,provider-b,provider-a,provider-b" || size != 1 || aHits.Load() != 3 || bHits.Load() != 3 {
		t.Fatalf("unmatched provider.order must share WRR bucket without reset: order=%s buckets=%d hits=%d/%d",
			order, size, aHits.Load(), bHits.Load())
	}
}

func TestManagedWRRUntriedFallbackTierDoesNotAdvancePrimary(t *testing.T) {
	for _, tc := range []struct {
		name       string
		orderPrefs string
	}{
		{"no_fallback", `,"provider":{"order":["provider-c"],"allow_fallbacks":false}`},
		{"fallback_allowed_primary_succeeds", `,"provider":{"order":["provider-c"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			_, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
			_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
			_, cHits := addPoolDeployment(t, e, "c", chatAPI, 10, poolReply(chatAPI))

			const onlyAB = `,"provider":{"only":["provider-a","provider-b"]}`
			first := wrrProvider(t, e, `"hi"`, onlyAB)
			middle := wrrProvider(t, e, `"hi"`, tc.orderPrefs)
			third := wrrProvider(t, e, `"hi"`, onlyAB)

			seq := strings.Join([]string{first, middle, third}, ",")
			t.Logf("seq=%s hits=%d/%d/%d", seq, aHits.Load(), bHits.Load(), cHits.Load())
			if first != "provider-a" || middle != "provider-c" || third != "provider-b" || aHits.Load() != 1 || bHits.Load() != 1 || cHits.Load() != 1 {
				t.Fatalf("untried fallback tier must not advance primary WRR bucket: seq=%s hits=%d/%d/%d",
					seq, aHits.Load(), bHits.Load(), cHits.Load())
			}
		})
	}
}

func TestManagedWRRFallbackTierAllSkippedDoesNotAdvanceBucket(t *testing.T) {
	e := setup(t)
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	var coolMode atomic.Bool
	makePeerHandler := func() http.HandlerFunc {
		okReply := poolReply(chatAPI)
		return func(w http.ResponseWriter, r *http.Request) {
			if coolMode.Load() {
				w.Header().Set("Retry-After", "10")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"limited"}}`)
				return
			}
			okReply(w, r)
		}
	}
	_, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, makePeerHandler())
	_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, makePeerHandler())

	pinCool := func(ch string) {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
		r.Header.Set("Authorization", "Bearer kb")
		r.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", ch))
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		if w.Code != http.StatusTooManyRequests {
			t.Fatalf("seed cooldown on %s: status=%d", ch, w.Code)
		}
	}

	_, cHits := addPoolDeployment(t, e, "c", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
		// 在首选层 c 出站期间，并发流量将备用层 a/b 全部打入冷却，随后 c 返回允许切备的 429。
		coolMode.Store(true)
		pinCool("a")
		pinCool("b")
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"limited"}}`)
	})

	const onlyAB = `,"provider":{"only":["provider-a","provider-b"]}`
	first := wrrProvider(t, e, `"hi"`, onlyAB)
	if first != "provider-a" || aHits.Load() != 1 || bHits.Load() != 0 {
		t.Fatalf("first AB call want a: got=%s hits=%d/%d", first, aHits.Load(), bHits.Load())
	}

	// 请求进入 c 后返回 429 并切备到 a/b，此时 a/b 均已冷却被跳过，应零新增出站且不推进 WRR。
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}],"provider":{"order":["provider-c"]}}`))
	req.Header.Set("Authorization", "Bearer kb")
	rec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(rec, req)
	e.g.Bus.Wait()
	if rec.Code != http.StatusTooManyRequests || cHits.Load() != 1 || aHits.Load() != 2 || bHits.Load() != 1 {
		t.Fatalf("failover with all-cooled backup tier want 429 and zero extra backup hits: status=%d hits=%d/%d/%d",
			rec.Code, aHits.Load(), bHits.Load(), cHits.Load())
	}

	// 冷却结束后恢复健康，下一笔 only:[a,b] 仍应命中未被消耗的轮次 b。
	coolMode.Store(false)
	clockMu.Lock()
	now = now.Add(11 * time.Second)
	clockMu.Unlock()

	third := wrrProvider(t, e, `"hi"`, onlyAB)
	t.Logf("first=%s third=%s hits=%d/%d/%d", first, third, aHits.Load(), bHits.Load(), cHits.Load())
	if third != "provider-b" || aHits.Load() != 2 || bHits.Load() != 2 {
		t.Fatalf("all-skipped fallback tier must not advance WRR bucket: third=%s hits=%d/%d", third, aHits.Load(), bHits.Load())
	}
}

func TestManagedWRRBoundsRoutingPolicyBuckets(t *testing.T) {
	e := setup(t)
	a, _ := addPoolDeployment(t, e, "a", chatAPI, 10, poolReply(chatAPI))
	b, _ := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	cands := []candidate{
		{m: a.manifest(), id: "managed/pool", deploymentID: a.ID, revision: a.Revision, providerID: "provider-a"},
		{m: b.manifest(), id: "managed/pool", deploymentID: b.ID, revision: b.Revision, providerID: "provider-b"},
	}
	// 通过不同模型作用域构造超过上限的 WRR 桶，验证缓存规模始终受 maxManagedWRRBuckets 约束。
	for i := range maxManagedWRRBuckets + 4 {
		e.g.orderManagedCandidates(fmt.Sprintf("pool-%d", i), append([]candidate(nil), cands...), ProviderPrefs{})
	}
	rs := e.g.router()
	rs.mu.Lock()
	size := len(rs.wrr)
	rs.mu.Unlock()
	t.Logf("wrr_buckets=%d", size)
	if size == 0 || size > maxManagedWRRBuckets {
		t.Fatalf("WRR cache must stay within its bound: got=%d max=%d", size, maxManagedWRRBuckets)
	}
}

func TestRetryAfterAndExponentialBackoffMath(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	if got := parseRetryAfterCooldown("5", now); got != 5*time.Second {
		t.Fatalf("Retry-After integer 5s = %v, want 5s", got)
	}
	httpDate := now.Add(45 * time.Second).UTC().Format(http.TimeFormat)
	if got := parseRetryAfterCooldown(httpDate, now); got != 45*time.Second {
		t.Fatalf("Retry-After HTTP-date 45s = %v, want 45s", got)
	}
	if got := parseRetryAfterCooldown("999999", now); got != MaxCooldownDuration {
		t.Fatalf("Retry-After cap = %v, want %v", got, MaxCooldownDuration)
	}
	for _, invalid := range []string{"", "0", "-5", "garbage", now.Add(-10 * time.Second).UTC().Format(http.TimeFormat)} {
		if got := parseRetryAfterCooldown(invalid, now); got != DefaultInitialBackoff {
			t.Fatalf("Retry-After %q = %v, want %v", invalid, got, DefaultInitialBackoff)
		}
	}

	wantBackoff := []time.Duration{
		15 * time.Second,
		30 * time.Second,
		60 * time.Second,
		120 * time.Second,
		240 * time.Second,
		MaxCooldownDuration,
		MaxCooldownDuration,
	}
	for i, want := range wantBackoff {
		if got := exponentialBackoff(i + 1); got != want {
			t.Fatalf("exponentialBackoff(%d) = %v, want %v", i+1, got, want)
		}
	}
}

func TestCooldown429RetryAfterAndSingleFlightHalfOpen(t *testing.T) {
	e := setup(t)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		curTime = curTime.Add(d)
	}

	var mode atomic.Int32 // 0: 429 Retry-After=5, 1: block half-open probe then 200, 2: immediate 200
	probeEntered := make(chan struct{}, 1)
	releaseProbe := make(chan struct{})

	_, aHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit hit"}}`))
		case 1:
			select {
			case probeEntered <- struct{}{}:
			default:
			}
			select {
			case <-releaseProbe:
			case <-r.Context().Done():
				return
			}
			poolReply(chatAPI)(w, r)
		default:
			poolReply(chatAPI)(w, r)
		}
	})
	_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	e.g.Cfg.Profile = "selfhost"

	callPool := func() (int, http.Header) {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"ping"}]}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		return w.Code, w.Header()
	}

	// 1. Primary returns 429 Retry-After: 5 -> immediately fails over to standby b.
	code, hdr := callPool()
	if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-b" || hdr.Get("X-Tollarch-Fallback-From") != "provider-a" {
		t.Fatalf("expected immediate failover to b, got status=%d provider=%q fallback=%q", code, hdr.Get("X-Tollarch-Provider"), hdr.Get("X-Tollarch-Fallback-From"))
	}
	t.Logf("request_id=%s", hdr.Get("X-Tollarch-Request-Id"))
	if aHits.Load() != 1 || bHits.Load() != 1 {
		t.Fatalf("unexpected hit counts after failover: a=%d b=%d", aHits.Load(), bHits.Load())
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || !h.CooldownUntil.Equal(curTime.Add(5*time.Second)) {
		t.Fatalf("expected a in 5s cooldown, got %+v", h)
	}

	// 2. Within 5s cooldown window, requests skip primary a completely (hits stay 1).
	advance(2 * time.Second)
	code, hdr = callPool()
	if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-b" || aHits.Load() != 1 || bHits.Load() != 2 {
		t.Fatalf("expected skip of cooling deployment a at +2s: status=%d provider=%q a=%d b=%d", code, hdr.Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
	}
	advance(2 * time.Second)
	code, hdr = callPool()
	if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-b" || aHits.Load() != 1 || bHits.Load() != 3 {
		t.Fatalf("expected skip of cooling deployment a at +4s: status=%d provider=%q a=%d b=%d", code, hdr.Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
	}

	// 3. Cooldown expires at +5s: exactly 1 single-flight probe enters primary a while concurrent request skips to b.
	advance(1 * time.Second)
	mode.Store(1)
	probeDone := make(chan struct {
		code int
		hdr  http.Header
	}, 1)
	go func() {
		c, h := callPool()
		probeDone <- struct {
			code int
			hdr  http.Header
		}{c, h}
	}()

	select {
	case <-probeEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("half-open probe did not start on primary a")
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthHalfOpen || !h.HalfOpenInFlight {
		t.Fatalf("expected a half_open in-flight while probe active, got %+v", h)
	}

	// Concurrent request while probe is in flight must skip primary a and route to standby b.
	code, hdr = callPool()
	if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-b" || aHits.Load() != 2 || bHits.Load() != 4 {
		t.Fatalf("concurrent request did not skip half-open probe: status=%d provider=%q a=%d b=%d", code, hdr.Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
	}

	// Complete half-open probe with 200 OK -> cooldown clears.
	close(releaseProbe)
	res := <-probeDone
	if res.code != http.StatusOK || res.hdr.Get("X-Tollarch-Provider") != "provider-a" {
		t.Fatalf("half-open probe failed: status=%d provider=%q", res.code, res.hdr.Get("X-Tollarch-Provider"))
	}
	t.Logf("request_id=%s", res.hdr.Get("X-Tollarch-Request-Id"))
	if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
		t.Fatalf("expected a healthy after probe recovery, got %+v", h)
	}

	// Subsequent request routes directly to recovered primary a.
	mode.Store(2)
	code, hdr = callPool()
	if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-a" || aHits.Load() != 3 || bHits.Load() != 4 {
		t.Fatalf("expected post-recovery traffic on primary a: status=%d provider=%q a=%d b=%d", code, hdr.Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
	}
}

func TestHalfOpenOwnership(t *testing.T) {
	for _, outcome := range []string{"success", "failure", "cancel", "old_revision_read", "old_revision_completion", "old_revision_probe", "old_runtime_read", "old_runtime_completion"} {
		t.Run(outcome, func(t *testing.T) {
			e := setup(t)
			ch, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
			rs := e.g.router()
			now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
			e.g.SetRouterClock(func() time.Time { return now })
			candidateFor := func(ch Channel) candidate {
				return candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision}
			}
			current := candidateFor(ch)
			old := current
			acquire := func(c candidate) func(int, error, string, bool) {
				t.Helper()
				finish, skip := rs.acquireAttempt(e.g, c)
				if skip != nil {
					t.Fatalf("could not acquire attempt: %+v", skip)
				}
				return finish
			}
			if outcome == "old_revision_probe" {
				acquire(old)(http.StatusTooManyRequests, nil, "1", false)
				now = now.Add(time.Second)
			}
			late := acquire(old)
			if strings.HasPrefix(outcome, "old_") {
				// Publish a replacement while the old attempt is still active.
				if strings.Contains(outcome, "revision") {
					ch.Revision++
				} else {
					t.Setenv("TOLLARCH_TEST_ROUTER_CREDENTIAL", "half-open-test-marker")
					ch.CredentialEnv = "TOLLARCH_TEST_ROUTER_CREDENTIAL"
				}
				e.g.channels.mu.Lock()
				e.g.channels.rows = []Channel{ch}
				e.g.channels.mu.Unlock()
				current = candidateFor(ch)
			}
			acquire(current)(http.StatusTooManyRequests, nil, "1", false)
			now = now.Add(time.Second)
			probe := acquire(current)
			before := e.g.RouterHealth()[ch.ID]
			if !before.HalfOpenInFlight || before.ConsecutiveFails != 1 {
				t.Fatalf("expected one active recovery probe: %+v", before)
			}
			switch outcome {
			case "success":
				late(http.StatusOK, nil, "", false)
			case "failure", "old_revision_completion", "old_revision_probe", "old_runtime_completion":
				late(http.StatusBadGateway, nil, "", false)
			case "cancel":
				late(0, context.Canceled, "", true)
			case "old_revision_read", "old_runtime_read":
				rs.isSelectable(e.g, old)
			}

			var admitted atomic.Int32
			var competitors sync.WaitGroup
			start := make(chan struct{})
			for range 20 {
				competitors.Add(1)
				go func() {
					defer competitors.Done()
					<-start
					if _, skip := rs.acquireAttempt(e.g, current); skip == nil {
						admitted.Add(1)
					}
				}()
			}
			close(start)
			competitors.Wait()
			after := e.g.RouterHealth()[ch.ID]
			if admitted.Load() != 0 || after != before {
				t.Fatalf("late event changed probe health or admitted another attempt: contenders=%d before=%+v after=%+v", admitted.Load(), before, after)
			}
			probe(0, context.Canceled, "", true)
			if h := e.g.RouterHealth()[ch.ID]; h.HalfOpenInFlight || h.ConsecutiveFails != before.ConsecutiveFails {
				t.Fatalf("probe cancel must release ownership without counting a failure: %+v", h)
			}
			acquire(current)(http.StatusOK, nil, "", false)
			if h := e.g.RouterHealth()[ch.ID]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
				t.Fatalf("next probe did not recover health: %+v", h)
			}
		})
	}
}

func TestHalfOpenStaleFailureBeforeNewHealth(t *testing.T) {
	e := setup(t)
	ch, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	rs := e.g.router()
	old := candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision}
	late, skip := rs.acquireAttempt(e.g, old)
	if skip != nil {
		t.Fatalf("could not acquire original attempt: %+v", skip)
	}
	ch.Revision++
	e.g.channels.mu.Lock()
	e.g.channels.rows = []Channel{ch}
	e.g.channels.mu.Unlock()
	late(http.StatusBadGateway, nil, "", false)
	rs.mu.Lock()
	entry := rs.health[ch.ID]
	rs.mu.Unlock()
	if entry != nil {
		t.Fatalf("obsolete failure wrote health after the configuration changed: %+v", entry)
	}
}

func TestHalfOpenDispatchCompletion(t *testing.T) {
	for _, outcome := range []string{"client_cancel", "ledger_intent_error", "stream_idle"} {
		t.Run(outcome, func(t *testing.T) {
			e := setup(t)
			now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
			e.g.SetRouterClock(func() time.Time { return now })
			var mode atomic.Int32
			entered := make(chan struct{}, 1)
			_, hits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
				switch mode.Load() {
				case 0:
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusTooManyRequests)
				case 1:
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
					entered <- struct{}{}
					<-r.Context().Done()
				default:
					poolReply(chatAPI)(w, r)
				}
			})
			e.g.Cfg.Profile = "selfhost"
			handler := e.requestHandler()
			call := func(ctx context.Context, stream bool) *httptest.ResponseRecorder {
				body := fmt.Sprintf(`{"model":"pool","messages":[{"role":"user","content":"ping"}],"stream":%t}`, stream)
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body)).WithContext(ctx)
				req.Header.Set("Authorization", "Bearer kb")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				e.g.Bus.Wait()
				return w
			}
			ctx := context.Background()
			if got := call(ctx, false); got.Code != http.StatusTooManyRequests {
				t.Fatalf("initial cooldown = %d, want 429", got.Code)
			}
			now = now.Add(time.Second)
			wantFails, wantHits := 1, int32(2)
			switch outcome {
			case "client_cancel":
				mode.Store(1)
				probeCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- call(probeCtx, true) }()
				select {
				case <-entered:
				case <-time.After(5 * time.Second):
					t.Fatal("probe did not reach upstream")
				}
				cancel()
				<-done
			case "ledger_intent_error":
				store, err := access.OpenSQLiteStore(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				if err := e.g.Ledger.AttachStore(store); err != nil {
					_ = store.Close()
					t.Fatal(err)
				}
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				got := call(ctx, false)
				if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "ledger_unavailable") || got.Header().Get("X-Tollarch-Request-Id") == "" {
					t.Fatalf("expected traced intent failure, got status=%d body=%s", got.Code, got.Body.String())
				}
				if err := e.g.Ledger.AttachStore(nil); err != nil {
					t.Fatal(err)
				}
				wantHits = 1
			case "stream_idle":
				mode.Store(1)
				prev := model.SetStreamIdleTimeout(60 * time.Millisecond)
				t.Cleanup(func() { model.SetStreamIdleTimeout(prev) })
				streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				defer cancel()
				call(streamCtx, true)
				wantFails = 2
			}
			h := e.g.RouterHealth()["a"]
			if hits.Load() != wantHits || h.HalfOpenInFlight || h.ConsecutiveFails != wantFails {
				t.Fatalf("unexpected completion: hits=%d want=%d health=%+v want failures=%d", hits.Load(), wantHits, h, wantFails)
			}
			if outcome == "stream_idle" {
				if h.State != HealthCooldown || !h.CooldownUntil.Equal(now.Add(30*time.Second)) {
					t.Fatalf("idle timeout must extend cooldown: %+v", h)
				}
				now = h.CooldownUntil
			}
			mode.Store(2)
			if got := call(ctx, false); got.Code != http.StatusOK || hits.Load() != wantHits+1 {
				t.Fatalf("next eligible request did not take over: status=%d hits=%d", got.Code, hits.Load())
			}
		})
	}
}

func TestCooldown5xxExponentialBackoffAndHalfOpenProbeFailure(t *testing.T) {
	e := setup(t)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		curTime = curTime.Add(d)
	}

	var statusCode atomic.Int32
	statusCode.Store(http.StatusBadGateway)
	_, aHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
		code := int(statusCode.Load())
		if code == 200 {
			poolReply(chatAPI)(w, r)
			return
		}
		w.WriteHeader(code)
	})
	// A second Chat route keeps "a" from being the model's only selectable route;
	// TestSoleRouteNeverCoolsOnTransientFailure covers that case. Requests are
	// pinned to "a" so that its cooldown answers 503 instead of moving to "b".
	_, other := addPoolDeployment(t, e, "b", chatAPI, 0, poolReply(chatAPI))
	e.g.Cfg.Profile = "selfhost"
	pinned := true

	send := func() int {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"ping"}]}`))
		req.Header.Set("Authorization", "Bearer kb")
		if pinned {
			req.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", "a"))
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		return w.Code
	}

	// Failure 1 (502) is only recorded.
	if code := send(); code != http.StatusBadGateway {
		t.Fatalf("first 502 status=%d, want 502", code)
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 || !h.CooldownUntil.IsZero() {
		t.Fatalf("a single 5xx must not cool the deployment, got %+v", h)
	}

	// Failure 2 (502) within the window -> 15s cooldown.
	advance(59 * time.Second)
	if code := send(); code != http.StatusBadGateway || aHits.Load() != 2 {
		t.Fatalf("second 502 status=%d hits=%d, want 502 and 2 hits", code, aHits.Load())
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || h.ConsecutiveFails != 1 || !h.CooldownUntil.Equal(curTime.Add(15*time.Second)) {
		t.Fatalf("expected 15s backoff on the 2nd failure in the window, got %+v", h)
	}

	// During 15s cooldown, skipped with 503 and 0 additional upstream hits.
	if code := send(); code != http.StatusServiceUnavailable || aHits.Load() != 2 {
		t.Fatalf("expected 503 during 15s cooldown, got code=%d hits=%d", code, aHits.Load())
	}

	// Advance 15s -> half-open probe fails with 503 -> extends to 30s.
	advance(15 * time.Second)
	statusCode.Store(http.StatusServiceUnavailable)
	if code := send(); code != http.StatusServiceUnavailable || aHits.Load() != 3 {
		t.Fatalf("expected half-open probe to run and hit upstream: code=%d hits=%d", code, aHits.Load())
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || h.ConsecutiveFails != 2 || !h.CooldownUntil.Equal(curTime.Add(30*time.Second)) {
		t.Fatalf("expected 30s backoff on 2nd failure, got %+v", h)
	}

	// Advance 29s -> still cooling; advance +1s -> half-open probe fails with 500 -> extends to 60s.
	advance(29 * time.Second)
	if code := send(); code != http.StatusServiceUnavailable || aHits.Load() != 3 {
		t.Fatalf("expected 503 at +29s, got code=%d hits=%d", code, aHits.Load())
	}
	advance(1 * time.Second)
	statusCode.Store(http.StatusInternalServerError)
	if code := send(); code != http.StatusInternalServerError || aHits.Load() != 4 {
		t.Fatalf("expected 3rd probe to hit upstream: code=%d hits=%d", code, aHits.Load())
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || h.ConsecutiveFails != 3 || !h.CooldownUntil.Equal(curTime.Add(60*time.Second)) {
		t.Fatalf("expected 60s backoff on 3rd failure, got %+v", h)
	}

	// Advance 60s -> half-open probe succeeds -> resets streak.
	advance(60 * time.Second)
	statusCode.Store(http.StatusOK)
	if code := send(); code != http.StatusOK || aHits.Load() != 5 {
		t.Fatalf("expected recovery at +60s, got code=%d hits=%d", code, aHits.Load())
	}
	if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
		t.Fatalf("expected healthy state after probe success, got %+v", h)
	}

	// Pre-execution transport errors (ErrProviderNotReached) fail over at once and
	// start a 15s cooldown on the second one in the window.
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	deadCh := Channel{
		ID: "dead", Name: "Dead", Protocol: string(chatAPI), BaseURL: dead.URL + "/v1",
		PublicModel: "pool", UpstreamModel: "dead-model", Priority: 30, Enabled: true,
	}
	if _, err := e.g.saveChannel(deadCh, true); err != nil {
		t.Fatalf("create dead channel: %v", err)
	}
	pinned = false
	if code := send(); code != http.StatusOK || aHits.Load() != 6 {
		t.Fatalf("expected failover from unreachable dead channel to a, got code=%d aHits=%d", code, aHits.Load())
	}
	if h := e.g.RouterHealth()["dead"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
		t.Fatalf("one ErrProviderNotReached must only be recorded, got %+v", h)
	}
	if code := send(); code != http.StatusOK || aHits.Load() != 7 {
		t.Fatalf("expected second failover from dead channel to a, got code=%d aHits=%d", code, aHits.Load())
	}
	if h := e.g.RouterHealth()["dead"]; h.State != HealthCooldown || h.ConsecutiveFails != 1 || !h.CooldownUntil.Equal(curTime.Add(15*time.Second)) {
		t.Fatalf("expected 15s cooldown on the 2nd ErrProviderNotReached, got %+v", h)
	}
	if other.Load() != 0 {
		t.Fatalf("a request reached the standby route %d times", other.Load())
	}
}

func TestSmoothWRR2To1DistributionAndCooldownTakeover(t *testing.T) {
	e := setup(t)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})
	advance := func(d time.Duration) {
		clockMu.Lock()
		defer clockMu.Unlock()
		curTime = curTime.Add(d)
	}

	var aFail atomic.Bool
	a, aHits := addPoolDeployment(t, e, "a", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		if aFail.Load() {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		poolReply(chatAPI)(w, r)
	})
	b, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	e.g.Cfg.Profile = "selfhost"
	statsSession(t, e)
	saveWeight := func(ch Channel, weight int) {
		t.Helper()
		ch.Weight = weight
		body, err := json.Marshal(ch)
		if err != nil {
			t.Fatal(err)
		}
		limitsRequest(t, e, "PUT", "/admin/api/channels/"+ch.ID, "alice", "", string(body), http.StatusOK)
	}
	saveWeight(a, 2) // b still has the default weight of 1.

	callOnce := func(waitBus bool) (int, string, string) {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"wrr"}]}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		if waitBus {
			e.g.Bus.Wait()
		}
		return w.Code, w.Header().Get("X-Tollarch-Provider"), w.Header().Get("X-Tollarch-Request-Id")
	}

	// 1. Sequential 6 requests verify smooth interleaving [a, b, a, a, b, a].
	var seq []string
	for range 6 {
		code, prov, reqID := callOnce(true)
		if code != http.StatusOK {
			t.Fatalf("unexpected status %d", code)
		}
		if len(seq) == 0 {
			t.Logf("request_id=%s", reqID)
		}
		seq = append(seq, prov)
	}
	wantSeq := []string{"provider-a", "provider-b", "provider-a", "provider-a", "provider-b", "provider-a"}
	for i := range wantSeq {
		if seq[i] != wantSeq[i] {
			t.Fatalf("smooth WRR sequence = %v, want %v", seq, wantSeq)
		}
	}

	// 2. Concurrent 30 requests: exact 20:10 split.
	aHits.Store(0)
	bHits.Store(0)
	var wg sync.WaitGroup
	errs := make(chan string, 30)
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, _, _ := callOnce(false)
			if code != http.StatusOK {
				errs <- fmt.Sprintf("status=%d", code)
			}
		}()
	}
	wg.Wait()
	e.g.Bus.Wait()
	close(errs)
	for errMsg := range errs {
		t.Fatalf("concurrent WRR failure: %s", errMsg)
	}
	if aHits.Load() != 20 || bHits.Load() != 10 {
		t.Fatalf("concurrent 30 requests split = %d:%d, want 20:10", aHits.Load(), bHits.Load())
	}

	// 3. Deployment a enters 60s cooldown -> b absorbs 100% of traffic without stale hits on a.
	aFail.Store(true)
	var triggered bool
	for range 5 {
		code, prov, _ := callOnce(true)
		if code != http.StatusOK {
			t.Fatalf("unexpected status during cooldown trigger: %d", code)
		}
		if e.g.RouterHealth()["a"].State == HealthCooldown {
			triggered = true
			if prov != "provider-b" {
				t.Fatalf("expected failover to b, got %s", prov)
			}
			break
		}
	}
	if !triggered {
		t.Fatal("deployment a did not enter cooldown")
	}

	aBefore := aHits.Load()
	bBefore := bHits.Load()
	for range 15 {
		code, prov, _ := callOnce(true)
		if code != http.StatusOK || prov != "provider-b" {
			t.Fatalf("expected b to take 100%% while a cooling, got status=%d prov=%s", code, prov)
		}
	}
	if aHits.Load() != aBefore || bHits.Load() != bBefore+15 {
		t.Fatalf("expected zero hits on cooling a and 15 on b: a=%d->%d b=%d->%d", aBefore, aHits.Load(), bBefore, bHits.Load())
	}

	// 4. Advance past 60s and heal a -> 2:1 WRR resumes cleanly (6 requests -> 4:2).
	aFail.Store(false)
	advance(61 * time.Second)
	aAfter := aHits.Load()
	bAfter := bHits.Load()
	for range 6 {
		code, _, _ := callOnce(true)
		if code != http.StatusOK {
			t.Fatalf("unexpected post-recovery status: %d", code)
		}
	}
	gotA := aHits.Load() - aAfter
	gotB := bHits.Load() - bAfter
	if gotA != 4 || gotB != 2 {
		t.Fatalf("expected 4:2 split after recovery, got %d:%d", gotA, gotB)
	}

	// A live edit must take effect on the next request without a router reset.
	saveWeight(b, 4)
	aBefore, bBefore = aHits.Load(), bHits.Load()
	for _, want := range []string{"provider-b", "provider-a", "provider-b"} {
		if code, got, _ := callOnce(true); code != http.StatusOK || got != want {
			t.Fatalf("after saving weights 2:4, got HTTP %d from %s, want 200 from %s", code, got, want)
		}
	}
	if aHits.Load()-aBefore != 1 || bHits.Load()-bBefore != 2 {
		t.Fatalf("after weight edit got %d:%d upstream calls, want 1:2", aHits.Load()-aBefore, bHits.Load()-bBefore)
	}

	// Sanity check JSON marshaling of RouterHealth().
	if raw, err := json.Marshal(e.g.RouterHealth()); err != nil || len(raw) == 0 {
		t.Fatalf("marshal RouterHealth: %v", err)
	}
}

func TestHalfOpenRuntimeRestoredAfterOwnerFinishes(t *testing.T) {
	e := setup(t)
	ch, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	ch.CredentialEnv = "TOLLARCH_TEST_PROBE_LEASE"
	t.Setenv(ch.CredentialEnv, "test-marker-a")
	e.g.channels.mu.Lock()
	e.g.channels.rows = []Channel{ch}
	e.g.channels.mu.Unlock()
	c := candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision}
	rs := e.g.router()
	now := time.Now()
	e.g.SetRouterClock(func() time.Time { return now })
	finish, skip := rs.acquireAttempt(e.g, c)
	if skip != nil {
		t.Fatal(skip)
	}
	finish(http.StatusTooManyRequests, nil, "1", false)
	now = now.Add(time.Second)
	type completion = func(int, error, string, bool)
	winners := make(chan completion, 20)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			if done, skipped := rs.acquireAttempt(e.g, c); skipped == nil {
				winners <- done
			}
		}()
	}
	close(start)
	wg.Wait()
	if len(winners) != 1 {
		t.Fatalf("got %d simultaneous owners", len(winners))
	}
	t.Setenv(ch.CredentialEnv, "test-marker-b")
	(<-winners)(http.StatusOK, nil, "", false)
	t.Setenv(ch.CredentialEnv, "test-marker-a")
	next, skip := rs.acquireAttempt(e.g, c)
	if skip != nil {
		t.Fatalf("restored config retained completed lease: %+v", skip)
	}
	next(http.StatusOK, nil, "", false)
}

func TestHalfOpenSealedCredentialWithEnv(t *testing.T) {
	t.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(45))
	const sealedMarker = "half-open-sealed-test-marker"
	const envMarker = "half-open-env-test-marker"
	const credEnv = "TOLLARCH_TEST_ROUTER_SEALED_ENV"
	t.Setenv(credEnv, envMarker)

	e := setup(t)
	var sealedHits atomic.Int32
	ch, hits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+sealedMarker {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		sealedHits.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	ch.CredentialEnv = credEnv
	cred, err := sealConnectionSecret(ch.secretScopeID(), ch.BaseURL, sealedMarker)
	if err != nil {
		t.Fatal(err)
	}
	ch.sealedSecret = cred.Envelope
	e.g.channels.mu.Lock()
	e.g.channels.rows = []Channel{ch}
	e.g.channels.mu.Unlock()

	var now = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	body := json.RawMessage(`{"model":"pool","messages":[{"role":"user","content":"ping"}]}`)
	code, _, raw := e.do(http.MethodPost, "/v1/chat/completions", "kb", body)
	if code != http.StatusTooManyRequests || hits.Load() != 1 || sealedHits.Load() != 1 {
		t.Fatalf("sealed deployment did not reach upstream using its effective credential: status=%d hits=%d sealed_hits=%d", code, hits.Load(), sealedHits.Load())
	}
	if strings.Contains(raw, sealedMarker) || strings.Contains(raw, envMarker) {
		t.Fatal("credential marker leaked in member response")
	}
	if h := e.g.RouterHealth()[ch.ID]; h.State != HealthCooldown || h.ConsecutiveFails != 1 {
		t.Fatalf("sealed deployment cooldown not recorded: %+v", h)
	}
	t.Setenv(credEnv, "half-open-replaced-env-test-marker")
	if h := e.g.RouterHealth()[ch.ID]; h.State != HealthCooldown || h.ConsecutiveFails != 1 {
		t.Fatalf("unused environment credential changed health: %+v", h)
	}
}

func TestHalfOpenLateSuccessAtCooldownBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		advance time.Duration
		want    int32
	}{
		{"before_expiry", time.Second - time.Nanosecond, 20},
		{"at_expiry", time.Second, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			ch, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
			c := candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision}
			rs := e.g.router()
			now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
			e.g.SetRouterClock(func() time.Time { return now })
			late, skip := rs.acquireAttempt(e.g, c)
			if skip != nil {
				t.Fatal(skip)
			}
			failure, skip := rs.acquireAttempt(e.g, c)
			if skip != nil {
				t.Fatal(skip)
			}
			failure(http.StatusTooManyRequests, nil, "1", false)
			now = now.Add(tc.advance)
			late(http.StatusOK, nil, "", false)

			var admitted atomic.Int32
			var wg sync.WaitGroup
			start := make(chan struct{})
			for range 20 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					<-start
					if _, skip := rs.acquireAttempt(e.g, c); skip == nil {
						admitted.Add(1)
					}
				}()
			}
			close(start)
			wg.Wait()
			if got := admitted.Load(); got != tc.want {
				t.Fatalf("late success changed cooldown admission: got %d simultaneous attempts, want %d", got, tc.want)
			}
		})
	}
}

func TestHalfOpenRestoredRuntimeRejectsReplacedOwner(t *testing.T) {
	e := setup(t)
	ch, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	ch.CredentialEnv = "TOLLARCH_TEST_ROUTER_REPLACED_OWNER"
	t.Setenv(ch.CredentialEnv, "half-open-runtime-a-test-marker")
	e.g.channels.mu.Lock()
	e.g.channels.rows = []Channel{ch}
	e.g.channels.mu.Unlock()
	c := candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision}
	rs := e.g.router()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	acquire := func() func(int, error, string, bool) {
		t.Helper()
		finish, skip := rs.acquireAttempt(e.g, c)
		if skip != nil {
			t.Fatal(skip)
		}
		return finish
	}
	acquire()(http.StatusTooManyRequests, nil, "1", false)
	now = now.Add(time.Second)
	old := acquire()

	t.Setenv(ch.CredentialEnv, "half-open-runtime-b-test-marker")
	acquire()(http.StatusTooManyRequests, nil, "1", false)
	t.Setenv(ch.CredentialEnv, "half-open-runtime-a-test-marker")
	acquire()(http.StatusTooManyRequests, nil, "1", false)
	now = now.Add(time.Second)
	current := acquire()
	before := e.g.RouterHealth()[ch.ID]
	old(http.StatusOK, nil, "", false)
	if got := e.g.RouterHealth()[ch.ID]; !got.HalfOpenInFlight || got != before {
		t.Fatalf("old probe changed replacement after A-B-A: before=%+v after=%+v", before, got)
	}
	current(http.StatusOK, nil, "", false)
	if got := e.g.RouterHealth()[ch.ID]; got.State != HealthHealthy {
		t.Fatalf("replacement probe did not recover health: %+v", got)
	}
}
