package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestResponsesClientReachesChatDeployment(t *testing.T) {
	for _, mode := range []string{"completion", "stream"} {
		t.Run(mode, func(t *testing.T) {
			e := setup(t)
			_, hits := addPoolDeployment(t, e, "chat-only", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" {
					t.Errorf("translated request went to %s", r.URL.Path)
				}
				writeProtocolReply(w, string(chatAPI), mode)
			})
			body := `{"model":"pool","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],` +
				`"tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}],"store":false,"stream":` + map[string]string{"completion": "false", "stream": "true"}[mode] + `}`
			w := pinCall(e, "kb", "/v1/responses", body, nil)
			out := w.Body.String()
			if w.Code != http.StatusOK || hits.Load() != 1 || !strings.Contains(out, `"function_call"`) || !strings.Contains(out, `"call_id":"call-1"`) {
				t.Fatalf("Responses through Chat: %d hits=%d %s", w.Code, hits.Load(), out)
			}
			if mode == "stream" {
				for _, event := range []string{"response.created", "response.output_text.delta", "response.function_call_arguments.delta", "response.output_item.done", "response.completed"} {
					if !strings.Contains(out, "event: "+event+"\n") {
						t.Fatalf("missing %s in stream %s", event, out)
					}
				}
			}
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
			if len(rows) != 1 || rows[0].Status != "ok" || len(rows[0].Dims) == 0 {
				t.Fatalf("translated call was not metered: %+v", rows)
			}
		})
	}
}
