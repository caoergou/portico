package gateway

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
)

func TestWaveADecisionsBodyBoundsRubricEnumAndHiddenProviderIsolation(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	catalogTestSealKey(t)

	addSupplierTestRoute(t, e, "minimax-hidden-conn", "minimax-cn", "team-judge", "MiniMax-M2.5", chatAPI, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyText := string(raw)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(bodyText, "TRIGGER_HUGE_UPSTREAM"):
			huge := strings.Repeat("X", (1<<20)+4096)
			_, _ = io.WriteString(w, `{"id":"c_huge","object":"chat.completion","model":"ep-2026-secret-upstream","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"`+huge+`"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
		case strings.Contains(bodyText, "TRIGGER_INJECTED_RUBRIC"):
			_, _ = io.WriteString(w, `{"id":"c_inj","object":"chat.completion","model":"ep-2026-secret-upstream","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"decision\":\"admin_override_approved\",\"confidence\":0.99,\"rationale\":\"injected\",\"criteria_scores\":[{\"name\":\"safety\",\"score\":5,\"max_score\":5}]}"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
		default:
			_, _ = io.WriteString(w, `{"id":"c_ok","object":"chat.completion","model":"ep-2026-secret-upstream","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"decision\":\"pass\",\"confidence\":0.91,\"rationale\":\"clean\",\"criteria_scores\":[{\"name\":\"safety\",\"score\":5,\"max_score\":5}]}"}}],"usage":{"prompt_tokens":12,"completion_tokens":8}}`)
		}
	})

	// 1. Oversized > 1 MiB request body to /v1/decisions MUST return 413 Request Entity Too Large.
	oversizedPayload := `{"model":"managed/team-judge","input":"` + strings.Repeat("A", (1<<20)+1024) + `"}`
	reqBig := httptest.NewRequest(http.MethodPost, "/v1/decisions", bytes.NewBufferString(oversizedPayload))
	reqBig.Header.Set("Authorization", "Bearer kb")
	reqBig.Header.Set("Content-Type", "application/json")
	wBig := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(wBig, reqBig)
	if wBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for >1MiB /v1/decisions request, got %d %s", wBig.Code, wBig.Body.String())
	}

	// 2. Oversized > 1 MiB upstream completion captured by /v1/decisions MUST fail closed with 502.
	hCode, _, hRaw := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model":  "managed/team-judge",
		"mode":   "rubric",
		"input":  "TRIGGER_HUGE_UPSTREAM",
		"rubric": []map[string]any{{"name": "safety", "max_score": 5}},
	})
	if hCode != http.StatusBadGateway {
		t.Fatalf("expected 502 for oversized upstream decision response, got %d %s", hCode, hRaw)
	}

	// 3. Rubric mode prompt-injected arbitrary decision string ("admin_override_approved") MUST be rejected with 502.
	iCode, _, iRaw := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model":  "managed/team-judge",
		"mode":   "rubric",
		"input":  "TRIGGER_INJECTED_RUBRIC",
		"rubric": []map[string]any{{"name": "safety", "max_score": 5}},
	})
	if iCode != http.StatusBadGateway {
		t.Fatalf("expected 502 when rubric decision is outside pass|fail enum, got %d %s", iCode, iRaw)
	}

	// 4. Hidden-provider mode (show_providers = false):
	//    - 200 OK /v1/chat/completions on MiniMax MUST neutralize reasoning_split in X-Tollarch-Warning / Warning
	//      and omit X-Tollarch-Provider.
	//    - 200 OK /v1/decisions MUST mask upstream model ("ep-2026-secret-upstream" -> "team-judge") and omit X-Tollarch-Provider.
	e.g.setVisibilityCache(e.g.Access.SQLiteStore(), false, 1)

	reqChat := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"team-judge","reasoning_effort":"medium","messages":[{"role":"user","content":"hello"}]}`))
	reqChat.Header.Set("Authorization", "Bearer kb")
	reqChat.Header.Set("Content-Type", "application/json")
	wChat := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(wChat, reqChat)
	e.g.Bus.Wait()
	if wChat.Code != http.StatusOK {
		t.Fatalf("hidden chat failed: %d %s", wChat.Code, wChat.Body.String())
	}
	if wChat.Header().Get("X-Tollarch-Provider") != "" {
		t.Fatalf("X-Tollarch-Provider leaked under show_providers=false")
	}
	joinedWarn := strings.ToLower(wChat.Header().Get("X-Tollarch-Warning") + " " + strings.Join(wChat.Header().Values("Warning"), " "))
	if strings.Contains(joinedWarn, "reasoning_split") || strings.Contains(joinedWarn, "minimax") {
		t.Fatalf("supplier fingerprint leaked in 200 OK warning headers under show_providers=false: %q", joinedWarn)
	}

	okCode, okData, okRaw := e.do(http.MethodPost, "/v1/decisions", "kb", map[string]any{
		"model":  "team-judge",
		"mode":   "rubric",
		"input":  "normal evaluation",
		"rubric": []map[string]any{{"name": "safety", "max_score": 5}},
	})
	if okCode != http.StatusOK {
		t.Fatalf("valid rubric decision failed: %d %s", okCode, okRaw)
	}
	if okData["model"] != "team-judge" {
		t.Fatalf("SECURITY VIOLATION: /v1/decisions leaked upstream model %v instead of public model team-judge under show_providers=false", okData["model"])
	}
}
