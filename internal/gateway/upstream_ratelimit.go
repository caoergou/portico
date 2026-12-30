package gateway

import (
	"crypto/sha256"
	"encoding/binary"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

const (
	TrafficClassHeader        = "X-Tollarch-Traffic-Class"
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
// or sends X-Tollarch-Traffic-Class: batch, else interactive.
func ClassifyTrafficClass(p *access.Principal, h http.Header) TrafficClass {
	if p != nil && p.Kind == access.PrincipalKindService {
		return TrafficClassBatch
	}
	if h != nil && strings.EqualFold(strings.TrimSpace(h.Get(TrafficClassHeader)), "batch") {
		return TrafficClassBatch
	}
	return TrafficClassInteractive
}

// Providers may report only one quota on a reply. Keep each header family
// separate: a token count is not evidence about the remaining requests.
type UpstreamHeadroomSnapshot struct {
	rateLimitOrder uint64
	revision       uint64
	runtimeTag     string
	buckets        quotaBuckets
}

type quotaBuckets [6]bucketObservation

type UpstreamRateLimitParsed struct {
	Cooldown      time.Duration
	CooldownUntil time.Time
	ShortCooldown bool
	HasCooldown   bool
}

type bucketObservation struct {
	order            uint64
	limit, remaining int64
	hasRem           bool
	resetAt          time.Time
}

func ParseUpstreamRateLimitHeaders(deploymentID string, hdr http.Header, status int, now time.Time) UpstreamRateLimitParsed {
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

	isRateLimitStatus := status == http.StatusTooManyRequests || status == 529
	var explicitDur time.Duration
	hasExplicit := false

	if msRaw := strings.TrimSpace(hdr.Get("retry-after-ms")); msRaw != "" {
		if ms, err := strconv.ParseFloat(msRaw, 64); err == nil && !math.IsNaN(ms) && !math.IsInf(ms, 0) && ms > 0 {
			ms = min(ms, float64(MaxCooldownDuration/time.Millisecond))
			d := time.Duration(math.Ceil(ms)) * time.Millisecond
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
		return out
	}

	if isRateLimitStatus {
		if resetDur, ok := selectResetCooldown(parseQuotaBuckets(hdr, now), now); ok {
			resetDur = min(resetDur, MaxCooldownDuration)
			if resetDur > ShortCooldownThreshold {
				resetDur = addBoundedResetJitter(deploymentID, now, resetDur)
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

func parseQuotaBuckets(hdr http.Header, now time.Time) quotaBuckets {
	return quotaBuckets{
		parseBucket(hdr, "anthropic-ratelimit-requests-limit", "anthropic-ratelimit-requests-remaining", "anthropic-ratelimit-requests-reset", now),
		parseBucket(hdr, "x-ratelimit-limit-requests", "x-ratelimit-remaining-requests", "x-ratelimit-reset-requests", now),
		parseBucket(hdr, "anthropic-ratelimit-input-tokens-limit", "anthropic-ratelimit-input-tokens-remaining", "anthropic-ratelimit-input-tokens-reset", now),
		parseBucket(hdr, "anthropic-ratelimit-tokens-limit", "anthropic-ratelimit-tokens-remaining", "anthropic-ratelimit-tokens-reset", now),
		parseBucket(hdr, "anthropic-ratelimit-output-tokens-limit", "anthropic-ratelimit-output-tokens-remaining", "anthropic-ratelimit-output-tokens-reset", now),
		parseBucket(hdr, "x-ratelimit-limit-tokens", "x-ratelimit-remaining-tokens", "x-ratelimit-reset-tokens", now),
	}
}

func parseBucket(hdr http.Header, limitKey, remKey, resetKey string, now time.Time) bucketObservation {
	var b bucketObservation
	if v := strings.TrimSpace(hdr.Get(limitKey)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			b.limit = n
		}
	}
	if v := strings.TrimSpace(hdr.Get(remKey)); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n >= 0 {
			b.remaining, b.hasRem = n, true
		}
	}
	if v := strings.TrimSpace(hdr.Get(resetKey)); v != "" {
		if t, ok := parseResetTimestampOrDuration(v, now); ok {
			b.resetAt = t
		}
	}
	return b
}

// Record at header arrival. A slow body must not extend a relative reset
// or overwrite a newer response from the same deployment when it finishes.
func (g *Gateway) observeHeadroom(c candidate, hdr http.Header, arrival replyArrival) {
	rs := g.router()
	id, tag := c.deploymentID, g.candidateRuntimeTag(c)
	// Hold the channel read lock through publication, in channel → router
	// order. An old snapshot must never displace a replacement's quota.
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if g.currentHealthChannel(g.channels.rows, id, c.revision, tag) == nil {
		return
	}
	prev := rs.activeHeadroomLocked(id, c.revision, tag)
	if snap := mergeHeadroomObservations(parseQuotaBuckets(hdr, arrival.at), prev, arrival); snap != nil {
		if rs.headroom == nil {
			rs.headroom = make(map[string]*UpstreamHeadroomSnapshot)
		}
		snap.revision, snap.runtimeTag = c.revision, tag
		rs.headroom[id] = snap
	}
}

func mergeHeadroomObservations(updates quotaBuckets, prev *UpstreamHeadroomSnapshot, arrival replyArrival) *UpstreamHeadroomSnapshot {
	now := arrival.at
	var snap *UpstreamHeadroomSnapshot
	for i, b := range updates {
		if (!b.hasRem && b.limit == 0) || (!b.resetAt.IsZero() && !b.resetAt.After(now)) {
			continue
		}
		if snap == nil {
			snap = &UpstreamHeadroomSnapshot{}
			if prev != nil {
				*snap = *prev
			}
		}
		old := snap.buckets[i]
		// Publication can be reordered while a channel update is in flight.
		if old.order > arrival.order {
			continue
		}
		b.order = arrival.order
		if now.Before(old.resetAt) {
			// A later limit can complete a remaining count. It cannot
			// release a known low quota or extend its original window.
			if !b.hasRem && old.hasRem {
				if old.limit == 0 {
					snap.buckets[i].limit = b.limit
					snap.buckets[i].order = arrival.order
				}
				continue
			}
			if b.limit == 0 {
				b.limit = old.limit
			}
			if b.resetAt.IsZero() {
				b.resetAt = old.resetAt
			}
		}
		if b.resetAt.IsZero() {
			b.resetAt = now.Add(DefaultHeadroomWindow)
		} else if b.resetAt.Sub(now) > MaxCooldownDuration {
			b.resetAt = now.Add(MaxCooldownDuration)
		}
		snap.buckets[i] = b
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

func selectResetCooldown(buckets quotaBuckets, now time.Time) (time.Duration, bool) {
	var exhaustedDur, anyDur time.Duration
	for _, b := range buckets {
		if !b.resetAt.After(now) {
			continue
		}
		d := b.resetAt.Sub(now)
		if b.hasRem && b.remaining == 0 {
			exhaustedDur = max(exhaustedDur, d)
		}
		if anyDur == 0 || d < anyDur {
			anyDur = d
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
		return time.Duration(math.Ceil(min(sec, MaxCooldownDuration.Seconds()) * float64(time.Second))), true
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
		return t, true
	}
	if t, err := http.ParseTime(s); err == nil {
		return t, true
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return now.Add(d), true
	}
	if sec, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(sec) && !math.IsInf(sec, 0) && sec >= 0 {
		if sec >= 1e9 {
			whole := int64(sec)
			t := time.Unix(whole, int64((sec-float64(whole))*1e9)).UTC()
			return t, true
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

// A successful recovery probe removes the health entry. Keep the order
// with the quota windows so an older error body cannot undo recovery.
func (rs *routerState) acceptRateLimitLocked(id string, rev uint64, tag string, order uint64) bool {
	if order == 0 {
		return true // health probes without a provider exchange
	}
	snap := rs.activeHeadroomLocked(id, rev, tag)
	if snap == nil {
		snap = &UpstreamHeadroomSnapshot{revision: rev, runtimeTag: tag}
		if rs.headroom == nil {
			rs.headroom = make(map[string]*UpstreamHeadroomSnapshot)
		}
		rs.headroom[id] = snap
	}
	if order < snap.rateLimitOrder {
		return false
	}
	snap.rateLimitOrder = order
	return true
}

func (rs *routerState) activeHeadroomLocked(id string, rev uint64, tag string) *UpstreamHeadroomSnapshot {
	snap := rs.headroom[id]
	if snap == nil || snap.revision != rev || snap.runtimeTag != tag {
		return nil
	}
	return snap
}

func (g *Gateway) shouldThrottleBatchCandidate(c candidate) (bool, int) {
	if g == nil || c.deploymentID == "" {
		return false, 0
	}
	tag := g.candidateRuntimeTag(c)
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.nowTime()
	snap := rs.activeHeadroomLocked(c.deploymentID, c.revision, tag)
	if snap == nil {
		return false, 0
	}
	var wait time.Duration
	for _, b := range snap.buckets {
		if !b.hasRem || !now.Before(b.resetAt) {
			continue
		}
		if ratio, ok := bucketRatio(b.remaining, b.limit); ok && ratio < BatchHeadroomReserveRatio {
			wait = max(wait, b.resetAt.Sub(now))
		}
	}
	if wait == 0 {
		return false, 0
	}
	retrySec := int((min(wait, MaxCooldownDuration) + time.Second - 1) / time.Second)
	return true, retrySec
}
