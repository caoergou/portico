package gateway

import (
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

	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func searchServer(t *testing.T, e *env, handler http.HandlerFunc) *manifest.Manifest {
	t.Helper()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	for _, m := range e.g.Plugins() {
		if m.ID == "search-mock" {
			m.Adapter = "tavily"
			m.Upstream.URL = server.URL
			m.Meter = []manifest.MeterDim{{Dim: "credit", Price: manifest.Price{Currency: "USD", PerUnit: 0.008}}}
			return m
		}
	}
	t.Fatal("no mock search")
	return nil
}

// exaServer gives a search provider the adapter and prices of Exa, whose
// address is fixed, and answers all its calls and those of a backup.
func exaServer(t *testing.T, m *manifest.Manifest, handler http.HandlerFunc) {
	t.Helper()
	exa, err := manifest.LoadFile("../../plugins/tool/exa.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m.Adapter, m.Upstream.URL, m.Meter, m.ProxyProfile = exa.Adapter, exa.Upstream.URL, exa.Meter, "direct"
	m.SecretFunc = func(string) string { return "test" }
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	cfg := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com" // the name in the test certificate
	t.Cleanup(model.RedirectDirectEgressForTest(server.Listener.Addr().String(), cfg))
}

func exaOverloaded(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusServiceUnavailable)
	fmt.Fprint(w, `{"requestId":"exa-1","error":"Service overloaded","tag":"SERVICE_OVERLOADED"}`)
}

const searchBody = `{"query":"test","depth":"advanced"}`

func TestGatewaySearchReservation(t *testing.T) {
	for _, scope := range []string{"person", "group", "shared", "key"} {
		t.Run(scope, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {

				key := "kb"
				secondKey := "kb"
				switch scope {
				case "shared":
					_, secondKey = serviceAccountIn(t, e, "search job", "eng")
					limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":16000}`, 200)
				case "key":
					key, _ = cappedKey(t, e, "bob", "search", 16000)
					secondKey = key
				default:
					path := limitsMember + "bob"
					if scope == "group" {
						path = limitsGroup + "eng"
					}
					limitsRequest(t, e, "PUT", path, "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":16000}]}`, 200)
				}
				var hits atomic.Int32
				entered, release := make(chan struct{}), make(chan struct{})
				unblock := sync.OnceFunc(func() { close(release) })
				searchServer(t, e, func(w http.ResponseWriter, r *http.Request) {
					if hits.Add(1) == 1 {
						close(entered)
						<-release
					}
					fmt.Fprint(w, `{"results":[],"usage":{"credits":1}}`)
				})
				defer unblock()
				done := make(chan *httptest.ResponseRecorder, 1)
				run := func() *httptest.ResponseRecorder { return limitsResponse(e, "POST", "/v1/search", "", key, searchBody) }
				go func() { done <- run() }()
				select {
				case <-entered:
				case w := <-done:
					t.Fatalf("first search refused: %d %s", w.Code, w.Body)
				case <-time.After(5 * time.Second):
					t.Fatal("search never reached vendor")
				}
				second := limitsResponse(e, "POST", "/v1/search", "", secondKey, searchBody)
				unblock()
				first := <-done
				if first.Code != 200 || second.Code != 402 || hits.Load() != 1 {
					t.Fatalf("first=%d second=%d hits=%d: %s", first.Code, second.Code, hits.Load(), second.Body)
				}
				row := limitsLedgerEvent(t, e, first)
				if row.Microdollars == nil || *row.Microdollars != 8000 || row.CostPending || row.Currency != "USD" || heldEverywhere(t, e, "bob", time.Now()) != 0 {
					t.Fatalf("settlement: %+v", row)
				}
				if strings.Contains(second.Body.String(), "max_tokens") || !strings.Contains(second.Body.String(), "search") {
					t.Error(second.Body)
				}
				denied := limitsLedgerEvent(t, e, second)
				if _, charge := eventCharge(denied); denied.Status != "denied" || denied.PriceSource != priceNoEgress || denied.CostPending || denied.Microdollars == nil || *denied.Microdollars != 0 || charge != chargeNotBilled {
					t.Fatalf("refusal: %+v", denied)
				}
				if w := run(); w.Code != 402 || hits.Load() != 1 {
					t.Fatalf("settled cost ignored: %d hits=%d", w.Code, hits.Load())
				}
			})
		})
	}
}

func TestGatewaySearchOutcome(t *testing.T) {
	for _, outcome := range []string{"unsent", "unknown", "charged failure", "missing usage", "unpriced"} {
		t.Run(outcome, func(t *testing.T) {
			e := limitsFixture(t)
			key, _ := cappedKey(t, e, "bob", "search", 16000)
			var hits atomic.Int32
			m := searchServer(t, e, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if outcome == "charged failure" {
					w.WriteHeader(429)
					fmt.Fprint(w, `{"error":"private-vendor-error","usage":{"credits":1}}`)
					return
				}
				if outcome == "unknown" {
					w.WriteHeader(500)
					fmt.Fprint(w, "private-vendor-error")
					return
				}
				fmt.Fprint(w, `{"results":[]}`)
			})
			want, status, held, n := 502, "unknown", int64(16000), int32(1)
			switch outcome {
			case "charged failure":
				status, held = "error", 0
			case "unsent":
				m.Upstream.URL = "://invalid"
				status, held, n = "error", 0, 0
			case "missing usage":
				want, status = 200, "ok"
			case "unpriced":
				m.Meter = nil
				want, status, held, n = 400, "denied", 0, 0
			}
			w := limitsRequest(t, e, "POST", "/v1/search", "", key, searchBody, want)
			row := limitsLedgerEvent(t, e, w)
			if outcome == "unpriced" && !strings.Contains(w.Body.String(), "search price") {
				t.Error(w.Body)
			}
			if outcome == "charged failure" && (row.Microdollars == nil || *row.Microdollars != 8000) {
				t.Fatalf("lost error usage: %+v", row)
			}
			var got int64
			if err := e.g.Access.SQLiteStore().DB().QueryRow("SELECT COALESCE(SUM(amount),0) FROM quota_reservations WHERE request_id=?", row.RequestID).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(row.ErrorCode+w.Body.String(), "private-vendor-error") || got != held || hits.Load() != n || row.Status != status || row.CostPending != (held > 0) {
				t.Fatalf("held=%d hits=%d row=%+v", got, hits.Load(), row)
			}
		})
	}
}

func TestGatewaySearchFallback(t *testing.T) {
	for _, status := range []int{0, 1, 400, 401, 403, 422, 429, 432, 433, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			e := limitsFixture(t)
			key, _ := cappedKey(t, e, "bob", "search", 16000)
			var hits atomic.Int32
			m := searchServer(t, e, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Path == "/backup" {
					fmt.Fprint(w, `{"results":[],"usage":{"credits":2}}`)
					return
				}
				w.WriteHeader(status)
				fmt.Fprint(w, `{"error":"refused"}`)
			})
			backup := *m
			backup.ID = "backup"
			backup.Upstream.URL += "/backup"
			backup.Priority++
			e.g.SetPlugins(append(e.g.Plugins(), &backup))
			wantHits := int32(2)
			if status < 2 {
				wantHits = 1
				if status == 0 {
					m.Meter = nil
				} else {
					m.Meter = []manifest.MeterDim{{Dim: "credit", Price: manifest.Price{Currency: "CNY", PerUnit: 0.008}}}
				}
			}
			w := limitsResponse(e, "POST", "/v1/search", "", key, searchBody)
			row := meter.EventRow(limitsLedgerEvent(t, e, w))
			if status == 432 || status == 433 || status == 500 {
				if w.Code != 502 || hits.Load() != 1 || !strings.Contains(w.Body.String(), "upstream_outcome_unknown") || w.Header().Get("X-Should-Retry") != "false" || !row.CostPending {
					t.Fatalf("unknown %d %s hits=%d", w.Code, w.Body, hits.Load())
				}
				return
			}
			if w.Code != 200 || hits.Load() != wantHits || len(row.Attempts) != int(wantHits) || row.Microdollars == nil || *row.Microdollars != 16000 {
				t.Fatalf("got %d %s hits=%d attempts=%d", w.Code, w.Body, hits.Load(), len(row.Attempts))
			}
			if got := attemptCost(row.Attempts[len(row.Attempts)-1], true); got.PendingCostRows != 0 || got.Cost["USD"] != 0.016 {
				t.Errorf("settled search: %+v", got)
			}
		})
	}
}

func TestGatewaySearchRecheck(t *testing.T) {
	for _, scenario := range []string{"key", "pause", "ledger", "settle", "renew", "input"} {
		t.Run(scenario, func(t *testing.T) {
			e := limitsFixture(t)
			key, p := cappedKey(t, e, "bob", "search", 16000)
			call, err := e.g.begin(t.Context(), p, "tool:web-search")
			if err != nil {
				t.Fatal(err)
			}
			var hits atomic.Int32
			m := searchServer(t, e, func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if scenario == "renew" {
					if _, err := e.g.Access.SQLiteStore().DB().Exec("UPDATE quota_reservations SET expires_at=? WHERE request_id=?", time.Now().UTC().Format(time.RFC3339Nano), call.RequestID); err != nil {
						t.Error(err)
						return
					}
					deadline := time.Now().Add(3 * time.Second)
					for !holdExpiry(t, e, call.RequestID).After(call.Started.Add(time.Hour)) {
						if time.Now().After(deadline) {
							t.Error("search hold did not renew")
							break
						}
						time.Sleep(5 * time.Millisecond)
					}
				}
				fmt.Fprint(w, `{"results":[],"usage":{"credits":1}}`)
			})
			r := httptest.NewRequest("POST", "/v1/search", nil)
			r.Header.Set("Authorization", "Bearer "+key)
			req := category.SearchRequest{Query: "test"}
			switch scenario {
			case "key":
				if ok, err := e.g.Access.RevokeKey("bob", p.KeyID); !ok || err != nil {
					t.Fatal(err)
				}
			case "pause":
				limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":0}]}`, 200)
			case "ledger":
				if _, err := e.g.Access.SQLiteStore().DB().Exec("CREATE TRIGGER reject_search BEFORE INSERT ON ledger_events BEGIN SELECT RAISE(ABORT,'unavailable'); END"); err != nil {
					t.Fatal(err)
				}
			case "settle":
				m.Upstream.URL = "http://127.0.0.1:1"
				if _, err := e.g.Access.SQLiteStore().DB().Exec("CREATE TRIGGER reject_search BEFORE UPDATE ON ledger_events BEGIN SELECT RAISE(ABORT,'unavailable'); END"); err != nil {
					t.Fatal(err)
				}
			case "renew":
				prev := defaultHoldRenewal
				defer func() { defaultHoldRenewal = prev }()
				defaultHoldRenewal = holdRenewal{20 * time.Millisecond, 20 * time.Millisecond}
			case "input":
				m.Adapter = "bocha"
				m.Upstream.URL = "https://api.bocha.cn/v1/web-search"
				m.SecretFunc = func(string) string { return "test" }
				m.Meter = []manifest.MeterDim{{Dim: "call", Price: manifest.Price{Currency: "USD", PerUnit: 0.001}}}
				req.MaxResults = 100000
			}
			_, err = e.g.dispatchSearch(t.Context(), call, req, r)
			if scenario == "renew" {
				if err != nil || hits.Load() != 1 {
					t.Fatal(err, hits.Load())
				}
				return
			}
			if err == nil || hits.Load() != 0 || heldEverywhere(t, e, "bob", time.Now()) != 0 {
				t.Fatalf("err=%v hits=%d", err, hits.Load())
			}
			if scenario == "input" && call.priceSource != priceNoEgress {
				t.Fatal(call.priceSource)
			}
		})
	}
}

// Every search that no provider ran or accepted reads "Not billed" on each page
// and in each export, and adds no amount to its task.
func TestFailedSearchIsNotBilled(t *testing.T) {
	for scenario, want := range map[string]int{"refused": 502, "unreachable": 502, "no provider": 503, "input": 400, "refused, then over the limit": 402, "overloaded": 502, "overloaded, then over the limit": 402} {
		t.Run(scenario, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {
				key, _ := cappedKey(t, e, "bob", "search", 20000)
				m := searchServer(t, e, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusTooManyRequests)
					fmt.Fprint(w, `{"error":"refused"}`)
				})
				backup := *m
				if strings.HasPrefix(scenario, "overloaded") {
					exaServer(t, m, exaOverloaded)
				}
				switch scenario {
				case "unreachable":
					m.Upstream.URL = "http://127.0.0.1:1"
				case "no provider":
					e.g.SetPlugins(slices.DeleteFunc(slices.Clone(e.g.Plugins()), func(p *manifest.Manifest) bool { return p.Category == m.Category }))
				case "input":
					m.Adapter, m.Upstream.URL = "bocha", "https://api.bocha.cn/v1/web-search"
					m.SecretFunc = func(string) string { return "test" }
					m.Meter = []manifest.MeterDim{{Dim: "call", Price: manifest.Price{Currency: "USD", PerUnit: 0.001}}}
				case "refused, then over the limit", "overloaded, then over the limit":
					backup.ID, backup.Priority = "backup", m.Priority+1
					backup.Meter = []manifest.MeterDim{{Dim: "credit", Price: manifest.Price{Currency: "USD", PerUnit: 1}}}
					e.g.SetPlugins(append(slices.Clone(e.g.Plugins()), &backup))
				}
				r := httptest.NewRequest("POST", "/v1/search", strings.NewReader(searchBody))
				r.Header.Set("Authorization", "Bearer "+key)
				r.Header.Set("X-Tollarch-Run-Id", "failed-search")
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				e.g.Bus.Wait()
				if w.Code != want {
					t.Fatalf("got %d, want %d: %s", w.Code, want, w.Body)
				}
				ev := limitsLedgerEvent(t, e, w)
				if _, charge := eventCharge(ev); charge != chargeNotBilled || costVerdict(meter.EventRow(ev)) != costNotBilled {
					t.Fatalf("charge %q, verdict %q: %+v", charge, costVerdict(meter.EventRow(ev)), ev)
				}
				for path, user := range map[string]string{"/admin/api/audit?cost=not_billed": "alice", "/admin/api/audit.csv?cost=not_billed": "alice", "/admin/api/usage/export.csv": "alice", "/portal/api/usage?limit=50": "bob"} {
					if w := limitsResponse(e, "GET", path, user, "", ""); w.Code != 200 || !strings.Contains(w.Body.String(), ev.RequestID) || !strings.Contains(w.Body.String(), chargeNotBilled) {
						t.Errorf("%s: %d %s", path, w.Code, w.Body)
					}
				}
				task := limitsResponse(e, "GET", "/portal/api/sessions/"+ev.SessionKeyHash, "bob", "", "").Body
				var out struct{ Session taskSummary }
				if err := json.Unmarshal(task.Bytes(), &out); err != nil || out.Session.Requests != 1 || len(out.Session.CostMicrodollars) != 0 || out.Session.PendingCostRows != 0 {
					t.Errorf("task: %v %s", err, task)
				}
			})
		})
	}
}

// The call that a backup replaced adds neither an amount nor an open cost.
func TestSearchAfterOverloadCostsOnce(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		key, _ := cappedKey(t, e, "bob", "search", 20000)
		m := searchServer(t, e, nil)
		backup := *m
		backup.ID, backup.Priority, backup.Upstream.URL, backup.ProxyProfile = "backup", m.Priority+1, "https://backup.example/search", "direct"
		exaServer(t, m, func(w http.ResponseWriter, r *http.Request) {
			if r.Host == "backup.example" {
				fmt.Fprint(w, `{"results":[],"usage":{"credits":2}}`)
				return
			}
			exaOverloaded(w, r)
		})
		e.g.SetPlugins(append(slices.Clone(e.g.Plugins()), &backup))
		r := httptest.NewRequest("POST", "/v1/search", strings.NewReader(searchBody))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		row := meter.EventRow(limitsLedgerEvent(t, e, w))
		if len(row.Attempts) != 2 || row.Microdollars == nil || *row.Microdollars != 16000 {
			t.Fatalf("%+v", row)
		}
		if first := row.Attempts[0]; !attemptUnbilled(first) || attemptCost(first, true).PendingCostRows != 0 {
			t.Fatalf("the overloaded call has an open cost: %+v", first)
		}
	})
}

func TestMCPSearchRechecksKey(t *testing.T) {
	e := limitsFixture(t)
	key, p := cappedKey(t, e, "bob", "search", 16000)
	var hits atomic.Int32
	searchServer(t, e, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"results":[],"usage":{"credits":1}}`)
	})
	r := httptest.NewRequest("POST", "/mcp", nil)
	r.Header.Set("Authorization", "Bearer "+key)
	called := false
	e.g.mcpOriginCheck(e.g.dataPlaneAuth(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if ok, err := e.g.Access.RevokeKey("bob", p.KeyID); !ok || err != nil {
			t.Fatal(err)
		}
		res, err := (mcpProvider{g: e.g}).CallTool(r.Context(), "web_search", map[string]any{"query": "test"})
		if err != nil || !res.IsError || hits.Load() != 0 {
			t.Fatalf("revoked key: error=%v result=%v hits=%d", err, res.IsError, hits.Load())
		}
	}))(httptest.NewRecorder(), r)
	if !called {
		t.Fatal("MCP handler was not reached")
	}
}
