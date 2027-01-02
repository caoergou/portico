package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/seal"
)

var placeholderExtractRe = regexp.MustCompile(`<<TOLLARCH_SECRET_[A-Z0-9_]+_[0-9a-f]{8,16}>>`)

func TestGuardrailDefaultRedactRestoreAllProtocolsAndSSE(t *testing.T) {
	e := setup(t)
	dbPath := attachTempSQLiteStore(t, e, true)
	dir := filepath.Dir(dbPath)
	statsSession(t, e)

	// Verify default policy out of the box is redact_restore + secrets enabled.
	pol, rev := e.g.GuardrailPolicy()
	if pol.Action != guardrails.ActionRedactRestore || !pol.EnableSecrets || rev != 0 {
		t.Fatalf("default policy = %+v rev=%d", pol, rev)
	}

	var logBuf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(prevLogger)

	rawGitHub := "ghp_" + strings.Repeat("Z", 36)
	rawAWS := "AKIA" + strings.Repeat("W", 16)

	e.g.Bus.On(hooks.MeterRecord, "test/zero-plaintext-audit", 1, func(_ context.Context, p any) (any, error) {
		c := p.(*Call)
		blob, _ := json.Marshal(c)
		if bytes.Contains(blob, []byte(rawGitHub)) || bytes.Contains(blob, []byte(rawAWS)) {
			t.Errorf("MeterRecord leaked plaintext secret: %s", blob)
		}
		return nil, nil
	})

	var mu sync.Mutex
	var seenUpstreams []string

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawReq, _ := io.ReadAll(r.Body)
		reqStr := string(rawReq)
		if strings.Contains(reqStr, rawGitHub) || strings.Contains(reqStr, rawAWS) {
			t.Errorf("upstream %s received raw secret: %s", r.URL.Path, reqStr)
		}
		var decoded any
		_ = json.Unmarshal(rawReq, &decoded)
		normBytes, _ := model.CanonicalMarshal(decoded)
		phs := placeholderExtractRe.FindAllString(string(rawReq)+" "+string(normBytes), -1)
		if len(phs) == 0 {
			t.Errorf("upstream %s did not receive <<TOLLARCH_SECRET_...>> placeholder in: %s", r.URL.Path, reqStr)
			http.Error(w, "missing placeholder", 500)
			return
		}
		ph1 := phs[0]
		ph2 := ph1
		if len(phs) > 1 {
			ph2 = phs[1]
		}
		mu.Lock()
		seenUpstreams = append(seenUpstreams, ph1)
		mu.Unlock()

		isStream := strings.Contains(r.URL.RawQuery, "alt=sse") || strings.Contains(reqStr, `"stream":true`) || strings.Contains(reqStr, `"stream": true`)
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				// Split placeholder across SSE chunks AND test nested JSON tool-call arguments + \u003c escaping!
				half := len(ph1) / 2
				escapedPh2 := strings.ReplaceAll(strings.ReplaceAll(ph2, "<", `\u003c`), ">", `\u003e`)
				fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"Echo %s\"}}]}\n\n", ph1[:half])
				w.(http.Flusher).Flush()
				fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"up-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"%s\",\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"type\":\"function\",\"function\":{\"name\":\"deploy\",\"arguments\":\"{\\\"aws\\\":\\\"%s\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":8}}\n\ndata: [DONE]\n\n", ph1[half:], escapedPh2)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			escapedPh2 := strings.ReplaceAll(strings.ReplaceAll(ph2, "<", `\u003c`), ">", `\u003e`)
			fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","model":"up-chat","choices":[{"index":0,"message":{"role":"assistant","content":"Token: %s","tool_calls":[{"id":"tc1","type":"function","function":{"name":"deploy","arguments":"{\"aws\":\"%s\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":6}}`, ph1, escapedPh2)

		case strings.HasSuffix(r.URL.Path, "/messages"):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				half := len(ph1) / 2
				fmt.Fprintf(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"up-msg\",\"content\":[],\"usage\":{\"input_tokens\":10,\"output_tokens\":1}}}\n\n")
				fmt.Fprintf(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
				fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Msg %s\"}}\n\n", ph1[:half])
				w.(http.Flusher).Flush()
				fmt.Fprintf(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"%s\"}}\n\n", ph1[half:])
				fmt.Fprintf(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
				fmt.Fprintf(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n")
				fmt.Fprintf(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "m1", "type": "message", "role": "assistant", "model": "up-msg",
				"content": []any{
					map[string]any{"type": "text", "text": "Msg: " + ph1},
					map[string]any{"type": "tool_use", "id": "tu1", "name": "cfg", "input": map[string]any{"aws": ph2}},
				},
				"stop_reason": "tool_use",
				"usage":       map[string]any{"input_tokens": 11, "output_tokens": 7},
			})

		case strings.HasSuffix(r.URL.Path, "/responses"):
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Resp %s\"}\n\n", ph1)
				w.(http.Flusher).Flush()
				fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"up-resp\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Resp %s\"}]}],\"usage\":{\"input_tokens\":9,\"output_tokens\":4}}}\n\n", ph1)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "r1", "object": "response", "status": "completed", "model": "up-resp",
				"output": []any{
					map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": "Resp: " + ph1}}},
					map[string]any{"type": "function_call", "call_id": "fc1", "name": "run", "arguments": fmt.Sprintf(`{"aws":%q}`, ph2)},
				},
				"usage": map[string]any{"input_tokens": 9, "output_tokens": 4},
			})

		default: // Gemini
			if isStream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"Gem %s\"}]}}],\"usageMetadata\":{\"promptTokenCount\":8,\"candidatesTokenCount\":4,\"totalTokenCount\":12}}\n\n", ph1)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []any{map[string]any{
					"content": map[string]any{"role": "model", "parts": []any{
						map[string]any{"text": "Gem: " + ph1},
						map[string]any{"functionCall": map[string]any{"name": "run", "args": map[string]any{"aws": ph2}}},
					}},
					"finishReason": "STOP",
				}},
				"usageMetadata": map[string]any{"promptTokenCount": 8, "candidatesTokenCount": 4, "totalTokenCount": 12},
			})
		}
	}))
	t.Cleanup(mockUp.Close)

	for _, proto := range []modelAPI{chatAPI, messagesAPI, responsesAPI, geminiAPI} {
		ch := geminiPairChannel(string(proto), mockUp.URL, "live-"+string(proto), "up-"+string(proto))
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
	}

	srv := httptest.NewServer(e.requestHandler())
	t.Cleanup(srv.Close)

	cases := []struct {
		name   string
		path   string
		stream bool
		body   string
	}{
		{"chat-json", "/v1/chat/completions", false, fmt.Sprintf(`{"model":"live-openai-chat","messages":[{"role":"user","content":"gh=%s aws=%s"}]}`, rawGitHub, rawAWS)},
		{"chat-sse", "/v1/chat/completions", true, fmt.Sprintf(`{"model":"live-openai-chat","stream":true,"messages":[{"role":"user","content":"gh=%s aws=%s"}]}`, rawGitHub, rawAWS)},
		{"messages-json", "/v1/messages", false, fmt.Sprintf(`{"model":"live-anthropic","max_tokens":64,"messages":[{"role":"user","content":"gh=%s aws=%s"}]}`, rawGitHub, rawAWS)},
		{"messages-sse", "/v1/messages", true, fmt.Sprintf(`{"model":"live-anthropic","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"gh=%s"}]}`, rawGitHub)},
		{"responses-json", "/v1/responses", false, fmt.Sprintf(`{"model":"live-openai-responses","input":"gh=%s aws=%s"}`, rawGitHub, rawAWS)},
		{"responses-sse", "/v1/responses", true, fmt.Sprintf(`{"model":"live-openai-responses","stream":true,"input":"gh=%s"}`, rawGitHub)},
		{"gemini-json", "/v1beta/models/live-gemini:generateContent", false, fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":"gh=%s aws=%s"}]}]}`, rawGitHub, rawAWS)},
		{"gemini-sse", "/v1beta/models/live-gemini:streamGenerateContent?alt=sse", true, fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":"gh=%s"}]}]}`, rawGitHub)},
		// Cross-protocol Chat -> Anthropic Messages (\u003c escaping inside translator).
		{"cross-chat-via-messages", "/v1/chat/completions", false, fmt.Sprintf(`{"model":"live-anthropic","messages":[{"role":"user","content":"gh=%s aws=%s"}]}`, rawGitHub, rawAWS)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			outBytes, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			e.g.Bus.Wait()

			if resp.StatusCode != http.StatusOK {
				t.Fatalf("%s status=%d body=%s", tc.name, resp.StatusCode, outBytes)
			}
			if gotAct := resp.Header.Get(GuardrailActionHeader); gotAct != "redact_restore" {
				t.Fatalf("%s %s=%q, want redact_restore", tc.name, GuardrailActionHeader, gotAct)
			}
			if gotCnt := resp.Header.Get(GuardrailRedactedCountHeader); gotCnt == "" || gotCnt == "0" {
				t.Fatalf("%s %s=%q, want >0", tc.name, GuardrailRedactedCountHeader, gotCnt)
			}
			outStr := string(outBytes)
			if strings.Contains(outStr, "TOLLARCH_SECRET_") {
				t.Fatalf("%s leaked un-restored placeholder to client: %s", tc.name, outStr)
			}
			if !strings.Contains(outStr, rawGitHub) {
				t.Fatalf("%s did not restore raw GitHub token in response: %s", tc.name, outStr)
			}
			if !tc.stream {
				var parsed map[string]any
				if err := json.Unmarshal(outBytes, &parsed); err != nil {
					t.Fatalf("%s restored response is not valid JSON: %v\nbody=%s", tc.name, err, outStr)
				}
				if tc.name == "chat-json" {
					choices := parsed["choices"].([]any)
					msg := choices[0].(map[string]any)["message"].(map[string]any)
					tcs := msg["tool_calls"].([]any)
					argStr := tcs[0].(map[string]any)["function"].(map[string]any)["arguments"].(string)
					var argObj map[string]string
					if err := json.Unmarshal([]byte(argStr), &argObj); err != nil || argObj["aws"] != rawAWS {
						t.Fatalf("nested tool arguments failed round-trip: err=%v argStr=%s", err, argStr)
					}
				}
			}
		})
	}

	// Determinism check: identical secret under same principal produced identical placeholder.
	mu.Lock()
	if len(seenUpstreams) < 2 || seenUpstreams[0] != seenUpstreams[1] {
		t.Fatalf("expected deterministic placeholder across turns, got %v", seenUpstreams)
	}
	mu.Unlock()

	// Zero plaintext secrets in SQLite WAL/DB files, stats events, and logs.
	eventsResp := limitsRequest(t, e, "GET", "/admin/api/stats/events", "alice", "", "", http.StatusOK)
	if strings.Contains(eventsResp.Body.String(), rawGitHub) || strings.Contains(eventsResp.Body.String(), rawAWS) {
		t.Fatalf("stats/events leaked plaintext secret: %s", eventsResp.Body)
	}
	dbEntries, _ := os.ReadDir(dir)
	for _, ent := range dbEntries {
		b, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(rawGitHub)) || bytes.Contains(b, []byte(rawAWS)) {
			t.Fatalf("SQLite file %s persisted raw secret", ent.Name())
		}
	}
	if strings.Contains(logBuf.String(), rawGitHub) || strings.Contains(logBuf.String(), rawAWS) {
		t.Fatalf("structured logs leaked raw secret")
	}
}

func TestGuardrailAdminAPIAndDryRunSandbox(t *testing.T) {
	rawSeed := bytes.Repeat([]byte{0x42}, 32)
	t.Setenv(seal.EnvSealKeys, "k1:"+base64.StdEncoding.EncodeToString(rawSeed))

	dir := t.TempDir()
	e := setup(t)
	if err := e.g.Access.UseStore(filepath.Join(dir, "admin_guard.db")); err != nil {
		t.Fatal(err)
	}
	statsSession(t, e)
	t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}

	var upHits int
	var lastUpBody string
	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upHits++
		b, _ := io.ReadAll(r.Body)
		lastUpBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c1","object":"chat.completion","model":"up","choices":[{"index":0,"message":{"role":"assistant","content":%q},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":5}}`, lastUpBody)
	}))
	t.Cleanup(mockUp.Close)
	if _, err := e.g.saveChannel(geminiPairChannel(string(chatAPI), mockUp.URL, "g-chat", "up"), true); err != nil {
		t.Fatal(err)
	}

	// Auth enforcement: anonymous -> 401, member -> 403, admin -> 200.
	if w := limitsResponse(e, "GET", "/admin/api/guardrails", "", "", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous GET /admin/api/guardrails = %d, want 401", w.Code)
	}
	if w := limitsResponse(e, "GET", "/admin/api/guardrails", "bob", "", ""); w.Code != http.StatusForbidden {
		t.Fatalf("member GET /admin/api/guardrails = %d, want 403", w.Code)
	}

	getW := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", http.StatusOK)
	var gotPol guardrailPolicyResponse
	if err := json.Unmarshal(getW.Body.Bytes(), &gotPol); err != nil || gotPol.Action != guardrails.ActionRedactRestore || !gotPol.EnableSecrets {
		t.Fatalf("GET /admin/api/guardrails = %s", getW.Body)
	}

	// Dry-run sandbox: zero egress, does not use production key, zero persistence.
	secret := "AKIA" + strings.Repeat("D", 16)
	dryReq := fmt.Sprintf(`{"text":"deploy key %s and email alice@example.com","policy":{"action":"redact_restore","enable_secrets":true,"enable_pii":true}}`, secret)
	dryW := limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", dryReq, http.StatusOK)
	if upHits != 0 {
		t.Fatalf("dry-run triggered upstream network egress (%d hits)", upHits)
	}
	var dryOut struct {
		Preview           string   `json:"preview"`
		RedactedText      string   `json:"redacted_text"`
		RedactedCount     int      `json:"redacted_count"`
		Count             int      `json:"count"`
		MatchedCategories []string `json:"matched_categories"`
	}
	if err := json.Unmarshal(dryW.Body.Bytes(), &dryOut); err != nil {
		t.Fatal(err)
	}
	if dryOut.RedactedText == "" || dryOut.RedactedText != dryOut.Preview || dryOut.RedactedCount != dryOut.Count ||
		strings.Contains(dryOut.Preview, secret) || strings.Contains(dryOut.Preview, "alice@example.com") || dryOut.Count < 2 || len(dryOut.MatchedCategories) < 2 {
		t.Fatalf("unexpected dry-run result: %+v", dryOut)
	}

	// PUT all 5 policy modes: redact_only -> audit -> off -> block -> redact_restore.
	putMode := func(action string, expectedRev int64) int64 {
		t.Helper()
		body := fmt.Sprintf(`{"action":%q,"enable_secrets":true,"exempt_private_channel":true,"revision":%d}`, action, expectedRev)
		w := limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", body, http.StatusOK)
		var resp guardrailPolicyResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || string(resp.Action) != action {
			t.Fatalf("PUT action=%s failed: %s", action, w.Body)
		}
		return resp.Revision
	}

	rev := putMode("redact_only", 0)
	// Stale revision -> 409 Conflict.
	if w := limitsResponse(e, "PUT", "/admin/api/guardrails", "alice", "", `{"action":"off","revision":0}`); w.Code != http.StatusConflict {
		t.Fatalf("stale revision PUT = %d, want 409", w.Code)
	}
	reqBody := fmt.Sprintf(`{"model":"g-chat","messages":[{"role":"user","content":"key %s"}]}`, secret)

	// 1. redact_only: upstream gets placeholder, client also sees placeholder (not restored).
	wRO := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", reqBody, http.StatusOK)
	if strings.Contains(lastUpBody, secret) || strings.Contains(wRO.Body.String(), secret) || wRO.Header().Get(GuardrailActionHeader) != "redact_only" {
		t.Fatalf("redact_only failed: hdr=%q body=%s", wRO.Header().Get(GuardrailActionHeader), wRO.Body)
	}

	// 2. audit: upstream gets raw secret, client gets X-Tollarch-Guardrail-Action: audit.
	rev = putMode("audit", rev)
	wAud := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", reqBody, http.StatusOK)
	if !strings.Contains(lastUpBody, secret) || wAud.Header().Get(GuardrailActionHeader) != "audit" {
		t.Fatalf("audit failed: hdr=%q", wAud.Header().Get(GuardrailActionHeader))
	}

	// 3. off: upstream gets raw secret, no guardrail action header; EXCEPT secret in model name STILL blocks 400!
	rev = putMode("off", rev)
	wOff := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", reqBody, http.StatusOK)
	if wOff.Header().Get(GuardrailActionHeader) != "" {
		t.Fatalf("off mode set guardrail header: %q", wOff.Header().Get(GuardrailActionHeader))
	}
	e.g.Cfg.ModelAliases = map[string]string{"alias-*": "g-chat"}
	wModelSecret := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", fmt.Sprintf(`{"model":"alias-%s","messages":[{"role":"user","content":"hi"}]}`, secret))
	readActionable(t, wModelSecret, http.StatusBadRequest, "secret_detected")

	// 4. block: blocks with 400 secret_detected and zero upstream hit.
	rev = putMode("block", rev)
	beforeHits := upHits
	wBlk := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", reqBody)
	readActionable(t, wBlk, http.StatusBadRequest, "secret_detected")
	if upHits != beforeHits {
		t.Fatalf("block mode reached upstream")
	}

	// 5. redact_restore + ExemptPrivateChannel via live static manifest Supply signals.
	rev = putMode("redact_restore", rev)
	plugins := slices.Clone(e.g.Plugins())
	for _, tc := range []struct {
		id     string
		model  string
		supply map[string]any
	}{
		{"model-priv-in-house", "priv-in-house", map[string]any{"retention_policy": "in_house"}},
		{"model-priv-region", "priv-region", map[string]any{"data_region": "in_house"}},
		{"model-priv-intranet", "priv-intranet", map[string]any{"egress": "intranet"}},
		{"model-priv-flag", "priv-flag", map[string]any{"private_channel": true}},
	} {
		plugins = append(plugins, &manifest.Manifest{
			ID: tc.id, Kind: manifest.KindModel,
			Catalog:  &manifest.Catalog{Provider: tc.id},
			Models:   []string{tc.model},
			Supply:   tc.supply,
			Upstream: manifest.Upstream{Protocol: string(chatAPI), URL: mockUp.URL},
		})
	}
	e.g.SetPlugins(plugins)
	for _, m := range []string{"priv-in-house", "priv-region", "priv-intranet", "priv-flag"} {
		privBody := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"key %s"}]}`, m, secret)
		wPriv := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", privBody, http.StatusOK)
		if !strings.Contains(lastUpBody, secret) || wPriv.Header().Get(GuardrailActionHeader) != "" {
			t.Errorf("private static model %s should be exempted when ExemptPrivateChannel=true (hdr=%q)", m, wPriv.Header().Get(GuardrailActionHeader))
		}
	}
	wNonPriv := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", reqBody, http.StatusOK)
	if strings.Contains(lastUpBody, secret) || wNonPriv.Header().Get(GuardrailActionHeader) != "redact_restore" {
		t.Fatalf("non-private managed channel should still be redacted (hdr=%q)", wNonPriv.Header().Get(GuardrailActionHeader))
	}
	noExemptBody := fmt.Sprintf(`{"action":"redact_restore","enable_secrets":true,"exempt_private_channel":false,"revision":%d}`, rev)
	limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", noExemptBody, http.StatusOK)
	privBody := fmt.Sprintf(`{"model":"priv-in-house","messages":[{"role":"user","content":"key %s"}]}`, secret)
	wNoExempt := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", privBody, http.StatusOK)
	if strings.Contains(lastUpBody, secret) || wNoExempt.Header().Get(GuardrailActionHeader) != "redact_restore" {
		t.Fatalf("priv-in-house should be redacted when ExemptPrivateChannel=false (hdr=%q)", wNoExempt.Header().Get(GuardrailActionHeader))
	}
}
