package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestWave2_Full16CellHTTPProtocolMatrix(t *testing.T) {
	protocols := []string{
		string(chatAPI),
		string(messagesAPI),
		string(responsesAPI),
		string(geminiAPI),
	}

	for _, clientProto := range protocols {
		for _, upstreamProto := range protocols {
			for _, stream := range []bool{false, true} {
				modeName := "json"
				if stream {
					modeName = "sse"
				}
				cellName := fmt.Sprintf("%s_to_%s_%s", clientProto, upstreamProto, modeName)
				t.Run(cellName, func(t *testing.T) {
					e := setup(t)
					if clientProto != upstreamProto && !clientTranslates(modelAPI(clientProto), upstreamProto) {
						t.Fatalf("clientTranslates(%s, %s) = false, want true", clientProto, upstreamProto)
					}

					var hits atomic.Int32
					upstreamSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						hits.Add(1)
						var reqBody map[string]any
						if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
							t.Errorf("decode upstream body: %v", err)
							http.Error(w, "bad json", http.StatusBadRequest)
							return
						}
						writeWave2MockUpstream(w, r.URL.Path, upstreamProto, reqBody, "cell-ok-"+cellName)
					}))
					defer upstreamSrv.Close()

					baseURL := upstreamSrv.URL
					if upstreamProto == string(chatAPI) || upstreamProto == string(responsesAPI) {
						baseURL += "/v1"
					}
					ch := Channel{
						ID:            "dep-16cell",
						Name:          "16-Cell Upstream",
						Protocol:      upstreamProto,
						BaseURL:       baseURL,
						PublicModel:   "matrix-model",
						UpstreamModel: "up-model-1",
						Enabled:       true,
					}
					if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
						t.Fatalf("create channel: %d %s", code, raw)
					}

					path, payload, hdrs := buildWave2ClientRequest(clientProto, "matrix-model", "say hello", stream)
					req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
					req.Header.Set("Content-Type", "application/json")
					for k, v := range hdrs {
						req.Header.Set(k, v)
					}
					rec := httptest.NewRecorder()
					e.requestHandler().ServeHTTP(rec, req)
					e.g.Bus.Wait()

					if rec.Code != http.StatusOK || hits.Load() != 1 {
						t.Fatalf("cell %s failed: status=%d hits=%d body=%s", cellName, rec.Code, hits.Load(), rec.Body.String())
					}
					if !strings.Contains(rec.Body.String(), "cell-ok-"+cellName) {
						t.Fatalf("cell %s missing translated reply text in body: %s", cellName, rec.Body.String())
					}
				})
			}
		}
	}
}

func writeWave2MockUpstream(w http.ResponseWriter, path, upstreamProto string, reqBody map[string]any, replyText string) {
	isStream, _ := reqBody["stream"].(bool)
	if upstreamProto == string(geminiAPI) {
		isStream = strings.Contains(path, ":streamGenerateContent")
	}

	switch upstreamProto {
	case string(chatAPI):
		if !isStream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"chatcmpl-w2","object":"chat.completion","model":"up-model-1","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}],"usage":{"prompt_tokens":12,"completion_tokens":8,"total_tokens":20}}`, replyText)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-w2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", replyText)
		fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-w2\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprintf(w, "data: {\"id\":\"chatcmpl-w2\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":8,\"total_tokens\":20}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")

	case string(messagesAPI):
		if !isStream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"msg_w2","type":"message","role":"assistant","model":"up-model-1","content":[{"type":"text","text":%q}],"stop_reason":"end_turn","usage":{"input_tokens":12,"output_tokens":8}}`, replyText)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_w2\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[],\"usage\":{\"input_tokens\":12,\"output_tokens\":0}}}\n\n")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":%q}}\n\n", replyText)
		fmt.Fprint(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
		fmt.Fprint(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":8}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")

	case string(responsesAPI):
		if !isStream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"id":"resp_w2","object":"response","status":"completed","model":"up-model-1","output":[{"type":"message","id":"msg_1","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q}]}],"usage":{"input_tokens":12,"output_tokens":8,"total_tokens":20}}`, replyText)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_w2\",\"status\":\"in_progress\"}}\n\n")
		fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[]}}\n\n")
		fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"item_id\":\"msg_1\",\"output_index\":0,\"content_index\":0,\"delta\":%q}\n\n", replyText)
		fmt.Fprintf(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"output_index\":0,\"item\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}}\n\n", replyText)
		fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_w2\",\"status\":\"completed\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":%q}]}],\"usage\":{\"input_tokens\":12,\"output_tokens\":8,\"total_tokens\":20}}}\n\n", replyText)

	case string(geminiAPI):
		chunk := fmt.Sprintf(`{"candidates":[{"content":{"role":"model","parts":[{"text":%q}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":8,"totalTokenCount":20}}`, replyText)
		if !isStream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, chunk)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", chunk)
	}
}

func buildWave2ClientRequest(clientProto, modelID, prompt string, stream bool) (path, body string, headers map[string]string) {
	switch clientProto {
	case string(chatAPI):
		extra := ""
		if stream {
			extra = `,"stream_options":{"include_usage":true}`
		}
		return "/v1/chat/completions",
			fmt.Sprintf(`{"model":%q,"max_tokens":64,"stream":%t%s,"messages":[{"role":"user","content":%q}]}`, modelID, stream, extra, prompt),
			map[string]string{"Authorization": "Bearer kb"}
	case string(messagesAPI):
		return "/v1/messages",
			fmt.Sprintf(`{"model":%q,"max_tokens":64,"stream":%t,"messages":[{"role":"user","content":%q}]}`, modelID, stream, prompt),
			map[string]string{"x-api-key": "kb", "anthropic-version": "2023-06-01"}
	case string(responsesAPI):
		return "/v1/responses",
			fmt.Sprintf(`{"model":%q,"max_output_tokens":64,"store":false,"stream":%t,"input":%q}`, modelID, stream, prompt),
			map[string]string{"Authorization": "Bearer kb"}
	default:
		action := ":generateContent"
		if stream {
			action = ":streamGenerateContent?alt=sse"
		}
		return "/v1beta/models/" + modelID + action,
			fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}],"generationConfig":{"maxOutputTokens":64}}`, prompt),
			map[string]string{"x-goog-api-key": "kb"}
	}
}

func TestWave2_CompatWarningsAndForeignReasoningFailoverStripHTTP(t *testing.T) {
	t.Cleanup(model.ResetReasoningEnvelopeKey)
	if err := model.SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x5c}, 32)); err != nil {
		t.Fatal(err)
	}
	e := setup(t)

	var seenBedrockBody map[string]any
	bedrockAnthropic := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&seenBedrockBody)
		writeWave2MockUpstream(w, r.URL.Path, string(messagesAPI), map[string]any{}, "thinking-ok")
	}))
	defer bedrockAnthropic.Close()

	var seenOpenAIBody map[string]any
	openaiRespSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&seenOpenAIBody)
		writeWave2MockUpstream(w, r.URL.Path, string(responsesAPI), map[string]any{}, "switched-ok")
	}))
	defer openaiRespSrv.Close()

	chAnth := Channel{
		ID:            "bedrock-claude",
		Name:          "Bedrock Claude",
		Protocol:      string(messagesAPI),
		BaseURL:       bedrockAnthropic.URL,
		PublicModel:   "claude-think",
		UpstreamModel: "claude-sonnet-4-5",
		Enabled:       true,
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", chAnth); code != http.StatusCreated {
		t.Fatalf("create bedrock channel: %d %s", code, raw)
	}
	setRouteProvider(t, e, "bedrock-claude", "aws-bedrock")

	chResp := Channel{
		ID:            "oai-gpt5",
		Name:          "OpenAI GPT-5",
		Protocol:      string(responsesAPI),
		BaseURL:       openaiRespSrv.URL + "/v1",
		PublicModel:   "gpt-5-resp",
		UpstreamModel: "gpt-5",
		Enabled:       true,
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", chResp); code != http.StatusCreated {
		t.Fatalf("create responses channel: %d %s", code, raw)
	}

	// 1. Anthropic thinking + conflicting temperature=0.5 + Bedrock cache_control.ttl -> auto-stripped with X-Tollarch-Compat-Warnings.
	msgPayload := `{
		"model":"claude-think",
		"max_tokens":2048,
		"temperature":0.5,
		"top_p":0.9,
		"thinking":{"type":"enabled","budget_tokens":1024},
		"messages":[{"role":"user","content":[{"type":"text","text":"hello","cache_control":{"type":"ephemeral","ttl":"1h"}}]}]
	}`
	req1 := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(msgPayload))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("x-api-key", "kb")
	req1.Header.Set("anthropic-version", "2023-06-01")
	w1 := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w1, req1)
	e.g.Bus.Wait()

	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200 on parameter-negotiated Messages call, got %d: %s", w1.Code, w1.Body.String())
	}
	warns1 := w1.Header().Get("X-Tollarch-Compat-Warnings")
	if !strings.Contains(warns1, model.WarnAutoStrippedSamplingParamsForThinking) || !strings.Contains(warns1, model.WarnStrippedUnsupportedCacheTTL) {
		t.Fatalf("expected thinking + bedrock cache_ttl warnings in header, got %q", warns1)
	}
	if _, hasTemp := seenBedrockBody["temperature"]; hasTemp {
		t.Fatalf("expected conflicting temperature stripped before upstream egress: %#v", seenBedrockBody)
	}

	// 2. Portable tollarch:rs1 reasoning envelope sealed for claude-sonnet-4-5 sent to gpt-5 WITHOUT session pin -> strips foreign encrypted_content, preserves summary, emits warning!
	foreignEnv, err := model.SealReasoningEnvelope(model.ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-sonnet-4-5",
		Kind:           model.ReasoningKindAnthropicThinking,
		Thinking:       "prior turn reasoning",
		RawData:        "sig_claude_secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	respTurn2 := map[string]any{
		"model":             "gpt-5-resp",
		"max_output_tokens": 128,
		"store":             false,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "step 1"},
			model.EmbedReasoningInResponses("rs_prev", "Readable summary kept across switch", foreignEnv),
			map[string]any{"type": "message", "role": "user", "content": "step 2"},
		},
	}
	b2, _ := json.Marshal(respTurn2)
	req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(b2))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer kb")
	w2 := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w2, req2)
	e.g.Bus.Wait()

	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 on mid-chat model switch with tollarch:rs1 envelope, got %d: %s", w2.Code, w2.Body.String())
	}
	warns2 := w2.Header().Get("X-Tollarch-Compat-Warnings")
	if !strings.Contains(warns2, model.WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected %s in X-Tollarch-Compat-Warnings, got %q", model.WarnStrippedForeignReasoningEnvelope, warns2)
	}
	rawSeen, _ := json.Marshal(seenOpenAIBody)
	if strings.Contains(string(rawSeen), "tollarch:rs1.") || strings.Contains(string(rawSeen), "sig_claude_secret") {
		t.Fatalf("foreign encrypted reasoning leaked to gpt-5 upstream: %s", rawSeen)
	}
	if !strings.Contains(string(rawSeen), "Readable summary kept across switch") {
		t.Fatalf("expected safe reasoning summary preserved across model switch: %s", rawSeen)
	}
}

func TestWave2_ScopedAPIKeysAndGroupSharedBudgetPoolsHTTP(t *testing.T) {
	e := limitsFixture(t)

	var allowedHits, forbiddenHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Model == "up-forbidden" {
			forbiddenHits.Add(1)
		} else {
			allowedHits.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer upstream.Close()

	inRate, outRate := int64(8_000_000), int64(10_000_000) // 10 in * $8/1M + 10 out * $10/1M = 180 microdollars settled; max_tokens=10 bound ~ < 1500 microdollars
	for _, spec := range []struct {
		id, pub, up string
	}{
		{"dep-allowed", "allowed-pro", "up-allowed"},
		{"dep-forbidden", "forbidden-pro", "up-forbidden"},
	} {
		ch := Channel{
			ID: spec.id, Name: spec.id, Protocol: string(chatAPI), BaseURL: upstream.URL + "/v1",
			PublicModel: spec.pub, UpstreamModel: spec.up, Enabled: true,
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate},
		}
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
			t.Fatalf("create channel %s: %d %s", spec.id, code, raw)
		}
		// Grant both eng and design groups access so carol can also test shared pools.
		limitsRequest(t, e, "PUT", "/admin/api/model-access/"+spec.pub, "alice", "", `{"groups":["eng","design"],"revision":0}`, http.StatusOK)
	}

	// Configure slot tollarch/coding -> allowed-pro so we also verify slot-scoped keys.
	limitsRequest(t, e, "PUT", "/admin/api/slots", "alice", "", `{"name":"tollarch/coding","primary_model":"allowed-pro","revision":0}`, http.StatusOK)

	// 1. Issue a Scoped API Key via POST /portal/api/keys for bob.
	exp := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	createKeyBody := fmt.Sprintf(`{
		"name":"ci-scoped-key",
		"expires_at":%q,
		"allowed_models":["tollarch/coding","allowed-*"],
		"sub_budget_micros":1500,
		"ip_allowlist_cidr":"203.0.113.0/24"
	}`, exp)
	keyResp := limitsResponse(e, "POST", "/portal/api/keys", "bob", "", createKeyBody)
	if keyResp.Code != http.StatusCreated {
		t.Fatalf("POST /portal/api/keys = %d: %s", keyResp.Code, keyResp.Body.String())
	}
	var issued struct {
		Key  string `json:"key"`
		Meta struct {
			ID              string   `json:"id"`
			AllowedModels   []string `json:"allowed_models"`
			SubBudgetMicros *int64   `json:"sub_budget_micros"`
			IPAllowlistCIDR string   `json:"ip_allowlist_cidr"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(keyResp.Body.Bytes(), &issued); err != nil || issued.Key == "" {
		t.Fatalf("decode scoped key response: %v (%s)", err, keyResp.Body.String())
	}
	if issued.Meta.SubBudgetMicros == nil || *issued.Meta.SubBudgetMicros != 1500 || issued.Meta.IPAllowlistCIDR != "203.0.113.0/24" {
		t.Fatalf("unexpected scoped key metadata: %+v", issued.Meta)
	}

	callWithKeyAndIP := func(apiKey, remoteAddr, targetModel string, maxTokens int) *httptest.ResponseRecorder {
		payload := fmt.Sprintf(`{"model":%q,"max_tokens":%d,"messages":[{"role":"user","content":"hi"}]}`, targetModel, maxTokens)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		req.RemoteAddr = remoteAddr
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		return w
	}

	// 1a. Disallowed IP -> 401 Unauthorized, zero egress.
	if w := callWithKeyAndIP(issued.Key, "198.51.100.77:4321", "allowed-pro", 10); w.Code != http.StatusUnauthorized || allowedHits.Load() != 0 {
		t.Fatalf("expected 401 from disallowed IP, got %d hits=%d body=%s", w.Code, allowedHits.Load(), w.Body.String())
	}

	// 1b. Allowed IP but model outside allowed_models -> 403 Forbidden, zero egress.
	if w := callWithKeyAndIP(issued.Key, "203.0.113.10:4321", "forbidden-pro", 10); w.Code != http.StatusForbidden || forbiddenHits.Load() != 0 {
		t.Fatalf("expected 403 for model outside key scope, got %d hits=%d body=%s", w.Code, forbiddenHits.Load(), w.Body.String())
	}

	// 1c. Allowed IP + slot tollarch/coding within sub_budget_micros (bound ~850 <= 1500, settles 180) -> 200 OK!
	if w := callWithKeyAndIP(issued.Key, "203.0.113.10:4321", "tollarch/coding", 10); w.Code != http.StatusOK || allowedHits.Load() != 1 {
		t.Fatalf("expected 200 for slot in key scope, got %d hits=%d body=%s", w.Code, allowedHits.Load(), w.Body.String())
	}

	// 1d. Request whose bound (max_tokens=200 -> 200*$10/1M = 2000 + input > remaining 1320) exceeds sub_budget_micros -> 402 Payment Required, zero new egress!
	if w := callWithKeyAndIP(issued.Key, "203.0.113.10:4321", "allowed-pro", 200); w.Code != http.StatusPaymentRequired || allowedHits.Load() != 1 {
		t.Fatalf("expected 402 when scoped key sub-budget exceeded, got %d hits=%d body=%s", w.Code, allowedHits.Load(), w.Body.String())
	}

	// 2. Group Shared Pool (/admin/api/budget-pools/eng & /admin/api/groups/eng/members).
	// Put both bob and carol into group "eng" via batch membership API, and cap "eng" shared daily pool at 1500 microdollars.
	limitsRequest(t, e, "PUT", "/admin/api/groups/eng/members", "alice", "", `{"members":["bob","carol"]}`, http.StatusOK)
	//Note: bob already spent 180 microdollars today above! Set shared_pool_daily_micros = 1200 so bob (180) + carol's first small call (bound ~850, settles 180 -> total 360) succeeds, then a larger call (max_tokens=150 -> bound > 840 remaining) is blocked with 402!
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{
		"name":"Engineering Shared Pool",
		"shared_pool_enabled":true,
		"shared_pool_daily_micros":1200,
		"shared_pool_monthly_micros":50000
	}`, http.StatusOK)

	listW := limitsRequest(t, e, "GET", "/admin/api/budget-pools", "alice", "", "", http.StatusOK)
	var listPayload struct {
		Pools []access.GroupSharedPool `json:"pools"`
	}
	if err := json.Unmarshal(listW.Body.Bytes(), &listPayload); err != nil || len(listPayload.Pools) != 1 || listPayload.Pools[0].GroupID != "eng" || listPayload.Pools[0].SharedPoolDailyMicros != 1200 {
		t.Fatalf("GET /admin/api/budget-pools mismatch: err=%v body=%s", err, listW.Body.String())
	}
	getPoolW := limitsRequest(t, e, "GET", "/admin/api/budget-pools/eng", "alice", "", "", http.StatusOK)
	if !strings.Contains(getPoolW.Body.String(), `"Engineering Shared Pool"`) {
		t.Fatalf("GET /admin/api/budget-pools/eng mismatch: %s", getPoolW.Body.String())
	}

	// Carol (using her unscoped key kc, now in group "eng") makes a small call -> 200 OK (180 + ~850 <= 1200; settles at 180 + 180 = 360).
	if w := callWithKeyAndIP("kc", "198.51.100.1:9000", "allowed-pro", 10); w.Code != http.StatusOK || allowedHits.Load() != 2 {
		t.Fatalf("expected carol's small call within eng shared pool to succeed, got %d hits=%d body=%s", w.Code, allowedHits.Load(), w.Body.String())
	}

	// Carol's next call with max_tokens=120 (bound > 1200 - 360 = 840 remaining in eng shared pool) -> 402 Payment Required, zero new egress!
	if w := callWithKeyAndIP("kc", "198.51.100.1:9000", "allowed-pro", 120); w.Code != http.StatusPaymentRequired || allowedHits.Load() != 2 {
		t.Fatalf("expected 402 when group shared pool ceiling exceeded across members, got %d hits=%d body=%s", w.Code, allowedHits.Load(), w.Body.String())
	}
}
