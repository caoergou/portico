package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/model"
)

const (
	guardedEmail = "alice.private@example.com"
	guardedPhone = "13912345678"
)

// guardedUpstream records every body the gateway sends for the model "guarded".
type guardedUpstream struct {
	mu     sync.Mutex
	bodies []string
	reply  func(sent string) string // optional Chat answer text
}

func (u *guardedUpstream) sent() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.bodies...)
}

func guardedEnv(t *testing.T, protocol modelAPI, declared bool) (*env, *guardedUpstream) {
	t.Helper()
	e := setup(t)
	if declared {
		e.g.Catalog = catalog.NewEmbedded()
		if err := e.g.Catalog.ApplyOverlaysJSON([]byte(`{"schema_version":1,"wire_rules":[{"prefixes_any":["up-guarded"],"wire_constraints":{"allowed_params":["trace_note","shared_note","generationConfig.prefixed_note"],"vendor_only_params":["shared_note","generationConfig.vendor_note"]}}]}`)); err != nil {
			t.Fatal(err)
		}
		e.g.Catalog.SetModels("custom", catalog.Model{ID: "up-guarded", Name: "Up Guarded"})
	}
	if _, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionRedactRestore, EnableSecrets: true, EnablePII: true}); err != nil {
		t.Fatal(err)
	}
	u := &guardedUpstream{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.bodies = append(u.bodies, string(raw))
		u.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			_, _ = io.WriteString(w, `{"input_tokens":42}`)
			return
		}
		if strings.HasSuffix(r.URL.Path, ":countTokens") {
			_, _ = io.WriteString(w, `{"totalTokens":42}`)
			return
		}
		if u.reply != nil {
			answer, _ := json.Marshal(u.reply(string(raw)))
			_, _ = io.WriteString(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":`+string(answer)+`}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
			return
		}
		if protocol == geminiAPI {
			writeGeminiPairReply(w, string(geminiAPI), "completion")
			return
		}
		poolReply(protocol)(w, r)
	}))
	t.Cleanup(server.Close)
	ch := Channel{ID: "guarded", Name: "guarded", Protocol: string(protocol), BaseURL: server.URL, PublicModel: "guarded", UpstreamModel: "up-guarded", Enabled: true}
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	return e, u
}

// A model with declared parameters is decoded separately. Both the text and the
// value of the declared parameter must leave redacted.
func TestGuardrailRedactsModelsWithDeclaredParams(t *testing.T) {
	for _, api := range []modelAPI{chatAPI, responsesAPI, messagesAPI} {
		t.Run(string(api), func(t *testing.T) {
			e, u := guardedEnv(t, api, true)
			path, text := "/v1/chat/completions", `"messages":[{"role":"user","content":"mail `+guardedEmail+`"}],"max_tokens":50`
			switch api {
			case responsesAPI:
				path, text = "/v1/responses", `"input":"mail `+guardedEmail+`"`
			case messagesAPI:
				path = "/v1/messages"
			}
			w := pinCall(e, "kb", path, `{"model":"guarded",`+text+`,"trace_note":{"by":["`+guardedEmail+`"]}}`, nil)
			sent := u.sent()
			if w.Code != http.StatusOK || len(sent) != 1 {
				t.Fatalf("status=%d sent=%d %s", w.Code, len(sent), w.Body)
			}
			if strings.Contains(sent[0], guardedEmail) || strings.Count(sent[0], "TOLLARCH_SECRET") != 2 || !strings.Contains(sent[0], "trace_note") {
				t.Fatalf("want text and declared parameter redacted, sent %s", sent[0])
			}
		})
	}
}

// Redacting an unquoted number breaks the tool arguments, so the redacted
// request cannot be encoded. The original must not be sent in its place.
func TestGuardrailRefusesWhatItCannotRedact(t *testing.T) {
	e, u := guardedEnv(t, messagesAPI, false)
	w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"guarded","max_tokens":50,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"call","arguments":"{\"phone\":`+guardedPhone+`}"}}]},{"role":"tool","tool_call_id":"c1","content":"done"}],"tools":[{"type":"function","function":{"name":"call","parameters":{"type":"object","properties":{}}}}]}`, nil)
	for _, body := range u.sent() {
		if strings.Contains(body, guardedPhone) {
			t.Fatalf("status=%d, original sent: %s", w.Code, body)
		}
	}
	if len(u.sent()) == 0 && (w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), guardedPhone)) {
		t.Fatalf("want a refusal without the value: %d %s", w.Code, w.Body)
	}
}

func TestGuardrailRedactsTokenCounting(t *testing.T) {
	for _, declared := range []bool{false, true} {
		e, u := guardedEnv(t, messagesAPI, declared)
		w := pinCall(e, "kb", "/v1/messages/count_tokens", `{"model":"guarded","system":"owner `+guardedEmail+`","messages":[{"role":"user","content":"mail `+guardedEmail+`"}],"tools":[{"name":"f","description":"ask `+guardedEmail+`","input_schema":{"type":"object"}}]}`, nil)
		sent := u.sent()
		if w.Code != http.StatusOK || w.Header().Get(tokenCountSourceHeader) != "provider" || len(sent) != 1 {
			t.Fatalf("declared=%v status=%d sent=%d %s", declared, w.Code, len(sent), w.Body)
		}
		if strings.Contains(sent[0], guardedEmail) || strings.Count(sent[0], "TOLLARCH_SECRET") != 3 {
			t.Fatalf("declared=%v count_tokens body not redacted: %s", declared, sent[0])
		}
	}
}

// The prepared plan is what gets sent, so replacing a translated body has to
// reach it, without touching the request other candidates still use.
func TestReplacedTranslationReachesThePlan(t *testing.T) {
	e, _ := guardedEnv(t, chatAPI, false)
	c := candidate{id: "x", upstream: "u", m: e.g.channels.snapshot()[0].manifest()}
	key := candidateTranslationKey(c)
	raw, redacted := map[string]any{"text": guardedEmail}, map[string]any{"text": "hidden"}
	q := &modelRequest{
		api: responsesAPI, plansByCand: map[string]*model.IREncodedPlan{key: {Body: raw}},
		translated: map[modelAPI]map[string]any{chatAPI: raw}, translatedByCand: map[string]map[string]any{key: raw},
	}
	out := withReplacedTranslatedBody(q, q, c, redacted)
	if out.plansByCand[key].Body["text"] != "hidden" || out.translatedForCandidate(c)["text"] != "hidden" {
		t.Fatalf("plan=%v translated=%v", out.plansByCand[key].Body, out.translatedForCandidate(c))
	}
	if q.plansByCand[key].Body["text"] != guardedEmail || q.translatedForCandidate(c)["text"] != guardedEmail {
		t.Fatal("the shared request was changed")
	}
}

// Each request holds personal data in one place that used to be sent as it was
// received. Either it leaves redacted or the request is refused.
func TestGuardrailCoversEveryCopyOfTheConversation(t *testing.T) {
	const chatPath, geminiPath = "/v1/chat/completions", "/v1beta/models/guarded:generateContent"
	call := `{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{}}}]}`
	for _, tc := range []struct {
		name, path, body string
		protocol         modelAPI
		declared, refuse bool
	}{
		{name: "gemini prefixed parameter", path: geminiPath, protocol: geminiAPI, declared: true,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"prefixed_note":"` + guardedEmail + `"}}`},
		{name: "gemini vendor parameter", path: geminiPath, protocol: geminiAPI, declared: true,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"vendor_note":"` + guardedEmail + `"}}`},
		{name: "object name in parameter", path: chatPath, protocol: chatAPI, declared: true,
			body: `{"model":"guarded","messages":[{"role":"user","content":"hi"}],"trace_note":{"` + guardedEmail + `":1}}`},
		{name: "number in parameter", path: chatPath, protocol: chatAPI, declared: true,
			body: `{"model":"guarded","messages":[{"role":"user","content":"hi"}],"trace_note":{"phone":` + guardedPhone + `}}`},
		{name: "gemini tool result", path: geminiPath, protocol: geminiAPI, refuse: true,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]},` + call + `,{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"phone":` + guardedPhone + `}}}]}]}`},
		{name: "gemini tool arguments", path: geminiPath, protocol: geminiAPI, refuse: true,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]},` + strings.Replace(call, `{}`, `{"phone":`+guardedPhone+`}`, 1) + `,{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"ok":true}}}]}]}`},
		{name: "chat reasoning_content", path: chatPath, protocol: chatAPI,
			body: `{"model":"guarded","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"ok","reasoning_content":"` + guardedEmail + `"},{"role":"user","content":"go"}]}`},
		{name: "chat reasoning", path: chatPath, protocol: chatAPI,
			body: `{"model":"guarded","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"ok","reasoning":"` + guardedEmail + `"},{"role":"user","content":"go"}]}`},
		{name: "chat thinking_blocks", path: chatPath, protocol: chatAPI,
			body: `{"model":"guarded","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"ok","thinking_blocks":[{"type":"thinking","thinking":"` + guardedEmail + `"}]},{"role":"user","content":"go"}]}`},
		{name: "chat reasoning_details", path: chatPath, protocol: chatAPI,
			body: `{"model":"guarded","messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"ok","reasoning_details":[{"type":"reasoning.encrypted","data":"` + guardedEmail + `"}]},{"role":"user","content":"go"}]}`},
		{name: "chat message name", path: chatPath, protocol: chatAPI,
			body: `{"model":"guarded","messages":[{"role":"user","name":"` + guardedEmail + `","content":"hi"}]}`},
		{name: "responses reasoning content", path: "/v1/responses", protocol: responsesAPI,
			body: `{"model":"guarded","input":[{"role":"user","content":"hi"},{"type":"reasoning","id":"rs_1","summary":[],"content":[{"type":"reasoning_text","text":"` + guardedEmail + `"}]},{"role":"user","content":"go"}]}`},
		{name: "responses shell call", path: "/v1/responses", protocol: responsesAPI,
			body: `{"model":"guarded","input":[{"role":"user","content":"hi"},{"type":"local_shell_call","call_id":"c1","status":"completed","action":{"type":"exec","command":["echo","` + guardedEmail + `"]}},{"type":"local_shell_call_output","call_id":"c1","output":"ok"}]}`},
		{name: "messages server tool", path: "/v1/messages", protocol: messagesAPI,
			body: `{"model":"guarded","max_tokens":50,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"query":"` + guardedEmail + `"}},{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[]}]},{"role":"user","content":"go"}]}`},
		{name: "gemini tool result parts", path: geminiPath, protocol: geminiAPI,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]},` + call + `,{"role":"user","parts":[{"functionResponse":{"name":"lookup","response":{"ok":true},"parts":[{"text":"` + guardedEmail + `"}]}}]}]}`},
		{name: "gemini executed code", path: geminiPath, protocol: geminiAPI,
			body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"executableCode":{"language":"PYTHON","code":"print('` + guardedEmail + `')"}}]},{"role":"user","parts":[{"text":"go"}]}]}`},
		{name: "gemini nested request", path: geminiPath, protocol: geminiAPI,
			body: `{"generateContentRequest":{"contents":[{"role":"user","parts":[{"text":"` + guardedEmail + `"}]}]}}`},
		{name: "gemini token count", path: "/v1beta/models/guarded:countTokens", protocol: geminiAPI,
			body: `{"contents":[{"role":"user","parts":[{"text":"` + guardedEmail + `"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, u := guardedEnv(t, tc.protocol, tc.declared)
			w := pinCall(e, "kb", tc.path, tc.body, nil)
			sent := strings.Join(u.sent(), "\n")
			if strings.Contains(sent, guardedEmail) || strings.Contains(sent, guardedPhone) {
				t.Fatalf("status=%d, original sent: %s", w.Code, sent)
			}
			if tc.refuse {
				if w.Code != http.StatusBadRequest || sent != "" || strings.Contains(w.Body.String(), guardedPhone) {
					t.Fatalf("want a refusal without the value: %d %s sent=%s", w.Code, w.Body, sent)
				}
				return
			}
			if w.Code != http.StatusOK || !strings.Contains(sent, "TOLLARCH_SECRET") {
				t.Fatalf("status=%d %s sent=%s", w.Code, w.Body, sent)
			}
			// Token counting returns no redaction header.
			if count := w.Header().Get(GuardrailRedactedCountHeader); count != "1" && !strings.HasSuffix(tc.path, ":countTokens") {
				t.Fatalf("one value was counted %q times", count)
			}
		})
	}
}

func TestGuardrailBlocksGeminiTokenCounting(t *testing.T) {
	e, u := guardedEnv(t, geminiAPI, false)
	if _, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, EnablePII: true}); err != nil {
		t.Fatal(err)
	}
	w := pinCall(e, "kb", "/v1beta/models/guarded:countTokens", `{"contents":[{"role":"user","parts":[{"text":"`+guardedEmail+`"}]}]}`, nil)
	if w.Code != http.StatusBadRequest || len(u.sent()) != 0 {
		t.Fatalf("status=%d sent=%v", w.Code, u.sent())
	}
}

// A parameter listed as both allowed and vendor-only is stored twice.
func TestGuardrailCountsADeclaredParamOnce(t *testing.T) {
	e, _ := guardedEnv(t, chatAPI, true)
	w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"guarded","messages":[{"role":"user","content":"hi"}],"shared_note":"`+guardedEmail+`"}`, nil)
	if w.Code != http.StatusOK || w.Header().Get(GuardrailRedactedCountHeader) != "1" {
		t.Fatalf("status=%d count=%q", w.Code, w.Header().Get(GuardrailRedactedCountHeader))
	}
}

// The prompt and the response schema both repeat the options and the rubric.
func TestGuardrailRedactsDecisionChoices(t *testing.T) {
	for name, fields := range map[string]string{
		"options": `"mode":"choice","options":["send to ` + guardedEmail + `","stop"]`,
		"rubric":  `"rubric":[{"name":"reaches ` + guardedEmail + `","description":"for ` + guardedEmail + `","max_score":5}]`,
	} {
		t.Run(name, func(t *testing.T) {
			e, u := guardedEnv(t, chatAPI, false)
			w := pinCall(e, "kb", "/v1/decisions", `{"model":"guarded","input":"pick one",`+fields+`}`, nil)
			sent := strings.Join(u.sent(), "\n")
			if strings.Contains(sent, guardedEmail) || !strings.Contains(sent, "TOLLARCH_SECRET") {
				t.Fatalf("status=%d %s sent=%s", w.Code, w.Body, sent)
			}
		})
	}
}

// The upstream picks the redacted option; the caller gets its own text back.
func TestGuardrailRestoresTheChosenOption(t *testing.T) {
	e, u := guardedEnv(t, chatAPI, false)
	token := regexp.MustCompile(`TOLLARCH_SECRET_\w+`)
	u.reply = func(sent string) string {
		return `{"decision":"send to <<` + token.FindString(sent) + `>>","confidence":0.9,"rationale":"ok"}`
	}
	w := pinCall(e, "kb", "/v1/decisions", `{"model":"guarded","input":"pick one","mode":"choice","options":["send to `+guardedEmail+`","stop"]}`, nil)
	var got struct{ Decision string }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.Decision != "send to "+guardedEmail {
		t.Fatalf("status=%d %s sent=%v", w.Code, w.Body, u.sent())
	}
}

// A tool call and its result are matched by an identifier. One that looks like a
// phone number must stay the same on both sides.
func TestGuardrailKeepsToolCallIDs(t *testing.T) {
	id := "call-" + guardedPhone
	for _, tc := range []struct {
		path, body string
		protocol   modelAPI
	}{
		{"/v1/responses", `{"model":"guarded","input":[{"role":"user","content":"hi"},{"type":"function_call","call_id":"` + id + `","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"` + id + `","output":"ok"}]}`, responsesAPI},
		{"/v1beta/models/guarded:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"id":"` + id + `","name":"f","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"` + id + `","name":"f","response":{"ok":true}}}]}]}`, geminiAPI},
	} {
		e, u := guardedEnv(t, tc.protocol, false)
		w := pinCall(e, "kb", tc.path, tc.body, nil)
		sent := strings.Join(u.sent(), "\n")
		if w.Code != http.StatusOK || strings.Count(sent, id) != 2 || w.Header().Get(GuardrailRedactedCountHeader) != "" {
			t.Fatalf("status=%d count=%q sent=%s", w.Code, w.Header().Get(GuardrailRedactedCountHeader), sent)
		}
	}
}

// A long key in a tool argument is a secret whatever the argument is called.
func TestGuardrailRedactsLongKeysInToolArguments(t *testing.T) {
	e, u := guardedEnv(t, messagesAPI, false)
	key := "sk-proj-" + strings.Repeat("aB3_", 40)
	w := pinCall(e, "kb", "/v1/messages", `{"model":"guarded","max_tokens":50,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"server_tool_use","id":"srv_1","name":"web_search","input":{"data":"`+key+`"}},{"type":"web_search_tool_result","tool_use_id":"srv_1","content":[]}]},{"role":"user","content":"go"}]}`, nil)
	sent := strings.Join(u.sent(), "\n")
	if strings.Contains(sent, key) || w.Code == http.StatusOK && !strings.Contains(sent, "TOLLARCH_SECRET") {
		t.Fatalf("status=%d %s sent=%s", w.Code, w.Body, sent)
	}
}
