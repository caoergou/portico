package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// A supplier name may be public, but the provider's deployment alias can
// identify the account. Preserve the requested model for both kinds of caller.
func TestSubscriptionMemberResponseUsesPublicModel(t *testing.T) {
	e := newConsentEnv(t)
	_, service := e.serviceKey()
	var hits atomic.Int32
	e.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["model"] != "m" {
			t.Error("expected a request for the private upstream model")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/v1/embeddings":
			fmt.Fprint(w, `{"object":"list","model":"private-target","data":[{"object":"embedding","index":0,"embedding":[0.2,0.1]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`)
		case r.URL.Path == "/v1/rerank":
			fmt.Fprint(w, `{"model":"private-target","results":[{"index":0,"relevance_score":0.8}],"usage":{"total_tokens":2}}`)
		case body["stream"] == true:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"id":"s","model":"private-target","choices":[{"index":0,"delta":{"content":"hello"}}]}`+"\n\n"+
				"data: "+`{"id":"s","model":"private-target","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`+"\n\ndata: [DONE]\n\n")
		default:
			fmt.Fprint(w, `{"id":"c","object":"chat.completion","model":"private-target","choices":[{"index":0,"message":{"role":"assistant","content":"{\"decision\":true,\"confidence\":0.95,\"rationale\":\"ok\"}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		}
	}))
	t.Cleanup(e.up.Close)
	e.account("private-source", "subscription_quota", "studio", 0)
	e.mustEnable("private-source", nil)
	e.approve("private-source")
	messages := []map[string]string{{"role": "user", "content": "hi"}}
	for _, c := range []struct {
		name, path, key string
		input           map[string]any
	}{
		{"member", "/v1/chat/completions", consentBob, map[string]any{"messages": messages}},
		{"automation", "/v1/chat/completions", service, map[string]any{"messages": messages, "stream": true}},
		{"decision", "/v1/decisions", consentBob, map[string]any{"input": "Proceed?"}},
		{"embedding", "/v1/embeddings", service, map[string]any{"input": "hi"}},
		{"rerank", "/v1/rerank", consentBob, map[string]any{"query": "hi", "documents": []string{"hi"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			c.input["model"] = "studio"
			before := hits.Load()
			code, raw := doWaveBJSON(t, e.srv, "POST", c.path, c.key, c.input)
			if code != 200 || hits.Load() != before+1 {
				t.Fatalf("status %d, sends %d", code, hits.Load()-before)
			}
			text := string(raw)
			if strings.Contains(text, "private-target") {
				t.Error("exposed the upstream model")
			}
			if c.input["stream"] == true {
				if !strings.Contains(text, "data: [DONE]") || strings.Count(text, `"model":"studio"`) != 2 {
					t.Error("expected two public model frames and a stream terminator")
				}
				return
			}
			var result struct {
				Model string `json:"model"`
			}
			if err := json.Unmarshal(raw, &result); err != nil || result.Model != "studio" {
				t.Error("missing public model")
			}
		})
	}
	e.g.Bus.Wait()
	if !e.lists(service, "studio") {
		t.Error("service account lost its public model")
	}
	for _, path := range []string{"/portal/api/me", "/portal/api/models", "/portal/api/usage?n=10", "/portal/api/usage/daily"} {
		code, raw := doWaveBJSON(t, e.srv, "GET", path, consentBob, nil)
		if code != 200 || !strings.Contains(string(raw), "studio") {
			t.Errorf("CLI source %s returned %d or lost public model", path, code)
		}
		for _, forbidden := range []string{"private-source", "private-target", "subscription_id", "subscription_estimate", "billing_mode", "nightly"} {
			if strings.Contains(string(raw), forbidden) {
				t.Errorf("CLI source %s exposed %s", path, forbidden)
			}
		}
	}
	e.revoke("private-source")
	before := hits.Load()
	for _, key := range []string{consentBob, service} {
		if e.lists(key, "studio") {
			t.Error("withdrawn source still listed")
		}
		code, raw := doWaveBJSON(t, e.srv, "POST", "/v1/chat/completions", key, map[string]any{"model": "studio", "messages": messages})
		var failure struct {
			Error struct {
				ID   string `json:"request_id"`
				Next string `json:"next_step"`
			} `json:"error"`
		}
		if code != 403 || hits.Load() != before || json.Unmarshal(raw, &failure) != nil || failure.Error.ID == "" || failure.Error.Next == "" || strings.Contains(string(raw), "private-source") || strings.Contains(string(raw), "subscription") {
			t.Errorf("withdrawal status %d, sends %d, missing or private recovery details", code, hits.Load()-before)
		}
	}
}

func TestSubscriptionTranscriptionPublicModelAndLiteralText(t *testing.T) {
	e := newConsentEnv(t)
	_, service := e.serviceKey()
	const supplier = `{"model":"private-target","text":"transcript","duration":3.5}`
	e.up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1024); err != nil || r.FormValue("model") != "m" {
			t.Error("expected the private upstream model")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, supplier)
	}))
	t.Cleanup(e.up.Close)
	e.account("private-source", "subscription_quota", "studio", 0)
	e.mustEnable("private-source", nil)
	e.approve("private-source")
	for _, tc := range []struct{ path, key, format string }{
		{"transcriptions", consentBob, ""},
		{"translations", service, "verbose_json"},
		{"transcriptions", service, "text"},
	} {
		fields := map[string]string{"model": "studio"}
		if tc.format != "" {
			fields["response_format"] = tc.format
		}
		body, ct := makeMultipartBody(t, fields, "file", "meeting.wav", []byte("RIFFmock"))
		req, _ := http.NewRequest("POST", e.srv.URL+"/v1/audio/"+tc.path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tc.key)
		req.Header.Set("Content-Type", ct)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: status %d", tc.path, resp.StatusCode)
		}
		if tc.format == "text" {
			if string(data) != supplier {
				t.Error("changed literal transcript")
			}
			continue
		}
		var got struct {
			Model, Text string
			Duration    float64
		}
		if json.Unmarshal(data, &got) != nil || got.Model != "studio" || got.Text != "transcript" || got.Duration != 3.5 {
			t.Errorf("%s: expected only public metadata and the original transcript", tc.path)
		}
	}
}
