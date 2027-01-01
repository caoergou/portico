package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestChannelInputPolicyAcrossProtocols(t *testing.T) {
	for _, upstream := range []string{"openai-chat", "anthropic"} {
		t.Run(upstream, func(t *testing.T) {
			e := setup(t)
			var calls atomic.Int32
			supplier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				writeProtocolReply(w, upstream, "completion")
			}))
			t.Cleanup(supplier.Close)
			channel := Channel{ID: "trial", Name: "Pilot", PublicModel: "trial-model", UpstreamModel: "deployment",
				BaseURL: supplier.URL, Protocol: upstream, Enabled: true}
			save := func() {
				t.Helper()
				var err error
				channel, err = e.g.saveChannel(channel, channel.Revision == 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			call := func(client, turn string) *httptest.ResponseRecorder {
				t.Helper()
				req := httptest.NewRequest("POST", protocolPath(client), strings.NewReader(
					fmt.Sprintf(`{"model":"trial-model","max_tokens":16,"messages":[%s]}`, turn)))
				req.Header.Set("Authorization", "Bearer kb")
				rec := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(rec, req)
				e.g.Bus.Wait()
				return rec
			}
			turns := map[string][]string{
				"anthropic": {
					`{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.invalid/image.png"}}]}`,
					`{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"aW1n"}}]}]}`,
				},
				"openai-chat": {
					`{"role":"user","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/image.png"}}]}`,
					`{"role":"tool","tool_call_id":"call-1","content":[{"type":"image_url","image_url":{"url":"https://example.invalid/tool.png"}}]}`,
				},
			}
			save() // Existing channels with no input policy still pass native images.
			if w := call(upstream, turns[upstream][0]); w.Code != 200 || calls.Load() != 1 {
				t.Fatalf("unspecified inputs on native route: %d %s", w.Code, w.Body.String())
			}
			channel.InputModalities = []string{"text"}
			save()
			for client, inputs := range turns {
				for _, content := range inputs {
					w := call(client, content)
					if w.Code != 400 || !strings.Contains(w.Body.String(), "image input is disabled") || calls.Load() != 1 {
						t.Fatalf("%s through %s: %d %s, supplier calls=%d", client, upstream, w.Code, w.Body.String(), calls.Load())
					}
					id := w.Header().Get("X-Tollarch-Request-Id")
					row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
					if id == "" || row.RequestID != id || row.RequestedModel != channel.PublicModel ||
						row.Error != errChannelInput.Error() || row.Status != "error" || row.UpstreamModel != "" || row.Plugin != "" || len(row.Dims) != 0 {
						t.Fatalf("image rejected locally: id=%s audit=%+v", id, row)
					}
				}
			}
			const literal = `{"role":"user","content":"This is text about an image_url."}`
			if w := call(upstream, literal); w.Code != 200 || calls.Load() != 2 {
				t.Fatalf("text rejected: %d %s", w.Code, w.Body.String())
			}
			channel.InputModalities = []string{"text", "image"}
			save()
			wantCalls := int32(3)
			if upstream == "openai-chat" {
				wantCalls = 4 // Messages -> Chat translates user image blocks when image input is permitted.
			}
			for _, client := range []string{"anthropic", "openai-chat"} {
				inputs := turns[client]
				w := call(client, inputs[0])
				if client == upstream || (client == "anthropic" && upstream == "openai-chat") {
					if w.Code != 200 {
						t.Fatalf("%s image via %s: %d %s", client, upstream, w.Code, w.Body.String())
					}
				} else if w.Code != 400 || !strings.Contains(w.Body.String(), "cannot translate") {
					t.Fatalf("cross-protocol image %s via %s: %d %s", client, upstream, w.Code, w.Body.String())
				}
			}
			if calls.Load() != wantCalls {
				t.Fatalf("expected %d total supplier calls, got %d", wantCalls, calls.Load())
			}
		})
	}
}

func TestChannelInputPolicyPersistence(t *testing.T) {
	e := setup(t)
	c := testChannel("https://example.invalid")
	c.CredentialEnv = ""
	c.InputModalities = []string{"text"}
	if status, _, raw := e.do("POST", "/admin/api/channels", "ka", c); status != 201 {
		t.Fatalf("create: %d %s", status, raw)
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	_, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	var restored struct{ Channels []Channel }
	if err := json.Unmarshal([]byte(raw), &restored); err != nil || len(restored.Channels) != 1 ||
		len(restored.Channels[0].InputModalities) != 1 || restored.Channels[0].InputModalities[0] != "text" {
		t.Fatalf("policy after reload: %s", raw)
	}
	for _, policy := range []string{`[]`, `["image"]`, `["text","text"]`, `["text","audio"]`, `"text"`} {
		b, err := json.Marshal(c)
		if err != nil {
			t.Fatal(err)
		}
		raw := strings.Replace(string(b), `["text"]`, policy, 1)
		req := httptest.NewRequest("POST", "/admin/api/channels", strings.NewReader(raw))
		req.Header.Set("Authorization", "Bearer ka")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("invalid policy %s: %d %s", policy, w.Code, w.Body.String())
		}
		// In SQL storage, '[]' is the schema default for unrestricted (nil); every non-empty or non-array
		// malformed policy in deployments.input_modalities_json must fail closed without replacing the live route.
		// A kind that only a later release knows is left out instead: TestValuesOfALaterReleaseDoNotStopTheGateway.
		if policy != `[]` && policy != `["text","audio"]` {
			if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE deployments SET input_modalities_json = ? WHERE id = ?`, policy, c.ID); err != nil {
				t.Fatal(err)
			}
			if err := e.g.LoadChannels(); err == nil || e.g.channels.snapshot()[0].InputModalities[0] != "text" {
				t.Fatalf("invalid persisted policy accepted: %s", policy)
			}
			if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE deployments SET input_modalities_json = '["text"]' WHERE id = ?`, c.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestManagedSharedFilesRequireInlineContent(t *testing.T) {
	for _, policy := range [][]string{nil, {"text", "image"}} {
		channel := candidate{revision: 1, inputModalities: policy}
		for _, attachment := range []map[string]any{
			{"type": "image", "source": map[string]any{"type": "file", "file_id": "fixture"}},
			{"type": "file", "file": map[string]any{"file_id": "fixture"}},
		} {
			body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{attachment}}}}
			if err := channel.checkInputs(body); err == nil {
				t.Errorf("accepted a stored attachment with policy %v", policy)
			}
		}
	}
}
