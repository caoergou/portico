package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRetrievalHoldsAndSettlesTheSamePrice(t *testing.T) {
	for _, tc := range []struct{ path, body, reply string }{
		{"/v1/embeddings", `{"model":"mock/echo","input":[[1,2],[3,4]]}`, `{"data":[],"usage":{"prompt_tokens":4}}`},
		{"/v1/rerank", `{"model":"mock/echo","query":"hello","documents":["a","b","c"],"top_n":1}`, `{"results":[],"meta":{"tokens":{"input_tokens":4}}}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := limitsFixture(t)
			setDailyLimit(t, e, 0, 10000)
			e.g.Catalog.SetModels("mock", priced("echo", 2, 1))
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var held int64
				if err := e.g.Access.SQLiteStore().DB().QueryRowContext(r.Context(), `SELECT COALESCE(SUM(amount),0) FROM quota_reservations WHERE user_id='bob'`).Scan(&held); err != nil {
					t.Error(err)
				}
				rate := int64(7)
				if calls.Add(1) == 1 {
					rate = 2
					e.g.Catalog.SetModels("mock", priced("echo", 7, 1))
				}
				bound := r.ContentLength
				if tc.path == "/v1/rerank" {
					bound += 2 * int64(len("hello"))
				}
				if held != bound*rate {
					t.Errorf("got hold %d, want %d", held, bound*rate)
				}
				fmt.Fprint(w, tc.reply)
			}))
			t.Cleanup(server.Close)
			for _, m := range e.g.Plugins() {
				if m.ID == "model-mock" {
					m.Upstream.Protocol, m.Upstream.URL = "openai-chat", server.URL+"/v1"
					m.Meter[0].Price.From = "catalog"
				}
			}
			for _, want := range []int64{8, 28} {
				w := limitsRequest(t, e, "POST", tc.path, "", "kb", tc.body, 200)
				row := limitsLedgerEvent(t, e, w)
				if row.Microdollars == nil || row.CostPending {
					t.Fatal("settlement missing")
				}
				if *row.Microdollars != want {
					t.Errorf("settlement should use the price at dispatch: want %d, got %d", want, *row.Microdollars)
				}
			}
			if l := readLimitsMember(t, e, "kb", "").Limits[0]; l.Held == nil || *l.Held != 0 || l.Spent == nil || *l.Spent != 36 {
				t.Errorf("expected 36 spent and nothing held, got %+v", l)
			}
		})
	}
}

func TestRetrievalRefusesBeforeSending(t *testing.T) {
	e := limitsFixture(t)
	hits := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"usage":{"prompt_tokens":1}}`)
	})
	setDailyLimit(t, e, 0, 500)
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{"/v1/embeddings", `{"model":"alpha","input":"` + strings.Repeat("x", 501) + `"}`, 402},
		{"/v1/rerank", `{"model":"alpha","query":"` + strings.Repeat("x", 180) + `","documents":["a","b","c"],"top_n":1}`, 402},
		{"/v1/rerank", `{"model":"alpha","query":"q","documents":[{"type":"input_file","file_id":"remote"}]}`, 400},
	} {
		w := limitsRequest(t, e, "POST", tc.path, "", "kb", tc.body, tc.status)
		if row := limitsLedgerEvent(t, e, w); row.Status == "pending" || hits.Load() != 0 {
			t.Fatal("a refused request left the gateway or kept an open intent")
		}
	}
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":30}`, 200)
	_, key := serviceAccountIn(t, e, "Job", "eng")
	limitsRequest(t, e, "POST", "/v1/embeddings", "", key, `{"model":"alpha","input":"more than the shared limit allows"}`, 402)
	ch := e.g.channels.snapshot()[0]
	ch.RateCard, ch.ClearRateCard = nil, true
	if _, err := e.g.saveChannel(ch, false); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "POST", "/v1/embeddings", "", "kb", `{"model":"alpha","input":"hi"}`, 503)
	if hits.Load() != 0 {
		t.Fatal("an unpriced request left the gateway")
	}
}

func TestRetrievalDoesNotReplayChargedRefusal(t *testing.T) {
	for _, tc := range []struct{ path, body, reply string }{
		{"/v1/embeddings", `{"model":"pool","input":"hello"}`, `{"usage":{"prompt_tokens":3}}`},
		{"/v1/rerank", `{"model":"pool","query":"hello","documents":["a"]}`, `{"usage":{"input_tokens":3}}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			e := limitsFixture(t)
			setDailyLimit(t, e, 0, 10000)
			primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(429)
				fmt.Fprint(w, tc.reply)
			})
			backup := pricedPoolDeployment(t, e, "b", 10, poolReply(chatAPI))
			w := limitsRequest(t, e, "POST", tc.path, "", "kb", tc.body, 429)
			row := limitsLedgerEvent(t, e, w)
			if w.Header().Get("X-Should-Retry") != "false" || primary.Load() != 1 || backup.Load() != 0 || row.Microdollars == nil || *row.Microdollars != 3 {
				t.Fatalf("charged refusal replayed or not billed: %d/%d, %s", primary.Load(), backup.Load(), row.AttemptsJSON)
			}
		})
	}
}

func TestRetrievalFallbackRequiresANewHold(t *testing.T) {
	for _, tc := range []struct {
		name, receipt string
		status        int
	}{
		{"new limit", `{}`, 402},
		{"unknown units", `{"usage":{"credits":3}}`, 429},
		{"invalid count", `{"usage":{"prompt_tokens":1.5}}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			setDailyLimit(t, e, 0, 10000)
			primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 402 {
					change := limitsResponse(e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":1}]}`)
					if change.Code != 200 {
						t.Errorf("change limit: %d", change.Code)
					}
				}
				w.WriteHeader(429)
				fmt.Fprint(w, tc.receipt)
			})
			backup := pricedPoolDeployment(t, e, "b", 10, poolReply(chatAPI))
			w := limitsRequest(t, e, "POST", "/v1/embeddings", "", "kb", `{"model":"pool","input":"hello"}`, tc.status)
			row := limitsLedgerEvent(t, e, w)
			if primary.Load() != 1 || backup.Load() != 0 || row.Status == "pending" {
				t.Fatalf("unexpected attempts or open intent: %d/%d, %s", primary.Load(), backup.Load(), row.AttemptsJSON)
			}
			held := readLimitsMember(t, e, "kb", "").Limits[0].Held
			if tc.status == 402 {
				if held == nil || *held != 0 {
					t.Fatal("the refused attempt left a hold")
				}
			} else if row.Status != "unknown" || !row.CostPending || held == nil || *held <= 0 {
				t.Fatalf("uncertain receipt lost its hold: %s, pending=%v", row.Status, row.CostPending)
			}
		})
	}
}

func TestRetrievalPartialReceiptsKeepTheHold(t *testing.T) {
	const rerank = `{"model":"pool","query":"hello","documents":["a"]}`
	const embed = `{"model":"pool","input":"hello"}`
	for _, tc := range []struct {
		name, path, body, receipt string
		status                    int
	}{
		{"fractional", "/v1/rerank", rerank, `{"meta":{"tokens":{"input_tokens":4},"billed_units":{"search_units":1.5}}}`, 200},
		{"fractional refusal", "/v1/rerank", rerank, `{"meta":{"tokens":{"input_tokens":4},"billed_units":{"search_units":1.5}}}`, 429},
		{"nested", "/v1/embeddings", embed, `{"error":{"response":{"usage":{"prompt_tokens":4}}}}`, 429},
		{"nested rerank", "/v1/rerank", rerank, `{"error":{"response":{"meta":{"tokens":{"input_tokens":4}}}}}`, 429},
		{"duplicate", "/v1/embeddings", embed, `{"usage":{"prompt_tokens":4},"usage":{}}`, 429},
		{"malformed", "/v1/rerank", rerank, `{"meta":{"tokens":{"input_tokens":4},"billed_units":{"search_units":"?"}}}`, 429},
		{"unpriced", "/v1/rerank", rerank, `{"usage":{"input_tokens":4},"meta":{"billed_units":{"search_units":1}}}`, 200},
		{"unknown", "/v1/rerank", rerank, `{"usage":{"input_tokens":4},"meta":{"billed_units":{"credits":2}}}`, 429},
		{"extra usage", "/v1/embeddings", embed, `{"usage":{"prompt_tokens":4,"credits":2}}`, 200},
		{"extra billed units", "/v1/embeddings", embed, `{"usage":{"prompt_tokens":4},"meta":{"billed_units":{"credits":2}}}`, 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			setDailyLimit(t, e, 0, 10000)
			primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.receipt)
			})
			backup := pricedPoolDeployment(t, e, "b", 10, poolReply(chatAPI))
			w := limitsRequest(t, e, "POST", tc.path, "", "kb", tc.body, tc.status)
			row := limitsLedgerEvent(t, e, w)
			if primary.Load() != 1 || backup.Load() != 0 || row.InputTokens == nil || *row.InputTokens != 4 || !row.CostPending || row.Microdollars != nil {
				t.Errorf("partial receipt lost usage or settled: %s, pending=%v", row.AttemptsJSON, row.CostPending)
			}
			if held := readLimitsMember(t, e, "kb", "").Limits[0].Held; held == nil || *held <= 0 {
				t.Error("partial receipt released the hold")
			}
			if tc.status == 429 && (row.Status != "unknown" || w.Header().Get("X-Should-Retry") != "false") {
				t.Errorf("uncertain refusal: status %q, retry %q", row.Status, w.Header().Get("X-Should-Retry"))
			}
		})
	}
}
