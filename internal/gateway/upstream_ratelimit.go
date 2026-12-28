package gateway

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/access"
)

const (
	TrafficClassHeader        = "X-Portico-Traffic-Class"
	ShortCooldownThreshold    = 5 * time.Second
	BatchHeadroomReserveRatio = 0.20
	DefaultHeadroomWindow     = 60 * time.Second
	maxResetJitterCap         = 10 * time.Second
)

type TrafficClass string

const (
	TrafficClassInteractive TrafficClass = "interactive"
	TrafficClassBatch       TrafficClass = "batch"
)

// ClassifyTrafficClass classifies traffic as batch when caller is a Service Account
// or sends X-Portico-Traffic-Class: batch, else interactive.
func ClassifyTrafficClass(p *access.Principal, h http.Header) TrafficClass {
	if p != nil && p.Kind == access.PrincipalKindService {
		return TrafficClassBatch
	}
	if h != nil && strings.EqualFold(strings.TrimSpace(h.Get(TrafficClassHeader)), "batch") {
		return TrafficClassBatch
	}
	return TrafficClassInteractive
}

type UpstreamHeadroomSnapshot struct {
	DeploymentID      string    `json:"deployment_id"`
	RequestsLimit     int64     `json:"requests_limit,omitempty"`
	RequestsRemaining *int64    `json:"requests_remaining,omitempty"`
	RequestsResetAt   time.Time `json:"requests_reset_at,omitempty"`
	TokensLimit       int64     `json:"tokens_limit,omitempty"`
	TokensRemaining   *int64    `json:"tokens_remaining,omitempty"`
	TokensResetAt     time.Time `json:"tokens_reset_at,omitempty"`
	MinHeadroomRatio  float64   `json:"min_headroom_ratio"`
	HasRatio          bool      `json:"has_ratio"`
	ExpiresAt         time.Time `json:"expires_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

type UpstreamRateLimitParsed struct {
	Cooldown      time.Duration
	CooldownUntil time.Time
	ShortCooldown bool
	HasCooldown   bool
	Headroom      *UpstreamHeadroomSnapshot
}

type bucketObservation struct {
	limit, remaining           int64
	hasLimit, hasRem, hasReset bool
	resetAt                    time.Time
}

func ParseUpstreamRateLimitHeaders(deploymentID string, hdr http.Header, status int, now time.Time, prev *UpstreamHeadroomSnapshot) UpstreamRateLimitParsed {
	var out UpstreamRateLimitParsed
	if hdr == nil {
		if status == http.StatusTooManyRequests {
			out.Cooldown = DefaultInitialBackoff
			out.CooldownUntil = now.Add(out.Cooldown)
			out.ShortCooldown = out.Cooldown <= ShortCooldownThreshold
			out.HasCooldown = true
		}
		return out
	}

	reqBuckets := []bucketObservation{
		parseBucket(hdr, "anthropic-ratelimit-requests-limit", "anthropic-ratelimit-requests-remaining", "anthropic-ratelimit-requests-reset", now),
		parseBucket(hdr, "x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests", now),
	}
	tokBuckets := []bucketObservation{
		parseBucket(hdr, "anthropic-ratelimit-input-tokens-limit", "anthropic-ratelimit-input-tokens-remaining", "anthropic-ratelimit-input-tokens-reset", now),
		parseBucket(hdr, "anthropic-ratelimit-tokens-limit", "anthropic-ratelimit-tokens-remaining", "anthropic-ratelimit-tokens-reset", now),
		parseBucket(hdr, "anthropic-ratelimit-output-tokens-limit", "anthropic-ratelimit-output-tokens-remaining", "anthropic-ratelimit-output-tokens-reset", now),
		parseBucket(hdr, "x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens", now),
	}

	var prevActive *UpstreamHeadroomSnapshot
	if prev != nil && now.Before(prev.ExpiresAt) {
		prevActive = prev
	}
	out.Headroom = mergeHeadroomObservations(deploymentID, reqBuckets, tokBuckets, prevActive, now)

	isRateLimitStatus := status == http.StatusTooManyRequests || status == 529
	var explicitDur time.Duration
	hasExplicit := false

	if msRaw := strings.TrimSpace(hdr.Get("retry-after-ms")); msRaw != "" {
		if ms, err := strconv.ParseFloat(msRaw, 64); err == nil && !math.IsNaN(ms) && !math.IsInf(ms, 0) && ms > 0 {
			d := time.Duration(math.Ceil(ms)) * time.Millisecond
			if d > MaxCooldownDuration {
				d = MaxCooldownDuration
			}
			explicitDur, hasExplicit = d, true
		}
	}
	if !hasExplicit {
		if raRaw := strings.TrimSpace(hdr.Get("Retry-After")); raRaw != "" {
			if d, ok := parseExactRetryAfter(raRaw, now); ok {
				explicitDur, hasExplicit = d, true
			}
		}
	}

	if hasExplicit && (isRateLimitStatus || status >= 400) {
		out.Cooldown = explicitDur
		out.CooldownUntil = now.Add(explicitDur)
		out.ShortCooldown = explicitDur <= ShortCooldownThreshold
		out.HasCooldown = true
		if out.Headroom != nil && out.CooldownUntil.After(out.Headroom.ExpiresAt) {
			out.Headroom.ExpiresAt = out.CooldownUntil
		}
		return out
	}

	if isRateLimitStatus {
		if resetDur, ok := selectResetCooldown(reqBuckets, tokBuckets, now); ok {
			if resetDur > ShortCooldownThreshold {
				resetDur = addBoundedResetJitter(deploymentID, now, resetDur)
			}
			if resetDur > MaxCooldownDuration {
				resetDur = MaxCooldownDuration
			}
			out.Cooldown = resetDur
			out.CooldownUntil = now.Add(resetDur)
			out.ShortCooldown = resetDur <= ShortCooldownThreshold
			out.HasCooldown = true
			return out
		}
		out.Cooldown = DefaultInitialBackoff
		out.CooldownUntil = now.Add(DefaultInitialBackoff)
		out.HasCooldown = true
	}
	return out
}

func parseBucket(hdr http.Header, limitKey, remKey, resetKey string, now time.Time) bucketObservation {
	var b bucketObservation
	if v := strings.TrimSpace(hdr.Get(limitKey)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			b.limit, b.hasLimit = n, true
		}
	}
	if v := strings.TrimSpace(hdr.Get(remKey)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			b.remaining, b.hasRem = n, true
		}
	}
	if v := strings.TrimSpace(hdr.Get(resetKey)); v != "" {
		if t, ok := parseResetTimestampOrDuration(v, now); ok {
			b.resetAt, b.hasReset = t, true
		}
	}
	return b
}

func mergeHeadroomObservations(deploymentID string, reqBuckets, tokBuckets []bucketObservation, prev *UpstreamHeadroomSnapshot, now time.Time) *UpstreamHeadroomSnapshot {
	anyHeader := false
	for _, list := range [][]bucketObservation{reqBuckets, tokBuckets} {
		for _, b := range list {
			if b.hasLimit || b.hasRem || b.hasReset {
				anyHeader = true
				break
			}
		}
	}
	if !anyHeader {
		return nil
	}

	snap := &UpstreamHeadroomSnapshot{DeploymentID: deploymentID, MinHeadroomRatio: 1.0, UpdatedAt: now}
	if prev != nil {
		snap.RequestsLimit, snap.TokensLimit = prev.RequestsLimit, prev.TokensLimit
	}
	var latestReset time.Time
	minRatio, hasRatio := 1.0, false

	for _, b := range reqBuckets {
		lim := snap.RequestsLimit
		if b.hasLimit {
			lim = b.limit
			snap.RequestsLimit = lim
		}
		if b.hasReset {
			snap.RequestsResetAt = b.resetAt
			if latestReset.IsZero() || b.resetAt.After(latestReset) {
				latestReset = b.resetAt
			}
		}
		if b.hasRem {
			rem := b.remaining
			snap.RequestsRemaining = &rem
			if r, ok := bucketRatio(rem, lim); ok {
				hasRatio = true
				minRatio = min(minRatio, r)
			}
		}
	}
	for _, b := range tokBuckets {
		lim := snap.TokensLimit
		if b.hasLimit {
			lim = b.limit
			if snap.TokensLimit == 0 || lim < snap.TokensLimit {
				snap.TokensLimit = lim
			}
		}
		if b.hasReset {
			if snap.TokensResetAt.IsZero() || b.resetAt.Before(snap.TokensResetAt) {
				snap.TokensResetAt = b.resetAt
			}
			if latestReset.IsZero() || b.resetAt.After(latestReset) {
				latestReset = b.resetAt
			}
		}
		if b.hasRem {
			rem := b.remaining
			if snap.TokensRemaining == nil || rem < *snap.TokensRemaining {
				remCopy := rem
				snap.TokensRemaining = &remCopy
			}
			effLim := lim
			if b.hasLimit {
				effLim = b.limit
			}
			if r, ok := bucketRatio(rem, effLim); ok {
				hasRatio = true
				minRatio = min(minRatio, r)
			}
		}
	}

	snap.HasRatio = hasRatio
	if hasRatio {
		snap.MinHeadroomRatio = minRatio
	}
	if !latestReset.IsZero() && latestReset.After(now) {
		snap.ExpiresAt = latestReset
	} else {
		snap.ExpiresAt = now.Add(DefaultHeadroomWindow)
	}
	return snap
}

func bucketRatio(remaining, limit int64) (float64, bool) {
	if remaining <= 0 {
		return 0, true
	}
	if limit <= 0 {
		return 0, false
	}
	return min(1.0, float64(remaining)/float64(limit)), true
}

func selectResetCooldown(reqBuckets, tokBuckets []bucketObservation, now time.Time) (time.Duration, bool) {
	var exhaustedDur, anyDur time.Duration
	for _, list := range [][]bucketObservation{reqBuckets, tokBuckets} {
		for _, b := range list {
			if !b.hasReset || !b.resetAt.After(now) {
				continue
			}
			d := b.resetAt.Sub(now)
			if b.hasRem && b.remaining == 0 && (exhaustedDur == 0 || d > exhaustedDur) {
				exhaustedDur = d
			}
			if anyDur == 0 || d < anyDur {
				anyDur = d
			}
		}
	}
	if exhaustedDur > 0 {
		return exhaustedDur, true
	}
	return anyDur, anyDur > 0
}

func parseExactRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return 0, false
	}
	if sec, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(sec) && !math.IsInf(sec, 0) {
		if sec <= 0 {
			return 0, false
		}
		return min(MaxCooldownDuration, time.Duration(sec*float64(time.Second))), true
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		if d := t.Sub(now); d > 0 {
			return min(MaxCooldownDuration, d), true
		}
	}
	return 0, false
}

func parseResetTimestampOrDuration(raw string, now time.Time) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, t.After(now)
	}
	if t, err := http.ParseTime(s); err == nil {
		return t, t.After(now)
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.Add(d), true
	}
	if sec, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(sec) && !math.IsInf(sec, 0) && sec > 0 {
		if sec >= 1e9 {
			whole := int64(sec)
			t := time.Unix(whole, int64((sec-float64(whole))*1e9)).UTC()
			return t, t.After(now)
		}
		return now.Add(time.Duration(sec * float64(time.Second))), true
	}
	return time.Time{}, false
}

func addBoundedResetJitter(deploymentID string, now time.Time, base time.Duration) time.Duration {
	sum := sha256.Sum256([]byte(deploymentID + "\x00" + strconv.FormatInt(now.UnixNano(), 10)))
	pct := 0.05 + 0.10*(float64(binary.BigEndian.Uint32(sum[:4]))/float64(math.MaxUint32))
	jitter := max(50*time.Millisecond, min(maxResetJitterCap, time.Duration(float64(base)*pct)))
	return min(MaxCooldownDuration, base+jitter)
}

func (g *Gateway) ObserveUpstreamRateLimit(deploymentID string, status int, hdr http.Header) UpstreamRateLimitParsed {
	if g == nil || strings.TrimSpace(deploymentID) == "" {
		return UpstreamRateLimitParsed{}
	}
	rows := g.channels.snapshot()
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.nowTime()
	parsed := ParseUpstreamRateLimitHeaders(deploymentID, hdr, status, now, rs.headroom[deploymentID])
	if parsed.Headroom != nil {
		if rs.headroom == nil {
			rs.headroom = make(map[string]*UpstreamHeadroomSnapshot)
		}
		rs.headroom[deploymentID] = parsed.Headroom
	}
	if parsed.HasCooldown && status == http.StatusTooManyRequests {
		for _, ch := range rows {
			if ch.ID == deploymentID {
				tag := g.channelRuntimeTag(ch)
				entry := rs.activeEntryLocked(ch.ID, ch.Revision, tag)
				if entry == nil {
					entry = &healthEntry{revision: ch.Revision, runtimeTag: tag}
					rs.health[ch.ID] = entry
				}
				entry.consecutiveFails++
				entry.state = HealthCooldown
				entry.lastHTTPStatus = status
				entry.cooldownUntil = parsed.CooldownUntil
				entry.shortCooldown = parsed.ShortCooldown
				entry.reason = "rate_limited"
				break
			}
		}
	}
	return parsed
}

func (g *Gateway) isDeploymentInShortCooldown(deploymentID string) bool {
	if g == nil || deploymentID == "" {
		return false
	}
	rows := g.channels.snapshot()
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.nowTime()
	for _, ch := range rows {
		if ch.ID == deploymentID {
			entry := rs.activeEntryLocked(ch.ID, ch.Revision, g.channelRuntimeTag(ch))
			return entry != nil && entry.shortCooldown && now.Before(entry.cooldownUntil)
		}
	}
	return false
}

func (g *Gateway) shouldThrottleBatchCandidate(deploymentID string) (bool, int) {
	if g == nil || deploymentID == "" {
		return false, 0
	}
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.nowTime()
	snap := rs.headroom[deploymentID]
	if snap == nil || !snap.HasRatio || !now.Before(snap.ExpiresAt) || snap.MinHeadroomRatio >= BatchHeadroomReserveRatio {
		return false, 0
	}
	retrySec := max(1, min(int(MaxCooldownDuration/time.Second), int((snap.ExpiresAt.Sub(now)+time.Second-1)/time.Second)))
	return true, retrySec
}
