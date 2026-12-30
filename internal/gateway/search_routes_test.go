package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestMissingSearchQueryIsRecorded(t *testing.T) {
	e := limitsFixture(t)
	assignTestBillingGroup(t, e, "bob", "eng")
	service, key := serviceAccountIn(t, e, "search job", "eng")
	var hits, checks atomic.Int32
	searchServer(t, e, func(http.ResponseWriter, *http.Request) { hits.Add(1) })
	e.g.Bus.On(hooks.Entitle, "test/search", 1000, func(_ context.Context, v any) (any, error) {
		if v.(*Call).Capability == access.WebSearch {
			checks.Add(1)
		}
		return nil, nil
	})
	const body = `{"include_domains":["private-search.invalid"]}`
	const run = "private-search-task"
	for _, tc := range []struct {
		name, path, user, key, body string
	}{
		{"missing", "/v1/search", "bob", "kb", `{}`},
		{"empty", "/v1/search", "bob", "kb", `{"query":""}`},
		{"no search grant", "/v1/search", "dan", "kd", `{}`},
		{"service", "/v1/search", service, key, body},
		{"trial", "/portal/api/try/search", "bob", "", body},
		{"MCP", "/mcp", "bob", "kb", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"web_search","arguments":` + body + `}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w *httptest.ResponseRecorder
			if tc.key == "" {
				w = limitsResponse(e, http.MethodPost, tc.path, tc.user, "", tc.body)
			} else {
				w = pinCall(e, tc.key, tc.path, tc.body, map[string]string{"Content-Type": "application/json", "X-Tollarch-Run-Id": run})
			}
			id := w.Header().Get("X-Tollarch-Request-Id")
			if tc.path == "/mcp" {
				if w.Code != http.StatusOK || id == "" || !strings.Contains(mcpErrorTextAndHasID(t, w.Body.String(), id), "Query is required.") {
					t.Fatalf("MCP missing query: %d %s", w.Code, w.Body)
				}
			} else {
				got := readActionable(t, w, http.StatusBadRequest, "invalid_request")
				want := "Query is required."
				if tc.path == "/v1/search" {
					text := errorCatalog["invalid_request"]["en"]
					want = text.message + " " + text.next
				}
				if got["message"] != want {
					t.Fatalf("missing query: %v", got)
				}
			}
			row := auditRowOf(t, e, id)
			if row.RequestID != id || row.User != tc.user || row.Capability != access.WebSearch || row.Status != "error" ||
				row.Observed.Kind != observedNotSent || row.Charge != "not_billed" || row.Hold != nil || len(row.Attempts)+len(row.Dims) != 0 {
				t.Errorf("expected one unsent, unbilled search: %+v", row)
			}
			event := limitsLedgerEvent(t, e, w)
			if event.PriceSource != priceNoEgress || event.Microdollars == nil || *event.Microdollars != 0 || event.CostPending {
				t.Errorf("expected a known zero: %+v", event)
			}
			if tc.key != "" && (event.SessionSource != "header" || event.SessionKeyHash == "" || derefString(event.RunID) != event.SessionKeyHash) {
				t.Error("missing task attribution")
			}
			if tc.user == "bob" && derefString(event.TeamID) != "eng" {
				t.Error("missing billing group")
			}
			if raw, err := json.Marshal(event); err != nil || strings.Contains(string(raw), "private-search") || strings.Contains(w.Body.String(), "private-search") {
				t.Error("request fields must stay out of the ledger and response")
			}
		})
	}
	if checks.Load() != 0 || hits.Load() != 0 {
		t.Fatalf("missing query reached %d policy checks and %d provider calls", checks.Load(), hits.Load())
	}
	if _, id, err := e.g.search(t.Context(), nil, category.SearchRequest{}, nil); id != "" || !errors.Is(err, errBadRequest) {
		t.Errorf("no caller: got request ID %q and error %v", id, err)
	}
}

func TestSearchAutomaticRoutes(t *testing.T) {
	for _, tc := range []struct {
		order  string
		status int
		tool   bool
	}{
		{"sonar,a", 200, false},
		{"refusal,sonar,a", 200, false},
		{"refusal,sonar", 429, false},
		{"sonar", 400, false},
		{"sonar,a", 400, true},
	} {
		t.Run(tc.order, func(t *testing.T) {
			e := limitsFixture(t)
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
			for i, id := range strings.Split(tc.order, ",") {
				reply := poolReply(chatAPI)
				if id == "refusal" {
					reply = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }
				}

				hits := pricedPoolDeployment(t, e, id, int32(30-i*10), reply)
				t.Cleanup(func() {
					want := int32(1)
					if id == "sonar" || tc.tool {
						want = 0
					}
					if hits.Load() != want {
						t.Errorf("%s: sent %d times, want %d", id, hits.Load(), want)
					}
				})
			}
			body := strings.Replace(limitsChat, "mock/echo", "managed/pool", 1)
			if tc.tool {
				body = strings.TrimSuffix(body, "}") + `,"web_search_options":{}}`
			}
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, tc.status)
			if tc.status == 400 {
				msg := w.Body.String()
				if !strings.Contains(msg, "request_cost_unbounded") || tc.tool != strings.Contains(msg, "Turn that tool off") || !tc.tool && !strings.Contains(msg, "another model") {
					t.Error(msg)
				}
			}
		})
	}
}

func TestSearchUnreachableModel(t *testing.T) {
	e := limitsFixture(t)
	dead := httptest.NewServer(http.NotFoundHandler())
	dead.Close()
	ch, _ := addPoolDeployment(t, e, "sonar", chatAPI, 20, poolReply(chatAPI))
	ch.BaseURL = dead.URL + "/v1"
	if code, _, raw := e.do("PUT", "/admin/api/channels/sonar", "ka", ch); code != 200 {
		t.Fatal(code, raw)
	}
	_, b := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", strings.Replace(limitsChat, "mock/echo", "managed/pool", 1), 200)
	if len(meter.EventRow(limitsLedgerEvent(t, e, w)).Attempts) != 2 || b.Load() != 1 {
		t.Fatal("expected an unreachable search model and its backup")
	}
}

func TestSearchTaskSession(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
		var hits atomic.Int32
		searchServer(t, e, func(w http.ResponseWriter, _ *http.Request) {
			if hits.Add(1) == 1 {
				w.Write([]byte(`{"results":[],"usage":{"credits":1}}`))
				return
			}
			w.Write([]byte(`{"results":[]}`))
		})
		send := func(want int) {
			r := httptest.NewRequest("POST", "/v1/search", strings.NewReader(searchBody))
			r.Header.Set("Authorization", "Bearer kb")
			r.Header.Set("X-Tollarch-Run-Id", "private-run-1024")
			w := httptest.NewRecorder()
			e.g.Handler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			if w.Code != want {
				t.Fatal(w.Code, w.Body)
			}
		}
		send(200)
		model := limitsLedgerEvent(t, e, sendTask(e, "kb", false))
		if model.Microdollars == nil {
			t.Fatal("missing model cost")
		}
		send(200)
		for _, user := range []string{"bob", "alice"} {
			base := "/portal/api/sessions/"
			if user == "alice" {
				base = "/admin/api/sessions/"
			}
			w := limitsRequest(t, e, "GET", base+model.SessionKeyHash, user, "", "", 200)
			var out struct {
				Session taskSummary
				Steps   []taskStep
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Session.Requests != 3 || out.Session.CostMicrodollars["USD"] != *model.Microdollars+8000 || out.Session.PendingCostRows != 1 || len(out.Steps) != 3 || out.Session.Model != "tollarch/coding" || out.Steps[0].Model != "Web search" || !out.Steps[2].CostPending {
				t.Fatal(err, w.Body)
			}
		}
		limitsRequest(t, e, "POST", "/portal/api/sessions/"+model.SessionKeyHash+"/pause", "bob", "", `{"revision":0,"minutes":15}`, 200)
		send(429)
		if hits.Load() != 2 {
			t.Fatal(hits.Load())
		}
		rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{Status: "denied"})
		if err != nil || len(rows) != 1 || rows[0].Capability != access.WebSearch || rows[0].CostPending ||
			rows[0].Microdollars == nil || *rows[0].Microdollars != 0 || rows[0].PriceSource != priceNoEgress {
			t.Fatalf("a refused search costs nothing: %+v, %v", rows, err)
		}
		// Only the second search, which reported no amount, is unknown.
		var usage struct {
			Totals []struct {
				Pending int `json:"pending_cost_rows"`
			}
		}
		w := limitsRequest(t, e, "GET", "/portal/api/usage", "bob", "", "", 200)
		if err := json.Unmarshal(w.Body.Bytes(), &usage); err != nil {
			t.Fatal(err)
		}
		pending := 0
		for _, total := range usage.Totals {
			pending += total.Pending
		}
		if pending != 1 {
			t.Fatal(pending, w.Body)
		}
		for _, path := range []string{"/admin/api/audit.csv", "/admin/api/usage/export.csv"} {
			refused := 0
			for _, line := range strings.Split(limitsResponse(e, "GET", path, "alice", "", "").Body.String(), "\n") {
				if !strings.Contains(line, "denied") {
					continue
				}
				refused++
				if !strings.Contains(line, chargeNotBilled) || strings.Contains(line, "unknown") {
					t.Errorf("%s: %s", path, line)
				}
			}
			if refused != 1 {
				t.Errorf("%s: %d refused searches", path, refused)
			}
		}
		r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"web_search","arguments":{"query":"test"}}}`))
		r.Header.Set("Authorization", "Bearer kb")
		r.Header.Set("X-Tollarch-Run-Id", "private-run-1024")
		w = httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if !strings.Contains(w.Body.String(), errorCatalog[pauseCode]["en"].message) || !strings.Contains(w.Body.String(), `"isError":true`) || hits.Load() != 2 {
			t.Fatal(hits.Load(), w.Body)
		}
		rows, err = e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{SessionKeyHash: model.SessionKeyHash, Status: "denied"})
		if err != nil || len(rows) != 2 || rows[0].PriceSource != priceNoEgress || rows[1].PriceSource != priceNoEgress {
			t.Fatal(err, rows)
		}
	})
}

// A paused task stays in the list of running tasks after its last request is
// too old for it. Its name comes from the same rule.
func TestPausedSearchTaskName(t *testing.T) { eachStore(t, testPausedSearchTaskName) }

func testPausedSearchTaskName(t *testing.T, e *env) {
	id, start := strings.Repeat("a", 64), time.Now().Add(-2*time.Hour)
	recordRequests(t, e,
		meter.Row{Time: start, RequestID: "search", User: "bob", Capability: access.WebSearch, Status: "ok", SessionKeyHash: id, SessionSource: "header"},
		meter.Row{Time: start.Add(time.Minute), RequestID: "model", User: "bob", Capability: "model:managed/first", RequestedModel: "first", Status: "ok", SessionKeyHash: id, SessionSource: "header"},
		meter.Row{Time: start.Add(2 * time.Minute), RequestID: "other", User: "bob", Capability: "model:managed/second", RequestedModel: "second", Status: "ok", SessionKeyHash: id, SessionSource: "header"},
	)
	limitsRequest(t, e, "POST", "/portal/api/sessions/"+id+"/pause", "bob", "", `{"revision":0,"minutes":120}`, 200)
	var live struct {
		Sessions []struct {
			Model    string
			Requests int
		}
	}
	w := limitsRequest(t, e, "GET", "/portal/api/sessions/live", "bob", "", "", 200)
	if err := json.Unmarshal(w.Body.Bytes(), &live); err != nil || len(live.Sessions) != 1 || live.Sessions[0].Model != "first" || live.Sessions[0].Requests != 3 {
		t.Fatal(err, w.Body)
	}
}

func TestSearchGuards(t *testing.T) {
	e := limitsFixture(t)
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	call, err := e.g.begin(ctx, p, access.WebSearch)
	if err != nil {
		t.Fatal(err)
	}
	m := searchServer(t, e, func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(`{"results":[]}`)) })
	call.quotaHeld = true
	if err = e.g.reserveSearch(ctx, call, m, pricing.Usage{"credit": 1}); err != nil || !call.quotaHeld {
		t.Error("lost previous hold", err)
	}
	other, err := e.g.begin(ctx, p, access.WebSearch)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.g.dispatchSearch(ctx, other, category.SearchRequest{Query: "test"}, nil); err != nil || !other.costPending {
		t.Error("missing amount", err)
	}
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":0}]}`, 200)
	var detail *quota.BudgetDetail
	if err = e.g.reserveSearch(ctx, call, m, nil); !errors.As(err, &detail) || !detail.Paused {
		t.Errorf("pause must precede missing price: %v", err)
	}
	e.g.Bus.Wait()
}
