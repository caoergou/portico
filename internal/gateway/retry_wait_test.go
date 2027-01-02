package gateway

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/manifest"
)

func addStaticPoolDeployment(t *testing.T, e *env, id string, protocol modelAPI, priority int, supply map[string]any, reply http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	hits := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		reply(w, r)
	}))
	t.Cleanup(server.Close)
	plugins := append(slices.Clone(e.g.Plugins()), &manifest.Manifest{
		ID:       "model-" + id,
		Kind:     manifest.KindModel,
		Priority: priority,
		Catalog:  &manifest.Catalog{Provider: "provider-" + id},
		Models:   []string{"pool"},
		Supply:   supply,
		Upstream: manifest.Upstream{Protocol: string(protocol), URL: server.URL},
	})
	e.g.SetPlugins(plugins)
	return hits
}

func TestWaitFollowsTheProviderThatDecidesRetry(t *testing.T) {
	busy := answer(429, `{"error":{"message":"busy"}}`, "Retry-After", "7")
	denied := answer(401, `{"error":{"message":"denied"}}`, "Retry-After", "86400")
	uncertain := answer(500, `{"error":{"message":"failed"}}`)
	for _, tc := range []struct {
		name          string
		first, second http.HandlerFunc
		retry, wait   string
	}{
		{"busy then credential refused", busy, denied, "true", "7"},
		{"busy then unclear", busy, uncertain, "", ""},
		{"unclear then busy", uncertain, busy, "", ""},
		{"no wait then credential refused", answer(429, `{"error":{}}`), denied, "true", ""},
	} {
		for _, c := range append(retryCalls(t), tokenCountCalls()...) {
			t.Run(tc.name+"/"+c.name, func(t *testing.T) {
				w := c.send(staticPair(t, c.api, tc.first, tc.second))
				if w.Code < 429 {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				checkRetryHeaders(t, w, tc.retry, tc.wait)
			})
		}
	}
}

func TestRetryAfterPolicyChangeDuringFallback(t *testing.T) {
	for _, tc := range []struct {
		name        string
		exempt      bool
		retry, wait string
	}{
		{"all providers", false, "false", ""},
		{"exemption without a private provider", true, "false", ""},
	} {
		for _, c := range tokenCountCalls() {
			t.Run(tc.name+"/"+c.name, func(t *testing.T) {
				var g *Gateway
				g = staticPair(t, c.api, func(w http.ResponseWriter, r *http.Request) {
					_, err := g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, CustomPatterns: []string{"hello"}, ExemptPrivateChannel: tc.exempt})
					if err != nil {
						t.Error(err)
					}
					answer(429, `{"error":{}}`, "Retry-After", "7")(w, r)
				}, func(http.ResponseWriter, *http.Request) { t.Error("sent to the second provider") })
				w := c.send(g)
				if w.Code != 400 || !strings.Contains(w.Body.String(), secretDetected) {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				checkRetryHeaders(t, w, tc.retry, tc.wait)
			})
		}
	}
}

func TestWaitSurvivesARefusalBeforeTheThirdProvider(t *testing.T) {
	for _, c := range append(tokenCountCalls(), retryCalls(t)[0]) {
		t.Run(c.name, func(t *testing.T) {
			e := setup(t)
			first := addStaticPoolDeployment(t, e, "a", c.api, 30, map[string]any{"retention_policy": "in_house"}, answer(429, `{"error":{}}`, "Retry-After", "7"))
			second := addStaticPoolDeployment(t, e, "b", c.api, 20, nil, func(w http.ResponseWriter, r *http.Request) {
				_, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, ExemptPrivateChannel: true, CustomPatterns: []string{"hello"}})
				if err != nil {
					t.Error(err)
				}
				answer(401, `{"error":{}}`, "Retry-After", "86400")(w, r)
			})
			third := addStaticPoolDeployment(t, e, "c", c.api, 10, nil, answer(500, `{}`))
			w := actionableRequest(e.requestHandler(), c.path, "kb", "en", c.body)
			if w.Code != 400 || !strings.Contains(w.Body.String(), secretDetected) || first.Load() != 1 || second.Load() != 1 || third.Load() != 0 {
				t.Fatalf("calls %d, %d, %d; HTTP %d: %s", first.Load(), second.Load(), third.Load(), w.Code, w.Body)
			}
			checkRetryHeaders(t, w, "true", "7")
		})
	}
}

func TestPolicyErrorDoesNotPromiseAnUnsentRequest(t *testing.T) {
	for _, prior := range []retryAdvice{retryUnsafe, retryUnclear} {
		for _, err := range []error{errGuardrailPolicyUnread, errGuardrailPolicyUnavailable} {
			for _, lang := range []string{"en", "zh-CN"} {
				w := httptest.NewRecorder()
				setRetryAdvice(w.Header(), adviseAfterRefusal(prior, err))
				writeErr(&statusWriter{ResponseWriter: w, errorLang: lang, modelAPI: true}, err)
				if w.Code != 503 || !strings.Contains(w.Body.String(), "guardrail_policy_unavailable") {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				for _, wrong := range []string{"this request was not sent", "Try again shortly", "本次请求未发送", "请稍后重试"} {
					if strings.Contains(w.Body.String(), wrong) {
						t.Errorf("%s with retry %q contradicts prior attempt: %s", lang, w.Header().Get(retryHeader), w.Body)
						break
					}
				}
			}
		}
	}
}

func TestWaitAfterContextRefusal(t *testing.T) {
	busy := answer(429, `{"error":{}}`, "Retry-After", "7")
	tooLong := answer(400, `{"error":{"message":"context window exceeded","code":"context_length_exceeded"}}`, "Retry-After", "86400")
	for _, c := range []retryCall{retryCalls(t)[0], tokenCountCalls()[1]} {
		t.Run(c.name, func(t *testing.T) {
			w := c.send(staticPair(t, c.api, busy, tooLong))
			if w.Code != 400 {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body)
			}
			checkRetryHeaders(t, w, "true", "7")
		})
	}
}

func TestCountGuardrailRefusalsAfterPrivateRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name        string
		key, exempt bool
		retry, wait string
	}{
		{name: "counted key despite private exemption", key: true, exempt: true, retry: "false"},
		{name: "guardrail applies to every route", retry: "false"},
		{name: "guardrail exempts private route", exempt: true, retry: "true", wait: "7"},
	} {
		for _, call := range tokenCountCalls() {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				e := setup(t)
				policy := guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true,
					ExemptPrivateChannel: tc.exempt, CustomPatterns: []string{"hello"}}
				if tc.key {
					setKinds(t, e, stripeOff(guardrails.ActionAudit))
					call.body = strings.ReplaceAll(call.body, "hello", kindOff)
					policy = guardrails.Policy{Action: guardrails.ActionOff, ExemptPrivateChannel: tc.exempt}
				}
				first := addStaticPoolDeployment(t, e, "private", call.api, 20, map[string]any{"retention_policy": "in_house"}, func(w http.ResponseWriter, r *http.Request) {
					if _, err := e.g.SetGuardrailPolicy(policy); err != nil {
						t.Error(err)
					}
					answer(429, `{"error":{}}`, "Retry-After", "7")(w, r)
				})
				var standbySupply map[string]any
				if tc.key {
					standbySupply = map[string]any{"retention_policy": "in_house"}
				}
				standby := addStaticPoolDeployment(t, e, "standby", call.api, 10, standbySupply, answer(500, `{}`))
				w := actionableRequest(e.requestHandler(), call.path, "kb", "en", call.body)
				if first.Load() != 1 || standby.Load() != 0 || w.Code != 400 || !strings.Contains(w.Body.String(), secretDetected) {
					t.Fatalf("calls %d/%d, HTTP %d: %s", first.Load(), standby.Load(), w.Code, w.Body)
				}
				checkRetryHeaders(t, w, tc.retry, tc.wait)
			})
		}
	}
}
