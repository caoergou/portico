package affinity

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func newClock(start time.Time) (*time.Time, func() time.Time) {
	now := start
	return &now, func() time.Time { return now }
}

func makeCandidate(id string, priority, weight int, rev uint64) Candidate {
	return Candidate{
		DeploymentID:   id,
		Priority:       priority,
		Weight:         weight,
		Enabled:        true,
		InCooldown:     false,
		Authorized:     true,
		ConfigRevision: rev,
	}
}

func TestExtractSessionKeyPriority(t *testing.T) {
	t.Run("explicit_session_id_wins_all", func(t *testing.T) {
		k, src, ok := ExtractSessionKey(SessionInput{
			SessionID:           "sess-explicit",
			Headers:             map[string]string{"X-Session-Id": "sess-header"},
			PromptCacheKey:      "cache-key",
			ClaudeCodeSessionID: "cc-1",
			FirstSystemMessage:  "sys",
			FirstUserMessage:    "usr",
		})
		if !ok || src != SourceHeaderOrField || !strings.Contains(k, "sess-explicit") {
			t.Fatalf("got (%q, %q, %v), want SourceHeaderOrField with sess-explicit", k, src, ok)
		}
	})

	t.Run("header_x_session_id_case_insensitive", func(t *testing.T) {
		k, src, ok := ExtractSessionKey(SessionInput{
			Headers:        map[string]string{"X-Session-ID": "hdr-42"},
			PromptCacheKey: "cache-key",
		})
		if !ok || src != SourceHeaderOrField || !strings.Contains(k, "hdr-42") {
			t.Fatalf("got (%q, %q, %v), want SourceHeaderOrField with hdr-42", k, src, ok)
		}
	})

	t.Run("prompt_cache_key_second", func(t *testing.T) {
		k, src, ok := ExtractSessionKey(SessionInput{
			PromptCacheKey:      "pc-key-9",
			ClaudeCodeSessionID: "cc-9",
			FirstUserMessage:    "hello",
		})
		if !ok || src != SourcePromptCacheKey || !strings.Contains(k, "pc-key-9") {
			t.Fatalf("got (%q, %q, %v), want SourcePromptCacheKey", k, src, ok)
		}
	})

	t.Run("client_session_third", func(t *testing.T) {
		k1, src1, ok1 := ExtractSessionKey(SessionInput{
			ClaudeCodeSessionID: "claude-sess-1",
			FirstUserMessage:    "hello",
		})
		if !ok1 || src1 != SourceClientSession || !strings.Contains(k1, "claude-sess-1") {
			t.Fatalf("got (%q, %q, %v), want SourceClientSession for Claude Code", k1, src1, ok1)
		}
		k2, src2, ok2 := ExtractSessionKey(SessionInput{
			CodexSessionID:   "codex-sess-2",
			FirstUserMessage: "hello",
		})
		if !ok2 || src2 != SourceClientSession || !strings.Contains(k2, "codex-sess-2") {
			t.Fatalf("got (%q, %q, %v), want SourceClientSession for Codex", k2, src2, ok2)
		}
	})

	t.Run("message_hash_fourth", func(t *testing.T) {
		k1, src1, ok1 := ExtractSessionKey(SessionInput{
			FirstSystemMessage: "You are a helpful assistant.",
			FirstUserMessage:   "Explain Raft.",
		})
		k2, src2, ok2 := ExtractSessionKey(SessionInput{
			FirstSystemMessage: "You are a helpful assistant.",
			FirstUserMessage:   "Explain Raft.",
		})
		k3, _, _ := ExtractSessionKey(SessionInput{
			FirstSystemMessage: "You are a helpful assistant.",
			FirstUserMessage:   "Explain Paxos.",
		})
		if !ok1 || !ok2 || src1 != SourceMessageHash || src2 != SourceMessageHash {
			t.Fatalf("expected SourceMessageHash, got (%v, %q)", ok1, src1)
		}
		if k1 != k2 || k1 == k3 {
			t.Fatalf("message hash determinism/uniqueness failed: k1=%q k2=%q k3=%q", k1, k2, k3)
		}
	})

	t.Run("empty_returns_false", func(t *testing.T) {
		if k, src, ok := ExtractSessionKey(SessionInput{}); ok || k != "" || src != SourceNone {
			t.Fatalf("expected empty false, got (%q, %q, %v)", k, src, ok)
		}
	})
}

// Check Key: same_session_same_deployment
func TestSameSessionSameDeployment(t *testing.T) {
	store := NewStore(Config{})
	fp, _, ok := ExtractFingerprint("key-member-1", SessionInput{SessionID: "conv-100"})
	if !ok {
		t.Fatal("expected fingerprint")
	}

	candidates := []Candidate{
		makeCandidate("dep-a", 10, 1, 1),
		makeCandidate("dep-b", 10, 1, 1),
	}

	var chosen string
	for round := 0; round < 20; round++ {
		res := store.Rank(candidates, RankOptions{
			Fingerprint: fp,
			PublicModel: "gpt-5",
		})
		if len(res.Candidates) != 2 {
			t.Fatalf("round %d: expected 2 candidates, got %d", round, len(res.Candidates))
		}
		picked := res.Candidates[0]
		if round == 0 {
			if res.Reason != ReasonNewSession {
				t.Fatalf("round 0: expected ReasonNewSession, got %q", res.Reason)
			}
			chosen = picked.DeploymentID
		} else {
			if res.Reason != ReasonStickyHit {
				t.Fatalf("round %d: expected ReasonStickyHit, got %q", round, res.Reason)
			}
			if picked.DeploymentID != chosen {
				t.Fatalf("round %d: expected %q, got %q", round, chosen, picked.DeploymentID)
			}
		}
		if !store.Record(RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "gpt-5",
			DeploymentID:   picked.DeploymentID,
			ConfigRevision: picked.ConfigRevision,
			Success:        true,
		}) {
			t.Fatalf("round %d: expected Record to succeed", round)
		}
	}
}

// Check Key: new_sessions_follow_weight
func TestNewSessionsFollowWeight(t *testing.T) {
	store := NewStore(Config{})
	candidates := []Candidate{
		makeCandidate("dep-heavy", 10, 3, 1),
		makeCandidate("dep-light", 10, 1, 1),
	}

	counts := map[string]int{}
	const totalSessions = 400
	for i := 0; i < totalSessions; i++ {
		fp, _, ok := ExtractFingerprint("key-member-1", SessionInput{
			SessionID: fmt.Sprintf("new-session-%d", i),
		})
		if !ok {
			t.Fatalf("session %d: expected fingerprint", i)
		}
		res := store.Rank(candidates, RankOptions{
			Fingerprint: fp,
			PublicModel: "gpt-5",
		})
		if res.Reason != ReasonNewSession {
			t.Fatalf("session %d: expected ReasonNewSession, got %q", i, res.Reason)
		}
		counts[res.Candidates[0].DeploymentID]++
	}

	heavy := counts["dep-heavy"]
	light := counts["dep-light"]
	if heavy != 300 || light != 100 {
		t.Fatalf("expected 300:100 distribution for 3:1 weight, got %d:%d", heavy, light)
	}
}

// Check Key: sticks_to_actual_answerer
func TestSticksToActualAnswerer(t *testing.T) {
	store := NewStore(Config{})
	fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "failover-sess"})
	candidates := []Candidate{
		makeCandidate("dep-primary", 10, 1, 1),
		makeCandidate("dep-backup", 10, 1, 1),
	}

	// Round 1: primary is ranked first, fails, backup actually answers.
	r1 := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "claude-sonnet"})
	if r1.Reason != ReasonNewSession {
		t.Fatalf("expected ReasonNewSession, got %q", r1.Reason)
	}
	actual := r1.Candidates[1]
	store.Record(RecordOutcome{
		Fingerprint:    fp,
		PublicModel:    "claude-sonnet",
		DeploymentID:   actual.DeploymentID,
		ConfigRevision: actual.ConfigRevision,
		Success:        true,
	})

	// Round 2: must stick to the backup that actually answered.
	r2 := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "claude-sonnet"})
	if r2.Reason != ReasonStickyHit {
		t.Fatalf("expected ReasonStickyHit, got %q", r2.Reason)
	}
	if r2.Candidates[0].DeploymentID != actual.DeploymentID {
		t.Fatalf("expected sticky to actual answerer %q, got %q", actual.DeploymentID, r2.Candidates[0].DeploymentID)
	}
}

// Check Key: zero_usage_failure_not_recorded
func TestZeroUsageFailureNotRecorded(t *testing.T) {
	store := NewStore(Config{})
	fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "zero-usage-sess"})
	candidates := []Candidate{
		makeCandidate("dep-a", 10, 1, 1),
		makeCandidate("dep-b", 10, 1, 1),
	}

	// Round 1: dep-a succeeds and is recorded.
	if !store.Record(RecordOutcome{
		Fingerprint:    fp,
		PublicModel:    "gpt-5",
		DeploymentID:   "dep-a",
		ConfigRevision: 1,
		Success:        true,
	}) {
		t.Fatal("expected initial record to succeed")
	}

	// Round 2: dep-b fails with zero usage -> must NOT overwrite dep-a.
	if store.Record(RecordOutcome{
		Fingerprint:      fp,
		PublicModel:      "gpt-5",
		DeploymentID:     "dep-b",
		ConfigRevision:   1,
		ZeroUsageFailure: true,
	}) {
		t.Fatal("zero-usage failure must not be recorded")
	}

	// Round 3: still sticks to dep-a.
	res := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
	if res.Reason != ReasonStickyHit || res.Candidates[0].DeploymentID != "dep-a" {
		t.Fatalf("expected sticky hit on dep-a, got reason=%q first=%q", res.Reason, res.Candidates[0].DeploymentID)
	}

	// AcceptedStream (partial output before disconnect) MUST be recorded.
	if !store.Record(RecordOutcome{
		Fingerprint:    fp,
		PublicModel:    "gpt-5",
		DeploymentID:   "dep-b",
		ConfigRevision: 1,
		AcceptedStream: true,
	}) {
		t.Fatal("accepted stream must be recorded")
	}
	resAfterStream := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
	if resAfterStream.Reason != ReasonStickyHit || resAfterStream.Candidates[0].DeploymentID != "dep-b" {
		t.Fatalf("expected sticky hit on dep-b after accepted stream, got reason=%q first=%q", resAfterStream.Reason, resAfterStream.Candidates[0].DeploymentID)
	}
}

// Check Key: release_on_cooldown
func TestReleaseOnCooldown(t *testing.T) {
	store := NewStore(Config{})
	fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "cooldown-sess"})

	store.Record(RecordOutcome{
		Fingerprint:    fp,
		PublicModel:    "gpt-5",
		DeploymentID:   "dep-a",
		ConfigRevision: 1,
		Success:        true,
	})

	depA := makeCandidate("dep-a", 10, 1, 1)
	depA.InCooldown = true
	depB := makeCandidate("dep-b", 10, 1, 1)

	res := store.Rank([]Candidate{depA, depB}, RankOptions{
		Fingerprint: fp,
		PublicModel: "gpt-5",
	})
	if res.Reason != ReasonCooldown {
		t.Fatalf("expected ReasonCooldown, got %q", res.Reason)
	}
	if res.ReleasedDeploymentID != "dep-a" {
		t.Fatalf("expected ReleasedDeploymentID=dep-a, got %q", res.ReleasedDeploymentID)
	}
	if len(res.Candidates) != 1 || res.Candidates[0].DeploymentID != "dep-b" {
		t.Fatalf("expected fallback to dep-b, got %+v", res.Candidates)
	}
}

// Check Key: release_on_revoke_or_revision (+ disabled & TTL expiry)
func TestReleaseOnRevokeOrRevision(t *testing.T) {
	t.Run("revoked_refuses_when_no_authorized_left", func(t *testing.T) {
		store := NewStore(Config{})
		fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "revoke-sess"})
		store.Record(RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 3,
			Success:        true,
		})

		depA := makeCandidate("dep-a", 10, 1, 3)
		depA.Authorized = false

		res := store.Rank([]Candidate{depA}, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
		if res.Reason != ReasonRevoked {
			t.Fatalf("expected ReasonRevoked, got %q", res.Reason)
		}
		if res.ReleasedDeploymentID != "dep-a" {
			t.Fatalf("expected ReleasedDeploymentID=dep-a, got %q", res.ReleasedDeploymentID)
		}
		if len(res.Candidates) != 0 {
			t.Fatalf("expected 0 eligible candidates on full revoke, got %d", len(res.Candidates))
		}
	})

	t.Run("revision_changed_releases_and_reselects", func(t *testing.T) {
		store := NewStore(Config{})
		fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "rev-sess"})
		store.Record(RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 3,
			Success:        true,
		})

		candidates := []Candidate{
			makeCandidate("dep-a", 10, 1, 4), // revision bumped 3 -> 4
			makeCandidate("dep-b", 10, 1, 1),
		}
		res := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
		if res.Reason != ReasonRevisionChanged {
			t.Fatalf("expected ReasonRevisionChanged, got %q", res.Reason)
		}
		if res.ReleasedDeploymentID != "dep-a" {
			t.Fatalf("expected ReleasedDeploymentID=dep-a, got %q", res.ReleasedDeploymentID)
		}
		if len(res.Candidates) != 2 {
			t.Fatalf("expected both eligible candidates after revision change, got %d", len(res.Candidates))
		}
	})

	t.Run("disabled_releases", func(t *testing.T) {
		store := NewStore(Config{})
		fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "disabled-sess"})
		store.Record(RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 1,
			Success:        true,
		})

		depA := makeCandidate("dep-a", 10, 1, 1)
		depA.Enabled = false
		depB := makeCandidate("dep-b", 10, 1, 1)

		res := store.Rank([]Candidate{depA, depB}, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
		if res.Reason != ReasonDisabled || len(res.Candidates) != 1 || res.Candidates[0].DeploymentID != "dep-b" {
			t.Fatalf("expected ReasonDisabled fallback to dep-b, got reason=%q cands=%+v", res.Reason, res.Candidates)
		}
	})

	t.Run("ttl_expired_releases", func(t *testing.T) {
		now, clock := newClock(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
		store := NewStore(Config{TTL: 30 * time.Minute, Now: clock})
		fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "ttl-sess"})

		store.Record(RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 1,
			Success:        true,
		})

		*now = now.Add(31 * time.Minute)
		res := store.Rank([]Candidate{
			makeCandidate("dep-a", 10, 1, 1),
			makeCandidate("dep-b", 10, 1, 1),
		}, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
		if res.Reason != ReasonExpired || res.ReleasedDeploymentID != "dep-a" {
			t.Fatalf("expected ReasonExpired for dep-a, got reason=%q released=%q", res.Reason, res.ReleasedDeploymentID)
		}
	})
}

// Check Key: higher_priority_recovery
func TestHigherPriorityRecovery(t *testing.T) {
	store := NewStore(Config{})
	fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "prio-sess"})

	// Round 1: high-priority tier is in cooldown, low-priority tier answers.
	highDown := makeCandidate("dep-high", 100, 1, 1)
	highDown.InCooldown = true
	low := makeCandidate("dep-low", 10, 1, 1)

	r1 := store.Rank([]Candidate{highDown, low}, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
	if len(r1.Candidates) != 1 || r1.Candidates[0].DeploymentID != "dep-low" {
		t.Fatalf("expected dep-low when high tier is down, got %+v", r1.Candidates)
	}
	store.Record(RecordOutcome{
		Fingerprint:    fp,
		PublicModel:    "gpt-5",
		DeploymentID:   "dep-low",
		ConfigRevision: 1,
		Success:        true,
	})

	// Round 2: high-priority tier recovers -> must immediately return to high tier.
	highHealthy := makeCandidate("dep-high", 100, 1, 1)
	r2 := store.Rank([]Candidate{low, highHealthy}, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
	if r2.Reason != ReasonHigherPriorityRecovered {
		t.Fatalf("expected ReasonHigherPriorityRecovered, got %q", r2.Reason)
	}
	if r2.ReleasedDeploymentID != "dep-low" {
		t.Fatalf("expected ReleasedDeploymentID=dep-low, got %q", r2.ReleasedDeploymentID)
	}
	if r2.Candidates[0].DeploymentID != "dep-high" {
		t.Fatalf("expected dep-high first, got %q", r2.Candidates[0].DeploymentID)
	}
}

// Check Key: subagent_separate
func TestSubagentSeparate(t *testing.T) {
	store := NewStore(Config{})

	mainFP, _, okMain := ExtractFingerprint("key-member-1", SessionInput{
		ClaudeCodeSessionID: "shared-client-session",
	})
	sub1FP, _, okSub1 := ExtractFingerprint("key-member-1", SessionInput{
		ClaudeCodeSessionID: "shared-client-session",
		IsSubagent:          true,
		SubagentID:          "subagent-1",
	})
	sub2FP, _, okSub2 := ExtractFingerprint("key-member-1", SessionInput{
		ClaudeCodeSessionID: "shared-client-session",
		IsSubagent:          true,
		SubagentID:          "subagent-2",
	})
	subAnonFP, _, okSubAnon := ExtractFingerprint("key-member-1", SessionInput{
		ClaudeCodeSessionID: "shared-client-session",
		IsSubagent:          true,
	})
	if !okMain || !okSub1 || !okSub2 || !okSubAnon {
		t.Fatal("expected all fingerprints to succeed")
	}
	if mainFP == sub1FP || mainFP == subAnonFP || sub1FP == sub2FP {
		t.Fatalf("subagent fingerprints must be distinct from main and each other: main=%q sub1=%q sub2=%q anon=%q",
			mainFP, sub1FP, sub2FP, subAnonFP)
	}

	candidates := []Candidate{
		makeCandidate("dep-a", 10, 1, 1),
		makeCandidate("dep-b", 10, 1, 1),
	}
	store.Record(RecordOutcome{Fingerprint: mainFP, PublicModel: "claude", DeploymentID: "dep-a", ConfigRevision: 1, Success: true})
	store.Record(RecordOutcome{Fingerprint: sub1FP, PublicModel: "claude", DeploymentID: "dep-b", ConfigRevision: 1, Success: true})

	mainRes := store.Rank(candidates, RankOptions{Fingerprint: mainFP, PublicModel: "claude"})
	sub1Res := store.Rank(candidates, RankOptions{Fingerprint: sub1FP, PublicModel: "claude"})
	sub2Res := store.Rank(candidates, RankOptions{Fingerprint: sub2FP, PublicModel: "claude"})

	if mainRes.Reason != ReasonStickyHit || mainRes.Candidates[0].DeploymentID != "dep-a" {
		t.Fatalf("main session expected dep-a, got reason=%q first=%q", mainRes.Reason, mainRes.Candidates[0].DeploymentID)
	}
	if sub1Res.Reason != ReasonStickyHit || sub1Res.Candidates[0].DeploymentID != "dep-b" {
		t.Fatalf("subagent-1 expected dep-b, got reason=%q first=%q", sub1Res.Reason, sub1Res.Candidates[0].DeploymentID)
	}
	if sub2Res.Reason != ReasonNewSession {
		t.Fatalf("subagent-2 expected ReasonNewSession, got %q", sub2Res.Reason)
	}
}

// Check Key: pin_and_filters_win
func TestPinAndFiltersWin(t *testing.T) {
	store := NewStore(Config{})
	fp, _, _ := ExtractFingerprint("key-member-1", SessionInput{SessionID: "pin-sess"})
	store.Record(RecordOutcome{
		Fingerprint:    fp,
		PublicModel:    "gpt-5",
		DeploymentID:   "dep-b",
		ConfigRevision: 1,
		Success:        true,
	})

	candidates := []Candidate{
		makeCandidate("dep-a", 10, 1, 1),
		makeCandidate("dep-b", 10, 1, 1),
	}

	for _, tc := range []struct {
		name string
		opts RankOptions
		want Reason
	}{
		{
			name: "pinned_channel",
			opts: RankOptions{Fingerprint: fp, PublicModel: "gpt-5", PinnedChannel: "dep-a"},
			want: ReasonPinnedOrFiltered,
		},
		{
			name: "only_filter",
			opts: RankOptions{Fingerprint: fp, PublicModel: "gpt-5", HasOnlyFilter: true},
			want: ReasonPinnedOrFiltered,
		},
		{
			name: "ignore_filter",
			opts: RankOptions{Fingerprint: fp, PublicModel: "gpt-5", HasIgnoreFilter: true},
			want: ReasonPinnedOrFiltered,
		},
		{
			name: "model_affinity_disabled_opt",
			opts: RankOptions{Fingerprint: fp, PublicModel: "gpt-5", ModelAffinityDisabled: true},
			want: ReasonModelDisabled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := store.Rank(candidates, tc.opts)
			if res.Reason != tc.want {
				t.Fatalf("expected reason %q, got %q", tc.want, res.Reason)
			}
			if tc.want == ReasonPinnedOrFiltered && res.Candidates[0].DeploymentID != "dep-a" {
				t.Fatalf("expected caller order preserved (dep-a first), got %q", res.Candidates[0].DeploymentID)
			}
		})
	}

	// Per-model toggle on Store.
	store.SetModelEnabled("gpt-5", false)
	if store.IsModelEnabled("gpt-5") {
		t.Fatal("expected gpt-5 affinity disabled")
	}
	res := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
	if res.Reason != ReasonModelDisabled {
		t.Fatalf("expected ReasonModelDisabled after SetModelEnabled(false), got %q", res.Reason)
	}
}

// Check Key: fingerprint_only
func TestFingerprintOnly(t *testing.T) {
	store := NewStore(Config{})
	const (
		secretKeyID     = "SECRET_KEYID_MARKER_7733"
		secretSessionID = "SECRET_SESSION_MARKER_9911"
		secretCacheKey  = "SECRET_CACHE_MARKER_4422"
		secretSystemMsg = "SECRET_SYSTEM_PROMPT_MARKER_8811"
		secretUserMsg   = "SECRET_USER_MSG_MARKER_6655"
	)

	inputs := []SessionInput{
		{SessionID: secretSessionID},
		{PromptCacheKey: secretCacheKey},
		{FirstSystemMessage: secretSystemMsg, FirstUserMessage: secretUserMsg},
	}

	candidates := []Candidate{makeCandidate("dep-a", 10, 1, 1)}
	var dumped strings.Builder
	for _, in := range inputs {
		fp, _, ok := ExtractFingerprint(secretKeyID, in)
		if !ok {
			t.Fatalf("expected fingerprint for %+v", in)
		}
		store.Record(RecordOutcome{
			Fingerprint:    fp,
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 1,
			Success:        true,
		})
		res := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
		fmt.Fprintf(&dumped, "%+v\n", res)
	}

	snap := store.Snapshot()
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	dumped.Write(rawJSON)

	// Also inspect internal map keys/values directly.
	store.mu.Lock()
	for k, elem := range store.items {
		fmt.Fprintf(&dumped, "key=%+v val=%+v\n", k, elem.Value.(*lruItem).entry)
	}
	store.mu.Unlock()

	blob := dumped.String()
	for _, marker := range []string{
		secretKeyID,
		secretSessionID,
		secretCacheKey,
		secretSystemMsg,
		secretUserMsg,
	} {
		if strings.Contains(blob, marker) {
			t.Fatalf("privacy leak: marker %q found in affinity state/export", marker)
		}
	}
}

// Check Key: no_cross_member_leak
func TestNoCrossMemberLeak(t *testing.T) {
	store := NewStore(Config{})
	const sharedSession = "same-session-id-across-members"

	aliceFP, _, _ := ExtractFingerprint("key-alice", SessionInput{SessionID: sharedSession})
	bobFP, _, _ := ExtractFingerprint("key-bob", SessionInput{SessionID: sharedSession})
	if aliceFP == bobFP {
		t.Fatalf("different members must never produce the same fingerprint: %q", aliceFP)
	}

	candidates := []Candidate{
		makeCandidate("dep-a", 10, 1, 1),
		makeCandidate("dep-b", 10, 1, 1),
	}

	// Alice binds to dep-b.
	store.Record(RecordOutcome{
		Fingerprint:    aliceFP,
		PublicModel:    "gpt-5",
		DeploymentID:   "dep-b",
		ConfigRevision: 1,
		Success:        true,
	})

	// Bob must NOT inherit Alice's sticky binding.
	bobRes := store.Rank(candidates, RankOptions{Fingerprint: bobFP, PublicModel: "gpt-5"})
	if bobRes.Reason != ReasonNewSession {
		t.Fatalf("expected Bob to get ReasonNewSession, got %q", bobRes.Reason)
	}

	// Alice still sticks to dep-b.
	aliceRes := store.Rank(candidates, RankOptions{Fingerprint: aliceFP, PublicModel: "gpt-5"})
	if aliceRes.Reason != ReasonStickyHit || aliceRes.Candidates[0].DeploymentID != "dep-b" {
		t.Fatalf("expected Alice sticky hit on dep-b, got reason=%q first=%q", aliceRes.Reason, aliceRes.Candidates[0].DeploymentID)
	}
}

// Check Key: bounded_memory
func TestBoundedMemory(t *testing.T) {
	const capacity = 50
	store := NewStore(Config{Capacity: capacity})
	candidates := []Candidate{makeCandidate("dep-a", 10, 1, 1)}

	// Insert first 50 entries: sess-0 .. sess-49.
	fps := make([]string, 100)
	for i := 0; i < 100; i++ {
		fp, _, _ := ExtractFingerprint("key-1", SessionInput{SessionID: fmt.Sprintf("sess-%d", i)})
		fps[i] = fp
	}
	for i := 0; i < capacity; i++ {
		store.Record(RecordOutcome{
			Fingerprint:    fps[i],
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 1,
			Success:        true,
		})
	}

	// Touch sess-0 via Rank so it becomes most-recently-used (proves LRU, not FIFO).
	touchRes := store.Rank(candidates, RankOptions{Fingerprint: fps[0], PublicModel: "gpt-5"})
	if touchRes.Reason != ReasonStickyHit {
		t.Fatalf("expected sess-0 to be sticky before overflow, got %q", touchRes.Reason)
	}

	// Insert 10 more entries -> should evict sess-1..sess-10, NOT sess-0.
	for i := capacity; i < capacity+10; i++ {
		store.Record(RecordOutcome{
			Fingerprint:    fps[i],
			PublicModel:    "gpt-5",
			DeploymentID:   "dep-a",
			ConfigRevision: 1,
			Success:        true,
		})
	}

	if got := store.Len(); got != capacity {
		t.Fatalf("expected store.Len() == %d, got %d", capacity, got)
	}

	// sess-0 must still be present; sess-1 must have been evicted.
	res0 := store.Rank(candidates, RankOptions{Fingerprint: fps[0], PublicModel: "gpt-5"})
	if res0.Reason != ReasonStickyHit {
		t.Fatalf("expected recently-touched sess-0 to survive LRU eviction, got %q", res0.Reason)
	}
	res1 := store.Rank(candidates, RankOptions{Fingerprint: fps[1], PublicModel: "gpt-5"})
	if res1.Reason != ReasonNewSession {
		t.Fatalf("expected least-recently-used sess-1 to be evicted, got %q", res1.Reason)
	}
}

// Check Key: cache_read_observed (simulated upstream prefix cache)
func TestCacheReadObserved(t *testing.T) {
	runSim := func(affinityEnabled bool) (cacheReadTokens, cacheWriteTokens int) {
		store := NewStore(Config{})
		store.SetModelEnabled("gpt-5", affinityEnabled)
		fp, _, _ := ExtractFingerprint("key-1", SessionInput{SessionID: "long-coding-session"})
		candidates := []Candidate{
			makeCandidate("dep-a", 10, 1, 1),
			makeCandidate("dep-b", 10, 1, 1),
		}
		warmPrefix := map[string]bool{}
		for turn := 0; turn < 10; turn++ {
			res := store.Rank(candidates, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
			picked := res.Candidates[0]
			if warmPrefix[picked.DeploymentID] {
				cacheReadTokens += 1000
			} else {
				cacheWriteTokens += 1000
				warmPrefix[picked.DeploymentID] = true
			}
			store.Record(RecordOutcome{
				Fingerprint:    fp,
				PublicModel:    "gpt-5",
				DeploymentID:   picked.DeploymentID,
				ConfigRevision: picked.ConfigRevision,
				Success:        true,
			})
		}
		return cacheReadTokens, cacheWriteTokens
	}

	onRead, onWrite := runSim(true)
	offRead, offWrite := runSim(false)
	if onRead <= offRead || onWrite >= offWrite {
		t.Fatalf("expected affinity ON to improve cache reuse: ON(read=%d,write=%d) vs OFF(read=%d,write=%d)",
			onRead, onWrite, offRead, offWrite)
	}
}

// Check Key: race
func TestConcurrentRace(t *testing.T) {
	store := NewStore(Config{Capacity: 128, TTL: time.Minute})
	candidates := []Candidate{
		makeCandidate("dep-a", 10, 3, 1),
		makeCandidate("dep-b", 10, 1, 1),
		makeCandidate("dep-c", 5, 1, 1),
	}

	var wg sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				keyID := fmt.Sprintf("key-%d", worker%4)
				sessID := fmt.Sprintf("sess-%d", (worker*17+i)%200)
				fp, _, _ := ExtractFingerprint(keyID, SessionInput{
					SessionID:  sessID,
					IsSubagent: i%5 == 0,
				})
				res := store.Rank(candidates, RankOptions{
					Fingerprint: fp,
					PublicModel: "gpt-5",
				})
				if len(res.Candidates) > 0 {
					picked := res.Candidates[0]
					store.Record(RecordOutcome{
						Fingerprint:      fp,
						PublicModel:      "gpt-5",
						DeploymentID:     picked.DeploymentID,
						ConfigRevision:   picked.ConfigRevision,
						Success:          i%7 != 0,
						ZeroUsageFailure: i%7 == 0,
					})
				}
				if i%40 == 0 {
					_ = store.Snapshot()
					_ = store.Len()
				}
				if i%50 == 0 {
					store.SetModelEnabled("other-model", i%100 == 0)
				}
			}
		}(g)
	}
	wg.Wait()

	if store.Len() > 128 {
		t.Fatalf("store exceeded capacity under concurrency: %d > 128", store.Len())
	}
}

func TestReviewFixes_ZeroUsageGuardAndSubagentFramingAndPinnedFilter(t *testing.T) {
	// 1. ZeroUsageFailure must take precedence even if AcceptedStream or Success is true.
	s := NewStore(Config{})
	fp := Fingerprint("key-z", "sess-z")
	if !s.Record(RecordOutcome{Fingerprint: fp, PublicModel: "gpt-5", DeploymentID: "dep-a", ConfigRevision: 1, Success: true}) {
		t.Fatalf("expected initial record to succeed")
	}
	if s.Record(RecordOutcome{Fingerprint: fp, PublicModel: "gpt-5", DeploymentID: "dep-b", ConfigRevision: 1, ZeroUsageFailure: true, AcceptedStream: true}) {
		t.Fatalf("ZeroUsageFailure must block recording even when AcceptedStream=true")
	}
	if s.Record(RecordOutcome{Fingerprint: fp, PublicModel: "gpt-5", DeploymentID: "dep-b", ConfigRevision: 1, ZeroUsageFailure: true, Success: true}) {
		t.Fatalf("ZeroUsageFailure must block recording even when Success=true")
	}
	cands := []Candidate{
		{DeploymentID: "dep-a", Priority: 10, Weight: 1, Enabled: true, Authorized: true, ConfigRevision: 1},
		{DeploymentID: "dep-b", Priority: 10, Weight: 1, Enabled: true, Authorized: true, ConfigRevision: 1},
	}
	res := s.Rank(cands, RankOptions{Fingerprint: fp, PublicModel: "gpt-5"})
	if res.Reason != ReasonStickyHit || len(res.Candidates) == 0 || res.Candidates[0].DeploymentID != "dep-a" {
		t.Fatalf("expected sticky binding to remain dep-a, got %+v", res)
	}

	// 2. Subagent framing must not collide between anonymous subagent, SubagentID="true", or crafted SessionID.
	fpAnon, _, ok := ExtractFingerprint("key-s", SessionInput{SessionID: "sess-1", IsSubagent: true})
	if !ok {
		t.Fatalf("expected anonymous subagent fingerprint")
	}
	fpNamedTrue, _, ok := ExtractFingerprint("key-s", SessionInput{SessionID: "sess-1", IsSubagent: true, SubagentID: "true"})
	if !ok {
		t.Fatalf("expected named subagent fingerprint")
	}
	fpCrafted, _, ok := ExtractFingerprint("key-s", SessionInput{SessionID: "sess-1\x00subagent:true"})
	if !ok {
		t.Fatalf("expected crafted session fingerprint")
	}
	if fpAnon == fpNamedTrue || fpAnon == fpCrafted || fpNamedTrue == fpCrafted {
		t.Fatalf("subagent framing collision detected: anon=%s namedTrue=%s crafted=%s", fpAnon, fpNamedTrue, fpCrafted)
	}

	// 3. Pinned/filtered bypass must still drop ineligible (disabled/cooldown/revoked) candidates.
	mixed := []Candidate{
		{DeploymentID: "dep-disabled", Priority: 10, Weight: 1, Enabled: false, Authorized: true, ConfigRevision: 1},
		{DeploymentID: "dep-cooldown", Priority: 10, Weight: 1, Enabled: true, InCooldown: true, Authorized: true, ConfigRevision: 1},
		{DeploymentID: "dep-ok", Priority: 10, Weight: 1, Enabled: true, Authorized: true, ConfigRevision: 1},
	}
	pinRes := s.Rank(mixed, RankOptions{Fingerprint: fp, PublicModel: "gpt-5", PinnedChannel: "ch-1"})
	if pinRes.Reason != ReasonPinnedOrFiltered || len(pinRes.Candidates) != 1 || pinRes.Candidates[0].DeploymentID != "dep-ok" {
		t.Fatalf("expected pinned bypass to filter ineligible candidates, got %+v", pinRes)
	}
}
