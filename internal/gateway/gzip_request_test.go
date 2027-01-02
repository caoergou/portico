package gateway

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func randomAlphaNum(n int) []byte {
	out := make([]byte, n)
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	var state uint64 = 0x9e3779b97f4a7c15
	for i := range out {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		out[i] = alphabet[state%uint64(len(alphabet))]
	}
	return out
}

func jsonWithInput(prefix, content, suffix string) []byte {
	var b bytes.Buffer
	b.Grow(len(prefix) + len(content) + len(suffix))
	b.WriteString(prefix)
	b.WriteString(content)
	b.WriteString(suffix)
	return b.Bytes()
}

func sendEncoded(h http.Handler, method, path string, headers map[string][]string, body []byte) *httptest.ResponseRecorder {
	var r io.Reader = bytes.NewReader(body)
	if body == nil {
		r = http.NoBody
	}
	req := httptest.NewRequest(method, path, r)
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func assertNoGzipLeak(t *testing.T, body string) {
	t.Helper()
	lower := strings.ToLower(body)
	for _, needle := range []string{"gzip:", "flate:", "unexpected eof", "invalid header", "invalid checksum"} {
		if strings.Contains(lower, needle) {
			t.Fatalf("response leaked internal decompression error %q: %s", needle, body)
		}
	}
}

func assertAnthropicEnvelope(t *testing.T, raw []byte) {
	t.Helper()
	var env struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &env); err != nil || env.Type != "error" {
		t.Fatalf("expected Anthropic error envelope with top-level type=error, got %s", string(raw))
	}
}

func newGzipTestEnv(t *testing.T) (*env, *atomic.Int32, func() ([]byte, string)) {
	t.Helper()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	catalogTestSealKey(t)

	var mu sync.Mutex
	var lastBody []byte
	var lastContentEncoding string
	record := func(r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastBody = raw
		lastContentEncoding = r.Header.Get("Content-Encoding")
		mu.Unlock()
	}
	getLast := func() ([]byte, string) {
		mu.Lock()
		defer mu.Unlock()
		return append([]byte(nil), lastBody...), lastContentEncoding
	}

	hits := addSupplierTestRoute(t, e, "gz-chat", "vendor-gz", "gz-model", "gz-up", chatAPI, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/embeddings":
			_, _ = io.WriteString(w, `{"object":"list","model":"gz-up","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`)
		case "/v1/rerank":
			_, _ = io.WriteString(w, `{"id":"rk-1","results":[{"index":0,"relevance_score":0.9,"document":{"text":"doc"}}],"meta":{"tokens":{"input_tokens":5}}}`)
		default:
			_, _ = io.WriteString(w, `{"id":"c_gz","object":"chat.completion","model":"gz-up","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"decision\":\"yes\",\"confidence\":0.9,\"rationale\":\"ok\"}"}}],"usage":{"prompt_tokens":8,"completion_tokens":4}}`)
		}
	})
	addSupplierTestRoute(t, e, "gz-msg", "vendor-msg", "gz-msg-model", "gz-msg-up", messagesAPI, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/count_tokens") {
			_, _ = io.WriteString(w, `{"input_tokens":12}`)
			return
		}
		_, _ = io.WriteString(w, `{"id":"msg_gz","type":"message","role":"assistant","model":"gz-msg-up","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":8,"output_tokens":4}}`)
	})
	addSupplierTestRoute(t, e, "gz-resp", "vendor-resp", "gz-resp-model", "gz-resp-up", responsesAPI, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp_gz","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":8,"output_tokens":4}}`)
	})
	addSupplierTestRoute(t, e, "gz-gem", "vendor-gem", "gz-gem-model", "gz-gem-up", geminiAPI, func(w http.ResponseWriter, r *http.Request) {
		record(r)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"ok"}]}}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":4}}`)
	})
	return e, hits, getLast
}

func TestGzipValidEncodingsAllRoutesAndWireMetering(t *testing.T) {
	e, _, getLast := newGzipTestEnv(t)
	h := e.requestHandler()

	var logBuf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, nil)))
	defer slog.SetDefault(old)

	routes := []struct {
		name, path, marker string
		body               string
		headers            map[string][]string
	}{
		{"chat", "/v1/chat/completions", "marker-chat-gz", `{"model":"gz-model","messages":[{"role":"user","content":"` + strings.Repeat("marker-chat-gz ", 200) + `"}]}`, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"responses", "/v1/responses", "marker-resp-gz", `{"model":"gz-resp-model","input":"` + strings.Repeat("marker-resp-gz ", 200) + `"}`, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"messages", "/v1/messages", "marker-msg-gz", `{"model":"gz-msg-model","max_tokens":32,"messages":[{"role":"user","content":"` + strings.Repeat("marker-msg-gz ", 200) + `"}]}`, map[string][]string{"x-api-key": {"kb"}, "anthropic-version": {"2023-06-01"}}},
		{"count_tokens", "/v1/messages/count_tokens", "marker-ct-gz", `{"model":"gz-msg-model","messages":[{"role":"user","content":"` + strings.Repeat("marker-ct-gz ", 200) + `"}]}`, map[string][]string{"x-api-key": {"kb"}, "anthropic-version": {"2023-06-01"}}},
		{"embeddings", "/v1/embeddings", "marker-emb-gz", `{"model":"gz-model","input":"` + strings.Repeat("marker-emb-gz ", 200) + `"}`, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"rerank", "/v1/rerank", "marker-rk-gz", `{"model":"gz-model","query":"find","documents":["` + strings.Repeat("marker-rk-gz ", 200) + `"]}`, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"decisions", "/v1/decisions", "marker-dec-gz", `{"model":"gz-model","mode":"boolean","input":"` + strings.Repeat("marker-dec-gz ", 200) + `"}`, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"gemini", "/v1beta/models/gz-gem-model:generateContent", "marker-gem-gz", `{"contents":[{"role":"user","parts":[{"text":"` + strings.Repeat("marker-gem-gz ", 200) + `"}]}]}`, map[string][]string{"x-goog-api-key": {"kb"}}},
	}

	encodings := []struct {
		header string
		encode bool
	}{
		{"gzip", true},
		{"x-gzip", true},
		{"GZIP", true},
		{"identity", false},
	}

	for _, rt := range routes {
		for _, enc := range encodings {
			t.Run(rt.name+"/"+enc.header, func(t *testing.T) {
				payload := []byte(rt.body)
				wire := payload
				if enc.encode {
					wire = gzipBytes(t, payload)
					if len(wire) >= len(payload) {
						t.Fatalf("expected compressed wire (%d) < decoded (%d)", len(wire), len(payload))
					}
				}
				hdrs := map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {enc.header}}
				for k, v := range rt.headers {
					hdrs[k] = v
				}
				logBuf.Reset()
				w := sendEncoded(h, http.MethodPost, rt.path, hdrs, wire)
				e.g.Bus.Wait()
				if w.Code != http.StatusOK {
					t.Fatalf("%s (%s): got %d %s", rt.path, enc.header, w.Code, w.Body.String())
				}
				gotBody, gotEnc := getLast()
				if !strings.Contains(string(gotBody), rt.marker) {
					t.Fatalf("%s (%s): upstream did not receive decoded marker %q", rt.name, enc.header, rt.marker)
				}
				if gotEnc != "" {
					t.Fatalf("%s (%s): upstream received Content-Encoding %q, want empty", rt.name, enc.header, gotEnc)
				}
				if enc.encode && (rt.name == "chat" || rt.name == "messages") && (enc.header == "gzip" || enc.header == "x-gzip") {
					want := fmt.Sprintf("body_bytes=%d", len(wire))
					if !strings.Contains(logBuf.String(), want) {
						t.Fatalf("expected wire byte log %q, got %s", want, logBuf.String())
					}
					if strings.Contains(logBuf.String(), fmt.Sprintf("body_bytes=%d", len(payload))) {
						t.Fatalf("log recorded decoded bytes instead of wire bytes: %s", logBuf.String())
					}
				}
			})
		}
	}
}

func TestGzipSizeLimitsAndDecisionsAbove64KiB(t *testing.T) {
	e, hits, _ := newGzipTestEnv(t)
	h := e.requestHandler()

	// Decoded > 16 MiB with pseudo-random alphanumeric payload (ratio < 100:1, wire < 16 MiB).
	bigRand := string(randomAlphaNum((16 << 20) + 1024))
	for _, tc := range []struct {
		name, path string
		anthropic  bool
		headers    map[string][]string
		raw        []byte
	}{
		{
			name:      "chat_over_16MiB",
			path:      "/v1/chat/completions",
			anthropic: false,
			headers:   map[string][]string{"Authorization": {"Bearer kb"}},
			raw:       jsonWithInput(`{"model":"gz-model","messages":[{"role":"user","content":"`, bigRand, `"}]}`),
		},
		{
			name:      "messages_over_16MiB",
			path:      "/v1/messages",
			anthropic: true,
			headers:   map[string][]string{"x-api-key": {"kb"}, "anthropic-version": {"2023-06-01"}},
			raw:       jsonWithInput(`{"model":"gz-msg-model","max_tokens":16,"messages":[{"role":"user","content":"`, bigRand, `"}]}`),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gz := gzipBytes(t, tc.raw)
			if len(gz) >= 16<<20 {
				t.Fatalf("wire size %d must stay below 16 MiB to test decoded limit", len(gz))
			}
			hdrs := map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}
			for k, v := range tc.headers {
				hdrs[k] = v
			}
			w := sendEncoded(h, http.MethodPost, tc.path, hdrs, gz)
			readActionable(t, w, http.StatusRequestEntityTooLarge, "request_too_large")
			if w.Header().Get(retryHeader) != "false" {
				t.Fatalf("expected X-Should-Retry: false, got %v", w.Header())
			}
			if tc.anthropic {
				assertAnthropicEnvelope(t, w.Body.Bytes())
			}
		})
	}

	if hits.Load() != 0 {
		t.Fatalf("upstream called %d times on >16 MiB gzip", hits.Load())
	}

	// /v1/decisions: > 64 KiB on the wire and < 1 MiB decoded succeeds; > 1 MiB decoded (wire < 1 MiB) fails 413.
	t.Run("decisions_120KiB_succeeds", func(t *testing.T) {
		body := jsonWithInput(`{"model":"gz-model","mode":"boolean","input":"`, string(randomAlphaNum(120<<10)), `"}`)
		gz := gzipBytes(t, body)
		if len(gz) <= 64<<10 || len(gz) >= maxDecisionRequestBytes {
			t.Fatalf("wire size %d must be between 64 KiB and 1 MiB to prove bodyLimitForRequest", len(gz))
		}
		w := sendEncoded(h, http.MethodPost, "/v1/decisions", map[string][]string{
			"Authorization": {"Bearer kb"}, "Content-Type": {"application/json"}, "Content-Encoding": {"gzip"},
		}, gz)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 for 120 KiB /v1/decisions gzip, got %d %s", w.Code, w.Body.String())
		}
	})

	hitsBeforeOversize := hits.Load()
	t.Run("decisions_over_1MiB", func(t *testing.T) {
		body := jsonWithInput(`{"model":"gz-model","mode":"boolean","input":"`, string(randomAlphaNum(maxDecisionRequestBytes+1024)), `"}`)
		gz := gzipBytes(t, body)
		if len(gz) >= maxDecisionRequestBytes {
			t.Fatalf("wire size %d must stay below 1 MiB to test decoded limit", len(gz))
		}
		w := sendEncoded(h, http.MethodPost, "/v1/decisions", map[string][]string{
			"Authorization": {"Bearer kb"}, "Content-Type": {"application/json"}, "Content-Encoding": {"gzip"},
		}, gz)
		readActionable(t, w, http.StatusRequestEntityTooLarge, "request_too_large")
		if hits.Load() != hitsBeforeOversize {
			t.Fatalf("upstream called on oversized /v1/decisions")
		}
	})
}

func TestGzipZipBombAndSmallRepetitiveFloor(t *testing.T) {
	e, hits, _ := newGzipTestEnv(t)
	h := e.requestHandler()

	// Zip bomb: 512 KiB of spaces inside JSON compresses to < 2 KiB (> 250:1, above 64 KiB floor).
	bombBody := jsonWithInput(`{"model":"gz-model","messages":[{"role":"user","content":"`, strings.Repeat(" ", 512<<10), `"}]}`)
	bombGZ := gzipBytes(t, bombBody)
	if len(bombBody)/len(bombGZ) <= 100 {
		t.Fatalf("expected bomb ratio > 100:1, got decoded=%d wire=%d", len(bombBody), len(bombGZ))
	}

	for _, tc := range []struct {
		name, path string
		headers    map[string][]string
	}{
		{"chat", "/v1/chat/completions", map[string][]string{"Authorization": {"Bearer kb"}}},
		{"messages", "/v1/messages", map[string][]string{"x-api-key": {"kb"}, "anthropic-version": {"2023-06-01"}}},
		{"embeddings", "/v1/embeddings", map[string][]string{"Authorization": {"Bearer kb"}}},
		{"gemini", "/v1beta/models/gz-gem-model:generateContent", map[string][]string{"x-goog-api-key": {"kb"}}},
	} {
		t.Run("bomb/"+tc.name, func(t *testing.T) {
			hdrs := map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}
			for k, v := range tc.headers {
				hdrs[k] = v
			}
			w := sendEncoded(h, http.MethodPost, tc.path, hdrs, bombGZ)
			readActionable(t, w, http.StatusRequestEntityTooLarge, "request_too_large")
			if w.Header().Get(retryHeader) != "false" {
				t.Fatalf("expected X-Should-Retry: false, got %v", w.Header())
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream called %d times on zip bombs", hits.Load())
	}

	// Small repetitive legitimate payload (< 64 KiB decoded, ratio > 100:1) succeeds.
	smallBody := jsonWithInput(`{"model":"gz-model","messages":[{"role":"user","content":"`, strings.Repeat("a", 30<<10), `"}]}`)
	smallGZ := gzipBytes(t, smallBody)
	if len(smallBody) >= 64<<10 || len(smallBody)/len(smallGZ) <= 100 {
		t.Fatalf("expected < 64 KiB and > 100:1 ratio, got decoded=%d wire=%d", len(smallBody), len(smallGZ))
	}
	w := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization": {"Bearer kb"}, "Content-Type": {"application/json"}, "Content-Encoding": {"gzip"},
	}, smallGZ)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 for small repetitive gzip below 64 KiB floor, got %d %s", w.Code, w.Body.String())
	}
}

func TestGzipCorruptTruncatedAndBadCRC(t *testing.T) {
	e, hits, _ := newGzipTestEnv(t)
	h := e.requestHandler()

	valid := gzipBytes(t, []byte(`{"model":"gz-model","messages":[{"role":"user","content":"hello gzip"}]}`))
	badCRC := append([]byte(nil), valid...)
	// Flip a byte in the CRC32 trailer (last 8 bytes are CRC32 + ISIZE).
	badCRC[len(badCRC)-6] ^= 0xff

	truncated := valid[:len(valid)/2]
	cases := []struct {
		name string
		body []byte
	}{
		{"raw_non_gzip", []byte("not-gzip-at-all")},
		{"truncated", truncated},
		{"bad_crc", badCRC},
		{"empty_body", nil},
	}

	routes := []struct {
		name, path string
		anthropic  bool
		headers    map[string][]string
	}{
		{"chat", "/v1/chat/completions", false, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"messages", "/v1/messages", true, map[string][]string{"x-api-key": {"kb"}, "anthropic-version": {"2023-06-01"}}},
		{"embeddings", "/v1/embeddings", false, map[string][]string{"Authorization": {"Bearer kb"}}},
		{"gemini", "/v1beta/models/gz-gem-model:generateContent", false, map[string][]string{"x-goog-api-key": {"kb"}}},
	}

	for _, rt := range routes {
		for _, tc := range cases {
			t.Run(rt.name+"/"+tc.name, func(t *testing.T) {
				hdrs := map[string][]string{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}}
				for k, v := range rt.headers {
					hdrs[k] = v
				}
				w := sendEncoded(h, http.MethodPost, rt.path, hdrs, tc.body)
				readActionable(t, w, http.StatusBadRequest, "invalid_request")
				assertNoGzipLeak(t, w.Body.String())
				if rt.anthropic {
					assertAnthropicEnvelope(t, w.Body.Bytes())
				}
			})
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream called %d times on corrupt gzip", hits.Load())
	}
}

func TestGzipUnsupportedAndMalformedEncodings(t *testing.T) {
	e, hits, _ := newGzipTestEnv(t)
	h := e.requestHandler()

	badEncodings := []struct {
		name string
		vals []string
	}{
		{"br", []string{"br"}},
		{"zstd", []string{"zstd"}},
		{"deflate", []string{"deflate"}},
		{"stacked_gzip", []string{"gzip, gzip"}},
		{"gzip_identity", []string{"gzip, identity"}},
		{"identity_gzip", []string{"identity, gzip"}},
		{"trailing_comma", []string{"gzip,"}},
		{"leading_comma", []string{",gzip"}},
		{"double_comma", []string{"gzip,,gzip"}},
		{"empty_header", []string{""}},
		{"duplicate_headers", []string{"gzip", "gzip"}},
	}

	for _, enc := range badEncodings {
		for _, tc := range []struct {
			name, path, lang, wantSub string
			anthropic                 bool
			headers                   map[string][]string
		}{
			{"openai_en", "/v1/chat/completions", "en", "Content-Encoding", false, map[string][]string{"Authorization": {"Bearer kb"}}},
			{"anthropic_zh", "/v1/messages", "zh-CN", "不支持的 Content-Encoding", true, map[string][]string{"x-api-key": {"kb"}, "anthropic-version": {"2023-06-01"}}},
		} {
			t.Run(enc.name+"/"+tc.name, func(t *testing.T) {
				hdrs := map[string][]string{
					"Content-Type":     {"application/json"},
					"Content-Encoding": enc.vals,
					"Accept-Language":  {tc.lang},
				}
				for k, v := range tc.headers {
					hdrs[k] = v
				}
				w := sendEncoded(h, http.MethodPost, tc.path, hdrs, []byte(`{}`))
				errObj := readActionable(t, w, http.StatusUnsupportedMediaType, "unsupported_content_encoding")
				if w.Header().Get("Accept-Encoding") != "gzip" {
					t.Fatalf("expected Accept-Encoding: gzip, got %q", w.Header().Get("Accept-Encoding"))
				}
				if w.Header().Get(retryHeader) != "false" {
					t.Fatalf("expected X-Should-Retry: false, got %v", w.Header())
				}
				msg, _ := errObj["message"].(string)
				if !strings.Contains(msg, tc.wantSub) {
					t.Fatalf("expected %q in message %q", tc.wantSub, msg)
				}
				if tc.anthropic {
					assertAnthropicEnvelope(t, w.Body.Bytes())
				}
			})
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream called %d times on unsupported encodings", hits.Load())
	}
}

func TestGzipAuthOrderAndNonPostGemini(t *testing.T) {
	e, hits, _ := newGzipTestEnv(t)
	h := e.requestHandler()

	// Unauthenticated request with unsupported or corrupt encoding must return 401 first (INV-01).
	for _, enc := range []string{"br", "gzip"} {
		w := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
			"Content-Type":     {"application/json"},
			"Content-Encoding": {enc},
		}, []byte("not-gzip"))
		readActionable(t, w, http.StatusUnauthorized, "unauthenticated")
	}

	// Non-POST on /v1beta/models/* with Content-Encoding: br keeps returning 405 Allow: POST.
	w := sendEncoded(h, http.MethodGet, "/v1beta/models/gz-gem-model:generateContent", map[string][]string{
		"x-goog-api-key":   {"kb"},
		"Content-Encoding": {"br"},
	}, nil)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodPost {
		t.Fatalf("expected 405 Allow: POST, got %d Allow=%q body=%s", w.Code, w.Header().Get("Allow"), w.Body.String())
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream called %d times", hits.Load())
	}
}

func TestGzipPublicDemoDecodedLimit(t *testing.T) {
	e := setup(t)
	_, hits := addPoolDeployment(t, e, "sample", chatAPI, 10, poolReply(chatAPI))
	e.g.PublicDemo = &PublicDemo{}
	h := e.g.Handler()

	// Valid gzip below 256 KiB succeeds.
	small := gzipBytes(t, []byte(`{"model":"pool","messages":[{"role":"user","content":"hello demo gzip"}]}`))
	wOK := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization":    {"Bearer kb"},
		"Content-Type":     {"application/json"},
		"Content-Encoding": {"gzip"},
	}, small)
	if wOK.Code != http.StatusOK {
		t.Fatalf("expected 200 for small PublicDemo gzip, got %d %s", wOK.Code, wOK.Body.String())
	}

	hitsAfterOK := hits.Load()
	// Decoded 300 KiB with pseudo-random content (ratio < 100:1, wire < 256 KiB) fails 413.
	over := jsonWithInput(`{"model":"pool","messages":[{"role":"user","content":"`, string(randomAlphaNum(300<<10)), `"}]}`)
	overGZ := gzipBytes(t, over)
	if len(overGZ) >= publicDemoBodyBytes {
		t.Fatalf("wire size %d must stay below %d to test decoded limit", len(overGZ), publicDemoBodyBytes)
	}
	wBig := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization":    {"Bearer kb"},
		"Content-Type":     {"application/json"},
		"Content-Encoding": {"gzip"},
	}, overGZ)
	readActionable(t, wBig, http.StatusRequestEntityTooLarge, "request_too_large")
	if hits.Load() != hitsAfterOK {
		t.Fatalf("upstream called on oversized PublicDemo gzip")
	}

	// Exact 256 KiB decoded body (ratio < 100:1, wire < 256 KiB) succeeds.
	exactPrefix := `{"model":"pool","messages":[{"role":"user","content":"`
	exactSuffix := `"}]}`
	exactContent := string(randomAlphaNum(publicDemoBodyBytes - len(exactPrefix) - len(exactSuffix)))
	exactGZ := gzipBytes(t, jsonWithInput(exactPrefix, exactContent, exactSuffix))
	wExact := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization":    {"Bearer kb"},
		"Content-Type":     {"application/json"},
		"Content-Encoding": {"gzip"},
	}, exactGZ)
	if wExact.Code != http.StatusOK {
		t.Fatalf("expected 200 at exact 256 KiB PublicDemo decoded limit, got %d %s", wExact.Code, wExact.Body.String())
	}

	// Decoded 256 KiB + 1 byte returns 413 without calling upstream.
	hitsBeforePlusOne := hits.Load()
	plusOneGZ := gzipBytes(t, jsonWithInput(exactPrefix, exactContent+"x", exactSuffix))
	wPlusOne := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization":    {"Bearer kb"},
		"Content-Type":     {"application/json"},
		"Content-Encoding": {"gzip"},
	}, plusOneGZ)
	readActionable(t, wPlusOne, http.StatusRequestEntityTooLarge, "request_too_large")
	if hits.Load() != hitsBeforePlusOne {
		t.Fatalf("upstream called at PublicDemo decoded limit + 1")
	}

	// Wire body exceeding 256 KiB still surfaces as 413 (countingReader preserves MaxBytesError through gzip.Reader).
	wireOver := jsonWithInput(exactPrefix, string(randomAlphaNum(380<<10)), exactSuffix)
	wireOverGZ := gzipBytes(t, wireOver)
	if len(wireOverGZ) <= publicDemoBodyBytes {
		t.Fatalf("expected wireOverGZ (%d) > %d", len(wireOverGZ), publicDemoBodyBytes)
	}
	wWire := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization":    {"Bearer kb"},
		"Content-Type":     {"application/json"},
		"Content-Encoding": {"gzip"},
	}, wireOverGZ)
	readActionable(t, wWire, http.StatusRequestEntityTooLarge, "request_too_large")
	if hits.Load() != hitsBeforePlusOne {
		t.Fatalf("upstream called on PublicDemo wire-oversized gzip")
	}

	// Concurrent PublicDemo gzip requests must not race on the handler's limit parameter.
	t.Run("concurrent", func(t *testing.T) {
		var wg sync.WaitGroup
		errs := make(chan string, 4)
		for i := 0; i < 4; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
					"Authorization":    {"Bearer kb"},
					"Content-Type":     {"application/json"},
					"Content-Encoding": {"gzip"},
				}, small)
				if w.Code != http.StatusOK {
					errs <- fmt.Sprintf("concurrent PublicDemo gzip got %d %s", w.Code, w.Body.String())
				}
			}()
		}
		wg.Wait()
		close(errs)
		for msg := range errs {
			t.Fatal(msg)
		}
	})
}

func TestGzipIncompleteUploadReturns408(t *testing.T) {
	e := limitsFixture(t)
	pinPool(t, e, chatAPI)
	srv := httptest.NewUnstartedServer(e.g.Handler())
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()

	// Header stall: send only 4 bytes so gzip header never completes before ReadTimeout.
	t.Run("header_stall", func(t *testing.T) {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		full := gzipBytes(t, []byte(`{"model":"pool","messages":[{"role":"user","content":"hello slow gzip upload"}]}`))
		fmt.Fprintf(c, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer kb\r\nContent-Type: application/json\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n", len(full))
		_, _ = c.Write(full[:4])

		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		rec := httptest.NewRecorder()
		for k, vs := range resp.Header {
			for _, v := range vs {
				rec.Header().Add(k, v)
			}
		}
		rec.Code = resp.StatusCode
		_, _ = rec.Body.Write(raw)
		readActionable(t, rec, http.StatusRequestTimeout, "upload_incomplete")
		if rec.Header().Get(retryHeader) != "true" {
			t.Fatalf("expected X-Should-Retry: true, got %v", rec.Header())
		}
	})

	// Mid-body stall: send complete gzip header plus partial deflate payload, then stall.
	t.Run("mid_body_stall", func(t *testing.T) {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()

		full := gzipBytes(t, jsonWithInput(`{"model":"pool","messages":[{"role":"user","content":"`, string(randomAlphaNum(2048)), `"}]}`))
		if len(full) <= 24 {
			t.Fatalf("unexpectedly small gzip payload: %d", len(full))
		}
		fmt.Fprintf(c, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer kb\r\nContent-Type: application/json\r\nContent-Encoding: gzip\r\nContent-Length: %d\r\n\r\n", len(full))
		_, _ = c.Write(full[:20])

		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		rec := httptest.NewRecorder()
		for k, vs := range resp.Header {
			for _, v := range vs {
				rec.Header().Add(k, v)
			}
		}
		rec.Code = resp.StatusCode
		_, _ = rec.Body.Write(raw)
		readActionable(t, rec, http.StatusRequestTimeout, "upload_incomplete")
	})
}

func TestGzipMultiMemberTrailingAndReaderUnit(t *testing.T) {
	e, hits, _ := newGzipTestEnv(t)
	h := e.requestHandler()

	// Multi-member gzip bomb (two concatenated gzip streams whose combined ratio exceeds 100:1).
	part1 := gzipBytes(t, []byte(`{"model":"gz-model","messages":[{"role":"user","content":"`+strings.Repeat(" ", 260<<10)))
	part2 := gzipBytes(t, []byte(strings.Repeat(" ", 260<<10)+`"}]}`))
	multi := append(append([]byte(nil), part1...), part2...)
	wMulti := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization": {"Bearer kb"}, "Content-Type": {"application/json"}, "Content-Encoding": {"gzip"},
	}, multi)
	readActionable(t, wMulti, http.StatusRequestEntityTooLarge, "request_too_large")

	// Trailing zip bomb after valid JSON object must still be rejected with 413.
	validObj := []byte(`{"model":"gz-model","messages":[{"role":"user","content":"hi"}]}`)
	trailingBomb := gzipBytes(t, append(validObj, bytes.Repeat([]byte(" "), 512<<10)...))
	wTrailBomb := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization": {"Bearer kb"}, "Content-Type": {"application/json"}, "Content-Encoding": {"gzip"},
	}, trailingBomb)
	readActionable(t, wTrailBomb, http.StatusRequestEntityTooLarge, "request_too_large")

	// Trailing non-gzip garbage after a valid gzip member returns 400 without leaking Go error text.
	trailingGarbage := append(gzipBytes(t, validObj), []byte("not-a-second-member")...)
	wGarbage := sendEncoded(h, http.MethodPost, "/v1/chat/completions", map[string][]string{
		"Authorization": {"Bearer kb"}, "Content-Type": {"application/json"}, "Content-Encoding": {"gzip"},
	}, trailingGarbage)
	readActionable(t, wGarbage, http.StatusBadRequest, "invalid_request")
	assertNoGzipLeak(t, wGarbage.Body.String())
	if hits.Load() != 0 {
		t.Fatalf("upstream called %d times on multi-member/trailing rejects", hits.Load())
	}

	// Direct gzipBodyReader unit checks: Close() idempotency and Read after Close().
	rc := io.NopCloser(bytes.NewReader(gzipBytes(t, []byte("ok"))))
	gb := &gzipBodyReader{raw: rc, cr: &countingReader{r: rc}, limit: 1024}
	if err := gb.Close(); err != nil {
		t.Fatalf("first Close failed: %v", err)
	}
	if err := gb.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
	var buf [8]byte
	if _, err := gb.Read(buf[:]); err != http.ErrBodyReadAfterClose {
		t.Fatalf("Read after Close = %v, want http.ErrBodyReadAfterClose", err)
	}

	// Ceiling division rejects even 1 byte above exact 100:1 once decoded > 64 KiB.
	const wireCount = 1000
	exactOver := (wireCount * maxGzipExpansionRatio) + 1 // 100001 > 65536 and > 100*1000
	if !((exactOver > gzipRatioFloorBytes) && (exactOver+maxGzipExpansionRatio-1)/maxGzipExpansionRatio > wireCount) {
		t.Fatal("ceiling division check failed to flag 100001/1000")
	}
}
