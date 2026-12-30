package gateway

import (
	"cmp"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
)

const (
	// DefaultDeploymentWeight is used when no custom weight has been configured.
	DefaultDeploymentWeight = 1
	// DefaultInitialBackoff is the starting cooldown duration for 5xx, transport
	// failures, and 429 responses without a valid Retry-After header.
	DefaultInitialBackoff = 15 * time.Second
	// MaxCooldownDuration caps both Retry-After honors and exponential backoff.
	MaxCooldownDuration = 5 * time.Minute
	// DefaultCredentialPause is the pause window after an upstream 401/403 before
	// allowing a single-flight half-open probe (unless revision/credential rotates).
	DefaultCredentialPause = 5 * time.Minute
	// TransientFailureWindow is how close two transient failures (5xx, no
	// connection, stream idle timeout) of one deployment must be to start a
	// cooldown. A single failure is only recorded.
	TransientFailureWindow = 60 * time.Second
)

// HealthState identifies the runtime health phase of a managed deployment.
type HealthState string

const (
	HealthHealthy          HealthState = "healthy"
	HealthCooldown         HealthState = "cooldown"
	HealthHalfOpen         HealthState = "half_open"
	HealthCredentialPaused HealthState = "credential_paused"
)

// DeploymentHealth is a concurrency-safe snapshot of a managed deployment's
// routing health and weight.
type DeploymentHealth struct {
	DeploymentID     string      `json:"deployment_id"`
	ConnectionID     string      `json:"connection_id,omitempty"`
	Revision         uint64      `json:"revision,omitempty"`
	State            HealthState `json:"state"`
	CooldownUntil    time.Time   `json:"cooldown_until,omitempty"`
	ConsecutiveFails int         `json:"consecutive_fails,omitempty"`
	HalfOpenInFlight bool        `json:"half_open_in_flight,omitempty"`
	LastHTTPStatus   int         `json:"last_http_status,omitempty"`
	Reason           string      `json:"reason,omitempty"`
	Weight           int         `json:"weight"`
}

type healthEntry struct {
	revision         uint64
	runtimeTag       string
	state            HealthState
	cooldownUntil    time.Time
	shortCooldown    bool
	consecutiveFails int
	halfOpenInFlight bool
	lastHTTPStatus   int
	reason           string
	// A healthy deployment's first transient failure inside TransientFailureWindow.
	transientFails int
	transientAt    time.Time
}

// onlyRecordsFailures reports an entry that holds recorded transient failures
// but no cooldown, pause or probe.
func (e *healthEntry) onlyRecordsFailures() bool {
	return e.state == HealthHealthy && e.consecutiveFails == 0 && !e.halfOpenInFlight
}

type wrrBucket struct {
	peerSetKey string
	current    map[string]int
}

type attemptSkip struct {
	state         HealthState
	reason        string
	httpStatus    int
	retryAfterSec int
}

type accountPauseEntry struct {
	cooldownUntil    time.Time
	halfOpenInFlight bool
	lastHTTPStatus   int
	reason           string
	pausedByID       string
	revision         uint64
	runtimeTag       string
}

type routerState struct {
	replyOrder       atomic.Uint64
	history          healthQueue
	mu               sync.Mutex
	now              func() time.Time
	health           map[string]*healthEntry
	accountPauses    map[string]*accountPauseEntry
	weights          map[string]int
	persistedWeights map[string]int
	wrr              map[string]*wrrBucket
	headroom         map[string]*UpstreamHeadroomSnapshot
}

func (g *Gateway) router() *routerState {
	g.routingOnce.Do(func() {
		g.routing = &routerState{
			now:              time.Now,
			health:           make(map[string]*healthEntry),
			accountPauses:    make(map[string]*accountPauseEntry),
			weights:          make(map[string]int),
			persistedWeights: make(map[string]int),
			wrr:              make(map[string]*wrrBucket),
			headroom:         make(map[string]*UpstreamHeadroomSnapshot),
		}
	})
	return g.routing
}

// SetRouterClock overrides the clock used for cooldown and Retry-After windows.
// Passing nil restores time.Now.
func (g *Gateway) SetRouterClock(now func() time.Time) {
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if now == nil {
		rs.now = time.Now
		return
	}
	rs.now = now
}

// SetDeploymentWeight sets the Smooth WRR weight for a deployment ID. Values <= 0
// reset to DefaultDeploymentWeight (1).
func (g *Gateway) SetDeploymentWeight(id string, weight int) {
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if weight <= 0 {
		delete(rs.weights, id)
	} else {
		rs.weights[id] = weight
	}
	clear(rs.wrr)
}

// DeploymentWeight returns the configured Smooth WRR weight for id (default 1).
func (g *Gateway) DeploymentWeight(id string) int {
	rows := g.channels.snapshot()
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	rs.syncChannelWeightsLocked(rows)
	return rs.deploymentWeightLocked(id)
}

func (rs *routerState) syncChannelWeightsLocked(rows []Channel) {
	if len(rows) == 0 && len(rs.persistedWeights) == 0 {
		return
	}
	next := make(map[string]int, len(rows))
	for _, ch := range rows {
		if ch.weight > 0 {
			next[ch.ID] = ch.weight
		}
	}
	rs.persistedWeights = next
}

func (rs *routerState) deploymentWeightLocked(id string) int {
	if w := rs.weights[id]; w > 0 {
		return w
	}
	if w := rs.persistedWeights[id]; w > 0 {
		return w
	}
	return DefaultDeploymentWeight
}

// Keep one clock for the attempt. Reading it at header arrival must not
// wait for a channel writer or for quota publication under rs.mu.
func (rs *routerState) attemptClock() func() time.Time {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.now != nil {
		return rs.now
	}
	return time.Now
}

func (rs *routerState) nowTime() time.Time {
	if rs.now != nil {
		return rs.now()
	}
	return time.Now()
}

func (g *Gateway) channelRuntimeTag(ch Channel) string {
	return g.manifestRuntimeTag(ch.manifest())
}

func (g *Gateway) candidateRuntimeTag(c candidate) string {
	if c.revision == 0 || c.m == nil {
		return ""
	}
	return g.manifestRuntimeTag(c.m)
}

func (g *Gateway) manifestRuntimeTag(m *manifest.Manifest) string {
	credEnv := ""
	if m.APIKeyEnv != nil {
		credEnv = *m.APIKeyEnv
	}
	return model.ChannelRuntimeTag(m.ProxyProfile, m.Upstream.URL, credEnv, g.probeKey[:], m.ProxyURL)
}

func (e *healthEntry) phase(now time.Time) HealthState {
	if e == nil {
		return HealthHealthy
	}
	switch {
	case e.halfOpenInFlight:
		return HealthHalfOpen
	case now.Before(e.cooldownUntil):
		return e.state
	case e.consecutiveFails > 0 || e.state != HealthHealthy:
		return HealthHalfOpen
	default:
		return HealthHealthy
	}
}

// RouterHealth returns a snapshot of every live managed deployment's health and weight.
func (g *Gateway) RouterHealth() map[string]DeploymentHealth {
	return g.routerHealth(g.channels.snapshot(), false)
}

// A later attempt can put the route on a shorter cooldown while the account
// remains paused. Alerts and replacement reviews need the account's actual
// wait. Keep the raw route state for metrics and recovery probes.
func (g *Gateway) routerHealth(rows []Channel, includeAccountPause bool) map[string]DeploymentHealth {
	rs := g.router()
	rs.mu.Lock()
	defer rs.mu.Unlock()

	now := rs.nowTime()
	rs.syncChannelWeightsLocked(rows)
	out := make(map[string]DeploymentHealth, len(rows))
	for _, ch := range rows {
		tag := g.channelRuntimeTag(ch)
		entry := rs.activeEntryLocked(ch.ID, ch.Revision, tag)
		dh := DeploymentHealth{
			DeploymentID: ch.ID,
			ConnectionID: ch.ConnectionID,
			Revision:     ch.Revision,
			State:        entry.phase(now),
			Weight:       rs.deploymentWeightLocked(ch.ID),
		}
		if entry != nil {
			dh.CooldownUntil = entry.cooldownUntil
			dh.ConsecutiveFails = entry.consecutiveFails
			dh.HalfOpenInFlight = entry.halfOpenInFlight
			dh.LastHTTPStatus = entry.lastHTTPStatus
			dh.Reason = entry.reason
		}
		if pause := rs.accountPauses[ch.ConnectionID]; includeAccountPause && pause != nil &&
			pause.pausedByID == ch.ID && pause.revision == ch.Revision && pause.runtimeTag == tag &&
			(now.Before(pause.cooldownUntil) || pause.halfOpenInFlight) {
			dh.State = HealthCredentialPaused
			dh.CooldownUntil = pause.cooldownUntil
			dh.LastHTTPStatus = pause.lastHTTPStatus
			dh.Reason = pause.reason
		}
		out[ch.ID] = dh
	}
	return out
}

func (rs *routerState) activeEntryLocked(id string, rev uint64, tag string) *healthEntry {
	entry := rs.health[id]
	if entry == nil {
		return nil
	}
	if entry.revision != rev || entry.runtimeTag != tag {
		return nil
	}
	return entry
}

func (rs *routerState) isSelectableLocked(id string, rev uint64, tag string, now time.Time) bool {
	if rev == 0 || id == "" {
		return true
	}
	entry := rs.activeEntryLocked(id, rev, tag)
	if entry == nil || (entry.state == HealthHealthy && entry.consecutiveFails == 0) {
		return true
	}
	if now.Before(entry.cooldownUntil) {
		return false
	}
	return !entry.halfOpenInFlight
}

func (rs *routerState) activeAccountPauseLocked(g *Gateway, rows []Channel, connID string) *accountPauseEntry {
	if connID == "" || rs.accountPauses == nil {
		return nil
	}
	acct := rs.accountPauses[connID]
	if acct == nil {
		return nil
	}
	if acct.pausedByID != "" && g.currentHealthChannel(rows, acct.pausedByID, acct.revision, acct.runtimeTag) == nil {
		delete(rs.accountPauses, connID)
		return nil
	}
	return acct
}

func (rs *routerState) pausedAccountEntryLocked(g *Gateway, rows []Channel, connID string, now time.Time) *accountPauseEntry {
	acct := rs.activeAccountPauseLocked(g, rows, connID)
	if acct == nil {
		return nil
	}
	if now.Before(acct.cooldownUntil) || acct.halfOpenInFlight {
		return acct
	}
	return nil
}

func (rs *routerState) clearAccountPauseLocked(rows []Channel, connID string) {
	if connID == "" {
		return
	}
	delete(rs.accountPauses, connID)
	for i := range rows {
		ch := &rows[i]
		if ch.ConnectionID != connID {
			continue
		}
		if e := rs.health[ch.ID]; e != nil && e.state == HealthCredentialPaused {
			delete(rs.health, ch.ID)
		}
	}
}

func (rs *routerState) isSelectable(g *Gateway, c candidate) bool {
	if c.revision == 0 || c.deploymentID == "" {
		return true
	}
	return rs.selectableFrom(g, c, g.channels.snapshot())
}

// Review callers may already hold the channel writer lock. Use the exact
// channels they are reviewing, including when a replica is still refreshing.
func (rs *routerState) selectableFrom(g *Gateway, c candidate, rows []Channel) bool {
	if c.revision == 0 || c.deploymentID == "" {
		return true
	}
	tag := g.candidateRuntimeTag(c)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.nowTime()
	if !rs.isSelectableLocked(c.deploymentID, c.revision, tag, now) {
		return false
	}
	return rs.pausedAccountEntryLocked(g, rows, c.connectionID, now) == nil
}

// currentHealthChannel checks a snapshot taken before acquiring rs.mu.
func (g *Gateway) currentHealthChannel(rows []Channel, id string, rev uint64, tag string) *Channel {
	for i := range rows {
		ch := &rows[i]
		if ch.ID == id {
			if ch.Revision != rev || g.channelRuntimeTag(*ch) != tag {
				return nil
			}
			return ch
		}
	}
	return nil
}

// Order is independent of time: two responses can arrive in the same
// clock tick, and concurrent replies can finish reading in either order.
type replyArrival struct {
	at    time.Time
	order uint64
}

type attemptHeaders struct {
	http.Header
	arrival replyArrival
}

type healthTrigger struct {
	arrival   replyArrival
	probe     *healthEntry
	acctProbe *accountPauseEntry
	requestID string
}

func (rs *routerState) acquireAttempt(g *Gateway, c candidate) (func(int, error, string, bool), *attemptSkip) {
	return rs.acquireRequestAttempt(g, c, "")
}

func (rs *routerState) acquireRequestAttempt(g *Gateway, c candidate, requestID string) (func(status int, err error, retryAfter string, clientCanceled bool), *attemptSkip) {
	finish, skip := rs.acquireRequestAttemptWithHeaders(g, c, requestID)
	if skip != nil {
		return nil, skip
	}
	return func(status int, err error, retryAfter string, clientCanceled bool) {
		var hdr http.Header
		if retryAfter != "" {
			hdr = http.Header{"Retry-After": []string{retryAfter}}
		}
		finish(status, err, attemptHeaders{Header: hdr}, clientCanceled)
	}, nil
}

// checkSkip reports whether a managed candidate is currently skipped due to
// configuration drift, an account pause, or an active cooldown, without
// mutating route health or claiming a half-open probe slot.
func (rs *routerState) checkSkip(g *Gateway, c candidate) *attemptSkip {
	if c.revision == 0 || c.deploymentID == "" {
		return nil
	}
	tag := g.candidateRuntimeTag(c)
	rows := g.channels.snapshot()
	rs.mu.Lock()
	defer rs.mu.Unlock()

	if g.currentHealthChannel(rows, c.deploymentID, c.revision, tag) == nil {
		return &attemptSkip{reason: skipRouteChanged}
	}
	now := rs.nowTime()
	if acct := rs.pausedAccountEntryLocked(g, rows, c.connectionID, now); acct != nil {
		rem := int((acct.cooldownUntil.Sub(now) + time.Second - 1) / time.Second)
		if rem < 1 {
			rem = 1
		}
		return &attemptSkip{
			state:         HealthCredentialPaused,
			reason:        acct.reason,
			httpStatus:    acct.lastHTTPStatus,
			retryAfterSec: rem,
		}
	}
	entry := rs.activeEntryLocked(c.deploymentID, c.revision, tag)
	if entry != nil && now.Before(entry.cooldownUntil) {
		rem := int((entry.cooldownUntil.Sub(now) + time.Second - 1) / time.Second)
		if rem < 1 {
			rem = 1
		}
		return &attemptSkip{
			state:         entry.state,
			reason:        entry.reason,
			httpStatus:    entry.lastHTTPStatus,
			retryAfterSec: rem,
		}
	}
	return nil
}

func (rs *routerState) acquireRequestAttemptWithHeaders(g *Gateway, c candidate, requestID string) (func(status int, err error, respHeaders attemptHeaders, clientCanceled bool), *attemptSkip) {
	if c.revision == 0 || c.deploymentID == "" {
		return func(int, error, attemptHeaders, bool) {}, nil
	}
	tag := g.candidateRuntimeTag(c)
	rows := g.channels.snapshot()
	rs.mu.Lock()
	defer rs.mu.Unlock()

	ch := g.currentHealthChannel(rows, c.deploymentID, c.revision, tag)
	if ch == nil {
		return nil, &attemptSkip{reason: skipRouteChanged}
	}

	now := rs.nowTime()
	entry := rs.activeEntryLocked(c.deploymentID, c.revision, tag)
	var probe *healthEntry
	if entry == nil {
		delete(rs.health, c.deploymentID)
	} else if now.Before(entry.cooldownUntil) {
		rem := int((entry.cooldownUntil.Sub(now) + time.Second - 1) / time.Second)
		if rem < 1 {
			rem = 1
		}
		return nil, &attemptSkip{
			state:         entry.state,
			reason:        entry.reason,
			httpStatus:    entry.lastHTTPStatus,
			retryAfterSec: rem,
		}
	}
	var acctProbe *accountPauseEntry
	if ch.ConnectionID != "" {
		if acct := rs.activeAccountPauseLocked(g, rows, ch.ConnectionID); acct != nil {
			if now.Before(acct.cooldownUntil) {
				rem := int((acct.cooldownUntil.Sub(now) + time.Second - 1) / time.Second)
				if rem < 1 {
					rem = 1
				}
				return nil, &attemptSkip{
					state:         HealthCredentialPaused,
					reason:        acct.reason,
					httpStatus:    acct.lastHTTPStatus,
					retryAfterSec: rem,
				}
			}
			if acct.halfOpenInFlight {
				return nil, &attemptSkip{
					state:         HealthHalfOpen,
					reason:        "half_open_probe_in_flight",
					httpStatus:    acct.lastHTTPStatus,
					retryAfterSec: 1,
				}
			}
			acct.halfOpenInFlight = true
			acctProbe = acct
		}
	}
	if entry != nil {
		if entry.consecutiveFails > 0 || entry.state != HealthHealthy {
			if entry.halfOpenInFlight {
				if acctProbe != nil {
					acctProbe.halfOpenInFlight = false
				}
				return nil, &attemptSkip{
					state:         HealthHalfOpen,
					reason:        "half_open_probe_in_flight",
					httpStatus:    entry.lastHTTPStatus,
					retryAfterSec: 1,
				}
			}
			entry.state = HealthHalfOpen
			entry.halfOpenInFlight = true
			probe = entry
		}
	}

	var once sync.Once
	finish := func(status int, err error, respHeaders attemptHeaders, clientCanceled bool) {
		once.Do(func() {
			retryAfter := respHeaders.Get("Retry-After")
			rs.finishAttemptWithHeaders(g, c.connectionID, c.deploymentID, c.revision, tag, probe != nil, status, err, retryAfter, respHeaders.Header, clientCanceled, healthTrigger{probe: probe, acctProbe: acctProbe, requestID: requestID, arrival: respHeaders.arrival})
		})
	}
	return finish, nil
}

func (rs *routerState) finishAttempt(g *Gateway, connID, id string, rev uint64, tag string, wasHalfOpen bool, status int, err error, retryAfter string, clientCanceled bool, trigger ...healthTrigger) {
	var hdr http.Header
	if retryAfter != "" {
		hdr = http.Header{"Retry-After": []string{retryAfter}}
	}
	rs.finishAttemptWithHeaders(g, connID, id, rev, tag, wasHalfOpen, status, err, retryAfter, hdr, clientCanceled, trigger...)
}

func (rs *routerState) finishAttemptWithHeaders(g *Gateway, connID, id string, rev uint64, tag string, wasHalfOpen bool, status int, err error, retryAfter string, respHeaders http.Header, clientCanceled bool, trigger ...healthTrigger) {
	var source healthTrigger
	if len(trigger) != 0 {
		source = trigger[0]
	}
	owner := source.probe
	acctOwner := source.acctProbe
	var cooldownLevel, cooldownReason string

	// Acquire in channel → router order, preserving publication order
	// even if a replacement is approved while we wait for the router.
	g.channels.mu.RLock()
	rows := g.channels.rows
	rs.mu.Lock()
	g.channels.mu.RUnlock()
	ch := g.currentHealthChannel(rows, id, rev, tag)
	if ch == nil {
		// If the original configuration returns, its completed probe must not
		// still own a slot. A replacement entry belongs to a different lease.
		if wasHalfOpen && owner != nil && rs.health[id] == owner {
			owner.halfOpenInFlight = false
			owner.state = HealthCooldown
		}
		if acctOwner != nil && rs.accountPauses[connID] == acctOwner {
			acctOwner.halfOpenInFlight = false
		}
		rs.mu.Unlock()
		return
	}
	entry := rs.activeEntryLocked(id, rev, tag)
	if wasHalfOpen {
		if entry == nil || !entry.halfOpenInFlight || entry != owner {
			if acctOwner != nil && rs.accountPauses[connID] == acctOwner {
				acctOwner.halfOpenInFlight = false
			}
			rs.mu.Unlock()
			return
		}
		entry.halfOpenInFlight = false
	} else if entry != nil && entry.halfOpenInFlight {
		// The recovery probe owns health transitions while it is in flight.
		if acctOwner != nil && rs.accountPauses[connID] == acctOwner {
			acctOwner.halfOpenInFlight = false
		}
		rs.mu.Unlock()
		return
	}
	if acctOwner != nil && rs.accountPauses[connID] == acctOwner {
		acctOwner.halfOpenInFlight = false
	}

	now := rs.nowTime()
	if clientCanceled && !errors.Is(err, model.ErrStreamIdleTimeout) {
		if wasHalfOpen {
			entry.state = HealthCooldown
			entry.cooldownUntil = now
		}
		rs.mu.Unlock()
		return
	}

	if respHeaders == nil && retryAfter != "" {
		respHeaders = http.Header{"Retry-After": []string{retryAfter}}
	}
	// Provider deadlines start when headers arrive. Time spent reading
	// a slow error body must not restart a relative retry window.
	receivedAt := source.arrival.at
	if receivedAt.IsZero() || receivedAt.After(now) {
		receivedAt = now
	}
	parsedRL := ParseUpstreamRateLimitHeaders(id, respHeaders, status, receivedAt)

	before := entry.phase(now)
	if err == nil && status >= 200 && status < 300 {
		// After cooldown expires, only a recovery probe can clear the entry.
		// Recorded transient failures end at the first success.
		if wasHalfOpen || entry == nil || now.Before(entry.cooldownUntil) || entry.onlyRecordsFailures() {
			delete(rs.health, id)
			if before != HealthHealthy {
				rs.recordHealthLocked(g, ch, now, HealthHealthy, source.requestID)
			}
		}
		// Any successful attempt on a shared ConnectionID proves the account
		// credential/balance is working again; clear paused entries across siblings.
		if ch.ConnectionID != "" && (acctOwner != nil || rs.accountPauses[ch.ConnectionID] != nil) {
			rs.clearAccountPauseLocked(rows, ch.ConnectionID)
		}
		rs.mu.Unlock()
		return
	}

	ensureEntry := func() *healthEntry {
		if entry == nil {
			entry = &healthEntry{revision: rev, runtimeTag: tag}
			rs.health[id] = entry
		}
		return entry
	}
	setAccountPause := func(reason string) {
		if ch.ConnectionID == "" {
			return
		}
		if rs.accountPauses == nil {
			rs.accountPauses = make(map[string]*accountPauseEntry)
		}
		rs.accountPauses[ch.ConnectionID] = &accountPauseEntry{
			cooldownUntil:  now.Add(DefaultCredentialPause),
			lastHTTPStatus: status,
			reason:         reason,
			pausedByID:     id,
			revision:       rev,
			runtimeTag:     tag,
		}
	}

	class := failureClassOf(err)
	if class == provider.FailureNone && err != nil {
		class = classifyAttemptFailure(ch.providerID, status, err)
	}

	switch {
	case class == provider.FailureContextTooLong || class == provider.FailureContentRefused:
		// Request-level rejections prove the endpoint answered and do not degrade route health.
		if wasHalfOpen {
			delete(rs.health, id)
			if before != HealthHealthy {
				rs.recordHealthLocked(g, ch, now, HealthHealthy, source.requestID)
			}
		}
		if acctOwner != nil && ch.ConnectionID != "" {
			rs.clearAccountPauseLocked(rows, ch.ConnectionID)
		}
	case class == provider.FailureBalanceExhausted || class == provider.FailureKeyInvalid:
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCredentialPaused
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(DefaultCredentialPause)
		e.reason = string(class)
		setAccountPause(e.reason)
		cooldownLevel, cooldownReason = "credential", e.reason
	case class == provider.FailureRegionRefused:
		// Region restrictions can be model-specific on aggregators/cloud accounts;
		// cool down only this deployment instead of pausing the entire ConnectionID.
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCooldown
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(MaxCooldownDuration)
		e.reason = string(class)
		cooldownLevel, cooldownReason = "deployment", e.reason
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCredentialPaused
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(DefaultCredentialPause)
		e.reason = upstreamHealthReason(status)
		setAccountPause(e.reason)
		cooldownLevel, cooldownReason = "credential", e.reason
	case class == provider.FailureModelNotFound:
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCooldown
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(MaxCooldownDuration)
		e.reason = string(class)
		cooldownLevel, cooldownReason = "deployment", e.reason
	case class == provider.FailureOverloaded && status < 500,
		class == provider.FailureRateLimited || status == http.StatusTooManyRequests:
		if !rs.acceptRateLimitLocked(id, rev, tag, source.arrival.order) {
			break
		}
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCooldown
		e.lastHTTPStatus = status
		if parsedRL.HasCooldown {
			e.cooldownUntil = parsedRL.CooldownUntil
			e.shortCooldown = parsedRL.ShortCooldown
		} else {
			dur := parseRetryAfterCooldown(retryAfter, receivedAt)
			e.cooldownUntil = receivedAt.Add(dur)
			e.shortCooldown = dur <= ShortCooldownThreshold
		}
		e.reason = "rate_limited"
		if class == provider.FailureOverloaded && status < 500 {
			e.reason = string(class)
		}
		cooldownLevel, cooldownReason = "deployment", e.reason
	case status == http.StatusNotFound:
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCooldown
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(exponentialBackoff(e.consecutiveFails))
		e.reason = "upstream_model_unavailable"
		cooldownLevel, cooldownReason = "deployment", e.reason
	case status >= 500 || errors.Is(err, model.ErrProviderNotReached) || errors.Is(err, model.ErrStreamIdleTimeout) || (status == 0 && errors.Is(err, model.ErrAcceptanceUnknown)):
		if !wasHalfOpen && rs.soleRouteLocked(g, rows, id, now) {
			if entry == nil || entry.onlyRecordsFailures() {
				e := ensureEntry()
				e.state, e.transientFails, e.transientAt = HealthHealthy, e.transientFails+1, now
			}
			break
		}
		if !wasHalfOpen && (entry == nil || entry.onlyRecordsFailures()) &&
			(entry == nil || entry.transientFails == 0 || now.Sub(entry.transientAt) > TransientFailureWindow) {
			e := ensureEntry()
			e.state, e.transientFails, e.transientAt = HealthHealthy, 1, now
			break
		}
		e := ensureEntry()
		e.transientFails, e.transientAt = 0, time.Time{}
		e.consecutiveFails++
		e.state = HealthCooldown
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(exponentialBackoff(e.consecutiveFails))
		e.reason = "upstream_transient_failure"
		if class == provider.FailureOverloaded {
			e.reason = string(class)
		}
		cooldownLevel, cooldownReason = "deployment", e.reason
	case wasHalfOpen && err != nil:
		e := ensureEntry()
		e.consecutiveFails++
		e.state = HealthCooldown
		e.lastHTTPStatus = status
		e.cooldownUntil = now.Add(exponentialBackoff(e.consecutiveFails))
		e.reason = "probe_failed"
		cooldownLevel, cooldownReason = "deployment", e.reason
	}
	if acctOwner != nil && rs.accountPauses[ch.ConnectionID] == acctOwner && cooldownLevel != "credential" {
		acctOwner.cooldownUntil = now.Add(DefaultInitialBackoff)
	}
	if cooldownLevel != "" && before != entry.state {
		rs.recordHealthLocked(g, ch, now, entry.state, source.requestID)
	}
	rs.mu.Unlock()

	if cooldownLevel != "" {
		g.RecordChannelCooldown(connID, id, cooldownLevel, cooldownReason)
	}
}

// soleRouteLocked reports whether some client protocol that deployment id can
// serve has no other selectable route of the same public model. A sibling counts
// only when it is enabled, configured, selectable right now and can serve that
// protocol, so a Responses-only sibling does not stand in for a Chat route.
// The exemption is deliberately per deployment: health is shared across
// protocols, so a route that is the last one for any protocol stays open even
// when its other protocols have healthy siblings.
// rows is a channel snapshot taken before rs.mu; the caller holds rs.mu.
func (rs *routerState) soleRouteLocked(g *Gateway, rows []Channel, id string, now time.Time) bool {
	var self *Channel
	for i := range rows {
		if rows[i].ID == id {
			self = &rows[i]
			break
		}
	}
	if self == nil || self.PublicModel == "" {
		return false
	}
	serves := func(ch Channel, client string) bool {
		// A deployment with an undeclared protocol is matched on its model alone.
		return client == "" || slices.Contains(modelClientProtocols(ch.Protocol, true), client)
	}
	clients := modelClientProtocols(self.Protocol, true)
	if len(clients) == 0 {
		clients = []string{""}
	}
	for _, client := range clients {
		covered := false
		for _, ch := range rows {
			if ch.ID == id || ch.PublicModel != self.PublicModel || !ch.routable() || !serves(ch, client) {
				continue
			}
			if rs.isSelectableLocked(ch.ID, ch.Revision, g.channelRuntimeTag(ch), now) && rs.pausedAccountEntryLocked(g, rows, ch.ConnectionID, now) == nil {
				covered = true
				break
			}
		}
		if !covered {
			return true
		}
	}
	return false
}

func upstreamHealthReason(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "upstream_credential_rejected"
	case http.StatusForbidden:
		return "upstream_forbidden"
	case http.StatusNotFound:
		return "upstream_model_unavailable"
	default:
		return "upstream_error"
	}
}

func parseRetryAfterCooldown(headerVal string, now time.Time) time.Duration {
	trimmed := strings.TrimSpace(headerVal)
	if trimmed == "" {
		return DefaultInitialBackoff
	}
	if sec, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
		if sec <= 0 {
			return DefaultInitialBackoff
		}
		maxSec := int64(MaxCooldownDuration / time.Second)
		if sec >= maxSec {
			return MaxCooldownDuration
		}
		return time.Duration(sec) * time.Second
	}
	if t, err := http.ParseTime(trimmed); err == nil {
		d := t.Sub(now)
		if d <= 0 {
			return DefaultInitialBackoff
		}
		if d > MaxCooldownDuration {
			return MaxCooldownDuration
		}
		return d
	}
	return DefaultInitialBackoff
}

func exponentialBackoff(consecutiveFails int) time.Duration {
	if consecutiveFails <= 1 {
		return DefaultInitialBackoff
	}
	d := DefaultInitialBackoff
	for i := 1; i < consecutiveFails; i++ {
		if d >= MaxCooldownDuration/2 {
			return MaxCooldownDuration
		}
		d *= 2
	}
	if d > MaxCooldownDuration {
		return MaxCooldownDuration
	}
	return d
}

// orderTierWRRLocked applies Nginx Smooth Weighted Round-Robin over an active
// equal-priority tier. When peers cool down or recover, the tier resets cleanly
// so healthy peers immediately absorb 100% of traffic without stale carry-over.
func (rs *routerState) orderTierWRRLocked(tierKey string, tier []candidate) []candidate {
	if len(tier) <= 1 {
		delete(rs.wrr, tierKey)
		return tier
	}
	sorted := slices.Clone(tier)
	slices.SortFunc(sorted, func(a, b candidate) int {
		return strings.Compare(a.deploymentID, b.deploymentID)
	})

	var kb strings.Builder
	for i, c := range sorted {
		if i > 0 {
			kb.WriteByte(',')
		}
		kb.WriteString(c.deploymentID)
		kb.WriteByte('=')
		kb.WriteString(strconv.Itoa(rs.deploymentWeightLocked(c.deploymentID)))
	}
	peerSetKey := kb.String()

	bucket := rs.wrr[tierKey]
	if bucket == nil || bucket.peerSetKey != peerSetKey {
		bucket = &wrrBucket{
			peerSetKey: peerSetKey,
			current:    make(map[string]int, len(sorted)),
		}
		rs.wrr[tierKey] = bucket
	}

	total := 0
	bestIdx := 0
	bestWeight := 0
	for i, c := range sorted {
		w := rs.deploymentWeightLocked(c.deploymentID)
		total += w
		cur := bucket.current[c.deploymentID] + w
		bucket.current[c.deploymentID] = cur
		if i == 0 || cur > bestWeight {
			bestIdx = i
			bestWeight = cur
		}
	}
	selected := sorted[bestIdx]
	bucket.current[selected.deploymentID] -= total

	rest := make([]candidate, 0, len(sorted)-1)
	for i, c := range sorted {
		if i != bestIdx {
			rest = append(rest, c)
		}
	}
	slices.SortFunc(rest, func(a, b candidate) int {
		return cmp.Or(
			cmp.Compare(bucket.current[b.deploymentID], bucket.current[a.deploymentID]),
			strings.Compare(a.deploymentID, b.deploymentID),
		)
	})
	out := make([]candidate, 0, len(sorted))
	out = append(out, selected)
	out = append(out, rest...)
	return out
}
