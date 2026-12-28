package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/affinity"
)

func TestSessionAffinityKeyDerivationPriorityOrder(t *testing.T) {
	const keyID = "key-alice-001"
	const rawExplicit = "explicit-sess-xyz"
	const rawPCK = "pck-cache-abc"
	const rawClient = "cc-client-123"
	const sysMsg = "You are a helpful coding assistant."
	const userMsg = "Explain prompt caching."

	baseBody := func() map[string]any {
		return map[string]any{
			"model": "claude-sonnet",
			"messages": []any{
				map[string]any{"role": "system", "content": sysMsg},
				map[string]any{"role": "user", "content": userMsg},
			},
		}
	}

	// 1. Explicit session ID wins over everything else.
	req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req1.Header.Set("X-Session-Id", rawExplicit)
	req1.Header.Set("X-Claude-Code-Session-Id", rawClient)
	b1 := baseBody()
	b1["prompt_cache_key"] = rawPCK
	fp1, src1, ok1 := extractSessionAffinityKey(keyID, req1, b1)
	if !ok1 || src1 != affinity.SourceHeaderOrField {
		t.Fatalf("expected SourceHeaderOrField, got (%q, %v)", src1, ok1)
	}
	if strings.Contains(fp1, rawExplicit) || strings.Contains(fp1, keyID) {
		t.Fatalf("fingerprint leaked raw session ID or keyID: %q", fp1)
	}

	// 2. prompt_cache_key wins over client session and message hash.
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req2.Header.Set("X-Claude-Code-Session-Id", rawClient)
	b2 := baseBody()
	b2["prompt_cache_key"] = rawPCK
	fp2, src2, ok2 := extractSessionAffinityKey(keyID, req2, b2)
	if !ok2 || src2 != affinity.SourcePromptCacheKey {
		t.Fatalf("expected SourcePromptCacheKey, got (%q, %v)", src2, ok2)
	}
	if fp2 == fp1 {
		t.Fatalf("different sources must produce distinct fingerprints")
	}

	// 3. Client session field (header or metadata.user_id with _session_) wins over message hash.
	req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req3.Header.Set("X-Claude-Code-Session-Id", rawClient)
	fp3, src3, ok3 := extractSessionAffinityKey(keyID, req3, baseBody())
	if !ok3 || src3 != affinity.SourceClientSession {
		t.Fatalf("expected SourceClientSession, got (%q, %v)", src3, ok3)
	}
	if fp3 == fp2 || fp3 == fp1 {
		t.Fatalf("expected distinct fingerprint for client session")
	}

	// Anthropic metadata.user_id containing _session_ also maps to SourceClientSession.
	req3b := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	b3b := baseBody()
	b3b["metadata"] = map[string]any{"user_id": "user_abc_account__session_550e8400"}
	_, src3b, ok3b := extractSessionAffinityKey(keyID, req3b, b3b)
	if !ok3b || src3b != affinity.SourceClientSession {
		t.Fatalf("expected SourceClientSession for metadata.user_id, got (%q, %v)", src3b, ok3b)
	}

	// 4. Fallback: SHA-256 hash of first system message + first user message.
	req4 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	fp4, src4, ok4 := extractSessionAffinityKey(keyID, req4, baseBody())
	if !ok4 || src4 != affinity.SourceMessageHash {
		t.Fatalf("expected SourceMessageHash, got (%q, %v)", src4, ok4)
	}
	if strings.Contains(fp4, sysMsg) || strings.Contains(fp4, userMsg) {
		t.Fatalf("fingerprint leaked prompt text: %q", fp4)
	}

	// Empty request yields no session key.
	req5 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	if _, src5, ok5 := extractSessionAffinityKey(keyID, req5, map[string]any{"model": "claude-sonnet"}); ok5 || src5 != affinity.SourceNone {
		t.Fatalf("expected no session key, got (%q, %v)", src5, ok5)
	}
}

func TestSessionAffinityIsolatesMembersWithIdenticalPrompts(t *testing.T) {
	body := map[string]any{
		"model": "aff-model",
		"messages": []any{
			map[string]any{"role": "system", "content": "Shared org system prompt that exceeds minimum prefix length for caching."},
			map[string]any{"role": "user", "content": "Identical user prompt sent by two different members."},
		},
	}

	// Same prompt without explicit session ID.
	reqA := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	reqB := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	fpA, srcA, okA := extractSessionAffinityKey("member-key-alice", reqA, body)
	fpB, srcB, okB := extractSessionAffinityKey("member-key-bob", reqB, body)
	if !okA || !okB || srcA != affinity.SourceMessageHash || srcB != affinity.SourceMessageHash {
		t.Fatalf("unexpected extraction result: A=(%q,%v) B=(%q,%v)", srcA, okA, srcB, okB)
	}
	if fpA == fpB {
		t.Fatalf("two members with identical prompts must NEVER share an affinity fingerprint")
	}

	// Same prompt AND identical explicit session ID still isolated by keyID.
	reqA.Header.Set("X-Session-Id", "shared-session-42")
	reqB.Header.Set("X-Session-Id", "shared-session-42")
	fpA2, _, okA2 := extractSessionAffinityKey("member-key-alice", reqA, body)
	fpB2, _, okB2 := extractSessionAffinityKey("member-key-bob", reqB, body)
	if !okA2 || !okB2 || fpA2 == fpB2 {
		t.Fatalf("two members with identical explicit session ID must NEVER share an affinity fingerprint")
	}
}

func TestSessionAffinityFailoverAndHigherTierRecovery(t *testing.T) {
	e := limitsFixture(t)
	curTime := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})

	var failHigh atomic.Bool
	var hitsHigh, hitsLow atomic.Int32

	makeServer := func(label string, fail *atomic.Bool, hits *atomic.Int32) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			if fail != nil && fail.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited","type":"rate_limit_error"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chat-" + label,
				"object":  "chat.completion",
				"model":   "up-" + label,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 100, "completion_tokens": 10},
			})
		}))
		t.Cleanup(s.Close)
		return s
	}

	sHigh := makeServer("high", &failHigh, &hitsHigh)
	sLow := makeServer("low", nil, &hitsLow)

	saveDep := func(id, url string, priority int32) Channel {
		ch := geminiPairChannel(string(chatAPI), url, "tier-model", "up-"+id)
		ch.ID = id
		ch.Name = id
		ch.Priority = priority
		saved, err := e.g.saveChannel(ch, true)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	depHigh := saveDep("dep-high", sHigh.URL, 20)
	depLow := saveDep("dep-low", sLow.URL, 10)

	call := func(sessID string) int {
		t.Helper()
		b := []byte(`{"model":"tier-model","messages":[{"role":"user","content":"hello"}]}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Session-Id", sessID)
		w := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		return w.Code
	}

	const sess = "aff-failover-sess-01"

	// Turn 1: hits higher-priority deployment.
	if code := call(sess); code != http.StatusOK || hitsHigh.Load() != 1 {
		t.Fatalf("turn 1: code=%d hitsHigh=%d hitsLow=%d", code, hitsHigh.Load(), hitsLow.Load())
	}

	// Turn 2: depHigh returns 429 (cooldown 30s) -> fails over to depLow and records depLow.
	failHigh.Store(true)
	if code := call(sess); code != http.StatusOK || hitsLow.Load() != 1 {
		t.Fatalf("turn 2 failover: code=%d hitsHigh=%d hitsLow=%d", code, hitsHigh.Load(), hitsLow.Load())
	}
	snap := e.g.AffinityStore().Snapshot()
	foundLow := false
	for _, entry := range snap {
		if entry.PublicModel == "tier-model" && entry.DeploymentID == depLow.ID {
			foundLow = true
		}
	}
	if !foundLow {
		t.Fatalf("expected backup depLow (%s) to be recorded after failover, got %+v", depLow.ID, snap)
	}

	// Advance past cooldown (35s) and restore depHigh -> turn 3 returns to higher tier.
	failHigh.Store(false)
	clockMu.Lock()
	curTime = curTime.Add(35 * time.Second)
	clockMu.Unlock()

	beforeHigh := hitsHigh.Load()
	if code := call(sess); code != http.StatusOK || hitsHigh.Load() != beforeHigh+1 {
		t.Fatalf("turn 3 recovery: code=%d hitsHigh=%d (before=%d) depHigh=%s", code, hitsHigh.Load(), beforeHigh, depHigh.ID)
	}
	events := e.g.SessionAffinityEvents()
	sawRecovered := false
	for _, ev := range events {
		if ev.Model == "tier-model" && ev.Reason == AffinityReasonReleasedHigherTier {
			sawRecovered = true
		}
		if strings.Contains(ev.Fingerprint, sess) {
			t.Fatalf("raw session ID leaked into trace event: %+v", ev)
		}
	}
	if !sawRecovered {
		t.Fatalf("expected trace reason %q after higher-tier recovery, got %+v", AffinityReasonReleasedHigherTier, events)
	}
}

func TestSessionAffinityReleaseAndSkipReasons(t *testing.T) {
	e := limitsFixture(t)
	curTime := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})

	newDep := func(label string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chat-" + label,
				"object":  "chat.completion",
				"model":   "up-" + label,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
				"usage":   map[string]any{"prompt_tokens": 50, "completion_tokens": 10},
			})
		}))
		t.Cleanup(s.Close)
		return s
	}

	sA, sB := newDep("a"), newDep("b")
	saveDep := func(id, url string) Channel {
		ch := geminiPairChannel(string(chatAPI), url, "reason-model", "up-"+id)
		ch.ID = id
		ch.Name = id
		ch.Priority = 10
		saved, err := e.g.saveChannel(ch, true)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	chA := saveDep("r-dep-a", sA.URL)
	_ = saveDep("r-dep-b", sB.URL)

	call := func(headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		b := []byte(`{"model":"reason-model","messages":[{"role":"user","content":"hi"}]}`)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("call failed: %d %s", w.Code, w.Body)
		}
		return w
	}

	lastReason := func() AffinityTraceReason {
		t.Helper()
		evs := e.g.SessionAffinityEvents()
		if len(evs) == 0 {
			t.Fatal("expected at least one session affinity trace event")
		}
		return evs[len(evs)-1].Reason
	}

	// 1. No session key.
	wNoKey := call(nil)
	if got := lastReason(); got != AffinityReasonNoSessionKey {
		t.Fatalf("no key: got %q, want %q", got, AffinityReasonNoSessionKey)
	}

	// 2. Explicit session pin skips affinity.
	pinToken := wNoKey.Header().Get("X-Portico-Session-Pin")
	if pinToken == "" {
		_ = chA
		t.Fatal("expected X-Portico-Session-Pin header on response")
	}
	call(map[string]string{"X-Session-Id": "pin-sess", "X-Portico-Session-Pin": pinToken})
	if got := lastReason(); got != AffinityReasonSkippedPin {
		t.Fatalf("pin: got %q, want %q", got, AffinityReasonSkippedPin)
	}

	// 3. Per-model opt-out skips affinity.
	e.g.SetModelAffinityEnabled("reason-model", false)
	if e.g.IsModelAffinityEnabled("reason-model") {
		t.Fatal("expected IsModelAffinityEnabled to be false")
	}
	call(map[string]string{"X-Session-Id": "optout-sess"})
	if got := lastReason(); got != AffinityReasonSkippedDisabledModel {
		t.Fatalf("disabled model: got %q, want %q", got, AffinityReasonSkippedDisabledModel)
	}
	e.g.SetModelAffinityEnabled("reason-model", true)

	// 4. New session -> miss_new, second turn -> reused.
	call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonMissNew {
		t.Fatalf("new session: got %q, want %q", got, AffinityReasonMissNew)
	}
	wReused := call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonReused {
		t.Fatalf("reused session: got %q, want %q", got, AffinityReasonReused)
	}
	reqID := wReused.Header().Get("X-Portico-Request-Id")
	if ev, ok := e.g.SessionAffinityEventForRequest(reqID); !ok || ev.Reason != AffinityReasonReused || ev.RequestID != reqID {
		t.Fatalf("expected SessionAffinityEventForRequest(%q) reused event, got (%+v, %v)", reqID, ev, ok)
	}

	// 5. Idle expiry (default 60 minutes) -> miss_expired.
	clockMu.Lock()
	curTime = curTime.Add(affinity.DefaultTTL + time.Second)
	clockMu.Unlock()
	call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonMissExpired {
		t.Fatalf("expired session: got %q, want %q", got, AffinityReasonMissExpired)
	}

	// 6. Config revision change on sticky deployment -> released_revision.
	snap := e.g.AffinityStore().Snapshot()
	var stickyID string
	for _, entry := range snap {
		if entry.PublicModel == "reason-model" {
			stickyID = entry.DeploymentID
		}
	}
	if stickyID == "" {
		t.Fatal("expected sticky entry after re-warm")
	}
	var stickyCh Channel
	var ok bool
	for _, ch := range e.g.channels.snapshot() {
		if ch.ID == stickyID {
			stickyCh, ok = ch, true
			break
		}
	}
	if !ok {
		t.Fatalf("missing channel %s", stickyID)
	}
	stickyCh.Weight = 5
	if _, err := e.g.saveChannel(stickyCh, false); err != nil {
		t.Fatal(err)
	}
	call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonReleasedRevision {
		t.Fatalf("revision change: got %q, want %q", got, AffinityReasonReleasedRevision)
	}

	// 7. Disable sticky deployment -> released_disabled.
	snap = e.g.AffinityStore().Snapshot()
	stickyID = ""
	for _, entry := range snap {
		if entry.PublicModel == "reason-model" {
			stickyID = entry.DeploymentID
		}
	}
	ok = false
	for _, ch := range e.g.channels.snapshot() {
		if ch.ID == stickyID {
			stickyCh, ok = ch, true
			break
		}
	}
	if !ok {
		t.Fatalf("missing channel %s", stickyID)
	}
	stickyCh.Enabled = false
	if _, err := e.g.saveChannel(stickyCh, false); err != nil {
		t.Fatal(err)
	}
	call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonReleasedDisabled {
		t.Fatalf("disabled deployment: got %q, want %q", got, AffinityReasonReleasedDisabled)
	}
}

func TestSessionAffinityCapacityBoundEviction(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	store := affinity.NewStore(affinity.Config{
		TTL:      affinity.DefaultTTL,
		Capacity: 3,
		Now:      func() time.Time { return now },
	})

	for i := 1; i <= 3; i++ {
		fp := affinity.Fingerprint("key-1", fmt.Sprintf("sess-%d", i))
		store.Record(affinity.RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "m1",
			DeploymentID:   fmt.Sprintf("dep-%d", i),
			ConfigRevision: 1,
			Success:        true,
		})
	}
	if store.Len() != 3 {
		t.Fatalf("expected len 3, got %d", store.Len())
	}

	// Touch sess-1 so sess-2 becomes the LRU entry.
	fp1 := affinity.Fingerprint("key-1", "sess-1")
	store.Rank([]affinity.Candidate{
		{DeploymentID: "dep-1", Priority: 10, Weight: 1, Enabled: true, Authorized: true, ConfigRevision: 1},
	}, affinity.RankOptions{Fingerprint: fp1, PublicModel: "m1"})

	// Insert sess-4 -> must evict sess-2, keeping sess-1, sess-3, sess-4.
	fp4 := affinity.Fingerprint("key-1", "sess-4")
	store.Record(affinity.RecordOutcome{
		Fingerprint:    fp4,
		PublicModel:    "m1",
		DeploymentID:   "dep-4",
		ConfigRevision: 1,
		Success:        true,
	})
	if store.Len() != 3 {
		t.Fatalf("expected bounded len 3 after eviction, got %d", store.Len())
	}
	snap := store.Snapshot()
	fp2 := affinity.Fingerprint("key-1", "sess-2")
	for _, e := range snap {
		if e.Fingerprint == fp2 {
			t.Fatalf("expected LRU entry sess-2 to be evicted, got %+v", snap)
		}
	}
}
