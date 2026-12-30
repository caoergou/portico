package gateway

import (
	"bufio"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

type fakeStep struct {
	delay time.Duration
	n     int
	err   error
}

type fakeReadCloser struct {
	steps  []fakeStep
	idx    int
	now    *time.Time
	closed atomic.Int32
	eof    atomic.Bool
}

func (f *fakeReadCloser) Read(p []byte) (int, error) {
	if f.idx >= len(f.steps) {
		f.eof.Store(true)
		return 0, io.EOF
	}
	st := f.steps[f.idx]
	f.idx++
	*f.now = f.now.Add(st.delay)
	if st.n > 0 && st.n <= len(p) {
		clear(p[:st.n])
	}
	if errors.Is(st.err, io.EOF) {
		f.eof.Store(true)
	}
	return st.n, st.err
}

func (f *fakeReadCloser) Close() error {
	f.closed.Add(1)
	return nil
}

type deadlineSpyWriter struct {
	httptest.ResponseRecorder
	calls atomic.Int32
}

func (w *deadlineSpyWriter) SetReadDeadline(time.Time) error {
	w.calls.Add(1)
	return nil
}

func defaultTestUploadPolicy() uploadProgressPolicy {
	return uploadProgressPolicy{
		minBytesPerSec: config.DefaultUploadMinBytesPerSec,
		maxDuration:    config.DefaultUploadMaxDuration,
		grace:          DefaultUploadGrace,
		maxCredit:      DefaultUploadMaxCredit,
	}
}

func drainProgressBody(b *progressBody, bufSize int) (int64, error) {
	buf := make([]byte, bufSize)
	var total int64
	for {
		n, err := b.Read(buf)
		total += int64(n)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, nil
			}
			return total, err
		}
	}
}

func TestUploadProgressUnit(t *testing.T) {
	t.Run("3MiB_at_20KiB_per_sec_completes", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		const total = 3 << 20
		const chunk = 20 << 10
		var steps []fakeStep
		for rem := total; rem > 0; {
			n := min(chunk, rem)
			rem -= n
			steps = append(steps, fakeStep{delay: time.Second, n: n})
		}
		steps = append(steps, fakeStep{err: io.EOF})

		rc := &fakeReadCloser{steps: steps, now: &now}
		m := meter.NewUploadMeter(start)
		var deadlineCalls []time.Time
		var sawAfterEOF bool
		b := newProgressBody(rc, m, func(dl time.Time) error {
			if rc.eof.Load() {
				sawAfterEOF = true
			}
			deadlineCalls = append(deadlineCalls, dl)
			return nil
		}, defaultTestUploadPolicy(), func() time.Time { return now })

		got, err := drainProgressBody(b, chunk)
		if err != nil || got != total {
			t.Fatalf("got bytes=%d err=%v, want %d nil", got, err, total)
		}
		u := m.Upload()
		if u == nil || u.Bytes != total || u.MS < 153_000 {
			t.Fatalf("unexpected upload meter: %+v", u)
		}
		if len(deadlineCalls) == 0 || !deadlineCalls[len(deadlineCalls)-1].After(start.Add(60*time.Second)) {
			t.Fatalf("expected deadline to extend past 60s, calls=%v", deadlineCalls)
		}
		callsAtEOF := len(deadlineCalls)
		if _, err := b.Read(make([]byte, 8)); !errors.Is(err, io.EOF) {
			t.Fatalf("read after EOF got %v, want EOF", err)
		}
		if sawAfterEOF || len(deadlineCalls) != callsAtEOF {
			t.Fatalf("setDeadline must never be called after EOF (sawAfterEOF=%v calls=%d->%d)", sawAfterEOF, callsAtEOF, len(deadlineCalls))
		}
	})

	t.Run("zero_byte_stall_cuts_off_at_grace", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		rc := &fakeReadCloser{
			steps: []fakeStep{{delay: 15*time.Second + time.Millisecond, n: 0}},
			now:   &now,
		}
		m := meter.NewUploadMeter(start)
		b := newProgressBody(rc, m, nil, defaultTestUploadPolicy(), func() time.Time { return now })
		_, err := b.Read(make([]byte, 64))
		if err != nil {
			t.Fatalf("first read should return 0,nil before next check, got %v", err)
		}
		_, err = b.Read(make([]byte, 64))
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("expected os.ErrDeadlineExceeded after 15s stall, got %v", err)
		}
		if rc.closed.Load() != 1 {
			t.Fatalf("expected underlying body closed once, got %d", rc.closed.Load())
		}
		if err := b.Close(); err != nil || rc.closed.Load() != 1 {
			t.Fatalf("second Close must be idempotent, err=%v closed=%d", err, rc.closed.Load())
		}
		if !errors.Is(m.Err(), os.ErrDeadlineExceeded) {
			t.Fatalf("meter err=%v, want os.ErrDeadlineExceeded", m.Err())
		}
	})

	t.Run("1B_per_sec_slowloris_cuts_off_near_15s", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		var steps []fakeStep
		for range 30 {
			steps = append(steps, fakeStep{delay: time.Second, n: 1})
		}
		rc := &fakeReadCloser{steps: steps, now: &now}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, defaultTestUploadPolicy(), func() time.Time { return now })
		_, err := drainProgressBody(b, 64)
		elapsed := now.Sub(start)
		if !errors.Is(err, os.ErrDeadlineExceeded) || elapsed < 15*time.Second || elapsed > 17*time.Second {
			t.Fatalf("slowloris got err=%v elapsed=%v, want deadline near 15s", err, elapsed)
		}
	})

	t.Run("4MiB_burst_then_stall_cuts_off_at_31s", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		rc := &fakeReadCloser{
			steps: []fakeStep{
				{delay: time.Second, n: 4 << 20},
				{delay: 30*time.Second + time.Millisecond, n: 0},
			},
			now: &now,
		}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, defaultTestUploadPolicy(), func() time.Time { return now })
		_, err := drainProgressBody(b, 4<<20)
		elapsed := now.Sub(start)
		if !errors.Is(err, os.ErrDeadlineExceeded) || elapsed != 31*time.Second+time.Millisecond {
			t.Fatalf("burst+stall got err=%v elapsed=%v, want deadline at 31.001s", err, elapsed)
		}
	})

	t.Run("4MiB_burst_then_1B_every_20s_cuts_off_at_31s", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		rc := &fakeReadCloser{
			steps: []fakeStep{
				{delay: time.Second, n: 4 << 20},
				{delay: 20 * time.Second, n: 1},
				{delay: 20 * time.Second, n: 1},
			},
			now: &now,
		}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, defaultTestUploadPolicy(), func() time.Time { return now })
		_, err := drainProgressBody(b, 4<<20)
		elapsed := now.Sub(start)
		if !errors.Is(err, os.ErrDeadlineExceeded) || elapsed > 42*time.Second {
			t.Fatalf("burst+trickle got err=%v elapsed=%v, want deadline after 31s (not 15m)", err, elapsed)
		}
		// Verify deadline stayed capped near 31s instead of jumping to 41s.
		if b.deadline.Sub(start) > 31*time.Second+time.Millisecond {
			t.Fatalf("deadline inflated by trickle after burst: %v", b.deadline.Sub(start))
		}
	})

	t.Run("2KiB_per_sec_below_floor_cuts_off_near_30s", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		var steps []fakeStep
		for range 60 {
			steps = append(steps, fakeStep{delay: time.Second, n: 2048})
		}
		rc := &fakeReadCloser{steps: steps, now: &now}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, defaultTestUploadPolicy(), func() time.Time { return now })
		_, err := drainProgressBody(b, 4096)
		elapsed := now.Sub(start)
		if !errors.Is(err, os.ErrDeadlineExceeded) || elapsed < 28*time.Second || elapsed > 32*time.Second {
			t.Fatalf("2KiB/s trickle got err=%v elapsed=%v, want deadline near 30s", err, elapsed)
		}
	})

	t.Run("20KiB_per_sec_recovers_from_10s_stall", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		var steps []fakeStep
		for range 10 {
			steps = append(steps, fakeStep{delay: time.Second, n: 20 << 10})
		}
		steps = append(steps, fakeStep{delay: 10 * time.Second, n: 0})
		for range 10 {
			steps = append(steps, fakeStep{delay: time.Second, n: 20 << 10})
		}
		steps = append(steps, fakeStep{err: io.EOF})
		rc := &fakeReadCloser{steps: steps, now: &now}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, defaultTestUploadPolicy(), func() time.Time { return now })
		got, err := drainProgressBody(b, 20<<10)
		if err != nil || got != 20*(20<<10) {
			t.Fatalf("expected recovery from 10s stall, got bytes=%d err=%v", got, err)
		}
	})

	t.Run("max_duration_15m_hard_cap", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		var steps []fakeStep
		for range 1000 {
			steps = append(steps, fakeStep{delay: time.Second, n: 8192})
		}
		rc := &fakeReadCloser{steps: steps, now: &now}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, defaultTestUploadPolicy(), func() time.Time { return now })
		_, err := drainProgressBody(b, 8192)
		elapsed := now.Sub(start)
		if !errors.Is(err, os.ErrDeadlineExceeded) || elapsed < 15*time.Minute || elapsed > 15*time.Minute+time.Second {
			t.Fatalf("max_duration cap got err=%v elapsed=%v, want ~15m", err, elapsed)
		}
	})

	t.Run("1B_reads_carry_exact_fraction_zero_drift", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		now := start
		policy := uploadProgressPolicy{
			minBytesPerSec: 4096,
			maxDuration:    time.Hour,
			grace:          15 * time.Second,
			maxCredit:      time.Hour,
		}
		rc := &fakeReadCloser{now: &now}
		b := newProgressBody(rc, meter.NewUploadMeter(start), nil, policy, func() time.Time { return now })
		b.mu.Lock()
		for range 4096 {
			b.advanceLocked(1, now)
		}
		gotDeadline := b.deadline
		gotRem := b.creditRem
		b.mu.Unlock()
		want := start.Add(16 * time.Second)
		if !gotDeadline.Equal(want) || gotRem != 0 {
			t.Fatalf("after 4096 1-byte advances at 4096 B/s: deadline=%v (want %v) rem=%d", gotDeadline, want, gotRem)
		}
	})

	t.Run("huge_n_and_large_rate_no_overflow", func(t *testing.T) {
		start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
		policy := uploadProgressPolicy{
			minBytesPerSec: config.MaxUploadMinBytesPerSec,
			maxDuration:    config.MaxUploadMaxDuration,
			grace:          DefaultUploadGrace,
			maxCredit:      DefaultUploadMaxCredit,
		}
		b := newProgressBody(&fakeReadCloser{now: &start}, meter.NewUploadMeter(start), nil, policy, func() time.Time { return start })
		b.mu.Lock()
		b.advanceLocked(math.MaxInt64, start)
		got := b.deadline
		b.mu.Unlock()
		if !got.Equal(start.Add(DefaultUploadMaxCredit)) {
			t.Fatalf("huge n got deadline=%v, want %v", got, start.Add(DefaultUploadMaxCredit))
		}
		lowRate := policy
		lowRate.minBytesPerSec = config.MinUploadMinBytesPerSec
		b2 := newProgressBody(&fakeReadCloser{now: &start}, meter.NewUploadMeter(start), nil, lowRate, func() time.Time { return start })
		b2.mu.Lock()
		b2.advanceLocked(math.MaxInt64, start)
		got2 := b2.deadline
		b2.mu.Unlock()
		if !got2.Equal(start.Add(DefaultUploadMaxCredit)) {
			t.Fatalf("huge n low rate got deadline=%v, want %v", got2, start.Add(DefaultUploadMaxCredit))
		}
	})

	t.Run("content_length_zero_skips_set_read_deadline", func(t *testing.T) {
		e := limitsFixture(t)
		spy := &deadlineSpyWriter{}
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", http.MaxBytesReader(spy, io.NopCloser(strings.NewReader("")), 1024))
		req.ContentLength = 0
		out := e.g.measureUpload(spy, req)
		_, _ = io.ReadAll(out.Body)
		if spy.calls.Load() != 0 {
			t.Fatalf("expected 0 SetReadDeadline calls for ContentLength==0, got %d", spy.calls.Load())
		}
	})
}

func pacedChatPayload(size int) []byte {
	prefix := []byte(`{"model":"pool","messages":[{"role":"user","content":"`)
	payload := append(prefix, randomAlphaNum(size)...)
	return append(payload, []byte(`"}]}`)...)
}

func writePaced(pw *io.PipeWriter, payload []byte, chunks int, gap time.Duration) {
	defer pw.Close()
	chunkSize := (len(payload) + chunks - 1) / chunks
	for i := range chunks {
		start := i * chunkSize
		if start >= len(payload) {
			break
		}
		end := min(start+chunkSize, len(payload))
		if _, err := pw.Write(payload[start:end]); err != nil {
			return
		}
		if i < chunks-1 {
			time.Sleep(gap)
		}
	}
}

func TestSlowUploadBeatsReadTimeout(t *testing.T) {
	run := func(t *testing.T, makeClient func(*testing.T) *http.Client, wantProto int, useGzip bool) {
		t.Helper()
		e := limitsFixture(t)
		e.g.Cfg.Upload = &config.UploadConfig{MinBytesPerSec: intPtr(4096), MaxDuration: "5s"}
		west, east := pinPool(t, e, chatAPI)
		baseURL, _ := startH2CGatewayServer(t, e.g, func(s *http.Server) {
			s.ReadTimeout = 250 * time.Millisecond
		})
		client := makeClient(t)

		rawPayload := pacedChatPayload(3 << 20)
		wirePayload := rawPayload
		if useGzip {
			wirePayload = gzipBytes(t, rawPayload)
		}

		pr, pw := io.Pipe()
		writerDone := make(chan struct{})
		go func() {
			defer close(writerDone)
			writePaced(pw, wirePayload, 6, 130*time.Millisecond)
		}()
		t.Cleanup(func() {
			_ = pw.Close()
			<-writerDone
		})

		req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", pr)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		if useGzip {
			req.Header.Set("Content-Encoding", "gzip")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("paced 3 MiB upload failed: %v", err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		e.g.Bus.Wait()

		if resp.StatusCode != http.StatusOK || resp.ProtoMajor != wantProto {
			t.Fatalf("paced 3 MiB upload got status=%d proto=%s body=%s", resp.StatusCode, resp.Proto, raw)
		}
		if west.Load()+east.Load() != 1 {
			t.Fatalf("expected 1 upstream call, got %d", west.Load()+east.Load())
		}
		row := auditRowOf(t, e, resp.Header.Get("X-Tollarch-Request-Id"))
		if row.Upload == nil || row.Upload.MS < 500 || row.Upload.Bytes != int64(len(wirePayload)) {
			t.Fatalf("unexpected upload measurement: %+v (want bytes=%d, ms>=500)", row.Upload, len(wirePayload))
		}
	}

	t.Run("http1", func(t *testing.T) { run(t, newHTTP1Client, 1, false) })
	t.Run("h2c", func(t *testing.T) {
		run(t, func(t *testing.T) *http.Client {
			c, _ := newH2CClient(t)
			return c
		}, 2, false)
	})
	t.Run("http1_gzip", func(t *testing.T) { run(t, newHTTP1Client, 1, true) })
}

func TestSlowUploadRoleProxyBeatsReadTimeout(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Upload = &config.UploadConfig{MinBytesPerSec: intPtr(4096), MaxDuration: "5s"}
	west, east := pinPool(t, e, chatAPI)
	e.g.SetRole(RoleProxy)
	baseURL, _ := startH2CGatewayServer(t, e.g, func(s *http.Server) {
		s.ReadTimeout = 250 * time.Millisecond
	})
	client := newHTTP1Client(t)

	payload := pacedChatPayload(3 << 20)
	pr, pw := io.Pipe()
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		writePaced(pw, payload, 6, 130*time.Millisecond)
	}()
	t.Cleanup(func() {
		_ = pw.Close()
		<-writerDone
	})

	req, err := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("RoleProxy paced upload failed: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	e.g.Bus.Wait()

	if resp.StatusCode != http.StatusOK || west.Load()+east.Load() != 1 {
		t.Fatalf("RoleProxy paced upload got status=%d hits=%d body=%s", resp.StatusCode, west.Load()+east.Load(), raw)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5)
	if err := e.g.Ledger.AddUploads(context.Background(), rows); err != nil {
		t.Fatalf("AddUploads: %v", err)
	}
	if len(rows) != 1 || rows[0].Upload == nil || rows[0].Upload.MS < 500 || rows[0].Upload.Bytes != int64(len(payload)) {
		t.Fatalf("RoleProxy upload row mismatch: %+v", rows)
	}
}

func TestUploadProgressPolicyDefaultsAndPublicDemoClamp(t *testing.T) {
	e := limitsFixture(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)

	def := e.g.uploadPolicy(req)
	if def.minBytesPerSec != config.DefaultUploadMinBytesPerSec ||
		def.maxDuration != config.DefaultUploadMaxDuration ||
		def.grace != DefaultUploadGrace ||
		def.maxCredit != DefaultUploadMaxCredit {
		t.Fatalf("unexpected default policy: %+v", def)
	}

	shortSrv := &http.Server{ReadTimeout: 300 * time.Millisecond}
	shortReq := req.WithContext(context.WithValue(req.Context(), http.ServerContextKey, shortSrv))
	clamped := e.g.uploadPolicy(shortReq)
	if clamped.grace != 300*time.Millisecond || clamped.maxCredit != 300*time.Millisecond || clamped.maxDuration != 300*time.Millisecond {
		t.Fatalf("expected non-explicit short ReadTimeout clamp, got %+v", clamped)
	}

	e.g.Cfg.Upload = &config.UploadConfig{MinBytesPerSec: intPtr(8192), MaxDuration: "30m"}
	explicit := e.g.uploadPolicy(shortReq)
	if explicit.minBytesPerSec != 8192 || explicit.maxDuration != 30*time.Minute || explicit.grace != DefaultUploadGrace {
		t.Fatalf("explicit policy should ignore short ReadTimeout clamp, got %+v", explicit)
	}

	e.g.PublicDemo = &PublicDemo{}
	demo := e.g.uploadPolicy(shortReq)
	if demo.maxDuration != publicDemoUploadMaxDuration || demo.grace != publicDemoUploadMaxDuration || demo.maxCredit != publicDemoUploadMaxDuration {
		t.Fatalf("PublicDemo should clamp maxDuration/grace/maxCredit to 15s, got %+v", demo)
	}
}

func TestRealTCPStalledUploadUnderExplicitUploadConfig(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Upload = &config.UploadConfig{MinBytesPerSec: intPtr(4096), MaxDuration: "5s"}
	west, east := pinPool(t, e, chatAPI)
	baseURL, _ := startH2CGatewayServer(t, e.g, nil)
	addr := strings.TrimPrefix(baseURL, "http://")

	c, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	start := time.Now()
	_, err = io.WriteString(c, "POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer kb\r\nContent-Type: application/json\r\nContent-Length: 5000\r\n\r\n")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("expected 408 response under explicit MaxDuration=5s, got error: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	elapsed := time.Since(start)
	e.g.Bus.Wait()

	rec := httptest.NewRecorder()
	for k, vs := range resp.Header {
		for _, v := range vs {
			rec.Header().Add(k, v)
		}
	}
	rec.Code = resp.StatusCode
	_, _ = rec.Body.Write(raw)

	readActionable(t, rec, http.StatusRequestTimeout, "upload_incomplete")
	if rec.Header().Get(retryHeader) != "true" || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("unexpected headers on 408: %v", rec.Header())
	}
	if elapsed < 4500*time.Millisecond || elapsed > 8*time.Second {
		t.Fatalf("expected 0-byte stall cutoff near 5s, elapsed=%v", elapsed)
	}
	if west.Load()+east.Load() != 0 {
		t.Fatalf("upstream called %d times on stalled upload", west.Load()+east.Load())
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5)
	if len(rows) != 1 || rows[0].Error != errUploadTimeout.Error() {
		t.Fatalf("expected upload timeout ledger row, got %+v", rows)
	}
}
