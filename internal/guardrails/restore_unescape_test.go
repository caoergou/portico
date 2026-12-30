package guardrails

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestActionOffPolicyAndRedactor(t *testing.T) {
	t.Parallel()

	act, err := ParseAction("off")
	if err != nil || act != ActionOff {
		t.Fatalf("ParseAction(\"off\") = (%q, %v), want (%q, nil)", act, err, ActionOff)
	}

	p := DefaultPolicy()
	p.Action = ActionOff
	if err := p.Validate(); err != nil {
		t.Fatalf("ActionOff Validate() = %v", err)
	}

	r, err := NewRedactor(p, nil)
	if err != nil {
		t.Fatalf("NewRedactor(off, nil) = %v", err)
	}
	awsKey := "AKIA" + strings.Repeat("Z", 16)
	rawJSON := []byte(`{"messages":[{"role":"user","content":"` + awsKey + `"}]}`)
	out, rm, res, err := r.RedactJSON("alice", rawJSON)
	if err != nil {
		t.Fatalf("RedactJSON(off) = %v", err)
	}
	if string(out) != string(rawJSON) || rm != nil || res.Blocked || res.RedactedCount != 0 || res.Action != ActionOff {
		t.Fatalf("unexpected ActionOff result: out=%s rm=%v res=%+v", out, rm, res)
	}

	if _, err := NewRedactor(p, make([]byte, 32)); !errors.Is(err, ErrInvalidGuardrailKey) {
		t.Fatalf("expected all-zero key rejection even on ActionOff, got %v", err)
	}
}

func TestStreamRestorerUnicodeAngleUnescapeAndNestedToolArgs(t *testing.T) {
	t.Parallel()

	key := testDerivedKey(t, "restore-unescape-seed-32-bytes!!")
	pemSecret := "-----BEGIN PRIVATE KEY-----\nline1=\"quoted\"\nline2=\\slash\\\n-----END PRIVATE KEY-----"
	awsSecret := "AKIA" + strings.Repeat("W", 16)

	pemPH, err := FormatPlaceholder(key, "alice", "PRIVATE_KEY", pemSecret)
	if err != nil {
		t.Fatal(err)
	}
	awsPH, err := FormatPlaceholder(key, "alice", "AWS_ACCESS_KEY", awsSecret)
	if err != nil {
		t.Fatal(err)
	}
	rm := RestoreMap{
		pemPH: pemSecret,
		awsPH: awsSecret,
	}

	// 1. Go json.Marshal HTML-escapes '<' and '>' into \u003c and \u003e.
	marshaledResp, err := json.Marshal(map[string]any{
		"id": "msg_1",
		"content": []map[string]any{
			{"type": "text", "text": "PEM=" + pemPH + " AWS=" + awsPH},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(marshaledResp), `\u003c\u003cTOLLARCH_SECRET_`) {
		t.Fatalf("expected Go json.Marshal to produce \\u003c escapes: %s", marshaledResp)
	}

	for _, step := range []int{1, 2, 5, 13, 64} {
		sr := NewStreamRestorer(rm, WithJSONStringSafe(true))
		var out strings.Builder
		for i := 0; i < len(marshaledResp); i += step {
			end := min(i+step, len(marshaledResp))
			out.Write(sr.Process(marshaledResp[i:end]))
		}
		out.Write(sr.Flush())

		var decoded struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		}
		if err := json.Unmarshal([]byte(out.String()), &decoded); err != nil {
			t.Fatalf("step=%d invalid restored JSON: %v\nraw=%s", step, err, out.String())
		}
		want := "PEM=" + pemSecret + " AWS=" + awsSecret
		if len(decoded.Content) != 1 || decoded.Content[0].Text != want {
			t.Fatalf("step=%d text mismatch:\ngot:  %q\nwant: %q", step, decoded.Content[0].Text, want)
		}
	}

	// 2. Non-streaming nested JSON tool_calls arguments (both literal << and \u003c escaped via json.Marshal).
	innerArgsBytes, err := json.Marshal(map[string]string{
		"pem": pemPH,
		"aws": awsPH,
	})
	if err != nil {
		t.Fatal(err)
	}
	outerChatBytes, err := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{
				"message": map[string]any{
					"role":    "assistant",
					"content": "Unpaired quote \" in prose with " + pemPH,
					"tool_calls": []map[string]any{
						{
							"id":   "call_1",
							"type": "function",
							"function": map[string]any{
								"name":      "deploy_credentials",
								"arguments": string(innerArgsBytes),
							},
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, step := range []int{1, 3, 7, 31} {
		sr := NewStreamRestorer(rm, WithJSONStringSafe(true))
		var out strings.Builder
		for i := 0; i < len(outerChatBytes); i += step {
			end := min(i+step, len(outerChatBytes))
			out.Write(sr.Process(outerChatBytes[i:end]))
		}
		out.Write(sr.Flush())

		var chatResp struct {
			Choices []struct {
				Message struct {
					Content   string `json:"content"`
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(out.String()), &chatResp); err != nil {
			t.Fatalf("step=%d outer tool_calls JSON invalid: %v\nraw=%s", step, err, out.String())
		}
		msg := chatResp.Choices[0].Message
		if msg.Content != "Unpaired quote \" in prose with "+pemSecret {
			t.Fatalf("step=%d prose content mismatch: %q", step, msg.Content)
		}
		var args map[string]string
		if err := json.Unmarshal([]byte(msg.ToolCalls[0].Function.Arguments), &args); err != nil {
			t.Fatalf("step=%d inner tool arguments JSON invalid: %v\nargs=%s", step, err, msg.ToolCalls[0].Function.Arguments)
		}
		if args["pem"] != pemSecret || args["aws"] != awsSecret {
			t.Fatalf("step=%d inner tool args mismatch: %+v", step, args)
		}
	}

	// 3. Streaming SSE tool_calls where arguments are split across separate SSE data frames.
	sseToolStream := strings.Join([]string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"deploy","arguments":"{\"pem\":\""}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"` + pemPH + `"}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\",\"aws\":\""}}]}}]}`,
		``,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"` + awsPH + `\"}"}}]}}]}`,
		``,
		`data: [DONE]`,
		``,
	}, "\n")

	sr := NewStreamRestorer(rm, WithJSONStringSafe(true))
	var restoredSSE strings.Builder
	for i := 0; i < len(sseToolStream); i += 4 {
		end := min(i+4, len(sseToolStream))
		restoredSSE.Write(sr.Process([]byte(sseToolStream[i:end])))
	}
	restoredSSE.Write(sr.Flush())

	var assembledArgs strings.Builder
	for _, line := range strings.Split(restoredSSE.String(), "\n") {
		if !strings.HasPrefix(line, "data: ") || line == "data: [DONE]" {
			continue
		}
		var frame struct {
			Choices []struct {
				Delta struct {
					ToolCalls []struct {
						Function struct {
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatalf("SSE tool delta invalid JSON: %v\nline=%s", err, line)
		}
		assembledArgs.WriteString(frame.Choices[0].Delta.ToolCalls[0].Function.Arguments)
	}
	var streamedArgs map[string]string
	if err := json.Unmarshal([]byte(assembledArgs.String()), &streamedArgs); err != nil {
		t.Fatalf("assembled streamed tool arguments invalid JSON: %v\nargs=%s", err, assembledArgs.String())
	}
	if streamedArgs["pem"] != pemSecret || streamedArgs["aws"] != awsSecret {
		t.Fatalf("streamed tool arguments mismatch: %+v", streamedArgs)
	}
}
