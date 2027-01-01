package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
)

func TestWireConstraintsPreEgressStrippingAndAuditTraceForensics(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	catalogTestSealKey(t)

	var mu sync.Mutex
	var gotBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBody = nil
		_ = json.Unmarshal(raw, &gotBody)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"chat_wc","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":5}}`)
	}))
	defer upstream.Close()

	code, _, raw := e.do(http.MethodPost, "/admin/api/connections", "ka", map[string]any{
		"id":       "wc-openai",
		"name":     "OpenAI Wire Hygiene",
		"base_url": upstream.URL + "/v1",
		"provider": "custom-openai",
		"proxy":    "direct",
		"api_key":  "sk-wc-test-secret",
		"deployments": []map[string]any{
			{
				"id":             "dep-o3",
				"name":           "o3",
				"protocol":       "openai-chat",
				"public_model":   "o3",
				"upstream_model": "o3",
				"enabled":        false,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("create connection: %d %s", code, raw)
	}
	if uCode, _, uRaw := e.do(http.MethodPut, "/admin/api/connections/wc-openai", "ka", map[string]any{
		"id": "wc-openai", "name": "OpenAI Wire Hygiene", "base_url": upstream.URL + "/v1", "provider": "custom-openai", "proxy": "direct", "revision": 1,
		"deployments": []map[string]any{{"id": "dep-o3", "name": "o3", "protocol": "openai-chat", "public_model": "o3", "upstream_model": "o3", "enabled": true, "revision": 1}},
	}); uCode != http.StatusOK {
		t.Fatalf("enable deployment: %d %s", uCode, uRaw)
	}

	reqBody := `{"model":"o3","temperature":0.6,"top_p":0.85,"messages":[{"role":"user","content":"solve"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, req)
	e.g.Bus.Wait()

	if w.Code != http.StatusOK {
		t.Fatalf("chat completion failed: %d %s", w.Code, w.Body.String())
	}
	mu.Lock()
	_, hasTemp := gotBody["temperature"]
	_, hasTopP := gotBody["top_p"]
	mu.Unlock()
	if hasTemp || hasTopP {
		t.Fatalf("expected temperature and top_p stripped by WireConstraints before egress, got: %+v", gotBody)
	}

	compatHdr := w.Header().Get("X-Tollarch-Compat-Warnings")
	if !strings.Contains(compatHdr, "auto_stripped_disabled_param:temperature") || !strings.Contains(compatHdr, "auto_stripped_disabled_param:top_p") {
		t.Fatalf("expected X-Tollarch-Compat-Warnings header, got %q", compatHdr)
	}

	reqID := w.Header().Get("X-Tollarch-Request-Id")
	aCode, auditData, aRaw := e.do(http.MethodGet, "/admin/api/audit?request_id="+reqID, "ka", nil)
	if aCode != http.StatusOK {
		t.Fatalf("audit lookup failed: %d %s", aCode, aRaw)
	}
	rows, _ := auditData["rows"].([]any)
	if len(rows) != 1 {
		t.Fatalf("expected 1 audit row, got %s", aRaw)
	}
	rowMap, _ := rows[0].(map[string]any)
	cwList, _ := rowMap["compat_warnings"].([]any)
	if len(cwList) < 2 {
		t.Fatalf("expected compat_warnings projected on /admin/api/audit row for /traces forensics, got %s", aRaw)
	}
}

func TestDecisionsEndpointBooleanChoiceRubricAndProxyRole(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	catalogTestSealKey(t)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		text := string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(text, "request_changes"):
			_, _ = io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"decision\":\"approve\",\"confidence\":0.92,\"rationale\":\"All tests green\"}"}}],"usage":{"prompt_tokens":100,"completion_tokens":20}}`)
		case strings.Contains(text, "correctness"):
			_, _ = io.WriteString(w, "{\"id\":\"c2\",\"object\":\"chat.completion\",\"model\":\"gpt-5.4\",\"choices\":[{\"index\":0,\"finish_reason\":\"stop\",\"message\":{\"role\":\"assistant\",\"content\":\"\\u0060\\u0060\\u0060json\\n{\\\"decision\\\":\\\"pass\\\",\\\"confidence\\\":0.88,\\\"rationale\\\":\\\"Clean deep module\\\",\\\"criteria_scores\\\":[{\\\"name\\\":\\\"correctness\\\",\\\"score\\\":5,\\\"max_score\\\":5,\\\"rationale\\\":\\\"Verified\\\"},{\\\"name\\\":\\\"maintainability\\\",\\\"score\\\":4.5,\\\"max_score\\\":5,\\\"rationale\\\":\\\"Declarative\\\"}]}\\n\\u0060\\u0060\\u0060\"}}],\"usage\":{\"prompt_tokens\":200,\"completion_tokens\":50}}")
		default:
			_, _ = io.WriteString(w, `{"id":"c3","object":"chat.completion","model":"gpt-5.4","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"decision\":true,\"confidence\":0.95,\"rationale\":\"Safe to deploy\"}"}}],"usage":{"prompt_tokens":80,"completion_tokens":15}}`)
		}
	}))
	defer upstream.Close()

	factor := int64(8000) // 0.80x discount
	code, _, raw := e.do(http.MethodPost, "/admin/api/connections", "ka", map[string]any{
		"id":              "dec-conn",
		"name":            "Decision Provider",
		"base_url":        upstream.URL + "/v1",
		"provider":        "custom-dec",
		"proxy":           "direct",
		"api_key":         "sk-dec-secret",
		"billing_mode":    "paygo",
		"cost_factor_bps": factor,
		"deployments": []map[string]any{
			{
				"id":             "dep-dec",
				"name":           "GPT-5.4 Decision",
				"protocol":       "openai-chat",
				"public_model":   "gpt-5.4",
				"upstream_model": "gpt-5.4",
				"enabled":        false,
				"rate_card": map[string]any{
					"currency":                   "USD",
					"input_microdollars_per_1m":  2_000_000,
					"output_microdollars_per_1m": 8_000_000,
				},
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("create decision connection: %d %s", code, raw)
	}
	if uCode, _, uRaw := e.do(http.MethodPut, "/admin/api/connections/dec-conn", "ka", map[string]any{
		"id": "dec-conn", "name": "Decision Provider", "base_url": upstream.URL + "/v1", "provider": "custom-dec", "proxy": "direct", "revision": 1,
		"billing_mode": "paygo", "cost_factor_bps": factor,
		"deployments": []map[string]any{{
			"id": "dep-dec", "name": "GPT-5.4 Decision", "protocol": "openai-chat", "public_model": "gpt-5.4", "upstream_model": "gpt-5.4", "enabled": true, "revision": 1,
			"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": 2_000_000, "output_microdollars_per_1m": 8_000_000},
		}},
	}); uCode != http.StatusOK {
		t.Fatalf("enable decision deployment: %d %s", uCode, uRaw)
	}

	// 1. Boolean decision
	bCode, bData, bRaw := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model": "gpt-5.4",
		"input": "Is canary error rate below 0.1%?",
	})
	if bCode != http.StatusOK || bData["object"] != "decision" || bData["mode"] != "boolean" || bData["decision"] != true {
		t.Fatalf("boolean decision failed: %d %s", bCode, bRaw)
	}

	// 2. Choice decision
	cCode, cData, cRaw := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model":   "gpt-5.4",
		"mode":    "choice",
		"input":   "Review PR #392",
		"options": []string{"approve", "request_changes", "comment"},
	})
	if cCode != http.StatusOK || cData["decision"] != "approve" {
		t.Fatalf("choice decision failed: %d %s", cCode, cRaw)
	}

	// 3. Rubric decision (also works when Gateway runs in --role=proxy data-plane mode!)
	e.g.SetRole(RoleProxy)
	defer e.g.SetRole(RoleAll)
	rCode, rData, rRaw := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model": "gpt-5.4",
		"input": "Evaluate OCP compliance",
		"rubric": []map[string]any{
			{"name": "correctness", "max_score": 5},
			{"name": "maintainability", "max_score": 5},
		},
	})
	if rCode != http.StatusOK || rData["mode"] != "rubric" || rData["decision"] != "pass" || rData["total_score"] != 9.5 {
		t.Fatalf("rubric decision in RoleProxy failed: %d %s", rCode, rRaw)
	}
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5)
	if len(rows) < 3 {
		t.Fatalf("expected all 3 /v1/decisions calls metered in ledger, got %d", len(rows))
	}
}

func TestProviderModelsCanonicalRelayJoinCodingPlanFallbackAndCatalogProxySync(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	catalogTestSealKey(t)

	// 1. Custom New-API relay with pasted /v1/chat/completions URL + mangled slug + /api/pricing
	relaySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"[特价]Pro/claude-sonnet-5-5:thinking","supported_endpoint_types":["openai"]}]}`)
		case "/api/pricing":
			_, _ = io.WriteString(w, `{"data":[{"model_name":"[特价]Pro/claude-sonnet-5-5:thinking","quota_type":0,"model_ratio":1.2,"completion_ratio":5.0}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer relaySrv.Close()

	pCode, pData, pRaw := e.do(http.MethodPost, "/admin/api/provider-models/custom", "ka", map[string]any{
		"proxy":    "direct",
		"api_key":  "sk-relay-probe",
		"base_url": relaySrv.URL + "/v1/chat/completions",
	})
	if pCode != http.StatusOK {
		t.Fatalf("custom relay discovery with pasted /chat/completions failed: %d %s", pCode, pRaw)
	}
	cards, _ := pData["model_cards"].([]any)
	if len(cards) != 1 {
		t.Fatalf("expected 1 enriched relay card, got %s", pRaw)
	}
	card0, _ := cards[0].(map[string]any)
	if card0["description_zh"] == "" || card0["reasoning"] != true {
		t.Fatalf("expected canonical Claude Sonnet 5.5 intelligence on mangled relay model, got %s", pRaw)
	}
	sug, _ := card0["suggested_rate_card"].(map[string]any)
	if sug == nil || sug["source"] != "newapi_pricing" || sug["input_microdollars_per_1m"] != float64(2_400_000) {
		t.Fatalf("expected suggested_rate_card from New-API /api/pricing, got %s", pRaw)
	}

	// 2. Official Volcengine Coding Plan catalog fallback when /models is undocumented
	vCode, vData, vRaw := e.do(http.MethodPost, "/admin/api/provider-models/volcengine", "ka", map[string]any{
		"proxy":    "direct",
		"api_key":  "volc-coding-key",
		"base_url": "https://ark.cn-beijing.volces.com/api/coding/v3",
	})
	if vCode != http.StatusOK {
		t.Fatalf("volcengine Coding Plan fallback failed: %d %s", vCode, vRaw)
	}
	vModels, _ := vData["models"].([]any)
	if len(vModels) == 0 {
		t.Fatalf("expected volcengine-coding-plan models from embedded catalog, got %s", vRaw)
	}

	// 3. GET /admin/api/catalog & POST /admin/api/catalog/sync
	catSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"openai":{"name":"OpenAI","api":"https://api.openai.com/v1","models":{"gpt-5.4":{"name":"GPT-5.4","reasoning":true,"cost":{"input":2.5,"output":10},"limit":{"context":400000,"output":128000}}}}}`)
	}))
	defer catSrv.Close()

	stCode, stData, stRaw := e.do(http.MethodGet, "/admin/api/catalog", "ka", nil)
	if stCode != http.StatusOK || stData["proxy"] != "system" {
		t.Fatalf("GET /admin/api/catalog failed: %d %s", stCode, stRaw)
	}
	syncCode, syncData, syncRaw := e.do(http.MethodPost, "/admin/api/catalog/sync", "ka", map[string]any{
		"proxy": "direct",
		"url":   catSrv.URL + "/api.json",
	})
	if syncCode != http.StatusOK || syncData["proxy"] != "direct" || syncData["embedded"] != false {
		t.Fatalf("POST /admin/api/catalog/sync failed: %d %s", syncCode, syncRaw)
	}
}

func TestDecisionsNativeCanonicalIRAcrossAnthropicAndFailoverToResponses(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	catalogTestSealKey(t)

	failAnthropic := false
	anthropicUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		if failAnthropic {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"rate limited"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_dec_claude","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"{\"decision\":\"approve\",\"confidence\":0.97,\"rationale\":\"Direct Canonical IR on Anthropic\"}"}],"stop_reason":"end_turn","usage":{"input_tokens":31,"output_tokens":14}}`)
	}))
	defer anthropicUpstream.Close()

	responsesUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_dec_backup","object":"response","status":"completed","model":"gpt-5.4","output":[{"type":"message","id":"msg_0","role":"assistant","content":[{"type":"output_text","text":"{\"decision\":\"request_changes\",\"confidence\":0.88,\"rationale\":\"Failover to OpenAI Responses via Canonical IR\"}"}]}],"usage":{"input_tokens":28,"output_tokens":16}}`)
	}))
	defer responsesUpstream.Close()

	// Configure Anthropic primary (priority 10) and OpenAI Responses backup (priority 5) under one public model.
	for _, cfg := range []struct {
		connID, name, base, proto, depID, upModel string
		prio                                      int
	}{
		{"conn-claude-dec", "Anthropic Judge", anthropicUpstream.URL, "anthropic", "dep-claude-dec", "claude-sonnet-4-6", 10},
		{"conn-resp-dec", "Responses Judge", responsesUpstream.URL + "/v1", "openai-responses", "dep-resp-dec", "gpt-5.4", 5},
	} {
		cCode, _, cRaw := e.do(http.MethodPost, "/admin/api/connections", "ka", map[string]any{
			"id": cfg.connID, "name": cfg.name, "base_url": cfg.base, "provider": cfg.connID, "proxy": "direct", "api_key": "sk-test-judge",
			"default_groups": []string{"eng"},
			"deployments": []map[string]any{{
				"id": cfg.depID, "name": cfg.name, "protocol": cfg.proto, "public_model": "universal-judge", "upstream_model": cfg.upModel, "enabled": false, "priority": cfg.prio,
				"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": 3_000_000, "output_microdollars_per_1m": 15_000_000},
			}},
		})
		if cCode != http.StatusCreated {
			t.Fatalf("create %s: %d %s", cfg.connID, cCode, cRaw)
		}
		uCode, _, uRaw := e.do(http.MethodPut, "/admin/api/connections/"+cfg.connID, "ka", map[string]any{
			"id": cfg.connID, "name": cfg.name, "base_url": cfg.base, "provider": cfg.connID, "proxy": "direct", "revision": 1,
			"default_groups": []string{"eng"},
			"deployments": []map[string]any{{
				"id": cfg.depID, "name": cfg.name, "protocol": cfg.proto, "public_model": "universal-judge", "upstream_model": cfg.upModel, "enabled": true, "priority": cfg.prio, "revision": 1,
				"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": 3_000_000, "output_microdollars_per_1m": 15_000_000},
			}},
		})
		if uCode != http.StatusOK {
			t.Fatalf("enable %s: %d %s", cfg.connID, uCode, uRaw)
		}
		if aCode, _, aRaw := e.do(http.MethodPut, "/admin/api/model-access/universal-judge", "ka", map[string]any{
			"revision": 0, "groups": []string{"eng"},
		}); aCode != http.StatusOK && aCode != http.StatusConflict {
			t.Fatalf("grant access: %d %s", aCode, aRaw)
		}
	}

	// 1. Primary Anthropic Messages route answers POST /v1/decisions directly without Chat response_format rejection.
	code1, data1, raw1 := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model":   "universal-judge",
		"mode":    "choice",
		"input":   "Audit Canonical IR PR",
		"options": []string{"approve", "request_changes"},
	})
	if code1 != http.StatusOK || data1["decision"] != "approve" {
		t.Fatalf("Anthropic primary /v1/decisions failed: %d %s", code1, raw1)
	}

	// 2. Primary Anthropic returns 429 -> seamless failover on CanonicalRequest to OpenAI Responses backup!
	failAnthropic = true
	code2, data2, raw2 := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model":   "universal-judge",
		"mode":    "choice",
		"input":   "Audit Canonical IR failover",
		"options": []string{"approve", "request_changes"},
	})
	if code2 != http.StatusOK || data2["decision"] != "request_changes" {
		t.Fatalf("Anthropic -> Responses failover /v1/decisions failed: %d %s", code2, raw2)
	}
}
