package model

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
)

func TestCanonicalIR_SupersetCloneAndDialectExtArbitration(t *testing.T) {
	temp := 0.7
	maxTok := 2048
	req := &CanonicalRequest{
		OriginProtocol:     ProtocolMessages,
		PublicModel:        "claude-sonnet-4-6",
		Stream:             true,
		IncludeStreamUsage: true,
		System: []IRPart{
			{
				Kind:  PartText,
				Text:  "You are a precise systems architect.",
				Cache: &IRCacheHint{Type: "ephemeral", TTL: "1h"},
			},
		},
		Turns: []IRTurn{
			{
				Role: RoleUser,
				Parts: []IRPart{
					{Kind: PartText, Text: "Inspect diagram"},
					{
						Kind:       PartMedia,
						Modality:   ModalityDocument,
						SourceKind: MediaSourceBase64,
						MIMEType:   "application/pdf",
						Data:       "JVBERi0xLjc=",
					},
				},
			},
		},
		Sampling: IRSampling{
			MaxOutputTokens: &maxTok,
			Temperature:     &temp,
		},
		Ext: DialectExt{
			Origin: ProtocolMessages,
			SafeFields: map[string]any{
				"service_tier": "auto",
			},
			StrictFields: []IRStrictField{
				{Name: "anthropic-beta", Reason: "cannot translate anthropic-beta features"},
			},
			CosmeticWarnings: []string{WarnStrippedUnsupportedCacheControl},
		},
	}

	cloned := req.Clone()
	cloned.System[0].Text = "mutated"
	cloned.Ext.SafeFields["service_tier"] = "standard_only"
	if req.System[0].Text == "mutated" || req.Ext.SafeFields["service_tier"] == "standard_only" {
		t.Fatalf("Clone must deep-copy slices and maps")
	}

	// Same-dialect target: lossless extension re-hydration with zero translation error or stripping warnings.
	sameWarns, sameErr := ArbitrateDialectExt(req.Ext, ProtocolMessages)
	if sameErr != nil || len(sameWarns) != 0 {
		t.Fatalf("same-dialect arbitration should succeed without warnings, got warns=%v err=%v", sameWarns, sameErr)
	}

	// Cross-dialect target with strict semantic extension: must fail closed with ErrRequestTranslation.
	_, crossErr := ArbitrateDialectExt(req.Ext, ProtocolChat)
	if !errors.Is(crossErr, ErrRequestTranslation) {
		t.Fatalf("cross-dialect strict extension must wrap ErrRequestTranslation, got %v", crossErr)
	}

	// Cross-dialect target with only cosmetic modifier: succeeds and emits deduplicated warning.
	cosmeticOnly := DialectExt{
		Origin:           ProtocolMessages,
		CosmeticWarnings: []string{WarnStrippedUnsupportedCacheControl, WarnStrippedUnsupportedCacheControl},
	}
	warns, err := ArbitrateDialectExt(cosmeticOnly, ProtocolChat)
	if err != nil || len(warns) != 1 || warns[0] != WarnStrippedUnsupportedCacheControl {
		t.Fatalf("expected deduplicated cosmetic warning, got warns=%v err=%v", warns, err)
	}
}

func TestCanonicalIR_S7ValidationModalitiesAndReplayability(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	_ = SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x42}, 32))

	sealed, err := SealReasoningEnvelope(ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-sonnet-4-6",
		Kind:           ReasoningKindAnthropicThinking,
		RawData:        "sig-opaque",
		Thinking:       "step 1",
	})
	if err != nil {
		t.Fatalf("seal reasoning: %v", err)
	}

	portableReq := &CanonicalRequest{
		OriginProtocol: ProtocolMessages,
		PublicModel:    "claude-sonnet-4-6",
		Turns: []IRTurn{
			{
				Role: RoleUser,
				Parts: []IRPart{
					{Kind: PartMedia, Modality: ModalityImage, SourceKind: MediaSourceBase64, MIMEType: "image/png", Data: "iVBORw=="},
				},
			},
			{
				Role: RoleAssistant,
				Parts: []IRPart{
					{Kind: PartReasoning, CarrierKind: ReasoningKindAnthropicThinking, Thinking: "step 1", SealedOrRawData: sealed},
					{Kind: PartToolCall, ID: "toolu_1", Name: "lookup", ArgumentsJSON: `{"q":"x"}`},
				},
			},
		},
		Tools: []IRTool{
			{Kind: ToolKindFunction, Name: "lookup"},
		},
	}

	// Allowed when image modality is enabled.
	if err := ValidateIRS7AndModalities(portableReq, []string{"text", "image"}); err != nil {
		t.Fatalf("unexpected validation failure: %v", err)
	}
	// Rejected when image modality is disabled on channel.
	if err := ValidateIRS7AndModalities(portableReq, []string{"text"}); !errors.Is(err, ErrIRChannelInput) {
		t.Fatalf("expected ErrIRChannelInput when image disabled, got %v", err)
	}
	// Portable tollarch:rs1 envelope + client function tools => replayable & cost-boundable.
	if !portableReq.IsReplayable() || !portableReq.IsCostBoundable() {
		t.Fatalf("expected portable request to be replayable and cost-boundable")
	}

	// Raw (unsealed) provider signature binds history => NOT replayable.
	boundReq := portableReq.Clone()
	boundReq.Turns[1].Parts[0].SealedOrRawData = "raw-provider-unsealed-sig"
	if boundReq.IsReplayable() {
		t.Fatalf("raw unsealed provider reasoning signature must not be replayable across candidates")
	}

	// Provider-side state reference (S7 violation) must fail closed.
	s7Violation := portableReq.Clone()
	s7Violation.ProhibitedStateRefs = []string{"previous_response_id"}
	if err := ValidateIRS7AndModalities(s7Violation, nil); !errors.Is(err, ErrIRChannelInput) {
		t.Fatalf("expected S7 violation to return ErrIRChannelInput, got %v", err)
	}
}

func TestCanonicalIR_ReasoningEnvelopeNormalizationAndTargetedRedaction(t *testing.T) {
	t.Cleanup(ResetReasoningEnvelopeKey)
	_ = SetReasoningEnvelopeKey(bytes.Repeat([]byte{0x7a}, 32))

	scope := ReasoningScope{PrincipalID: "u-alice", ConnectionID: "conn-1", DeploymentID: "dep-1"}
	sealed, err := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
		ProviderFamily: "anthropic",
		ModelID:        "claude-opus-4-6",
		Kind:           ReasoningKindAnthropicThinking,
		RawData:        "native-anthropic-sig-xyz",
		Thinking:       "deep chain",
	}, scope)
	if err != nil {
		t.Fatalf("seal scoped envelope: %v", err)
	}

	base64Blob := "iVBORw0KGgoAAAANSUhEUgAAAAUA_SECRET_LIKE_BYTES"
	ir := &CanonicalRequest{
		OriginProtocol: ProtocolMessages,
		PublicModel:    "team-flagship",
		System:         []IRPart{{Kind: PartText, Text: "Token is sk-live-secret-123"}},
		Turns: []IRTurn{
			{
				Role: RoleUser,
				Parts: []IRPart{
					{Kind: PartText, Text: "Please check sk-live-secret-123"},
					{Kind: PartMedia, Modality: ModalityImage, SourceKind: MediaSourceBase64, Data: base64Blob},
				},
			},
			{
				Role: RoleAssistant,
				Parts: []IRPart{
					{Kind: PartReasoning, CarrierKind: ReasoningKindAnthropicThinking, Thinking: "deep chain", SealedOrRawData: sealed},
					{Kind: PartToolCall, ID: "call_1", Name: "run", ArgumentsJSON: `{"key":"sk-live-secret-123"}`},
				},
			},
		},
	}

	// 1. RedactIRStrings must scrub text & tool arguments while NEVER touching Media.Data or SealedOrRawData.
	redacted, count, blocked, err := RedactIRStrings(ir, func(s string) (string, bool, bool, error) {
		if strings.Contains(s, "sk-live-secret-123") {
			return strings.ReplaceAll(s, "sk-live-secret-123", "[REDACTED_1]"), true, false, nil
		}
		return s, false, false, nil
	})
	if err != nil || blocked || count != 3 {
		t.Fatalf("expected 3 redactions without block, got count=%d blocked=%v err=%v", count, blocked, err)
	}
	if redacted.Turns[0].Parts[1].Data != base64Blob {
		t.Fatalf("RedactIRStrings corrupted binary media data")
	}
	if redacted.Turns[1].Parts[0].SealedOrRawData != sealed {
		t.Fatalf("RedactIRStrings corrupted sealed reasoning envelope")
	}
	if !strings.Contains(redacted.Turns[1].Parts[1].ArgumentsJSON, "[REDACTED_1]") {
		t.Fatalf("expected tool call arguments redacted, got %s", redacted.Turns[1].Parts[1].ArgumentsJSON)
	}

	// 2. Same provider + model + scope => unwraps native signature cleanly.
	unwrapped, act, warns := NormalizeIRReasoningWithScope(redacted, "anthropic", "claude-opus-4-6", scope)
	if act != EnvelopeActionUnwrapped || len(warns) != 0 {
		t.Fatalf("expected unwrapped with no warnings, got act=%s warns=%v", act, warns)
	}
	if unwrapped.Turns[1].Parts[0].SealedOrRawData != "native-anthropic-sig-xyz" {
		t.Fatalf("expected native signature unwrapped, got %q", unwrapped.Turns[1].Parts[0].SealedOrRawData)
	}

	// 3. Failover to OpenAI model => strips foreign signature and emits WarnStrippedForeignReasoningEnvelope.
	switched, act2, warns2 := NormalizeIRReasoningWithScope(redacted, "openai", "gpt-5.4", scope)
	if act2 != EnvelopeActionStripped || len(warns2) != 1 || warns2[0] != WarnStrippedForeignReasoningEnvelope {
		t.Fatalf("expected stripped with foreign warning, got act=%s warns=%v", act2, warns2)
	}
	if switched.Turns[1].Parts[0].SealedOrRawData != "" {
		t.Fatalf("expected foreign signature cleared on switch, got %q", switched.Turns[1].Parts[0].SealedOrRawData)
	}
}

func TestCanonicalIR_StreamTerminalVerifierEnforcesP2AndMonotonicUsage(t *testing.T) {
	v := NewStreamTerminalVerifier()
	v.Observe(CanonicalStreamEvent{
		Kind:  StreamEventStart,
		ID:    "msg_1",
		Usage: pricing.Usage{"input_tokens": 12},
	})
	v.Observe(CanonicalStreamEvent{
		Kind: StreamEventTextDelta,
		Text: "hello",
	})
	v.Observe(CanonicalStreamEvent{
		Kind:  StreamEventUsage,
		Usage: pricing.Usage{"output_tokens": 4},
	})

	// Closing before StreamEventTerminal MUST fail with io.ErrUnexpectedEOF while keeping accumulated usage (P2).
	u1, err1 := v.Finish(nil)
	if !errors.Is(err1, io.ErrUnexpectedEOF) || u1["input_tokens"] != 12 || u1["output_tokens"] != 4 {
		t.Fatalf("expected ErrUnexpectedEOF with preserved usage, got u=%v err=%v", u1, err1)
	}

	// Observing StreamEventTerminal completes cleanly.
	v2 := NewStreamTerminalVerifier()
	v2.Observe(CanonicalStreamEvent{Kind: StreamEventStart, Usage: pricing.Usage{"input_tokens": 10}})
	v2.Observe(CanonicalStreamEvent{Kind: StreamEventTerminal, StopReason: StopEndTurn, Usage: pricing.Usage{"input_tokens": 10, "output_tokens": 7}})
	u2, err2 := v2.Finish(nil)
	if err2 != nil || u2["input_tokens"] != 10 || u2["output_tokens"] != 7 {
		t.Fatalf("expected clean terminal completion, got u=%v err=%v", u2, err2)
	}
}
