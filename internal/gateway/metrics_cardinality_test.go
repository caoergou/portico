package gateway

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

var promLineLabelRe = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*\{([^}]*)\}\s+`)
var promSingleLabelKeyRe = regexp.MustCompile(`([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*"`)

func TestMetricsLowCardinalityGuardAfterRequestsAndErrors(t *testing.T) {
	e := limitsFixture(t)

	var failNext atomic.Bool
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failNext.Swap(false) {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit canary-upstream-secret"}}`))
			return
		}
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(up.Close)

	ch, err := e.g.saveChannel(geminiPairChannel(string(chatAPI), up.URL, "card-model", "up-card"), true)
	if err != nil {
		t.Fatal(err)
	}
	_ = ch

	// Canary high-cardinality values across principal, session, key, client IP, request model error, and secret.
	const (
		canarySession   = "sess-canary-99887766"
		canaryClaudeID  = "claude-sess-canary-112233"
		canaryClientIP  = "203.0.113.199"
		canaryBadModel  = "unknown-model-canary-user-bob-777"
		canaryRawSecret = "ghp_CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"
	)

	send := func(key, clientIP string, headers map[string]string, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.RemoteAddr = clientIP + ":54321"
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		return w
	}

	var observedRequestIDs []string
	collectReqID := func(w *httptest.ResponseRecorder) {
		if id := strings.TrimSpace(w.Header().Get("X-Tollarch-Request-Id")); id != "" {
			observedRequestIDs = append(observedRequestIDs, id)
		}
	}

	// 1. Authenticated success with session headers + redacted secret (exercises guardrail, affinity, cache, token & duration metrics).
	w1 := send("kb", canaryClientIP, map[string]string{
		"X-Session-Id":             canarySession,
		"X-Claude-Code-Session-Id": canaryClaudeID,
	}, fmt.Sprintf(`{"model":"card-model","messages":[{"role":"user","content":"token %s"}]}`, canaryRawSecret))
	if w1.Code != http.StatusOK {
		t.Fatalf("authenticated success failed: %d %s", w1.Code, w1.Body)
	}
	collectReqID(w1)

	// 2. Second turn on same session (exercises prompt cache consecutive-turn telemetry).
	w2 := send("kb", canaryClientIP, map[string]string{"X-Claude-Code-Session-Id": canaryClaudeID},
		`{"model":"card-model","messages":[{"role":"user","content":"second turn"}]}`)
	collectReqID(w2)

	// 3. Upstream 429 rate-limit error (exercises cooldown & OTel error_type metrics).
	failNext.Store(true)
	w3 := send("kb", canaryClientIP, map[string]string{"X-Session-Id": canarySession},
		`{"model":"card-model","provider":{"allow_fallbacks":false},"messages":[{"role":"user","content":"rate limit"}]}`)
	collectReqID(w3)

	// 4. Unentitled 403 error ("kc" -> carol) + Unauthenticated 401 error + Unknown model 400 with canary string!
	collectReqID(send("kc", canaryClientIP, map[string]string{"X-Session-Id": canarySession},
		`{"model":"card-model","messages":[{"role":"user","content":"denied"}]}`))
	collectReqID(send("invalid-api-key-canary", canaryClientIP, nil,
		`{"model":"card-model","messages":[{"role":"user","content":"unauth"}]}`))
	collectReqID(send("kb", canaryClientIP, nil,
		fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"unknown model"}]}`, canaryBadModel)))

	// 5. Scrape GET /metrics from loopback without auth headers.
	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mReq.RemoteAddr = "127.0.0.1:41234"
	mW := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(mW, mReq)
	if mW.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", mW.Code, mW.Body)
	}
	rawMetrics, _ := io.ReadAll(mW.Body)
	metricsBody := string(rawMetrics)

	forbiddenLabels := map[string]bool{
		"user_id":      true,
		"principal_id": true,
		"session_id":   true,
		"request_id":   true,
		"api_key_id":   true,
		"client_ip":    true,
		"user":         true,
		"key_id":       true,
		"tenant_id":    true,
		"trace_id":     true,
	}

	lines := strings.Split(metricsBody, "\n")
	metricLinesChecked := 0
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		metricLinesChecked++
		if m := promLineLabelRe.FindStringSubmatch(trimmed); len(m) == 2 {
			labelBlock := m[1]
			for _, km := range promSingleLabelKeyRe.FindAllStringSubmatch(labelBlock, -1) {
				lbl := strings.ToLower(km[1])
				if forbiddenLabels[lbl] {
					t.Fatalf("HIGH-CARDINALITY LABEL %q forbidden in /metrics line: %s", lbl, trimmed)
				}
			}
		}
		for _, canary := range []string{
			canarySession,
			canaryClaudeID,
			canaryClientIP,
			canaryBadModel,
			canaryRawSecret,
			"bob",
			"carol",
			"invalid-api-key-canary",
			"canary-upstream-secret",
		} {
			if strings.Contains(trimmed, canary) {
				t.Fatalf("high-cardinality or secret canary %q leaked into /metrics line: %s", canary, trimmed)
			}
		}
		for _, reqID := range observedRequestIDs {
			if len(reqID) >= 8 && strings.Contains(trimmed, reqID) {
				t.Fatalf("request_id %q leaked into /metrics line: %s", reqID, trimmed)
			}
		}
	}
	if metricLinesChecked == 0 {
		t.Fatal("expected non-empty Prometheus metric lines from /metrics")
	}

	// Verify Day-2 low-cardinality counters are registered and emitted cleanly.
	for _, expected := range []string{
		`tollarch_guardrail_actions_total{action="redact_restore",outcome="redacted"}`,
		`tollarch_prompt_cache_events_total{`,
		`tollarch_traffic_admissions_total{traffic_class="interactive",outcome="admitted"}`,
	} {
		if !strings.Contains(metricsBody, expected) {
			t.Fatalf("expected low-cardinality metric %q in /metrics:\n%s", expected, metricsBody)
		}
	}
}
