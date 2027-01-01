package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/affinity"
)

func TestAffinityLiveHRWSignalsLocalityAndCacheBreakTelemetry(t *testing.T) {
	e := limitsFixture(t)
	curTime := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	e.g.SetRouterClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	})

	var mu sync.Mutex
	depHits := map[string]int{}
	lastDep := ""
	cacheReadToReport := 120

	newDepServer := func(label string) *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			mu.Lock()
			depHits[label]++
			lastDep = label
			cr := cacheReadToReport
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chat-" + label,
				"object":  "chat.completion",
				"model":   "up-" + label,
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "from " + label}, "finish_reason": "stop"}},
				"usage": map[string]any{
					"prompt_tokens":         200,
					"completion_tokens":     20,
					"prompt_tokens_details": map[string]any{"cached_tokens": cr},
				},
			})
		}))
		t.Cleanup(s.Close)
		return s
	}

	sA, sB, sC := newDepServer("dep-a"), newDepServer("dep-b"), newDepServer("dep-c")
	saveDep := func(label, url string, weight int) Channel {
		ch := geminiPairChannel(string(chatAPI), url, "aff-model", "up-"+label)
		ch.ID = "id-" + label
		ch.Name = label
		ch.Priority = 10
		ch.Weight = weight
		saved, err := e.g.saveChannel(ch, true)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	chA := saveDep("dep-a", sA.URL, 1)
	chB := saveDep("dep-b", sB.URL, 1)
	chC := saveDep("dep-c", sC.URL, 2) // weighted HRW: depC has 2x weight

	callModel := func(headers map[string]string, bodyObj map[string]any) string {
		t.Helper()
		b, _ := json.Marshal(bodyObj)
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
		mu.Lock()
		got := lastDep
		mu.Unlock()
		return got
	}

	longSystem := "You are Tollarch Enterprise Coding Agent with deterministic prompt cache affinity enabled across multi-turn sessions."
	baseMessages := func(userMsg string) []any {
		return []any{
			map[string]any{"role": "system", "content": longSystem},
			map[string]any{"role": "user", "content": userMsg},
		}
	}

	// 1. Verify every 2026 client session signal extracts a deterministic sticky route across 5 consecutive turns.
	signalTests := []struct {
		name    string
		headers map[string]string
		body    map[string]any
	}{
		{
			name:    "claude-code-header",
			headers: map[string]string{"X-Claude-Code-Session-Id": "cc-sess-alpha-001"},
			body:    map[string]any{"model": "aff-model", "messages": baseMessages("turn")},
		},
		{
			name:    "anthropic-metadata-user-id",
			headers: nil,
			body: map[string]any{
				"model":    "aff-model",
				"metadata": map[string]any{"user_id": "user_0123456789abcdef_account__session_550e8400-e29b-41d4-a716-446655440000"},
				"messages": baseMessages("turn"),
			},
		},
		{
			name:    "codex-session-header",
			headers: map[string]string{"Session-Id": "codex-sess-beta-002"},
			body:    map[string]any{"model": "aff-model", "messages": baseMessages("turn")},
		},
		{
			name:    "codex-thread-id-header",
			headers: map[string]string{"thread-id": "codex-thread-gamma-003"},
			body:    map[string]any{"model": "aff-model", "messages": baseMessages("turn")},
		},
		{
			name:    "x-session-id-and-opencode",
			headers: map[string]string{"x-opencode-session": "oc-sess-delta-004"},
			body:    map[string]any{"model": "aff-model", "messages": baseMessages("turn")},
		},
		{
			name:    "prompt-cache-key",
			headers: nil,
			body:    map[string]any{"model": "aff-model", "prompt_cache_key": "pck-epsilon-005", "messages": baseMessages("turn")},
		},
		{
			name:    "canonical-prefix-fingerprint-fallback",
			headers: nil,
			body:    map[string]any{"model": "aff-model", "messages": baseMessages("First user turn stays fixed across follow-up assistant/user turns")},
		},
	}

	for _, st := range signalTests {
		t.Run(st.name, func(t *testing.T) {
			first := callModel(st.headers, st.body)
			for turn := 0; turn < 4; turn++ {
				got := callModel(st.headers, st.body)
				if got != first {
					t.Fatalf("%s drifted on turn %d: got %s, want sticky %s", st.name, turn+2, got, first)
				}
			}
		})
	}

	// Verify conversation.id extraction produces SignalPromptCacheOrConversation.
	pBob, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	convAff := e.g.extractRequestAffinity(pBob, "aff-model", httptest.NewRequest("POST", "/v1/responses", nil), map[string]any{"conversation": map[string]any{"id": "conv-005"}}, "")
	if convAff.fingerprint == "" || convAff.signalSource != affinity.SignalPromptCacheOrConv {
		t.Fatalf("conversation.id affinity = %+v", convAff)
	}

	// Bare metadata.user_id without _session_ and short prompt (<64B) must NOT create sticky session key; falls back to Smooth WRR across depA/depB/depC.
	wrrSeen := map[string]int{}
	for i := 0; i < 8; i++ {
		dep := callModel(nil, map[string]any{
			"model":    "aff-model",
			"metadata": map[string]any{"user_id": "user_987654321_bare"},
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
		})
		wrrSeen[dep]++
	}
	if len(wrrSeen) < 3 {
		t.Fatalf("bare user_id + short prompt should distribute via Smooth WRR across all 3 deployments, got %v", wrrSeen)
	}
	if wrrSeen["dep-a"] != 2 || wrrSeen["dep-b"] != 2 || wrrSeen["dep-c"] != 4 {
		t.Fatalf("saved weights 1:1:2 should split eight requests 2:2:4, got %v", wrrSeen)
	}

	// 2. Weighted HRW distribution & 0% unnecessary migration when depB is disabled.
	assignBefore := make(map[string]string, 80)
	dist := map[string]int{}
	for i := 0; i < 80; i++ {
		sid := fmt.Sprintf("hrw-session-%03d", i)
		dep := callModel(map[string]string{"X-Session-Id": sid}, map[string]any{"model": "aff-model", "messages": baseMessages("hello")})
		assignBefore[sid] = dep
		dist[dep]++
	}
	// depC (weight 2) should receive noticeably more sessions than depA (weight 1) or depB (weight 1).
	if dist["dep-c"] <= dist["dep-a"] || dist["dep-a"] == 0 || dist["dep-b"] == 0 {
		t.Fatalf("expected weighted HRW distribution favoring depC (weight 2), got %v", dist)
	}

	// Disable depB -> sessions on depA and depC must experience 0% migration!
	chB.Enabled = false
	if chB, err = e.g.saveChannel(chB, false); err != nil {
		t.Fatal(err)
	}
	for sid, prevDep := range assignBefore {
		nowDep := callModel(map[string]string{"X-Session-Id": sid}, map[string]any{"model": "aff-model", "messages": baseMessages("hello")})
		if nowDep == "dep-b" {
			t.Fatalf("disabled depB still received traffic for %s", sid)
		}
		if (prevDep == "dep-a" || prevDep == "dep-c") && nowDep != prevDep {
			t.Fatalf("HRW locality violated for %s: migrated from healthy %s to %s", sid, prevDep, nowDep)
		}
	}
	chB.Enabled = true
	chB, err = e.g.saveChannel(chB, false)
	if err != nil {
		t.Fatal(err)
	}

	// 3. Cache-break telemetry when cache_read_tokens drops across consecutive turns on the same affinity key.
	const teleSess = "telemetry-cache-break-sess"
	hdrs := map[string]string{"X-Claude-Code-Session-Id": teleSess}

	// Turn 1: high cache_read_tokens = 160 (eligible hit).
	mu.Lock()
	cacheReadToReport = 160
	mu.Unlock()
	primaryDep := callModel(hdrs, map[string]any{"model": "aff-model", "messages": baseMessages("turn 1")})

	// Turn 2: same prefix, same deployment, still high cache_read_tokens = 160 -> eligible_hit.
	_ = callModel(hdrs, map[string]any{"model": "aff-model", "messages": baseMessages("turn 1")})

	// Turn 3: mutate system prompt AND drop cache_read_tokens to 0 -> prefix_mutated cache break!
	mu.Lock()
	cacheReadToReport = 0
	mu.Unlock()
	_ = callModel(hdrs, map[string]any{
		"model": "aff-model",
		"messages": []any{
			map[string]any{"role": "system", "content": longSystem + " MUTATED_TIMESTAMP=2026-12-14T10:01:00Z"},
			map[string]any{"role": "user", "content": "turn 1"},
		},
	})

	// Turn 4: restore high cache_read_tokens = 150, then rotate guardrail seed & drop cache_read_tokens to 10 -> redact_key_rotated!
	mu.Lock()
	cacheReadToReport = 150
	mu.Unlock()
	_ = callModel(hdrs, map[string]any{"model": "aff-model", "messages": baseMessages("turn 4")})

	if err := e.g.RotateGuardrailSeed(bytes.Repeat([]byte{0x99}, 32)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	cacheReadToReport = 10
	mu.Unlock()
	_ = callModel(hdrs, map[string]any{"model": "aff-model", "messages": baseMessages("turn 4")})

	// Turn 5: warm cache on primaryDep, then disable primaryDep so session fails over & cache_read_tokens drops -> deployment_switched!
	mu.Lock()
	cacheReadToReport = 150
	mu.Unlock()
	_ = callModel(hdrs, map[string]any{"model": "aff-model", "messages": baseMessages("turn 5")})

	for _, ch := range []*Channel{&chA, &chB, &chC} {
		if ch.Name == primaryDep {
			ch.Enabled = false
			_, _ = e.g.saveChannel(*ch, false)
		}
	}
	mu.Lock()
	cacheReadToReport = 0
	mu.Unlock()
	_ = callModel(hdrs, map[string]any{"model": "aff-model", "messages": baseMessages("turn 5")})

	events := e.g.CacheTelemetryEvents()
	seenReasons := map[affinity.CacheBreakReason]bool{}
	for _, ev := range events {
		seenReasons[ev.Reason] = true
		if strings.Contains(ev.AffinityFingerprint, teleSess) {
			t.Fatalf("raw session ID leaked into CacheTelemetryEvent fingerprint: %+v", ev)
		}
	}
	for _, want := range []affinity.CacheBreakReason{
		affinity.CacheReasonEligibleHit,
		affinity.CacheReasonPrefixMutated,
		affinity.CacheReasonRedactKeyRotated,
		affinity.CacheReasonDeploymentSwitched,
	} {
		if !seenReasons[want] {
			t.Fatalf("missing expected cache telemetry reason %q in %v", want, seenReasons)
		}
	}
}
