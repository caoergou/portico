package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

func newAudioTestEnv(t *testing.T, plugins []*manifest.Manifest) (*httptest.Server, *Gateway, *meter.Ledger) {
	t.Helper()
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })

	cfg := &config.Config{
		Listen: ":0",
		Users: map[string]config.User{
			"alice": {Groups: []string{"audio-users"}},
			"bob":   {Groups: []string{"no-audio"}},
		},
		Keys: []config.Key{
			{Name: "alice-key", User: "alice", Key: "pk-alice-audio"},
			{Name: "bob-key", User: "bob", Key: "pk-bob-no-audio"},
		},
		Groups: map[string]config.Group{
			"audio-users": {Allow: []string{"model:openai/whisper-1", "model:openai/tts-1", "model:mock/whisper-1"}},
			"no-audio":    {Allow: []string{"model:other/chat"}},
		},
	}

	g := New(cfg, plugins, ledger, catalog.New())
	t.Cleanup(g.Bus.Wait)
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	return srv, g, ledger
}

func makeMultipartBody(t *testing.T, fields map[string]string, fileField, fileName string, fileData []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatalf("WriteField(%s): %v", k, err)
		}
	}
	if fileField != "" {
		pw, err := mw.CreateFormFile(fileField, fileName)
		if err != nil {
			t.Fatalf("CreateFormFile: %v", err)
		}
		if _, err := pw.Write(fileData); err != nil {
			t.Fatalf("Write fileData: %v", err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("multipart Close: %v", err)
	}
	return buf.Bytes(), mw.FormDataContentType()
}

func findLedgerDim(t *testing.T, g *Gateway, ledger *meter.Ledger, requestID, dimName string) (meter.Dim, bool) {
	t.Helper()
	g.Bus.Wait()
	rows, err := ledger.Recent("", 50)
	if err != nil {
		t.Fatalf("ledger.Recent: %v", err)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if requestID != "" && r.RequestID != requestID {
			continue
		}
		for _, d := range r.Dims {
			if d.Dim == dimName {
				return d, true
			}
		}
	}
	return meter.Dim{}, false
}

func TestAudioTranscriptionPassThroughAndDurationMetering(t *testing.T) {
	var (
		gotPath     string
		gotModel    string
		gotLanguage string
		gotPrompt   string
		gotFileName string
		gotFileData []byte
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			t.Errorf("upstream ParseMultipartForm: %v", err)
			http.Error(w, "bad multipart", http.StatusBadRequest)
			return
		}
		gotModel = r.FormValue("model")
		gotLanguage = r.FormValue("language")
		gotPrompt = r.FormValue("prompt")
		f, fh, err := r.FormFile("file")
		if err != nil {
			t.Errorf("upstream FormFile: %v", err)
			http.Error(w, "missing file", http.StatusBadRequest)
			return
		}
		defer f.Close()
		gotFileName = fh.Filename
		gotFileData, _ = io.ReadAll(f)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"text":"hello tollarch audio","duration":12.5}`))
	}))
	defer upstream.Close()

	m := &manifest.Manifest{
		ID:       "model-openai-audio",
		Kind:     manifest.KindModel,
		Name:     "OpenAI Audio",
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"whisper-1"},
		Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL + "/v1"},
	}
	srv, g, ledger := newAudioTestEnv(t, []*manifest.Manifest{m})

	audioPayload := []byte("RIFFmock-wav-bytes")
	body, ct := makeMultipartBody(t, map[string]string{
		"model":           "openai/whisper-1",
		"language":        "en",
		"prompt":          "tollarch test",
		"response_format": "verbose_json",
	}, "file", "meeting.wav", audioPayload)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/transcriptions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer pk-alice-audio")
	req.Header.Set("Content-Type", ct)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST transcriptions: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, b)
	}
	reqID := resp.Header.Get("X-Tollarch-Request-Id")
	if reqID == "" {
		t.Fatalf("missing X-Tollarch-Request-Id header")
	}
	rawResp, _ := io.ReadAll(resp.Body)
	if string(rawResp) != `{"text":"hello tollarch audio","duration":12.5}` {
		t.Fatalf("response mismatch: %s", rawResp)
	}
	if gotPath != "/v1/audio/transcriptions" {
		t.Fatalf("upstream path = %q, want /v1/audio/transcriptions", gotPath)
	}
	if gotModel != "whisper-1" {
		t.Fatalf("upstream model = %q, want whisper-1", gotModel)
	}
	if gotLanguage != "en" || gotPrompt != "tollarch test" {
		t.Fatalf("upstream fields mismatch: language=%q prompt=%q", gotLanguage, gotPrompt)
	}
	if gotFileName != "meeting.wav" || !bytes.Equal(gotFileData, audioPayload) {
		t.Fatalf("upstream file mismatch: name=%q len=%d", gotFileName, len(gotFileData))
	}
	dim, ok := findLedgerDim(t, g, ledger, reqID, "audio_seconds")
	if !ok || dim.Quantity != 12.5 {
		t.Fatalf("ledger audio_seconds = %+v (found=%v), want 12.5", dim, ok)
	}
}

func TestAudioTranslationPassThroughAndDurationMetering(t *testing.T) {
	var gotPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"text":"translated to english","duration":8.25}`))
	}))
	defer upstream.Close()

	m := &manifest.Manifest{
		ID:       "model-openai-audio",
		Kind:     manifest.KindModel,
		Name:     "OpenAI Audio",
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"whisper-1"},
		Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL},
	}
	srv, g, ledger := newAudioTestEnv(t, []*manifest.Manifest{m})

	body, ct := makeMultipartBody(t, map[string]string{
		"model": "openai/whisper-1",
	}, "file", "clip.mp3", []byte("ID3mock-mp3-bytes"))

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/translations", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer pk-alice-audio")
	req.Header.Set("Content-Type", ct)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST translations: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, b)
	}
	if gotPath != "/v1/audio/translations" {
		t.Fatalf("upstream path = %q, want /v1/audio/translations", gotPath)
	}
	rawResp, _ := io.ReadAll(resp.Body)
	if string(rawResp) != `{"text":"translated to english","duration":8.25}` {
		t.Fatalf("response mismatch: %s", rawResp)
	}
	reqID := resp.Header.Get("X-Tollarch-Request-Id")
	dim, ok := findLedgerDim(t, g, ledger, reqID, "audio_seconds")
	if !ok || dim.Quantity != 8.25 {
		t.Fatalf("ledger audio_seconds = %+v (found=%v), want 8.25", dim, ok)
	}
}

func TestAudioSpeechStreamingAndCharacterMetering(t *testing.T) {
	var (
		gotPath  string
		gotModel string
		gotVoice string
	)
	chunks := []string{"chunk-one-", "chunk-two-", "chunk-three"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		var payload map[string]any
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		gotModel, _ = payload["model"].(string)
		gotVoice, _ = payload["voice"].(string)

		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		flusher, _ := w.(http.Flusher)
		for _, ch := range chunks {
			_, _ = w.Write([]byte(ch))
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer upstream.Close()

	m := &manifest.Manifest{
		ID:       "model-openai-tts",
		Kind:     manifest.KindModel,
		Name:     "OpenAI TTS",
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"tts-1"},
		Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL + "/v1"},
	}
	srv, g, ledger := newAudioTestEnv(t, []*manifest.Manifest{m})

	inputText := "你好, Tollarch!"
	wantChars := float64(utf8.RuneCountInString(inputText))
	reqPayload, _ := json.Marshal(map[string]any{
		"model":           "openai/tts-1",
		"input":           inputText,
		"voice":           "alloy",
		"response_format": "mp3",
	})

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/speech", bytes.NewReader(reqPayload))
	req.Header.Set("Authorization", "Bearer pk-alice-audio")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST speech: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 200; body=%s", resp.StatusCode, b)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("Content-Type = %q, want audio/mpeg", ct)
	}
	audioOut, _ := io.ReadAll(resp.Body)
	if string(audioOut) != strings.Join(chunks, "") {
		t.Fatalf("streamed audio = %q, want %q", audioOut, strings.Join(chunks, ""))
	}
	if gotPath != "/v1/audio/speech" || gotModel != "tts-1" || gotVoice != "alloy" {
		t.Fatalf("upstream got path=%q model=%q voice=%q", gotPath, gotModel, gotVoice)
	}
	reqID := resp.Header.Get("X-Tollarch-Request-Id")
	dim, ok := findLedgerDim(t, g, ledger, reqID, "characters")
	if !ok || dim.Quantity != wantChars {
		t.Fatalf("ledger characters = %+v (found=%v), want %v", dim, ok, wantChars)
	}
}

func TestAudioOversizedUploadRejectedBeforeEgress(t *testing.T) {
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	prev := maxAudioUploadBytes
	maxAudioUploadBytes = 512
	t.Cleanup(func() { maxAudioUploadBytes = prev })

	m := &manifest.Manifest{
		ID:       "model-openai-audio",
		Kind:     manifest.KindModel,
		Name:     "OpenAI Audio",
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"whisper-1"},
		Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL},
	}
	srv, _, _ := newAudioTestEnv(t, []*manifest.Manifest{m})

	oversized := bytes.Repeat([]byte("a"), 2048)
	body, ct := makeMultipartBody(t, map[string]string{
		"model": "openai/whisper-1",
	}, "file", "huge.wav", oversized)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/transcriptions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer pk-alice-audio")
	req.Header.Set("Content-Type", ct)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST oversized transcription: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, want 413; body=%s", resp.StatusCode, b)
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream was hit %d times on oversized upload, want 0", hits.Load())
	}
}

// The form is complete, the announced body is not: the provider is not called.
func TestIncompleteAudioUploadIsNotSent(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"text":"hi","duration":1}`)
	}))
	defer upstream.Close()
	srv, g, ledger := newAudioTestEnv(t, []*manifest.Manifest{{
		ID: "model-openai-audio", Kind: manifest.KindModel, Name: "OpenAI Audio", Catalog: &manifest.Catalog{Provider: "openai"},
		Models: []string{"whisper-1"}, Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL + "/v1"},
	}})
	form, ct := makeMultipartBody(t, map[string]string{"model": "openai/whisper-1"}, "file", "a.wav", []byte("RIFFmock"))
	for _, tc := range []struct {
		name       string
		body       io.Reader
		status     int
		calls      int32
		wantRecord string
	}{
		{"complete", bytes.NewReader(form), http.StatusOK, 1, ""},
		{"the rest is missing", io.MultiReader(bytes.NewReader(form), iotest.ErrReader(io.ErrUnexpectedEOF)), http.StatusRequestTimeout, 0, errUploadStopped.Error()},
		{"stops in the file", io.MultiReader(bytes.NewReader(form[:len(form)-40]), iotest.ErrReader(io.ErrUnexpectedEOF)), http.StatusRequestTimeout, 0, errUploadStopped.Error()},
		{"more than the limit behind the form", io.MultiReader(bytes.NewReader(form), io.LimitReader(zeros{}, maxAudioUploadBytes)), http.StatusRequestEntityTooLarge, 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls.Store(0)
			before, _ := ledger.Recent("alice", 50)
			r := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", tc.body)
			r.Header.Set("Authorization", "Bearer pk-alice-audio")
			r.Header.Set("Content-Type", ct)
			w := httptest.NewRecorder()
			srv.Config.Handler.ServeHTTP(w, r)
			g.Bus.Wait()
			if w.Code != tc.status || calls.Load() != tc.calls {
				t.Fatalf("%d after %d calls: %s", w.Code, calls.Load(), w.Body)
			}
			after, _ := ledger.Recent("alice", 50)
			if tc.wantRecord != "" && (len(after) != len(before)+1 || !slices.ContainsFunc(after, func(row meter.Row) bool { return row.Error == tc.wantRecord })) {
				t.Fatalf("records %+v", after)
			}
		})
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestAudioAuthAndModelGrants(t *testing.T) {
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"text":"ok"}`))
	}))
	defer upstream.Close()

	m := &manifest.Manifest{
		ID:       "model-openai-audio",
		Kind:     manifest.KindModel,
		Name:     "OpenAI Audio",
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"whisper-1"},
		Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL},
	}
	srv, _, _ := newAudioTestEnv(t, []*manifest.Manifest{m})

	body, ct := makeMultipartBody(t, map[string]string{
		"model": "openai/whisper-1",
	}, "file", "sample.wav", []byte("RIFFdata"))

	cases := []struct {
		name string
		auth string
		want int
	}{
		{name: "missing key", auth: "", want: http.StatusUnauthorized},
		{name: "invalid key", auth: "Bearer pk-invalid", want: http.StatusUnauthorized},
		{name: "missing model grant", auth: "Bearer pk-bob-no-audio", want: http.StatusForbidden},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/transcriptions", bytes.NewReader(body))
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			req.Header.Set("Content-Type", ct)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("do request: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tc.want {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d, want %d; body=%s", resp.StatusCode, tc.want, b)
			}
		})
	}
	if hits.Load() != 0 {
		t.Fatalf("upstream hit %d times on unauthorized/ungranted requests, want 0", hits.Load())
	}
}

func TestAudioUpstreamErrorRedaction(t *testing.T) {
	const leakedSecret = "sk-upstream-super-secret-value"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid api key ` + leakedSecret + `"}}`))
	}))
	defer upstream.Close()

	m := &manifest.Manifest{
		ID:       "model-openai-audio",
		Kind:     manifest.KindModel,
		Name:     "OpenAI Audio",
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"whisper-1"},
		Upstream: manifest.Upstream{Protocol: "openai", URL: upstream.URL},
	}
	srv, _, _ := newAudioTestEnv(t, []*manifest.Manifest{m})

	body, ct := makeMultipartBody(t, map[string]string{
		"model": "openai/whisper-1",
	}, "file", "sample.wav", []byte("RIFFdata"))

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/transcriptions", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer pk-alice-audio")
	req.Header.Set("Content-Type", ct)

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	rawResp, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502; body=%s", resp.StatusCode, rawResp)
	}
	if strings.Contains(string(rawResp), leakedSecret) {
		t.Fatalf("upstream secret leaked in response: %s", rawResp)
	}
}

func TestAudioSpeechManifestMeterPricingAndUpstreamAuth(t *testing.T) {
	t.Setenv("TOLLARCH_TEST_AUDIO_KEY", "sk-audio-bound-secret")
	var gotAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "audio/mpeg")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("mp3-bytes"))
	}))
	defer upstream.Close()

	envName := "TOLLARCH_TEST_AUDIO_KEY"
	m := &manifest.Manifest{
		ID:        "model-openai-tts",
		Kind:      manifest.KindModel,
		Name:      "OpenAI TTS",
		Catalog:   &manifest.Catalog{Provider: "openai"},
		Models:    []string{"tts-1"},
		APIKeyEnv: &envName,
		Upstream:  manifest.Upstream{Protocol: "openai", URL: upstream.URL + "/v1"},
		Meter: []manifest.MeterDim{
			{
				Dim:   "characters",
				Price: manifest.Price{Currency: "USD", PerUnit: 0.000015},
			},
		},
	}
	srv, g, ledger := newAudioTestEnv(t, []*manifest.Manifest{m})

	reqPayload, _ := json.Marshal(map[string]any{
		"model": "openai/tts-1",
		"input": "ten-chars!",
		"voice": "alloy",
	})
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/audio/speech", bytes.NewReader(reqPayload))
	req.Header.Set("Authorization", "Bearer pk-alice-audio")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST speech: %v", err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	srv.Close()
	g.Bus.Wait()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if gotAuth != "Bearer sk-audio-bound-secret" {
		t.Fatalf("expected bound upstream Authorization header, got %q", gotAuth)
	}
	rows, err := ledger.Recent("alice", 5)
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 ledger row, got %d (err=%v)", len(rows), err)
	}
	if rows[0].CostPending || rows[0].Microdollars == nil || *rows[0].Microdollars != 150 || rows[0].Currency != "USD" {
		t.Fatalf("expected settled 150 microdollars USD, got pending=%v micros=%v cur=%q", rows[0].CostPending, rows[0].Microdollars, rows[0].Currency)
	}
}
