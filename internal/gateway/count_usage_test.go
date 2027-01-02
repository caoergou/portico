package gateway

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

// Counting isn't billed as inference, but a receipt still rules out replay.
func TestCountTokensHonorsErrorUsage(t *testing.T) {
	for _, call := range tokenCountCalls() {
		usage, zero, count, path := `"usage":{"input_tokens":3}`, `"usage":{"input_tokens":0}`, `{"input_tokens":9}`, "/v1/messages/count_tokens"
		if call.api == geminiAPI {
			usage, zero, count, path = `"usageMetadata":{"promptTokenCount":3}`, `"usageMetadata":{"promptTokenCount":0}`, `{"totalTokens":9}`, "/models/a-deployment:countTokens"
		}
		for _, tc := range []struct {
			name, body string
			fallback   bool
		}{
			{"reported", `{"error":{"message":"private detail"},` + usage + `}`, false},
			{"explicit zero", `{"error":{"message":"private detail",` + zero + `}}`, false},
			{"absent", `{"error":{"message":"private detail"}}`, true},
		} {
			t.Run(call.name+"/"+tc.name, func(t *testing.T) {
				e := setup(t)
				_, first := addPoolDeployment(t, e, "a", call.api, 10, func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					if err != nil || r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, path) || !strings.Contains(string(body), "hello") {
						t.Errorf("unexpected count request %s %s: %v", r.Method, r.URL.Path, err)
					}
					answer(429, tc.body, "Retry-After", "7")(w, r)
				})
				_, next := addPoolDeployment(t, e, "b", call.api, 0, answer(200, count))
				w := actionableRequest(e.requestHandler(), call.path, "kb", "en", call.body)
				e.g.Bus.Wait()
				if first.Load() != 1 || w.Header().Get("X-Tollarch-Request-Id") == "" || strings.Contains(w.Body.String(), "private detail") {
					t.Fatalf("first called %d times, HTTP %d %v %s", first.Load(), w.Code, w.Header(), w.Body)
				}
				if rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1); len(rows) != 0 {
					t.Fatal("token count produced an inference ledger entry")
				}
				if tc.fallback {
					if next.Load() != 1 || w.Code != 200 {
						t.Fatalf("count without usage: standby calls %d, HTTP %d", next.Load(), w.Code)
					}
					return
				}
				if next.Load() != 0 || w.Code != 429 {
					t.Errorf("count with usage: standby calls %d, HTTP %d", next.Load(), w.Code)
				}
				checkRetryHeaders(t, w, "false", "")
			})
		}
	}
}

func TestCountUsageStopsEstimateFallback(t *testing.T) {
	unsupported := answer(404, `{"error":{"message":"unsupported"}}`)
	limited := answer(429, `{"error":{"message":"limited"},"usage":{"input_tokens":3}}`, "Retry-After", "7")
	w := tokenCountCalls()[0].send(staticPair(t, messagesAPI, unsupported, limited))
	if w.Code != 429 || w.Header().Get(tokenCountSourceHeader) != "" {
		t.Fatalf("estimate hid usage: HTTP %d %v", w.Code, w.Header())
	}
	checkRetryHeaders(t, w, "false", "")
}

func TestCountUnknownUsageStopsEstimateFallback(t *testing.T) {
	unsupported := answer(404, `{"error":{"message":"unsupported"}}`)
	limited := answer(429, `{"error":{"message":"limited"},"usage":{"input_tokens":-1}}`, "Retry-After", "7")
	w := tokenCountCalls()[0].send(staticPair(t, messagesAPI, unsupported, limited))
	if w.Code != 429 || w.Header().Get(tokenCountSourceHeader) != "" || !strings.Contains(w.Body.String(), "upstream_outcome_unknown") {
		t.Fatalf("unknown receipt hidden: HTTP %d %v %s", w.Code, w.Header(), w.Body)
	}
	checkRetryHeaders(t, w, "false", "")
}

func TestCountMissingAfterRateLimitStopsFallbackAndDropsWait(t *testing.T) {
	e := setup(t)
	_, busy := addPoolDeployment(t, e, "busy", messagesAPI, 30, answer(429, `{"error":{}}`, "Retry-After", "7"))
	_, missing := addPoolDeployment(t, e, "missing", messagesAPI, 20, answer(200, `{}`))
	_, unused := addPoolDeployment(t, e, "unused", messagesAPI, 10, answer(200, `{"input_tokens":9}`))
	call := tokenCountCalls()[0]
	w := actionableRequest(e.requestHandler(), call.path, "kb", "en", call.body)
	if busy.Load() != 1 || missing.Load() != 1 || unused.Load() != 0 || w.Code != 200 || w.Header().Get(tokenCountSourceHeader) != "estimate" {
		t.Fatalf("calls %d/%d/%d, HTTP %d, count source %q; want 1/1/0 and an estimate",
			busy.Load(), missing.Load(), unused.Load(), w.Code, w.Header().Get(tokenCountSourceHeader))
	}
	checkRetryHeaders(t, w, "false", "")
}

func TestManagedCountServerErrorSuppressesEstimate(t *testing.T) {
	e := setup(t)
	_, unsupported := addPoolDeployment(t, e, "unsupported", messagesAPI, 30, answer(404, `{}`))
	_, failed := addPoolDeployment(t, e, "failed", messagesAPI, 20, answer(500, `{"error":{}}`, "Retry-After", "7"))
	_, unused := addPoolDeployment(t, e, "unused", messagesAPI, 10, answer(200, `{"input_tokens":9}`))
	call := tokenCountCalls()[0]
	w := actionableRequest(e.requestHandler(), call.path, "kb", "en", call.body)
	if unsupported.Load() != 1 || failed.Load() != 1 || unused.Load() != 0 || w.Code != 500 || w.Header().Get(tokenCountSourceHeader) != "" {
		t.Fatalf("calls %d/%d/%d, HTTP %d, count source %q; want 1/1/0 and the server error",
			unsupported.Load(), failed.Load(), unused.Load(), w.Code, w.Header().Get(tokenCountSourceHeader))
	}
	checkRetryHeaders(t, w, "", "7")
}
