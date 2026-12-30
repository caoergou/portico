package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/affinity"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

const (
	maxAffinityCacheTurns = 4096
	maxCacheTelemetryLog  = 512
)

type affinityCtxKey struct{}

type requestAffinity struct {
	requestID         string
	fingerprint       string
	signalSource      affinity.SignalSource2026
	prefixFingerprint string
}

func withAffinityContext(r *http.Request, aff requestAffinity) *http.Request {
	if aff.fingerprint == "" && aff.prefixFingerprint == "" {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), affinityCtxKey{}, aff))
}

func affinityFromContext(ctx context.Context) requestAffinity {
	aff, _ := ctx.Value(affinityCtxKey{}).(requestAffinity)
	return aff
}

type cacheTurnKey struct {
	fingerprint string
	publicModel string
}

type cacheTurnState struct {
	deploymentID      string
	prefixFingerprint string
	redactKeyVersion  string
	cacheReadTokens   int
	at                time.Time
}

type affinityRuntime struct {
	store       *affinity.Store
	mu          sync.Mutex
	turns       map[cacheTurnKey]cacheTurnState
	log         []affinity.CacheTelemetryEvent
	traceEvents []SessionAffinityEvent
}

func (g *Gateway) initAffinity() {
	g.affinity.store = affinity.NewStore(affinity.Config{
		Now: func() time.Time { return g.router().nowTime() },
	})
	g.affinity.turns = make(map[cacheTurnKey]cacheTurnState)
}

func (g *Gateway) AffinityStore() *affinity.Store {
	if g == nil {
		return nil
	}
	return g.affinity.store
}

func (g *Gateway) CacheTelemetryEvents() []affinity.CacheTelemetryEvent {
	if g == nil {
		return nil
	}
	g.affinity.mu.Lock()
	defer g.affinity.mu.Unlock()
	return slices.Clone(g.affinity.log)
}

func (g *Gateway) extractRequestAffinity(p *access.Principal, publicModel string, r *http.Request, body map[string]any, clientName string) requestAffinity {
	if p == nil || p.User == "" || r == nil {
		return requestAffinity{}
	}
	hdrMap := make(map[string]string, len(r.Header))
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
		for _, k := range []string{"x-tollarch-session-id", "x-tollarch-run-id"} {
			if v := hdrMap[k]; v != "" {
				hdrMap["x-session-id"] = v
				break
			}
		}
	}

	var metaUserID, promptCacheKey, convID string
	if body != nil {
		if meta, ok := body["metadata"].(map[string]any); ok {
			metaUserID, _ = meta["user_id"].(string)
		}
		promptCacheKey, _ = body["prompt_cache_key"].(string)
		switch conv := body["conversation"].(type) {
		case string:
			convID = conv
		case map[string]any:
			convID, _ = conv["id"].(string)
		}
	}

	toolsJSON, sysPrompt, firstUser := extractCanonicalPrefixParts(body)
	subID := firstNonEmptyStr(hdrMap["x-subagent-id"], hdrMap["x-claude-code-subagent-id"])
	isSub := strings.EqualFold(hdrMap["x-claude-subagent"], "true") || hdrMap["x-claude-subagent"] == "1"

	fp, src, ok := affinity.ExtractSignalFingerprint2026(affinity.SignalInput2026{
		PrincipalID:             guardrailPrincipalScope(p),
		PublicModel:             publicModel,
		Headers:                 hdrMap,
		AnthropicMetadataUserID: metaUserID,
		PromptCacheKey:          promptCacheKey,
		ConversationID:          convID,
		ClientName:              firstNonEmptyStr(clientName, hdrMap["x-client-name"]),
		IsSubagent:              isSub,
		SubagentID:              subID,
		CanonicalToolsJSON:      toolsJSON,
		CanonicalSystemPrompt:   sysPrompt,
		FirstUserMessage:        firstUser,
	})
	prefixFP := computePrefixDigest(publicModel, toolsJSON, sysPrompt, firstUser)
	if !ok {
		return requestAffinity{prefixFingerprint: prefixFP}
	}
	return requestAffinity{fingerprint: fp, signalSource: src, prefixFingerprint: prefixFP}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func computePrefixDigest(publicModel, toolsJSON, sysPrompt, firstUser string) string {
	if len(firstUser) > affinity.FallbackFirstUserMsgMaxBytes {
		firstUser = firstUser[:affinity.FallbackFirstUserMsgMaxBytes]
	}
	if toolsJSON == "" && sysPrompt == "" && firstUser == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(publicModel + "\x00" + toolsJSON + "\x00" + sysPrompt + "\x00" + firstUser))
	return hex.EncodeToString(sum[:16])
}

func extractCanonicalPrefixParts(body map[string]any) (toolsJSON, sysPrompt, firstUser string) {
	if body == nil {
		return "", "", ""
	}
	if rawTools := body["tools"]; rawTools != nil {
		if b, err := model.CanonicalMarshal(rawTools); err == nil {
			toolsJSON = string(b)
		}
	}
	for _, key := range []string{"system", "instructions", "systemInstruction", "system_instruction"} {
		if v := body[key]; v != nil {
			sysPrompt = canonicalTextOrJSON(v)
			if sysPrompt != "" {
				break
			}
		}
	}
	if msgs, ok := body["messages"].([]any); ok {
		for _, item := range msgs {
			m, _ := item.(map[string]any)
			role, _ := m["role"].(string)
			if sysPrompt == "" && (role == "system" || role == "developer") {
				sysPrompt = extractContentText(m["content"])
				continue
			}
			if firstUser == "" && role == "user" {
				firstUser = extractContentText(m["content"])
			}
			if sysPrompt != "" && firstUser != "" {
				break
			}
		}
	}
	if firstUser == "" {
		switch in := body["input"].(type) {
		case string:
			firstUser = in
		case []any:
			for _, item := range in {
				m, _ := item.(map[string]any)
				role, _ := m["role"].(string)
				val := m["content"]
				if val == nil {
					val = m["text"]
				}
				if sysPrompt == "" && (role == "system" || role == "developer") {
					sysPrompt = extractContentText(val)
				} else if firstUser == "" && (role == "user" || role == "") {
					firstUser = extractContentText(val)
				}
			}
		}
	}
	if firstUser == "" {
		if contents, ok := body["contents"].([]any); ok {
			for _, item := range contents {
				m, _ := item.(map[string]any)
				if role, _ := m["role"].(string); role == "" || role == "user" {
					if txt := extractContentText(m["parts"]); txt != "" {
						firstUser = txt
						break
					}
				}
			}
		}
	}
	return toolsJSON, sysPrompt, firstUser
}

func canonicalTextOrJSON(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	if b, err := model.CanonicalMarshal(v); err == nil {
		return string(b)
	}
	return ""
}

func extractContentText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var b strings.Builder
		for _, part := range x {
			if pm, ok := part.(map[string]any); ok {
				if txt, ok := pm["text"].(string); ok && txt != "" {
					if b.Len() > 0 {
						b.WriteByte('\n')
					}
					b.WriteString(txt)
				}
			}
		}
		return b.String()
	}
	return ""
}

func (g *Gateway) orderManagedTierForRequest(mt managedTier, publicModel string, aff requestAffinity, pin string, pp ProviderPrefs) ([]candidate, affinity.Reason) {
	hasOnly, hasIgnore := len(pp.Only) > 0, len(pp.Ignore) > 0
	if aff.fingerprint == "" || pin != "" || hasOnly || hasIgnore {
		ordered := g.orderManagedTier(mt)
		reason := affinity.ReasonNoSessionKey
		if pin != "" || hasOnly || hasIgnore {
			reason = affinity.ReasonPinnedOrFiltered
		}
		g.recordSessionAffinityEvent(SessionAffinityEvent{
			RequestID:   aff.requestID,
			Fingerprint: aff.fingerprint,
			Model:       publicModel,
			Source:      string(aff.signalSource),
			Reason:      affinityTraceReason(reason),
		})
		return ordered, reason
	}
	if g.affinity.store != nil && !g.affinity.store.IsModelEnabled(publicModel) {
		g.recordSessionAffinityEvent(SessionAffinityEvent{
			RequestID:   aff.requestID,
			Fingerprint: aff.fingerprint,
			Model:       publicModel,
			Source:      string(aff.signalSource),
			Reason:      AffinityReasonSkippedDisabledModel,
		})
		return g.orderManagedTier(mt), affinity.ReasonModelDisabled
	}

	rows := g.channels.snapshot()
	byID := make(map[string]Channel, len(rows))
	for _, ch := range rows {
		byID[ch.ID] = ch
	}
	rs := g.router()
	sourceList := mt.allActive
	if len(sourceList) == 0 {
		sourceList = mt.selectable
	}

	rs.mu.Lock()
	rs.syncChannelWeightsLocked(rows)
	now := rs.nowTime()
	routes := indexCandidateRoutes(rows, sourceList)
	byRoute := make(map[string][]candidate, len(sourceList))
	affCands := make([]affinity.Candidate, 0, len(sourceList))
	shortCooling := make(map[string]bool)

	// Rank whole routes: one is usable while any of its formats is.
	for _, formats := range routes.group(sourceList) {
		var usable, short []candidate
		enabled, priority := false, formats[0].priority
		for _, c := range formats {
			priority = max(priority, c.priority)
			ch, exists := byID[c.deploymentID]
			if !exists || !ch.routable() {
				continue
			}
			enabled = true
			if !c.matchesConfig(ch) {
				continue
			}
			tag := g.candidateRuntimeTag(c)
			if rs.isSelectableLocked(c.deploymentID, c.revision, tag, now) {
				usable = append(usable, c)
				continue
			}
			if entry := rs.activeEntryLocked(c.deploymentID, c.revision, tag); entry != nil && entry.shortCooldown && now.Before(entry.cooldownUntil) {
				short = append(short, c)
			}
		}
		if _, exists := routes.byDeployment[formats[0].deploymentID]; !exists {
			continue
		}
		route := routes.route(formats[0].deploymentID, formats[0].revision)
		if len(usable) == 0 && len(short) > 0 {
			usable = short
			shortCooling[route.id] = true
		}
		// Disabled, changed and cooling routes stay listed so Store.Rank reports
		// the release reason accurately.
		affCands = append(affCands, affinity.Candidate{
			DeploymentID:   route.id,
			Priority:       int(priority),
			Weight:         rs.routeWeightLocked(formats),
			Enabled:        enabled,
			InCooldown:     enabled && len(usable) == 0,
			Authorized:     true,
			ConfigRevision: route.revision,
		})
		byRoute[route.id] = sortFormats(usable)
	}
	// Surface a bound route that mt.allActive dropped earlier, for example
	// because it is disabled, changed or in a lower tier.
	if g.affinity.store != nil {
		if e, ok := g.affinity.store.Peek(aff.fingerprint, publicModel); ok {
			if _, seen := byRoute[e.DeploymentID]; !seen {
				if _, exists := byID[e.DeploymentID]; exists {
					route := routes.route(e.DeploymentID, 0)
					bound := affinity.Candidate{DeploymentID: route.id, Priority: int(route.priority), Authorized: true, ConfigRevision: route.revision, InCooldown: true}
					for _, ch := range rows {
						if routes.key(ch.ID) != routes.key(e.DeploymentID) {
							continue
						}
						bound.Weight = max(bound.Weight, rs.deploymentWeightLocked(ch.ID))
						if ch.routable() {
							bound.Enabled = true
							if rs.isSelectableLocked(ch.ID, ch.Revision, g.channelRuntimeTag(ch), now) {
								bound.InCooldown = false
							}
						}
					}
					bound.InCooldown = bound.InCooldown && bound.Enabled
					affCands = append(affCands, bound)
				}
			}
		}
	}
	rs.mu.Unlock()

	if len(affCands) == 0 {
		g.recordSessionAffinityEvent(SessionAffinityEvent{
			RequestID:   aff.requestID,
			Fingerprint: aff.fingerprint,
			Model:       publicModel,
			Source:      string(aff.signalSource),
			Reason:      AffinityReasonReleasedCooldown,
		})
		return mt.selectable, affinity.ReasonCooldown
	}
	var res affinity.RankResult
	if g.affinity.store != nil {
		res = g.affinity.store.Rank(affCands, affinity.RankOptions{
			Fingerprint:    aff.fingerprint,
			PublicModel:    publicModel,
			UseHRWFallback: true,
		})
	} else {
		res = affinity.RankStatelessHRW(affCands, affinity.RankOptions{
			Fingerprint: aff.fingerprint,
			PublicModel: publicModel,
		})
	}
	healthyOut := make([]candidate, 0, len(sourceList))
	shortOut := make([]candidate, 0, len(shortCooling))
	for _, ac := range res.Candidates {
		if shortCooling[ac.DeploymentID] {
			shortOut = append(shortOut, byRoute[ac.DeploymentID]...)
		} else {
			healthyOut = append(healthyOut, byRoute[ac.DeploymentID]...)
		}
	}
	if shortCooling[res.StickyDeploymentID] && len(healthyOut) > 0 {
		// A short cooldown kept the original preference but a different
		// account will answer this turn. Record only the actual reuse.
		res.Reason = affinity.ReasonCooldown
		res.StickyDeploymentID = ""
		// Carry that decision through dispatch. The cooldown may end before
		// the reply arrives, and physical IDs cannot identify a logical account.
		for i := range healthyOut {
			healthyOut[i].preserveAffinity = true
		}
	}
	if res.StickyDeploymentID == "" {
		healthyOut = preferRequestRoom(healthyOut)
	}
	chosenDep := res.StickyDeploymentID
	if chosenDep == "" && len(healthyOut) > 0 {
		chosenDep = healthyOut[0].deploymentID
	}
	g.recordSessionAffinityEvent(SessionAffinityEvent{
		RequestID:            aff.requestID,
		Fingerprint:          aff.fingerprint,
		Model:                publicModel,
		Source:               string(aff.signalSource),
		Reason:               affinityTraceReason(res.Reason),
		DeploymentID:         chosenDep,
		ReleasedDeploymentID: res.ReleasedDeploymentID,
	})
	if len(healthyOut) > 0 {
		return healthyOut, res.Reason
	}
	return shortOut, res.Reason
}

func (g *Gateway) isStickyShortCooldownOverflow(publicModel string, aff requestAffinity, answeredDepID string) bool {
	if aff.fingerprint == "" || g.affinity.store == nil {
		return false
	}
	rows := g.channels.snapshot()
	routes := indexRoutes(rows)
	for _, e := range g.affinity.store.Snapshot() {
		if e.Fingerprint != aff.fingerprint || e.PublicModel != publicModel || routes.key(e.DeploymentID) == routes.key(answeredDepID) {
			continue
		}
		for _, ch := range rows {
			if routes.key(ch.ID) == routes.key(e.DeploymentID) && g.isDeploymentInShortCooldown(ch.ID) {
				return true
			}
		}
	}
	return false
}

func (g *Gateway) observeAffinityAttempt(aff requestAffinity, publicModel string, routingReason affinity.Reason, c candidate, translated bool, u pricing.Usage, now time.Time) {
	if aff.fingerprint == "" || publicModel == "" || c.deploymentID == "" {
		return
	}
	preserve := c.preserveAffinity
	if !preserve && c.planRoute.account == "" && g.affinity.store != nil {
		preserve = g.isStickyShortCooldownOverflow(publicModel, aff, c.deploymentID)
	}
	if g.affinity.store != nil && !preserve {
		route := indexCandidateRoutes(g.channels.snapshot(), []candidate{c}).route(c.deploymentID, c.revision)
		g.affinity.store.Record(affinity.RecordOutcome{
			Fingerprint:    aff.fingerprint,
			PublicModel:    publicModel,
			DeploymentID:   route.id,
			ConfigRevision: route.revision,
			Success:        true,
		})
	}
	inTok, crTok, cwTok := int(u["input_tokens"]), int(u["cache_read_tokens"]), int(u["cache_write_tokens"])
	redactVer := g.guardrailKeyVersion()

	g.affinity.mu.Lock()
	k := cacheTurnKey{fingerprint: aff.fingerprint, publicModel: publicModel}
	prev, hasPrev := g.affinity.turns[k]
	var elapsed time.Duration
	if hasPrev && !prev.at.IsZero() && now.After(prev.at) {
		elapsed = now.Sub(prev.at)
	}
	obs := affinity.CacheObservation{
		AffinityFingerprint:   aff.fingerprint,
		PublicModel:           publicModel,
		SignalSource:          aff.signalSource,
		RoutingReason:         routingReason,
		DeploymentID:          c.deploymentID,
		PrevDeploymentID:      prev.deploymentID,
		PrefixFingerprint:     aff.prefixFingerprint,
		PrevPrefixFingerprint: prev.prefixFingerprint,
		RedactKeyVersion:      redactVer,
		PrevRedactKeyVersion:  prev.redactKeyVersion,
		ProtocolTranslated:    translated,
		ElapsedSincePrev:      elapsed,
		InputTokens:           inTok,
		CacheReadTokens:       crTok,
		CacheWriteTokens:      cwTok,
		Timestamp:             now,
	}
	ev := affinity.ClassifyCacheBreak(obs)
	if hasPrev && prev.cacheReadTokens > 0 && crTok < prev.cacheReadTokens && !ev.CacheBroken {
		dropObs := obs
		dropObs.MinHitRatioThreshold = 1.01
		ev = affinity.ClassifyCacheBreak(dropObs)
	}
	if len(g.affinity.turns) >= maxAffinityCacheTurns && !hasPrev {
		for stale := range g.affinity.turns {
			delete(g.affinity.turns, stale)
			break
		}
	}
	g.affinity.turns[k] = cacheTurnState{
		deploymentID:      c.deploymentID,
		prefixFingerprint: aff.prefixFingerprint,
		redactKeyVersion:  redactVer,
		cacheReadTokens:   crTok,
		at:                now,
	}
	if len(g.affinity.log) >= maxCacheTelemetryLog {
		copy(g.affinity.log, g.affinity.log[1:])
		g.affinity.log[len(g.affinity.log)-1] = ev
	} else {
		g.affinity.log = append(g.affinity.log, ev)
	}
	g.affinity.mu.Unlock()

	cacheStatus := "miss"
	switch {
	case ev.Reason == affinity.CacheReasonEligibleHit:
		cacheStatus = "hit"
	case ev.Reason == affinity.CacheReasonColdStart && cwTok > 0:
		cacheStatus = "write"
	case ev.Reason == affinity.CacheReasonColdStart:
		cacheStatus = "cold_start"
	}
	g.RecordPromptCacheEvent(cacheStatus, string(ev.Reason))
}
