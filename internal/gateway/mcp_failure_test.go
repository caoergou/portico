package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
)

const upstreamMarker = "marker-upstream at http://10.9.8.7:9999"

// pricedTool adds an MCP server whose calls cost 0.50 USD. answer replies to
// tools/call; a server without it is not running.
func pricedTool(t *testing.T, e *env, id, base string, answer func(w http.ResponseWriter, r *http.Request, req mcp.Request)) *url.URL {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req mcp.Request
		_ = json.Unmarshal(raw, &req)
		if req.Method == "tools/call" || base == "/own" { // answers everything itself
			answer(w, r, req)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/closed/mcp") && req.Method == "initialize" {
			http.Error(w, "who are you, "+upstreamMarker, http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}`, req.ID)
	}))
	t.Cleanup(server.Close)
	address := server.URL
	if answer == nil { // another test can take the port of a closed server
		address = refusedAddress()
	}
	dir := t.TempDir()
	write(t, dir, "tool.yaml", "id: "+id+"\nkind: mcp\nname: Priced docs\nupstream: { url: \""+address+base+"/mcp\" }\ncredential: org\ntools: { read: [lookup] }\n"+
		"meter:\n  - dim: call\n    quantity: 1\n    price: { currency: USD, per_unit: 0.5 }\n")
	added, err := manifest.LoadDirs([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	group := e.g.Cfg.Groups["eng"]
	tools := map[string][]string{id: {"read"}}
	for k, v := range group.Tools {
		tools[k] = v
	}
	group.Tools = tools
	if group.Quota == nil {
		group.Quota = map[string]map[string]float64{}
	}
	group.Quota["mcp:"+id] = map[string]float64{"call": 100}
	e.g.Cfg.Groups["eng"] = group
	e.g.SetPlugins(append(e.g.Plugins(), added...))
	where, _ := url.Parse(address)
	return where
}

func resultText(res mcp.Result) string {
	b, _ := json.Marshal(res)
	return string(b)
}

func TestFailedMCPCallsCostNothingAndHideTheServer(t *testing.T) {
	reply := func(status int, body string) func(http.ResponseWriter, *http.Request, mcp.Request) {
		return func(w http.ResponseWriter, _ *http.Request, req mcp.Request) {
			w.WriteHeader(status)
			fmt.Fprint(w, strings.ReplaceAll(body, "$ID", string(req.ID)))
		}
	}
	stream := func(body string) func(http.ResponseWriter, *http.Request, mcp.Request) {
		return func(w http.ResponseWriter, r *http.Request, req mcp.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			reply(200, body)(w, r, req)
		}
	}
	type want struct {
		status, cause, cost, reason, seen, says, recorded string
		hides                                             string // not even in the record
		sent                                              bool   // as My usage says it
		counts                                            bool   // toward the daily number of calls
		unknown                                           int    // requests with an unknown cost beside the limit
	}
	for name, tc := range map[string]struct {
		answer func(http.ResponseWriter, *http.Request, mcp.Request)
		cancel bool
		base   string // of the address; the server at /closed opens no session
		want   want
	}{
		"the server cannot be reached": {want: want{status: "error", cause: causeUnreachable, cost: costNotBilled, reason: "tool_unavailable", seen: observedNotSent,
			says: "The tool server cannot be reached", recorded: "connection refused"}},
		"no answer in time": {answer: func(_ http.ResponseWriter, r *http.Request, _ mcp.Request) { <-r.Context().Done() },
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "did not send a complete answer in time", recorded: "deadline exceeded"}},
		"the client left": {cancel: true, answer: func(_ http.ResponseWriter, r *http.Request, _ mcp.Request) { <-r.Context().Done() },
			want: want{status: "unknown", cause: causeCanceled, cost: costEnded, reason: "canceled", seen: observedClientCanceled, unknown: 1, counts: true,
				says: "did not send a complete answer", recorded: "context canceled"}},
		"no session": {base: "/closed", answer: reply(200, ""),
			want: want{status: "error", cause: causeToolSession, cost: costNotBilled, reason: "tool_unavailable", seen: observedNotSent,
				says: "could not open a session with the tool server, so the call was not sent. Give the request ID to your administrator", recorded: "HTTP 401: who are you, " + upstreamMarker}},
		"something in front answers": {answer: reply(502, upstreamMarker),
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "Check the result before you call it again", recorded: "HTTP 502: " + upstreamMarker}},
		"the answer to another call": {answer: reply(200, `{"id":99,"result":{"content":[{"type":"text","text":"marker-upstream"}]}}`),
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "Check the result before you call it again", recorded: "not one to this call"}},
		"an HTTP error with the answer to another call": {answer: reply(502, `{"jsonrpc":"2.0","id":99,"result":{"content":[{"type":"text","text":"marker-upstream"}]}}`),
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "Check the result before you call it again", recorded: "HTTP 502: the answer is a JSON-RPC message", hides: "marker-upstream"}},
		"an error code that repeats the argument": {answer: reply(200, `{"id":$ID,"error":{"code":123456789,"message":"no such page"}}`),
			want: want{status: "error", cause: causeTool, cost: costNotBilled, reason: "tool_failed", seen: observedToolFailed, sent: true, counts: true,
				says: "The tool server refused the call", recorded: ": no such page", hides: "123456789"}},
		"an error that repeats a short number": {answer: reply(500, `{"id":$ID,"error":{"code":-32602,"message":"invalid PIN 7741"}}`),
			want: want{status: "error", cause: causeTool, cost: costNotBilled, reason: "tool_failed", seen: observedToolFailed, sent: true, counts: true,
				says: "The tool server refused the call", recorded: "HTTP 500: JSON-RPC error -32602: invalid PIN ", hides: "7741"}},
		"a stream that breaks off in its last event": {answer: stream(`data: {"id":$ID,"result":{"content":[{"type":"text","text":"marker-upstream"}]}}` + "\n"),
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "Check the result before you call it again", recorded: "without a complete answer", hides: "marker-upstream"}},
		"a result with an empty block": {answer: reply(200, `{"id":$ID,"result":{"content":[null]}}`),
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "Check the result before you call it again", recorded: "not the result of a tool"}},
		"a result whose text is missing": {answer: reply(200, `{"id":$ID,"result":{"content":[{"type":"text"}]}}`),
			want: want{status: "unknown", cause: causeUncertain, cost: costEnded, reason: "outcome_unknown", seen: observedNotRecorded, unknown: 1, counts: true,
				says: "Check the result before you call it again", recorded: "not the result of a tool"}},
		"HTTP error": {answer: reply(400, "quota exceeded: "+upstreamMarker),
			want: want{status: "error", cause: causeTool, cost: costNotBilled, reason: "tool_failed", seen: observedToolFailed, sent: true, counts: true,
				says: "The tool server refused the call", recorded: "HTTP 400: quota exceeded: " + upstreamMarker}},
		"JSON-RPC error": {answer: reply(200, `{"id":$ID,"error":{"code":-32603,"message":"`+upstreamMarker+`"}}`),
			want: want{status: "error", cause: causeTool, cost: costNotBilled, reason: "tool_failed", seen: observedToolFailed, sent: true, counts: true,
				says: "The tool server refused the call", recorded: upstreamMarker}},
		"the tool reports an error": {answer: reply(200, `{"id":$ID,"result":{"content":[{"type":"text","text":"No document has the title Budget."}],"isError":true}}`),
			want: want{status: "error", cause: causeTool, cost: costNotBilled, reason: "tool_failed", seen: observedToolFailed, sent: true, counts: true,
				says: "No document has the title Budget.", recorded: "the tool reported an error"}},
	} {
		t.Run(name, func(t *testing.T) {
			e := limitsFixture(t)
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":90000000}]}`, 200)
			fails := false
			ok := reply(200, `{"id":$ID,"result":{"content":[{"type":"text","text":"found"}]}}`)
			where := pricedTool(t, e, "docs", tc.base, func() func(http.ResponseWriter, *http.Request, mcp.Request) {
				if tc.answer == nil {
					return nil
				}
				return func(w http.ResponseWriter, r *http.Request, req mcp.Request) {
					if fails {
						tc.answer(w, r, req)
						return
					}
					ok(w, r, req)
				}
			}())
			p, err := e.g.Access.PrincipalFor("bob")
			if err != nil {
				t.Fatal(err)
			}
			call := func(wait time.Duration) mcp.Result {
				t.Helper()
				ctx, cancel := context.WithCancel(context.WithValue(t.Context(), ctxKey{}, p))
				if !tc.cancel {
					cancel()
					ctx, cancel = context.WithTimeout(context.WithValue(t.Context(), ctxKey{}, p), wait)
				} else if fails {
					time.AfterFunc(wait, cancel)
				}
				defer cancel()
				res, err := mcpProvider{g: e.g}.CallTool(ctx, "docs__lookup", map[string]any{"title": "Budget", "page": 123456789, "pin": 7741})
				if err != nil {
					t.Fatal(err)
				}
				e.g.Bus.Wait()
				return res
			}
			spent := int64(0)
			if tc.answer != nil && tc.base == "" { // the price is real
				if res := call(10 * time.Second); res.IsError {
					t.Fatalf("successful call: %s", resultText(res))
				}
				spent = 500_000
			}
			fails = true

			for i, show := range []bool{true, false} {
				if e.g.showProviders() != show {
					if _, err := e.g.updateMemberVisibility(t.Context(), show, 0, auditActorContext{}); err != nil {
						t.Fatal(err)
					}
				}
				res := call(400 * time.Millisecond)
				rows := listRequests(t, e, "type=mcp&limit=1").Rows
				if len(rows) != 1 {
					t.Fatalf("records: %+v", rows)
				}
				row, text := rows[0], resultText(res)
				if !res.IsError || !strings.Contains(text, tc.want.says) || !strings.Contains(text, row.RequestID) {
					t.Errorf("show=%t: the member reads %s", show, text)
				}
				for _, secret := range []string{where.Host, where.Hostname(), where.Port(), "marker-upstream", "10.9.8.7", "dial", "HTTP"} {
					if strings.Contains(strings.ReplaceAll(text, row.RequestID, ""), secret) {
						t.Errorf("show=%t: the member reads %q in %s", show, secret, text)
					}
				}
				if row.Status != tc.want.status || row.Cause != tc.want.cause || row.CostStatus != tc.want.cost || row.Observed.Kind != tc.want.seen || !strings.Contains(row.Error, tc.want.recorded) {
					t.Errorf("record: status %s, cause %s, cost %s, observed %s, error %q", row.Status, row.Cause, row.CostStatus, row.Observed.Kind, row.Error)
				}
				if tc.want.hides != "" && strings.Contains(row.Error, tc.want.hides) {
					t.Errorf("the record holds %q: %s", tc.want.hides, row.Error)
				}
				if len(row.Dims) != 0 || row.Microdollars != nil && *row.Microdollars != 0 {
					t.Errorf("record has an amount: %+v %v", row.Dims, row.Microdollars)
				}

				lim := readLimitsMember(t, e, "kb", "").Limits[0]
				if lim.Spent == nil || *lim.Spent != spent || lim.Held == nil || *lim.Held != 0 || lim.Unpriced != tc.want.unknown*(i+1) {
					t.Errorf("limit: spent %v, held %v, unknown %d", *lim.Spent, *lim.Held, lim.Unpriced)
				}
				if held := heldEverywhere(t, e, "bob", time.Now()); held != 0 {
					t.Errorf("still held: %d", held)
				}
				calls := float64(spent) / 500_000
				if tc.want.counts {
					calls += float64(i + 1)
				}
				if used := e.g.Access.Limits(p, "mcp:docs")[0].Used; used != calls {
					t.Errorf("daily number of calls: %g, want %g", used, calls)
				}
				for _, path := range []string{"/admin/api/audit.csv", "/admin/api/usage/export.csv"} {
					csv := limitsResponse(e, "GET", path, "alice", "", "").Body.String()
					if !strings.Contains(csv, row.RequestID) {
						t.Fatalf("%s: %.300s", path, csv)
					}
					for _, line := range strings.Split(csv, "\n") {
						if strings.Contains(line, row.RequestID) && (strings.Contains(line, ",0.5") || strings.Contains(line, "call=")) {
							t.Errorf("%s has an amount: %s", path, line)
						}
					}
				}

				raw := limitsRequest(t, e, "GET", "/portal/api/usage?request_id="+row.RequestID, "bob", "", "", 200).Body.String()
				var usage struct{ Recent []memberUsageRow }
				if err := json.Unmarshal([]byte(raw), &usage); err != nil || len(usage.Recent) != 1 {
					t.Fatalf("my usage: %v %s", err, raw)
				}
				mine := usage.Recent[0]
				if charge := map[bool]string{true: chargeNotBilled, false: chargePending}[tc.want.cost == costNotBilled]; mine.Charge != charge || len(mine.Cost) != 0 || mine.Reason != tc.want.reason || mine.Sent != tc.want.sent {
					t.Errorf("my usage: %+v", mine)
				}
				if strings.Contains(raw, "marker-upstream") || strings.Contains(raw, where.Host) {
					t.Errorf("my usage shows the server: %s", raw)
				}
				if unsent := listRequests(t, e, "status=unsent&request_id="+row.RequestID).Matched; (unsent == 1) != (tc.want.seen == observedNotSent) {
					t.Errorf("listed as never sent: %d", unsent)
				}
				if failed := listRequests(t, e, "status=failure&request_id="+row.RequestID).Matched; failed != 1 {
					t.Errorf("not listed as failed")
				}
			}
		})
	}
}

// An amount from before failed calls were free stays in the records.
func TestEarlierFailedMCPCallKeepsItsAmount(t *testing.T) {
	half := int64(500_000)
	row := meter.Row{Capability: "mcp:docs", Status: "error", Error: "upstream MCP 500: x", Microdollars: &half, Currency: "USD", PriceSource: "rate_card",
		Dims: []meter.Dim{{Dim: "call", Quantity: 1, Currency: "USD", UnitPrice: 0.5, Cost: 0.5, PriceStatus: "known"}}}
	if got := costVerdict(row); got != costKnown {
		t.Errorf("cost %q", got)
	}
	if got := observe(row).Kind; got != observedNotRecorded {
		t.Errorf("observed %q", got)
	}
}

func TestToolAnswersOfTheEndpointHideTheServer(t *testing.T) {
	e := limitsFixture(t)
	where := pricedTool(t, e, "docs", "", nil)
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, upstreamMarker, http.StatusUnauthorized)
	}))
	t.Cleanup(vendor.Close)
	e.g.SetPlugins(append(e.g.Plugins(), &manifest.Manifest{ID: "private-search", Kind: manifest.KindTool, Priority: -9, Category: "web-search@1", Adapter: "tavily", Upstream: manifest.Upstream{URL: vendor.URL}}))
	ask := func(path, language, body string) string {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer kb")
		r.Header.Set("Accept-Language", language)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		for _, secret := range []string{where.Host, vendor.URL, "marker-upstream", "private-search"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("%s shows %q: %s", path, secret, w.Body)
			}
		}
		return w.Body.String()
	}
	call := func(name string) string {
		return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":{"query":"x"}}}`
	}
	if got := ask("/mcp", "zh-CN,zh;q=0.9", call("docs__lookup")); !strings.Contains(got, "连不上工具服务器，这次调用没有发出。请稍后重试。") || !strings.Contains(got, "request_id: ") {
		t.Errorf("in Chinese: %s", got)
	}
	if got := ask("/mcp", "en", call("docs__lookup")); !strings.Contains(got, "not sent. Try again later.") {
		t.Errorf("in English: %s", got)
	}
	ask("/mcp", "en", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	ask("/mcp", "en", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`)

	// The only search vendor fails. The same words hide its answer.
	var only []*manifest.Manifest
	for _, m := range e.g.Plugins() {
		if m.CategoryName() != "web-search" || m.ID == "private-search" {
			only = append(only, m)
		}
	}
	e.g.SetPlugins(only)
	if got := ask("/mcp", "en", call("web_search")); !strings.Contains(got, "the tool may have run. Check the result before you call it again.") {
		t.Errorf("web search: %s", got)
	}
	e.g.Router.RestFor = 0
	ask("/v1/search", "en", `{"query":"x"}`)
}

// The member gets every field of every block, for the same charge, and can still
// read the request ID of a tool that reports an error.
func TestMCPBlocksReachTheMemberComplete(t *testing.T) {
	const files = `{"type":"resource","resource":{"uri":"file:///report.md","text":"# Report"}},{"type":"resource_link","uri":"https://files.example/7","name":"Report","size":12345678901234567890},{"type":"chart","rows":[1,2]}`
	for name, tc := range map[string]struct {
		result, want string
		cost         int64
	}{
		"completed": {`{"content":[` + files + `],"structuredContent":{"id":12345678901234567890}}`, files + `],"structuredContent":{"id":12345678901234567890}`, 500_000},
		"error":     {`{"content":[{"type":"text","text":"no such page","annotations":{"priority":1}},` + files + `],"isError":true}`, files, 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := limitsFixture(t)
			pricedTool(t, e, "docs", "", func(w http.ResponseWriter, _ *http.Request, req mcp.Request) {
				fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, tc.result)
			})
			r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"docs__lookup","arguments":{}}}`))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			e.g.Handler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			row := listRequests(t, e, "type=mcp&limit=1").Rows[0]
			if !strings.Contains(w.Body.String(), tc.want) {
				t.Errorf("the member reads %s, want %s", w.Body, tc.want)
			}
			if cost := row.Microdollars; tc.cost != 0 && (cost == nil || *cost != tc.cost) || tc.cost == 0 && cost != nil && *cost != 0 {
				t.Errorf("cost %v, want %d", cost, tc.cost)
			}
			if tc.cost == 0 && (!strings.Contains(w.Body.String(), row.RequestID) || !strings.Contains(w.Body.String(), `"annotations":{"priority":1}`)) {
				t.Errorf("no request ID or annotations: %s", w.Body)
			}
		})
	}
}

func TestRequestIDStandsInATextBlock(t *testing.T) {
	image := mcp.Content{Type: "image", Data: "aGk=", MimeType: "image/png"}
	for name, content := range map[string][]mcp.Content{
		"image alone":     {image},
		"image then text": {image, {Type: "text", Text: "no such page"}},
	} {
		got := withMCPRequestID(mcp.Result{Content: content, IsError: true}, "r-1").Content
		if got[0] != image || len(got) != 2 || got[1].Type != "text" || !strings.Contains(got[1].Text, "request_id: r-1") {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

// The session ends while a call is under way. The server saw that call, so it
// stays sent, whatever happens to its repetition.
func TestMCPCallThatWasSentStaysSent(t *testing.T) {
	for name, tc := range map[string]struct {
		reopen, repeat int // the status of the second initialize and tools/call
		calls          int32
		status, cause  string
		recorded       string
	}{
		"no new session":            {401, 0, 1, "error", causeTool, "HTTP 404: the session is gone, and a new one could not be used: HTTP 401: who are you"},
		"the new session ends, too": {200, 404, 2, "error", causeTool, "the session kept expiring"},
		"no answer the second time": {200, 502, 2, "unknown", causeUncertain, "HTTP 502"},
	} {
		t.Run(name, func(t *testing.T) {
			e := limitsFixture(t)
			var opened, called atomic.Int32
			pricedTool(t, e, "docs", "/own", func(w http.ResponseWriter, _ *http.Request, req mcp.Request) {
				status := http.StatusOK
				switch req.Method {
				case "initialize":
					if w.Header().Set("Mcp-Session-Id", "s"); opened.Add(1) > 1 {
						status = tc.reopen
					}
				case "tools/call":
					if status = tc.repeat; called.Add(1) == 1 {
						status = http.StatusNotFound
					}
				}
				if status != http.StatusOK {
					http.Error(w, "who are you", status)
					return
				}
				fmt.Fprintf(w, `{"id":%s,"result":{}}`, req.ID)
			})
			p, err := e.g.Access.PrincipalFor("bob")
			if err != nil {
				t.Fatal(err)
			}
			res, err := mcpProvider{g: e.g}.CallTool(context.WithValue(t.Context(), ctxKey{}, p), "docs__lookup", nil)
			if err != nil || strings.Contains(resultText(res), "not sent") {
				t.Errorf("the member reads %s, %v", resultText(res), err)
			}
			e.g.Bus.Wait()
			row := listRequests(t, e, "type=mcp").Rows[0]
			if row.Status != tc.status || row.Cause != tc.cause || !strings.Contains(row.Error, tc.recorded) || strings.Contains(row.Error, "was not sent") {
				t.Errorf("record: %s, %s, %q", row.Status, row.Cause, row.Error)
			}
			if used := e.g.Access.Limits(p, "mcp:docs")[0].Used; used != 1 || called.Load() != tc.calls {
				t.Errorf("the server saw %d calls, the daily number is %g", called.Load(), used)
			}
		})
	}
}
