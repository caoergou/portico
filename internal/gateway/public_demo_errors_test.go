package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPublicDemoTrialBodyLimit(t *testing.T) {
	e := setup(t)
	_, hits := addPoolDeployment(t, e, "sample", chatAPI, 10, poolReply(chatAPI))
	statsSession(t, e)
	e.g.PublicDemo = &PublicDemo{}
	h := e.g.Handler()
	login := httptest.NewRecorder()
	setSession(e.g, login, "bob", time.Hour)
	const limit = 256 << 10
	const valid = `{"model":"pool","prompt":"hello"}`
	large := valid + strings.Repeat(" ", limit+1-len(valid))
	for _, tc := range []struct {
		name, body, lang, want string
		stream                 bool
		status                 int
	}{
		{"large prompt", `{"model":"pool","prompt":"` + strings.Repeat("x", limit) + `"}`, "en", "Shorten", false, 413},
		{"chunked with trailing spaces", large, "zh-CN", "缩短输入", true, 413},
		{"invalid oversized", strings.Repeat("z", limit+1), "en", "Shorten", false, 413},
		{"invalid oversized chunked", strings.Repeat("z", limit+1), "en", "Shorten", true, 413},
		{"prompt limit", `{"model":"mock/echo","prompt":"` + strings.Repeat("x", 4097) + `"}`, "en", "prompt exceeds smoke test limit", false, 400},
		{"at limit", "{}" + strings.Repeat(" ", limit-2), "en", "model is required", false, 400},
		{"invalid JSON", "{", "en", "invalid request body", false, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/portal/api/try", strings.NewReader(tc.body))
			r.Header.Set("Origin", e.g.Cfg.PublicURL)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Accept-Language", tc.lang)
			r.AddCookie(login.Result().Cookies()[0])
			if tc.stream {
				r.ContentLength = -1
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if tc.status == 413 {
				readActionable(t, w, tc.status, "request_too_large")
				if w.Header().Get(retryHeader) != "false" {
					t.Errorf("retry: %v", w.Header())
				}
			}
			var result struct{ OK *bool }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.OK == nil || *result.OK ||
				w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
			}
		})
	}
	t.Run("origin checked before size", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/portal/api/try", strings.NewReader(large))
		r.AddCookie(login.Result().Cookies()[0])
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://other.example.test")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("cross-origin trial: %d %s", w.Code, w.Body)
		}
	})
	if hits.Load() != 0 {
		t.Fatalf("upstream received %d trials", hits.Load())
	}
}

func TestPublicDemoGeminiHint(t *testing.T) {
	e := setup(t)
	_, hits := addPoolDeployment(t, e, "sample", chatAPI, 10, poolReply(chatAPI))
	e.g.PublicDemo = &PublicDemo{}
	h := e.g.Handler()
	for _, tc := range []struct{ method, path, lang, want string }{
		{"GET", "/v1beta/models", "en", "local demo"},
		{"POST", "/v1beta/models/pool:generateContent", "zh-CN", "本地演示"},
		{"POST", "/v1beta/models/pool:streamGenerateContent?alt=sse", "en", "local demo"},
	} {
		t.Run(strings.TrimPrefix(tc.path, "/"), func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			r.Header.Set("Accept-Language", tc.lang)
			r.Header.Set("x-goog-api-key", "kb")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			body := readActionable(t, w, http.StatusForbidden, demoUnavailable)
			hint := body["next_step"].(string)
			if !strings.Contains(body["message"].(string), "/v1beta/") ||
				!strings.Contains(hint, "/v1/models") || !strings.Contains(hint, "/v1/chat/completions") ||
				!strings.Contains(hint, tc.want) || w.Header().Get(retryHeader) != "false" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%v %s", w.Header(), w.Body)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream received %d Gemini requests", hits.Load())
	}
}
