package model

import (
	"bytes"
	"encoding/base64"
	"slices"
	"strings"
	"testing"
)

func TestReasoningEnvelope_SealAndOpenRoundtrip(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)

	cases := []struct {
		name    string
		payload ReasoningEnvelopePayload
	}{
		{
			name: "anthropic_thinking_with_signature",
			payload: ReasoningEnvelopePayload{
				ProviderFamily: "anthropic",
				ModelID:        "claude-sonnet-4-5",
				Kind:           ReasoningKindAnthropicThinking,
				Thinking:       "Let me inspect the repository first.",
				RawData:        "EqoBCkYIARgCKkD/sig+exact/base64+value==",
			},
		},
		{
			name: "anthropic_redacted_thinking",
			payload: ReasoningEnvelopePayload{
				ProviderFamily: "anthropic",
				ModelID:        "claude-sonnet-4-5",
				Kind:           ReasoningKindAnthropicRedacted,
				RawData:        "redacted_ciphertext_blob_abc123",
			},
		},
		{
			name: "openai_encrypted_content",
			payload: ReasoningEnvelopePayload{
				ProviderFamily: "openai",
				ModelID:        "gpt-5",
				Kind:           ReasoningKindOpenAIEncrypted,
				RawData:        "gAAAAABnOpenAIEncryptedReasoningState==",
			},
		},
		{
			name: "gemini_thought_signature",
			payload: ReasoningEnvelopePayload{
				ProviderFamily: "gemini",
				ModelID:        "gemini-2.5-pro",
				Kind:           ReasoningKindGeminiThoughtSig,
				RawData:        "gemini_sig_opaque_bytes_xyz",
				PartRef:        "call_tollarch_0",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			token, err := SealReasoningEnvelopeWithKey(key, tc.payload)
			if err != nil {
				t.Fatalf("SealReasoningEnvelopeWithKey failed: %v", err)
			}
			if !strings.HasPrefix(token, "tollarch:rs1:") {
				t.Fatalf("expected tollarch:rs1: prefix, got %q", token)
			}
			// Ensure base64url body decodes cleanly and ends with 32-byte HMAC-SHA256.
			b64 := strings.TrimPrefix(token, "tollarch:rs1:")
			raw, err := base64.RawURLEncoding.DecodeString(b64)
			if err != nil {
				t.Fatalf("expected valid base64url payload, got err: %v", err)
			}
			if len(raw) <= 32 {
				t.Fatalf("expected payload_json || 32-byte hmac, len=%d", len(raw))
			}

			got, action, err := OpenReasoningEnvelopeWithKey(key, token, tc.payload.ProviderFamily, tc.payload.ModelID)
			if err != nil {
				t.Fatalf("OpenReasoningEnvelopeWithKey failed: %v", err)
			}
			if action != EnvelopeActionUnwrapped {
				t.Fatalf("action = %q, want %q", action, EnvelopeActionUnwrapped)
			}
			if *got != tc.payload {
				t.Fatalf("unwrapped payload = %+v, want %+v", *got, tc.payload)
			}
		})
	}
}

func TestReasoningEnvelope_TamperWrongKeyAndModelSwitch(t *testing.T) {
	keyA := bytes.Repeat([]byte{0x11}, 32)
	keyB := bytes.Repeat([]byte{0x22}, 32)

	orig := ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-sonnet-4-5",
		Kind:           ReasoningKindAnthropicThinking,
		Thinking:       "Analyzing step 1",
		RawData:        "sig_claude_sonnet_valid",
	}
	token, err := SealReasoningEnvelopeWithKey(keyA, orig)
	if err != nil {
		t.Fatalf("seal failed: %v", err)
	}

	// 1. Wrong key must reject HMAC and report stripped action.
	if got, action, err := OpenReasoningEnvelopeWithKey(keyB, token, "anthropic", "claude-sonnet-4-5"); err == nil || got != nil || action != EnvelopeActionStripped {
		t.Fatalf("wrong key must fail HMAC: got=%+v action=%q err=%v", got, action, err)
	}

	// 2. Tampered byte in payload/MAC must fail HMAC.
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, "tollarch:rs1:"))
	raw[len(raw)-1] ^= 0xff
	tampered := "tollarch:rs1:" + base64.RawURLEncoding.EncodeToString(raw)
	if got, action, err := OpenReasoningEnvelopeWithKey(keyA, tampered, "anthropic", "claude-sonnet-4-5"); err == nil || got != nil || action != EnvelopeActionStripped {
		t.Fatalf("tampered token must fail HMAC: got=%+v action=%q err=%v", got, action, err)
	}

	// 3. Cross-provider switch (anthropic -> openai) must refuse unwrap with stripped action.
	if got, action, err := OpenReasoningEnvelopeWithKey(keyA, token, "openai", "gpt-5"); err == nil || got != nil || action != EnvelopeActionStripped {
		t.Fatalf("cross-provider switch must strip: got=%+v action=%q err=%v", got, action, err)
	}

	// 4. Same-provider different-model switch (claude-sonnet-4-5 -> claude-opus-4-6) must refuse unwrap with stripped action.
	if got, action, err := OpenReasoningEnvelopeWithKey(keyA, token, "anthropic", "claude-opus-4-6"); err == nil || got != nil || action != EnvelopeActionStripped {
		t.Fatalf("in-provider model switch must strip: got=%+v action=%q err=%v", got, action, err)
	}

	// 5. Invalid key length must return an error.
	if err := SetReasoningEnvelopeKey([]byte("too-short")); err == nil {
		t.Fatalf("expected error for invalid key length")
	}
}

func TestReasoningEnvelope_CarrierEmbedAndFailoverStripAllProtocols(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	if err := SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x7a}, 32)); err != nil {
		t.Fatalf("SetReasoningEnvelopeKey: %v", err)
	}

	// 1. Responses carrier: unwrap when matching, strip encrypted_content & keep summary when model switched.
	oaiEnv, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "openai",
		ModelID:        "gpt-5",
		Kind:           ReasoningKindOpenAIEncrypted,
		RawData:        "native_openai_encrypted_blob",
	})
	if err != nil {
		t.Fatal(err)
	}
	respReq := map[string]any{
		"model": "gpt-5",
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": "hi"},
			EmbedReasoningInResponses("rs_1", "Safe readable summary", oaiEnv),
		},
	}

	// Same target -> unwraps native encrypted_content cleanly with zero warnings.
	unwrappedResp, act, warns := NormalizeInboundReasoning(respReq, "openai-responses", "openai", "gpt-5")
	if act != EnvelopeActionUnwrapped || len(warns) != 0 {
		t.Fatalf("expected clean unwrap, got action=%q warns=%v", act, warns)
	}
	rsItem := unwrappedResp["input"].([]any)[1].(map[string]any)
	if rsItem["encrypted_content"] != "native_openai_encrypted_blob" {
		t.Fatalf("expected native encrypted_content restored, got %#v", rsItem)
	}

	// Switched model (gpt-5 -> o3) -> strips encrypted_content, preserves safe summary, emits warning!
	switchedResp, act, warns := NormalizeInboundReasoning(respReq, "openai-responses", "openai", "o3")
	if act != EnvelopeActionStripped || !slices.Contains(warns, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected stripped_foreign_reasoning_envelope, got action=%q warns=%v", act, warns)
	}
	switchedItem := switchedResp["input"].([]any)[1].(map[string]any)
	if _, hasEnc := switchedItem["encrypted_content"]; hasEnc {
		t.Fatalf("foreign encrypted_content leaked after model switch: %#v", switchedItem)
	}
	if len(switchedItem["summary"].([]any)) != 1 {
		t.Fatalf("expected safe summary retained, got %#v", switchedItem)
	}

	// 2. Anthropic Messages carrier: unwrap when matching, strip foreign signature blocks on failover.
	anthEnv, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-sonnet-4-5",
		Kind:           ReasoningKindAnthropicThinking,
		Thinking:       "Step-by-step plan",
		RawData:        "native_claude_sig_xyz",
	})
	if err != nil {
		t.Fatal(err)
	}
	msgReq := map[string]any{
		"model": "claude-sonnet-4-5",
		"messages": []any{
			map[string]any{"role": "user", "content": "run ls"},
			map[string]any{
				"role": "assistant",
				"content": []any{
					EmbedReasoningInMessages("Step-by-step plan", anthEnv, false),
					map[string]any{"type": "tool_use", "id": "toolu_1", "name": "ls", "input": map[string]any{}},
				},
			},
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "ok"},
				},
			},
		},
	}

	unwrappedMsg, act, warns := NormalizeInboundReasoning(msgReq, "anthropic", "anthropic", "claude-sonnet-4-5")
	if act != EnvelopeActionUnwrapped || len(warns) != 0 {
		t.Fatalf("expected anthropic unwrap, got action=%q warns=%v", act, warns)
	}
	aBlocks := unwrappedMsg["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if aBlocks[0].(map[string]any)["signature"] != "native_claude_sig_xyz" {
		t.Fatalf("expected native signature restored, got %#v", aBlocks[0])
	}

	// Failover to claude-opus-4-6 -> strips invalid-for-opus signed thinking block cleanly, keeping tool_use!
	switchedMsg, act, warns := NormalizeInboundReasoning(msgReq, "anthropic", "anthropic", "claude-opus-4-6")
	if act != EnvelopeActionStripped || !slices.Contains(warns, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected strip warning on anthropic model switch, got action=%q warns=%v", act, warns)
	}
	switchedBlocks := switchedMsg["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(switchedBlocks) != 1 || switchedBlocks[0].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("expected foreign thinking block stripped while keeping tool_use, got %#v", switchedBlocks)
	}

	// 3. Chat carrier (reasoning_details) & Gemini carrier (thoughtSignature).
	gemEnv, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "gemini",
		ModelID:        "gemini-2.5-pro",
		Kind:           ReasoningKindGeminiThoughtSig,
		RawData:        "native_gemini_thought_sig",
		PartRef:        "call_1",
	})
	if err != nil {
		t.Fatal(err)
	}
	chatReq := map[string]any{
		"model": "gemini-2.5-pro",
		"messages": []any{
			map[string]any{"role": "user", "content": "hi"},
			map[string]any{
				"role":              "assistant",
				"content":           "hello",
				"reasoning_content": "safe thought text",
				"reasoning_details": EmbedReasoningInChat("safe thought text", gemEnv),
			},
		},
	}
	switchedChat, act, warns := NormalizeInboundReasoning(chatReq, "openai-chat", "openai", "gpt-4.1")
	if act != EnvelopeActionStripped || !slices.Contains(warns, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected chat foreign reasoning_details stripped, got action=%q warns=%v", act, warns)
	}
	chatAssistant := switchedChat["messages"].([]any)[1].(map[string]any)
	if _, hasDetails := chatAssistant["reasoning_details"]; hasDetails {
		t.Fatalf("expected reasoning_details stripped on switch: %#v", chatAssistant)
	}
	if chatAssistant["reasoning_content"] != "safe thought text" {
		t.Fatalf("expected safe reasoning_content retained: %#v", chatAssistant)
	}

	partMap := map[string]any{"functionCall": map[string]any{"id": "call_1", "name": "lookup", "args": map[string]any{}}}
	EmbedReasoningInGeminiPart(partMap, gemEnv)
	gemReq := map[string]any{
		"contents": []any{
			map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}},
			map[string]any{"role": "model", "parts": []any{partMap}},
		},
	}
	unwrappedGem, act, warns := NormalizeInboundReasoning(gemReq, "gemini", "gemini", "gemini-2.5-pro")
	if act != EnvelopeActionUnwrapped || len(warns) != 0 {
		t.Fatalf("expected gemini unwrap, got action=%q warns=%v", act, warns)
	}
	gotPart := unwrappedGem["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)
	if gotPart["thoughtSignature"] != "native_gemini_thought_sig" {
		t.Fatalf("expected native gemini thoughtSignature, got %#v", gotPart)
	}

	switchedGem, act, warns := NormalizeInboundReasoning(gemReq, "gemini", "gemini", "gemini-2.5-flash")
	if act != EnvelopeActionStripped || !slices.Contains(warns, WarnStrippedForeignReasoningEnvelope) {
		t.Fatalf("expected gemini strip on model switch, got action=%q warns=%v", act, warns)
	}
	switchedPart := switchedGem["contents"].([]any)[1].(map[string]any)["parts"].([]any)[0].(map[string]any)
	if _, hasSig := switchedPart["thoughtSignature"]; hasSig {
		t.Fatalf("expected foreign thoughtSignature stripped: %#v", switchedPart)
	}
}

func TestReasoningEnvelope_ScopeAADBinding(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	if err := SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x91}, 32)); err != nil {
		t.Fatalf("SetReasoningEnvelopeKey: %v", err)
	}
	aliceScope := ReasoningScope{PrincipalID: "alice", ConnectionID: "conn-shared", DeploymentID: "dep-1"}
	bobScope := ReasoningScope{PrincipalID: "bob", ConnectionID: "conn-shared", DeploymentID: "dep-1"}
	otherConn := ReasoningScope{PrincipalID: "alice", ConnectionID: "conn-other", DeploymentID: "dep-1"}

	tok, err := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
		ProviderFamily: "deepseek",
		ModelID:        "deepseek-reasoner",
		Kind:           ReasoningKindChatReasoningContent,
		RawData:        "alice secret thoughts",
	}, aliceScope)
	if err != nil {
		t.Fatalf("SealReasoningEnvelopeWithScope: %v", err)
	}
	if p, act, err := OpenReasoningEnvelopeWithScope(tok, "deepseek", "deepseek-reasoner", aliceScope); err != nil || act != EnvelopeActionUnwrapped || p.RawData != "alice secret thoughts" {
		t.Fatalf("expected matching scope unwrap, got p=%+v act=%q err=%v", p, act, err)
	}
	if _, act, err := OpenReasoningEnvelopeWithScope(tok, "deepseek", "deepseek-reasoner", bobScope); err == nil || act != EnvelopeActionStripped {
		t.Fatalf("expected cross-principal replay to strip, got act=%q err=%v", act, err)
	}
	if _, act, err := OpenReasoningEnvelopeWithScope(tok, "deepseek", "deepseek-reasoner", otherConn); err == nil || act != EnvelopeActionStripped {
		t.Fatalf("expected cross-connection replay to strip, got act=%q err=%v", act, err)
	}
	if _, act, err := OpenReasoningEnvelope(tok, "deepseek", "deepseek-reasoner"); err == nil || act != EnvelopeActionStripped {
		t.Fatalf("expected unscoped open of scoped envelope to strip, got act=%q err=%v", act, err)
	}
}

func TestReasoningEnvelope_MultiKeyRotationRing(t *testing.T) {
	k1 := bytes.Repeat([]byte{0x31}, 32)
	k2 := bytes.Repeat([]byte{0x62}, 32)
	t.Cleanup(ResetReasoningEnvelopeKey)

	scope := ReasoningScope{PrincipalID: "alice", ConnectionID: "conn-1", DeploymentID: "dep-1"}
	payload := ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-sonnet-4-5",
		Kind:           ReasoningKindAnthropicThinking,
		RawData:        "sig-under-k1",
		Thinking:       "step 1",
	}

	if err := SetReasoningEnvelopeKeys(k1); err != nil {
		t.Fatalf("SetReasoningEnvelopeKeys(k1): %v", err)
	}
	tokK1, err := SealReasoningEnvelopeWithScope(payload, scope)
	if err != nil {
		t.Fatalf("SealReasoningEnvelopeWithScope(k1): %v", err)
	}

	// Rotate to (k2, k1): old k1 token still opens, new tokens seal with k2.
	if err := SetReasoningEnvelopeKeys(k2, k1); err != nil {
		t.Fatalf("SetReasoningEnvelopeKeys(k2, k1): %v", err)
	}
	got, action, err := OpenReasoningEnvelopeWithScope(tokK1, "anthropic", "claude-sonnet-4-5", scope)
	if err != nil || action != EnvelopeActionUnwrapped || got.RawData != "sig-under-k1" {
		t.Fatalf("expected k1 envelope to unwrap during k2,k1 rotation: action=%v err=%v", action, err)
	}
	tokK2, err := SealReasoningEnvelopeWithScope(payload, scope)
	if err != nil {
		t.Fatalf("SealReasoningEnvelopeWithScope(k2): %v", err)
	}

	// Drop k1 -> (k2 only): k2 token opens, k1 token is cleanly stripped.
	if err := SetReasoningEnvelopeKeys(k2); err != nil {
		t.Fatalf("SetReasoningEnvelopeKeys(k2): %v", err)
	}
	if _, action, err := OpenReasoningEnvelopeWithScope(tokK2, "anthropic", "claude-sonnet-4-5", scope); err != nil || action != EnvelopeActionUnwrapped {
		t.Fatalf("expected k2 envelope to unwrap after k1 retirement: action=%v err=%v", action, err)
	}
	if _, action, err := OpenReasoningEnvelopeWithScope(tokK1, "anthropic", "claude-sonnet-4-5", scope); err == nil || action != EnvelopeActionStripped {
		t.Fatalf("expected retired k1 envelope to be stripped, got action=%v err=%v", action, err)
	}
}
