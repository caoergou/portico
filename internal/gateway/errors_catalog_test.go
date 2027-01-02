package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func actionableRequest(h http.Handler, path, key, lang, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("Accept-Language", lang)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func readActionable(t *testing.T, w *httptest.ResponseRecorder, status int, code string) map[string]any {
	t.Helper()
	var v struct {
		Error map[string]any
		ID    string `json:"request_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || w.Code != status || v.Error["code"] != code ||
		v.ID == "" || v.ID != w.Header().Get("X-Tollarch-Request-Id") || v.Error["request_id"] != v.ID || v.Error["next_step"] == "" || v.Error["next_step"] == nil {
		t.Fatalf("expected HTTP %d, %s and matching request IDs: %d %v %s", status, code, w.Code, w.Header(), w.Body)
	}
	return v.Error
}

func TestActionableEachCodeHasFix(t *testing.T) {
	terminators := map[string]rune{"en": '.', "zh-CN": '。'}
	for code, translations := range errorCatalog {
		for lang, copy := range translations {
			terminator, ok := terminators[lang]
			if !ok {
				t.Errorf("%s/%s has no registered test terminator", code, lang)
				continue
			}
			messageRunes, nextRunes := []rune(copy.message), []rune(copy.next)
			if len(messageRunes) == 0 || len(nextRunes) == 0 || copy.message == copy.next {
				t.Errorf("%s/%s needs two distinct sentences: %+v", code, lang, copy)
				continue
			}
			messageEnd, nextEnd := messageRunes[len(messageRunes)-1], nextRunes[len(nextRunes)-1]
			if messageEnd != nextEnd || !strings.ContainsRune(".。!！?？", messageEnd) {
				t.Errorf("%s/%s sentence endings differ or are invalid: %+v", code, lang, copy)
			}
			if messageEnd != terminator {
				t.Errorf("%s/%s ends with %q, want %q", code, lang, messageEnd, terminator)
			}
		}
	}
}

func TestActionableProtocolShape(t *testing.T) {
	e := setup(t)
	for _, tc := range []struct{ path, lang, fixture string }{
		{"/v1/chat/completions", "fr, zh-CN;q=0.8, en;q=0.9", `{"error":{"type":"unauthenticated","param":null}}`},
		{"/v1/responses", "zh;q=0", `{"error":{"type":"unauthenticated","param":null}}`},
		{"/v1/messages", "en;q=0.2, zh-Hans;q=0.9", `{"type":"error","error":{"type":"authentication_error"}}`},
		{"/v1/messages/count_tokens", "", `{"type":"error","error":{"type":"authentication_error"}}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			var fixture struct {
				Type  string
				Error map[string]any
			}
			if err := json.Unmarshal([]byte(tc.fixture), &fixture); err != nil {
				t.Fatal(err)
			}
			w := actionableRequest(e.requestHandler(), tc.path, "invalid", tc.lang, `{}`)
			var envelope struct{ Type string }
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || envelope.Type != fixture.Type {
				t.Fatalf("incorrect outer envelope: %s", w.Body)
			}
			body := readActionable(t, w, 401, "unauthenticated")
			for k, want := range fixture.Error {
				if got, ok := body[k]; !ok || got != want {
					t.Errorf("error.%s = %v, want %v", k, got, want)
				}
			}
			copy := errorCatalog["unauthenticated"]["en"]
			if tc.path == "/v1/messages" {
				copy = errorCatalog["unauthenticated"]["zh-CN"]
			}
			if msg, ok := body["message"].(string); !ok || !strings.HasPrefix(msg, copy.message) || body["next_step"] != copy.next {
				t.Fatalf("incorrect localized message: %s", w.Body)
			}
		})
	}
}

func TestActionableMemberPages(t *testing.T) {
	e := setup(t)
	h := e.requestHandler()
	for _, tc := range []struct {
		path, key, input string
		status           int
		code, en, zh     string
	}{
		{"/portal/api/try/chat/completions", "kb", `{"model":"unknown-model","messages":[{"role":"user","content":"hi"}]}`, 400, "invalid_request", "available model in Models & limits", "在「模型与额度」选择可用模型"},
		{"/v1/chat/completions", "invalid", `{}`, 401, "unauthenticated", "create a personal key in Personal keys", "在「个人密钥」创建个人密钥"},
		{"/v1/chat/completions", "kc", `{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`, 403, "not_entitled", "Open Models & limits to request model access", "在「模型与额度」申请模型权限"},
		{"/v1/chat/completions", "kb", `{"model":"unknown-model"}`, 400, "invalid_request", "choose a model listed in Models & limits", "从「模型与额度」选择可用模型"},
		{"/portal/api/requests", "kb", `{"reason":"test","capability":"unknown"}`, 400, "invalid_request", "Models & limits for models", "模型请查看「模型与额度」"},
	} {
		for lang, want := range map[string]string{"en": tc.en, "zh-CN": tc.zh} {
			w := actionableRequest(h, tc.path, tc.key, lang, tc.input)
			body := readActionable(t, w, tc.status, tc.code)
			next := body["next_step"].(string)
			if !strings.Contains(next, want) || !strings.HasSuffix(body["message"].(string), next) {
				t.Errorf("%s/%s: want %q in next step, got %s", tc.code, lang, want, w.Body)
			}
		}
	}
	e.g.Bus.Wait()
}

func TestActionableGlossary(t *testing.T) {
	stale := regexp.MustCompile(`(?i)\b(setup page|in people|suppliers?|setup codes?|in Me|Open Me|Keys & tools|My requests)\b|接入页|服务商|请求编号|连接码|公开地址|已拒绝|词元|吊销|密钥与工具|我的请求`)
	for code, translations := range errorCatalog {
		for lang, copy := range translations {
			if word := stale.FindString(copy.message + " " + copy.next); word != "" {
				t.Errorf("%s/%s uses obsolete wording %q", code, lang, word)
			}
		}
	}
	for hint, translations := range requestHints {
		for lang, text := range translations {
			if word := stale.FindString(text); word != "" {
				t.Errorf("hint %d/%s uses obsolete wording %q", hint, lang, word)
			}
		}
	}
	for _, tc := range []struct {
		hint   safeRequestHint
		en, zh string
	}{
		{hintConnectFields, "connect code", "接入码"},
		{hintConnectStorage, "command-line sign-in", "命令行登录"},
		{hintRenewConnectCode, "Command line page", "「命令行工具」"},
		{hintPublicURL, "public URL", "对外地址"},
	} {
		for lang, want := range map[string]string{"en": tc.en, "zh-CN": tc.zh} {
			if next := requestHints[tc.hint][lang]; !strings.Contains(next, want) {
				t.Errorf("hint %d/%s: %q lacks %q", tc.hint, lang, next, want)
			}
		}
	}
	for _, tc := range []struct{ code, en, zh string }{
		{"unsupported_request_format", "API reference", "「API 参考」"},
		{"unsupported_model_input", "Models & limits", "「模型与额度」"},
		{"provider_conflict", "provider", "供应商"},
		{"ledger_unavailable", "request ID", "请求 ID"},
		{"upstream_error", "request ID", "请求 ID"},
		{"setup_required", "/setup", "/setup"},
	} {
		for lang, want := range map[string]string{"en": tc.en, "zh-CN": tc.zh} {
			if next := errorCatalog[tc.code][lang].next; !strings.Contains(next, want) {
				t.Errorf("%s/%s: %q lacks %q", tc.code, lang, next, want)
			}
		}
	}
}

func TestActionablePersonalBudget(t *testing.T) {
	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for period, name := range map[string]string{"day": "daily", "week": "weekly", "month": "monthly"} {
		w := httptest.NewRecorder()
		writeErr(w, &BudgetDetail{Layer: "person", Period: period, Currency: "USD", Spent: 3, Limit: 3, ResetsAt: reset})
		body := readActionable(t, w, 402, "budget_exhausted")
		if body["limit_source"] != "person."+period || body["resets_at"] != reset.Format(time.RFC3339) ||
			!strings.Contains(body["message"].(string), name+" personal budget is exhausted (3.00 USD / 3.00 USD)") {
			t.Errorf("incorrect personal budget response: %s", w.Body)
		}
	}
}

func TestActionableBudgetDetailAndRequestID(t *testing.T) {
	e := setup(t)
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	model := `{"model":"mock/echo","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
	readActionable(t, actionableRequest(h, "/v1/messages", "bad-key", "", model), 401, "unauthenticated")
	readActionable(t, actionableRequest(h, "/v1/chat/completions", "kb", "", `{"model":"unknown-model"}`), 400, "invalid_request")
	if w := actionableRequest(h, "/v1/chat/completions", "kd", "", model); w.Code != 200 {
		t.Fatalf("seed budget spend: %d %s", w.Code, w.Body)
	}
	e.g.Bus.Wait()
	group := e.g.Cfg.Groups["frugal"]
	group.Budget = map[string]float64{"USD": 0.000001}
	e.g.Cfg.Groups["frugal"] = group
	p, err := e.g.Access.Authenticate("kd")
	if err != nil {
		t.Fatal(err)
	}
	err = e.g.checkBudget(context.Background(), p)
	var detail *BudgetDetail
	if !errors.Is(err, access.ErrBudget) || !errors.As(err, &detail) || detail.Layer != "group" || detail.Period != "month" || detail.Currency != "USD" || detail.Spent <= detail.Limit {
		t.Fatalf("budget detail = %+v, err = %v", detail, err)
	}
	now := time.Now().UTC()
	if want := time.Date(now.Year(), now.Month()+1, 1, 0, 0, 0, 0, time.UTC); detail.ResetsAt != want {
		t.Fatalf("reset = %v, want %v", detail.ResetsAt, want)
	}
	w := actionableRequest(h, "/v1/messages", "kd", "zh", model)
	body := readActionable(t, w, 402, "budget_exhausted")
	if body["limit_source"] != "group.month" || body["resets_at"] != detail.ResetsAt.Format(time.RFC3339) ||
		!strings.Contains(body["message"].(string), "组的每月预算") || w.Header().Get("Retry-After") != "" {
		t.Fatalf("incorrect budget response: %v %s", w.Header(), w.Body)
	}
	e.g.Bus.Wait()
	id := w.Header().Get("X-Tollarch-Request-Id")
	for _, endpoint := range []struct{ path, key string }{{"/admin/api/audit?request_id=" + id, "ka"}, {"/portal/api/usage", "kd"}} {
		if code, _, raw := e.do("GET", endpoint.path, endpoint.key, nil); code != 200 || !strings.Contains(raw, id) {
			t.Fatalf("request %s not found in %s: %d %s", id, endpoint.path, code, raw)
		}
	}
}

func TestActionableLimitFields(t *testing.T) {
	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	budget := &BudgetDetail{Layer: "group", Period: "month", Currency: "CNY", Spent: 0.69, Limit: 0.5, ResetsAt: reset}
	for _, lang := range []string{"en", "zh-CN"} {
		for _, anthropic := range []bool{false, true} {
			w := httptest.NewRecorder()
			sw := &statusWriter{ResponseWriter: w, errorLang: lang}
			write := writeErr
			if anthropic {
				write = writeAnthropicErr
			}
			write(sw, fmt.Errorf("reservation: %w", budget))
			body := readActionable(t, w, 402, "budget_exhausted")
			if body["limit_source"] != "group.month" || body["resets_at"] != reset.Format(time.RFC3339) || !strings.Contains(body["message"].(string), "0.69 CNY / 0.50 CNY") {
				t.Fatalf("incorrect money or limit fields: %s", w.Body)
			}
			t.Logf("%s (Anthropic=%t): %s", lang, anthropic, w.Body)
		}
	}
	for _, tc := range []struct {
		err                 error
		status              int
		code, source, retry string
	}{{access.ErrQuota, 429, "quota_exhausted", "group.day", ""}, {category.ErrNoVendor, 503, "rate_limited", "provider.cooldown", "8"}} {
		w := httptest.NewRecorder()
		if tc.retry != "" {
			w.Header().Set("Retry-After", tc.retry)
		}
		writeErr(w, tc.err)
		body := readActionable(t, w, tc.status, tc.code)
		at, perr := time.Parse(time.RFC3339, fmt.Sprint(body["resets_at"]))
		delay, derr := strconv.Atoi(w.Header().Get("Retry-After"))
		if perr != nil || derr != nil || delay <= 0 || body["limit_source"] != tc.source ||
			time.Until(at) < time.Duration(delay)*time.Second-2*time.Second {
			t.Fatalf("incorrect retry metadata: %v %s", w.Header(), w.Body)
		}
	}
}

func TestActionableNoInternalWords(t *testing.T) {
	banned := regexp.MustCompile(`(?i)\b(channel|deployment|revision|microdollars?|vault|inv[- ]?[0-9]+|upstream)\b|渠道|部署|修订号|微美元`)
	for code, translations := range errorCatalog {
		for lang, copy := range translations {
			if word := banned.FindString(copy.message + " " + copy.next); word != "" {
				t.Errorf("%s/%s exposes %q", code, lang, word)
			}
		}
	}
	for key, item := range unsupportedTranslationItems {
		for lang, label := range item.names {
			if word := banned.FindString(label); word != "" {
				t.Errorf("unsupportedTranslationItems[%s]/%s exposes %q", key, lang, word)
			}
		}
	}
	w := httptest.NewRecorder()
	writeErr(w, fmt.Errorf("%w: provider text marker", category.ErrNoVendor))
	readActionable(t, w, 503, "no_vendor")
	if strings.Contains(w.Body.String(), "provider text marker") {
		t.Fatal("provider text passed through the error writer")
	}
}

func TestActionableSpecializedWriters(t *testing.T) {
	e := setup(t)
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	call, err := e.g.begin(r.Context(), p, "model:mock/echo")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	e.g.rejectModelTranslation(&statusWriter{ResponseWriter: w, errorLang: "zh-CN"}, r, call,
		fmt.Errorf("%w: private request detail", model.ErrRequestTranslation), true)
	body := readActionable(t, w, 400, "unsupported_request_format")
	if body["request_id"] != call.RequestID || strings.Contains(w.Body.String(), "private request detail") ||
		!strings.Contains(body["message"].(string), "无法将此请求转换") {
		t.Fatalf("translation response: %s", w.Body)
	}
	e.g.Bus.Wait()
	w = httptest.NewRecorder()
	w.Header().Set("X-Request-Id", "provider-id")
	w.Header().Set("Retry-After", "10")
	writeMappedUpstreamError(&statusWriter{ResponseWriter: w, errorLang: "zh-CN"}, 401, "tollarch-id", true)
	body = readActionable(t, w, 502, "upstream_credential_rejected")
	if body["request_id"] != "tollarch-id" || body["next_step"] != "请联系管理员更新供应商账号。" ||
		w.Header().Get("X-Request-Id") != "" || w.Header().Get("Retry-After") != "" {
		t.Fatalf("provider account response: %v %s", w.Header(), w.Body)
	}
}

func TestActionableUnsupportedItemAllowlist(t *testing.T) {
	for _, tc := range []struct{ diagnostic, want string }{
		{"cannot translate non-text content to Anthropic Messages", "非文本内容"},
		{"cannot translate document content to OpenAI Chat Completions", "文档内容块（document）"},
		{"cannot translate thinking content to OpenAI Chat Completions", "思考内容块（thinking）"},
		{"cannot translate redacted_thinking content to OpenAI Chat Completions", "已脱敏思考内容块（redacted_thinking）"},
		{"cannot translate server_tool_use content to OpenAI Chat Completions", "服务端工具调用块（server_tool_use）"},
		{"cannot translate tool_result image content to OpenAI Chat Completions", "工具结果中的图片（tool_result）"},
		{"cannot translate invalid image source to OpenAI Chat Completions", "无效的图片来源"},
		{"cannot translate server tool web_search_20260318 to OpenAI Chat Completions", "联网搜索工具（web_search）"},
		{"cannot translate server tool web_search_PRIVATE to OpenAI Chat Completions", ""},
		{"cannot translate image content PRIVATE to OpenAI Chat Completions", ""},
	} {
		w := httptest.NewRecorder()
		writeActionableError(&statusWriter{ResponseWriter: w, errorLang: "zh-CN"}, 400,
			"unsupported_request_format", "invalid_request_error", false, errors.New(tc.diagnostic))
		body := readActionable(t, w, 400, "unsupported_request_format")
		wantParam := "messages"
		if tc.diagnostic == "cannot translate server tool web_search_20260318 to OpenAI Chat Completions" {
			wantParam = "tools"
		}
		if strings.Contains(w.Body.String(), "PRIVATE") || (tc.want == "" && body["param"] != nil) ||
			(tc.want != "" && (body["param"] != wantParam || !strings.Contains(body["message"].(string), tc.want))) {
			t.Fatalf("incorrect unsupported item: %s", w.Body)
		}
		if tc.diagnostic == "cannot translate server tool web_search_20260318 to OpenAI Chat Completions" {
			wen := httptest.NewRecorder()
			writeActionableError(&statusWriter{ResponseWriter: wen, errorLang: "en"}, 400,
				"unsupported_request_format", "invalid_request_error", false, errors.New(tc.diagnostic))
			enBody := readActionable(t, wen, 400, "unsupported_request_format")
			if enBody["param"] != "tools" || !strings.Contains(enBody["message"].(string), "web_search") {
				t.Fatalf("incorrect English unsupported item for web_search_20260318: %s", wen.Body)
			}
		}
		if tc.want != "" {
			t.Logf("unsupported response: %s", w.Body)
		}
	}
}

func TestActionableUnknownRequestBound(t *testing.T) {
	for _, tc := range []struct {
		lang, reason, notSent, outputLimit, simplerInput string
	}{
		{"en", "maximum cost", "was not sent to the provider", "output token limit", "text-only"},
		{"zh-CN", "最高费用", "未发送给供应商", "输出 Token 上限", "纯文本"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			w := httptest.NewRecorder()
			writeErr(&statusWriter{ResponseWriter: w, errorLang: tc.lang, modelAPI: true}, fmt.Errorf("private marker: %w", quota.ErrNoBound))
			out := readActionable(t, w, 400, "request_cost_unbounded")
			msg, next := fmt.Sprint(out["message"]), fmt.Sprint(out["next_step"])
			if !strings.Contains(msg, tc.reason) || !strings.Contains(msg, tc.notSent) || !strings.Contains(msg, next) ||
				!strings.Contains(next, tc.outputLimit) || !strings.Contains(next, tc.simplerInput) || strings.Contains(w.Body.String(), "private marker") {
				t.Fatalf("incorrect localized refusal: %s", w.Body)
			}
		})
	}
}

// A tool that the provider runs has no maximum cost. The refusal says so, in
// every format and also for a member who left the output limit out.
func TestActionableProviderToolBound(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	rate := int64(1_000_000)
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a refused request was sent") }))
	t.Cleanup(upstream.Close)
	for _, api := range []modelAPI{chatAPI, messagesAPI, responsesAPI, geminiAPI} {
		ch := Channel{ID: "tool-" + string(api), Name: "Private account " + string(api), Protocol: string(api), BaseURL: upstream.URL, PublicModel: "tool-" + string(api), UpstreamModel: "private-upstream", Enabled: true,
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
		if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != 201 {
			t.Fatalf("create model: %d %s", status, raw)
		}
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	for _, tc := range []struct {
		name, path, body string
		tool             bool
	}{
		{"responses", "/v1/responses", `{"model":"tool-openai-responses","input":"hi","max_output_tokens":9,"tools":[{"type":"web_search","external_web_access":false}]}`, true},
		{"responses, no output limit", "/v1/responses", `{"model":"tool-openai-responses","input":"hi","tools":[{"type":"function","name":"f"},{"type":"web_search"}]}`, true},
		{"messages", "/v1/messages", `{"model":"tool-anthropic","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`, true},
		{"gemini", "/v1beta/models/tool-gemini:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":9},"tools":[{"googleSearch":{}}]}`, true},
		{"chat", "/v1/chat/completions", `{"model":"tool-openai-chat","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"web_search_options":{}}`, true},
		{"a tool of the client", "/v1/messages", `{"model":"tool-anthropic","max_tokens":9,"messages":[{"role":"user","content":"hi"}],"tools":[{"type":"bash_20250124","name":"bash"}]}`, false},
		{"another cause", "/v1/responses", `{"model":"tool-openai-responses","input":"hi","tools":[{"type":"function","name":"f"}]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for lang, words := range map[string][3]string{"en": {"the provider runs a tool", "Turn that tool off in your client", "~/.codex/config.toml"}, "zh-CN": {"请求中有由供应商运行的工具", "请在客户端关闭该工具", "~/.codex/config.toml"}} {
				r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer kb")
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Accept-Language", lang)
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				out := readActionable(t, w, 400, "request_cost_unbounded")
				msg, next := fmt.Sprint(out["message"]), fmt.Sprint(out["next_step"])
				if strings.Contains(next, "/v1/search") != tc.tool || strings.Contains(msg, words[0]) != tc.tool || strings.Contains(next, words[1]) != tc.tool || strings.Contains(next, words[2]) != tc.tool || !strings.HasSuffix(msg, next) {
					t.Errorf("%s: %s", lang, w.Body)
				}
				if strings.Contains(strings.ToLower(w.Body.String()), "private") {
					t.Errorf("the refusal names the account or its model: %s", w.Body)
				}
				e.g.Bus.Wait()
				if row := limitsLedgerEvent(t, e, w); row.ErrorCode != quota.ErrNoBound.Error() {
					t.Errorf("recorded as %q", row.ErrorCode)
				}
			}
		})
	}
}

func TestActionableUnpricedModelAndSetup(t *testing.T) {
	_, setup, _, _ := setupFixture(t)
	w := actionableRequest(setup, "/v1/messages", "", "zh", `{}`)
	if msg := readActionable(t, w, 503, "setup_required")["message"].(string); !strings.Contains(msg, "尚未完成初始化") {
		t.Fatalf("setup response: %s", w.Body)
	}
	for _, lang := range []string{"en", "zh-CN"} {
		w := httptest.NewRecorder()
		writeErr(&statusWriter{ResponseWriter: w, errorLang: lang}, fmt.Errorf("%w: private model name", ErrUnpricedModel))
		out := readActionable(t, w, 503, "unpriced_model")
		want := errorCatalog["unpriced_model"][lang].message
		if strings.Contains(w.Body.String(), "private model name") || !strings.Contains(out["message"].(string), want) {
			t.Fatalf("incorrect %s unpriced response: %s", lang, w.Body)
		}
	}
}

func TestActionableConsoleHints(t *testing.T) {
	e := setup(t)
	h := e.requestHandler()
	w := actionableRequest(h, "/portal/api/requests", "kb", "", `{}`)
	body := readActionable(t, w, 400, "invalid_request")
	if body["next_step"] != "Say what you need it for." || !strings.HasSuffix(body["message"].(string), "Say what you need it for.") {
		t.Fatalf("missing form hint: %s", w.Body)
	}
	t.Logf("console response: %s", w.Body)
	{
		w := actionableRequest(h, "/portal/api/requests", "kb", "", `{"reason":"test","capability":"PRIVATE_VALUE"}`)
		body := readActionable(t, w, 400, "invalid_request")
		if strings.Contains(w.Body.String(), "PRIVATE_VALUE") || !strings.Contains(body["message"].(string), "Choose a capability") {
			t.Fatalf("/portal/api/requests lost its hint or exposed input: %s", w.Body)
		}
	}
	{
		w := actionableRequest(h, "/v1/chat/completions", "kb", "", `{"model":"PRIVATE_VALUE"}`)
		body := readActionable(t, w, 400, "invalid_request")
		msg := body["message"].(string)
		if !strings.Contains(msg, `There is no model "PRIVATE_VALUE".`) || !strings.Contains(msg, "choose a model") {
			t.Fatalf("/v1/chat/completions lost its unknown-model message or hint: %s", w.Body)
		}
	}
	handler := logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("mode") {
		case "plain":
			writeErr(w, fmt.Errorf("%w: %s", errBadRequest, r.URL.Query().Get("hint")))
		case "unknown":
			writeErr(w, safeRequestHint(255))
		default:
			writeErr(w, hintRequestReason)
		}
	}))
	for _, path := range []string{"/portal/api/requests?mode=plain&hint=PRIVATE_VALUE", "/portal/api/requests?mode=unknown", "/v1/test"} {
		w := actionableRequest(handler, path, "", "", `{}`)
		readActionable(t, w, 400, "invalid_request")
		if strings.Contains(w.Body.String(), "PRIVATE_VALUE") || strings.Contains(w.Body.String(), "Say what you need it for.") {
			t.Fatalf("unexpected hint in %s: %s", path, w.Body)
		}
	}
}

func TestActionableBudgetCurrencyOrder(t *testing.T) {
	e := setup(t)
	group := e.g.Cfg.Groups["frugal"]
	group.Budget = map[string]float64{"USD": 0.50, "CNY": 0.50, "EUR": 0.90}
	e.g.Cfg.Groups["frugal"] = group
	e.g.Cfg.ExchangeRates = map[string]float64{"CNY": 0.14, "EUR": 1.10}
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	for currency, amount := range map[string]int64{"USD": 690_000, "CNY": 690_000, "EUR": 100_000} {
		if err := e.g.Ledger.RecordDurable(meter.Row{Time: time.Now(), RequestID: newID(), User: "dan", Status: "ok", Currency: currency, Microdollars: &amount}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := e.g.Access.Authenticate("kd")
	if err != nil {
		t.Fatal(err)
	}
	for range 64 {
		var detail *BudgetDetail
		if err := e.g.checkBudget(context.Background(), p); !errors.As(err, &detail) || detail.Currency != "CNY" {
			t.Fatalf("want first exceeded currency CNY, got %+v (%v)", detail, err)
		}
	}
}

func TestActionableWrappedImageInputSentinel(t *testing.T) {
	e := setup(t)
	r := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	call, err := e.g.begin(r.Context(), p, "model:mock/echo")
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	e.g.rejectModelTranslation(w, r, call, fmt.Errorf("%w: wrapped: %w", errChannelInput, errImageInputDisabled), true)
	readActionable(t, w, 400, "image_input_disabled")
	e.g.Bus.Wait()
}

func TestBadRequestHintsAreSourceLiterals(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch fn := call.Fun.(type) {
			case *ast.Ident:
				switch fn.Name {
				case "hintText":
					t.Errorf("%s: do not explicitly convert to hintText", files.Position(call.Pos()))
				case "badRequestHint", "badRequestCause":
					if len(call.Args) == 0 {
						break
					}
					if lit, ok := call.Args[0].(*ast.BasicLit); !ok || lit.Kind != token.STRING {
						t.Errorf("%s: %s requires a string literal", files.Position(call.Pos()), fn.Name)
					}
				}
			case *ast.SelectorExpr:
				pkg, ok := fn.X.(*ast.Ident)
				if !ok || !((pkg.Name == "fmt" && fn.Sel.Name == "Errorf") || (pkg.Name == "errors" && fn.Sel.Name == "New")) {
					break
				}
				ast.Inspect(call, func(node ast.Node) bool {
					if id, ok := node.(*ast.Ident); ok && id.Name == "errBadRequest" {
						t.Errorf("%s: use badRequestHint or badRequestCause instead of constructing an errBadRequest message", files.Position(call.Pos()))
					}
					return true
				})
			}
			return true
		})
	}
}

func TestActionableAdminValidationHints(t *testing.T) {
	e := setup(t)
	h := e.requestHandler()
	for _, tc := range []struct{ method, path, input, want string }{
		{http.MethodDelete, "/portal/api/keys/nokey", "", "No such key; refresh your personal keys and try again."},
		{http.MethodGet, "/admin/api/usage/export.csv?month=PRIVATE", "", "Enter month as YYYY-MM."},
		{http.MethodPost, "/admin/api/connections", `{"id":"test","name":"Test","base_url":"https://example.invalid","deployments":[{"id":"PRIVATE","public_model":"test","upstream_model":"test","enabled":true}]}`, "Save a new model route as disabled before enabling it."},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.input))
			r.Header.Set("Authorization", "Bearer ka")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept-Language", "zh")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			body := readActionable(t, w, 400, "invalid_request")
			if body["message"] != tc.want || body["next_step"] != tc.want || strings.Contains(w.Body.String(), "PRIVATE") {
				t.Fatalf("wrong or unredacted hint: %s", w.Body)
			}
		})
	}
}

func TestActionablePausedTaskPointsToSessionControls(t *testing.T) {
	for lang, path := range map[string]string{
		"en":    "My usage → Task sessions",
		"zh-CN": "我的用量 › 任务会话",
	} {
		if next := errorCatalog[pauseCode][lang].next; !strings.Contains(next, path) {
			t.Errorf("%s pause hint %q must point to %q", lang, next, path)
		}
	}
}
