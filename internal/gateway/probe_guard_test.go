package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/guardrails"
)

func checkProbeDenied(t *testing.T, e *env, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	readActionable(t, w, status, code)
	rows := mustLedgerRecent(t, e.g.Ledger, "", 1)
	if len(rows) != 1 || rows[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") ||
		rows[0].Status != "denied" || len(rows[0].Attempts) != 0 || rows[0].CostPending ||
		rows[0].Microdollars == nil || *rows[0].Microdollars != 0 {
		t.Fatalf("a local refusal needs a trace without a provider attempt or a charge: %+v", rows)
	}
}

func TestAdminProbesGuardTheFixedPrompt(t *testing.T) {
	e, sent := kindsEnv(t)
	for _, protocol := range []string{"openai-chat", "anthropic", "openai-responses", "gemini"} {
		for _, action := range []guardrails.Action{guardrails.ActionBlock, guardrails.ActionRedactRestore, guardrails.ActionAudit} {
			t.Run(protocol+"/"+string(action), func(t *testing.T) {
				setKinds(t, e, guardrails.Policy{Action: action, EnableSecrets: true, CustomPatterns: []string{"Reply with just"}})
				w := limitsResponse(e, "POST", "/admin/api/channels/pair-"+protocol+"/probe", "alice", "", "{}")
				body := sent()
				if action == guardrails.ActionBlock {
					if body != "" {
						t.Errorf("a blocked probe reached the provider, HTTP %d", w.Code)
					}
					checkProbeDenied(t, e, w, http.StatusBadRequest, secretDetected)
					return
				}
				redact := action == guardrails.ActionRedactRestore
				if w.Code != http.StatusOK || strings.Contains(body, "Reply with just") == redact ||
					strings.Contains(body, "TOLLARCH_SECRET_CUSTOM") != redact || !strings.Contains(body, " OK.") {
					t.Fatalf("the provider did not receive the guarded prompt, HTTP %d", w.Code)
				}
				rows := mustLedgerRecent(t, e.g.Ledger, "", 1)
				if len(rows) != 1 || len(rows[0].Attempts) != 1 ||
					!strings.Contains(strings.Join(rows[0].Attempts[0].Warnings, ","), "guardrail:"+string(action)+":1") {
					t.Fatal("the recorded probe is missing its guardrail result")
				}
			})
		}
	}
}

func TestAdminProbesRequireAReadablePolicy(t *testing.T) {
	e, sent := kindsEnv(t)
	damagePolicy(t, e, `{"action":"block"`)
	w := limitsResponse(e, "POST", "/admin/api/channels/pair-openai-chat/probe", "alice", "", "{}")
	if sent() != "" {
		t.Error("probe left before the policy was known")
	}
	checkProbeDenied(t, e, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
}

func TestAdminProbesKeepDecisionRouteChatFormat(t *testing.T) {
	e := setup(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Messages []struct{ Content string } }
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) != 1 ||
			!strings.Contains(body.Messages[0].Content, "TOLLARCH_SECRET_CUSTOM") || strings.Contains(body.Messages[0].Content, "Reply") {
			t.Error("expected the guarded Chat prompt on the decision route")
		}
		replyProbeChat(w, map[string]any{"content": "OK"})
	}))
	defer up.Close()
	c := testChannel(up.URL)
	c.Protocol = string(decisionAPI)
	savedProbeChannel(t, e.g, c)
	setKinds(t, e, guardrails.Policy{Action: guardrails.ActionRedactOnly, EnableSecrets: true, CustomPatterns: []string{"Reply"}})
	if code, result, _ := e.do("POST", "/admin/api/channels/east/probe", "ka", nil); code != http.StatusOK || result["protocol"] != c.Protocol {
		t.Fatalf("decision probe returned HTTP %d, protocol %v", code, result["protocol"])
	}
}

func TestAdminProbesPreserveFeatureEvidenceOnRefusal(t *testing.T) {
	e, sent := kindsEnv(t)
	saveToolProbe(t, e, "pair-openai-chat", "passed", "tool_roundtrip_ok")
	setKinds(t, e, guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, CustomPatterns: []string{"with no arguments"}})
	path := "/admin/api/channels/pair-openai-chat/feature-probes"
	w := limitsResponse(e, "POST", path, "alice", "", `{"protocol":"openai-chat","feature":"tool_call","revision":1}`)
	if sent() != "" {
		t.Error("the blocked tool test reached the provider")
	}
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), secretDetected) {
		t.Errorf("tool test did not report a guardrail refusal, HTTP %d", w.Code)
	}
	w = limitsResponse(e, "GET", path, "alice", "", "")
	var history struct{ Results []featureProbeResult }
	if json.Unmarshal(w.Body.Bytes(), &history) != nil || len(history.Results) != 1 || history.Results[0].Status != "passed" {
		t.Fatal("a local refusal replaced confirmed model evidence")
	}
}

func TestAdminProbesGuardDraftsAndPublication(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	setKinds(t, e, guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, CustomPatterns: []string{"Reply with just", "^ok$", "^other$"}})
	got, _ := runSupplierTest(t, e, admin, map[string]any{
		"routes": routeRefs(t, e, "rows", "model-b"), "settings": map[string]any{"upstream_model": "draft"},
	})
	if got.Works || len(got.Results) != 1 || got.Results[0].Reason != causePolicy || got.Results[0].RequestID == "" || up.hits.Load() != 0 {
		t.Errorf("a blocked draft should only report the gateway refusal, got %d calls", up.hits.Load())
	}
	code, _, raw := e.doAdminCookie("POST", "/admin/api/connections/rows/publish", admin,
		e.publishBody("rows", []string{"model-c", "bge-m3-embed", "bge-reranker-v2-m3"}, nil))
	var batch struct{ Results []publishModelResult }
	if code != http.StatusOK || json.Unmarshal([]byte(raw), &batch) != nil || len(batch.Results) != 3 || up.hits.Load() != 0 {
		t.Fatalf("publication returned HTTP %d with %d models and %d calls", code, len(batch.Results), up.hits.Load())
	}
	for _, result := range batch.Results {
		if len(result.Deployments) != 2 {
			t.Fatalf("expected both saved formats for %s", result.UpstreamModel)
		}
		for _, d := range result.Deployments {
			if d.Status != "probe_failed" || d.RequestID == "" || d.HTTPStatus != 0 || d.Error["type"] != secretDetected {
				t.Errorf("blocked publication for %s must leave the route disabled without a provider status", result.UpstreamModel)
			}
		}
	}
}

// The value to echo is generated after the first turn. A correct provider
// sees only the placeholder and returns it exactly as it arrived.
func TestAdminProbesRestoreToolResultBeforeVerification(t *testing.T) {
	const token = "^[0-9a-f]{16}$"
	for _, tc := range []struct {
		name            string
		action          guardrails.Action
		pattern         string
		redacted, wrong bool
	}{
		{"restore", guardrails.ActionRedactRestore, token, true, false},
		{"masked", guardrails.ActionRedactOnly, token, true, false},
		{"unchanged", guardrails.ActionRedactRestore, "never-match", false, false},
		{"wrong-restore", guardrails.ActionRedactRestore, token, true, true},
		{"wrong-masked", guardrails.ActionRedactOnly, token, true, true},
	} {
		for _, protocol := range []string{"openai-chat", "anthropic", "openai-responses"} {
			t.Run(tc.name+"/"+protocol, func(t *testing.T) {
				e := setup(t)
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var body struct {
						Messages []struct{ Role, Content string }
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					if len(body.Messages) == 1 {
						replyProbeChat(w, map[string]any{"tool_calls": []any{map[string]any{"id": "probe-call", "type": "function", "function": map[string]any{"name": probeToolName, "arguments": "{}"}}}})
						return
					}
					if len(body.Messages) != 3 || body.Messages[2].Role != "tool" || strings.Contains(body.Messages[2].Content, "TOLLARCH_SECRET_CUSTOM") != tc.redacted {
						t.Error("the tool result did not follow the configured policy")
						return
					}
					answer := body.Messages[2].Content
					if tc.wrong {
						answer += "x"
					}
					replyProbeChat(w, map[string]any{"content": answer})
				}))
				defer up.Close()
				c := savedProbeChannel(t, e.g, testChannel(up.URL))
				setKinds(t, e, guardrails.Policy{Action: tc.action, EnableSecrets: true, CustomPatterns: []string{tc.pattern}})
				code, _, raw := e.do("POST", "/admin/api/channels/east/feature-probes", "ka", map[string]any{"revision": c.Revision, "protocol": protocol, "feature": "tool_call"})
				history := e.g.featureProbeResults(c)
				status, detail := "passed", "tool_roundtrip_ok"
				if tc.wrong {
					status, detail = "failed", "tool_result_mismatch"
				}
				if code != http.StatusOK || len(history) != 1 || history[0].Status != status || history[0].Detail != detail ||
					len(history[0].RequestIDs) != 2 || strings.Contains(raw, "TOLLARCH_SECRET") {
					t.Fatalf("expected %s, HTTP %d, saved %+v", detail, code, history)
				}
			})
		}
	}
}

func TestAdminProbePolicyReadUsesRequestContext(t *testing.T) {
	for _, suffix := range []string{"probe", "feature-probes"} {
		t.Run(suffix, func(t *testing.T) {
			e, sent := kindsEnv(t)
			saveToolProbe(t, e, "pair-openai-chat", "passed", "tool_roundtrip_ok")
			damagePolicy(t, e, `{"action":"block"`)
			var reads int
			ctx := context.WithValue(t.Context(), guardrailReadObserverKey{}, func(int64) { reads++ })
			body := `{"protocol":"openai-chat","feature":"tool_call","revision":1}`
			r := httptest.NewRequestWithContext(ctx, "POST", "/admin/api/channels/pair-openai-chat/"+suffix, strings.NewReader(body))
			r.Header.Set("Origin", e.g.Cfg.PublicURL)
			r.Header.Set("Content-Type", "application/json")
			session := httptest.NewRecorder()
			setSession(e.g, session, "alice", time.Hour)
			for _, cookie := range session.Result().Cookies() {
				r.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			if reads == 0 {
				t.Error("the probe did not pass its request context to the policy read")
			}
			if sent() != "" {
				t.Error("the probe reached the provider with a damaged policy")
			}
			checkProbeDenied(t, e, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
			checkRetryHeaders(t, w, "false", "")
			checkSavedToolProbe(t, e, "pair-openai-chat")
		})
	}
}

func checkSavedToolProbe(t *testing.T, e *env, channelID string) {
	t.Helper()
	w := limitsResponse(e, "GET", "/admin/api/channels/"+channelID+"/feature-probes", "alice", "", "")
	var history struct{ Results []featureProbeResult }
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &history) != nil || len(history.Results) != 1 ||
		history.Results[0].Status != "passed" || history.Results[0].Detail != "tool_roundtrip_ok" {
		t.Fatalf("a local refusal changed the saved tool test: %+v", history.Results)
	}
}

func TestRetrievalProbeRedactsWithoutApplyingTheCountScan(t *testing.T) {
	e := setup(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model, Input string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.URL.Path != "/v1/embeddings" ||
			body.Model != "deployment-v1" || !strings.Contains(body.Input, "TOLLARCH_SECRET") || strings.Contains(body.Input, kindOn) {
			t.Error("the embedding probe did not send its redacted native body")
		}
		_, _ = w.Write([]byte(`{"data":[{"embedding":[0.1]}]}`))
	}))
	t.Cleanup(up.Close)
	channel := savedProbeChannel(t, e.g, testChannel(up.URL))
	setKinds(t, e, guardrails.Policy{Action: guardrails.ActionRedactOnly, EnableSecrets: true})
	_, outcome := e.g.retrievalProbe(t.Context(), channel, "/embeddings", map[string]any{"input": kindOn})
	if outcome.guardErr != nil || outcome.Err != nil || outcome.Status != http.StatusOK {
		t.Fatalf("the retrieval probe was refused: status %d, guard error %v, provider error %v", outcome.Status, outcome.guardErr, outcome.Err)
	}
}
