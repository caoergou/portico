package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
)

// storedEnv keeps its ledger in a SQLite file and returns a reader of every
// byte that was written.
func storedEnv(t *testing.T) (*env, func() string) {
	t.Helper()
	e := setup(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "tollarch.db")
	e.g.Cfg.Database = path
	if err := e.g.Access.UseStore(path); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	return e, func() string {
		var all bytes.Buffer
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			raw, _ := os.ReadFile(filepath.Join(dir, f.Name()))
			all.Write(raw)
		}
		return all.String()
	}
}

func upstreamAt(t *testing.T, e *env, id, protocol string, priority int32, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(h)
	t.Cleanup(up.Close)
	c := testChannel(up.URL)
	if protocol == "anthropic" || protocol == "gemini" {
		c.BaseURL = up.URL
	}
	c.ID, c.Name, c.Protocol, c.CredentialEnv, c.Priority = id, "Provider "+id, protocol, "", priority
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	return up
}

const (
	markerPrompt = "zebra-quartz orchid 7741 passphrase"
	markerSystem = "walnut-harbor system rule 9920"
	markerArg    = "cobalt-lantern argument 3368"
	markerResult = "saffron-glacier result 5507"
	markerTool   = "tundra-violin tool text 6612"
)

var markers = []string{"zebra", "orchid", "walnut", "harbor", "cobalt", "lantern", "saffron", "glacier", "tundra", "violin"}

var markedRequests = map[string]struct{ path, body string }{
	"openai-chat": {"/v1/chat/completions", `{"model":"team-code","messages":[
		{"role":"system","content":"` + markerSystem + `"},{"role":"user","content":"` + markerPrompt + `"},
		{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"` + markerArg + `\"}"}}]},
		{"role":"tool","tool_call_id":"call_1","content":"` + markerResult + `"}],
		"tools":[{"type":"function","function":{"name":"lookup","description":"` + markerTool + `","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}}]}`},
	"anthropic": {"/v1/messages", `{"model":"team-code","max_tokens":64,"system":"` + markerSystem + `","messages":[
		{"role":"user","content":"` + markerPrompt + `"},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"` + markerArg + `"}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"` + markerResult + `"}]}],
		"tools":[{"name":"lookup","description":"` + markerTool + `","input_schema":{"type":"object","properties":{"q":{"type":"string"}}}}]}`},
	"openai-responses": {"/v1/responses", `{"model":"team-code","max_output_tokens":64,"instructions":"` + markerSystem + `","input":[
		{"type":"message","role":"user","content":[{"type":"input_text","text":"` + markerPrompt + `"}]},
		{"type":"function_call","call_id":"call_1","name":"lookup","arguments":"{\"q\":\"` + markerArg + `\"}"},
		{"type":"function_call_output","call_id":"call_1","output":"` + markerResult + `"}],
		"tools":[{"type":"function","name":"lookup","description":"` + markerTool + `","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]}`},
	"gemini": {"/v1beta/models/team-code:generateContent", `{"systemInstruction":{"parts":[{"text":"` + markerSystem + `"}]},"contents":[
		{"role":"user","parts":[{"text":"` + markerPrompt + `"}]},
		{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"q":"` + markerArg + `"}}}]},
		{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"r":"` + markerResult + `"}}}]}],
		"tools":[{"functionDeclarations":[{"name":"lookup","description":"` + markerTool + `","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]}]}`},
}

// The provider quotes the request in every way it can. Only the rest of its
// reply is stored, and only an administrator can read it (INV-08, INV-11).
func TestMemberInputIsRemovedFromStoredReplies(t *testing.T) {
	const otherKey = "sk-proj-aB3dE5fG7haB3dE5fG7haB3dE5fG7h"
	for client, request := range markedRequests {
		for _, protocol := range []string{"openai-chat", "anthropic", "openai-responses", "gemini"} {
			t.Run(client+" to "+protocol, func(t *testing.T) {
				logs := captureLogs(t)
				e, disk := storedEnv(t)
				var received string
				up := upstreamAt(t, e, "east", protocol, 0, func(w http.ResponseWriter, r *http.Request) {
					raw, _ := io.ReadAll(r.Body)
					received = string(raw)
					quote := func(s string) string { return strings.Trim(strconv.QuoteToASCII(s), `"`) }
					message, _ := json.Marshal(fmt.Sprintf("workspace refused it. prompt %s; shortened '%s...'; system \"%s\"; args {'q': '%s'}; result %s; tool %s; whole %s; key %s",
						markerPrompt, markerPrompt[:9], strings.ToUpper(markerSystem), markerArg, quote(markerResult), strings.ReplaceAll(markerTool, " ", "\n"), raw, otherKey))
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("X-Request-Id", "req_member_1")
					w.WriteHeader(http.StatusBadRequest)
					fmt.Fprintf(w, `{"error":{"message":%s,"type":"invalid_request_error","code":"zebra-quartz","param":"%s"}}`, message, markerSystem)
				})
				w := pinCall(e, "kb", request.path, request.body, nil)
				if received == "" {
					t.Fatalf("nothing was sent: %d %s", w.Code, w.Body)
				}
				id := w.Header().Get("X-Tollarch-Request-Id")
				row, record := auditRecord(t, e, id)
				a := row.Attempts[len(row.Attempts)-1]
				text := row.Exchanges[a.ID]
				if text.Reply == nil || text.Request != nil {
					t.Fatalf("exchange = %+v", text)
				}
				for _, want := range []string{"workspace refused it", model.MemberInputRemoved, model.SecretRemoved, "invalid_request_error"} {
					if !strings.Contains(text.Reply.Body, want) {
						t.Errorf("the stored reply lost %q: %s", want, text.Reply.Body)
					}
				}
				if a.ErrorType != "invalid_request_error" || a.ErrorParam != "" || a.HTTPStatus != 400 || a.ClientProtocol != client || a.Protocol != protocol || a.Converted != (client != protocol) {
					t.Errorf("attempt = %+v", a)
				}
				_, _, list := e.do("GET", "/admin/api/audit?limit=5", "ka", nil)
				_, _, csv := e.do("GET", "/admin/api/audit.csv", "ka", nil)
				_, _, usage := e.do("GET", "/portal/api/usage", "kb", nil)
				for place, content := range map[string]string{"record": record, "database": disk(), "log": logs.String(), "answer": w.Body.String(), "list": list, "CSV": csv, "usage": usage} {
					content = strings.ToLower(content)
					for _, marker := range append([]string{strings.ToLower(otherKey)}, markers...) {
						if strings.Contains(content, marker) {
							t.Errorf("%q is in the %s", marker, place)
						}
					}
				}
				for place, content := range map[string]string{"log": logs.String(), "answer": w.Body.String(), "list": list, "CSV": csv, "usage": usage} {
					if strings.Contains(content, "workspace refused") {
						t.Errorf("the reply is in the %s", place)
					}
				}
				if strings.Contains(usage+w.Body.String(), strings.TrimPrefix(up.URL, "http://")) || strings.Contains(usage, "invalid_request_error") {
					t.Error("the member sees provider details")
				}
				if code, _, raw := e.do("GET", "/admin/api/audit?request_id="+id, "kb", nil); code != http.StatusForbidden || strings.Contains(raw, "workspace") {
					t.Errorf("a member read the record: %d %s", code, raw)
				}
			})
		}
	}
}

// A provider's own explanation survives untouched.
func TestStoredReplyKeepsTheProvidersReason(t *testing.T) {
	e, _ := storedEnv(t)
	const reply = `{"error":{"message":"model deployment-v1 is not enabled for this workspace","type":"invalid_request_error","param":"model","code":"InvalidParameter"}}`
	upstreamAt(t, e, "east", "openai-chat", 0, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(400)
		fmt.Fprint(w, reply)
	})
	w := pinCall(e, "kb", "/v1/chat/completions", markedRequests["openai-chat"].body, nil)
	row, _ := auditRecord(t, e, w.Header().Get("X-Tollarch-Request-Id"))
	text := row.Exchanges[row.Attempts[0].ID].Reply
	if text == nil || text.Body != reply || strings.Join(text.Headers, "|") != "content-type: application/json|retry-after: 7" || row.Attempts[0].ErrorCode != "InvalidParameter" {
		t.Fatalf("reply = %+v, attempt %+v", text, row.Attempts[0])
	}
}

func TestReplyBodyIsLeftOutWhenItMayHoldContent(t *testing.T) {
	const answer = "partial model answer"
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		stream  bool
		want    string
	}{
		"broken stream": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\n", answer)
		}, true, model.OmittedModelOutput},
		"error beside an answer": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"error":{"message":"stopped"},"choices":[{"message":{"content":%q}}]}`, answer)
		}, false, model.OmittedModelOutput},
		"not text": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			_, _ = w.Write([]byte("\x00\xff" + answer))
		}, false, model.OmittedNotCompared},
		"error in HTTP 200": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"base_resp":{"status_code":2013,"status_msg":"invalid params"}}`)
		}, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, disk := storedEnv(t)
			upstreamAt(t, e, "east", "openai-chat", 0, tc.handler)
			w := pinCall(e, "kb", "/v1/chat/completions", fmt.Sprintf(`{"model":"team-code","stream":%v,"messages":[{"role":"user","content":"hi"}]}`, tc.stream), nil)
			row, _ := auditRecord(t, e, w.Header().Get("X-Tollarch-Request-Id"))
			text := row.Exchanges[row.Attempts[0].ID].Reply
			if text == nil || text.Omitted != tc.want || (tc.want == "") != (text.Body != "") || text.Bytes == 0 {
				t.Fatalf("reply = %+v", text)
			}
			if strings.Contains(disk(), answer) {
				t.Error("the model's answer was stored")
			}
		})
	}
}

// The text of a call lives beside its ledger row and leaves with it.
func TestStoredTextFollowsItsRow(t *testing.T) {
	run := func(t *testing.T, e *env) {
		at := time.Now().Add(-48 * time.Hour)
		reply := &meter.WireText{Start: "HTTP/1.1 400 Bad Request", Headers: []string{"retry-after: 1"}, Body: "a \x00 ' \u2028 字", Bytes: 9, Cut: true}
		row := meter.Row{Time: at, RequestID: "r-direct", User: "bob", Capability: "model:x", Status: "error",
			Attempts: []meter.Attempt{{ID: "a1", Status: "error", Exchange: &meter.AttemptExchange{Reply: reply}}, {ID: "a2", Status: "ok"}}}
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
		id, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: "r-settled", UserID: "bob", CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: id, Status: "error", CostPending: true, PriceSource: "unknown",
			Attempts: []meter.Attempt{{ID: "b1", Status: "error", Exchange: &meter.AttemptExchange{Request: reply}}}}); err != nil {
			t.Fatal(err)
		}
		read := func(id string) map[string]meter.AttemptExchange {
			t.Helper()
			got, err := e.g.Ledger.AttemptExchanges(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if got := read("r-direct"); len(got) != 1 || got["a1"].Reply == nil || got["a1"].Reply.Body != reply.Body || !got["a1"].Reply.Cut {
			t.Fatalf("direct = %+v", got)
		}
		if got := read("r-settled"); len(got) != 1 || got["b1"].Request == nil {
			t.Fatalf("settled = %+v", got)
		}
		if !e.g.Ledger.HasStore() {
			return
		}
		if _, err := e.g.Ledger.PruneLedgerEvents(t.Context(), 1, time.Now()); err != nil {
			t.Fatal(err)
		}
		if len(read("r-direct")) != 0 || len(read("r-settled")) != 1 {
			t.Error("pruning did not follow the ledger rows")
		}
	}
	t.Run("memory", func(t *testing.T) { run(t, setup(t)) })
	t.Run("SQLite", func(t *testing.T) { e, _ := storedEnv(t); run(t, e) })
}

func TestPostgresStoresTheTextOfFailedCalls(t *testing.T) {
	e := postgresFixture(t, postgresTestDSN(t))
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	upstreamAt(t, e, "east", "openai-chat", 0, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(400)
		fmt.Fprint(w, `{"error":{"message":"refused \u0000 `+markerPrompt+`"}}`)
	})
	w := pinCall(e, "kb", "/v1/chat/completions", markedRequests["openai-chat"].body, nil)
	id := w.Header().Get("X-Tollarch-Request-Id")
	got, err := e.g.Ledger.AttemptExchanges(t.Context(), id)
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v: %d %s", got, err, w.Code, w.Body)
	}
	for _, text := range got {
		if !strings.Contains(text.Reply.Body, "refused") || strings.Contains(text.Reply.Body, "orchid") {
			t.Errorf("reply = %+v", text.Reply)
		}
	}
	if _, err := e.g.Ledger.PruneLedgerEvents(t.Context(), 1, time.Now().Add(72*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, err := e.g.Ledger.AttemptExchanges(t.Context(), id); err != nil || len(got) != 0 {
		t.Errorf("after pruning: %v %v", got, err)
	}
}

func TestTheRecordShowsTheAmountStillHeld(t *testing.T) {
	e, _ := storedEnv(t)
	now := time.Now()
	hold := func(id string) {
		if err := e.g.quotaRepo().WithQuotaTx(t.Context(), func(tx access.QuotaTx) error {
			return quota.ReserveInTx(t.Context(), tx, id, "bob", "CNY", 360_000, now, now, quota.Calendar{Location: time.UTC}, nil, nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	hold("held-1")
	hold("held-2")
	row := meter.Row{Time: now, RequestID: "held-1", User: "bob", Capability: "model:x", Status: "unknown", CostPending: true, Attempts: []meter.Attempt{{ID: "h", Status: "unknown"}}}
	if err := e.g.Ledger.Record(row); err != nil {
		t.Fatal(err)
	}
	got, _ := auditRecord(t, e, "held-1")
	if got.Hold == nil || got.Hold.RequestID != "held-1" || got.Hold.Amount != 360_000 || got.Hold.Currency != "CNY" || !got.Hold.HeldUntil.After(now) {
		t.Fatalf("hold = %+v", got.Hold)
	}
	row.CostPending = false
	if e.g.requestHold(t.Context(), row) != nil {
		t.Error("a settled request shows a hold")
	}
}

func TestTheRecordSaysWhoEndedTheRequest(t *testing.T) {
	hang := func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		cancel  bool
		timeout time.Duration
		ended   string
		kind    string
	}{
		"client":  {hang, true, 0, meter.EndedByClient, observedClientCanceled},
		"gateway": {hang, false, 60 * time.Millisecond, meter.EndedByGateway, observedGatewayTimeout},
		"provider": {func(w http.ResponseWriter, r *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}, false, 0, meter.EndedByProvider, observedProviderClosed},
	} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			e, _ := storedEnv(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			upstreamAt(t, e, "east", "openai-chat", 0, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if tc.cancel {
					// The client disconnects after the provider has received the request.
					cancel()
				}
				tc.handler(w, r)
			})
			if tc.timeout != 0 {
				old := model.SetResponseHeaderTimeout(tc.timeout)
				defer model.SetResponseHeaderTimeout(old)
			}
			r := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(`{"model":"team-code","messages":[{"role":"user","content":"hi"}]}`))
			r.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			e.g.Bus.Wait()
			row, record := auditRecord(t, e, w.Header().Get("X-Tollarch-Request-Id"))
			if len(row.Attempts) != 1 {
				t.Fatalf("got %d attempts, want one: %s", len(row.Attempts), record)
			}
			a := row.Attempts[0]
			if a.EndedBy != tc.ended || row.Observed.Kind != tc.kind || row.Observed.Account != "Provider east" || row.Observed.AfterMS == nil {
				t.Fatalf("ended by %q, observed %+v: %s", a.EndedBy, row.Observed, record)
			}
			if a.ConnectedMS == nil || a.SentMS == nil || a.RepliedMS != nil || a.FailureStage != model.StageNoReply {
				t.Errorf("timeline = %v %v %v at %q", a.ConnectedMS, a.SentMS, a.RepliedMS, a.FailureStage)
			}
			if !strings.Contains(logs.String(), "ended_by="+tc.ended) {
				t.Error("the log line does not say who ended it")
			}
		})
	}
}

func TestOlderRecordsDoNotNameWhoEndedThem(t *testing.T) {
	old := meter.Row{Capability: "model:managed/x", Status: "unknown", CostPending: true, Error: model.ErrAcceptanceUnknown.Error(),
		Attempts: []meter.Attempt{{Status: "unknown", SupplierName: "channel-3302b863158b8e0f", Plugin: "channel-3302b863158b8e0f", ConnectionID: "gone"}}}
	if got := observe(old); got.Kind != observedNotRecorded {
		t.Errorf("observed %+v", got)
	}
	nameAccounts(&old, nil)
	if name := old.Attempts[0].AccountName; name != "" {
		t.Errorf("an internal ID became the name %q", name)
	}
	old.Status = "aborted"
	if got := observe(old); got.Kind != observedClientCanceled {
		t.Errorf("observed %+v", got)
	}
}

// Every verdict the gateway can give has words in both languages.
func TestRequestViewHasWordsForEveryVerdict(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/i18n/request.ts")
	if err != nil {
		t.Fatal(err)
	}
	english, chinese, ok := strings.Cut(string(raw), "export const zhCN")
	if !ok {
		t.Fatal("request.ts has no Chinese section")
	}
	keys := []string{"omitted." + model.OmittedNotCompared, "omitted." + model.OmittedModelOutput, "omitted." + model.OmittedSignIn}
	for _, kind := range []string{observedOK, observedRunning, observedNotSent, observedHTTPError, observedErrorInReply, observedUnusableReply,
		observedClientCanceled, observedProviderClosed, observedGatewayTimeout, observedToolFailed, observedNotRecorded} {
		keys = append(keys, kind)
	}
	for _, stage := range []string{model.StageBlocked, model.StageDNS, model.StageConnect, model.StageProxy, model.StageTLS} {
		keys = append(keys, "stage."+stage)
	}
	for _, reason := range []string{meter.NotSwitchedClientGone, meter.NotSwitchedOutputSent, meter.NotSwitchedUsage, meter.NotSwitchedMayRun, meter.NotSwitchedSameAnswer, meter.NotSwitchedFixedChoice} {
		keys = append(keys, "stayed."+reason)
	}
	for _, key := range keys {
		for language, section := range map[string]string{"English": english, "Chinese": chinese} {
			if !strings.Contains(section, `"request.`+key+`":`) {
				t.Errorf("request.%s has no %s text", key, language)
			}
		}
	}
	for _, mark := range []string{model.SecretRemoved, model.MemberInputRemoved} {
		page, err := os.ReadFile("../../web/src/pages/traces/request.tsx")
		if err != nil || !strings.Contains(string(page), strings.Trim(mark, "⟦⟧")) {
			t.Errorf("the page does not know the mark %s: %v", mark, err)
		}
	}
}

func TestTheRecordExplainsProviderSwitches(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	ok := answer(200, `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)
	for name, tc := range map[string]struct {
		first    http.HandlerFunc
		attempts int
		reason   string
	}{
		"rate limited":    {answer(429, `{"error":{"message":"Requests rate limit exceeded","code":"limit_requests"}}`), 2, ""},
		"server error":    {answer(500, `{"error":{"message":"oops"}}`), 1, meter.NotSwitchedMayRun},
		"too long":        {answer(400, `{"error":{"message":"too long","code":"context_length_exceeded"}}`), 1, meter.NotSwitchedSameAnswer},
		"usage on error":  {answer(429, `{"error":{"message":"late"},"usage":{"prompt_tokens":7,"completion_tokens":3}}`), 1, meter.NotSwitchedUsage},
		"first one works": {ok, 1, ""},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := storedEnv(t)
			upstreamAt(t, e, "first", "openai-chat", 10, tc.first)
			upstreamAt(t, e, "second", "openai-chat", 0, ok)
			w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"team-code","messages":[{"role":"user","content":"hi"}]}`, nil)
			row, record := auditRecord(t, e, w.Header().Get("X-Tollarch-Request-Id"))
			if len(row.Attempts) != tc.attempts || row.Attempts[0].AccountName != "Provider first" || row.Attempts[0].NotSwitched != tc.reason {
				t.Fatalf("%d attempts, reason %q: %s", len(row.Attempts), row.Attempts[0].NotSwitched, record)
			}
			if tc.attempts == 2 {
				failed := row.Exchanges[row.Attempts[0].ID].Reply
				if row.Attempts[1].AccountName != "Provider second" || failed == nil || !strings.Contains(failed.Body, "rate limit exceeded") || row.Observed.Kind != observedOK || row.Observed.Account != "Provider second" {
					t.Errorf("record = %s", record)
				}
			}
			if row.Attempts[0].Status == "ok" && len(row.Exchanges) != 0 {
				t.Errorf("a successful call left text: %+v", row.Exchanges)
			}
		})
	}
}
