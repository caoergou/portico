package access

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

const (
	keyUseFlushInterval  = 500 * time.Millisecond
	keyUseBatchTrigger   = 64
	keyUseMaxPending     = 4096
	keyUseMaxSkipRetries = 5
	keyUseMaxFlushPasses = 8
	keyUseCloseTimeout   = 5 * time.Second
)

type keyUsePending struct {
	keyID     string
	usedAt    time.Time
	hasClient bool
	clientAt  time.Time
	client    string
	ip        string
	ipSeenAt  time.Time
	ua        string
	uaAt      time.Time
	retries   int
}

type keyUseFlight struct {
	bg      bool
	entries map[string]keyUsePending
	done    chan struct{}
}

// keyUseBatcher coalesces successful API key telemetry updates in bounded memory
// and flushes them in batches off the request hot path.
//
// Lock ordering: Service.mu -> store.mu.
// keyUseBatcher.mu is a pure leaf mutex: it is never held across database I/O or
// while acquiring Service.mu or store.mu.
type keyUseBatcher struct {
	st            *store
	flushInterval time.Duration
	writeHook     func(ctx context.Context, batch []keyUsePending, skipLocked bool) (handled bool, skipped []string, err error)

	mu           sync.Mutex
	pending      map[string]keyUsePending
	flights      []*keyUseFlight
	activeSweeps map[uint64]time.Time
	nextSweepID  uint64
	retryAt      time.Time
	started      bool
	closed       bool
	drainingDone bool
	notify       chan struct{}
	stop         chan struct{}
	done         chan struct{}
}

func newKeyUseBatcher(st *store) *keyUseBatcher {
	return &keyUseBatcher{
		st:            st,
		flushInterval: keyUseFlushInterval,
		pending:       make(map[string]keyUsePending),
		notify:        make(chan struct{}, 1),
		stop:          make(chan struct{}),
		done:          make(chan struct{}),
	}
}

func mergeKeyUse(a, b keyUsePending) keyUsePending {
	out := keyUsePending{keyID: a.keyID}
	if out.keyID == "" {
		out.keyID = b.keyID
	}
	if b.usedAt.After(a.usedAt) {
		out.usedAt = b.usedAt
	} else {
		out.usedAt = a.usedAt
	}
	// Track clientAt, uaAt, and ipSeenAt independently so merging with a newer
	// recordClient=false, empty-UA, or no-IP call never promotes older metadata.
	switch {
	case a.hasClient && b.hasClient:
		out.hasClient = true
		if b.clientAt.Before(a.clientAt) {
			out.clientAt = a.clientAt
			out.client = a.client
		} else {
			out.clientAt = b.clientAt
			out.client = b.client
		}
	case b.hasClient:
		out.hasClient = true
		out.clientAt = b.clientAt
		out.client = b.client
	case a.hasClient:
		out.hasClient = true
		out.clientAt = a.clientAt
		out.client = a.client
	}
	switch {
	case b.ua != "" && !b.uaAt.Before(a.uaAt):
		out.ua = b.ua
		out.uaAt = b.uaAt
	case a.ua != "" && (b.ua == "" || a.uaAt.After(b.uaAt)):
		out.ua = a.ua
		out.uaAt = a.uaAt
	}
	switch {
	case b.ip != "" && !b.ipSeenAt.Before(a.ipSeenAt):
		out.ip = b.ip
		out.ipSeenAt = b.ipSeenAt
	case a.ip != "" && (b.ip == "" || a.ipSeenAt.After(b.ipSeenAt)):
		out.ip = a.ip
		out.ipSeenAt = a.ipSeenAt
	}
	return out
}

func (b *keyUseBatcher) scrubIPLocked(u *keyUsePending) {
	if u.ip == "" {
		return
	}
	for _, cutoff := range b.activeSweeps {
		if u.ipSeenAt.Before(cutoff) {
			u.ip = ""
			u.ipSeenAt = time.Time{}
			return
		}
	}
}

func (b *keyUseBatcher) signal() {
	select {
	case b.notify <- struct{}{}:
	default:
	}
}

func (b *keyUseBatcher) setFlushInterval(d time.Duration) {
	b.mu.Lock()
	b.flushInterval = d
	b.mu.Unlock()
}

func (b *keyUseBatcher) setWriteHook(fn func(ctx context.Context, batch []keyUsePending, skipLocked bool) (bool, []string, error)) {
	b.mu.Lock()
	b.writeHook = fn
	b.mu.Unlock()
}

func (b *keyUseBatcher) isClosed() bool {
	b.mu.Lock()
	closed := b.closed
	b.mu.Unlock()
	return closed
}

func (b *keyUseBatcher) record(in keyUsePending) {
	if in.keyID == "" {
		return
	}
	if in.usedAt.IsZero() {
		in.usedAt = time.Now().UTC()
	} else {
		in.usedAt = in.usedAt.UTC()
	}
	if in.hasClient {
		if in.clientAt.IsZero() {
			in.clientAt = in.usedAt
		} else {
			in.clientAt = in.clientAt.UTC()
		}
		if in.ua != "" {
			if in.uaAt.IsZero() {
				in.uaAt = in.clientAt
			} else {
				in.uaAt = in.uaAt.UTC()
			}
		} else {
			in.uaAt = time.Time{}
		}
		if in.ip != "" {
			if in.ipSeenAt.IsZero() {
				in.ipSeenAt = in.clientAt
			} else {
				in.ipSeenAt = in.ipSeenAt.UTC()
			}
		} else {
			in.ipSeenAt = time.Time{}
		}
	} else {
		in.clientAt = time.Time{}
		in.client = ""
		in.ua = ""
		in.uaAt = time.Time{}
		in.ip = ""
		in.ipSeenAt = time.Time{}
	}
	in.retries = 0

	var startWorker bool
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.scrubIPLocked(&in)
	if cur, ok := b.pending[in.keyID]; ok {
		merged := mergeKeyUse(cur, in)
		merged.retries = 0
		b.pending[in.keyID] = merged
	} else if len(b.pending) >= keyUseMaxPending {
		b.mu.Unlock()
		b.signal()
		return
	} else {
		b.pending[in.keyID] = in
	}
	n := len(b.pending)
	if !b.started {
		b.started = true
		startWorker = true
	}
	b.mu.Unlock()

	if startWorker {
		go b.run()
	}
	if n == 1 || n >= keyUseBatchTrigger {
		b.signal()
	}
}

func (b *keyUseBatcher) lookup(keyID string) (keyUsePending, bool) {
	if b == nil {
		return keyUsePending{}, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var (
		out   keyUsePending
		found bool
	)
	for _, f := range b.flights {
		if e, ok := f.entries[keyID]; ok {
			if !found {
				out = e
				found = true
			} else {
				out = mergeKeyUse(out, e)
			}
		}
	}
	if e, ok := b.pending[keyID]; ok {
		if !found {
			out = e
			found = true
		} else {
			out = mergeKeyUse(out, e)
		}
	}
	if !found {
		return keyUsePending{}, false
	}
	b.scrubIPLocked(&out)
	return out, true
}

func (b *keyUseBatcher) applyToStoredKey(k *StoredKey) {
	if b == nil || k == nil {
		return
	}
	u, ok := b.lookup(k.ID)
	if !ok {
		return
	}
	origLastUse := k.LastUse
	if !u.usedAt.Before(origLastUse) {
		k.LastUse = u.usedAt
	}
	if u.hasClient && !u.clientAt.Before(origLastUse) {
		k.LastClient = u.client
	}
	if u.hasClient && u.ua != "" && !u.uaAt.Before(origLastUse) {
		k.LastUsedUA = u.ua
	}
	if u.hasClient && u.ip != "" && !u.ipSeenAt.Before(origLastUse) {
		k.LastUsedIP = u.ip
	}
}

func (b *keyUseBatcher) applyToAdminMemberKey(k *AdminMemberKey) {
	if b == nil || k == nil {
		return
	}
	u, ok := b.lookup(k.ID)
	if !ok {
		return
	}
	var origLastUse time.Time
	if k.LastUsedAt != nil {
		origLastUse = *k.LastUsedAt
	}
	if origLastUse.IsZero() || !u.usedAt.Before(origLastUse) {
		lu := u.usedAt
		k.LastUsedAt = &lu
	}
	if u.hasClient && (origLastUse.IsZero() || !u.clientAt.Before(origLastUse)) {
		k.LastClient = u.client
	}
	if u.hasClient && u.ip != "" && (origLastUse.IsZero() || !u.ipSeenAt.Before(origLastUse)) {
		k.LastUsedIP = u.ip
	}
}

func (b *keyUseBatcher) applyToCLIComputer(c *CLIComputer) {
	if b == nil || c == nil {
		return
	}
	u, ok := b.lookup(c.KeyID)
	if !ok {
		return
	}
	var origLastUse time.Time
	if c.LastUsedAt != nil {
		origLastUse = *c.LastUsedAt
	}
	if c.LastUsedAt == nil || !u.usedAt.Before(origLastUse) {
		lu := u.usedAt
		c.LastUsedAt = &lu
	}
	if u.hasClient && u.ip != "" && (origLastUse.IsZero() || !u.ipSeenAt.Before(origLastUse)) {
		c.Address = u.ip
	}
}

// beginForgetIPs registers a temporary retention cutoff for the duration of a
// ForgetKeyIPs sweep and scrubs pending IPs older than before. Removing the
// cutoff on endForgetIPs guarantees future-dated test cutoffs or clock skew
// never permanently suppress subsequent requests' IP recording.
func (b *keyUseBatcher) beginForgetIPs(before time.Time) uint64 {
	cutoff := before.UTC()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextSweepID++
	id := b.nextSweepID
	if b.activeSweeps == nil {
		b.activeSweeps = make(map[uint64]time.Time)
	}
	b.activeSweeps[id] = cutoff
	for keyID, u := range b.pending {
		b.scrubIPLocked(&u)
		b.pending[keyID] = u
	}
	return id
}

func (b *keyUseBatcher) endForgetIPs(id uint64) {
	b.mu.Lock()
	delete(b.activeSweeps, id)
	b.mu.Unlock()
}

func (b *keyUseBatcher) interval() time.Duration {
	b.mu.Lock()
	d := b.flushInterval
	b.mu.Unlock()
	if d > 0 {
		return d
	}
	return keyUseFlushInterval
}

func (b *keyUseBatcher) pendingState() (n int, retryWait time.Duration) {
	b.mu.Lock()
	n = len(b.pending)
	if !b.retryAt.IsZero() {
		retryWait = time.Until(b.retryAt)
	}
	b.mu.Unlock()
	return n, retryWait
}

func (b *keyUseBatcher) hasPending() bool {
	b.mu.Lock()
	n := len(b.pending)
	b.mu.Unlock()
	return n > 0
}

func (b *keyUseBatcher) pendingLen() int {
	b.mu.Lock()
	n := len(b.pending)
	b.mu.Unlock()
	return n
}

func (b *keyUseBatcher) run() {
	defer close(b.done)
	var (
		timer  *time.Timer
		timerC <-chan time.Time
	)
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer = nil
			timerC = nil
		}
	}
	armTimer := func(d time.Duration) {
		stopTimer()
		if d <= 0 {
			d = b.interval()
		}
		timer = time.NewTimer(d)
		timerC = timer.C
	}
	defer stopTimer()

	shutdownDrain := func() {
		stopTimer()
		ctx, cancel := context.WithTimeout(context.Background(), keyUseCloseTimeout)
		defer cancel()
		for {
			b.mu.Lock()
			var wait []*keyUseFlight
			for _, f := range b.flights {
				if !f.bg {
					wait = append(wait, f)
				}
			}
			pendingCount := len(b.pending)
			if len(wait) == 0 && pendingCount == 0 {
				// Transition atomically while no non-bg flight can requeue into pending.
				b.drainingDone = true
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()

			if len(wait) > 0 {
				for _, f := range wait {
					select {
					case <-f.done:
					case <-ctx.Done():
						b.mu.Lock()
						b.drainingDone = true
						b.mu.Unlock()
						return
					}
				}
				continue
			}
			if err := b.drainBackground(ctx, false); err != nil || ctx.Err() != nil {
				b.mu.Lock()
				b.drainingDone = true
				b.mu.Unlock()
				return
			}
		}
	}

	for {
		// Prioritize shutdown so Close() drains with blocking mode and timeout
		// instead of randomly picking a ready notify/timer case.
		if b.isClosed() {
			shutdownDrain()
			return
		}
		select {
		case <-b.stop:
			shutdownDrain()
			return
		case <-b.notify:
			if b.isClosed() {
				shutdownDrain()
				return
			}
			n, retryWait := b.pendingState()
			if n == 0 {
				stopTimer()
				continue
			}
			if n >= keyUseBatchTrigger && retryWait <= 0 {
				stopTimer()
				_ = b.drainBackground(context.Background(), true)
				if b.isClosed() {
					shutdownDrain()
					return
				}
				if b.hasPending() {
					armTimer(b.interval())
				}
				continue
			}
			if timer == nil {
				if retryWait > 0 {
					armTimer(retryWait)
				} else {
					armTimer(b.interval())
				}
			}
		case <-timerC:
			timer = nil
			timerC = nil
			if b.isClosed() {
				shutdownDrain()
				return
			}
			_ = b.drainBackground(context.Background(), true)
			if b.isClosed() {
				shutdownDrain()
				return
			}
			if b.hasPending() {
				armTimer(b.interval())
			}
		}
	}
}

func (b *keyUseBatcher) removeFlight(f *keyUseFlight) {
	b.mu.Lock()
	for i, cur := range b.flights {
		if cur == f {
			b.flights = append(b.flights[:i], b.flights[i+1:]...)
			break
		}
	}
	b.mu.Unlock()
	close(f.done)
}

func (b *keyUseBatcher) requeue(entries map[string]keyUsePending, keys []string, dropAtLimit, notify bool) {
	if len(keys) == 0 {
		return
	}
	requeued := false
	b.mu.Lock()
	// Check drainingDone rather than closed so SKIP LOCKED / transient failures
	// from an in-flight background batch are requeued for shutdownDrain().
	if b.drainingDone {
		b.mu.Unlock()
		return
	}
	for _, id := range keys {
		older, ok := entries[id]
		if !ok {
			continue
		}
		if dropAtLimit {
			older.retries++
			if !b.closed && older.retries > keyUseMaxSkipRetries {
				continue
			}
		}
		b.scrubIPLocked(&older)
		if cur, exists := b.pending[id]; exists {
			merged := mergeKeyUse(older, cur)
			// Preserve fresh entry's reset retry counter when a newer use arrived mid-flush.
			merged.retries = cur.retries
			b.pending[id] = merged
			requeued = true
			continue
		}
		if len(b.pending) >= keyUseMaxPending {
			continue
		}
		b.pending[id] = older
		requeued = true
	}
	b.mu.Unlock()
	if requeued && notify {
		b.signal()
	}
}

func (b *keyUseBatcher) drainBackground(ctx context.Context, skipLocked bool) error {
	b.mu.Lock()
	if len(b.pending) == 0 {
		b.retryAt = time.Time{}
		b.mu.Unlock()
		return nil
	}
	entries := b.pending
	b.pending = make(map[string]keyUsePending)
	b.retryAt = time.Time{}
	f := &keyUseFlight{
		bg:      true,
		entries: entries,
		done:    make(chan struct{}),
	}
	b.flights = append(b.flights, f)
	interval := b.flushInterval
	if interval <= 0 {
		interval = keyUseFlushInterval
	}
	b.mu.Unlock()
	defer b.removeFlight(f)

	batch := sortedKeyUseSlice(entries)
	skipped, err := b.writeBatch(ctx, batch, skipLocked)
	if err != nil {
		b.mu.Lock()
		b.retryAt = time.Now().Add(interval)
		b.mu.Unlock()
		b.requeue(entries, slices.Collect(maps.Keys(entries)), true, false)
		return err
	}
	if len(skipped) > 0 {
		b.mu.Lock()
		b.retryAt = time.Now().Add(interval)
		b.mu.Unlock()
		b.requeue(entries, skipped, true, false)
	}
	return nil
}

func (b *keyUseBatcher) flush(ctx context.Context, waitAll bool) error {
	if b == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	for pass := 0; pass < keyUseMaxFlushPasses; pass++ {
		b.mu.Lock()
		if b.closed {
			var wait []<-chan struct{}
			if b.started {
				wait = append(wait, b.done)
			}
			for _, f := range b.flights {
				wait = append(wait, f.done)
			}
			b.mu.Unlock()
			for _, ch := range wait {
				select {
				case <-ch:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
		var wait []*keyUseFlight
		var myFlight *keyUseFlight
		var waitedOther bool
		for _, f := range b.flights {
			if f.bg || waitAll {
				wait = append(wait, f)
				waitedOther = true
			}
		}
		if len(b.pending) > 0 {
			entries := b.pending
			b.pending = make(map[string]keyUsePending)
			if !waitAll {
				for _, f := range b.flights {
					if f.bg {
						continue
					}
					for id := range entries {
						if _, overlap := f.entries[id]; overlap {
							wait = append(wait, f)
							break
						}
					}
				}
			}
			myFlight = &keyUseFlight{
				bg:      false,
				entries: entries,
				done:    make(chan struct{}),
			}
			b.flights = append(b.flights, myFlight)
		}
		b.mu.Unlock()

		for _, f := range wait {
			select {
			case <-f.done:
			case <-ctx.Done():
				if myFlight != nil {
					b.requeue(myFlight.entries, slices.Collect(maps.Keys(myFlight.entries)), false, true)
					b.removeFlight(myFlight)
				}
				return ctx.Err()
			}
		}

		if myFlight != nil {
			batch := sortedKeyUseSlice(myFlight.entries)
			_, err := b.writeBatch(ctx, batch, false)
			if err != nil {
				b.requeue(myFlight.entries, slices.Collect(maps.Keys(myFlight.entries)), false, true)
				b.removeFlight(myFlight)
				return err
			}
			b.removeFlight(myFlight)
		}

		if !waitedOther {
			return nil
		}
		b.mu.Lock()
		more := len(b.pending) > 0
		for _, f := range b.flights {
			if f.bg || waitAll {
				more = true
				break
			}
		}
		b.mu.Unlock()
		if !more {
			return nil
		}
	}
	return errors.New("key telemetry flush did not quiesce before pass limit")
}

func (b *keyUseBatcher) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	started := b.started
	stop := b.stop
	done := b.done
	flights := slices.Clone(b.flights)
	b.mu.Unlock()

	deadline := time.NewTimer(keyUseCloseTimeout)
	defer deadline.Stop()

	if started {
		close(stop)
		select {
		case <-done:
		case <-deadline.C:
			slog.Warn("key telemetry batcher did not finish draining before shutdown timeout")
			return
		}
	}
	for _, f := range flights {
		select {
		case <-f.done:
		case <-deadline.C:
			slog.Warn("key telemetry flush still running at shutdown timeout")
			return
		}
	}
	// Re-check flights once after shutdown completes in case any flight overlapped snapshot.
	b.mu.Lock()
	remaining := slices.Clone(b.flights)
	b.mu.Unlock()
	for _, f := range remaining {
		select {
		case <-f.done:
		case <-deadline.C:
			slog.Warn("key telemetry flush still running at shutdown timeout")
			return
		}
	}
}

func sortedKeyUseSlice(entries map[string]keyUsePending) []keyUsePending {
	out := make([]keyUsePending, 0, len(entries))
	for _, e := range entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].keyID < out[j].keyID })
	return out
}

func (b *keyUseBatcher) writeBatch(ctx context.Context, batch []keyUsePending, skipLocked bool) ([]string, error) {
	if len(batch) == 0 || b.st == nil {
		return nil, nil
	}
	b.mu.Lock()
	hook := b.writeHook
	b.mu.Unlock()
	if hook != nil {
		if handled, skipped, err := hook(ctx, batch, skipLocked); handled {
			return skipped, err
		}
	}
	if b.st.sql == nil {
		return nil, nil
	}
	if b.st.sql.Dialect() == db.DialectPostgres {
		return b.writePostgres(ctx, batch, skipLocked)
	}
	return nil, b.writeSQLite(ctx, batch)
}

func (b *keyUseBatcher) writeSQLite(ctx context.Context, batch []keyUsePending) error {
	b.st.mu.Lock()
	defer b.st.mu.Unlock()
	if b.st.sql == nil {
		return nil
	}

	return b.st.sql.WithUnorderedTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		for _, u := range batch {
			var prevUsedRaw, prevIPSeenRaw sql.NullString
			err := tx.QueryRowContext(ctx, b.st.sql.rebind(`
				SELECT k.last_used_at, t.seen_at
				FROM api_keys k
				LEFT JOIN api_key_ip_times t ON t.key_id = k.id
				WHERE k.id = ? AND k.revoked_at IS NULL
				  AND NOT EXISTS (SELECT 1 FROM principals p WHERE p.id = k.user_id AND p.disabled_at IS NOT NULL)
			`), u.keyID).Scan(&prevUsedRaw, &prevIPSeenRaw)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}

			usedAt := formatTimeRFC3339Nano(u.usedAt)
			wonUsed := !prevUsedRaw.Valid || len(prevUsedRaw.String) != 30 || usedAt >= prevUsedRaw.String
			wonClient := false
			wonUA := false
			wonIP := false
			var clientAt, uaAt, ipSeenAt string
			if u.hasClient {
				clientAt = formatTimeRFC3339Nano(u.clientAt)
				wonClient = !prevUsedRaw.Valid || len(prevUsedRaw.String) != 30 || clientAt >= prevUsedRaw.String
				if u.ua != "" && !u.uaAt.IsZero() {
					uaAt = formatTimeRFC3339Nano(u.uaAt)
					wonUA = !prevUsedRaw.Valid || len(prevUsedRaw.String) != 30 || uaAt >= prevUsedRaw.String
				}
				if u.ip != "" && !u.ipSeenAt.IsZero() {
					ipSeenAt = formatTimeRFC3339Nano(u.ipSeenAt)
					wonIP = !prevIPSeenRaw.Valid || len(prevIPSeenRaw.String) != 30 || ipSeenAt >= prevIPSeenRaw.String
				}
			}

			if wonUsed || wonUA || wonIP {
				var setUsed, setIP, setUA any
				if wonUsed {
					setUsed = usedAt
				}
				if wonIP {
					setIP = u.ip
				}
				if wonUA {
					setUA = u.ua
				}
				if _, err := tx.ExecContext(ctx, b.st.sql.rebind(`
					UPDATE api_keys
					SET last_used_at = COALESCE(?, last_used_at),
					    last_used_ip = COALESCE(?, last_used_ip),
					    last_used_ua = COALESCE(?, last_used_ua)
					WHERE id = ?
				`), setUsed, setIP, setUA, u.keyID); err != nil {
					return err
				}
			}
			if wonIP {
				if _, err := tx.ExecContext(ctx, b.st.sql.rebind(`
					INSERT INTO api_key_ip_times(key_id, seen_at) VALUES (?, ?)
					ON CONFLICT(key_id) DO UPDATE SET seen_at = excluded.seen_at
				`), u.keyID, ipSeenAt); err != nil {
					return err
				}
			}
			if wonClient {
				if _, err := tx.ExecContext(ctx, b.st.sql.rebind(`
					INSERT INTO api_key_clients(key_id, last_client) VALUES (?, ?)
					ON CONFLICT(key_id) DO UPDATE SET last_client = excluded.last_client
				`), u.keyID, u.client); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (b *keyUseBatcher) writePostgres(ctx context.Context, batch []keyUsePending, skipLocked bool) ([]string, error) {
	n := len(batch)
	keyIDs := make([]string, n)
	usedAts := make([]string, n)
	hasClients := make([]bool, n)
	clientAts := make([]string, n)
	ips := make([]string, n)
	ipSeenAts := make([]string, n)
	uas := make([]string, n)
	uaAts := make([]string, n)
	clients := make([]string, n)
	for i, u := range batch {
		keyIDs[i] = u.keyID
		usedAts[i] = formatTimeRFC3339Nano(u.usedAt)
		hasClients[i] = u.hasClient
		if u.hasClient {
			clientAts[i] = formatTimeRFC3339Nano(u.clientAt)
			clients[i] = u.client
			if u.ua != "" && !u.uaAt.IsZero() {
				uas[i] = u.ua
				uaAts[i] = formatTimeRFC3339Nano(u.uaAt)
			}
			if u.ip != "" && !u.ipSeenAt.IsZero() {
				ips[i] = u.ip
				ipSeenAts[i] = formatTimeRFC3339Nano(u.ipSeenAt)
			}
		}
	}

	lockClause := "FOR UPDATE OF k"
	if skipLocked {
		lockClause = "FOR UPDATE OF k SKIP LOCKED"
	}
	// DAG: input -> locked -> upd_ip -> upd_keys -> upd_client.
	// upd_ip relies on ON CONFLICT DO UPDATE ... WHERE so IP retention age is always
	// serialized against the latest committed api_key_ip_times row across replicas.
	query := `
WITH input AS (
	SELECT *
	FROM unnest($1::text[], $2::text[], $3::boolean[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::text[])
		AS t(key_id, used_at, has_client, client_at, ip, ip_seen_at, ua, ua_at, client)
),
locked AS (
	SELECT k.id,
	       k.last_used_at AS prev_used_at,
	       (k.revoked_at IS NULL AND NOT EXISTS (
	           SELECT 1 FROM principals p WHERE p.id = k.user_id AND p.disabled_at IS NOT NULL
	       )) AS eligible,
	       i.used_at,
	       i.has_client,
	       i.client_at,
	       i.ip,
	       i.ip_seen_at,
	       i.ua,
	       i.ua_at,
	       i.client
	FROM api_keys k
	JOIN input i ON i.key_id = k.id
	ORDER BY k.id
	` + lockClause + `
),
upd_ip AS (
	INSERT INTO api_key_ip_times(key_id, seen_at)
	SELECT l.id, l.ip_seen_at
	FROM locked l
	WHERE l.eligible AND l.has_client AND l.ip <> '' AND l.ip_seen_at <> ''
	ON CONFLICT(key_id) DO UPDATE SET seen_at = excluded.seen_at
	WHERE length(api_key_ip_times.seen_at) <> 30 OR excluded.seen_at >= api_key_ip_times.seen_at
	RETURNING key_id
),
upd_keys AS (
	UPDATE api_keys k
	SET last_used_at = CASE
	        WHEN l.prev_used_at IS NULL OR length(l.prev_used_at) <> 30 OR l.used_at >= l.prev_used_at THEN l.used_at
	        ELSE k.last_used_at
	    END,
	    last_used_ip = CASE
	        WHEN ui.key_id IS NOT NULL THEN l.ip
	        ELSE k.last_used_ip
	    END,
	    last_used_ua = CASE
	        WHEN l.has_client AND l.ua <> '' AND l.ua_at <> '' AND (l.prev_used_at IS NULL OR length(l.prev_used_at) <> 30 OR l.ua_at >= l.prev_used_at)
	            THEN l.ua
	        ELSE k.last_used_ua
	    END
	FROM locked l
	LEFT JOIN upd_ip ui ON ui.key_id = l.id
	WHERE k.id = l.id AND l.eligible
	  AND (
	      l.prev_used_at IS NULL OR length(l.prev_used_at) <> 30 OR l.used_at >= l.prev_used_at
	      OR ui.key_id IS NOT NULL
	      OR (l.has_client AND l.ua <> '' AND l.ua_at <> '' AND (l.prev_used_at IS NULL OR length(l.prev_used_at) <> 30 OR l.ua_at >= l.prev_used_at))
	      OR (l.has_client AND (l.prev_used_at IS NULL OR length(l.prev_used_at) <> 30 OR l.client_at >= l.prev_used_at))
	  )
	RETURNING k.id,
	          (l.has_client AND (l.prev_used_at IS NULL OR length(l.prev_used_at) <> 30 OR l.client_at >= l.prev_used_at)) AS won_client
),
upd_client AS (
	INSERT INTO api_key_clients(key_id, last_client)
	SELECT l.id, l.client
	FROM locked l
	JOIN upd_keys u ON u.id = l.id
	WHERE u.won_client
	ON CONFLICT(key_id) DO UPDATE SET last_client = excluded.last_client
	RETURNING key_id
)
SELECT i.key_id,
       (l.id IS NOT NULL) AS locked_ok,
       EXISTS (SELECT 1 FROM api_keys k WHERE k.id = i.key_id) AS row_exists
FROM input i
LEFT JOIN locked l ON l.id = i.key_id`

	var skipped []string
	err := b.st.sql.WithUnorderedTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, query, keyIDs, usedAts, hasClients, clientAts, ips, ipSeenAts, uas, uaAts, clients)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var lockedOK, rowExists bool
			if err := rows.Scan(&id, &lockedOK, &rowExists); err != nil {
				return err
			}
			if skipLocked && rowExists && !lockedOK {
				skipped = append(skipped, id)
			}
		}
		return rows.Err()
	})
	return skipped, err
}
