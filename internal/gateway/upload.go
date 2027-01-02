package gateway

import (
	"context"
	"errors"
	"io"
	"math/bits"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
)

// The client did not deliver the whole request body, so no model was called.
var (
	errUploadTimeout = errors.New("the request body did not arrive in time")
	errUploadStopped = errors.New("the client stopped sending the request body")
)

// Progress-based upload timeout defaults alongside config.DefaultUploadMinBytesPerSec
// and config.DefaultUploadMaxDuration.
const (
	DefaultUploadGrace          = 15 * time.Second
	DefaultUploadMaxCredit      = 30 * time.Second
	publicDemoUploadMaxDuration = 15 * time.Second
)

type uploadProgressPolicy struct {
	minBytesPerSec int
	maxDuration    time.Duration
	grace          time.Duration
	maxCredit      time.Duration
}

func (g *Gateway) uploadPolicy(r *http.Request) uploadProgressPolicy {
	minRate := config.DefaultUploadMinBytesPerSec
	maxDur := config.DefaultUploadMaxDuration
	grace := DefaultUploadGrace
	maxCredit := DefaultUploadMaxCredit
	explicit := false
	if g != nil && g.Cfg != nil {
		minRate = g.Cfg.UploadMinBytesPerSec()
		maxDur = g.Cfg.UploadMaxDuration()
		explicit = g.Cfg.HasExplicitUploadPolicy()
	}
	if g != nil && g.PublicDemo != nil && maxDur > publicDemoUploadMaxDuration {
		maxDur = publicDemoUploadMaxDuration
	}
	if !explicit {
		if srv, _ := r.Context().Value(http.ServerContextKey).(*http.Server); srv != nil && srv.ReadTimeout > 0 && srv.ReadTimeout < grace {
			grace = srv.ReadTimeout
			maxCredit = srv.ReadTimeout
			maxDur = srv.ReadTimeout
		}
	}
	if grace > maxDur {
		grace = maxDur
	}
	if maxCredit > maxDur {
		maxCredit = maxDur
	}
	return uploadProgressPolicy{
		minBytesPerSec: minRate,
		maxDuration:    maxDur,
		grace:          grace,
		maxCredit:      maxCredit,
	}
}

type measuredBody struct {
	io.ReadCloser
	meter *meter.UploadMeter
}

func (b measuredBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.meter.Add(n, time.Now())
	}
	if err != nil && err != io.EOF {
		b.meter.Fail(err, time.Now())
	}
	return n, err
}

// progressBody measures upload bytes/timing while sliding the underlying read
// deadline forward only as bytes arrive at or above policy.minBytesPerSec.
// Its mutex protects metadata only and is never held across Read, Close, or setDeadline.
type progressBody struct {
	io.ReadCloser
	meter       *meter.UploadMeter
	setDeadline func(time.Time) error
	policy      uploadProgressPolicy
	updateStep  time.Duration
	now         func() time.Time

	mu           sync.Mutex
	hardDeadline time.Time
	deadline     time.Time
	applied      time.Time
	creditRem    int64
	unsupported  bool
	done         bool
	doneErr      error
	closed       bool
}

func newProgressBody(rc io.ReadCloser, m *meter.UploadMeter, setDeadline func(time.Time) error, policy uploadProgressPolicy, now func() time.Time) *progressBody {
	if now == nil {
		now = time.Now
	}
	start := now()
	step := min(time.Second, policy.grace/4)
	if step < time.Millisecond {
		step = time.Millisecond
	}
	hard := start.Add(policy.maxDuration)
	deadline := start.Add(policy.grace)
	if deadline.After(hard) {
		deadline = hard
	}
	return &progressBody{
		ReadCloser:   rc,
		meter:        m,
		setDeadline:  setDeadline,
		policy:       policy,
		updateStep:   step,
		now:          now,
		hardDeadline: hard,
		deadline:     deadline,
	}
}

func (b *progressBody) advanceLocked(n int, now time.Time) {
	if now.After(b.deadline) {
		return
	}
	rate := uint64(b.policy.minBytesPerSec)
	hi, lo := bits.Mul64(uint64(n), uint64(time.Second))
	lo, carry := bits.Add64(lo, uint64(b.creditRem), 0)
	hi += carry
	var creditNS uint64
	if hi >= rate {
		creditNS = uint64(b.policy.maxCredit)
		b.creditRem = 0
	} else {
		q, rem := bits.Div64(hi, lo, rate)
		creditNS = q
		b.creditRem = int64(rem)
	}
	if maxCredit := uint64(b.policy.maxCredit); creditNS > maxCredit {
		creditNS = maxCredit
	}
	next := b.deadline.Add(time.Duration(creditNS))
	if capAt := now.Add(b.policy.maxCredit); next.After(capAt) {
		next = capAt
	}
	if next.After(b.hardDeadline) {
		next = b.hardDeadline
	}
	b.deadline = next
}

func (b *progressBody) closeUnderlyingOnce() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	b.mu.Unlock()
	return b.ReadCloser.Close()
}

func (b *progressBody) failTimeout(now time.Time) error {
	b.mu.Lock()
	b.done = true
	b.doneErr = os.ErrDeadlineExceeded
	b.mu.Unlock()
	_ = b.closeUnderlyingOnce()
	b.meter.Fail(os.ErrDeadlineExceeded, now)
	return os.ErrDeadlineExceeded
}

func (b *progressBody) Read(p []byte) (int, error) {
	now := b.now()
	var target time.Time
	var needApply bool

	b.mu.Lock()
	if b.done {
		err := b.doneErr
		b.mu.Unlock()
		return 0, err
	}
	if !now.Before(b.deadline) {
		b.mu.Unlock()
		return 0, b.failTimeout(now)
	}
	if b.setDeadline != nil && !b.unsupported {
		needApply = b.applied.IsZero() || (!b.deadline.Equal(b.applied) && (b.deadline.Before(b.applied) || b.deadline.Sub(b.applied) >= b.updateStep || b.applied.Sub(now) <= b.updateStep))
		if needApply {
			target = b.deadline
		}
	}
	b.mu.Unlock()

	if needApply {
		err := b.setDeadline(target)
		b.mu.Lock()
		if errors.Is(err, http.ErrNotSupported) {
			b.unsupported = true
		} else if err == nil && !b.done {
			b.applied = target
		}
		b.mu.Unlock()
	}

	n, err := b.ReadCloser.Read(p)
	now = b.now()
	if n > 0 {
		b.meter.Add(n, now)
	}
	if err == io.EOF {
		if now.After(b.hardDeadline) {
			return n, b.failTimeout(now)
		}
		b.mu.Lock()
		b.done = true
		b.doneErr = io.EOF
		b.mu.Unlock()
		// Never touch SetReadDeadline after EOF so HTTP/1.1 startBackgroundRead stays intact.
		return n, io.EOF
	}
	if err != nil {
		b.mu.Lock()
		b.done = true
		b.doneErr = err
		b.mu.Unlock()
		b.meter.Fail(err, now)
		return n, err
	}
	if n > 0 {
		b.mu.Lock()
		b.advanceLocked(n, now)
		expired := now.After(b.deadline)
		b.mu.Unlock()
		if expired {
			return n, b.failTimeout(now)
		}
	}
	return n, nil
}

func (b *progressBody) Close() error {
	b.mu.Lock()
	if !b.done {
		b.done = true
		b.doneErr = http.ErrBodyReadAfterClose
	}
	b.mu.Unlock()
	return b.closeUnderlyingOnce()
}

// callsOut reports a path that can call a provider: the API, the trials in the
// console and an administrator's test.
func callsOut(path string) bool {
	return isModelPath(path) || strings.HasPrefix(path, "/portal/api/try") ||
		strings.HasPrefix(path, "/admin/api/channels/") && strings.HasSuffix(path, "/probe")
}

// measureUpload counts the body of a request that calls out while it is read
// and enforces a progress-based read deadline when the request carries a body.
func (g *Gateway) measureUpload(w http.ResponseWriter, r *http.Request) *http.Request {
	if r.Body == nil || r.Body == http.NoBody || !callsOut(r.URL.Path) {
		return r
	}
	m := meter.NewUploadMeter(time.Now())
	r = r.WithContext(meter.WithUploadMeter(r.Context(), m))
	// Preserve HTTP/1.1 startBackgroundRead when no body bytes are expected.
	if r.ContentLength == 0 {
		r.Body = measuredBody{r.Body, m}
		return r
	}
	rc := http.NewResponseController(w)
	r.Body = newProgressBody(r.Body, m, rc.SetReadDeadline, g.uploadPolicy(r), time.Now)
	return r
}

// uploadFailure names why a request body did not arrive. It is nil when the body
// arrived and is only malformed or too large.
func uploadFailure(ctx context.Context) error {
	err := meter.UploadMeterFrom(ctx).Err()
	switch {
	case err == nil, isMaxBytesError(err): // the public demo limits the body below the meter
		return nil
	case errors.Is(err, os.ErrDeadlineExceeded):
		return errUploadTimeout
	}
	return errUploadStopped
}

// readToEnd reads what follows the part that was used. That part can be a
// complete request while the rest of the announced body never arrives.
func readToEnd(body io.Reader) error {
	_, err := io.Copy(io.Discard, body)
	return err
}

// failBody answers a request whose body could not be read. A body that did not
// arrive leaves a record: otherwise the member sees a failure nobody can find.
// Without a capability there is none: a token count never leaves one, and an
// administrator's test shows its own result.
func (g *Gateway) failBody(w http.ResponseWriter, r *http.Request, capability string, err error, fail func(http.ResponseWriter, error)) {
	why := uploadFailure(r.Context())
	if why != nil {
		err = why
	}
	if p := principalFrom(r.Context()); why != nil && p != nil && capability != "" {
		call := &Call{RequestID: newID(), Principal: p, Started: time.Now(), Capability: capability, Client: recordedClient(r.Context()), Status: "error", Err: why.Error()}
		w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
		// The connection is gone in one of the cases; the record must stay.
		g.Bus.Emit(context.WithoutCancel(r.Context()), hooks.MeterRecord, call)
	}
	fail(w, err)
}
