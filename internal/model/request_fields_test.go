package model

import (
	"bytes"
	"errors"
	"reflect"
	"slices"
	"testing"
)

func decodeFieldRequest(t *testing.T, protocol Protocol, body map[string]any) *CanonicalRequest {
	t.Helper()
	ir, err := DecodeCanonicalRequest(protocol, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return ir
}

func TestGeminiUnknownSystemPart(t *testing.T) {
	for _, field := range []string{"systemInstruction", "system_instruction"} {
		t.Run(field, func(t *testing.T) {
			body := parseBody(t, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
			body[field] = parseBody(t, `{"parts":[{"text":"before"},{"hologram":{"label":"private"}},{"text":"after"}]}`)
			ir := decodeFieldRequest(t, ProtocolGemini, body)
			if len(ir.Ext.StrictFields) != 1 || ir.Ext.StrictFields[0].Code != "unsupported_feature" {
				t.Error("unread system part must be marked as strict")
			}
			for _, target := range []Protocol{ProtocolChat, ProtocolMessages, ProtocolResponses} {
				_, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(target), ir, IRExecuteOptions{FallbackMaxTokens: 32})
				if !errors.Is(err, ErrRequestTranslation) {
					t.Errorf("translation to %s should fail, got %v", target, err)
				}
			}
			// Only the inspected copy may reach a Gemini supplier.
			clean, n, blocked, err := RedactIRStrings(ir, func(text string) (string, bool, bool, error) {
				return "public", text == "private", false, nil
			})
			if err != nil || blocked || n != 1 {
				t.Errorf("redaction count = %d, blocked = %t, err = %v", n, blocked, err)
			}
			plan, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(ProtocolGemini), clean, IRExecuteOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := parseBody(t, `{"parts":[{"text":"before"},{"hologram":{"label":"public"}},{"text":"after"}]}`)
			if !reflect.DeepEqual(plan.Body["systemInstruction"], want) {
				t.Error("Gemini lost the part, its position or the redaction")
			}
		})
	}
}

func TestGeminiCodePartSignatures(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	if err := SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x55}, 32)); err != nil {
		t.Fatal(err)
	}
	sealed, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "gemini", ModelID: "m", Kind: ReasoningKindGeminiThoughtSig, RawData: "signature",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ part, key string }{
		{"executableCode", "thoughtSignature"}, {"codeExecutionResult", "thoughtSignature"},
		{"executable_code", "thought_signature"}, {"code_execution_result", "thought_signature"},
	} {
		t.Run(tc.part, func(t *testing.T) {
			payload := map[string]any{"language": "PYTHON", "code": "print(1)"}
			if tc.part == "codeExecutionResult" || tc.part == "code_execution_result" {
				payload = map[string]any{"outcome": "OUTCOME_OK", "output": "1\n"}
			}
			part := map[string]any{tc.part: payload, tc.key: "signature"}
			body := parseBody(t, `{"contents":[{"role":"model","parts":[]}]}`)
			body["contents"].([]any)[0].(map[string]any)["parts"] = []any{part}
			ir := decodeFieldRequest(t, ProtocolGemini, body)
			if !ir.HasBoundHistory() || ir.IsReplayable() || ir.Turns[0].Parts[0].ThoughtSignature != "signature" {
				t.Error("raw signature must bind the request to its route")
			}
			if _, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(ProtocolChat), ir, IRExecuteOptions{}); !errors.Is(err, ErrRequestTranslation) {
				t.Errorf("code part translated to Chat, err = %v", err)
			}
			check := func(ir *CanonicalRequest, model string, stripped bool) {
				t.Helper()
				plan, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(ProtocolGemini), ir, IRExecuteOptions{UpstreamModel: model})
				if err != nil {
					t.Fatal(err)
				}
				got := plan.Body["contents"].([]any)[0].(map[string]any)["parts"].([]any)
				want := map[string]any{tc.part: payload}
				if !stripped {
					want[tc.key] = "signature"
				}
				if len(got) != len(ir.Turns[0].Parts) {
					t.Fatal("missing code part")
				}
				for i, sent := range got {
					if !reflect.DeepEqual(sent, want) {
						t.Errorf("incorrect code or signature on part %d sent to %s, expected stripped = %t", i, model, stripped)
					}
				}
				if slices.Contains(plan.Warnings, WarnStrippedForeignReasoningEnvelope) != stripped {
					t.Errorf("incorrect compatibility warning for %s, expected stripped = %t", model, stripped)
				}
			}
			check(ir, "m", false)
			part[tc.key] = sealed
			portable := decodeFieldRequest(t, ProtocolGemini, body)
			if portable.HasBoundHistory() {
				t.Error("sealed signature must stay portable")
			}
			check(portable, "other", true)
			check(portable, "m", false)
			// Unwrapping one signature must leave a raw one on the pinned route intact.
			ir.Turns[0].Parts = append(ir.Turns[0].Parts, portable.Turns[0].Parts...)
			check(ir, "m", false)
		})
	}
}

func TestChatEmptyReasoningHistory(t *testing.T) {
	for _, tc := range []struct {
		fields string
		bound  bool
	}{
		{`"reasoning_content":""`, false},
		{`"reasoning":""`, false},
		{`"reasoning_content":"step"`, true},
		{`"reasoning_content":[{"type":"thinking","signature":"value"}]`, true},
		{`"reasoning_content":"","thinking_blocks":[{"signature":"value"}]`, true},
		{`"reasoning_content":"","reasoning_details":[]`, true},
		{`"reasoning_content":"","reasoning_details":[{"type":"reasoning.encrypted","data":"value"}]`, true},
	} {
		body := parseBody(t, `{"messages":[{"role":"assistant","content":"ok",`+tc.fields+`},{"role":"user","content":"next"}]}`)
		ir := decodeFieldRequest(t, ProtocolChat, body)
		if ir.HasBoundHistory() != tc.bound || ir.IsReplayable() == tc.bound {
			t.Errorf("%s: bound = %t, replayable = %t", tc.fields, ir.HasBoundHistory(), ir.IsReplayable())
		}
		if tc.bound {
			continue
		}
		if slices.ContainsFunc(ir.Turns[0].Parts, func(p IRPart) bool { return p.Kind == PartReasoning }) {
			t.Errorf("%s: counted as reasoning", tc.fields)
		}
		sent, err := sameFormat(t, ProtocolChat, body, []string{"text"})
		if err != nil || !reflect.DeepEqual(sent["messages"], body["messages"]) {
			t.Errorf("%s: changed on native Chat, err = %v", tc.fields, err)
		}
	}
}

func TestGeminiSystemPartSignatures(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	if err := SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x56}, 32)); err != nil {
		t.Fatal(err)
	}
	scope := ReasoningScope{PrincipalID: "member"}
	sealed, err := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
		ProviderFamily: "gemini", ModelID: "m", Kind: ReasoningKindGeminiThoughtSig, RawData: "original",
	}, scope)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, system, turn string
	}{
		{"text", `{"text":"rules"}`, ""},
		{"media", `{"inlineData":{"mimeType":"image/png","data":"` + pngFile + `"}}`, ""},
		{"extension and wrapped turn", `{"hologram":{"label":"part"}}`, sealed},
		{"text and native turn", `{"text":"rules"}`, "native"},
		{"text and native thought", `{"text":"rules"}`, "thought"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			system := parseBody(t, tc.system)
			system["thoughtSignature"] = sealed
			turn := map[string]any{"text": "reply"}
			if tc.turn == "thought" {
				turn["thought"] = true
			}
			if tc.turn != "" {
				turn["thoughtSignature"] = tc.turn
			}
			body := map[string]any{
				"systemInstruction": map[string]any{"parts": []any{system}},
				"contents":          []any{map[string]any{"role": "model", "parts": []any{turn}}},
			}
			ir := decodeFieldRequest(t, ProtocolGemini, body)
			native := tc.turn != "" && tc.turn != sealed
			if ir.HasBoundHistory() != native {
				t.Fatal("only a native signature should pin this request")
			}
			check := func(model string, owner ReasoningScope, stripped bool) {
				t.Helper()
				plan, _, err := PrepareCanonicalPlan(WithReasoningScope(t.Context(), owner), testManifestFor(ProtocolGemini), ir, IRExecuteOptions{UpstreamModel: model})
				if err != nil {
					t.Fatal(err)
				}
				wantSys := parseBody(t, tc.system)
				wantTurn := map[string]any{"text": "reply"}
				if !stripped {
					wantSys["thoughtSignature"] = "original"
					if tc.turn == sealed {
						wantTurn["thoughtSignature"] = "original"
					}
				}
				if native {
					wantTurn = turn
				}
				gotSys := plan.Body["systemInstruction"].(map[string]any)["parts"]
				gotTurn := plan.Body["contents"].([]any)[0].(map[string]any)["parts"]
				if !reflect.DeepEqual(gotSys, []any{wantSys}) || !reflect.DeepEqual(gotTurn, []any{wantTurn}) {
					t.Errorf("wrong system or turn signature on %s, expected stripped = %t", model, stripped)
				}
				if slices.Contains(plan.Warnings, WarnStrippedForeignReasoningEnvelope) != stripped {
					t.Errorf("wrong warning on %s, expected stripped = %t", model, stripped)
				}
			}
			if !native {
				check("other", scope, true)
				check("m", ReasoningScope{PrincipalID: "another"}, true)
			}
			check("m", scope, false)
		})
	}
}

func TestGeminiExtensionPayloadRedaction(t *testing.T) {
	body := parseBody(t, `{
		"systemInstruction":{"parts":[{"_context":{"id":"private"},"thought_signature":"opaque"}]},
		"contents":[{"role":"model","parts":[{"executableCode":{"code":"private"},"_label":"private","thoughtSignature":"opaque"}]}]
	}`)
	ir := decodeFieldRequest(t, ProtocolGemini, body)
	clean, n, blocked, err := RedactIRStrings(ir, func(text string) (string, bool, bool, error) {
		if text == "opaque" {
			t.Error("inspected a native signature")
		}
		return "public", text == "private", false, nil
	})
	if err != nil || blocked || n != 3 {
		t.Errorf("redactions = %d, blocked = %t, err = %v", n, blocked, err)
	}
	sent, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(ProtocolGemini), clean, IRExecuteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	wantSys := parseBody(t, `{"parts":[{"_context":{"id":"public"},"thought_signature":"opaque"}]}`)
	wantTurn := parseBody(t, `{"role":"model","parts":[{"executableCode":{"code":"public"},"_label":"public","thoughtSignature":"opaque"}]}`)
	if !reflect.DeepEqual(sent.Body["systemInstruction"], wantSys) || !reflect.DeepEqual(sent.Body["contents"], []any{wantTurn}) {
		t.Error("the native request lost the redaction or changed a signature")
	}
}
