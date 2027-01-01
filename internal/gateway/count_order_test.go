package gateway

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
)

// countFormats has the answers of a provider in both formats of token counting.
func countFormats() []struct {
	retryCall
	valid, failed, negative string
} {
	calls := tokenCountCalls()
	return []struct {
		retryCall
		valid, failed, negative string
	}{
		{calls[0], `{"input_tokens":9}`, `{"type":"error","error":{"message":"private detail"},"usage":{"input_tokens":3}}`, `{"input_tokens":-1}`},
		{calls[1], `{"totalTokens":9}`, `{"error":{"message":"private detail"},"usageMetadata":{"promptTokenCount":3}}`, `{"totalTokens":-1}`},
	}
}

// One provider offers no counting, the next one accepts the request and answers
// with something else than a count. That is a failure of this provider: an
// estimate would say that nobody can count.
func TestCountAfterAProviderWithoutCounting(t *testing.T) {
	for _, f := range countFormats() {
		for _, tc := range []struct {
			name, reply string
			counted     bool
		}{
			{"valid count", f.valid, true},
			{"error with usage", f.failed, false},
			{"negative count", f.negative, false},
			{"cut off", f.valid[:8], false},
		} {
			t.Run(f.name+"/"+tc.name, func(t *testing.T) {
				e := setup(t)
				_, first := addPoolDeployment(t, e, "without", f.api, 20, answer(404, `{"error":{"message":"unsupported"}}`))
				_, second := addPoolDeployment(t, e, "second", f.api, 10, answer(200, tc.reply, "Retry-After", "7"))
				_, third := addPoolDeployment(t, e, "third", f.api, 0, answer(200, f.valid))
				w := actionableRequest(e.requestHandler(), f.path, "kb", "en", f.body)
				if first.Load() != 1 || second.Load() != 1 || third.Load() != 0 {
					t.Errorf("calls %d/%d/%d, want 1/1/0: an accepted request goes to nobody else", first.Load(), second.Load(), third.Load())
				}
				if tc.counted {
					if w.Code != 200 || !strings.Contains(w.Body.String(), "9") || w.Header().Get(tokenCountSourceHeader) == "estimate" {
						t.Fatalf("HTTP %d %v %s, want the count of the provider", w.Code, w.Header(), w.Body)
					}
					return
				}
				if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), "upstream_error") ||
					w.Header().Get(tokenCountSourceHeader) != "" || strings.Contains(w.Body.String(), "private detail") {
					t.Fatalf("HTTP %d %v %s, want 502 upstream_error without an estimate", w.Code, w.Header(), w.Body)
				}
				checkRetryHeaders(t, w, "false", "")
			})
		}
	}
}

// The policy decides before the state of a route does, for a count as for any
// other request.
func TestCountChecksThePolicyBeforeTheRoute(t *testing.T) {
	calls := append(tokenCountCalls(), retryCall{"Messages", retryFormats[1].path, retryFormats[1].body, "application/json", messagesAPI})
	for _, call := range calls {
		t.Run(call.name, func(t *testing.T) {
			e, _ := kindsEnv(t)
			ch, hits := addPoolDeployment(t, e, "resting", call.api, 0, answer(200, `{}`))
			finish, skip := e.g.router().acquireAttempt(e.g, candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision})
			if skip != nil {
				t.Fatalf("route: %+v", skip)
			}
			finish(http.StatusTooManyRequests, errors.New("busy"), "60", false)
			send := func() *httptest.ResponseRecorder {
				return actionableRequest(e.requestHandler(), call.path, "kb", "en", call.body)
			}
			readActionable(t, send(), http.StatusServiceUnavailable, "rate_limited")
			damagePolicy(t, e, `{"action":"block"`)
			readActionable(t, send(), http.StatusServiceUnavailable, "guardrail_policy_unavailable")
			if hits.Load() != 0 {
				t.Errorf("%d calls to a route that rests", hits.Load())
			}
		})
	}
}

// SQLite has one process, so the policy in memory is the stored one. The request
// is checked when it arrives and before each provider, not again for the estimate.
func TestSQLiteCountEstimateIsNotCheckedAgain(t *testing.T) {
	e, _ := kindsEnv(t)
	setKinds(t, e, guardrails.Policy{Action: guardrails.ActionAudit, EnableSecrets: true, OffKinds: []string{"STRIPE_KEY"}})
	_, hits := addPoolDeployment(t, e, "without", messagesAPI, 0, func(w http.ResponseWriter, r *http.Request) {
		if _, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionAudit, EnableSecrets: true}); err != nil {
			t.Errorf("tighten the policy: %v", err)
		}
		answer(404, `{}`)(w, r)
	})
	send := func() *httptest.ResponseRecorder {
		return actionableRequest(e.requestHandler(), "/v1/messages/count_tokens", "kb", "en", `{"model":"pool","messages":[{"role":"user","content":"`+kindOff+`"}]}`)
	}
	if w := send(); w.Code != 200 || w.Header().Get(tokenCountSourceHeader) != "estimate" || hits.Load() != 1 {
		t.Fatalf("HTTP %d %v %s after %d calls, want an estimate after one", w.Code, w.Header(), w.Body, hits.Load())
	}
	readActionable(t, send(), http.StatusBadRequest, "secret_detected")
}
