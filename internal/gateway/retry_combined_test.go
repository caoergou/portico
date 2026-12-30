package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
)

// staticPair is a gateway with two providers of a configuration file. It tries
// the second one after a server error of the first.
func staticPair(t *testing.T, protocol modelAPI, first, second http.HandlerFunc) *Gateway {
	t.Helper()
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })
	cfg := &config.Config{
		Users:  map[string]config.User{"tester": {Groups: []string{"eng"}}},
		Keys:   []config.Key{{Key: "test-key", User: "tester"}},
		Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	}
	var plugins []*manifest.Manifest
	for i, reply := range []http.HandlerFunc{first, second} {
		address := refusedAddress()
		if reply != nil {
			up := httptest.NewServer(reply)
			t.Cleanup(up.Close)
			address = up.URL
		}
		plugins = append(plugins, &manifest.Manifest{ID: fmt.Sprintf("model-%d", i), Kind: manifest.KindModel, Priority: 10 - i,
			Catalog: &manifest.Catalog{Provider: "upstream"}, Models: []string{"pool"}, Upstream: manifest.Upstream{URL: address, Protocol: string(protocol)}})
	}
	g := New(cfg, plugins, ledger, catalog.New())
	g.Access.UseStore("")
	t.Cleanup(g.Bus.Wait)
	return g
}

type retryCall struct {
	name, path, body, contentType string
	api                           modelAPI
}

func retryCalls(t *testing.T) []retryCall {
	t.Helper()
	var calls []retryCall
	for _, f := range retryFormats {
		calls = append(calls, retryCall{string(f.api), f.path, f.body, "application/json", f.api})
	}
	audio, contentType := makeMultipartBody(t, map[string]string{"model": "pool"}, "file", "a.wav", []byte("RIFF"))
	return append(calls,
		retryCall{"embeddings", "/v1/embeddings", `{"model":"pool","input":"hi"}`, "application/json", chatAPI},
		retryCall{"rerank", "/v1/rerank", `{"model":"pool","query":"q","documents":["a"]}`, "application/json", chatAPI},
		retryCall{"decision", "/v1/decisions", `{"model":"pool","mode":"boolean","input":"x"}`, "application/json", decisionAPI},
		retryCall{"speech", "/v1/audio/speech", `{"model":"pool","input":"hi","voice":"v"}`, "application/json", chatAPI},
		retryCall{"transcription", "/v1/audio/transcriptions", string(audio), contentType, chatAPI})
}

func tokenCountCalls() []retryCall {
	return []retryCall{
		{"token count, Messages", "/v1/messages/count_tokens", retryFormats[1].body, "application/json", messagesAPI},
		{"token count, Gemini", "/v1beta/models/pool:countTokens", retryFormats[3].body, "application/json", geminiAPI},
	}
}

func (c retryCall) send(g *Gateway) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", c.path, strings.NewReader(c.body))
	r.Header.Set("Authorization", "Bearer test-key")
	r.Header.Set("Content-Type", c.contentType)
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, r)
	return w
}

// One provider may have taken the request on. That the other one was only busy,
// or out of reach, does not make the request unsent.
func TestRetryHeaderAfterAnUnclearProvider(t *testing.T) {
	busy := answer(429, `{"error":{"message":"busy"}}`, "Retry-After", "7")
	broken := func(status int) http.HandlerFunc { return answer(status, `{"error":{"message":"x"}}`) }
	for _, tc := range []struct {
		name          string
		first, second http.HandlerFunc
		want          string
	}{
		{"500 then 429", broken(500), busy, ""},
		{"504 then 429", broken(504), busy, ""},
		{"503 then not reached", broken(503), nil, ""},
		{"429 then 500", busy, broken(500), ""},
		{"500 then key refused", broken(500), broken(401), ""},
		{"429 then key refused", busy, broken(401), "true"},
		{"not reached then 429", nil, busy, "true"},
	} {
		for _, call := range append(retryCalls(t), tokenCountCalls()...) {
			t.Run(tc.name+"/"+call.name, func(t *testing.T) {
				w := call.send(staticPair(t, call.api, tc.first, tc.second))
				if w.Code < 429 {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				if got := w.Header().Get(retryHeader); got != tc.want {
					t.Fatalf("HTTP %d: X-Should-Retry %q, want %q: %s", w.Code, got, tc.want, w.Body)
				}
			})
		}
	}
}

// cutOff promises more than it sends.
func cutOff(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(status)
		fmt.Fprint(w, `{"data":`)
	}
}

// A provider that answers 2xx has done the work, whatever happens to the answer.
func TestRetryHeaderAfterAnAcceptedRequest(t *testing.T) {
	huge := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(make([]byte, maxEmbeddingRerankResponseBytes+1))
	}
	calls := append(append(retryCalls(t), tokenCountCalls()...),
		retryCall{"decision by a chat model", "/v1/decisions", `{"model":"pool","mode":"boolean","input":"x"}`, "application/json", chatAPI},
		retryCall{"rerank without texts", "/v1/rerank", `{"model":"pool","query":"q","documents":["a"],"return_documents":false}`, "application/json", chatAPI})
	// Tollarch does not look into the answers of these.
	passedOn := map[string]bool{"embeddings": true, "rerank": true, "transcription": true, "decision": true}
	for _, call := range calls {
		if call.name == "speech" {
			continue // its answer goes to the client as it arrives
		}
		for _, tc := range []struct {
			name  string
			reply http.HandlerFunc
		}{
			{"cut off", cutOff(200)},
			{"too large", huge},
			{"not readable", answer(200, `<html>`)},
		} {
			if tc.name == "not readable" && passedOn[call.name] {
				continue
			}
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				w := call.send(staticPair(t, call.api, tc.reply, nil))
				if w.Code < 429 {
					t.Fatalf("HTTP %d: %.300s", w.Code, w.Body)
				}
				checkRetryHeaders(t, w, "false", "")
			})
		}
		// A refusal stays one, even if its text is incomplete.
		if passedOn[call.name] {
			checkRetryHeaders(t, call.send(staticPair(t, call.api, cutOff(429), nil)), "true", "")
		}
	}
}

// The gateway stops for a moment after the first provider failed. Waiting is
// enough for the gateway, but not for a request that somebody may have taken on.
func TestRetryHeaderWhenTheStoreFailsAfterAnAttempt(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   string
	}{{500, ""}, {429, "true"}} {
		for _, f := range retryFormats {
			t.Run(fmt.Sprintf("%d/%s", tc.status, f.api), func(t *testing.T) {
				var g *Gateway
				g = staticPair(t, f.api, func(w http.ResponseWriter, r *http.Request) {
					if _, err := g.Access.Store().(*access.SQLiteStore).DB().Exec(`ALTER TABLE quota_settings RENAME TO away`); err != nil {
						t.Error(err)
					}
					answer(tc.status, `{"error":{}}`)(w, r)
				}, poolReply(f.api))
				w := retryCall{path: f.path, body: f.body, contentType: "application/json"}.send(g)
				if w.Code != 503 || !strings.Contains(w.Body.String(), "ledger_unavailable") {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				checkRetryHeaders(t, w, tc.want, "")
			})
		}
	}
}

// What another model of the fixed name was refused for is one thing. What keeps
// every model from answering ends the matter.
func TestAdviceAfterARefusedFallback(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before retryAdvice
		err    error
		want   retryAdvice
	}{
		{"busy, next without a price", retryLater, quota.ErrUnpriced, retryLater},
		{"busy, next not allowed", retryLater, access.ErrNotEntitled, retryLater},
		{"busy, next over the budget", retryLater, access.ErrBudget, retryLater},
		{"busy, next cannot take the format", retryLater, model.ErrRequestTranslation, retryLater},
		{"busy, next must not see the text", retryLater, &egressSecret{}, retryLater},
		{"busy, policy damaged", retryLater, errGuardrailPolicyUnavailable, retryUseless},
		{"busy, key revoked", retryLater, access.ErrUnauthenticated, retryUseless},
		{"busy, policy not read", retryLater, errGuardrailPolicyUnread, retryLater},
		{"unclear, next without a price", retryUnclear, quota.ErrUnpriced, retryUnclear},
		{"unclear, store not read", retryUnclear, errLedgerUnavailable, retryUnclear},
		{"unclear, next over the daily limit", retryUnclear, access.ErrQuota, retryUnclear},
		{"unclear, policy not read", retryUnclear, errGuardrailPolicyUnread, retryUnclear},
		{"unclear, policy damaged", retryUnclear, errGuardrailPolicyUnavailable, retryUseless},
		{"charged, store not read", retryUnsafe, errLedgerUnavailable, retryUnsafe},
		{"charged, policy damaged", retryUnsafe, errGuardrailPolicyUnavailable, retryUnsafe},
		{"account refused, store not read", retryOpen, errLedgerUnavailable, retryLater},
		{"account refused, next without a price", retryOpen, quota.ErrUnpriced, retryUseless},
	} {
		w, want := httptest.NewRecorder(), http.Header{}
		setRetryAdvice(want, tc.want)
		setRetryAdvice(w.Header(), adviseAfterRefusal(tc.before, tc.err))
		writeErr(w, tc.err)
		if got := w.Header().Get(retryHeader); got != want.Get(retryHeader) {
			t.Errorf("%s: %q, want %q", tc.name, got, want.Get(retryHeader))
		}
		if tc.before > retryOpen && w.Header().Get("Retry-After") != "" {
			t.Errorf("%s: sends the client away until %s", tc.name, w.Header().Get("Retry-After"))
		}
	}
}

// A fixed name whose first model rests is worth a later try only if that model
// would take the request then.
func TestRetryHeaderWhenTheFirstModelRests(t *testing.T) {
	const none, dear = `[{"period":"monthly","currency":"USD","amount":0}]`, `[{"period":"monthly","currency":"USD","amount":500}]`
	const tiny = `[{"period":"monthly","currency":"USD","amount":1}]`
	for _, tc := range []struct {
		name, limits     string
		exempt, unpriced bool
		status           int
		code, want       string
	}{
		{name: "budget used up", limits: tiny, status: 402, code: "budget_exhausted", want: "false"},
		{name: "budget used up, first model is free", limits: tiny, exempt: true, status: 402, code: "budget_exhausted", want: "true"},
		{name: "spending paused", limits: none, status: 402, code: "budget_exhausted", want: "false"},
		{name: "spending paused, first model is free", limits: none, exempt: true, status: 402, code: "budget_exhausted", want: "true"},
		{name: "spending paused, next model without a price", limits: none, unpriced: true, status: 402, code: "budget_exhausted", want: "false"},
		{name: "only the next model is too dear", limits: dear, status: 402, code: "budget_exhausted", want: "true"},
		{name: "next model without a price", unpriced: true, status: 503, code: "unpriced_model", want: "true"},
		{name: "next model without a price, budget used up", limits: tiny, unpriced: true, status: 503, code: "unpriced_model", want: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			slotRoute(t, e, "alpha", 1_000_000, answer(429, `{"error":{"message":"busy"}}`, "Retry-After", "240"))
			slotRoute(t, e, "beta", 10_000_000, poolReply(chatAPI))
			slotRoute(t, e, "gamma", 1_000_000, poolReply(chatAPI))
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200) // alpha rests from here on
			if tc.exempt {
				limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/alpha", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
			}
			limits := tc.limits
			if limits == "" {
				limits = `[{"period":"monthly","currency":"USD","amount":1000000}]`
			}
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":`+limits+`}`, 200)
			if tc.unpriced {
				dropPrice(e, "beta")
			}
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, tc.status)
			readActionable(t, w, tc.status, tc.code)
			got, wait := w.Header().Get(retryHeader), w.Header().Get("Retry-After")
			if got != tc.want || (wait != "") != (tc.want == "true") {
				t.Fatalf("X-Should-Retry %q and Retry-After %q, want %q", got, wait, tc.want)
			}
		})
	}
}

func dropPrice(e *env, id string) {
	e.g.channels.mu.Lock()
	defer e.g.channels.mu.Unlock()
	rows := slices.Clone(e.g.channels.rows)
	for i := range rows {
		if rows[i].ID == id {
			rows[i].RateCard = nil
		}
	}
	e.g.channels.rows = rows
}
