package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/affinity"
)

func TestSessionAffinityKeyDerivationPriorityOrder(t *testing.T) {
	g := &Gateway{}
	p := &access.Principal{User: "member-alice", KeyID: "key-alice-001"}
	const sysMsg = "You are a helpful coding assistant. Give short examples."
	const userMsg = "Explain prompt caching."
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	req.Header.Set("X-Claude-Code-Session-Id", "claude-session")
	req.Header.Set("Session-Id", "codex-session")
	req.Header.Set("X-Session-Id", "explicit-session")
	body := map[string]any{
		"model":            "claude-sonnet",
		"metadata":         map[string]any{"user_id": "user_abc_account_def_session_550e8400"},
		"prompt_cache_key": "cache-key",
		"messages": []any{
			map[string]any{"role": "system", "content": sysMsg},
			map[string]any{"role": "user", "content": userMsg},
		},
	}

	// Remove the winning signal each time. Dispatch must select the next one.
	seen := make(map[string]affinity.SignalSource2026)
	check := func(want affinity.SignalSource2026) {
		t.Helper()
		got := g.extractRequestAffinity(p, "claude-sonnet", req, body, "")
		if got.signalSource != want || got.fingerprint == "" {
			t.Fatalf("want a fingerprint from %q, got source %q, empty=%v", want, got.signalSource, got.fingerprint == "")
		}
		if prev, ok := seen[got.fingerprint]; ok {
			t.Fatalf("sources %q and %q shared a fingerprint", prev, want)
		}
		seen[got.fingerprint] = want
		for _, raw := range []string{p.User, p.KeyID, "claude-session", "550e8400", "codex-session", "explicit-session", "cache-key", sysMsg, userMsg} {
			if strings.Contains(got.fingerprint, raw) {
				t.Fatalf("fingerprint from %q contains raw input", want)
			}
		}
	}
	check(affinity.SignalClaudeCodeHeader)
	req.Header.Del("X-Claude-Code-Session-Id")
	check(affinity.SignalAnthropicMetadataSession)
	delete(body, "metadata")
	check(affinity.SignalCodexSessionHeader)
	req.Header.Del("Session-Id")
	check(affinity.SignalAgentSessionHeader)
	req.Header.Del("X-Session-Id")
	check(affinity.SignalPromptCacheOrConv)
	delete(body, "prompt_cache_key")
	check(affinity.SignalFallbackPrefixHash)
	delete(body, "messages")
	if got := g.extractRequestAffinity(p, "claude-sonnet", req, body, ""); got.fingerprint != "" || got.signalSource != affinity.SignalNone {
		t.Fatal("a model alone must not give a session fingerprint")
	}
}

func TestSessionAffinityIsolatesMembersWithIdenticalPrompts(t *testing.T) {
	g := &Gateway{}
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
	body := map[string]any{
		"messages": []any{
			map[string]any{"role": "system", "content": "Shared org system prompt that exceeds minimum prefix length for caching."},
			map[string]any{"role": "user", "content": "Identical user prompt sent by two different members."},
		},
	}
	check := func(want affinity.SignalSource2026) {
		t.Helper()
		fingerprint := func(user, key string) string {
			t.Helper()
			p := &access.Principal{User: user, KeyID: key}
			got := g.extractRequestAffinity(p, "claude-sonnet", req, body, "")
			if got.signalSource != want || got.fingerprint == "" {
				t.Fatalf("expected a fingerprint from %q, got source %q", want, got.signalSource)
			}
			return got.fingerprint
		}
		alice := fingerprint("alice", "key-1")
		if alice == fingerprint("bob", "key-2") {
			t.Fatalf("two members shared a fingerprint from %q", want)
		}
		if alice != fingerprint("alice", "key-3") {
			t.Fatalf("rotating a member key changed the fingerprint from %q", want)
		}
	}
	check(affinity.SignalFallbackPrefixHash)
	req.Header.Set("X-Session-Id", "shared-session-42")
	check(affinity.SignalAgentSessionHeader)
}

// A single request may try more than one tier. Read its last decision
// even when another request has since completed on this replica.
func fixtureAffinityDecision(g *Gateway, requestID string) (SessionAffinityEvent, bool) {
	if requestID != "" {
		g.affinity.mu.Lock()
		defer g.affinity.mu.Unlock()
		for _, event := range slices.Backward(g.affinity.traceEvents) {
			if event.RequestID == requestID {
				return event, true
			}
		}
	}
	return SessionAffinityEvent{}, false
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
		e.requestHandler().ServeHTTP(w, req)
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
	e.g.affinity.mu.Lock()
	events := slices.Clone(e.g.affinity.traceEvents)
	e.g.affinity.mu.Unlock()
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
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("call failed: %d %s", w.Code, w.Body)
		}
		return w
	}

	lastReason := func() AffinityTraceReason {
		t.Helper()
		e.g.affinity.mu.Lock()
		defer e.g.affinity.mu.Unlock()
		evs := e.g.affinity.traceEvents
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
	pinToken := wNoKey.Header().Get("X-Tollarch-Session-Pin")
	if pinToken == "" {
		_ = chA
		t.Fatal("expected X-Tollarch-Session-Pin header on response")
	}
	call(map[string]string{"X-Session-Id": "pin-sess", "X-Tollarch-Session-Pin": pinToken})
	if got := lastReason(); got != AffinityReasonSkippedPin {
		t.Fatalf("pin: got %q, want %q", got, AffinityReasonSkippedPin)
	}

	// 3. Per-model opt-out skips affinity.
	store := e.g.AffinityStore()
	store.SetModelEnabled("reason-model", false)
	if store.IsModelEnabled("reason-model") {
		t.Fatal("expected model affinity to be disabled")
	}
	call(map[string]string{"X-Session-Id": "optout-sess"})
	if got := lastReason(); got != AffinityReasonSkippedDisabledModel {
		t.Fatalf("disabled model: got %q, want %q", got, AffinityReasonSkippedDisabledModel)
	}
	store.SetModelEnabled("reason-model", true)
	if !store.IsModelEnabled("reason-model") {
		t.Fatal("expected model affinity to be restored")
	}

	// 4. New session -> miss_new, second turn -> reused.
	wNew := call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonMissNew {
		t.Fatalf("new session: got %q, want %q", got, AffinityReasonMissNew)
	}
	wReused := call(map[string]string{"X-Session-Id": "sticky-sess"})
	if got := lastReason(); got != AffinityReasonReused {
		t.Fatalf("reused session: got %q, want %q", got, AffinityReasonReused)
	}
	reqID := wReused.Header().Get("X-Tollarch-Request-Id")
	if ev, ok := fixtureAffinityDecision(e.g, reqID); !ok || ev.Reason != AffinityReasonReused || ev.RequestID != reqID {
		t.Fatalf("expected request %q to have a reused event, got (%+v, %v)", reqID, ev, ok)
	}

	firstID := wNew.Header().Get("X-Tollarch-Request-Id")
	if ev, ok := fixtureAffinityDecision(e.g, firstID); !ok || ev.RequestID != firstID || ev.Reason != AffinityReasonMissNew {
		t.Fatalf("expected the earlier request %q to remain a new session, got (%+v, %v)", firstID, ev, ok)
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
