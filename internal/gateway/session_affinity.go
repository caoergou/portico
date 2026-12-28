package gateway

import (
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/affinity"
)

const maxSessionAffinityEvents = 512

// AffinityTraceReason is the canonical trace reason recorded for each managed
// routing decision under AFF1 (#43). It explains whether a call reused a
// sticky session binding or why it did not.
type AffinityTraceReason string

const (
	AffinityReasonReused               AffinityTraceReason = "reused"
	AffinityReasonMissNew              AffinityTraceReason = "miss_new"
	AffinityReasonMissExpired          AffinityTraceReason = "miss_expired"
	AffinityReasonReleasedCooldown     AffinityTraceReason = "released_cooldown"
	AffinityReasonReleasedDisabled     AffinityTraceReason = "released_disabled"
	AffinityReasonReleasedRevoked      AffinityTraceReason = "released_revoked"
	AffinityReasonReleasedRevision     AffinityTraceReason = "released_revision"
	AffinityReasonReleasedMissing      AffinityTraceReason = "released_missing"
	AffinityReasonReleasedHigherTier   AffinityTraceReason = "released_higher_tier"
	AffinityReasonSkippedPin           AffinityTraceReason = "skipped_pin"
	AffinityReasonSkippedDisabledModel AffinityTraceReason = "skipped_disabled_model"
	AffinityReasonNoSessionKey         AffinityTraceReason = "no_session_key"
)

// SessionAffinityEvent is a privacy-safe trace record of one session-affinity
// routing decision. It stores only the irreversible member-scoped fingerprint,
// never raw session IDs, API keys, or prompt text.
type SessionAffinityEvent struct {
	RequestID            string              `json:"request_id,omitempty"`
	Fingerprint          string              `json:"fingerprint,omitempty"`
	Model                string              `json:"model"`
	Source               string              `json:"source,omitempty"`
	Reason               AffinityTraceReason `json:"reason"`
	DeploymentID         string              `json:"deployment_id,omitempty"`
	ReleasedDeploymentID string              `json:"released_deployment_id,omitempty"`
	At                   time.Time           `json:"at"`
}

// affinityTraceReason maps an internal/affinity.Reason to the canonical AFF1
// trace reason string.
func affinityTraceReason(r affinity.Reason) AffinityTraceReason {
	switch r {
	case affinity.ReasonStickyHit:
		return AffinityReasonReused
	case affinity.ReasonNewSession, affinity.ReasonHRWSelected:
		return AffinityReasonMissNew
	case affinity.ReasonExpired:
		return AffinityReasonMissExpired
	case affinity.ReasonCooldown:
		return AffinityReasonReleasedCooldown
	case affinity.ReasonDisabled:
		return AffinityReasonReleasedDisabled
	case affinity.ReasonRevoked:
		return AffinityReasonReleasedRevoked
	case affinity.ReasonRevisionChanged:
		return AffinityReasonReleasedRevision
	case affinity.ReasonDeploymentMissing:
		return AffinityReasonReleasedMissing
	case affinity.ReasonHigherPriorityRecovered:
		return AffinityReasonReleasedHigherTier
	case affinity.ReasonPinnedOrFiltered:
		return AffinityReasonSkippedPin
	case affinity.ReasonModelDisabled:
		return AffinityReasonSkippedDisabledModel
	default:
		return AffinityReasonNoSessionKey
	}
}

// SetModelAffinityEnabled enables or disables sticky session affinity for a
// single public model.
func (g *Gateway) SetModelAffinityEnabled(publicModel string, enabled bool) {
	if g == nil || g.affinity.store == nil {
		return
	}
	g.affinity.store.SetModelEnabled(publicModel, enabled)
}

// IsModelAffinityEnabled reports whether sticky session affinity is enabled for
// publicModel.
func (g *Gateway) IsModelAffinityEnabled(publicModel string) bool {
	if g == nil || g.affinity.store == nil {
		return true
	}
	return g.affinity.store.IsModelEnabled(publicModel)
}

// SessionAffinityEvents returns a copy of recent bounded session-affinity trace
// events, oldest first.
func (g *Gateway) SessionAffinityEvents() []SessionAffinityEvent {
	if g == nil {
		return nil
	}
	g.affinity.mu.Lock()
	defer g.affinity.mu.Unlock()
	return slices.Clone(g.affinity.traceEvents)
}

// SessionAffinityEventForRequest returns the most recent affinity trace event
// recorded for requestID, if any.
func (g *Gateway) SessionAffinityEventForRequest(requestID string) (SessionAffinityEvent, bool) {
	if g == nil || requestID == "" {
		return SessionAffinityEvent{}, false
	}
	g.affinity.mu.Lock()
	defer g.affinity.mu.Unlock()
	for i := len(g.affinity.traceEvents) - 1; i >= 0; i-- {
		if g.affinity.traceEvents[i].RequestID == requestID {
			return g.affinity.traceEvents[i], true
		}
	}
	return SessionAffinityEvent{}, false
}

func (g *Gateway) recordSessionAffinityEvent(ev SessionAffinityEvent) {
	if g == nil {
		return
	}
	if ev.At.IsZero() {
		ev.At = g.router().nowTime()
	}
	g.affinity.mu.Lock()
	defer g.affinity.mu.Unlock()
	if len(g.affinity.traceEvents) >= maxSessionAffinityEvents {
		copy(g.affinity.traceEvents, g.affinity.traceEvents[1:])
		g.affinity.traceEvents[len(g.affinity.traceEvents)-1] = ev
		return
	}
	g.affinity.traceEvents = append(g.affinity.traceEvents, ev)
}

// extractSessionAffinityKey derives the session key in the strict AFF1 (#43)
// priority order and mixes it with the caller's stable key ID into an
// irreversible fingerprint:
//  1. explicit session ID header/field (session_id / x-session-id)
//  2. prompt_cache_key field/header
//  3. client's own session field (Anthropic/OpenAI/Claude Code/Codex metadata)
//  4. SHA-256 hash of first system message + first user message
func extractSessionAffinityKey(keyID string, r *http.Request, body map[string]any) (string, affinity.SessionSource, bool) {
	if strings.TrimSpace(keyID) == "" {
		return "", affinity.SourceNone, false
	}
	hdrMap := map[string]string{}
	if r != nil {
		for k, vals := range r.Header {
			if len(vals) == 0 {
				continue
			}
			lk := strings.ToLower(strings.TrimSpace(k))
			switch lk {
			case "authorization", "x-api-key", "x-goog-api-key", "cookie":
				continue
			}
			if v := strings.TrimSpace(vals[0]); v != "" {
				hdrMap[lk] = v
			}
		}
		if hdrMap["x-session-id"] == "" {
			if v := firstNonEmptyStr(hdrMap["x-portico-session-id"], hdrMap["x-portico-run-id"]); v != "" {
				hdrMap["x-session-id"] = v
			}
		}
	}

	var sessionID, promptCacheKey, clientSess, claudeSess, codexSess string
	if body != nil {
		sessionID, _ = body["session_id"].(string)
		promptCacheKey, _ = body["prompt_cache_key"].(string)
		if meta, ok := body["metadata"].(map[string]any); ok {
			if uid, _ := meta["user_id"].(string); strings.Contains(uid, "_session_") {
				clientSess = strings.TrimSpace(uid)
			}
			if clientSess == "" {
				if sid, _ := meta["session_id"].(string); strings.TrimSpace(sid) != "" {
					clientSess = strings.TrimSpace(sid)
				}
			}
		}
		if clientSess == "" {
			switch conv := body["conversation"].(type) {
			case string:
				clientSess = strings.TrimSpace(conv)
			case map[string]any:
				if id, _ := conv["id"].(string); strings.TrimSpace(id) != "" {
					clientSess = strings.TrimSpace(id)
				}
			}
		}
	}
	if claudeSess = hdrMap["x-claude-code-session-id"]; claudeSess == "" {
		claudeSess = hdrMap["x-opencode-session"]
	}
	if codexSess = hdrMap["x-codex-session-id"]; codexSess == "" {
		codexSess = firstNonEmptyStr(hdrMap["session-id"], hdrMap["thread-id"])
	}

	_, sysPrompt, firstUser := extractCanonicalPrefixParts(body)
	subID := firstNonEmptyStr(hdrMap["x-subagent-id"], hdrMap["x-claude-code-subagent-id"])
	isSub := strings.EqualFold(hdrMap["x-claude-subagent"], "true") || hdrMap["x-claude-subagent"] == "1"

	return affinity.ExtractFingerprint(keyID, affinity.SessionInput{
		SessionID:           sessionID,
		Headers:             hdrMap,
		PromptCacheKey:      promptCacheKey,
		ClientSessionID:     clientSess,
		ClaudeCodeSessionID: claudeSess,
		CodexSessionID:      codexSess,
		IsSubagent:          isSub,
		SubagentID:          subID,
		FirstSystemMessage:  sysPrompt,
		FirstUserMessage:    firstUser,
	})
}
