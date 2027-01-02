package gateway

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

func poolClientRequest(t *testing.T, e *env, client modelAPI) *httptest.ResponseRecorder {
	t.Helper()
	path := protocolPath(string(client))
	body := `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
	if client == responsesAPI {
		path = "/v1/responses"
		body = `{"model":"pool","input":"hello"}`
	}
	request := httptest.NewRequest("POST", path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer kb")
	response := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(response, request)
	e.g.Bus.Wait()
	return response
}

// setRouteProvider labels a deployment with a registered provider ID. Registered
// IDs are bound to their official origins, which local test upstreams cannot
// satisfy through the admin API, so the published routing rows are replaced.
func setRouteProvider(t *testing.T, e *env, deploymentID, provider string) {
	t.Helper()
	e.g.channels.mu.Lock()
	defer e.g.channels.mu.Unlock()
	rows := slices.Clone(e.g.channels.rows)
	found := false
	for i := range rows {
		if rows[i].ID == deploymentID {
			rows[i].providerID, found = provider, true
		}
	}
	if !found {
		t.Fatalf("deployment %s not found", deploymentID)
	}
	e.g.channels.rows = rows
}

const (
	openAIOverloaded    = `{"error":{"message":"private overload detail","type":"service_unavailable_error","code":"server_is_overloaded"}}`
	anthropicOverloaded = `{"type":"error","error":{"type":"overloaded_error","message":"private overload detail"}}`
)

// Only an answer that the account's provider documents as "not taken on" moves to
// the next route; any other 5xx from a managed deployment stays unknown.
func TestManagedRegisteredServerErrorFailover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		provider         string
		client, upstream modelAPI
		status           int
		body             string
		failover         bool
	}{
		{"openai 503 overloaded", "openai", chatAPI, chatAPI, 503, openAIOverloaded, true},
		{"openai 503 overloaded via Messages client", "openai", messagesAPI, chatAPI, 503, openAIOverloaded, true},
		{"openai 503 overloaded via Responses", "openai", responsesAPI, responsesAPI, 503, openAIOverloaded, true},
		{"anthropic 529 overloaded_error", "anthropic", messagesAPI, messagesAPI, 529, anthropicOverloaded, true},
		{"kimi 503 server_unavailable", "moonshotai-cn", chatAPI, chatAPI, 503, `{"error":{"type":"server_unavailable","message":"x"}}`, true},
		{"qwen 503 ServiceUnavailable", "qwen", chatAPI, chatAPI, 503, `{"error":{"code":"ServiceUnavailable","message":"x"}}`, true},
		{"qwen 503 top-level service_unavailable", "qwen", chatAPI, chatAPI, 503, `{"code":"service_unavailable","message":"x"}`, true},
		{"openai 503 other code", "openai", chatAPI, chatAPI, 503, `{"error":{"type":"service_unavailable_error","code":"server_error"}}`, false},
		{"openai 503 without body", "openai", chatAPI, chatAPI, 503, ``, false},
		{"anthropic 529 other type", "anthropic", messagesAPI, messagesAPI, 529, `{"type":"error","error":{"type":"api_error"}}`, false},
		{"anthropic 503 overloaded_error", "anthropic", messagesAPI, messagesAPI, 503, anthropicOverloaded, false},
		{"unregistered provider 503", "deepseek", chatAPI, chatAPI, 503, openAIOverloaded, false},
		{"account without provider 503", "", chatAPI, chatAPI, 503, openAIOverloaded, false},
		{"openai 500", "openai", chatAPI, chatAPI, 500, `{"error":{"type":"server_error","code":null}}`, false},
		{"openai 504", "openai", chatAPI, chatAPI, 504, openAIOverloaded, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			_, primary := addPoolDeployment(t, e, "a", tc.upstream, 20, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			})
			_, backup := addPoolDeployment(t, e, "b", tc.upstream, 0, poolReply(tc.upstream))
			if tc.provider != "" {
				setRouteProvider(t, e, "a", tc.provider)
			}
			response := poolClientRequest(t, e, tc.client)
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
			if len(rows) != 1 || rows[0].RequestID != response.Header().Get("X-Tollarch-Request-Id") || len(rows[0].Attempts) == 0 {
				t.Fatalf("want one ledger row for the request: %+v", rows)
			}
			first := rows[0].Attempts[0]
			if strings.Contains(response.Body.String(), "private overload detail") {
				t.Fatalf("upstream error text reached the member: %s", response.Body)
			}
			if tc.failover {
				if response.Code != 200 || primary.Load() != 1 || backup.Load() != 1 || len(rows[0].Attempts) != 2 ||
					first.HTTPStatus != tc.status || first.Status != "error" || rows[0].Status != "ok" {
					t.Fatalf("did not fail over: HTTP %d calls %d/%d row %+v", response.Code, primary.Load(), backup.Load(), rows[0])
				}
				return
			}
			if response.Code < 500 || response.Header().Get("X-Should-Retry") != "false" || primary.Load() != 1 || backup.Load() != 0 ||
				len(rows[0].Attempts) != 1 || first.Status != "unknown" || rows[0].Status != "unknown" {
				t.Fatalf("unregistered 5xx was replayed or misrecorded: HTTP %d %s calls %d/%d row %+v", response.Code, response.Body, primary.Load(), backup.Load(), rows[0])
			}
		})
	}
}

func TestManagedRegisteredServerErrorKeepsNoReplayGuards(t *testing.T) {
	t.Parallel()
	e := setup(t)
	_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"type":"service_unavailable_error","code":"server_is_overloaded"},"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
	})
	_, backup := addPoolDeployment(t, e, "b", chatAPI, 0, poolReply(chatAPI))
	setRouteProvider(t, e, "a", "openai")
	response := poolClientRequest(t, e, chatAPI)
	if response.Header().Get("X-Should-Retry") != "false" || primary.Load() != 1 || backup.Load() != 0 {
		t.Fatalf("registered 503 that reported usage was replayed: HTTP %d calls %d/%d", response.Code, primary.Load(), backup.Load())
	}
	// Usage in the answer is billed: the attempt keeps its dimensions and the
	// reservation is settled, not released as an uncharged attempt.
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if len(rows) != 1 || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].HTTPStatus != 503 || len(rows[0].Attempts[0].Dims) == 0 {
		t.Fatalf("registered 503 with usage was not recorded as a billed attempt: %+v", rows)
	}
	totals := mustLedgerTotals(t, e.g.Ledger, "bob", false, false)
	if len(totals) != 1 || !maps.Equal(totals[0].Quantities, map[string]float64{"input_tokens": 5, "output_tokens": 1}) {
		t.Fatalf("reported usage of a registered 503 was not billed: %+v", totals)
	}
}

func TestGeminiRegisteredServerErrorFailover(t *testing.T) {
	t.Parallel()
	okReply := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, ":countTokens") {
			_, _ = w.Write([]byte(`{"totalTokens":3}`))
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"standby ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
	}
	unavailable := `{"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}`
	body := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}
	for _, tc := range []struct {
		name, path, reply string
		failover          bool
	}{
		{"generateContent UNAVAILABLE", "/v1beta/models/team-gemini:generateContent", unavailable, true},
		{"generateContent other status", "/v1beta/models/team-gemini:generateContent", `{"error":{"code":503,"status":"INTERNAL"}}`, false},
		// countTokens is not inference; its managed 5xx rule is unchanged.
		{"countTokens UNAVAILABLE", "/v1beta/models/team-gemini:countTokens", unavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var primary, standby atomic.Int32
			pSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				primary.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(tc.reply))
			}))
			t.Cleanup(pSrv.Close)
			sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				standby.Add(1)
				okReply(w, r)
			}))
			t.Cleanup(sSrv.Close)
			e := setup(t)
			for _, ch := range []Channel{
				newGeminiTestChannel("gem-a", "team-gemini", "gemini-2.5-flash", pSrv.URL, 20),
				newGeminiTestChannel("gem-b", "team-gemini", "gemini-2.5-flash", sSrv.URL, 10),
			} {
				if _, err := e.g.saveChannel(ch, true); err != nil {
					t.Fatal(err)
				}
			}
			setRouteProvider(t, e, "gem-a", "gemini")
			rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, tc.path, map[string]string{"X-Goog-Api-Key": "kb"}, body)
			if tc.failover {
				if rec.Code != http.StatusOK || primary.Load() != 1 || standby.Load() != 1 {
					t.Fatalf("code=%d primary=%d standby=%d body=%s", rec.Code, primary.Load(), standby.Load(), rec.Body)
				}
				return
			}
			if rec.Code < 500 || primary.Load() != 1 || standby.Load() != 0 {
				t.Fatalf("code=%d primary=%d standby=%d body=%s", rec.Code, primary.Load(), standby.Load(), rec.Body)
			}
		})
	}
}

func TestMayFailoverAttemptRegisteredServerErrors(t *testing.T) {
	t.Parallel()
	answer := &model.ProviderError{Status: 503, Type: "service_unavailable_error", Code: "server_is_overloaded"}
	rejected := rejectedByProvider{answer}
	for _, tc := range []struct {
		name                 string
		managed, inference   bool
		committed, firstByte bool
		usage                pricing.Usage
		status               int
		err, ctxErr          error
		want                 bool
	}{
		{name: "registered answer", managed: true, inference: true, status: 503, err: rejected, want: true},
		{name: "same answer, not registered", managed: true, inference: true, status: 503, err: answer},
		{name: "registered answer outside inference", managed: true, status: 503, err: rejected},
		{name: "registered answer committed", managed: true, inference: true, committed: true, status: 503, err: rejected},
		{name: "registered answer first byte", managed: true, inference: true, firstByte: true, status: 503, err: rejected},
		{name: "registered answer with usage", managed: true, inference: true, usage: pricing.Usage{"input_tokens": 1}, status: 503, err: rejected},
		{name: "registered answer canceled", managed: true, inference: true, status: 503, err: rejected, ctxErr: errors.New("canceled")},
		{name: "unknown acceptance", managed: true, inference: true, status: 503, err: model.ErrAcceptanceUnknown},
		{name: "static 500", status: 500, err: answer, want: true},
	} {
		got := mayFailoverAttempt(true, tc.managed, tc.inference, tc.committed, tc.firstByte, tc.usage, tc.status, tc.err, tc.ctxErr)
		if got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
	if confirmedNotAccepted("", 503, answer) || confirmedNotAccepted("openai", 500, answer) || !confirmedNotAccepted("openai", 503, answer) {
		t.Fatal("registry lookup must need the account's provider and the exact status")
	}
	if !noChargeAttempt(503, rejected) || noChargeAttempt(503, answer) {
		t.Fatal("only a registered answer is an uncharged attempt")
	}
}
