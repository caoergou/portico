package affinity

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

// Invariant 4a: 3 independent replicas compute 100% identical HRW routing
// across 10,000 sessions without any shared state or Redis.
func TestHRWCrossReplicaConsistency10k(t *testing.T) {
	base := []Candidate{
		makeCandidate("dep-us-east-1", 10, 3, 1),
		makeCandidate("dep-us-west-2", 10, 2, 1),
		makeCandidate("dep-eu-west-1", 10, 2, 1),
		makeCandidate("dep-ap-east-1", 10, 1, 1),
		makeCandidate("dep-ap-south-1", 10, 1, 1),
	}

	// Simulate 3 independent pods observing the same healthy set in different slice orders.
	replicaA := []Candidate{base[0], base[1], base[2], base[3], base[4]}
	replicaB := []Candidate{base[4], base[2], base[0], base[3], base[1]}
	replicaC := []Candidate{base[2], base[4], base[1], base[0], base[3]}

	const totalSessions = 10000
	for i := 0; i < totalSessions; i++ {
		fp, _, ok := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:       "org-acme",
			PrincipalID: fmt.Sprintf("user-%d", i%250),
			PublicModel: "claude-sonnet-4-6",
			Headers: map[string]string{
				"X-Claude-Code-Session-Id": fmt.Sprintf("sess-%05d", i),
			},
		})
		if !ok {
			t.Fatalf("session %d: expected fingerprint", i)
		}

		opts := RankOptions{
			Fingerprint: fp,
			PublicModel: "claude-sonnet-4-6",
		}
		resA := RankStatelessHRW(replicaA, opts)
		resB := RankStatelessHRW(replicaB, opts)
		resC := RankStatelessHRW(replicaC, opts)

		if resA.Reason != ReasonHRWSelected || resB.Reason != ReasonHRWSelected || resC.Reason != ReasonHRWSelected {
			t.Fatalf("session %d: expected ReasonHRWSelected, got %q/%q/%q", i, resA.Reason, resB.Reason, resC.Reason)
		}
		if len(resA.Candidates) != 5 || len(resB.Candidates) != 5 || len(resC.Candidates) != 5 {
			t.Fatalf("session %d: expected 5 candidates per replica", i)
		}
		for pos := 0; pos < 5; pos++ {
			idA := resA.Candidates[pos].DeploymentID
			idB := resB.Candidates[pos].DeploymentID
			idC := resC.Candidates[pos].DeploymentID
			if idA != idB || idA != idC {
				t.Fatalf("session %d pos %d: replica mismatch A=%q B=%q C=%q", i, pos, idA, idB, idC)
			}
		}
	}
}

// Invariant 4b: Removing 1 unhealthy node from 5 causes strictly 0% migration
// for all sessions not previously routed to the removed node.
func TestHRWZeroMigrationOnNodeRemoval(t *testing.T) {
	fullPool := []Candidate{
		makeCandidate("dep-1", 10, 3, 1),
		makeCandidate("dep-2", 10, 2, 1),
		makeCandidate("dep-3", 10, 2, 1),
		makeCandidate("dep-4", 10, 1, 1),
		makeCandidate("dep-5", 10, 1, 1),
	}

	// Simulate dep-3 entering cooldown (unhealthy) and also physically removed.
	degradedCooldown := make([]Candidate, len(fullPool))
	copy(degradedCooldown, fullPool)
	degradedCooldown[2].InCooldown = true

	degradedRemoved := []Candidate{fullPool[0], fullPool[1], fullPool[3], fullPool[4]}

	const totalSessions = 10000
	var unaffectedTotal, migratedCooldown, migratedRemoved, evictedTotal int

	for i := 0; i < totalSessions; i++ {
		key := fmt.Sprintf("fp-session-%05d", i)
		before, ok := SelectHRW(fullPool, key)
		if !ok {
			t.Fatalf("session %d: expected candidate before removal", i)
		}
		afterCooldown, ok := SelectHRW(degradedCooldown, key)
		if !ok {
			t.Fatalf("session %d: expected candidate after cooldown", i)
		}
		afterRemoved, ok := SelectHRW(degradedRemoved, key)
		if !ok {
			t.Fatalf("session %d: expected candidate after removal", i)
		}

		if before.DeploymentID == "dep-3" {
			evictedTotal++
			if afterCooldown.DeploymentID == "dep-3" || afterRemoved.DeploymentID == "dep-3" {
				t.Fatalf("session %d: unhealthy dep-3 must not be selected", i)
			}
			if afterCooldown.DeploymentID != afterRemoved.DeploymentID {
				t.Fatalf("session %d: cooldown vs removal failover mismatch: %q vs %q",
					i, afterCooldown.DeploymentID, afterRemoved.DeploymentID)
			}
			continue
		}

		unaffectedTotal++
		if afterCooldown.DeploymentID != before.DeploymentID {
			migratedCooldown++
		}
		if afterRemoved.DeploymentID != before.DeploymentID {
			migratedRemoved++
		}
	}

	if evictedTotal == 0 || unaffectedTotal == 0 {
		t.Fatalf("unexpected partition: evicted=%d unaffected=%d", evictedTotal, unaffectedTotal)
	}
	if migratedCooldown != 0 || migratedRemoved != 0 {
		t.Fatalf("non-associated session migration must be strictly 0%%: cooldown_migrated=%d removed_migrated=%d (unaffected=%d)",
			migratedCooldown, migratedRemoved, unaffectedTotal)
	}
}

func TestHRWWeightDistributionAndEdgeCases(t *testing.T) {
	t.Run("weighted_3_to_1_distribution", func(t *testing.T) {
		pool := []Candidate{
			makeCandidate("dep-heavy", 10, 3, 1),
			makeCandidate("dep-light", 10, 1, 1),
		}
		counts := map[string]int{}
		const n = 10000
		for i := 0; i < n; i++ {
			c, ok := SelectHRW(pool, fmt.Sprintf("weighted-sess-%d", i))
			if !ok {
				t.Fatal("expected selection")
			}
			counts[c.DeploymentID]++
		}
		heavyRatio := float64(counts["dep-heavy"]) / float64(n)
		if heavyRatio < 0.72 || heavyRatio > 0.78 {
			t.Fatalf("expected ~0.75 heavy share for 3:1 weight, got %.4f (%d/%d)", heavyRatio, counts["dep-heavy"], n)
		}
	})

	t.Run("zero_and_negative_weight_safe_degradation", func(t *testing.T) {
		s1 := HRWScore("sess-w", "dep-a", 1)
		s0 := HRWScore("sess-w", "dep-a", 0)
		sNeg := HRWScore("sess-w", "dep-a", -10)

		for name, val := range map[string]float64{"w=1": s1, "w=0": s0, "w=-10": sNeg} {
			if math.IsNaN(val) || math.IsInf(val, 0) || val <= 0 {
				t.Fatalf("%s produced invalid score: %v", name, val)
			}
		}
		if s0 != s1 || sNeg != s1 {
			t.Fatalf("expected zero/negative weight to degrade to weight=1: s1=%v s0=%v sNeg=%v", s1, s0, sNeg)
		}
		if got := HRWScore("", "dep-a", 1); got != 0 {
			t.Fatalf("empty routingKey must score 0, got %v", got)
		}
		if got := HRWScore("sess-w", "", 1); got != 0 {
			t.Fatalf("empty deploymentID must score 0, got %v", got)
		}
	})

	t.Run("priority_tier_outranks_hrw_weight", func(t *testing.T) {
		pool := []Candidate{
			makeCandidate("dep-low-huge", 5, 1000, 1),
			makeCandidate("dep-high-small", 100, 1, 1),
		}
		for i := 0; i < 100; i++ {
			c, ok := SelectHRW(pool, fmt.Sprintf("prio-sess-%d", i))
			if !ok || c.DeploymentID != "dep-high-small" {
				t.Fatalf("iter %d: expected high priority tier to win, got %+v", i, c)
			}
		}
	})

	t.Run("stateless_hrw_bypasses", func(t *testing.T) {
		pool := []Candidate{
			makeCandidate("dep-a", 10, 1, 1),
			makeCandidate("dep-b", 10, 1, 1),
		}
		pin := RankStatelessHRW(pool, RankOptions{Fingerprint: "fp1", PublicModel: "m1", PinnedChannel: "dep-a"})
		if pin.Reason != ReasonPinnedOrFiltered || len(pin.Candidates) != 2 {
			t.Fatalf("expected ReasonPinnedOrFiltered, got %+v", pin)
		}
		dis := RankStatelessHRW(pool, RankOptions{Fingerprint: "fp1", PublicModel: "m1", ModelAffinityDisabled: true})
		if dis.Reason != ReasonModelDisabled {
			t.Fatalf("expected ReasonModelDisabled, got %+v", dis)
		}
		noKey := RankStatelessHRW(pool, RankOptions{PublicModel: "m1"})
		if noKey.Reason != ReasonNoSessionKey {
			t.Fatalf("expected ReasonNoSessionKey, got %+v", noKey)
		}
	})

	t.Run("deterministic_tie_break_on_equal_score", func(t *testing.T) {
		// Force identical scores with empty routingKey passed to orderTierHRW directly.
		cands := []Candidate{
			makeCandidate("dep-z", 10, 1, 1),
			makeCandidate("dep-a", 10, 1, 1),
			makeCandidate("dep-m", 10, 1, 1),
		}
		ordered := orderTierHRW(cands, "")
		want := []string{"dep-a", "dep-m", "dep-z"}
		for i, w := range want {
			if ordered[i].DeploymentID != w {
				t.Fatalf("tie-break pos %d: got %q, want %q", i, ordered[i].DeploymentID, w)
			}
		}
	})
}

// Invariant 5: 2026 client signal priority matrix, positive vectors, negative
// vectors, cross-tenant isolation, and safe fallback degradation.
func TestSignalMatrix2026PriorityAndNegatives(t *testing.T) {
	longSys := strings.Repeat("You are a senior systems engineer reviewing Go code. ", 3)
	longUser := strings.Repeat("Please inspect the Raft log replication invariant. ", 3)

	t.Run("p1_claude_code_header_wins_all", func(t *testing.T) {
		raw, src, ok := ExtractSignal2026(SignalInput2026{
			PrincipalID:             "member-1",
			PublicModel:             "claude-sonnet-4-6",
			Headers:                 map[string]string{"X-Claude-Code-Session-Id": "cc-uuid-1", "Session-Id": "codex-1", "X-Session-Id": "agent-1"},
			AnthropicMetadataUserID: `{"session_id":"meta-1"}`,
			PromptCacheKey:          "pck-1",
			CanonicalSystemPrompt:   longSys,
			FirstUserMessage:        longUser,
		})
		if !ok || src != SignalClaudeCodeHeader || !strings.Contains(raw, "claude:cc-uuid-1") {
			t.Fatalf("got (%q, %q, %v), want SignalClaudeCodeHeader with claude:cc-uuid-1", raw, src, ok)
		}
	})

	t.Run("p2_anthropic_metadata_json_and_legacy", func(t *testing.T) {
		rawJSON, srcJSON, okJSON := ExtractSignal2026(SignalInput2026{
			PrincipalID:             "member-1",
			Headers:                 map[string]string{"Session-Id": "codex-1"},
			AnthropicMetadataUserID: `{"device_id":"dev-1","account_uuid":"acc-1","session_id":"meta-sess-42"}`,
		})
		if !okJSON || srcJSON != SignalAnthropicMetadataSession || !strings.Contains(rawJSON, "anthropic:meta-sess-42") {
			t.Fatalf("JSON metadata: got (%q, %q, %v)", rawJSON, srcJSON, okJSON)
		}

		rawLegacy, srcLegacy, okLegacy := ExtractSignal2026(SignalInput2026{
			PrincipalID:             "member-1",
			Headers:                 map[string]string{"Session-Id": "codex-1"},
			AnthropicMetadataUserID: "user_abc123_account_def456_session_550e8400-e29b-41d4-a716-446655440000",
		})
		if !okLegacy || srcLegacy != SignalAnthropicMetadataSession || !strings.Contains(rawLegacy, "550e8400-e29b-41d4-a716-446655440000") {
			t.Fatalf("legacy metadata: got (%q, %q, %v)", rawLegacy, srcLegacy, okLegacy)
		}
	})

	t.Run("negative_bare_anthropic_user_id_rejected", func(t *testing.T) {
		raw, src, ok := ExtractSignal2026(SignalInput2026{
			PrincipalID:             "member-1",
			AnthropicMetadataUserID: "user_12345",
		})
		if ok || src != SignalNone || raw != "" {
			t.Fatalf("bare metadata.user_id must be rejected, got (%q, %q, %v)", raw, src, ok)
		}

		// Bare user_id must fall through cleanly to Priority 3 (Codex Session-Id).
		raw2, src2, ok2 := ExtractSignal2026(SignalInput2026{
			PrincipalID:             "member-1",
			AnthropicMetadataUserID: "user_12345",
			Headers:                 map[string]string{"Session-Id": "codex-fallback-9"},
		})
		if !ok2 || src2 != SignalCodexSessionHeader || !strings.Contains(raw2, "codex-fallback-9") {
			t.Fatalf("expected fallthrough to Codex header, got (%q, %q, %v)", raw2, src2, ok2)
		}
	})

	t.Run("p3_codex_session_and_thread_headers", func(t *testing.T) {
		raw, src, ok := ExtractSignal2026(SignalInput2026{
			PrincipalID: "member-1",
			Headers: map[string]string{
				"thread-id":          "thr-99",
				"X-Session-Id":       "agent-99",
				"x-opencode-session": "oc-99",
			},
		})
		if !ok || src != SignalCodexSessionHeader || !strings.Contains(raw, "thr-99") {
			t.Fatalf("got (%q, %q, %v), want SignalCodexSessionHeader", raw, src, ok)
		}
	})

	t.Run("p4_opencode_gemini_and_agent_headers", func(t *testing.T) {
		for _, hdr := range []struct {
			k, v string
		}{
			{"X-Session-Id", "gen-1"},
			{"X-Session-Affinity", "aff-2"},
			{"x-opencode-session", "oc-3"},
			{"x-gemini-session-id", "gem-4"},
		} {
			raw, src, ok := ExtractSignal2026(SignalInput2026{
				PrincipalID:    "member-1",
				Headers:        map[string]string{hdr.k: hdr.v},
				PromptCacheKey: "pck-lower",
			})
			if !ok || src != SignalAgentSessionHeader || !strings.Contains(raw, hdr.v) {
				t.Fatalf("header %s: got (%q, %q, %v), want SignalAgentSessionHeader", hdr.k, raw, src, ok)
			}
		}
	})

	t.Run("p5_pi_client_request_id_and_prompt_cache_key_and_conversation_id", func(t *testing.T) {
		// Allowed for Pi client.
		rawPi, srcPi, okPi := ExtractSignal2026(SignalInput2026{
			PrincipalID: "member-1",
			ClientName:  "pi",
			Headers:     map[string]string{"X-Client-Request-Id": "pi-sess-7"},
		})
		if !okPi || srcPi != SignalClientRequestID || !strings.Contains(rawPi, "pi-sess-7") {
			t.Fatalf("Pi client: got (%q, %q, %v)", rawPi, srcPi, okPi)
		}

		// Ignored for non-Pi generic SDK clients.
		rawGeneric, srcGeneric, okGeneric := ExtractSignal2026(SignalInput2026{
			PrincipalID: "member-1",
			ClientName:  "openai-python",
			Headers: map[string]string{
				"X-Client-Request-Id": "random-req-uuid",
				"x-stainless-os":      "MacOS",
				"x-stainless-lang":    "python",
			},
		})
		if okGeneric || srcGeneric != SignalNone || rawGeneric != "" {
			t.Fatalf("non-Pi X-Client-Request-Id and x-stainless-* must be ignored, got (%q, %q, %v)",
				rawGeneric, srcGeneric, okGeneric)
		}

		// body.prompt_cache_key wins over body.conversation.id.
		rawPCK, srcPCK, okPCK := ExtractSignal2026(SignalInput2026{
			PrincipalID:    "member-1",
			PromptCacheKey: "pck-abc",
			ConversationID: "conv-xyz",
		})
		if !okPCK || srcPCK != SignalPromptCacheOrConv || !strings.Contains(rawPCK, "pck:pck-abc") {
			t.Fatalf("prompt_cache_key: got (%q, %q, %v)", rawPCK, srcPCK, okPCK)
		}

		// body.conversation.id when prompt_cache_key absent.
		rawConv, srcConv, okConv := ExtractSignal2026(SignalInput2026{
			PrincipalID:    "member-1",
			ConversationID: "conv-xyz",
		})
		if !okConv || srcConv != SignalPromptCacheOrConv || !strings.Contains(rawConv, "conv:conv-xyz") {
			t.Fatalf("conversation.id: got (%q, %q, %v)", rawConv, srcConv, okConv)
		}
	})

	t.Run("p6_fallback_prefix_canonical_tools_and_256B_cap_and_short_rejection", func(t *testing.T) {
		toolsOrder1 := `[{"name":"bash","schema":{"b":2,"a":1,"nested":{"z":1000000,"y":true}}}]`
		toolsOrder2 := `[{"schema":{"nested":{"y":true,"z":1000000},"a":1,"b":2},"name":"bash"}]`
		first256 := strings.Repeat("A", 256)

		fp1, src1, ok1 := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:                 "org-1",
			PrincipalID:           "member-1",
			PublicModel:           "gpt-5",
			CanonicalToolsJSON:    toolsOrder1,
			CanonicalSystemPrompt: longSys,
			FirstUserMessage:      first256 + " turn-1-tail-ignored",
		})
		fp2, src2, ok2 := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:                 "org-1",
			PrincipalID:           "member-1",
			PublicModel:           "gpt-5",
			CanonicalToolsJSON:    toolsOrder2,
			CanonicalSystemPrompt: longSys,
			FirstUserMessage:      first256 + " completely-different-tail-after-256-bytes",
		})
		if !ok1 || !ok2 || src1 != SignalFallbackPrefixHash || src2 != SignalFallbackPrefixHash {
			t.Fatalf("expected fallback hash, got (%v,%q) and (%v,%q)", ok1, src1, ok2, src2)
		}
		if fp1 != fp2 {
			t.Fatalf("canonicalized tools and >256B user tail must yield identical fallback fingerprint: %q vs %q", fp1, fp2)
		}

		// Short prefix must degrade safely to empty affinity key.
		fpShort, srcShort, okShort := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:            "org-1",
			PrincipalID:      "member-1",
			PublicModel:      "gpt-5",
			FirstUserMessage: "hi",
		})
		if okShort || srcShort != SignalNone || fpShort != "" {
			t.Fatalf("short fallback prefix must return empty affinity key, got (%q, %q, %v)", fpShort, srcShort, okShort)
		}
	})

	t.Run("cross_tenant_isolation_and_empty_principal_fail_closed", func(t *testing.T) {
		// Empty PrincipalID must always fail closed.
		if fp, src, ok := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:   "org-1",
			Headers: map[string]string{"X-Claude-Code-Session-Id": "shared-sess"},
		}); ok || src != SignalNone || fp != "" {
			t.Fatalf("empty PrincipalID must fail closed, got (%q, %q, %v)", fp, src, ok)
		}

		// Same session ID across different principals or orgs must never collide.
		fpAlice, _, okA := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:       "org-1",
			PrincipalID: "alice",
			Headers:     map[string]string{"X-Claude-Code-Session-Id": "shared-sess"},
		})
		fpBob, _, okB := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:       "org-1",
			PrincipalID: "bob",
			Headers:     map[string]string{"X-Claude-Code-Session-Id": "shared-sess"},
		})
		fpOtherOrg, _, okC := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:       "org-2",
			PrincipalID: "alice",
			Headers:     map[string]string{"X-Claude-Code-Session-Id": "shared-sess"},
		})
		if !okA || !okB || !okC {
			t.Fatal("expected all tenant-scoped fingerprints to succeed")
		}
		if fpAlice == fpBob || fpAlice == fpOtherOrg || fpBob == fpOtherOrg {
			t.Fatalf("cross-tenant fingerprint collision: alice=%q bob=%q otherOrg=%q", fpAlice, fpBob, fpOtherOrg)
		}

		// Privacy: raw identifiers must never appear in fingerprint.
		for _, secret := range []string{"org-1", "alice", "shared-sess"} {
			if strings.Contains(fpAlice, secret) {
				t.Fatalf("raw secret %q leaked into fingerprint %q", secret, fpAlice)
			}
		}
	})

	t.Run("subagent_isolation_2026", func(t *testing.T) {
		fpMain, _, ok1 := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:       "org-1",
			PrincipalID: "alice",
			Headers:     map[string]string{"X-Claude-Code-Session-Id": "sess-main"},
		})
		fpSub, _, ok2 := ExtractSignalFingerprint2026(SignalInput2026{
			OrgID:       "org-1",
			PrincipalID: "alice",
			Headers:     map[string]string{"X-Claude-Code-Session-Id": "sess-main"},
			IsSubagent:  true,
			SubagentID:  "explorer-1",
		})
		if !ok1 || !ok2 || fpMain == fpSub {
			t.Fatalf("subagent must be isolated from main session: main=%q sub=%q", fpMain, fpSub)
		}
	})
}

// Invariant 6: Cache-break root-cause attribution across all branches.
func TestClassifyCacheBreakAllBranches(t *testing.T) {
	ts := time.Date(2026, 12, 13, 15, 30, 0, 0, time.UTC)

	tests := []struct {
		name        string
		obs         CacheObservation
		wantReason  CacheBreakReason
		wantBroken  bool
		wantMinRate float64
	}{
		{
			name: "eligible_cache_hit",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-1",
				PublicModel:           "claude-sonnet-4-6",
				SignalSource:          SignalClaudeCodeHeader,
				RoutingReason:         ReasonHRWSelected,
				DeploymentID:          "dep-a",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-1",
				PrevPrefixFingerprint: "pfx-1",
				ElapsedSincePrev:      45 * time.Second,
				InputTokens:           10000,
				CacheReadTokens:       8500,
				CacheWriteTokens:      500,
				Timestamp:             ts,
			},
			wantReason:  CacheReasonEligibleHit,
			wantBroken:  false,
			wantMinRate: 0.85,
		},
		{
			name: "cold_start_first_turn",
			obs: CacheObservation{
				AffinityFingerprint: "fp-cold",
				PublicModel:         "claude-sonnet-4-6",
				DeploymentID:        "dep-a",
				PrefixFingerprint:   "pfx-1",
				InputTokens:         6000,
				CacheReadTokens:     0,
				CacheWriteTokens:    6000,
				Timestamp:           ts,
			},
			wantReason: CacheReasonColdStart,
			wantBroken: false,
		},
		{
			name: "deployment_switched",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-2",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-b",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-1",
				PrevPrefixFingerprint: "pfx-1",
				ElapsedSincePrev:      30 * time.Second,
				InputTokens:           10000,
				CacheReadTokens:       0,
				CacheWriteTokens:      10000,
			},
			wantReason: CacheReasonDeploymentSwitched,
			wantBroken: true,
		},
		{
			name: "redact_key_rotated_beats_prefix_mutated",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-3",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-a",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-2",
				PrevPrefixFingerprint: "pfx-1",
				RedactKeyVersion:      "v2",
				PrevRedactKeyVersion:  "v1",
				ElapsedSincePrev:      20 * time.Second,
				InputTokens:           10000,
				CacheReadTokens:       0,
				CacheWriteTokens:      10000,
			},
			wantReason: CacheReasonRedactKeyRotated,
			wantBroken: true,
		},
		{
			name: "prefix_mutated",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-4",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-a",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-mutated",
				PrevPrefixFingerprint: "pfx-orig",
				ElapsedSincePrev:      20 * time.Second,
				InputTokens:           10000,
				CacheReadTokens:       1000, // 10% < 50% threshold
				CacheWriteTokens:      9000,
			},
			wantReason: CacheReasonPrefixMutated,
			wantBroken: true,
		},
		{
			name: "protocol_translated",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-5",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-a",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-1",
				PrevPrefixFingerprint: "pfx-1",
				ProtocolTranslated:    true,
				ElapsedSincePrev:      20 * time.Second,
				InputTokens:           10000,
				CacheReadTokens:       0,
				CacheWriteTokens:      10000,
			},
			wantReason: CacheReasonProtocolTranslated,
			wantBroken: true,
		},
		{
			name: "ttl_expired_default_5m",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-6",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-a",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-1",
				PrevPrefixFingerprint: "pfx-1",
				ElapsedSincePrev:      6 * time.Minute,
				InputTokens:           10000,
				CacheReadTokens:       0,
				CacheWriteTokens:      10000,
			},
			wantReason: CacheReasonTTLExpired,
			wantBroken: true,
		},
		{
			name: "provider_miss_within_ttl_same_prefix",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-7",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-a",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-1",
				PrevPrefixFingerprint: "pfx-1",
				ElapsedSincePrev:      15 * time.Second,
				CacheTTL:              5 * time.Minute,
				InputTokens:           10000,
				CacheReadTokens:       0,
				CacheWriteTokens:      10000,
			},
			wantReason: CacheReasonProviderMiss,
			wantBroken: true,
		},
		{
			name: "precedence_deployment_switch_wins_over_prefix_and_ttl",
			obs: CacheObservation{
				AffinityFingerprint:   "fp-8",
				PublicModel:           "claude-sonnet-4-6",
				DeploymentID:          "dep-b",
				PrevDeploymentID:      "dep-a",
				PrefixFingerprint:     "pfx-2",
				PrevPrefixFingerprint: "pfx-1",
				ProtocolTranslated:    true,
				ElapsedSincePrev:      10 * time.Minute,
				InputTokens:           10000,
				CacheReadTokens:       0,
				CacheWriteTokens:      10000,
			},
			wantReason: CacheReasonDeploymentSwitched,
			wantBroken: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ev := ClassifyCacheBreak(tc.obs)
			if ev.Reason != tc.wantReason {
				t.Fatalf("got reason=%q, want %q", ev.Reason, tc.wantReason)
			}
			if ev.CacheBroken != tc.wantBroken {
				t.Fatalf("got cache_broken=%v, want %v", ev.CacheBroken, tc.wantBroken)
			}
			if tc.wantMinRate > 0 && ev.CacheHitRatio < tc.wantMinRate {
				t.Fatalf("got cache_hit_ratio=%.4f, want >= %.4f", ev.CacheHitRatio, tc.wantMinRate)
			}

			// Verify structured JSON serialization works cleanly.
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("marshal telemetry event: %v", err)
			}
			if !strings.Contains(string(raw), string(tc.wantReason)) {
				t.Fatalf("serialized telemetry missing reason %q: %s", tc.wantReason, string(raw))
			}
		})
	}
}

func TestHRWAndTelemetryConcurrentRace(t *testing.T) {
	pool := []Candidate{
		makeCandidate("dep-a", 10, 3, 1),
		makeCandidate("dep-b", 10, 2, 1),
		makeCandidate("dep-c", 10, 1, 1),
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				fp, src, ok := ExtractSignalFingerprint2026(SignalInput2026{
					OrgID:       "org-race",
					PrincipalID: fmt.Sprintf("u-%d", worker%4),
					PublicModel: "claude-sonnet-4-6",
					Headers: map[string]string{
						"X-Claude-Code-Session-Id": fmt.Sprintf("s-%d-%d", worker, i%25),
					},
				})
				if !ok {
					t.Errorf("worker %d iter %d: expected fingerprint", worker, i)
					return
				}
				res := RankStatelessHRW(pool, RankOptions{
					Fingerprint: fp,
					PublicModel: "claude-sonnet-4-6",
				})
				if len(res.Candidates) != 3 {
					t.Errorf("worker %d iter %d: expected 3 candidates", worker, i)
					return
				}
				ev := ClassifyCacheBreak(CacheObservation{
					AffinityFingerprint:   fp,
					PublicModel:           "claude-sonnet-4-6",
					SignalSource:          src,
					RoutingReason:         res.Reason,
					DeploymentID:          res.Candidates[0].DeploymentID,
					PrevDeploymentID:      res.Candidates[0].DeploymentID,
					PrefixFingerprint:     "pfx-stable",
					PrevPrefixFingerprint: "pfx-stable",
					ElapsedSincePrev:      10 * time.Second,
					InputTokens:           4000,
					CacheReadTokens:       3600,
				})
				if ev.Reason != CacheReasonEligibleHit {
					t.Errorf("worker %d iter %d: expected eligible_cache_hit, got %q", worker, i, ev.Reason)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestReviewFixes_CacheHitRatioAnthropicAndPriorAndCanonical(t *testing.T) {
	// Blocking #1: Anthropic-style split tokens (InputTokens < CacheRead + CacheWrite) or InputTokens=0
	// must NOT be misclassified as eligible_cache_hit when CacheWriteTokens dominates.
	ev1 := ClassifyCacheBreak(CacheObservation{
		InputTokens:      100,
		CacheReadTokens:  1000,
		CacheWriteTokens: 9000,
		PrevDeploymentID: "dep-a",
		DeploymentID:     "dep-b",
	})
	if !ev1.CacheBroken || ev1.Reason != CacheReasonDeploymentSwitched {
		t.Fatalf("expected cache broken deployment_switched, got %+v", ev1)
	}
	if ev1.CacheHitRatio > 0.15 {
		t.Fatalf("expected ratio <= 0.15, got %f", ev1.CacheHitRatio)
	}

	ev2 := ClassifyCacheBreak(CacheObservation{
		InputTokens:          0,
		CacheReadTokens:      1000,
		CacheWriteTokens:     9000,
		PrevRedactKeyVersion: "v1",
		RedactKeyVersion:     "v2",
	})
	if !ev2.CacheBroken || ev2.Reason != CacheReasonRedactKeyRotated {
		t.Fatalf("expected redact_key_rotated with PrevRedactKeyVersion-only prior, got %+v", ev2)
	}

	// Important #2: non-JSON text starting with a number must not collapse to the leading number.
	a := canonicalizeJSONOrTrim("1. tool A")
	b := canonicalizeJSONOrTrim("1. tool B")
	if a == b {
		t.Fatalf("non-JSON trailing text collided: %q == %q", a, b)
	}

	// Important #1: duplicate mixed-case headers must resolve deterministically.
	hdrs := map[string]string{"Session-Id": "upper-val", "session-id": "lower-val"}
	first := lookupSafeHeader(hdrs, "session-id")
	for i := 0; i < 50; i++ {
		if got := lookupSafeHeader(hdrs, "session-id"); got != first {
			t.Fatalf("non-deterministic header lookup: %q vs %q", got, first)
		}
	}
}
