package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

// checkRetryHeaders compares the header and finds contradictions: "false" with
// a time to come back means a limit of the caller that ends much later.
func checkRetryHeaders(t *testing.T, w *httptest.ResponseRecorder, want, retryAfter string) {
	t.Helper()
	got := strings.Join(w.Header().Values(retryHeader), ",")
	if got != want || w.Header().Get("Retry-After") != retryAfter {
		t.Fatalf("HTTP %d: X-Should-Retry %q and Retry-After %q, want %q and %q: %s", w.Code, got, w.Header().Get("Retry-After"), want, retryAfter, w.Body)
	}
}

// answer is a provider that always gives one failure.
func answer(status int, body string, header ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}
}

func hangUp(w http.ResponseWriter, _ *http.Request) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err == nil {
		_ = conn.Close()
	}
}

// refusedAddress has no server. The port of one that was closed can go to another
// test at once, and the system gives out no port this low.
func refusedAddress() string { return "http://127.0.0.1:1" }

var retryFormats = []struct {
	api        modelAPI
	path, body string
}{
	{chatAPI, "/v1/chat/completions", `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`},
	{messagesAPI, "/v1/messages", `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`},
	{responsesAPI, "/v1/responses", `{"model":"pool","max_output_tokens":32,"input":"hello"}`},
	{geminiAPI, "/v1beta/models/pool:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`},
}

func TestSQLiteCountTokensAcceptedWithoutCount(t *testing.T) {
	e := setup(t)
	_, first := addPoolDeployment(t, e, "count-unsupported", messagesAPI, 20, answer(http.StatusNotFound, `{}`))
	_, second := addPoolDeployment(t, e, "count-accepted", messagesAPI, 10,
		answer(http.StatusOK, `{"type":"message","usage":{"input_tokens":5,"output_tokens":1}}`, "Retry-After", "7"))
	_, third := addPoolDeployment(t, e, "count-unused", messagesAPI, 1, answer(http.StatusOK, `{"input_tokens":11}`))

	got := limitsResponse(e, "POST", "/v1/messages/count_tokens", "", "kb", `{"model":"pool","messages":[{"role":"user","content":"hi"}]}`)
	if first.Load() != 1 || second.Load() != 1 || third.Load() != 0 {
		t.Errorf("native calls: first=%d second=%d third=%d, want 1/1/0", first.Load(), second.Load(), third.Load())
	}
	if got.Code != http.StatusOK || got.Header().Get(tokenCountSourceHeader) != "estimate" || got.Header().Get("Warning") != tokenCountWarningValue {
		t.Errorf("want HTTP 200 estimate, got HTTP %d headers=%v body=%s", got.Code, got.Header(), got.Body)
	}
	checkRetryHeaders(t, got, "false", "")
}

func TestRetryHeaderSaysWhatTheProviderDid(t *testing.T) {
	const usage = `"usage":{"prompt_tokens":5,"completion_tokens":1,"input_tokens":5,"output_tokens":1},"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":1}`
	for _, tc := range []struct {
		name             string
		reply            http.HandlerFunc
		provider         map[modelAPI]string
		status           int
		want, retryAfter string
	}{
		{"rate limited", answer(429, `{"error":{"message":"busy"}}`, "Retry-After", "7"), nil, 429, "true", "7"},
		{"rate limited without a time", answer(429, `{"error":{"message":"busy"}}`), nil, 429, "true", ""},
		{"documented overload", nil, map[modelAPI]string{chatAPI: "openai", responsesAPI: "openai", messagesAPI: "anthropic"}, 0, "true", ""},
		{"not reached", nil, nil, 502, "true", ""},
		{"out of credit", answer(429, `{"error":{"code":"insufficient_quota"}}`), nil, 429, "", ""},
		{"key refused", answer(401, `{}`), nil, 502, "", ""},
		{"access refused", answer(403, `{}`), nil, 502, "", ""},
		{"model unknown", answer(404, `{}`), nil, 502, "", ""},
		{"timeout answer", answer(408, `{}`), nil, 408, "", ""},
		{"request refused", answer(400, `{"error":{"message":"bad"}}`, "Retry-After", "7"), nil, 400, "false", ""},
		{"rate limited but charged", answer(429, `{"error":{"message":"busy"},`+usage+`}`, "Retry-After", "7"), nil, 429, "false", ""},
		{"unclear server error", answer(500, `{"error":{"message":"x"}}`, "Retry-After", "7"), nil, 500, "false", ""},
		{"undocumented overload", answer(503, `{"error":{"message":"x"}}`, "Retry-After", "7"), nil, 503, "false", ""},
		{"connection lost", hangUp, nil, 502, "false", ""},
	} {
		for _, f := range retryFormats {
			if tc.provider != nil && tc.provider[f.api] == "" {
				continue
			}
			t.Run(tc.name+"/"+string(f.api), func(t *testing.T) {
				t.Parallel()
				e := setup(t)
				reply, status := tc.reply, tc.status
				if tc.provider != nil {
					reply, status = answer(503, openAIOverloaded), 503
					if f.api == messagesAPI {
						reply, status = answer(529, anthropicOverloaded), 529
					}
				}
				if reply == nil {
					reply = answer(200, `{}`)
				}
				addPoolDeployment(t, e, "a", f.api, 0, reply)
				if tc.name == "not reached" {
					retargetPool(t, e, "a", refusedAddress())
				}
				if tc.provider != nil {
					setRouteProvider(t, e, "a", tc.provider[f.api])
				}
				w := actionableRequest(e.requestHandler(), f.path, "kb", "en", f.body)
				if w.Code != status {
					t.Fatalf("HTTP %d, want %d: %s", w.Code, status, w.Body)
				}
				checkRetryHeaders(t, w, tc.want, tc.retryAfter)
			})
		}
	}
}

func retargetPool(t *testing.T, e *env, id, address string) {
	t.Helper()
	e.g.channels.mu.Lock()
	defer e.g.channels.mu.Unlock()
	rows := slices.Clone(e.g.channels.rows)
	for i := range rows {
		if rows[i].ID == id {
			old, err := url.Parse(rows[i].BaseURL)
			if err != nil {
				t.Fatal(err)
			}
			rows[i].BaseURL = address + old.Path
		}
	}
	e.g.channels.rows = rows
}

// The refusal of a later candidate must not hide that the first provider was
// only busy: the next request can be served by it.
func TestRetryHeaderAfterARefusedFallback(t *testing.T) {
	e := limitsFixture(t)
	busy := true
	slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		if busy {
			answer(429, `{"error":{"message":"busy"}}`, "Retry-After", "9")(w, r)
			return
		}
		poolReply(chatAPI)(w, r)
	})
	for _, name := range []string{"beta", "gamma"} {
		slotRoute(t, e, name, 1_000_000, poolReply(chatAPI))
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
	// The member may no longer spend anything on the second model.
	group := e.g.Cfg.Groups["eng"]
	group.Quota = map[string]map[string]float64{"model:managed/beta": {"input_tokens": 0}}
	e.g.Cfg.Groups["eng"] = group

	first := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 429)
	readActionable(t, first, 429, "quota_exhausted")
	checkRetryHeaders(t, first, "true", "9")

	// Now the first model rests, so nothing is sent at all.
	second := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 429)
	if second.Header().Get(retryHeader) != "true" || second.Header().Get("Retry-After") == "" || len(second.Header().Get("Retry-After")) > 1 {
		t.Fatalf("a resting route was not mentioned: %v", second.Header())
	}

	busy = false
	now := time.Now()
	e.g.SetRouterClock(func() time.Time { return now.Add(10 * time.Second) })
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
}

func TestRetryHeaderOfConfiguredProviders(t *testing.T) {
	for _, tc := range []struct {
		name             string
		reply            http.HandlerFunc
		status           int
		want, retryAfter string
	}{
		{"400", answer(400, `{"error":{}}`, "Retry-After", "7"), 400, "false", ""},
		{"429", answer(429, `{"error":{}}`, "Retry-After", "7"), 429, "true", "7"},
		// The gateway itself tries the next provider after these.
		{"500", answer(500, `{"error":{}}`), 500, "", ""},
		{"503", answer(503, `{"error":{}}`, "Retry-After", "7"), 503, "", "7"},
		{"connection lost", hangUp, 502, "false", ""},
		{"not reached", nil, 502, "true", ""},
	} {
		for _, profile := range []string{"demo", "selfhost"} {
			t.Run(profile+"/"+tc.name, func(t *testing.T) {
				up := httptest.NewServer(tc.reply)
				defer up.Close()
				address := up.URL
				if tc.reply == nil {
					address = refusedAddress()
				}
				g := staticGateway(t, profile, address)
				w := actionableRequest(g.Handler(), "/v1/chat/completions", "test-key", "en", `{"model":"upstream/test","messages":[{"role":"user","content":"hi"}]}`)
				if w.Code != tc.status {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				checkRetryHeaders(t, w, tc.want, tc.retryAfter)
			})
		}
	}
}

func staticGateway(t *testing.T, profile, address string) *Gateway {
	t.Helper()
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })
	cfg := &config.Config{
		Profile: profile,
		Users:   map[string]config.User{"tester": {Groups: []string{"eng"}}},
		Keys:    []config.Key{{Key: "test-key", User: "tester"}},
		Groups:  map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	}
	plugin := &manifest.Manifest{ID: "model-upstream", Kind: manifest.KindModel, Models: []string{"test"},
		Upstream: manifest.Upstream{URL: address, Protocol: string(chatAPI)}}
	g := New(cfg, []*manifest.Manifest{plugin}, ledger, catalog.New())
	t.Cleanup(g.Bus.Wait)
	return g
}

// Embeddings, rerank, audio and token counts run nothing twice, so an unclear
// outcome stays the client's choice, as before.
func TestRetryHeaderOfRequestsWithoutEffect(t *testing.T) {
	audio, contentType := makeMultipartBody(t, map[string]string{"model": "upstream/test"}, "file", "a.wav", []byte("RIFF"))
	for _, tc := range []struct {
		name             string
		reply            http.HandlerFunc
		want, retryAfter string
	}{
		{"429", answer(429, `{}`, "Retry-After", "7"), "true", "7"},
		{"429 with text", answer(429, `{}`, "Retry-After", "ask alice"), "true", ""},
		{"400", answer(400, `{}`), "", ""},
		{"401", answer(401, `{}`), "", ""},
		{"500", answer(500, `{}`), "", ""},
		{"connection lost", hangUp, "", ""},
		{"not reached", nil, "true", ""},
	} {
		for _, call := range []struct{ path, body, contentType string }{
			{"/v1/embeddings", `{"model":"upstream/test","input":"hi"}`, "application/json"},
			{"/v1/rerank", `{"model":"upstream/test","query":"q","documents":["a"]}`, "application/json"},
			{"/v1/audio/speech", `{"model":"upstream/test","input":"hi","voice":"v"}`, "application/json"},
			{"/v1/audio/transcriptions", string(audio), contentType},
		} {
			t.Run(tc.name+call.path, func(t *testing.T) {
				up := httptest.NewServer(tc.reply)
				defer up.Close()
				address := up.URL
				if tc.reply == nil {
					address = refusedAddress()
				}
				g := staticGateway(t, "demo", address)
				r := httptest.NewRequest("POST", call.path, strings.NewReader(call.body))
				r.Header.Set("Authorization", "Bearer test-key")
				r.Header.Set("Content-Type", call.contentType)
				w := httptest.NewRecorder()
				g.Handler().ServeHTTP(w, r)
				if w.Code < 400 || strings.Contains(w.Body.String(), "ask alice") {
					t.Fatalf("HTTP %d: %s", w.Code, w.Body)
				}
				want := tc.want
				if w.Code == 400 { // audio hands on the status, which no client sends again
					want = "false"
				}
				checkRetryHeaders(t, w, want, tc.retryAfter)
			})
		}
	}
	for _, status := range []int{429, 500} {
		t.Run(fmt.Sprintf("token count %d", status), func(t *testing.T) {
			for _, f := range retryFormats {
				path := map[modelAPI]string{messagesAPI: "/v1/messages/count_tokens", geminiAPI: "/v1beta/models/pool:countTokens"}[f.api]
				if path == "" {
					continue
				}
				want := map[int]string{429: "true", 500: ""}[status]
				if f.api == geminiAPI && status == 500 {
					want = "false" // upstream_outcome_unknown says it everywhere
				}
				e := setup(t)
				addPoolDeployment(t, e, "a", f.api, 0, answer(status, `{}`))
				w := actionableRequest(e.requestHandler(), path, "kb", "en", f.body)
				if w.Code != status {
					t.Fatalf("%s: HTTP %d: %s", path, w.Code, w.Body)
				}
				checkRetryHeaders(t, w, want, "")
			}
		})
	}
}

func TestRetryHeaderOfOwnRefusals(t *testing.T) {
	e := setup(t)
	h := e.requestHandler()
	call := func() *httptest.ResponseRecorder {
		return actionableRequest(h, retryFormats[0].path, "kb", "en", retryFormats[0].body)
	}
	addPoolDeployment(t, e, "a", chatAPI, 0, poolReply(chatAPI))

	// An administrator saves the route while the request is on its way to it.
	r := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	r.Header.Set("Authorization", "Bearer kb")
	c := candidate{revision: 99, deploymentID: "a", id: "managed/pool"}
	w := httptest.NewRecorder()
	writeErr(w, e.g.checkDeployment(r, &c))
	readActionable(t, w, 503, "no_vendor")
	checkRetryHeaders(t, w, "true", "")

	// No route is on. Nobody knows when one will be.
	rows := e.g.channels.snapshot()
	for i := range rows {
		if rows[i].ID == "a" {
			ch := rows[i]
			ch.Enabled = false
			if _, err := e.g.saveChannel(ch, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	w = call()
	readActionable(t, w, 503, "no_vendor")
	checkRetryHeaders(t, w, "", "")

	// A path without a handler is an error of the model API too.
	r = httptest.NewRequest("POST", "/v1/unknown", nil)
	r.Header.Set("Authorization", "Bearer kb")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatalf("HTTP %d", w.Code)
	}
	checkRetryHeaders(t, w, "false", "")
}

// The caller's own limits end at a known time. Close by, waiting is enough. The
// Anthropic SDK would sleep until midnight, so it is told to give up otherwise.
func TestRetryHeaderOfLimitsWithAnEnd(t *testing.T) {
	for _, tc := range []struct {
		wait time.Duration
		want string
	}{{time.Second, "true"}, {5 * time.Minute, "true"}, {5*time.Minute + time.Second, "false"}, {48 * time.Hour, "false"}} {
		w := httptest.NewRecorder()
		writeActionableError(w, 429, pauseCode, "rate_limit_error", false, &pausedSession{until: time.Now().Add(tc.wait), wait: tc.wait})
		checkRetryHeaders(t, w, tc.want, retryAfterSeconds(tc.wait))
	}
	noon := time.Date(2026, 5, 4, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		at   time.Time
		want retryAdvice
	}{{noon, retryUseless}, {noon.Add(11*time.Hour + 56*time.Minute), retryLater}} {
		if got := adviseRefusal("quota_exhausted", nil, limitEnds("quota_exhausted", nil, tc.at)); got != tc.want {
			t.Fatalf("%s: %v", tc.at, got)
		}
	}
}

// These answers were written without the header.
func TestRetryHeaderOfRefusedFields(t *testing.T) {
	e := setup(t)
	addPoolDeployment(t, e, "a", messagesAPI, 0, poolReply(messagesAPI))
	for code, body := range map[string]string{
		"max_tokens_required":   `{"model":"pool","input":"hello"}`,
		"invalid_request_error": `{"model":"pool","max_output_tokens":32,"input":"hello","stream":"x"}`,
		"unsupported_feature":   `{"model":"pool","max_output_tokens":32,"input":"hello","text":{"format":{"type":"grammar"}}}`,
	} {
		w := actionableRequest(e.requestHandler(), "/v1/responses", "kb", "en", body)
		if w.Code != 400 || !strings.Contains(w.Body.String(), `"`+code+`"`) {
			t.Errorf("%s: HTTP %d: %s", code, w.Code, w.Body)
			continue
		}
		checkRetryHeaders(t, w, "false", "")
	}
}

// docs/api.md has one table for each advice. A code stands in the right one.
func TestDocumentedAdviceMatchesTheGateway(t *testing.T) {
	raw, err := os.ReadFile("../../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	listed := map[string]string{}
	for word, title := range map[string]string{"true": "#### Worth sending again", "": "#### Depends on what happened", "false": "#### Change something first"} {
		_, section, found := strings.Cut(string(raw), "\n"+title)
		if !found {
			t.Fatalf("no section %q", title)
		}
		section, _, _ = strings.Cut(section, "\n#### ")
		for _, line := range strings.Split(section, "\n") {
			cells := strings.Split(line, "|")
			if len(cells) != 6 {
				continue
			}
			for i, code := range strings.Split(cells[2], "`") {
				if i%2 == 1 && code != "error.code" {
					listed[code] = word
				}
			}
		}
	}
	for code, entry := range modelErrorCodes {
		h := http.Header{}
		setRetryAdvice(h, entry.retry)
		word, ok := listed[code]
		if !ok || word != h.Get(retryHeader) {
			t.Errorf("%s: docs/api.md says %q (listed: %t), the gateway %q", code, word, ok, h.Get(retryHeader))
		}
		delete(listed, code)
	}
	if len(listed) != 0 {
		t.Errorf("docs/api.md lists codes that the gateway does not know: %v", listed)
	}
}

func TestSecondDecisionDoesNotReplaceTheFirst(t *testing.T) {
	for code := range modelErrorCodes {
		for _, first := range []string{"true", "false"} {
			w := httptest.NewRecorder()
			w.Header().Set(retryHeader, first)
			writeActionableError(w, 503, code, code, false, nil)
			if got := w.Header().Get(retryHeader); got != first {
				t.Errorf("%s: %q became %q", code, first, got)
			}
		}
	}
	// A charged request stays charged when a later step fails for a moment.
	if got := max(adviseAfterAttempt(generates, 429, nil, map[string]float64{"input_tokens": 1}), retryLater); got != retryUnsafe {
		t.Fatalf("got %v", got)
	}
}

func TestModelFailureKeepsItsEnvelope(t *testing.T) {
	for _, anthropic := range []bool{false, true} {
		for _, lang := range []string{"en", "zh-CN"} {
			rec := httptest.NewRecorder()
			rec.Header().Set("X-Tollarch-Request-Id", "req")
			w := &statusWriter{ResponseWriter: rec, errorLang: lang, modelAPI: true}
			writeOutcomeUnknown(w, 200, anthropic)
			var v struct {
				Type      string
				RequestID string `json:"request_id"`
				Error     struct {
					Type, Code, Message string
					RequestID           string `json:"request_id"`
					NextStep            string `json:"next_step"`
				}
			}
			if json.Unmarshal(rec.Body.Bytes(), &v) != nil || rec.Code != 502 || v.Error.Code != "upstream_outcome_unknown" ||
				(v.Type == "error") != anthropic || (v.Error.Type == "api_error") != anthropic || v.Error.Message == "" ||
				v.Error.RequestID != "req" || v.RequestID != "req" || v.Error.NextStep != outcomeUnknownNextSteps[lang] {
				t.Fatalf("lang=%s anthropic=%v: %d %s", lang, anthropic, rec.Code, rec.Body)
			}
			checkRetryHeaders(t, rec, "false", "")
		}
	}
}
