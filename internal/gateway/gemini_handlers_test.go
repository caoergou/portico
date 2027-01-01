package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

// newGeminiTestChannel 构造用于测试的原生 Gemini 托管通道。
func newGeminiTestChannel(id, publicModel, upstreamModel, baseURL string, priority int32) Channel {
	inRate := int64(1_000_000)  // $1 / 1M input
	outRate := int64(2_000_000) // $2 / 1M output
	crRate := int64(250_000)    // $0.25 / 1M cache read
	return Channel{
		ID:            id,
		Name:          "Gemini " + id,
		Protocol:      "gemini",
		BaseURL:       baseURL + "/v1beta",
		PublicModel:   publicModel,
		UpstreamModel: upstreamModel,
		Priority:      priority,
		Enabled:       true,
		RateCard: &pricing.RateCard{
			Currency:                   "USD",
			InputMicrodollarsPer1M:     &inRate,
			OutputMicrodollarsPer1M:    &outRate,
			CacheReadMicrodollarsPer1M: &crRate,
		},
	}
}

func doGeminiReq(t *testing.T, h http.Handler, method, target string, headers map[string]string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != nil {
		switch v := body.(type) {
		case string:
			r = strings.NewReader(v)
		default:
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			r = bytes.NewReader(b)
		}
	}
	req := httptest.NewRequest(method, target, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestGeminiGenerateStreamCountTokensAndModels(t *testing.T) {
	const upstreamKey = "test-gemini-upstream-key-marker"
	t.Setenv("TOLLARCH_CHANNEL_KEY_GEMINI_PRIMARY", upstreamKey)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" && r.URL.RawQuery != "alt=sse" {
			t.Errorf("unexpected upstream query: %q", r.URL.RawQuery)
		}
		if r.Header.Get("x-goog-api-key") != upstreamKey {
			t.Errorf("missing upstream x-goog-api-key: got %q", r.Header.Get("x-goog-api-key"))
		}
		switch r.URL.Path {
		case "/v1beta/models/gemini-2.5-flash:generateContent":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"hello native gemini"}]}}],
				"usageMetadata":{"promptTokenCount":100,"cachedContentTokenCount":20,"candidatesTokenCount":30,"thoughtsTokenCount":10}
			}`))
		case "/v1beta/models/gemini-2.5-flash:streamGenerateContent":
			if r.URL.Query().Get("alt") != "sse" {
				t.Errorf("expected alt=sse on upstream stream, got %q", r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"chunk1 \"}]}}]}\n\n")
			if fl != nil {
				fl.Flush()
			}
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"chunk2\"}]}}],\"usageMetadata\":{\"promptTokenCount\":50,\"candidatesTokenCount\":12}}\n\n")
			if fl != nil {
				fl.Flush()
			}
		case "/v1beta/models/gemini-2.5-flash:countTokens":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"totalTokens":42}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer up.Close()

	e := setup(t)
	ch := newGeminiTestChannel("gem-primary", "team-gemini", "gemini-2.5-flash", up.URL, 10)
	ch.CredentialEnv = "TOLLARCH_CHANNEL_KEY_GEMINI_PRIMARY"
	ch.InputModalities = []string{"text", "image"}
	savedCh, err := e.g.saveChannel(ch, true)
	if err != nil {
		t.Fatal(err)
	}
	// 设置自定义供应商 ID，以验证 <supplier>/<model> 寻址（官方 gemini 保留给官方源）。
	for _, conn := range e.g.listConnections() {
		if conn.ID == savedCh.ConnectionID {
			pid := "gem-relay"
			conn.ProviderID = &pid
			if _, err := e.g.saveConnection(conn, false); err != nil {
				t.Fatal(err)
			}
			break
		}
	}
	// 新增一个仅支持 openai-chat 的通道：Gemini 客户端经规范化编解码器翻译可达，故 GET /v1beta/models 也应列出它。
	chatCh := testChannel(up.URL)
	chatCh.ID, chatCh.PublicModel, chatCh.CredentialEnv = "chat-only", "chat-only-model", ""
	if _, err := e.g.saveChannel(chatCh, true); err != nil {
		t.Fatal(err)
	}

	h := e.requestHandler()
	basicBody := map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	}

	// 1. 非流式 generateContent（使用 X-Goog-Api-Key 鉴权）+ 工具声明与多模态内联图片。
	rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "kb"},
		map[string]any{
			"contents": []any{map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{"text": "describe"},
					map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "iVBORw0KGgo="}},
				},
			}},
			"tools": []any{map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup"}}}},
		},
	)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Tollarch-Request-Id") == "" || rec.Header().Get(sessionPinHeader) == "" {
		t.Fatalf("generateContent: code=%d reqID=%q pin=%q body=%s", rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Header().Get(sessionPinHeader), rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "hello native gemini") {
		t.Fatalf("unexpected body: %s", rec.Body)
	}
	e.g.Bus.Wait()
	reqID := rec.Header().Get("X-Tollarch-Request-Id")
	row := waitForAuditRow(t, e, reqID)
	dims := map[string]float64{}
	for _, d := range row.Dims {
		dims[d.Dim] = d.Quantity
	}
	// input = 100 - 20 = 80，cache_read = 20，output = 30 + 10 = 40。
	if dims["input_tokens"] != 80 || dims["cache_read_tokens"] != 20 || dims["output_tokens"] != 40 {
		t.Fatalf("unexpected gemini usage dims: %v", dims)
	}

	// 2. 供应商限定寻址 <supplier>/<model>。
	qualRec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/gem-relay/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "kb"}, basicBody)
	if qualRec.Code != http.StatusOK {
		t.Fatalf("qualified model status=%d body=%s", qualRec.Code, qualRec.Body)
	}
	e.g.Bus.Wait()
	qualRow := waitForAuditRow(t, e, qualRec.Header().Get("X-Tollarch-Request-Id"))
	if qualRow.RequestedModel != "gem-relay/team-gemini" {
		t.Fatalf("requested_model = %q, want gem-relay/team-gemini", qualRow.RequestedModel)
	}

	// 3. SSE 流式 streamGenerateContent?alt=sse（使用 Authorization: Bearer 鉴权）。
	streamRec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:streamGenerateContent?alt=sse",
		map[string]string{"Authorization": "Bearer kb"}, basicBody)
	if streamRec.Code != http.StatusOK || !strings.HasPrefix(streamRec.Header().Get("Content-Type"), "text/event-stream") ||
		!strings.Contains(streamRec.Body.String(), "chunk1") || !strings.Contains(streamRec.Body.String(), "chunk2") {
		t.Fatalf("stream failed: code=%d ct=%q body=%s", streamRec.Code, streamRec.Header().Get("Content-Type"), streamRec.Body)
	}
	e.g.Bus.Wait()
	streamRow := waitForAuditRow(t, e, streamRec.Header().Get("X-Tollarch-Request-Id"))
	if streamRow.Status != "ok" {
		t.Fatalf("stream row status = %q", streamRow.Status)
	}

	// 4. countTokens。
	countRec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:countTokens",
		map[string]string{"X-Goog-Api-Key": "kb"}, basicBody)
	if countRec.Code != http.StatusOK || countRec.Header().Get("X-Tollarch-Request-Id") == "" || !strings.Contains(countRec.Body.String(), `"totalTokens":42`) {
		t.Fatalf("countTokens failed: code=%d body=%s", countRec.Code, countRec.Body)
	}

	// 5. GET /v1beta/models 列出已授权且 Gemini 客户端可达的模型（含经翻译的 Chat 模型）且不泄露上游地址。
	listRec := doGeminiReq(t, h, http.MethodGet, "/v1beta/models", map[string]string{"X-Goog-Api-Key": "kb"}, nil)
	if listRec.Code != http.StatusOK || listRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("list models failed: code=%d body=%s", listRec.Code, listRec.Body)
	}
	if !strings.Contains(listRec.Body.String(), `"models/team-gemini"`) ||
		!strings.Contains(listRec.Body.String(), "chat-only-model") ||
		strings.Contains(listRec.Body.String(), up.URL) ||
		strings.Contains(listRec.Body.String(), "gemini-2.5-flash") {
		t.Fatalf("unexpected /v1beta/models response: %s", listRec.Body)
	}

	// 6. 指标记录 gen_ai_system="gemini"。
	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mReq.RemoteAddr = "127.0.0.1:12345"
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK || !strings.Contains(mRec.Body.String(), `gen_ai_system="gemini"`) {
		t.Fatalf("metrics missing gen_ai_system=gemini: code=%d body=%s", mRec.Code, mRec.Body)
	}

	// 7. text-only 通道拒绝 inlineData 图片输入（image_input_disabled）且零出站。
	textOnlyCh := newGeminiTestChannel("gem-text-only", "gemini-text-only", "gemini-2.5-flash", up.URL, 10)
	textOnlyCh.CredentialEnv = "TOLLARCH_CHANNEL_KEY_GEMINI_PRIMARY"
	textOnlyCh.InputModalities = []string{"text"}
	if _, err := e.g.saveChannel(textOnlyCh, true); err != nil {
		t.Fatal(err)
	}
	imgBlocked := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/gemini-text-only:generateContent",
		map[string]string{"X-Goog-Api-Key": "kb"},
		map[string]any{
			"contents": []any{map[string]any{
				"role":  "user",
				"parts": []any{map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "iVBORw0KGgo="}}},
			}},
		},
	)
	if imgBlocked.Code != http.StatusBadRequest || !strings.Contains(imgBlocked.Body.String(), "image_input_disabled") || imgBlocked.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected image_input_disabled, got code=%d body=%s", imgBlocked.Code, imgBlocked.Body)
	}

	// 8. 门户内联试调 POST /portal/api/try 支持原生 Gemini 通道。
	tryCode, tryResp, tryRaw := e.do(http.MethodPost, "/portal/api/try", "kb", map[string]any{
		"model":    "team-gemini",
		"protocol": "gemini",
		"prompt":   "hello",
	})
	if tryCode != http.StatusOK || tryResp["ok"] != true || tryResp["reply"] != "hello native gemini" {
		t.Fatalf("portal try gemini failed: code=%d raw=%s", tryCode, tryRaw)
	}

	// 9. 非法路径、错误方法、未知 action、非法 alt 参数均明确拒绝并携带 X-Tollarch-Request-Id。
	for _, tc := range []struct {
		method, target string
		wantStatus     int
	}{
		{http.MethodPost, "/v1beta/models", http.StatusMethodNotAllowed},
		{http.MethodGet, "/v1beta/models/team-gemini:generateContent", http.StatusMethodNotAllowed},
		{http.MethodPost, "/v1beta/models/team-gemini", http.StatusBadRequest},
		{http.MethodPost, "/v1beta/models/:generateContent", http.StatusBadRequest},
		{http.MethodPost, "/v1beta/models/team-gemini:embedContent", http.StatusNotFound},
		{http.MethodPost, "/v1beta/models/team-gemini:streamGenerateContent?alt=json", http.StatusBadRequest},
		{http.MethodGet, "/v1beta/files", http.StatusNotFound},
		{http.MethodGet, "/v1beta", http.StatusNotFound},
	} {
		r := doGeminiReq(t, h, tc.method, tc.target, map[string]string{"X-Goog-Api-Key": "kb"}, basicBody)
		if r.Code != tc.wantStatus || r.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("%s %s: code=%d want=%d reqID=%q body=%s", tc.method, tc.target, r.Code, tc.wantStatus, r.Header().Get("X-Tollarch-Request-Id"), r.Body)
		}
	}
}

func TestGeminiPreAuthQueryKeyRejected(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	e := setup(t)
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-q", "team-gemini", "gemini-2.5-flash", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	const leaked = "tla_secret_query_key_marker"

	cases := []struct {
		name    string
		method  string
		target  string
		headers map[string]string
	}{
		// 无鉴权头时也必须在认证前返回 400，而非 401。
		{"pre-auth generateContent", http.MethodPost, "/v1beta/models/team-gemini:generateContent?key=" + leaked, nil},
		{"pre-auth empty key", http.MethodPost, "/v1beta/models/team-gemini:generateContent?key=", nil},
		{"pre-auth stream with alt", http.MethodPost, "/v1beta/models/team-gemini:streamGenerateContent?alt=sse&key=" + leaked, nil},
		{"pre-auth uppercase KEY", http.MethodGet, "/v1beta/models?KEY=" + leaked, nil},
		{"with valid header still 400", http.MethodGet, "/v1beta/models?key=" + leaked, map[string]string{"X-Goog-Api-Key": "kb"}},
		{"pre-auth malformed escape", http.MethodPost, "/v1beta/models/team-gemini:generateContent?key=%ZZ", nil},
		{"pre-auth unknown v1beta path", http.MethodGet, "/v1beta/files?key=" + leaked, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doGeminiReq(t, h, tc.method, tc.target, tc.headers, map[string]any{"contents": []any{}})
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body=%s", rec.Code, rec.Body)
			}
			if rec.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("missing X-Tollarch-Request-Id")
			}
			if strings.Contains(rec.Body.String(), leaked) {
				t.Fatalf("response leaked query key: %s", rec.Body)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("query-key rejected request reached upstream %d times", hits.Load())
	}
}

func TestGeminiSharedResourcesRejectedBeforeEgress(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	e := setup(t)
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-s7", "team-gemini", "gemini-2.5-flash", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	authHdr := map[string]string{"X-Goog-Api-Key": "kb"}

	cases := []struct {
		name   string
		target string
		body   map[string]any
	}{
		{
			"cachedContent",
			"/v1beta/models/team-gemini:generateContent",
			map[string]any{
				"cachedContent": "cachedContents/shared-org-cache",
				"contents":      []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			},
		},
		{
			"cached_content snake_case",
			"/v1beta/models/team-gemini:streamGenerateContent?alt=sse",
			map[string]any{
				"cached_content": "cachedContents/shared-org-cache",
				"contents":       []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			},
		},
		{
			"contents parts fileData",
			"/v1beta/models/team-gemini:generateContent",
			map[string]any{
				"contents": []any{map[string]any{
					"role":  "user",
					"parts": []any{map[string]any{"fileData": map[string]any{"fileUri": "https://generativelanguage.googleapis.com/v1beta/files/abc"}}},
				}},
			},
		},
		{
			"contents parts file_data snake_case",
			"/v1beta/models/team-gemini:generateContent",
			map[string]any{
				"contents": []any{map[string]any{
					"role":  "user",
					"parts": []any{map[string]any{"file_data": map[string]any{"file_uri": "https://generativelanguage.googleapis.com/v1beta/files/abc"}}},
				}},
			},
		},
		{
			"countTokens generateContentRequest cachedContent",
			"/v1beta/models/team-gemini:countTokens",
			map[string]any{
				"generateContentRequest": map[string]any{
					"cachedContent": "cachedContents/shared-org-cache",
					"contents":      []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doGeminiReq(t, h, http.MethodPost, tc.target, authHdr, tc.body)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("status=%d reqID=%q body=%s", rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Body)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("S7 rejected requests reached upstream %d times", hits.Load())
	}
}

func TestGeminiFailoverAndNoReplayInvariants(t *testing.T) {
	newPool := func(t *testing.T, primaryHandler, standbyHandler http.HandlerFunc) (*env, *atomic.Int32, *atomic.Int32) {
		t.Helper()
		var pHits, sHits atomic.Int32
		pSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			pHits.Add(1)
			primaryHandler(w, r)
		}))
		t.Cleanup(pSrv.Close)
		sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sHits.Add(1)
			standbyHandler(w, r)
		}))
		t.Cleanup(sSrv.Close)

		e := setup(t)
		pCh := newGeminiTestChannel("gem-a", "team-gemini", "gemini-2.5-flash", pSrv.URL, 20)
		sCh := newGeminiTestChannel("gem-b", "team-gemini", "gemini-2.5-flash", sSrv.URL, 10)
		if _, err := e.g.saveChannel(pCh, true); err != nil {
			t.Fatal(err)
		}
		if _, err := e.g.saveChannel(sCh, true); err != nil {
			t.Fatal(err)
		}
		return e, &pHits, &sHits
	}

	okReply := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"standby ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
	}
	basicBody := map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	}
	hdr := map[string]string{"X-Goog-Api-Key": "kb"}

	t.Run("429 without usage fails over to standby", func(t *testing.T) {
		e, pHits, sHits := newPool(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"UPSTREAM_RATE_LIMIT_MARKER"}}`))
		}, okReply)
		rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, basicBody)
		if rec.Code != http.StatusOK || pHits.Load() != 1 || sHits.Load() != 1 || rec.Header().Get("X-Tollarch-Fallback-From") == "" {
			t.Fatalf("code=%d pHits=%d sHits=%d fb=%q body=%s", rec.Code, pHits.Load(), sHits.Load(), rec.Header().Get("X-Tollarch-Fallback-From"), rec.Body)
		}
	})

	t.Run("429 with usageMetadata receipt does not replay", func(t *testing.T) {
		e, pHits, sHits := newPool(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"UPSTREAM_SECRET_MARKER"},"usageMetadata":{"promptTokenCount":33,"candidatesTokenCount":7}}`))
		}, okReply)
		rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, basicBody)
		if rec.Code != http.StatusTooManyRequests || pHits.Load() != 1 || sHits.Load() != 0 {
			t.Fatalf("code=%d pHits=%d sHits=%d body=%s", rec.Code, pHits.Load(), sHits.Load(), rec.Body)
		}
		if rec.Header().Get("X-Should-Retry") != "false" || strings.Contains(rec.Body.String(), "UPSTREAM_SECRET_MARKER") {
			t.Fatalf("headers=%v body=%s", rec.Header(), rec.Body)
		}
		e.g.Bus.Wait()
		row := waitForAuditRow(t, e, rec.Header().Get("X-Tollarch-Request-Id"))
		dims := map[string]float64{}
		for _, d := range row.Dims {
			dims[d.Dim] = d.Quantity
		}
		if dims["input_tokens"] != 33 || dims["output_tokens"] != 7 {
			t.Fatalf("429 usage receipt not recorded: %v", dims)
		}
	})

	t.Run("stream interrupted after first frame does not replay", func(t *testing.T) {
		e, pHits, sHits := newPool(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			_, _ = fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"partial\"}]}}],\"usageMetadata\":{\"promptTokenCount\":25,\"thoughtsTokenCount\":9}}\n\n")
			if fl != nil {
				fl.Flush()
			}
			// 提前结束流而不发送 finishReason，模拟中途断流。
		}, okReply)
		rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, "/v1beta/models/team-gemini:streamGenerateContent?alt=sse", hdr, basicBody)
		if pHits.Load() != 1 || sHits.Load() != 0 {
			t.Fatalf("stream replayed after first frame: pHits=%d sHits=%d", pHits.Load(), sHits.Load())
		}
		if !strings.Contains(rec.Body.String(), "partial") || !strings.Contains(rec.Body.String(), "upstream stream interrupted") {
			t.Fatalf("expected partial frame plus error frame, got %s", rec.Body)
		}
		e.g.Bus.Wait()
		row := waitForAuditRow(t, e, rec.Header().Get("X-Tollarch-Request-Id"))
		if row.Status != "error" {
			t.Fatalf("expected error status for interrupted stream, got %q", row.Status)
		}
		dims := map[string]float64{}
		for _, d := range row.Dims {
			dims[d.Dim] = d.Quantity
		}
		if dims["input_tokens"] != 25 || dims["output_tokens"] != 9 {
			t.Fatalf("partial stream usage lost: %v", dims)
		}
	})

	t.Run("hosted tool does not replay across multiple candidates", func(t *testing.T) {
		e, pHits, sHits := newPool(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"busy"}}`))
		}, okReply)
		hostedBody := map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "latest news"}}}},
			"tools":    []any{map[string]any{"googleSearch": map[string]any{}}},
		}
		rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, hostedBody)
		if rec.Code != http.StatusTooManyRequests || pHits.Load() != 1 || sHits.Load() != 0 {
			t.Fatalf("hosted tool replayed: code=%d pHits=%d sHits=%d", rec.Code, pHits.Load(), sHits.Load())
		}
	})

	t.Run("500 unknown acceptance does not replay", func(t *testing.T) {
		e, pHits, sHits := newPool(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":500,"message":"internal"}}`))
		}, okReply)
		rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, basicBody)
		if pHits.Load() != 1 || sHits.Load() != 0 || rec.Header().Get("X-Should-Retry") != "false" {
			t.Fatalf("500 replayed or missing X-Should-Retry: code=%d pHits=%d sHits=%d", rec.Code, pHits.Load(), sHits.Load())
		}
	})

	t.Run("thoughtSignature across multiple deployments requires session pin", func(t *testing.T) {
		e, pHits, sHits := newPool(t, okReply, okReply)
		boundBody := map[string]any{
			"contents": []any{map[string]any{
				"role":  "model",
				"parts": []any{map[string]any{"text": "prior", "thoughtSignature": "opaque-sig"}},
			}},
		}
		rec := doGeminiReq(t, e.requestHandler(), http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, boundBody)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "session_pin_required") || pHits.Load() != 0 || sHits.Load() != 0 {
			t.Fatalf("bound history without pin: code=%d pHits=%d sHits=%d body=%s", rec.Code, pHits.Load(), sHits.Load(), rec.Body)
		}
	})
}

func TestGeminiQuotaReservationAndDailyLimits(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
	}))
	defer up.Close()

	dir := t.TempDir()
	cfg := &config.Config{
		PublicURL: "http://tollarch.test",
		Database:  filepath.Join(dir, "tollarch.db"),
		Users: map[string]config.User{
			"budget_user": {Groups: []string{"tight_budget"}},
			"quota_user":  {Groups: []string{"tight_quota"}},
		},
		Keys: []config.Key{
			{Key: "k-budget", User: "budget_user", Name: "bk"},
			{Key: "k-quota", User: "quota_user", Name: "qk"},
		},
		Groups: map[string]config.Group{
			// 预算仅 100 微美元（$0.000100）：单份 maxOutputTokens=20 可过，4 份或含思考预算超限。
			"tight_budget": {Allow: []string{"model:*"}, Budget: map[string]float64{"USD": 0.0001}},
			// 每日最多 10 input_tokens，用尽后下一次请求返回 429 quota_exhausted。
			"tight_quota": {Allow: []string{"model:*"}, Quota: map[string]map[string]float64{"model:*": {"input_tokens": 10}}},
		},
	}
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(cfg.Database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	ledger.AttachStore(g.Access.SQLiteStore())

	ch := newGeminiTestChannel("gem-quota", "team-gemini", "gemini-2.5-flash", up.URL, 10)
	if _, err := g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	h := g.Handler()

	// 1. candidateCount=4 使预留金额翻 4 倍超预算 -> 402 budget_exhausted，零出站。
	rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "k-budget"},
		map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 20, "candidateCount": 4},
		},
	)
	if rec.Code != http.StatusPaymentRequired || !strings.Contains(rec.Body.String(), "budget_exhausted") ||
		rec.Header().Get("X-Tollarch-Request-Id") == "" || hits.Load() != 0 {
		t.Fatalf("candidateCount budget check: code=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body)
	}

	// 2. 思考预算 thinkingBudget 叠加导致超预算 -> 402 budget_exhausted，零出站。
	rec = doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "k-budget"},
		map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			"generationConfig": map[string]any{
				"maxOutputTokens": 10,
				"thinkingConfig":  map[string]any{"thinkingBudget": 100},
			},
		},
	)
	if rec.Code != http.StatusPaymentRequired || hits.Load() != 0 {
		t.Fatalf("thinkingBudget check: code=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body)
	}

	// 3. 预算生效时托管工具无法估界 -> fail-closed 拒收，零出站。
	rec = doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "k-budget"},
		map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 10},
			"tools":            []any{map[string]any{"googleSearch": map[string]any{}}},
		},
	)
	if rec.Code != http.StatusBadRequest || hits.Load() != 0 || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("hosted tool fail-closed check: code=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body)
	}
	readActionable(t, rec, http.StatusBadRequest, "request_cost_unbounded")

	// 4. 每日配额用尽后返回 429 quota_exhausted + Retry-After + X-Tollarch-Request-Id，零出站。
	okRec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "k-quota"},
		map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 10},
		},
	)
	if okRec.Code != http.StatusOK || hits.Load() != 1 {
		t.Fatalf("first quota call failed: code=%d hits=%d body=%s", okRec.Code, hits.Load(), okRec.Body)
	}
	g.Bus.Wait()
	quotaRec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "k-quota"},
		map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi again"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 10},
		},
	)
	if quotaRec.Code != http.StatusTooManyRequests || !strings.Contains(quotaRec.Body.String(), "quota_exhausted") ||
		quotaRec.Header().Get("Retry-After") == "" || quotaRec.Header().Get("X-Tollarch-Request-Id") == "" || hits.Load() != 1 {
		t.Fatalf("quota exhausted check: code=%d hits=%d retry=%q body=%s", quotaRec.Code, hits.Load(), quotaRec.Header().Get("Retry-After"), quotaRec.Body)
	}
}

func TestGeminiSetupGateAndAdminSurfaceIsolation(t *testing.T) {
	// 1. 初始化完成前 /v1beta/* 一律返回 503 setup_required + X-Tollarch-Request-Id。
	_, setupH, _, _ := setupFixture(t)
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/v1beta/models"},
		{http.MethodPost, "/v1beta/models/gemini-2.5-flash:generateContent"},
		{http.MethodPost, "/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"},
		{http.MethodGet, "/v1beta"},
	} {
		w := setupRequest(setupH, tc.method, tc.path, "", "", nil)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "setup_required") || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("setupGate %s %s: code=%d reqID=%q body=%s", tc.method, tc.path, w.Code, w.Header().Get("X-Tollarch-Request-Id"), w.Body)
		}
	}

	// 2. selfhost 模式下携带 X-Goog-Api-Key 访问 /admin/api/* 必须返回 403（INV-10）。
	_, secH, aliceCookie, _ := newSelfhostSecurityEnv(t, "https://portal.example.test")
	for _, path := range []string{"/admin/api/channels", "/admin/api/overview", "/admin/api/service-accounts", "/admin/api/limits/settings"} {
		// 仅带管理员个人密钥头 -> 403。
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Goog-Api-Key", "alice-data-key-marker")
		rec := httptest.NewRecorder()
		secH.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("GET %s with X-Goog-Api-Key: code=%d want 403 body=%s", path, rec.Code, rec.Body)
		}
		// 即使叠加管理员 Cookie，携带 X-Goog-Api-Key 仍必须返回 403。
		reqBoth := httptest.NewRequest(http.MethodGet, path, nil)
		reqBoth.Header.Set("X-Goog-Api-Key", "alice-data-key-marker")
		reqBoth.AddCookie(aliceCookie)
		recBoth := httptest.NewRecorder()
		secH.ServeHTTP(recBoth, reqBoth)
		if recBoth.Code != http.StatusForbidden {
			t.Fatalf("GET %s with cookie+X-Goog-Api-Key: code=%d want 403 body=%s", path, recBoth.Code, recBoth.Body)
		}
	}
}

func TestGeminiProtocolMetadataProbeAndFeatureProbe(t *testing.T) {
	// 1. modelClientProtocols 覆盖 gemini 且未知/未声明协议返回 nil（P4）。
	for _, tc := range []struct {
		upstream  string
		available bool
		want      []string
	}{
		{"gemini", true, []string{"gemini", "openai-chat", "anthropic", "openai-responses"}},
		{"gemini", false, nil},
		{"openai-chat", true, []string{"openai-chat", "anthropic", "openai-responses", "gemini"}},
		{"mock", true, []string{"openai-chat", "anthropic", "openai-responses", "gemini"}},
		{"anthropic", true, []string{"anthropic", "openai-chat", "openai-responses", "gemini"}},
		{"openai-responses", true, []string{"openai-responses", "openai-chat", "anthropic", "gemini"}},
		{"", true, nil},
		{"unknown-proto", true, nil},
	} {
		if got := modelClientProtocols(tc.upstream, tc.available); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("modelClientProtocols(%q, %t) = %v, want %v", tc.upstream, tc.available, got, tc.want)
		}
	}

	// 2. channelProtocols 注册 gemini 元数据与官方端点。
	var found bool
	for _, p := range channelProtocols {
		if p.ID == "gemini" {
			found = true
			if p.Name != "Google Gemini" || p.Path != "/models/{model}:generateContent" || !reflect.DeepEqual(p.Examples, provider.Endpoints("gemini")) {
				t.Fatalf("unexpected gemini channelProtocol entry: %+v", p)
			}
		}
	}
	if !found {
		t.Fatal("channelProtocols missing gemini")
	}

	// 3. Channel.validate 校验原生 Gemini 基址边界。
	validCh := newGeminiTestChannel("gem-val", "team-gemini", "gemini-2.5-flash", "https://generativelanguage.googleapis.com", 10)
	if err := validCh.validate(); err != nil {
		t.Fatalf("valid gemini channel failed validation: %v", err)
	}
	for _, badBase := range []string{
		"https://generativelanguage.googleapis.com/v1beta/openai",
		"https://generativelanguage.googleapis.com/v1beta/openai/v1",
		"https://generativelanguage.googleapis.com/v1beta/models",
		"https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:generateContent",
		"https://generativelanguage.googleapis.com/v1beta/models/gemini-2.5-flash:countTokens",
	} {
		badCh := validCh
		badCh.BaseURL = badBase
		if err := badCh.validate(); err == nil {
			t.Fatalf("expected validation error for gemini base_url %q", badBase)
		}
	}

	// 4. 管理员通道探测（POST /admin/api/channels/{id}/probe）支持原生 Gemini 且不泄露密钥与回复正文。
	const probeSecret = "test-gemini-probe-secret-marker"
	t.Setenv("TOLLARCH_CHANNEL_KEY_GEM_PROBE", probeSecret)
	var probeHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeHits.Add(1)
		if r.URL.Path != "/v1beta/models/gemini-2.5-flash:generateContent" || r.Header.Get("x-goog-api-key") != probeSecret {
			t.Errorf("unexpected probe request: path=%q key=%q", r.URL.Path, r.Header.Get("x-goog-api-key"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"private-probe-reply"}]}}],"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":2}}`))
	}))
	defer up.Close()

	e := setup(t)
	staged := newGeminiTestChannel("gem-probe", "team-gemini", "gemini-2.5-flash", up.URL, 10)
	staged.Enabled = false
	staged.CredentialEnv = "TOLLARCH_CHANNEL_KEY_GEM_PROBE"
	staged.InputModalities = []string{"text"}
	savedGem, err := e.g.saveChannel(staged, true)
	if err != nil {
		t.Fatal(err)
	}
	e.g.Cfg.Profile = "selfhost"
	e.g.Cfg.PublicURL = "http://example.test"
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	e.g.Auth = mgr
	login := httptest.NewRecorder()
	setSession(e.g, login, "alice", time.Hour)
	cookie := login.Result().Cookies()[0]

	pReq := httptest.NewRequest(http.MethodPost, "/admin/api/channels/gem-probe/probe", nil)
	pReq.Header.Set("Content-Type", "application/json")
	pReq.Header.Set("Origin", "http://example.test")
	pReq.AddCookie(cookie)
	pRec := httptest.NewRecorder()
	e.g.Handler().ServeHTTP(pRec, pReq)
	e.g.Bus.Wait()
	if pRec.Code != http.StatusOK || probeHits.Load() != 1 ||
		strings.Contains(pRec.Body.String(), probeSecret) || strings.Contains(pRec.Body.String(), "private-probe-reply") {
		t.Fatalf("gemini channel probe failed: code=%d hits=%d body=%s", pRec.Code, probeHits.Load(), pRec.Body)
	}

	// 5. feature_probe：Gemini 客户端探测（probe 不带 generate）与占位体仍映射 protocol_unsupported；
	// Chat/Messages→Gemini 已是受支持翻译，text-only 通道的 vision 探测在出站前被 input_blocked（零出站）。
	chatCh := testChannel(up.URL)
	chatCh.ID, chatCh.PublicModel, chatCh.CredentialEnv = "chat-fp", "chat-fp-model", ""
	savedChat, err := e.g.saveChannel(chatCh, true)
	if err != nil {
		t.Fatal(err)
	}
	probeCtx := featureProbeContext(t, e.g)
	for _, tc := range []struct {
		name       string
		ch         Channel
		protocol   string
		feature    string
		wantDetail string
	}{
		{"chat probe on gemini channel", savedGem, string(chatAPI), "vision", "input_blocked"},
		{"messages probe on gemini channel", savedGem, string(messagesAPI), "vision", "input_blocked"},
		{"gemini probe on chat channel", savedChat, string(geminiAPI), "streaming", "protocol_unsupported"},
		{"gemini probe on gemini channel zero egress", savedGem, string(geminiAPI), "streaming", "protocol_unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := probeHits.Load()
			status, detail, _ := e.g.runFeatureProbe(probeCtx, tc.ch, tc.protocol, tc.feature)
			if status != "unsupported" || detail != tc.wantDetail || probeHits.Load() != before {
				t.Fatalf("runFeatureProbe = (%q, %q) hitsDelta=%d, want (unsupported, %s, 0)", status, detail, probeHits.Load()-before, tc.wantDetail)
			}
		})
	}
	// 当 body["contents"] 为 nil（无 messages/input 的占位体）时，同协议 check 不得误判为 errChannelInput。
	placeholder := modelRequest{api: geminiAPI, body: map[string]any{"model": savedGem.PublicModel}}
	cand := candidate{m: savedGem.manifest(), upstream: savedGem.UpstreamModel, revision: savedGem.Revision, inputModalities: savedGem.InputModalities}
	if err := placeholder.check(cand); err != nil {
		t.Fatalf("placeholder gemini check unexpectedly failed: %v", err)
	}
}

func TestGeminiUnauthorizedMemberAndEntitlementOrder(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	e := setup(t)
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-authz", "team-gemini", "gemini-2.5-flash", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	kcHdr := map[string]string{"X-Goog-Api-Key": "kc"} // design 组无 model:* 权限

	// 1. 未授权成员即使携带 S7 字段 cachedContent，也须先按鉴权返回 403 not_entitled（INV-01）。
	rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", kcHdr, map[string]any{
		"cachedContent": "cachedContents/org-shared",
		"contents":      []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	})
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not_entitled") || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("unentitled generateContent: code=%d reqID=%q body=%s", rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Body)
	}

	// 2. 未授权成员调用 :countTokens 也须返回 403 not_entitled。
	cntRec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:countTokens", kcHdr, map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
	})
	if cntRec.Code != http.StatusForbidden || !strings.Contains(cntRec.Body.String(), "not_entitled") || cntRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("unentitled countTokens: code=%d reqID=%q body=%s", cntRec.Code, cntRec.Header().Get("X-Tollarch-Request-Id"), cntRec.Body)
	}

	// 3. GET /v1beta/models 对未授权成员隐藏该模型。
	listRec := doGeminiReq(t, h, http.MethodGet, "/v1beta/models", kcHdr, nil)
	if listRec.Code != http.StatusOK || strings.Contains(listRec.Body.String(), "team-gemini") {
		t.Fatalf("unentitled list exposed model: code=%d body=%s", listRec.Code, listRec.Body)
	}
	if hits.Load() != 0 {
		t.Fatalf("unauthorized requests reached upstream %d times", hits.Load())
	}
}

func TestGeminiDuplicateJSONKeysSmugglingRejected(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	e := setup(t)
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-dup", "team-gemini", "gemini-2.5-flash", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	hdr := map[string]string{"X-Goog-Api-Key": "kb"}

	payloads := []struct {
		name string
		raw  string
	}{
		{"duplicate cachedContent", `{"cachedContent":"cachedContents/secret","cachedContent":null,"contents":[]}`},
		{"duplicate nested fileData", `{"contents":[{"role":"user","parts":[{"fileData":{"fileUri":"files/1"},"fileData":null}]}]}`},
		{"duplicate tools", `{"tools":[{"googleSearch":{}}],"tools":[],"contents":[]}`},
		{"duplicate maxOutputTokens", `{"generationConfig":{"maxOutputTokens":65536,"maxOutputTokens":10},"contents":[]}`},
		{"duplicate candidateCount", `{"generationConfig":{"candidateCount":8,"candidateCount":1},"contents":[]}`},
		{"non-object root", `[{"contents":[]}]`},
		{"trailing token", `{"contents":[]}{}`},
	}
	for _, tc := range payloads {
		t.Run(tc.name, func(t *testing.T) {
			rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, tc.raw)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("code=%d reqID=%q body=%s", rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Body)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("duplicate-key payloads reached upstream %d times", hits.Load())
	}
}

func TestGeminiDeepS7ToolsModalitiesAndTraceability(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer up.Close()

	e := setup(t)
	ch := newGeminiTestChannel("gem-deep", "team-gemini", "gemini-2.5-flash", up.URL, 10)
	ch.InputModalities = []string{"text"}
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	hdr := map[string]string{"X-Goog-Api-Key": "kb"}

	cases := []struct {
		name     string
		body     map[string]any
		wantCode string
	}{
		{"explicit null cachedContent", map[string]any{"cachedContent": nil, "contents": []any{}}, "unsupported_model_input"},
		{"explicit null fileData", map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"fileData": nil}}}}}, "unsupported_model_input"},
		{"systemInstruction fileData", map[string]any{"systemInstruction": map[string]any{"parts": []any{map[string]any{"fileData": map[string]any{"fileUri": "files/1"}}}}, "contents": []any{}}, "unsupported_model_input"},
		{"system_instruction file_data", map[string]any{"system_instruction": map[string]any{"parts": []any{map[string]any{"file_data": map[string]any{"file_uri": "files/1"}}}}}, "unsupported_model_input"},
		{"functionResponse parts fileData", map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "f", "parts": []any{map[string]any{"fileData": map[string]any{"fileUri": "files/2"}}}}}}}}}, "unsupported_model_input"},
		{"tools fileSearch", map[string]any{"tools": []any{map[string]any{"fileSearch": map[string]any{}}}, "contents": []any{}}, "unsupported_model_input"},
		{"tools file_search", map[string]any{"tools": []any{map[string]any{"file_search": map[string]any{}}}, "contents": []any{}}, "unsupported_model_input"},
		{"tools retrieval", map[string]any{"tools": []any{map[string]any{"retrieval": map[string]any{}}}, "contents": []any{}}, "unsupported_model_input"},
		{"tools empty object", map[string]any{"tools": []any{map[string]any{}}, "contents": []any{}}, "unsupported_model_input"},
		{"systemInstruction inlineData image without contents", map[string]any{"systemInstruction": map[string]any{"parts": []any{map[string]any{"inlineData": map[string]any{"mimeType": "image/png", "data": "iVBORw0KGgo="}}}}}, "image_input_disabled"},
		{"function_response inline_data image", map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"function_response": map[string]any{"name": "f", "parts": []any{map[string]any{"inline_data": map[string]any{"mime_type": "image/jpeg", "data": "/9j/4AAQ"}}}}}}}}}, "image_input_disabled"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, tc.body)
			reqID := rec.Header().Get("X-Tollarch-Request-Id")
			if rec.Code != http.StatusBadRequest || reqID == "" || !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("code=%d reqID=%q wantCode=%q body=%s", rec.Code, reqID, tc.wantCode, rec.Body)
			}
			// 确认 S7/模态拒绝经共享流水线写入账本，可通过 X-Tollarch-Request-Id 追溯（INV-01 / INV-05）。
			e.g.Bus.Wait()
			row := waitForAuditRow(t, e, reqID)
			if row.RequestID != reqID || row.Status != "error" {
				t.Fatalf("untraceable rejection row: %+v", row)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("deep S7/modality rejections reached upstream %d times", hits.Load())
	}
}

func TestGeminiSnakeCaseNoReplayAndSessionPinRoundtrip(t *testing.T) {
	var pHits, sHits atomic.Int32
	pSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pHits.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["tools"] != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"code":429,"message":"busy"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"primary pinned reply"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4}}`))
	}))
	defer pSrv.Close()
	sSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		sHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"standby reply"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":4}}`))
	}))
	defer sSrv.Close()

	e := setup(t)
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-p", "team-gemini", "gemini-2.5-flash", pSrv.URL, 20), true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-s", "team-gemini", "gemini-2.5-flash", sSrv.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	hdr := map[string]string{"X-Goog-Api-Key": "kb"}

	// 1. snake_case 托管工具在主备池遇 429 绝不重放。
	for _, toolKey := range []string{"google_search", "google_search_retrieval", "code_execution", "url_context"} {
		t.Run("hosted_"+toolKey, func(t *testing.T) {
			e.g.router().mu.Lock()
			clear(e.g.router().health)
			e.g.router().mu.Unlock()
			beforeP, beforeS := pHits.Load(), sHits.Load()
			rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, map[string]any{
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "search"}}}},
				"tools":    []any{map[string]any{toolKey: map[string]any{}}},
			})
			if rec.Code != http.StatusTooManyRequests || pHits.Load() != beforeP+1 || sHits.Load() != beforeS {
				t.Fatalf("%s replayed: code=%d primaryDelta=%d standbyDelta=%d", toolKey, rec.Code, pHits.Load()-beforeP, sHits.Load()-beforeS)
			}
		})
	}

	// 2. 重置路由冷却状态后先完成第 1 轮拿到 X-Tollarch-Session-Pin，再用 snake_case thought_signature 携带 pin 复盘成功。
	e.g.router().mu.Lock()
	clear(e.g.router().health)
	e.g.router().mu.Unlock()
	turn1 := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, map[string]any{
		"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "turn 1"}}}},
	})
	pin := turn1.Header().Get(sessionPinHeader)
	if turn1.Code != http.StatusOK || pin == "" {
		t.Fatalf("turn1 failed: code=%d pin=%q body=%s", turn1.Code, pin, turn1.Body)
	}

	// systemInstruction 与 functionResponse.parts 中的 thought_signature 无 pin 时均返回 400 session_pin_required。
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"thought_signature in system_instruction", map[string]any{
			"system_instruction": map[string]any{"parts": []any{map[string]any{"text": "sys", "thought_signature": "sig-1"}}},
			"contents":           []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "turn 2"}}}},
		}},
		{"thought_signature in functionResponse", map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"functionResponse": map[string]any{"name": "f", "parts": []any{map[string]any{"text": "r", "thought_signature": "sig-2"}}}}}}},
		}},
	} {
		rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, tc.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "session_pin_required") {
			t.Fatalf("%s: code=%d body=%s", tc.name, rec.Code, rec.Body)
		}
	}

	// 携带 X-Tollarch-Session-Pin 进行第 2 轮含 thought_signature 请求 -> 精准路由至原部署并成功。
	beforeP, beforeS := pHits.Load(), sHits.Load()
	turn2 := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent",
		map[string]string{"X-Goog-Api-Key": "kb", sessionPinHeader: pin},
		map[string]any{
			"contents": []any{
				map[string]any{"role": "model", "parts": []any{map[string]any{"text": "prior", "thought_signature": "sig-3"}}},
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": "continue"}}},
			},
		},
	)
	if turn2.Code != http.StatusOK || pHits.Load() != beforeP+1 || sHits.Load() != beforeS {
		t.Fatalf("pinned turn2 failed: code=%d pDelta=%d sDelta=%d body=%s", turn2.Code, pHits.Load()-beforeP, sHits.Load()-beforeS, turn2.Body)
	}
}

func TestGeminiQueryKeyMiddlewareStrictAltAndNoLogLeak(t *testing.T) {
	var logBuf bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	e := setup(t)
	h := e.requestHandler()
	const secret = "tla_never_log_or_redirect_secret"

	// 1. OPTIONS、// 路径规范化及 .. 归一化带 ?key= 均在 ServeMux 重定向前返回 400 + 请求 ID，且无 Location 与日志泄露。
	for _, tc := range []struct{ method, target string }{
		{http.MethodOptions, "/v1beta/models?key=" + secret},
		{http.MethodGet, "/v1beta//models?key=" + secret},
		{http.MethodPost, "/v1beta//models/team-gemini:generateContent?key=" + secret},
		{http.MethodGet, "/foo/../v1beta/models?key=" + secret},
		{"TRACE", "/v1beta/models?key=" + secret},
	} {
		rec := doGeminiReq(t, h, tc.method, tc.target, nil, nil)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" || rec.Header().Get("Location") != "" {
			t.Fatalf("%s %s: code=%d reqID=%q location=%q body=%s", tc.method, tc.target, rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Header().Get("Location"), rec.Body)
		}
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("response body leaked secret for %s %s", tc.method, tc.target)
		}
	}
	if strings.Contains(logBuf.String(), secret) {
		t.Fatalf("slog output leaked query secret: %s", logBuf.String())
	}

	// 2. 不带 ?key= 的 OPTIONS / 未枚举方法同样返回明确状态与 X-Tollarch-Request-Id。
	optRec := doGeminiReq(t, h, http.MethodOptions, "/v1beta/models", map[string]string{"X-Goog-Api-Key": "kb"}, nil)
	if optRec.Code != http.StatusMethodNotAllowed || optRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("OPTIONS /v1beta/models: code=%d reqID=%q", optRec.Code, optRec.Header().Get("X-Tollarch-Request-Id"))
	}
	traceRec := doGeminiReq(t, h, "TRACE", "/v1beta/models", nil, nil)
	if traceRec.Code != http.StatusMethodNotAllowed || traceRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("TRACE /v1beta/models: code=%d reqID=%q", traceRec.Code, traceRec.Header().Get("X-Tollarch-Request-Id"))
	}

	// 3. :streamGenerateContent 严格要求唯一 alt=sse，:generateContent/:countTokens 仅允许省略或唯一 alt=json。
	hdr := map[string]string{"X-Goog-Api-Key": "kb"}
	for _, target := range []string{
		"/v1beta/models/team-gemini:streamGenerateContent",
		"/v1beta/models/team-gemini:streamGenerateContent?alt=",
		"/v1beta/models/team-gemini:streamGenerateContent?alt=sse&alt=json",
		"/v1beta/models/team-gemini:streamGenerateContent?alt=sse&bad=%ZZ",
		"/v1beta/models/team-gemini:generateContent?alt=sse",
		"/v1beta/models/team-gemini:generateContent?alt=json&alt=json",
		"/v1beta/models/team-gemini:countTokens?alt=sse",
	} {
		rec := doGeminiReq(t, h, http.MethodPost, target, hdr, map[string]any{"contents": []any{}})
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("strict alt %s: code=%d reqID=%q body=%s", target, rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Body)
		}
	}
}

func TestGeminiUpstreamRedactionAndBodyLimit(t *testing.T) {
	var upstreamStatus atomic.Int32
	var hits atomic.Int32
	const upstreamLeak = "UPSTREAM_RAW_SECRET_BODY_SHOULD_NOT_LEAK"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(int(upstreamStatus.Load()))
		_, _ = fmt.Fprintf(w, `{"error":{"code":%d,"message":%q}}`, upstreamStatus.Load(), upstreamLeak)
	}))
	defer up.Close()

	e := setup(t)
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-err", "team-gemini", "gemini-2.5-flash", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()
	hdr := map[string]string{"X-Goog-Api-Key": "kb"}
	basic := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}}}

	// 1. 上游 401/403/404 在 :generateContent 与 :countTokens 均映射为 502 脱敏网关错误。
	for _, tc := range []struct {
		status   int
		wantCode string
	}{
		{http.StatusUnauthorized, "upstream_credential_rejected"},
		{http.StatusForbidden, "upstream_forbidden"},
		{http.StatusNotFound, "upstream_model_unavailable"},
	} {
		for _, action := range []string{"generateContent", "countTokens"} {
			t.Run(fmt.Sprintf("%s_%d", action, tc.status), func(t *testing.T) {
				e.g.router().mu.Lock()
				clear(e.g.router().health)
				clear(e.g.router().accountPauses)
				e.g.router().mu.Unlock()
				upstreamStatus.Store(int32(tc.status))
				rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:"+action, hdr, basic)
				if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), tc.wantCode) ||
					strings.Contains(rec.Body.String(), upstreamLeak) || rec.Header().Get("X-Tollarch-Request-Id") == "" {
					t.Fatalf("code=%d reqID=%q body=%s", rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Body)
				}
			})
		}
	}

	// 2. 超过 16 MiB 的请求体返回 413 request_too_large 且零出站。
	before := hits.Load()
	oversized := `{"contents":[{"role":"user","parts":[{"text":"` + strings.Repeat("a", 16<<20) + `"}]}]}`
	rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:generateContent", hdr, oversized)
	if rec.Code != http.StatusRequestEntityTooLarge || !strings.Contains(rec.Body.String(), "request_too_large") ||
		rec.Header().Get("X-Tollarch-Request-Id") == "" || hits.Load() != before {
		t.Fatalf("oversized body: code=%d hitsDelta=%d body=%s", rec.Code, hits.Load()-before, rec.Body)
	}
}

func TestGeminiCountTokensNoLedgerPollutionAndModelRewrite(t *testing.T) {
	var observedModel string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			GenerateContentRequest struct {
				Model string `json:"model"`
			} `json:"generateContentRequest"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		observedModel = body.GenerateContentRequest.Model
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"totalTokens":19}`))
	}))
	defer up.Close()

	e := setup(t)
	e.g.Ledger.AttachStore(e.g.Access.SQLiteStore())
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem-cnt", "team-gemini", "gemini-2.5-pro-exp", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	h := e.requestHandler()

	rec := doGeminiReq(t, h, http.MethodPost, "/v1beta/models/team-gemini:countTokens",
		map[string]string{"X-Goog-Api-Key": "kb"},
		map[string]any{
			"generateContentRequest": map[string]any{
				"model":    "models/team-gemini",
				"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "count me"}}}},
			},
		},
	)
	if rec.Code != http.StatusOK || rec.Header().Get("X-Tollarch-Request-Id") == "" || !strings.Contains(rec.Body.String(), `"totalTokens":19`) {
		t.Fatalf("countTokens failed: code=%d reqID=%q body=%s", rec.Code, rec.Header().Get("X-Tollarch-Request-Id"), rec.Body)
	}
	// 确认嵌套 generateContentRequest.model 已重写对齐为上游模型名。
	if observedModel != "models/gemini-2.5-pro-exp" {
		t.Fatalf("upstream generateContentRequest.model = %q, want models/gemini-2.5-pro-exp", observedModel)
	}
	// 确认 :countTokens 不产生任何 model: 账本行（尤其不污染 CostPending == true）或 chat 指标。
	e.g.Bus.Wait()
	if rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10); len(rows) != 0 {
		t.Fatalf("countTokens polluted ledger with %d rows: %+v", len(rows), rows)
	}
	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mReq.RemoteAddr = "127.0.0.1:12345"
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if strings.Contains(mRec.Body.String(), `gen_ai_client_operation_duration_seconds_count{gen_ai_system="gemini"`) {
		t.Fatalf("countTokens polluted OTel chat metrics:\n%s", mRec.Body.String())
	}
}

// The limit of the body can fall between two tokens, where only the error of the
// reader says that the body is too large.
func TestGeminiBodyLimitBetweenTokens(t *testing.T) {
	const body = `{"contents":[{"role":"user","parts":[{"text":"a"},{"text":"b"}]}]}`
	for limit := 1; limit < len(body); limit++ {
		r := http.MaxBytesReader(httptest.NewRecorder(), io.NopCloser(strings.NewReader(body)), int64(limit))
		var large *http.MaxBytesError
		if _, err := decodeStrictJSON(r); !errors.As(err, &large) {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}
