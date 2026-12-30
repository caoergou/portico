package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/seal"
)

const (
	guardrailsSettingKind   = "guardrails_policy"
	guardrailsSettingTarget = "gateway"
	guardrailsAuditAction   = "settings.guardrails.update"
	// guardrailKindField is the audited choice of one kind, the subject of the change.
	guardrailKindField = "guardrail_kind"
)

type guardrailPolicyState struct {
	// Keep local PostgreSQL commits and activations in order.
	postgresWriteMu sync.Mutex
	// reads lets requests share the reads of PostgreSQL.
	reads guardrailReadQueue

	mu sync.RWMutex
	// generation tracks active policy and seed changes, independent of read health.
	generation  uint64
	seed        [32]byte
	keyVersion  string
	policy      guardrails.Policy
	revision    int64
	guard       *EgressGuard
	loadedStore access.ConfigRepository
	loadedRaw   string
	// Reads of PostgreSQL are numbered as they start. lastRead is the number of
	// the newest one, recordedRead of the one whose result the state shows.
	lastRead, recordedRead uint64
	// changedStore is where the active revision came from.
	changedStore access.ConfigRepository
	turnedOff    map[string]kindTurnedOff
	// problem is why the stored policy is not known, or empty.
	problem     string
	problemRev  int64
	remains     guardrailRemains // what the damaged policy still says
	loadedValid bool
	// validSince is when this process last came to a valid policy: at the start,
	// after a problem, or with another revision.
	validSince time.Time
	// refusedAt is when a request was last refused here because the policy was
	// not known. Other callers that do not get the policy, such as the poller,
	// refuse nobody and leave no request record.
	refusedAt time.Time
	// lateAt is refusedAt for a request that ran out of time. The reads can all
	// succeed then and be too slow for some requests.
	lateAt time.Time
}

// savedGuardrailPolicy is the stored document. Earlier versions read and write
// the policy alone.
type savedGuardrailPolicy struct {
	guardrails.Policy
	// TurnedOff keeps who turned a kind off, so that no page searches the
	// change history for it.
	TurnedOff map[string]kindTurnedOff `json:"turned_off,omitempty"`
	// KindsVersion 记录保存策略时已知的内置个人信息代次；缺失（0）表示升级前保存。
	KindsVersion int `json:"kinds_version,omitempty"`
}

type kindTurnedOff struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

// dropUnknownKinds keeps a kind that only a later version knows from voiding
// the rest of the policy.
func (s *savedGuardrailPolicy) dropUnknownKinds() {
	s.OffKinds = slices.DeleteFunc(s.OffKinds, func(kind string) bool { return !guardrails.CanTurnOff(kind) })
}

// applyLegacyKinds 对升级前已开启个人信息的旧策略，在内存中把新增类别视为关闭，不触发写库。
func (s *savedGuardrailPolicy) applyLegacyKinds() {
	if s.KindsVersion >= guardrails.CurrentKindsVersion || !s.EnablePII {
		return
	}
	changed := false
	for _, kind := range guardrails.PersonalKindsSince(s.KindsVersion) {
		if !slices.Contains(s.OffKinds, kind) {
			s.OffKinds = append(s.OffKinds, kind)
			changed = true
		}
	}
	if changed {
		s.OffKinds = slices.Compact(slices.Sorted(slices.Values(s.OffKinds)))
	}
}

func resolveGuardrailSeedFromKeyring(kr *seal.Keyring) ([32]byte, bool) {
	var out [32]byte
	if kr == nil {
		return out, false
	}
	derived, err := kr.DerivePurposeKey(seal.PurposeGuardrailRedact)
	if err != nil || len(derived) != 32 || isAllZeroBytes(derived) {
		return out, false
	}
	copy(out[:], derived)
	return out, true
}

func resolveGuardrailSeedFromEnv() [32]byte {
	if kr, err := seal.NewKeyringFromEnv(); err == nil {
		if out, ok := resolveGuardrailSeedFromKeyring(kr); ok {
			return out
		}
	}
	var out [32]byte
	for isAllZeroBytes(out[:]) {
		_, _ = rand.Read(out[:])
	}
	return out
}

func isAllZeroBytes(b []byte) bool {
	var acc byte
	for _, v := range b {
		acc |= v
	}
	return acc == 0
}

func seedVersionFingerprint(seed []byte) string {
	sum := sha256.Sum256(seed)
	return "gk1:" + hex.EncodeToString(sum[:6])
}

func (g *Gateway) initGuardrails() {
	seed := resolveGuardrailSeedFromEnv()
	pol := guardrails.DefaultPolicy()
	eg, _ := NewEgressGuard(pol, seed[:])
	g.guardrails.mu.Lock()
	g.guardrails.seed = seed
	g.guardrails.keyVersion = seedVersionFingerprint(seed[:])
	g.guardrails.policy = pol
	g.guardrails.guard = eg
	g.guardrails.loadedValid = false
	g.guardrails.problem = ""
	g.guardrails.problemRev = 0
	g.guardrails.generation++
	g.guardrails.mu.Unlock()
}

func (g *Gateway) ensureGuardrailsLoaded(ctx context.Context) {
	if g == nil || g.Access == nil {
		return
	}
	store := g.configRepo()
	if store == nil {
		return
	}
	g.guardrails.mu.RLock()
	loaded := g.guardrails.loadedStore == store
	g.guardrails.mu.RUnlock()
	if loaded {
		return
	}
	g.loadGuardrails(ctx, store)
}

// loadGuardrails reads and returns the policy for an attempt. Keep the last
// valid policy in memory for single-writer SQLite and diagnostics.
func (g *Gateway) loadGuardrails(parentCtx context.Context, store access.ConfigRepository) (*EgressGuard, error) {
	if !guardrailReadsMustSucceed(store) {
		return g.readGuardrails(parentCtx, parentCtx, store, false)
	}
	if err := parentCtx.Err(); err != nil {
		return nil, err
	}
	// A stalled poller or a warm, weaker policy cannot authorize egress.
	ctx, cancel := context.WithTimeout(parentCtx, guardrailReadBudget)
	defer cancel()
	read := g.joinGuardrailRead(parentCtx, store)
	guard, err := (*EgressGuard)(nil), errGuardrailWaitOver
	select {
	case <-read.done:
		guard, err = read.guard, read.err
	case <-ctx.Done():
		// Only this caller gives up. The read goes on for the others, and its
		// result decides whether the policy counts as unread.
	}
	if gone := parentCtx.Err(); gone != nil {
		return nil, gone
	}
	return guard, err
}

// errGuardrailWaitOver tells a caller whose own time ended from one whose read
// failed. A request record has the text of errGuardrailPolicyUnread for both.
var errGuardrailWaitOver = fmt.Errorf("%w: the caller ran out of time", errGuardrailPolicyUnread)

// guardrailsForRequest is loadGuardrails for a request that is refused without
// the policy. It notes the refusal for the alert.
func (g *Gateway) guardrailsForRequest(ctx context.Context, store access.ConfigRepository) (*EgressGuard, error) {
	guard, err := g.loadGuardrails(ctx, store)
	if err == nil || ctx.Err() != nil || errors.Is(err, errGuardrailPolicyChanged) { // the alert does not look for that one
		return guard, err
	}
	late := err == errGuardrailWaitOver
	if late {
		err = errGuardrailPolicyUnread
	}
	st, now, first := &g.guardrails, time.Now(), false
	st.mu.Lock()
	st.refusedAt = now
	if late {
		first = now.Sub(st.lateAt) >= guardrailLateWindow
		st.lateAt = now
	}
	st.mu.Unlock()
	if first {
		slog.Warn(guardrailsLate, "budget", guardrailReadBudget)
	}
	return guard, err
}

// guardrailReadBudget is how long a request waits for the stored policy, and
// how long one shared read may take from its own start.
const guardrailReadBudget = time.Second

// sharedGuardrailRead is one run of readGuardrails for all the requests that
// asked before it started.
type sharedGuardrailRead struct {
	store access.ConfigRepository
	ctx   context.Context // the values of the request that asked first, without its end
	done  chan struct{}   // closed once guard and err are set
	guard *EgressGuard
	err   error
}

type guardrailReadQueue struct {
	mu      sync.Mutex
	running bool
	waiting []*sharedGuardrailRead // not started, at most one for each store
}

// joinGuardrailRead returns a read that has not started. Everything it reads,
// its retries included, is therefore read after the caller asked. A read in
// flight may have seen the row before a change that the caller must respect, so
// nobody joins it.
func (g *Gateway) joinGuardrailRead(ctx context.Context, store access.ConfigRepository) *sharedGuardrailRead {
	q := &g.guardrails.reads
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, read := range q.waiting {
		if read.store == store {
			return read
		}
	}
	read := &sharedGuardrailRead{store: store, ctx: context.WithoutCancel(ctx), done: make(chan struct{})}
	q.waiting = append(q.waiting, read)
	if !q.running {
		q.running = true
		go g.runGuardrailReads()
	}
	return read
}

// runGuardrailReads runs one read after the other and ends when nobody waits.
func (g *Gateway) runGuardrailReads() {
	q := &g.guardrails.reads
	for {
		q.mu.Lock()
		if len(q.waiting) == 0 {
			q.running = false
			q.mu.Unlock()
			return
		}
		read := q.waiting[0]
		q.waiting = q.waiting[1:]
		q.mu.Unlock()

		ctx, cancel := context.WithTimeout(read.ctx, guardrailReadBudget)
		read.guard, read.err = g.readGuardrails(read.ctx, ctx, read.store, true)
		cancel()
		close(read.done)
	}
}

// guardrailReadObserverKey lets a test observe the database result before it is
// compared with the current generation. A shared read has the observer of the
// request that asked first.
type guardrailReadObserverKey struct{}

func (g *Gateway) readGuardrails(parentCtx, ctx context.Context, store access.ConfigRepository, postgres bool) (guard *EgressGuard, failure error) {
	st := &g.guardrails
	maxAttempts := 1
	var number uint64 // of the last read; stays 0 with SQLite, where no order is kept
	var hasRow bool
	if postgres {
		maxAttempts = 3
		// This runs for several requests in a goroutine of its own, where a
		// panic would end the process.
		defer func() {
			if p := recover(); p != nil {
				st.guardrailReadPanicked(p, number, hasRow)
				guard, failure = nil, errGuardrailPolicyUnread
			}
		}()
	}
	read := func() (int64, json.RawMessage, error) {
		var raw json.RawMessage
		rev, err := store.ReadSetting(ctx, guardrailsSettingKind, guardrailsSettingTarget, &raw)
		return rev, raw, err
	}
	observeRead, _ := parentCtx.Value(guardrailReadObserverKey{}).(func(int64))
	for attempt := 0; ; attempt++ {
		st.mu.Lock()
		if postgres {
			number = st.startGuardrailRead()
		}
		beforeGen := st.generation
		st.mu.Unlock()

		rev, raw, err := read()
		hasRow = hasRow || len(raw) > 0
		if observeRead != nil {
			observeRead(rev)
		}
		if err := parentCtx.Err(); err != nil {
			return nil, err
		}
		rawText := string(raw)
		matches := func() bool {
			return err == nil && st.loadedStore == store && st.loadedValid && st.problem == "" &&
				rev == st.revision && (rev == 0 || st.loadedRaw == rawText)
		}
		// settled answers, with st.mu held, when the state needs no change: it
		// has the result of a later read, or this read confirms it.
		settled := func() (*EgressGuard, bool, error) {
			if postgres && number < st.recordedRead {
				guard, err := st.recordedGuardrails(store)
				return guard, true, err
			}
			if !matches() {
				return nil, false, nil
			}
			st.recordedRead = number
			return st.guard, true, nil
		}
		guard, done, settledErr := func() (*EgressGuard, bool, error) {
			st.mu.Lock()
			defer st.mu.Unlock()
			return settled()
		}()
		if done {
			return guard, settledErr
		}

		// A field that is not there is off, as it was for every earlier version.
		var doc savedGuardrailPolicy
		var decodeErr error
		if err == nil && rev > 0 {
			decodeErr = json.Unmarshal(raw, &doc)
			doc.dropUnknownKinds()
			doc.applyLegacyKinds()
		}

		// record puts the result into the state, or asks for another read.
		record := func() (_ *EgressGuard, again bool, _ error) {
			st.mu.Lock()
			defer st.mu.Unlock()
			if err := parentCtx.Err(); err != nil {
				return nil, false, err
			}
			if guard, done, err := settled(); done {
				return guard, false, err
			}
			var syntax *json.SyntaxError
			if err != nil && !errors.As(err, &syntax) {
				st.recordedRead = number
				st.markGuardrailsUnread(err)
				return nil, false, errGuardrailPolicyUnread
			}
			older := err == nil && rev < st.revision && st.changedStore == store
			changed := beforeGen != st.generation
			if postgres && attempt+1 < maxAttempts && (changed || (attempt == 0 && older)) {
				// Confirm rollbacks and reads that overlap a state change without
				// holding the lock across the PostgreSQL round trip.
				return nil, true, nil
			}
			if postgres && changed && err == nil && rev > 0 && decodeErr == nil {
				// No read confirmed the active policy. An overlapping
				// activation and a revision reset can arrive in either order.
				return nil, false, errGuardrailPolicyChanged
			}
			st.recordedRead = number
			if err == nil && rev == 0 {
				if postgres && st.changedStore == store && st.revision > 0 {
					st.markGuardrailsUnread("stored guardrail policy row missing", "revision", st.revision)
					return nil, false, errGuardrailPolicyUnread
				}
				st.markGuardrailsValid(store, 0)
				return st.guard, false, nil
			}
			if err == nil && decodeErr == nil {
				if err = g.activateGuardrailsLocked(store, doc, rev, rawText); err == nil {
					return st.guard, false, nil
				}
			}
			if st.problem != guardrailsUnusable { // without err, which can quote the policy
				slog.Error(guardrailsUnusable, "revision", rev)
			}
			st.loadedStore, st.problem, st.problemRev, st.remains = store, guardrailsUnusable, rev, readGuardrailRemains(raw)
			return nil, false, errGuardrailPolicyUnavailable
		}
		if guard, again, err := record(); !again {
			return guard, err
		}
	}
}

// guardrailReadPanicked refuses everybody who waits for a read that panicked.
// The next request starts another one.
func (st *guardrailPolicyState) guardrailReadPanicked(p any, number uint64, hasRow bool) {
	value := fmt.Sprint(p)
	if _, ok := p.(runtime.Error); !ok && hasRow {
		value = fmt.Sprintf("%T, not shown because it can quote the policy", p)
	}
	slog.Error("reading the stored guardrail policy panicked", "panic", value, "stack", string(debug.Stack()))
	st.mu.Lock()
	defer st.mu.Unlock()
	if number >= st.recordedRead {
		st.recordedRead = number
		st.markGuardrailsUnread("panic")
	}
}

// startGuardrailRead numbers a read, or a local write, before it asks the
// database. st.mu is held.
func (st *guardrailPolicyState) startGuardrailRead() uint64 {
	st.lastRead++
	return st.lastRead
}

// recordedGuardrails answers a read with the result of a later one that is
// already recorded. The later read started after everybody asked who waits for
// the earlier one, so its policy is recent enough for them. Its failure refuses
// them too: the earlier read may have seen a policy that is no longer stored.
func (st *guardrailPolicyState) recordedGuardrails(store access.ConfigRepository) (*EgressGuard, error) {
	switch {
	case st.problem == guardrailsUnusable:
		return nil, errGuardrailPolicyUnavailable
	case st.problem != "" || !st.loadedValid || st.loadedStore != store:
		return nil, errGuardrailPolicyUnread
	}
	return st.guard, nil
}

func (st *guardrailPolicyState) markGuardrailsUnread(err any, attrs ...any) {
	if st.problem != guardrailsUnread {
		slog.Warn(guardrailsUnread, append([]any{"error", err}, attrs...)...)
	}
	st.loadedStore, st.problem, st.problemRev = nil, guardrailsUnread, 0
}

func (st *guardrailPolicyState) markGuardrailsValid(store access.ConfigRepository, rev int64) {
	st.nowValid(rev)
	st.loadedStore, st.loadedValid, st.problem, st.problemRev = store, true, "", 0
}

func guardrailReadsMustSucceed(repo access.ConfigRepository) bool {
	return access.SharedByReplicas(repo)
}

// nowValid notes the time unless the same policy was already in force.
func (st *guardrailPolicyState) nowValid(rev int64) {
	if !st.loadedValid || st.problem != "" || rev != st.revision {
		st.validSince = time.Now()
	}
}

const (
	guardrailsUnread   = "could not read the stored guardrail policy"
	guardrailsLate     = "could not read the stored guardrail policy in time for every request"
	guardrailsUnusable = "the stored guardrail policy is not valid and is not in force"
)

// guardrailPolicyAlert describes a degraded stored guardrail policy without
// exposing any policy contents.
type guardrailPolicyAlert struct {
	State    string `json:"state"`
	Revision int64  `json:"revision,omitempty"`
	Enforced string `json:"enforced"`
	Message  string `json:"message"`
	// OtherProcess says that requests are refused by a process other than the
	// one that answers, such as a restarted replica with --role=proxy.
	OtherProcess bool `json:"other_process,omitempty"`
}

// guardrailRefusalWindow is how long a refused request speaks for a process
// that this one cannot ask.
const guardrailRefusalWindow = 5 * time.Minute

// guardrailLateWindow is how long the alert stays after a request ran out of
// time. The system health page reads the alert every 30 seconds, so it cannot
// miss one.
const guardrailLateWindow = time.Minute

// GuardrailAlert returns a safe alert describing an unreadable or invalid stored
// guardrail policy, or nil when the policy is healthy. Processes share only the
// database, so another one that refuses requests is known by what it recorded.
func (g *Gateway) GuardrailAlert(ctx context.Context) *guardrailPolicyAlert {
	alert, err := g.readGuardrailAlert(ctx)
	if err != nil {
		slog.Warn("could not look for requests refused by other processes", "error", err)
	}
	return alert
}

// readGuardrailAlert is GuardrailAlert that also reports when the other
// processes are not known.
func (g *Gateway) readGuardrailAlert(ctx context.Context) (*guardrailPolicyAlert, error) {
	alert := g.ownGuardrailAlert(ctx)
	late := alert != nil && alert.Message == guardrailsLate
	// A request record does not name the process that refused. While this one
	// refuses every request, a record can be its own and proves nothing about
	// the others.
	if alert != nil && alert.Enforced == "blocked" && !late || g == nil || g.Ledger == nil {
		return alert, nil
	}
	g.guardrails.mu.RLock()
	// A repair reaches the other processes with their next poll. The records of
	// this process up to its last refusal are left out for the same reason.
	since := g.guardrails.validSince
	if g.guardrails.refusedAt.After(since) {
		since = g.guardrails.refusedAt
	}
	since = since.Add(2 * DefaultRevisionPollInterval)
	g.guardrails.mu.RUnlock()
	if oldest := time.Now().Add(-guardrailRefusalWindow); since.Before(oldest) {
		since = oldest
	}
	refused, err := g.Ledger.FailedSince(ctx, since, errGuardrailPolicyUnavailable.Error(), errGuardrailPolicyUnread.Error())
	if err != nil || !refused {
		return alert, err
	}
	if alert == nil || late {
		alert = &guardrailPolicyAlert{State: "unreadable", Message: guardrailsUnread}
	}
	alert.Enforced, alert.OtherProcess = "blocked", true
	return alert, nil
}

func (g *Gateway) ownGuardrailAlert(ctx context.Context) *guardrailPolicyAlert {
	if g == nil || g.Access == nil {
		return nil
	}
	store := g.configRepo()
	if store == nil {
		return nil
	}
	g.ensureGuardrailsLoaded(ctx)
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	st := &g.guardrails
	if st.problem == "" {
		if time.Since(st.lateAt) < guardrailLateWindow {
			return &guardrailPolicyAlert{State: "unreadable", Enforced: "blocked", Message: guardrailsLate}
		}
		return nil
	}
	enforced := "previous_valid"
	if !st.loadedValid || guardrailReadsMustSucceed(store) {
		enforced = "blocked"
	}
	state := "unreadable"
	rev := int64(0)
	if st.problem == guardrailsUnusable {
		state = "unusable"
		rev = st.problemRev
	}
	return &guardrailPolicyAlert{
		State:    state,
		Revision: rev,
		Enforced: enforced,
		Message:  st.problem,
	}
}

func (g *Gateway) guardrailUnavailableError(ctx context.Context) error {
	if g == nil || g.Access == nil {
		return nil
	}
	store := g.configRepo()
	if store == nil {
		return nil
	}
	g.ensureGuardrailsLoaded(ctx)
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	if g.guardrails.loadedValid || g.guardrails.problem == "" {
		return nil
	}
	if g.guardrails.problem == guardrailsUnread {
		return errGuardrailPolicyUnread
	}
	return errGuardrailPolicyUnavailable
}

// savedGuardrails returns the stored policy, or an error while it is not known.
// The policy in memory can then be the default one, or an old one.
func (g *Gateway) savedGuardrails(ctx context.Context) (savedGuardrailPolicy, int64, error) {
	g.ensureGuardrailsLoaded(ctx)
	store := g.configRepo()
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	st := &g.guardrails
	if store != nil && (st.loadedStore != store || st.problem != "") {
		return savedGuardrailPolicy{}, 0, errLedgerUnavailable
	}
	return savedGuardrailPolicy{Policy: st.policy, TurnedOff: st.turnedOff}, st.revision, nil
}

// activateGuardrailsLocked puts a stored policy in force. PostgreSQL callers
// confirm out-of-order reads before activation and serialize local writes.
func (g *Gateway) activateGuardrailsLocked(store access.ConfigRepository, doc savedGuardrailPolicy, rev int64, raw ...string) error {
	st := &g.guardrails
	if store != nil && !guardrailReadsMustSucceed(store) && st.changedStore == store && rev < st.revision {
		st.markGuardrailsValid(store, st.revision)
		return nil
	}
	eg, err := NewEgressGuard(doc.Policy, st.seed[:])
	if err != nil {
		return err
	}
	rawText := ""
	if len(raw) != 0 {
		rawText = raw[0]
	}
	policy := eg.Policy()
	if rev == st.revision && st.changedStore == store && st.loadedValid &&
		st.guard != nil && reflect.DeepEqual(policy, st.policy) && maps.Equal(doc.TurnedOff, st.turnedOff) {
		st.markGuardrailsValid(store, rev)
		if rawText != "" {
			st.loadedRaw = rawText
		}
		return nil
	}
	st.nowValid(rev)
	st.policy, st.guard, st.revision, st.turnedOff = policy, eg, rev, doc.TurnedOff
	st.loadedRaw = rawText
	st.loadedStore, st.changedStore, st.loadedValid, st.problem, st.problemRev = store, store, true, "", 0
	st.generation++
	return nil
}

// GuardrailPolicy returns the active guardrail policy and its revision.
func (g *Gateway) GuardrailPolicy() (guardrails.Policy, int64) {
	if g == nil {
		return guardrails.DefaultPolicy(), 0
	}
	g.ensureGuardrailsLoaded(context.Background())
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	p := g.guardrails.policy
	p.OffKinds = slices.Clone(p.OffKinds)
	p.CustomPatterns = slices.Clone(p.CustomPatterns)
	return p, g.guardrails.revision
}

func (g *Gateway) guardrailKeyVersion() string {
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	return g.guardrails.keyVersion
}

// EgressGuard returns the active immutable EgressGuard instance, or nil when
// a store is configured and no valid policy could be loaded.
func (g *Gateway) EgressGuard() *EgressGuard {
	if g == nil {
		return nil
	}
	g.ensureGuardrailsLoaded(context.Background())
	store := g.configRepo()
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	if store != nil && !g.guardrails.loadedValid && g.guardrails.problem != "" {
		return nil
	}
	return g.guardrails.guard
}

// SetGuardrailPolicy validates and atomically activates policy on the gateway.
func (g *Gateway) SetGuardrailPolicy(policy guardrails.Policy) (int64, error) {
	_, rev, err := g.updateGuardrailPolicy(context.Background(), func(guardrails.Policy) (guardrails.Policy, error) { return policy, nil }, nil, false, g.defaultAuditActor())
	return rev, err
}

// RotateGuardrailSeed updates the sealing seed used for deterministic GUARD1b
// placeholder derivation, advancing the redaction key version for cache-break telemetry.
func (g *Gateway) RotateGuardrailSeed(seed []byte) error {
	if len(seed) < 16 || isAllZeroBytes(seed) {
		return guardrails.ErrInvalidGuardrailKey
	}
	var nextSeed [32]byte
	if len(seed) == 32 {
		copy(nextSeed[:], seed)
	} else {
		nextSeed = sha256.Sum256(seed)
	}
	g.guardrails.mu.Lock()
	defer g.guardrails.mu.Unlock()
	if nextSeed == g.guardrails.seed {
		return nil
	}
	eg, err := NewEgressGuard(g.guardrails.policy, nextSeed[:])
	if err != nil {
		return err
	}
	g.guardrails.seed = nextSeed
	g.guardrails.keyVersion = seedVersionFingerprint(nextSeed[:])
	g.guardrails.guard = eg
	g.guardrails.generation++
	return nil
}

// compareGuardrails names what differs between old and policy, and keeps who
// turned a kind off.
func compareGuardrails(old guardrailRemains, policy guardrails.Policy, actor string, now time.Time) (savedGuardrailPolicy, access.AuditChanges) {
	var changes access.AuditChanges
	policy.OffKinds = slices.Compact(slices.Sorted(slices.Values(policy.OffKinds)))
	policy.CustomPatterns = slices.Clone(policy.CustomPatterns)
	next := savedGuardrailPolicy{Policy: policy, TurnedOff: map[string]kindTurnedOff{}, KindsVersion: guardrails.CurrentKindsVersion}

	changes.Add("", "guardrail_action", old.was("action", string(old.Action)), string(next.Action))
	kindsBefore := old.Policy
	if next.Action == guardrails.ActionOff {
		kindsBefore.Action = next.Action // turning the guardrail off changes no kind
	}
	before := map[string]bool{}
	for _, r := range kindsBefore.Rules() {
		before[r.Category] = r.Selected
	}
	named := map[bool]bool{} // whether a kind of keys (false) or personal data (true) changed
	for _, r := range next.Rules() {
		was, known := before[r.Category]
		if !known {
			continue
		}
		if !old.knowsKinds(r.Personal) {
			was = true // whoever leaves it off now decides that
		} else if was != r.Selected {
			named[r.Personal] = true
			changes.Add(r.Category, guardrailKindField, yesNo(was), yesNo(r.Selected))
		}
		if r.Selected {
			continue
		}
		if was {
			next.TurnedOff[r.Category] = kindTurnedOff{By: actor, At: now}
		} else if by, ok := old.TurnedOff[r.Category]; ok {
			next.TurnedOff[r.Category] = by
		}
	}
	// The kinds say it better than the flag of their group.
	flag := func(personal bool, name string, was, is bool) {
		switch {
		case !old.knowsKinds(personal):
			changes.Add("", name, unknownValue, yesNo(is))
		case !named[personal]:
			changes.Add("", name, yesNo(was), yesNo(is))
		}
	}
	// While the guardrail is off this flag means nothing, see Policy.Rules.
	keys := func(p guardrails.Policy) bool { return p.EnableSecrets || p.Action == guardrails.ActionOff }
	flag(false, "enable_secrets", keys(kindsBefore), keys(next.Policy))
	flag(true, "enable_pii", old.EnablePII, next.EnablePII)
	changes.Add("", "exempt_private_channel", old.was("exempt_private_channel", yesNo(old.ExemptPrivateChannel)), yesNo(next.ExemptPrivateChannel))
	changes.Add("", "custom_patterns", old.was("custom_patterns", strconv.Itoa(old.patterns)), strconv.Itoa(len(next.CustomPatterns)))
	changes.Add("", "min_score", old.was("min_score", scoreText(old.MinScore)), scoreText(next.MinScore))
	return next, changes
}

// updateGuardrailPolicy applies change to the stored policy, not to the one in
// memory: another replica or request may have written since that was read. With
// replaceDamaged, a policy that is not valid gives way to a strict one with the
// change; a valid one is changed as always.
func (g *Gateway) updateGuardrailPolicy(ctx context.Context, change func(guardrails.Policy) (guardrails.Policy, error), expectedRev *int64, replaceDamaged bool, actor auditActorContext) (savedGuardrailPolicy, int64, error) {
	clock := g.router().attemptClock()
	now := clock().UTC()
	apply := func(base guardrails.Policy, old guardrailRemains) (savedGuardrailPolicy, access.AuditChanges, error) {
		policy, err := change(base)
		if err == nil && g.PublicDemo != nil {
			err = guardrails.ValidatePublicDemoPatterns(policy.CustomPatterns)
		}
		if err == nil {
			err = base.ValidateChange(policy)
		}
		if err != nil {
			return savedGuardrailPolicy{}, access.AuditChanges{}, err
		}
		next, changes := compareGuardrails(old, policy, actor.actor, now)
		return next, changes, nil
	}
	store := g.configRepo()
	if store == nil {
		g.guardrails.mu.Lock()
		defer g.guardrails.mu.Unlock()
		if expectedRev != nil && *expectedRev != g.guardrails.revision {
			return savedGuardrailPolicy{}, 0, access.ErrQuotaSettingsConflict
		}
		prev := savedGuardrailPolicy{Policy: g.guardrails.policy, TurnedOff: g.guardrails.turnedOff, KindsVersion: guardrails.CurrentKindsVersion}
		next, _, err := apply(prev.Policy, guardrailRemains{savedGuardrailPolicy: prev, patterns: len(prev.CustomPatterns)})
		if err != nil {
			return savedGuardrailPolicy{}, 0, err
		}
		rev := g.guardrails.revision + 1
		return next, rev, g.activateGuardrailsLocked(nil, next, rev, "")
	}

	st, postgres := &g.guardrails, guardrailReadsMustSucceed(store)
	var number uint64
	if postgres {
		// Keep local commits and activations in order across a revision reset
		// without blocking policy reads on an admin write.
		st.postgresWriteMu.Lock()
		defer st.postgresWriteMu.Unlock()
		st.mu.Lock()
		number = st.startGuardrailRead()
		st.mu.Unlock()
	}
	var next savedGuardrailPolicy
	rev, err := store.UpdateSetting(ctx, guardrailsSettingKind, guardrailsSettingTarget, func(curRev int64, decodePrev func(any) error) (int64, any, access.AuditEvent, error) {
		if expectedRev != nil && *expectedRev != curRev {
			return 0, nil, access.AuditEvent{}, access.ErrQuotaSettingsConflict
		}
		prev := savedGuardrailPolicy{Policy: guardrails.DefaultPolicy(), KindsVersion: guardrails.CurrentKindsVersion}
		if curRev > 0 {
			prev = savedGuardrailPolicy{} // a field that is not there is off
		}
		decodeErr := decodePrev(&prev)
		prev.dropUnknownKinds()
		prev.applyLegacyKinds()
		base, old := prev.Policy, guardrailRemains{savedGuardrailPolicy: prev, patterns: len(prev.CustomPatterns)}
		summary := "action: "
		if decodeErr != nil || prev.Validate() != nil {
			var raw json.RawMessage
			_ = decodePrev(&raw) // what is not JSON leaves nothing to read
			old = readGuardrailRemains(raw)
			switch {
			case replaceDamaged:
				base, summary = old.strict(), "repaired unusable guardrail policy; action: "
			case decodeErr != nil:
				return 0, nil, access.AuditEvent{}, decodeErr
			default:
				// It was never in force, so it is no reason to leave Tollarch keys unchecked.
				base.EnableSecrets = true
			}
		}
		var changes access.AuditChanges
		var err error
		if next, changes, err = apply(base, old); err != nil {
			return 0, nil, access.AuditEvent{}, err
		}
		return curRev, next, access.AuditEvent{
			Action:        guardrailsAuditAction,
			TargetKind:    guardrailsSettingKind,
			TargetID:      guardrailsSettingTarget,
			Actor:         actor.actor,
			AuthMethod:    actor.authMethod,
			RequestID:     actor.requestID,
			ChangedFields: changes.Fields(),
			Changes:       changes.List,
			Summary:       summary + old.was("action", string(old.Action)) + " -> " + string(next.Action),
			CreatedAt:     now,
		}, nil
	})
	if err != nil {
		return savedGuardrailPolicy{}, 0, err
	}
	rawBytes, _ := json.Marshal(next)
	st.mu.Lock()
	// A read that started after this write and has its result may have seen the
	// row before or after the commit. Only another read can tell.
	overtaken := number < st.recordedRead
	if postgres && (overtaken || st.changedStore == store && st.loadedValid && st.problem == "" && rev < st.revision) {
		st.mu.Unlock()
		_, _ = g.loadGuardrails(ctx, store)
		return next, rev, nil
	}
	if err = g.activateGuardrailsLocked(store, next, rev, string(rawBytes)); err == nil && postgres {
		st.recordedRead = number
	}
	st.mu.Unlock()
	return next, rev, err
}

func (g *Gateway) isPrivateDeployment(c candidate) bool {
	if c.deploymentID != "" {
		comp := g.DeploymentCompliance(c.deploymentID)
		if comp.RetentionPolicy == catalog.RetentionInHouse || comp.DataRegion == catalog.RegionInHouse {
			return true
		}
	}
	if c.m != nil {
		if strings.EqualFold(c.m.SupplyString("egress"), "intranet") {
			return true
		}
		if v, ok := c.m.Supply["private_channel"].(bool); ok && v {
			return true
		}
	}
	return false
}

func guardrailPrincipalScope(p *access.Principal) string {
	if p == nil {
		return "anonymous"
	}
	if p.Kind != "" && p.Kind != "human" {
		return p.Kind + ":" + p.User
	}
	return p.User
}

// guardrailExempt is recorded when the provider is internal and the policy skips those.
const guardrailExempt guardrails.Action = "exempt"

func (g *Gateway) modelAttemptGuard(ctx context.Context) (*EgressGuard, error) {
	if store := g.configRepo(); guardrailReadsMustSucceed(store) {
		return g.guardrailsForRequest(ctx, store)
	}
	if err := g.guardrailUnavailableError(ctx); err != nil {
		return nil, err
	}
	return g.EgressGuard(), nil
}

// checkCountTokensSecrets checks local estimates and preserves SQLite's entry
// check, including when it has no valid policy. Native attempts scan again
// using the same policy as their ordinary guardrail checks.
func (g *Gateway) checkCountTokensSecrets(ctx context.Context, asked string, body map[string]any) error {
	var scanner guardrails.Scanner
	if store := g.configRepo(); guardrailReadsMustSucceed(store) {
		guard, err := g.guardrailsForRequest(ctx, store)
		if err != nil {
			if ctx.Err() == nil {
				g.RecordGuardrailAction("unknown", "policy_unavailable")
			}
			return err
		}
		if guard == nil {
			return errGuardrailPolicyUnavailable
		}
		scanner = guard.Policy().SecretScanner()
	} else {
		scanner = g.secretScanner()
	}
	if hit := secretInRequest(scanner, asked, body); hit != nil {
		hit.requestWide = true
		return hit
	}
	return nil
}

// guardModelAttempt enforces GUARD1b on one model attempt.
func (g *Gateway) guardModelAttempt(ctx context.Context, p *access.Principal, q *modelRequest, c candidate) (*modelRequest, guardrails.RestoreMap, guardrails.RedactResult, error) {
	guard, err := g.modelAttemptGuard(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, guardrails.RedactResult{}, err
		}
		g.RecordGuardrailAction("unknown", "policy_unavailable")
		return nil, nil, guardrails.RedactResult{Blocked: true}, err
	}
	if hit := secretInText(q.asked); hit != nil {
		hit.requestWide = true
		g.RecordGuardrailAction("block", "blocked")
		return nil, nil, guardrails.RedactResult{}, hit
	}
	if guard == nil {
		return nil, nil, guardrails.RedactResult{Blocked: true}, errGuardrailPolicyUnavailable
	}
	pol := guard.Policy()
	if q.countTokens {
		if hit := secretInBody(pol.SecretScanner(), q.body); hit != nil {
			hit.requestWide = true
			g.RecordGuardrailAction("block", "blocked")
			return nil, nil, guardrails.RedactResult{}, hit
		}
	}
	isPrivate := g.isPrivateDeployment(c)
	if !pol.Checks() {
		return q, nil, guardrails.RedactResult{Action: guardrails.ActionOff}, nil
	}
	if isPrivate && pol.ExemptPrivateChannel {
		return q, nil, guardrails.RedactResult{Action: guardrailExempt}, nil
	}

	principalID := guardrailPrincipalScope(p)
	rest, links := model.TakeClipLinks(q.body)
	found := guard.checkClipLinks(principalID, links)
	if found.Blocked {
		g.RecordGuardrailAction(string(pol.Action), "blocked")
		return nil, nil, found, &egressSecret{category: firstRuleCategory(found.RuleCategories), requestWide: !pol.ExemptPrivateChannel}
	}
	out, restore, res, err := g.guardContent(principalID, guard, pol, isPrivate, q, c, rest, links)
	// A native count checks the same body on every route. Inference may
	// instead decode a different set of fields for each provider.
	if hit, ok := err.(*egressSecret); ok && (q.countTokens || q.bodyOnly) && !pol.ExemptPrivateChannel {
		hit.requestWide = true
	}
	if err == nil && found.RedactedCount > 0 {
		if res.RedactedCount == 0 {
			g.RecordGuardrailAction(string(pol.Action), "matched")
		}
		res = addFindings(res, found)
	}
	return out, restore, res, err
}

// guardContent checks everything but the links to clips. rest is the body with
// marks in their places.
func (g *Gateway) guardContent(
	principalID string,
	guard *EgressGuard,
	pol guardrails.Policy,
	isPrivate bool,
	q *modelRequest,
	c candidate,
	rest map[string]any,
	links model.ClipLinks,
) (*modelRequest, guardrails.RestoreMap, guardrails.RedactResult, error) {
	q.ensureDefaultIR()
	if q.ir != nil {
		// The candidate's own decoding is what gets sent; it can hold parameters
		// that the default decoding does not know.
		if ir, err := q.canonicalForCandidate(c); err == nil {
			return g.guardIRModelAttempt(principalID, guard, pol, isPrivate, q, c, ir)
		}
	}
	// From here on a step that fails refuses the request: sending the body it
	// could not check would leak what the policy promises to hide.
	refuse := func(res guardrails.RedactResult, maps ...*guardrails.RestoreMap) (*modelRequest, guardrails.RestoreMap, guardrails.RedactResult, *egressSecret) {
		for _, rm := range maps {
			ClearRestoreMap(rm)
		}
		g.RecordGuardrailAction(string(pol.Action), "blocked")
		res.Blocked = true
		return nil, nil, res, &egressSecret{category: firstRuleCategory(res.RuleCategories)}
	}
	if pol.Action == guardrails.ActionBlock {
		if pol.EnableSecrets {
			if hit := q.egressSecret(pol.SecretScanner()); hit != nil {
				g.RecordGuardrailAction(string(pol.Action), "blocked")
				return nil, nil, guardrails.RedactResult{Action: pol.Action, Blocked: true}, hit
			}
		}
		rawBody, err := marshalForGuardrail(rest)
		if err != nil {
			return refuse(guardrails.RedactResult{Action: pol.Action})
		}
		_, rm, res, blocked, gerr := guard.GuardOutboundJSON(principalID, rawBody, isPrivate)
		if gerr != nil || blocked {
			return refuse(res, &rm)
		}
		ClearRestoreMap(&rm)
		return q, nil, guardrails.RedactResult{Action: pol.Action, Unchecked: pol.Unchecked()}, nil
	}

	rawBody, err := marshalForGuardrail(rest)
	if err != nil {
		return refuse(guardrails.RedactResult{Action: pol.Action})
	}
	outBytes, rm, res, blocked, err := guard.GuardOutboundJSON(principalID, rawBody, isPrivate)
	if err != nil || blocked {
		return refuse(res, &rm)
	}

	qOut := q
	shouldReplace := pol.Action == guardrails.ActionRedactRestore || pol.Action == guardrails.ActionRedactOnly
	if shouldReplace && res.RedactedCount > 0 {
		redactedBody, derr := decodeGuardedBody(q.api, outBytes)
		if derr != nil || !links.PutBack(redactedBody) {
			return refuse(res, &rm)
		}
		qOut = q.withoutPrepared()
		qOut.body = redactedBody
		if !q.bodyOnly && !q.countTokens && qOut.check(c) != nil {
			return refuse(res, &rm)
		}
	}

	if c.m != nil && qOut.translates(modelAPI(c.m.Upstream.Protocol)) {
		proto := modelAPI(c.m.Upstream.Protocol)
		if tBody := qOut.translatedForCandidate(c); tBody != nil {
			tRaw, merr := marshalForGuardrail(tBody)
			if merr != nil {
				return refuse(res, &rm)
			}
			tOut, tRM, tRes, tBlocked, terr := guard.GuardOutboundJSON(principalID, tRaw, isPrivate)
			if terr != nil || tBlocked {
				return refuse(tRes, &rm, &tRM)
			}
			if tRes.RedactedCount > 0 {
				if shouldReplace && qOut.api == responsesAPI && proto == messagesAPI {
					// A split secret appeared only after joining.
					return refuse(tRes, &rm, &tRM)
				}
				res.RedactedCount += tRes.RedactedCount
				res.RuleCategories = mergeCategories(res.RuleCategories, tRes.RuleCategories)
				res.CategoryCounts = addCounts(res.CategoryCounts, tRes.CategoryCounts)
				if shouldReplace {
					tDecoded, derr := decodeGuardedBody(proto, tOut)
					if derr != nil {
						return refuse(res, &rm, &tRM)
					}
					if rm == nil && len(tRM) > 0 {
						rm = make(guardrails.RestoreMap, len(tRM))
					}
					for k, v := range tRM {
						rm[k] = v
					}
					ClearRestoreMap(&tRM)
					qOut = withReplacedTranslatedBody(qOut, q, c, tDecoded)
				}
			}
		}
	}

	if res.RedactedCount > 0 {
		outcome := "matched"
		if shouldReplace {
			outcome = "redacted"
		}
		g.RecordGuardrailAction(string(res.Action), outcome)
	}
	res.Unchecked = pol.Unchecked()
	return qOut, rm, res, nil
}

func marshalForGuardrail(v any) ([]byte, error) {
	if b, err := model.CanonicalMarshal(v); err == nil {
		return b, nil
	}
	return json.Marshal(v)
}

func firstRuleCategory(cats []string) string {
	if len(cats) > 0 {
		return cats[0]
	}
	return "CUSTOM"
}

func withReplacedTranslatedBody(qOut, qOrig *modelRequest, c candidate, tDecoded map[string]any) *modelRequest {
	if qOut == qOrig {
		cloned := *qOrig
		cloned.translated = make(map[modelAPI]map[string]any, len(qOrig.translated))
		for k, v := range qOrig.translated {
			cloned.translated[k] = v
		}
		if len(qOrig.translatedByCand) > 0 {
			cloned.translatedByCand = make(map[string]map[string]any, len(qOrig.translatedByCand))
			for k, v := range qOrig.translatedByCand {
				cloned.translatedByCand[k] = v
			}
		}
		cloned.plansByCand = maps.Clone(qOrig.plansByCand)
		qOut = &cloned
	}
	// The plan is what gets sent; the translated maps are only read before that.
	if plan := qOut.plansByCand[candidateTranslationKey(c)]; plan != nil {
		redacted := *plan
		redacted.Body = tDecoded
		qOut.plansByCand[candidateTranslationKey(c)] = &redacted
	}
	proto := modelAPI(c.m.Upstream.Protocol)
	if qOut.translated == nil {
		qOut.translated = map[modelAPI]map[string]any{}
	}
	qOut.translated[proto] = tDecoded
	if qOut.translatedByCand != nil {
		if _, exists := qOut.translatedByCand[candidateTranslationKey(c)]; exists {
			qOut.translatedByCand[candidateTranslationKey(c)] = tDecoded
		}
	}
	return qOut
}

func decodeGuardedBody(api modelAPI, raw []byte) (map[string]any, error) {
	if api == geminiAPI {
		return decodeStrictJSONObject(raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func addCounts(a, b map[string]int) map[string]int {
	if len(b) == 0 {
		return a
	}
	out := maps.Clone(b)
	for category, n := range a {
		out[category] += n
	}
	return out
}

func mergeCategories(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	combined := append(slices.Clone(a), b...)
	slices.Sort(combined)
	return slices.Compact(combined)
}

func (g *Gateway) refreshGuardrailsFromStore(ctx context.Context) {
	if g == nil {
		return
	}
	if store := g.configRepo(); store != nil {
		g.loadGuardrails(ctx, store)
	}
}

// withoutPrepared copies q without anything decoded or encoded from its body,
// so that the copy cannot send what was prepared before redaction.
func (q *modelRequest) withoutPrepared() *modelRequest {
	out := *q
	out.ir, out.irByCand, out.plansByCand = nil, nil, nil
	out.translated, out.translatedByCand = nil, nil
	out.supplierWarningsByCand, out.compatWarningsByCand = nil, nil
	return &out
}

// redactDeclaredParams covers the values of catalog-declared parameters, which
// the canonical request carries through without interpreting them.
func redactDeclaredParams(ir *model.CanonicalRequest, wc *catalog.WireConstraints, visit model.IRStringVisitor) (bool, error) {
	if wc == nil {
		return false, nil
	}
	const configPrefix = "generationConfig."
	config, _ := ir.Ext.SafeFields["raw_generation_config"].(map[string]any)
	done := map[string]bool{}
	for _, name := range slices.Concat(wc.AllowedParams, wc.VendorOnlyParams) {
		name = strings.TrimPrefix(name, configPrefix)
		if done[name] {
			continue
		}
		done[name] = true
		// One parameter can be stored in several places; count its matches once.
		var before, after any
		for _, fields := range []map[string]any{ir.Ext.SafeFields, ir.Ext.VendorFields, config} {
			for _, key := range []string{name, configPrefix + name} {
				v, ok := fields[key]
				if !ok {
					continue
				}
				if before == nil || !reflect.DeepEqual(before, v) {
					next, blocked, err := model.RedactJSONValue(v, visit)
					if blocked || err != nil {
						return blocked, err
					}
					before, after = v, next
				}
				fields[key] = after
			}
		}
	}
	return false, nil
}

func (g *Gateway) guardIRModelAttempt(
	principalID string,
	guard *EgressGuard,
	pol guardrails.Policy,
	isPrivate bool,
	q *modelRequest,
	c candidate,
	ir *model.CanonicalRequest,
) (*modelRequest, guardrails.RestoreMap, guardrails.RedactResult, error) {
	if pol.Action == guardrails.ActionBlock && pol.EnableSecrets {
		if hit := q.egressSecret(pol.SecretScanner()); hit != nil {
			g.RecordGuardrailAction(string(pol.Action), "blocked")
			return nil, nil, guardrails.RedactResult{Action: pol.Action, Blocked: true}, hit
		}
	}
	shouldReplace := pol.Action == guardrails.ActionRedactRestore || pol.Action == guardrails.ActionRedactOnly
	var mergedRM guardrails.RestoreMap
	mergedRes := guardrails.RedactResult{Action: pol.Action, Unchecked: pol.Unchecked()}

	visit := func(text string) (string, bool, bool, error) {
		outBytes, rm, res, blk, gerr := guard.GuardOutboundText(principalID, []byte(text), isPrivate)
		if gerr != nil || blk {
			ClearRestoreMap(&rm)
			mergedRes.RuleCategories = mergeCategories(mergedRes.RuleCategories, res.RuleCategories)
			mergedRes.CategoryCounts = addCounts(mergedRes.CategoryCounts, res.CategoryCounts)
			mergedRes.Blocked = true
			return "", false, true, gerr
		}
		if res.RedactedCount > 0 {
			mergedRes.RedactedCount += res.RedactedCount
			mergedRes.RuleCategories = mergeCategories(mergedRes.RuleCategories, res.RuleCategories)
			mergedRes.CategoryCounts = addCounts(mergedRes.CategoryCounts, res.CategoryCounts)
			if shouldReplace {
				if mergedRM == nil && len(rm) > 0 {
					mergedRM = make(guardrails.RestoreMap, len(rm))
				}
				for k, v := range rm {
					mergedRM[k] = v
				}
				ClearRestoreMap(&rm)
				return string(outBytes), true, false, nil
			}
		}
		ClearRestoreMap(&rm)
		return text, false, false, nil
	}
	nextIR, _, blocked, err := model.RedactIRStrings(ir, visit)
	if err == nil && !blocked && nextIR != nil {
		blocked, err = redactDeclaredParams(nextIR, resolveCandidateWireConstraints(q.g, c), visit)
	}
	if err != nil || blocked || (pol.Action == guardrails.ActionBlock && mergedRes.RedactedCount > 0) {
		ClearRestoreMap(&mergedRM)
		mergedRes.Blocked = true
		g.RecordGuardrailAction(string(pol.Action), "blocked")
		return nil, nil, mergedRes, &egressSecret{category: firstRuleCategory(mergedRes.RuleCategories)}
	}
	qOut := q
	if shouldReplace && mergedRes.RedactedCount > 0 && nextIR != nil {
		qOut = q.withoutPrepared()
		qOut.ir = nextIR
		// Without this entry a candidate with declared parameters would be
		// decoded again from the original body.
		qOut.irByCand = map[string]*model.CanonicalRequest{candidateTranslationKey(c): nextIR}
		if qOut.check(c) != nil {
			ClearRestoreMap(&mergedRM)
			g.RecordGuardrailAction(string(pol.Action), "blocked")
			mergedRes.Blocked = true
			return nil, nil, mergedRes, &egressSecret{category: firstRuleCategory(mergedRes.RuleCategories)}
		}
	}
	// 二次核验：防止跨相邻文本块拼接（如分段拼接后的完整密钥）在编码后才形成命中。
	if pol.EnableSecrets && (pol.Action == guardrails.ActionBlock || shouldReplace) {
		if tBody := qOut.translatedForCandidate(c); tBody != nil {
			rest, _ := model.TakeClipLinks(tBody) // guardModelAttempt has checked the links
			if splitHit := secretInJoinedTextBlocksOnly(pol.SecretScanner(), rest); splitHit != nil {
				ClearRestoreMap(&mergedRM)
				g.RecordGuardrailAction("block", "blocked")
				return nil, nil, mergedRes, splitHit
			}
		}
	}
	if mergedRes.RedactedCount > 0 {
		outcome := "matched"
		if shouldReplace {
			outcome = "redacted"
		}
		g.RecordGuardrailAction(string(mergedRes.Action), outcome)
	}
	return qOut, mergedRM, mergedRes, nil
}

// secretInJoinedTextBlocksOnly 仅检测单个字符串已被脱敏后，因跨块拼接或非正文元数据仍残留的明文密钥。
// 跳过超长无空白的纯 base64 媒体载荷，避免误伤二进制图像/音频/PDF 数据。
func secretInJoinedTextBlocksOnly(scanner guardrails.Scanner, v any) *egressSecret {
	switch node := v.(type) {
	case string:
		if len(node) > 512 && !strings.ContainsAny(node, " \t\r\n") && !strings.Contains(node, "PRIVATE KEY") {
			return nil
		}
		if strings.HasPrefix(node, "data:") || model.IsReasoningEnvelope(node) {
			return nil
		}
		return scanSecret(scanner, node)
	case map[string]any:
		for k, val := range node {
			if k == "data" || k == "encrypted_content" || k == "signature" || k == "thoughtSignature" || k == "file_data" {
				continue
			}
			if hit := secretInJoinedTextBlocksOnly(scanner, val); hit != nil {
				return hit
			}
		}
	case []any:
		for _, item := range node {
			if hit := secretInJoinedTextBlocksOnly(scanner, item); hit != nil {
				return hit
			}
		}
	case []map[string]any:
		for _, item := range node {
			if hit := secretInJoinedTextBlocksOnly(scanner, item); hit != nil {
				return hit
			}
		}
	}
	return nil
}
