package affinity

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"strconv"
	"strings"
)

const (
	hrwHashDomain = "portico:affinity:v1:hrw"

	// ReasonHRWSelected indicates a candidate was deterministically selected by
	// stateless weighted Rendezvous Hashing (HRW).
	ReasonHRWSelected Reason = "hrw_selected"
)

// HRWScore computes the deterministic weighted Rendezvous Hashing (HRW) score
// for a (routingKey, deploymentID) pair using SHA-256 and -Weight / ln(u).
//
// Properties:
//   - Stateless: identical inputs always produce the exact same score across
//     independent replicas without shared memory or Redis.
//   - Proportional to weight: for independent uniform u in (0, 1), maximizing
//     -Weight / ln(u) selects node i with exact probability Weight_i / sum(Weight).
//   - Safe weight degradation: zero or negative weights safely degrade to 1.
//   - Numerically safe: u is mapped to 52-bit midpoints strictly inside (0, 1),
//     preventing ln(0) or division by ln(1) = 0.
func HRWScore(routingKey, deploymentID string, weight int) float64 {
	if routingKey == "" || deploymentID == "" {
		return 0
	}
	w := float64(effectiveWeight(weight))

	h := sha256.New()
	writeLengthPrefixed(h, hrwHashDomain)
	writeLengthPrefixed(h, routingKey)
	writeLengthPrefixed(h, deploymentID)
	sum := h.Sum(nil)

	// Map top 52 bits to exact IEEE-754 float64 midpoints in (0, 1):
	// u in [0.5 / 2^52, (2^52 - 0.5) / 2^52], strictly between 0 and 1.
	const denom = float64(uint64(1) << 52)
	v := binary.BigEndian.Uint64(sum[:8]) >> 12
	u := (float64(v) + 0.5) / denom

	return -w / math.Log(u)
}

// RankHRW statelessly orders eligible candidates by descending priority tier
// and, within each tier, by descending weighted HRW score with deterministic
// tie-breaking on DeploymentID ascending.
//
// Because each candidate's score depends solely on (routingKey, DeploymentID, Weight):
//   - Independent replicas with the same healthy candidate set (even in different
//     slice orders) produce 100% identical rankings.
//   - Removing an unhealthy candidate causes 0% migration for sessions routed to
//     other healthy candidates.
//
// The input slice is never mutated.
func RankHRW(candidates []Candidate, routingKey string) []Candidate {
	tiers := groupEligibleByPriority(candidates)
	total := 0
	for _, t := range tiers {
		total += len(t.candidates)
	}
	if total == 0 {
		return nil
	}

	out := make([]Candidate, 0, total)
	for _, t := range tiers {
		if len(t.candidates) <= 1 || routingKey == "" {
			out = append(out, t.candidates...)
			continue
		}
		out = append(out, orderTierHRW(t.candidates, routingKey)...)
	}
	return out
}

// SelectHRW returns the highest-ranked eligible candidate using stateless
// weighted HRW. Returns (Candidate{}, false) if no eligible candidate exists.
func SelectHRW(candidates []Candidate, routingKey string) (Candidate, bool) {
	ranked := RankHRW(candidates, routingKey)
	if len(ranked) == 0 {
		return Candidate{}, false
	}
	return ranked[0], true
}

// RankStatelessHRW performs completely stateless session-affinity candidate
// ranking suitable for multi-replica Kubernetes deployments without Redis.
//
// Rules match Store.Rank for bypasses and priority tiers:
//   - Pinned channels and only/ignore filters bypass HRW and return eligible
//     candidates in caller order with ReasonPinnedOrFiltered.
//   - ModelAffinityDisabled bypasses HRW and returns eligible candidates grouped
//     by priority with ReasonModelDisabled.
//   - Empty Fingerprint returns eligible candidates grouped by priority with
//     ReasonNoSessionKey.
//   - Otherwise, eligible candidates within each priority tier are ranked by
//     weighted HRW using a domain-framed (PublicModel, Fingerprint) routing key.
func RankStatelessHRW(candidates []Candidate, opts RankOptions) RankResult {
	if opts.PinnedChannel != "" || opts.HasOnlyFilter || opts.HasIgnoreFilter {
		out := make([]Candidate, 0, len(candidates))
		for _, c := range candidates {
			if c.eligible() {
				out = append(out, c)
			}
		}
		return RankResult{
			Candidates: out,
			Reason:     ReasonPinnedOrFiltered,
		}
	}

	if opts.ModelAffinityDisabled {
		return RankResult{
			Candidates: flattenTiers(groupEligibleByPriority(candidates)),
			Reason:     ReasonModelDisabled,
		}
	}

	if opts.Fingerprint == "" {
		return RankResult{
			Candidates: flattenTiers(groupEligibleByPriority(candidates)),
			Reason:     ReasonNoSessionKey,
		}
	}

	routingKey := buildHRWRoutingKey(opts.PublicModel, opts.Fingerprint)
	ordered := RankHRW(candidates, routingKey)
	res := RankResult{
		Candidates: ordered,
		Reason:     ReasonHRWSelected,
	}
	if len(ordered) > 0 {
		res.StickyDeploymentID = ordered[0].DeploymentID
	}
	return res
}

type scoredCandidate struct {
	candidate Candidate
	score     float64
}

func orderTierHRW(candidates []Candidate, routingKey string) []Candidate {
	scored := make([]scoredCandidate, len(candidates))
	for i, c := range candidates {
		scored[i] = scoredCandidate{
			candidate: c,
			score:     HRWScore(routingKey, c.DeploymentID, c.Weight),
		}
	}
	slices.SortFunc(scored, func(a, b scoredCandidate) int {
		if a.score > b.score {
			return -1
		}
		if a.score < b.score {
			return 1
		}
		return strings.Compare(a.candidate.DeploymentID, b.candidate.DeploymentID)
	})
	out := make([]Candidate, len(scored))
	for i, sc := range scored {
		out[i] = sc.candidate
	}
	return out
}

func flattenTiers(tiers []priorityTier) []Candidate {
	total := 0
	for _, t := range tiers {
		total += len(t.candidates)
	}
	if total == 0 {
		return nil
	}
	out := make([]Candidate, 0, total)
	for _, t := range tiers {
		out = append(out, t.candidates...)
	}
	return out
}

func buildHRWRoutingKey(publicModel, fingerprint string) string {
	var b strings.Builder
	for _, part := range []string{publicModel, fingerprint} {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
		b.WriteByte('|')
	}
	return b.String()
}
