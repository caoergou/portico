package gateway

import (
	"time"

	"github.com/caoergou/tollarch/internal/affinity"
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
