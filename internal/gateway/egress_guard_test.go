package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/hooks"
)

func TestEgressGuardProtocols(t *testing.T) {
	e := setup(t)
	dir := t.TempDir()
	if err := e.g.Access.UseStore(filepath.Join(dir, "guard.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true}); err != nil {
		t.Fatal(err)
	}

	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	var hits, records atomic.Int32
	e.g.Bus.On(hooks.MeterRecord, "test/guard", 1, func(_ context.Context, p any) (any, error) {
		c := p.(*Call)
		if c.Status == "denied" && !c.accessDenied && !c.sessionPaused && len(c.Attempts) == 0 && !c.quotaHeld && c.ledgerIntentID == "" {
			records.Add(1)
		}
		return nil, nil
	})
	var blocked int32
	for _, tc := range []struct {
		api    modelAPI
		path   string
		bodies [3]string
	}{
		{chatAPI, "/v1/chat/completions", [3]string{
			`{"model":"scan","messages":[{"role":"user","content":%q}]}`,
			`{"model":"scan","messages":[{"role":"tool","tool_call_id":"c","content":%q}]}`,
			`{"model":"scan","messages":[{"role":"system","content":%q},{"role":"user","content":"ok"}]}`,
		}},
		{messagesAPI, "/v1/messages", [3]string{
			`{"model":"scan","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":%q}]}]}`,
			`{"model":"scan","max_tokens":16,"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":%q}]}]}]}`,
			`{"model":"scan","max_tokens":16,"system":[{"type":"text","text":%q}],"messages":[{"role":"user","content":"ok"}]}`,
		}},
		{responsesAPI, "/v1/responses", [3]string{
			`{"model":"scan","input":%q}`,
			`{"model":"scan","input":[{"type":"function_call_output","call_id":"c","output":%q}]}`,
			`{"model":"scan","instructions":%q,"input":"ok"}`,
		}},
		{geminiAPI, "/v1beta/models/scan:generateContent", [3]string{
			`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`,
			`{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"data":%q}}}]}]}`,
			`{"system_instruction":{"parts":[{"text":%q}]},"contents":[{"role":"user","parts":[{"text":"ok"}]}]}`,
		}},
	} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			writeGeminiPairReply(w, string(tc.api), "completion")
		}))
		t.Cleanup(up.Close)
		ch := geminiPairChannel(string(tc.api), up.URL, string(tc.api), "fixture")
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
		for i, key := range []struct{ category, secret string }{
			{"PRIVATE_KEY", "-----BEGIN " + "PRIVATE KEY-----\nfixture-body\n-----END PRIVATE KEY-----"},
			{"AWS_ACCESS_KEY", "AKIA" + strings.Repeat("Q", 16)},
			{"GITHUB_TOKEN", "ghp_" + strings.Repeat("Q", 36)},
		} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/stream=%t", tc.api, key.category, stream), func(t *testing.T) {
					path := strings.Replace(tc.path, "scan", string(tc.api), 1)
					body := strings.Replace(fmt.Sprintf(tc.bodies[i], "guard-fixture "+key.secret), "scan", string(tc.api), 1)
					lang := "en"
					if stream {
						lang = "zh-CN"
						if tc.api == geminiAPI {
							path = strings.Replace(path, "generateContent", "streamGenerateContent?alt=sse", 1)
						} else {
							body = `{"stream":true,` + body[1:]
						}
					}
					w := pinCall(e, "kb", path, body, map[string]string{"Accept-Language": lang})
					if hits.Load() != 0 || w.Code != 400 || strings.Contains(w.Body.String(), "guard-fixture") || strings.Contains(w.Body.String(), key.secret) {
						t.Fatalf("egress guard: HTTP %d, calls %d", w.Code, hits.Load())
					}
					err := readActionable(t, w, 400, "secret_detected")
					var envelope struct{ Type string }
					if json.Unmarshal(w.Body.Bytes(), &envelope) != nil || (envelope.Type == "error") != (tc.api == messagesAPI) || err["type"] != "invalid_request_error" ||
						err["rule_category"] != key.category || err["next_step"] != errorCatalog["secret_detected"][lang].next || w.Header().Get("Content-Type") != "application/json" {
						t.Fatal("missing protocol envelope, localized next step or safe category")
					}
					blocked++
					row := limitsLedgerEvent(t, e, w)
					if records.Load() != blocked || row.Status != "denied" || row.PriceSource != priceNoEgress || row.CostPending || row.Microdollars == nil || *row.Microdollars != 0 ||
						row.AttemptsJSON != "[]" || row.DimsJSON != "[]" || row.ErrorCode != "secret_detected:"+key.category {
						t.Fatal("expected one no-egress receipt and one denial event")
					}
				})
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 {
		t.Fatal("missing SQLite data")
	}
	for _, entry := range entries {
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range []string{"guard-fixture", "fixture-body", strings.Repeat("Q", 16)} {
			if bytes.Contains(raw, []byte(marker)) || strings.Contains(logs.String(), marker) {
				t.Fatal("sensitive input persisted or logged")
			}
		}
	}
}

func TestEgressGuardAdmission(t *testing.T) {
	e := limitsFixture(t)
	if _, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true}); err != nil {
		t.Fatal(err)
	}
	a := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	b := slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	c := slotRoute(t, e, "gamma", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":100000}]}`, 200)
	const path = "/v1/chat/completions"
	key := "AKIA" + strings.Repeat("R", 16)
	body := strings.Replace(slotChat, "test", key, 1)
	readActionable(t, limitsResponse(e, "POST", path, "", "kc", body), 403, "not_entitled")
	bad := strings.Replace(body, `"messages"`, `"store":true,"input"`, 1)
	readActionable(t, limitsResponse(e, "POST", "/v1/responses", "", "kb", bad), 400, "unsupported_model_input")
	for _, tc := range []struct{ path, body string }{
		{path, body},
		// The translation to Chat joins consecutive assistant messages.
		{"/v1/responses", fmt.Sprintf(`{"model":"tollarch/coding","input":[{"role":"assistant","content":"AK"},{"role":"assistant","content":%q}]}`, key[2:])},
		{"/v1/messages", fmt.Sprintf(`{"model":"tollarch/coding","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"AK"},{"type":"text","text":%q}]}]}`, key[2:])},
		{path, strings.Replace(slotChat, `"messages"`, `"tools":[{"type":"function","function":{"name":"f","parameters":{"description":"`+key+`"}}}],"messages"`, 1)},
		{path, fmt.Sprintf(`{"model":"tollarch/coding","messages":[{"role":"assistant","tool_calls":[{"type":"function","function":{"name":"f","arguments":"{\"x\":\"\\u0041%s\"}"}}]}]}`, key[1:])},
	} {
		w := limitsResponse(e, "POST", tc.path, "", "kb", tc.body)
		readActionable(t, w, 400, "secret_detected")
		row := limitsLedgerEvent(t, e, w)
		if row.SlotRevision != 1 || row.RequestedModel != "tollarch/coding" || row.AttemptsJSON != "[]" || row.CostPending {
			t.Fatal("slot refusal lost its original target or charged usage")
		}
	}
	var holds int
	if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM quota_reservations`).Scan(&holds); err != nil || holds != 0 || a.Load()+b.Load()+c.Load() != 0 {
		t.Fatal("blocked slot reached a provider or reserved spend")
	}
	readActionable(t, limitsResponse(e, "POST", path, "", "kb", strings.Replace(limitsChat, "hello", key, 1)), 400, "secret_detected")
	e.g.Cfg.ModelAliases = map[string]string{"gpt-*": "mock/echo"}
	alias := limitsResponse(e, "POST", path, "", "kb", strings.Replace(limitsChat, "mock/echo", "gpt-"+key, 1))
	readActionable(t, alias, 400, "secret_detected")
	if limitsLedgerEvent(t, e, alias).RequestedModel != "" {
		t.Fatal("a credential entered as a model alias reached the ledger")
	}
	ok := limitsRequest(t, e, "POST", path, "", "kb", strings.Replace(slotChat, "test", "user@example.org AKIA-short", 1), 200)
	if row := limitsLedgerEvent(t, e, ok); a.Load() != 1 || row.Microdollars == nil || *row.Microdollars != 18 {
		t.Fatal("clean request did not use normal settlement")
	}
}

func TestEgressGuardTranslationError(t *testing.T) {
	e := limitsFixture(t)
	hits := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	for _, role := range []string{"AKIA" + strings.Repeat("X", 16), "private-role-marker"} {
		body := fmt.Sprintf(`{"model":"alpha","input":[{"role":%q,"content":"ok"}]}`, role)
		w := limitsResponse(e, "POST", "/v1/responses", "", "kb", body)
		readActionable(t, w, 400, "unsupported_request_format")
		if hits.Load() != 0 || strings.Contains(w.Body.String(), role) || strings.Contains(limitsLedgerEvent(t, e, w).ErrorCode, role) {
			t.Fatal("translation error exposed the rejected role")
		}
	}
}

func TestEgressGuardGeminiCount(t *testing.T) {
	e := limitsFixture(t)
	up := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("count reached provider") }))
	defer up.Close()
	if _, err := e.g.saveChannel(newGeminiTestChannel("count", "count", "counter", up.URL, 1), true); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"generateContentRequest", "generate_content_request"} {
		body := fmt.Sprintf(`{%q:{"contents":[{"role":"user","parts":[{"functionCall":{"args":{"token":"ghp_%s"}}}]}]}}`, field, strings.Repeat("S", 36))
		w := limitsResponse(e, "POST", "/v1beta/models/count:countTokens", "", "kb", body)
		readActionable(t, w, 400, "secret_detected")
	}
	if len(mustLedgerRecent(t, e.g.Ledger, "bob", 10)) != 0 {
		t.Fatal("count became billable")
	}
}

func BenchmarkEgressGuard32KiB(b *testing.B) {
	var messages []any
	for range 32 {
		messages = append(messages, map[string]any{"role": "user", "content": strings.Repeat("example ", 128)})
	}
	q := modelRequest{body: map[string]any{"messages": messages}}
	b.SetBytes(32 << 10)
	b.ReportAllocs()
	for b.Loop() {
		if q.egressSecret(guardrails.Scanner{}) != nil {
			b.Fatal("unexpected block")
		}
	}
}

func TestEgressGuardModelAlias(t *testing.T) {
	e := limitsFixture(t)
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		writeGeminiPairReply(w, string(geminiAPI), "completion")
	}))
	defer up.Close()
	if _, err := e.g.saveChannel(newGeminiTestChannel("guard", "guard", "counter", up.URL, 1), true); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000}]}`, 200)
	e.g.Cfg.ModelAliases = map[string]string{"gpt-*": "mock/echo", "gem-*": "guard"}
	marker := "AKIA" + strings.Repeat("R", 16)
	chat := strings.Replace(limitsChat, "mock/echo", "gpt-"+marker, 1)
	path := "/v1beta/models/gem-" + marker + ":"
	const gem = `{"contents":[{"role":"user","parts":[{"text":"ok"}]}],"generationConfig":{"maxOutputTokens":8}}`
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	e.g.Bus.On(hooks.MeterRecord, "test/alias", 1, func(_ context.Context, p any) (any, error) {
		if strings.Contains(p.(*Call).RequestedModel, marker) {
			t.Error("sensitive alias in event")
		}
		return nil, nil
	})
	for _, tc := range []struct {
		name, key, url, body string
		status               int
		code                 string
	}{
		{"static-denied", "kc", "/v1/chat/completions", chat, 403, "not_entitled"},
		{"shared-state", "kb", "/v1/responses", fmt.Sprintf(`{"model":"gpt-%s","input":"ok","store":true}`, marker), 400, "unsupported_model_input"},
		{"translation", "kb", "/v1/responses", fmt.Sprintf(`{"model":"gpt-%s","input":[{"role":"other","content":"ok"}]}`, marker), 400, "unsupported_request_format"},
		{"managed-denied", "kc", path + "generateContent", gem, 403, "not_entitled"},
		{"generate", "kb", path + "generateContent", gem, 400, "secret_detected"},
		{"stream", "kb", path + "streamGenerateContent?alt=sse", gem, 400, "secret_detected"},
		{"count", "kb", path + "countTokens", gem, 400, "secret_detected"},
		{"anonymous", "", "/v1beta/models/gem-" + marker + ":generateContent", gem, 401, "unauthenticated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := limitsResponse(e, "POST", tc.url, "", tc.key, tc.body)
			if w.Code != tc.status || strings.Contains(w.Body.String()+fmt.Sprint(w.Header()), marker) {
				t.Fatalf("unsafe response or wrong status: %d", w.Code)
			}
			readActionable(t, w, tc.status, tc.code)
			if tc.name != "anonymous" && tc.name != "count" {
				row := limitsLedgerEvent(t, e, w)
				if row.RequestedModel != "" || row.AttemptsJSON != "[]" {
					t.Fatal("sensitive alias or attempt in ledger")
				}
			}
		})
	}
	h := map[string]string{"X-Tollarch-Run-Id": "guard-replay"}
	first := pinCall(e, "kb", "/v1/chat/completions", chat, h)
	row := limitsLedgerEvent(t, e, first)
	limitsRequest(t, e, "POST", "/portal/api/sessions/"+row.SessionKeyHash+"/pause", "bob", "", `{"revision":0,"minutes":15}`, 200)
	paused := pinCall(e, "kb", path+"generateContent", gem, h)
	readActionable(t, paused, 429, "session_paused")
	if limitsLedgerEvent(t, e, paused).RequestedModel != "" || strings.Contains(logs.String(), marker) {
		t.Error("alias reached a pause receipt or path log")
	}
	var holds int
	if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM quota_reservations`).Scan(&holds); err != nil || holds != 0 || calls.Load() != 0 {
		t.Error("sensitive alias reached a provider or reserved spend")
	}
}
