package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/ext"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
)

// meterProbe serves one priced model and tells what a request left behind.
type meterProbe struct {
	*env
	mu   sync.Mutex
	sent []string // bodies that reached the provider
}

func newMeterProbe(t *testing.T) *meterProbe {
	p := &meterProbe{env: setup(t)}
	attachTempSQLiteStore(t, p.env, true)
	meterChannel(t, p.env, "a", 1, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.sent = append(p.sent, r.URL.Path+" "+string(body))
		p.mu.Unlock()
		chatReply("completion")(w, r)
	})
	return p
}

// request returns the provider's request, the reply and the ledger record, apart
// from IDs and times.
func (p *meterProbe) request() string {
	p.t.Helper()
	code, reply := meterChat(p.env, "kb", "pool", "hi", false)
	rows := ledgerRecords(p.t, p.g)
	if len(rows) == 0 || len(rows) != len(p.sent) {
		p.t.Fatalf("%d records for %d requests", len(rows), len(p.sent))
	}
	row := rows[len(rows)-1]
	attempts := meter.EventRow(row).Attempts
	for i := range attempts {
		a := &attempts[i]
		a.ID, a.LatencyMS, a.FirstByteMS, a.ConnectedMS, a.SentMS, a.RepliedMS = "", 0, nil, nil, nil, nil
	}
	list, _ := json.Marshal(attempts)
	row.ID, row.RequestID, row.CreatedAt, row.SettledAt, row.LatencyMS, row.AttemptsJSON = "", "", time.Time{}, nil, 0, string(list)
	record, _ := json.Marshal(row)
	return fmt.Sprintf("%s\n%d %s\n%s", p.sent[len(p.sent)-1], code, reply, record)
}

func TestMeterOutChangesNothingForTheCaller(t *testing.T) {
	p := newMeterProbe(t)
	without := p.request()
	p.g.MeterOut = ext.NewMeterDispatcher(4, 1)
	if got := p.request(); got != without {
		t.Errorf("without a dispatcher:\n%s\nwith an empty one:\n%s", without, got)
	}
	p.g.MeterOut.Close()
	events := logMeterEvents(p.g)
	if got := p.request(); got != without {
		t.Errorf("without a dispatcher:\n%s\nwith a sink:\n%s", without, got)
	}
	p.g.MeterOut.Close()
	if len(events.events) != 1 {
		t.Errorf("%d events for one request", len(events.events))
	}
}

// Without a sink a call keeps nothing for an event.
func TestCallKeepsNothingWithoutMeterSink(t *testing.T) {
	p := newMeterProbe(t)
	calls := make(chan *Call, 2)
	p.g.Bus.On(hooks.MeterRecord, "test/call", 1, func(_ context.Context, c any) (any, error) {
		calls <- c.(*Call)
		return nil, nil
	})
	checkNoSink := func() {
		t.Helper()
		p.request()
		select {
		case c := <-calls:
			if c.ledgerIntentID == "" || c.intent != nil || c.settled != nil || c.managedRoute {
				t.Errorf("unexpected state without a sink: ledger ID set %t, intent %t, settlement %t, managed route %t", c.ledgerIntentID != "", c.intent != nil, c.settled != nil, c.managedRoute)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no call recorded")
		}
	}
	checkNoSink()
	p.g.MeterOut = ext.NewMeterDispatcher(4, 1)
	checkNoSink()
	p.g.MeterOut.Close()
	p.g.MeterOut = nil
	// Two refusals make a call of their own.
	send := func(path, key string) *Call {
		t.Helper()
		req, _ := http.NewRequest("POST", p.srv.URL+path, strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Tollarch-Session-Id", "task")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		p.g.Bus.Wait()
		select {
		case c := <-calls:
			return c
		default:
			t.Fatalf("%s: HTTP %d without a call", path, resp.StatusCode)
			return nil
		}
	}
	const chat, count = "/v1/chat/completions", "/v1/messages/count_tokens"
	send(chat, "kb")
	rows := ledgerRecords(t, p.g)
	if _, err := p.g.savePause(t.Context(), p.g.pauseStore(), rows[len(rows)-1].SessionKeyHash, "", 0, new(5), access.AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "pause"}); err != nil {
		t.Fatal(err)
	}
	refusals := func(sink bool) {
		t.Helper()
		if c := send(chat, "kb"); !c.sessionPaused || c.managedRoute != sink {
			t.Errorf("sink %t: a call of a paused task (%t) has the flag %t", sink, c.sessionPaused, c.managedRoute)
		}
		if c := send(count, "kc"); !c.accessDenied || c.managedRoute != sink {
			t.Errorf("sink %t: a refused token count (%t) has the flag %t", sink, c.accessDenied, c.managedRoute)
		}
	}
	refusals(false)
	p.g.MeterOut = ext.NewMeterDispatcher(4, 1)
	refusals(false)
	p.g.MeterOut.Close()
	logMeterEvents(p.g)
	refusals(true)
	if code, reply := meterChat(p.env, "kb", "pool", "hi", false); code != 200 {
		t.Fatalf("%d %s", code, reply)
	}
	p.g.MeterOut.Close()
	if c := <-calls; c.intent == nil || c.settled == nil || !c.managedRoute {
		t.Error("nothing kept for the event of a sink")
	}
}

// Without a sink the settlement stays on the stack: settleCallAttempt allocates
// no more than the ledger call that it makes, with its status and its deadline.
func TestSettlementWithoutMeterSinkStaysOffTheHeap(t *testing.T) {
	g := &Gateway{Ledger: meter.New()}
	id, err := g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: "req"})
	if err != nil {
		t.Fatal(err)
	}
	call := &Call{RequestID: "req", ledgerIntentID: id, Started: time.Now()}
	settle := func() { g.settleCallAttempt(t.Context(), nil, call, 200, nil, "", "", false, false, nil) }
	settle() // from now on the ledger answers that it is settled
	direct := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		status := 200
		in, out, read, write := meter.TokenCounts(nil)
		s := meter.AttemptSettlement{ID: id, Status: "ok", HTTPStatus: &status, InputTokens: in, OutputTokens: out, CacheReadTokens: read, CacheWriteTokens: write}
		if err := g.Ledger.SettleAttempt(ctx, s); !errors.Is(err, meter.ErrAttemptAlreadySettled) {
			t.Fatal(err)
		}
	}
	// Per thousand calls: the race detector lets sync.Pool lose some of its
	// buffers, which moves the count of a single call.
	perThousand := func(f func()) float64 {
		return testing.AllocsPerRun(5, func() {
			for range 1000 {
				f()
			}
		})
	}
	var with, without float64
	for range 3 { // another goroutine can allocate during one of them
		if with, without = perThousand(settle), perThousand(direct); with-without < 500 {
			return
		}
	}
	t.Errorf("%.0f allocations in a thousand settlements without a sink, %.0f in the ledger alone", with, without)
}

type meterSinkFunc func() error

func (meterSinkFunc) ID() string                                   { return "test" }
func (f meterSinkFunc) Emit(context.Context, ext.MeterEvent) error { return f() }

func TestMeterSinkFailureStaysOutOfTheRequest(t *testing.T) {
	p := newMeterProbe(t)
	without := p.request()
	for name, sink := range map[string]meterSinkFunc{
		"error": func() error { return errors.New("sink down") },
		"panic": func() error { panic("sink bug") },
	} {
		p.g.MeterOut = ext.NewMeterDispatcher(4, 1, sink)
		if got := p.request(); got != without {
			t.Errorf("%s: without a sink:\n%s\nwith it:\n%s", name, without, got)
		}
		p.g.MeterOut.Close()
		if p.g.MeterOut.Errors() != 1 || p.g.MeterOut.Dropped() != 0 {
			t.Errorf("%s: %d errors, %d dropped", name, p.g.MeterOut.Errors(), p.g.MeterOut.Dropped())
		}
	}

	entered, release := make(chan struct{}, 8), make(chan struct{})
	p.g.MeterOut = ext.NewMeterDispatcher(1, 1, meterSinkFunc(func() error {
		entered <- struct{}{}
		<-release
		return nil
	}))
	defer func() { p.g.MeterOut.Close() }()
	defer close(release)
	for i := range 3 { // one in the sink, one in the queue, one dropped
		if got := p.request(); got != without {
			t.Errorf("request %d with a stuck sink:\n%s\nwithout:\n%s", i, got, without)
		}
		if i == 0 {
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("no event reached the sink")
			}
		}
	}
	if n := p.g.MeterOut.Dropped(); n != 1 {
		t.Errorf("%d events dropped, want 1", n)
	}
}

// The record is written but its commit has not ended. Until then no sink may hear
// of it, whichever listener would send the event.
func TestMeterEventWaitsForTheCommit(t *testing.T) {
	t.Run("refusal", func(t *testing.T) {
		meterEventWaitsForTheCommit(t, "denied", func(g *Gateway) error {
			g.Cfg.Groups["test"] = config.Group{} // it needs no provider
			if code := ledgerTestRequest(g).Code; code != 403 {
				return fmt.Errorf("HTTP %d", code)
			}
			return nil
		})
	})
	// As the image handler ends a call. No intent was stored for it.
	t.Run("success without an intent", func(t *testing.T) {
		meterEventWaitsForTheCommit(t, "ok", func(g *Gateway) error {
			c := &Call{RequestID: "req", Principal: &access.Principal{User: "alice"}, Capability: "tool:image-generation", Started: time.Now()}
			g.finish(context.Background(), c, nil, "", nil, nil)
			return nil
		})
	})
}

func meterEventWaitsForTheCommit(t *testing.T, status string, call func(*Gateway) error) {
	synctest.Test(t, func(t *testing.T) {
		store := &ledgerTestStore{}
		g := newLedgerTestGateway(t, filepath.Join(t.TempDir(), "state.json"), "http://192.0.2.1", store)
		events := logMeterEvents(g)
		delivered := func() int {
			events.mu.Lock()
			defer events.mu.Unlock()
			return len(events.events)
		}
		committing, release := false, make(chan struct{})
		store.preCommit = func(context.Context, *sql.Tx) error {
			committing = true
			<-release
			return nil
		}
		var err error
		go func() { err = call(g) }()
		synctest.Wait() // every other goroutine has done all that it can
		if !committing {
			t.Fatal("no record is being written")
		}
		if n := delivered(); n != 0 {
			t.Errorf("%d events before the commit ended", n)
		}
		close(release)
		synctest.Wait()
		if n := delivered(); err != nil || n != 1 {
			t.Errorf("%d events after the commit, %v", n, err)
		}
		if rows := events.compare(t, g); rows[0].Status != status {
			t.Errorf("a record with the status %s, want %s", rows[0].Status, status)
		}
	})
}

// cleanupModule calls a function when the extensions close.
type cleanupModule func()

func (cleanupModule) ID() string                      { return "cleanup" }
func (cleanupModule) Provision(context.Context) error { return nil }
func (cleanupModule) Validate() error                 { return nil }
func (f cleanupModule) Cleanup() error                { f(); return nil }

type timedSink struct {
	takes       time.Duration
	watches     bool // returns when its context ends
	calls, busy *atomic.Int64
	ended       func() // called when a context ends during a call
}

func (timedSink) ID() string { return "timed" }
func (s timedSink) Emit(ctx context.Context, _ ext.MeterEvent) error {
	s.calls.Add(1)
	s.busy.Add(1)
	defer s.busy.Add(-1)
	finished := time.After(s.takes)
	select {
	case <-ctx.Done():
		// Record cancellation here. A deferred stop can prevent an AfterFunc
		// from running even after Done has closed.
		s.ended()
		if !s.watches {
			<-finished
		}
	case <-finished:
	}
	return nil
}

// slowLog takes its time for every line.
type slowLog struct {
	takes time.Duration
	lines *atomic.Int64
}

func (l slowLog) Write(p []byte) (int, error) {
	l.lines.Add(1)
	time.Sleep(l.takes)
	return len(p), nil
}

// The extensions can own the sinks. They close after the last call of a sink has
// returned. The shutdown waits eleven seconds at most: not for a sink that never
// returns, nor for extensions that take longer to close. A slow log comes on top. It
// delays neither the end of the sinks' contexts nor the cleanup.
func TestFinishBackgroundClosesExtensionsAfterTheSinks(t *testing.T) {
	const ms = time.Millisecond
	for _, tc := range []struct {
		name              string
		sinks             []time.Duration // how long a call takes; nil: no dispatcher
		watches           bool
		closing           time.Duration // how long the extensions take to close
		returned, cleaned time.Duration
		last, dropped     int64 // calls of the last sink
	}{
		{"no sink", nil, false, 0, 0, 0, 0, 0},
		{"no sink and a stuck cleanup", nil, false, time.Hour, 11 * time.Second, 0, 0, 0},
		{"in time", []time.Duration{100 * ms, 100 * ms, 0}, false, 5 * time.Second, 5800 * ms, 800 * ms, 4, 0},
		{"in time with a stuck cleanup", []time.Duration{100 * ms, 100 * ms, 0}, false, time.Hour, 11 * time.Second, 800 * ms, 4, 0},
		{"a sink watches its context", []time.Duration{2500 * ms, 2200 * ms, 0}, true, 500 * ms, 10500 * ms, 10 * time.Second, 2, 2},
		{"a sink watches its context and the cleanup is slow", []time.Duration{2500 * ms, 2200 * ms, 0}, true, 5 * time.Second, 11 * time.Second, 10 * time.Second, 2, 2},
		{"a sink watches its context and the cleanup is stuck", []time.Duration{2500 * ms, 2200 * ms, 0}, true, time.Hour, 11 * time.Second, 10 * time.Second, 2, 2},
		{"a sink ignores its context", []time.Duration{2500 * ms, 2200 * ms, 0}, false, 0, 11 * time.Second, 11900 * ms, 2, 2},
		{"a sink is stuck", []time.Duration{time.Hour, 0, 0}, false, 0, 11 * time.Second, time.Hour, 0, 4},
	} {
		for _, logTakes := range []time.Duration{0, 20 * time.Second} {
			t.Run(fmt.Sprintf("%s/log=%s", tc.name, logTakes), func(t *testing.T) {
				var lines atomic.Int64
				old, out, flags := slog.Default(), log.Writer(), log.Flags()
				slog.SetDefault(slog.New(slog.NewTextHandler(slowLog{logTakes, &lines}, nil)))
				defer func() { // SetDefault also sends package log to the slow writer
					slog.SetDefault(old)
					log.SetOutput(out)
					log.SetFlags(flags)
				}()
				synctest.Test(t, func(t *testing.T) {
					start := time.Now()
					var busy, last, ended atomic.Int64
					cleaned := make(chan time.Duration, 1)
					snap, err := ext.NewBuilder(cleanupModule(func() {
						if n := busy.Load(); n != 0 {
							t.Errorf("the extensions closed with %d sinks at work", n)
						}
						cleaned <- time.Since(start)
						time.Sleep(tc.closing)
					})).Build(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					g := &Gateway{Bus: hooks.New(), Ext: ext.NewPipeline()}
					if err := g.Ext.Swap(snap); err != nil {
						t.Fatal(err)
					}
					if tc.sinks != nil {
						var sinks []ext.MeterSink
						for i, takes := range tc.sinks {
							calls := new(atomic.Int64)
							if i == len(tc.sinks)-1 {
								calls = &last
							}
							sinks = append(sinks, timedSink{takes, tc.watches, calls, &busy, func() { ended.Store(int64(time.Since(start))) }})
						}
						g.MeterOut = ext.NewMeterDispatcher(8, 1, sinks...)
						for range 4 {
							g.emitMeterEvent(ext.MeterEvent{})
						}
					}
					g.FinishBackground()
					var warnings int64
					if tc.dropped > 0 {
						warnings++
					}
					if tc.returned == finishLimit {
						warnings++
					}
					if n := lines.Load(); n != warnings {
						t.Errorf("%d warnings, want %d", n, warnings)
					}
					if at, want := time.Since(start), tc.returned+time.Duration(warnings)*logTakes; at != want {
						t.Errorf("returned after %s, want %s", at, want)
					}
					if at := <-cleaned; at != tc.cleaned {
						t.Errorf("the extensions closed after %s, want %s", at, tc.cleaned)
					}
					time.Sleep(2 * time.Hour) // of the bubble: whatever is left has run
					if at := time.Duration(ended.Load()); (at > 0) != (tc.dropped > 0) || at > ext.MeterCloseTimeout {
						t.Errorf("the context of a sink at work ended after %s", at)
					}
					if n := last.Load(); n != tc.last || g.MeterOut.Dropped() != tc.dropped {
						t.Errorf("the last sink was called %d times with %d events dropped, want %d and %d", n, g.MeterOut.Dropped(), tc.last, tc.dropped)
					}
				})
			})
		}
	}
}

func TestFinishBackgroundDeliversStreamInFlight(t *testing.T) {
	e := setup(t)
	attachTempSQLiteStore(t, e, true)
	started, release := make(chan struct{}), make(chan struct{})
	meterChannel(t, e, "a", 1, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		<-release
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,\"completion_tokens\":7}}\n\ndata: [DONE]\n\n")
	})
	events := logMeterEvents(e.g)
	atCleanup := -1
	snap, err := ext.NewBuilder(cleanupModule(func() { atCleanup = len(events.events) })).Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ext.Swap(snap); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := e.g.NewHTTPServer(listener.Addr().String())
	defer srv.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	go func() { _ = srv.Serve(listener) }()
	reply := make(chan string, 1)
	go func() {
		req, _ := http.NewRequest("POST", "http://"+listener.Addr().String()+"/v1/chat/completions", strings.NewReader(`{"model":"pool","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			reply <- err.Error()
			return
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		reply <- string(raw)
	}()
	select {
	case <-started:
	case raw := <-reply:
		t.Fatalf("request ended before streaming: %s", raw)
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not start")
	}
	stopped := make(chan error, 1)
	stopping := make(chan struct{})
	srv.RegisterOnShutdown(func() { close(stopping) })
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := srv.Shutdown(ctx)
		e.g.FinishBackground()
		stopped <- err
	}()
	select {
	case <-stopping:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not start shutdown")
	}
	unblock()
	select {
	case raw := <-reply:
		if !strings.Contains(raw, "[DONE]") {
			t.Fatalf("stream was cut: %s", raw)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stream did not finish")
	}
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(finishLimit + 10*time.Second):
		t.Fatal("background delivery did not finish")
	}
	if atCleanup != 1 {
		t.Errorf("%d events delivered before the extensions closed, want 1", atCleanup)
	}
	if e.g.emitMeterEvent(ext.MeterEvent{}) {
		t.Error("an event was accepted after the shutdown")
	}
	if rows := events.compare(t, e.g); len(rows) != 1 || rows[0].Status != "ok" || rows[0].Microdollars == nil || *rows[0].Microdollars != 25 {
		t.Fatalf("records: %+v", rows)
	}
}
