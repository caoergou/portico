package affinity

import "slices"

// Reason explains how session affinity affected candidate ordering for a request.
type Reason string

const (
	ReasonStickyHit               Reason = "sticky_hit"
	ReasonNewSession              Reason = "new_session_weighted"
	ReasonNoSessionKey            Reason = "no_session_key"
	ReasonPinnedOrFiltered        Reason = "pinned_or_filtered"
	ReasonModelDisabled           Reason = "model_disabled"
	ReasonHigherPriorityRecovered Reason = "higher_priority_recovered"
	ReasonExpired                 Reason = "expired"
	ReasonDisabled                Reason = "disabled"
	ReasonCooldown                Reason = "cooldown"
	ReasonRevoked                 Reason = "revoked"
	ReasonRevisionChanged         Reason = "revision_changed"
	ReasonDeploymentMissing       Reason = "deployment_missing"
)

// Candidate describes a routable deployment evaluated during same-tier ranking.
// Higher Priority values indicate higher routing priority.
type Candidate struct {
	DeploymentID   string
	Priority       int
	Weight         int
	Enabled        bool
	InCooldown     bool
	Authorized     bool
	ConfigRevision uint64
}

func (c Candidate) eligible() bool {
	return c.Enabled && c.Authorized && !c.InCooldown
}

func effectiveWeight(w int) int {
	if w <= 0 {
		return 1
	}
	return w
}

// RankOptions provides per-request routing constraints and session context.
type RankOptions struct {
	Fingerprint           string
	PublicModel           string
	PinnedChannel         string
	HasOnlyFilter         bool
	HasIgnoreFilter       bool
	ModelAffinityDisabled bool
	UseHRWFallback        bool
}

// RankResult contains the ordered candidates and structured attribution reason.
type RankResult struct {
	Candidates           []Candidate
	Reason               Reason
	StickyDeploymentID   string
	ReleasedDeploymentID string
}

// Rank orders candidates by priority tier and session affinity.
//
// Rules:
//   - Pinned channels and only/ignore filters bypass affinity completely.
//   - Disabled models bypass affinity and fall back to priority + smooth weighted ordering.
//   - Higher-priority healthy tiers always outrank lower-priority sticky deployments.
//   - A valid sticky deployment in the highest available priority tier is promoted to index 0.
//   - Expired, disabled, cooled-down, revoked, missing, or revision-changed bindings are
//     released with a specific Reason and fall back to weighted ordering.
func (s *Store) Rank(candidates []Candidate, opts RankOptions) RankResult {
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

	s.mu.Lock()
	defer s.mu.Unlock()

	tiers := groupEligibleByPriority(candidates)

	if opts.ModelAffinityDisabled || s.disabledModels[opts.PublicModel] {
		return RankResult{
			Candidates: s.orderTiersWeightedLocked(opts.PublicModel, tiers),
			Reason:     ReasonModelDisabled,
		}
	}

	if opts.Fingerprint == "" {
		return RankResult{
			Candidates: s.orderTiersWeightedLocked(opts.PublicModel, tiers),
			Reason:     ReasonNoSessionKey,
		}
	}

	k := storeKey{fingerprint: opts.Fingerprint, publicModel: opts.PublicModel}
	elem, found := s.items[k]
	if !found {
		return RankResult{
			Candidates: s.orderTiersFallbackLocked(opts, tiers),
			Reason:     ReasonNewSession,
		}
	}

	now := s.now()
	entry := elem.Value.(*lruItem).entry
	if !now.Before(entry.ExpiresAt) {
		s.removeElementLocked(elem)
		return RankResult{
			Candidates:           s.orderTiersFallbackLocked(opts, tiers),
			Reason:               ReasonExpired,
			ReleasedDeploymentID: entry.DeploymentID,
		}
	}

	rec, exists := findCandidate(candidates, entry.DeploymentID)
	if !exists {
		s.removeElementLocked(elem)
		return RankResult{
			Candidates:           s.orderTiersFallbackLocked(opts, tiers),
			Reason:               ReasonDeploymentMissing,
			ReleasedDeploymentID: entry.DeploymentID,
		}
	}

	if releaseReason, released := releaseReasonFor(rec, entry, tiers); released {
		s.removeElementLocked(elem)
		return RankResult{
			Candidates:           s.orderTiersFallbackLocked(opts, tiers),
			Reason:               releaseReason,
			ReleasedDeploymentID: entry.DeploymentID,
		}
	}

	// Sticky hit in the highest available priority tier: refresh LRU and TTL.
	elem.Value.(*lruItem).entry.LastUsed = now
	elem.Value.(*lruItem).entry.ExpiresAt = now.Add(s.ttl)
	s.lru.MoveToFront(elem)

	ordered := promoteInTopTierWithFallback(opts, tiers, entry.DeploymentID)
	return RankResult{
		Candidates:         ordered,
		Reason:             ReasonStickyHit,
		StickyDeploymentID: entry.DeploymentID,
	}
}

type priorityTier struct {
	priority   int
	candidates []Candidate
}

func groupEligibleByPriority(candidates []Candidate) []priorityTier {
	var tiers []priorityTier
	indexByPriority := make(map[int]int)
	for _, c := range candidates {
		if !c.eligible() {
			continue
		}
		if idx, ok := indexByPriority[c.Priority]; ok {
			tiers[idx].candidates = append(tiers[idx].candidates, c)
		} else {
			indexByPriority[c.Priority] = len(tiers)
			tiers = append(tiers, priorityTier{
				priority:   c.Priority,
				candidates: []Candidate{c},
			})
		}
	}
	slices.SortFunc(tiers, func(a, b priorityTier) int {
		if a.priority > b.priority {
			return -1
		}
		if a.priority < b.priority {
			return 1
		}
		return 0
	})
	return tiers
}

func findCandidate(candidates []Candidate, deploymentID string) (Candidate, bool) {
	for _, c := range candidates {
		if c.DeploymentID == deploymentID {
			return c, true
		}
	}
	return Candidate{}, false
}

func releaseReasonFor(rec Candidate, entry Entry, tiers []priorityTier) (Reason, bool) {
	if !rec.Authorized {
		return ReasonRevoked, true
	}
	if !rec.Enabled {
		return ReasonDisabled, true
	}
	if rec.InCooldown {
		return ReasonCooldown, true
	}
	if rec.ConfigRevision != entry.ConfigRevision {
		return ReasonRevisionChanged, true
	}
	if len(tiers) > 0 && rec.Priority < tiers[0].priority {
		return ReasonHigherPriorityRecovered, true
	}
	return "", false
}

func promoteInTopTier(tiers []priorityTier, stickyID string) []Candidate {
	total := 0
	for _, t := range tiers {
		total += len(t.candidates)
	}
	out := make([]Candidate, 0, total)
	for i, t := range tiers {
		if i == 0 {
			for _, c := range t.candidates {
				if c.DeploymentID == stickyID {
					out = append(out, c)
					break
				}
			}
			for _, c := range t.candidates {
				if c.DeploymentID != stickyID {
					out = append(out, c)
				}
			}
			continue
		}
		out = append(out, t.candidates...)
	}
	return out
}

// orderTiersWeightedLocked applies smooth weighted round-robin within the top
// available priority tier so new sessions and released sessions follow weight.
func (s *Store) orderTiersWeightedLocked(publicModel string, tiers []priorityTier) []Candidate {
	total := 0
	for _, t := range tiers {
		total += len(t.candidates)
	}
	out := make([]Candidate, 0, total)
	for i, t := range tiers {
		if i == 0 && len(t.candidates) > 1 {
			out = append(out, s.orderTierSWRRLocked(publicModel, t)...)
			continue
		}
		out = append(out, t.candidates...)
	}
	return out
}

func (s *Store) orderTierSWRRLocked(publicModel string, tier priorityTier) []Candidate {
	sk := swrrKey{publicModel: publicModel, priority: tier.priority}
	weights := s.swrr[sk]
	if weights == nil {
		weights = make(map[string]int, len(tier.candidates))
		s.swrr[sk] = weights
	}

	totalWeight := 0
	bestIdx := 0
	bestWeight := 0
	for i, c := range tier.candidates {
		w := effectiveWeight(c.Weight)
		totalWeight += w
		cw := weights[c.DeploymentID] + w
		weights[c.DeploymentID] = cw
		if i == 0 || cw > bestWeight {
			bestWeight = cw
			bestIdx = i
		}
	}
	weights[tier.candidates[bestIdx].DeploymentID] -= totalWeight

	ordered := make([]Candidate, 0, len(tier.candidates))
	ordered = append(ordered, tier.candidates[bestIdx])
	for i, c := range tier.candidates {
		if i != bestIdx {
			ordered = append(ordered, c)
		}
	}
	return ordered
}

func (s *Store) orderTiersFallbackLocked(opts RankOptions, tiers []priorityTier) []Candidate {
	if opts.UseHRWFallback && opts.Fingerprint != "" {
		return orderTiersHRW(tiers, buildHRWRoutingKey(opts.PublicModel, opts.Fingerprint))
	}
	return s.orderTiersWeightedLocked(opts.PublicModel, tiers)
}

func orderTiersHRW(tiers []priorityTier, routingKey string) []Candidate {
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

func promoteInTopTierWithFallback(opts RankOptions, tiers []priorityTier, stickyID string) []Candidate {
	if !opts.UseHRWFallback || opts.Fingerprint == "" {
		return promoteInTopTier(tiers, stickyID)
	}
	routingKey := buildHRWRoutingKey(opts.PublicModel, opts.Fingerprint)
	total := 0
	for _, t := range tiers {
		total += len(t.candidates)
	}
	out := make([]Candidate, 0, total)
	for i, t := range tiers {
		if i == 0 {
			rest := make([]Candidate, 0, len(t.candidates))
			for _, c := range t.candidates {
				if c.DeploymentID == stickyID {
					out = append(out, c)
				} else {
					rest = append(rest, c)
				}
			}
			if len(rest) > 1 {
				out = append(out, orderTierHRW(rest, routingKey)...)
			} else {
				out = append(out, rest...)
			}
			continue
		}
		if len(t.candidates) > 1 {
			out = append(out, orderTierHRW(t.candidates, routingKey)...)
		} else {
			out = append(out, t.candidates...)
		}
	}
	return out
}
