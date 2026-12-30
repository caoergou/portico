package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/guardrails"
)

// policyRow is a store that replicas share, with nothing but the guardrail
// policy in it. Its policy names the revision in a pattern.
type policyRow struct {
	access.ConfigRepository // no other method is called

	mu    sync.Mutex
	rev   int64
	err   error
	reads int
	held  map[int]chan struct{} // by the number of the read, from 1
	got   chan int              // a held read that has its result
	panic any                   // instead of a result

	latency time.Duration // of every read
}

func newPolicyRow() *policyRow {
	return &policyRow{rev: 1, held: map[int]chan struct{}{}, got: make(chan int, 8)}
}

func (*policyRow) Dialect() db.Dialect { return db.DialectPostgres }

// ReadSetting takes the row first and is held afterwards, like an answer of the
// database that is still on its way.
func (s *policyRow) ReadSetting(ctx context.Context, _, _ string, value any) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.reads++
	n, rev, err, held, failure, latency := s.reads, s.rev, s.err, s.held[s.reads], s.panic, s.latency
	s.mu.Unlock()
	if held != nil {
		s.got <- n
		<-held
	}
	if failure != nil {
		panic(failure)
	}
	if latency > 0 {
		select {
		case <-time.After(latency):
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	if err != nil {
		return 0, err
	}
	return rev, json.Unmarshal(fmt.Appendf(nil, `{"action":"block","custom_patterns":["rev-%d"]}`, rev), value)
}

func (s *policyRow) hold(n int) (release func()) {
	ch := make(chan struct{})
	s.mu.Lock()
	s.held[n] = ch
	s.mu.Unlock()
	return sync.OnceFunc(func() { close(ch) })
}

func (s *policyRow) set(rev int64, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rev, s.err = rev, err
}

func (s *policyRow) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// guardRev reads the revision back from a policy of policyRow.
func guardRev(guard *EgressGuard) int64 {
	if guard == nil {
		return 0
	}
	patterns := guard.Policy().CustomPatterns
	if len(patterns) != 1 {
		return -1
	}
	rev, err := strconv.ParseInt(strings.TrimPrefix(patterns[0], "rev-"), 10, 64)
	if err != nil {
		return -1
	}
	return rev
}

type loadedGuard struct {
	rev int64
	err error
}

func loadGuard(g *Gateway, ctx context.Context, store access.ConfigRepository) loadedGuard {
	guard, err := g.loadGuardrails(ctx, store)
	return loadedGuard{guardRev(guard), err}
}

// startLoads lets n requests ask for the policy and returns once each of them
// waits or has its answer.
func startLoads(t *testing.T, g *Gateway, ctx context.Context, store *policyRow, n int) <-chan loadedGuard {
	t.Helper()
	before := waitingLoads()
	out := make(chan loadedGuard, n)
	for range n {
		go func() { out <- loadGuard(g, ctx, store) }()
	}
	for end := time.Now().Add(10 * time.Second); waitingLoads()+len(out) < before+n; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d of %d requests wait for the policy", waitingLoads()-before, n)
		}
	}
	return out
}

// waitingLoads counts the goroutines that are parked inside loadGuardrails.
func waitingLoads() (n int) {
	for _, stack := range stacksWith(").loadGuardrails(") {
		state, _, _ := strings.Cut(stack, "\n")
		if strings.Contains(state, "[select") || strings.Contains(state, "[chan receive") {
			n++
		}
	}
	return n
}

// stacksWith returns the goroutines that are inside a function.
func stacksWith(call string) (out []string) {
	buf := make([]byte, 4<<20)
	for _, stack := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(stack, call) {
			out = append(out, stack)
		}
	}
	return out
}

func guardrailProblem(g *Gateway) string {
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	return g.guardrails.problem
}

func TestGuardrailReadsAreShared(t *testing.T) {
	e, store := setup(t), newPolicyRow()
	release := store.hold(1)
	defer release()
	first := startLoads(t, e.g, t.Context(), store, 1)
	<-store.got
	rest := startLoads(t, e.g, t.Context(), store, 50)
	release()
	if got := <-first; got != (loadedGuard{rev: 1}) {
		t.Errorf("the request whose read was held: %+v", got)
	}
	for range 50 {
		if got := <-rest; got != (loadedGuard{rev: 1}) {
			t.Errorf("a request that waited: %+v", got)
		}
	}
	if n := store.count(); n != 2 {
		t.Fatalf("51 requests read the policy %d times, want 2", n)
	}
}

// The read in flight has the row from before the change, the request came after it.
func TestGuardrailReadInFlightDoesNotServeALaterRequest(t *testing.T) {
	e, store := setup(t), newPolicyRow()
	release := store.hold(1)
	defer release()
	early := startLoads(t, e.g, t.Context(), store, 1)
	<-store.got
	store.set(2, nil)
	late := startLoads(t, e.g, t.Context(), store, 3)
	release()
	if got := <-early; got.err != nil {
		t.Errorf("the request from before the change: %+v", got)
	}
	for range 3 {
		if got := <-late; got != (loadedGuard{rev: 2}) {
			t.Errorf("a request from after the change got %+v, want revision 2", got)
		}
	}
	if n := store.count(); n != 2 {
		t.Errorf("%d reads, want 2", n)
	}
}

func TestGuardrailReadOutlivesTheRequestThatAskedForIt(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(previous)

	e, store := setup(t), newPolicyRow()
	release := store.hold(1)
	defer release()
	first := startLoads(t, e.g, t.Context(), store, 1)
	<-store.got
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gone := startLoads(t, e.g, ctx, store, 1) // the next read is there because of this one
	rest := startLoads(t, e.g, t.Context(), store, 5)
	cancel()
	if got := <-gone; !errors.Is(got.err, context.Canceled) || got.rev != 0 {
		t.Errorf("the canceled request: %+v", got)
	}
	release()
	<-first
	for range 5 {
		if got := <-rest; got != (loadedGuard{rev: 1}) {
			t.Errorf("a request beside the canceled one: %+v", got)
		}
	}
	if problem := guardrailProblem(e.g); problem != "" || logs.Len() != 0 {
		t.Errorf("the cancellation left the problem %q and the log %q", problem, logs.String())
	}
	if n := store.count(); n != 2 {
		t.Errorf("%d reads, want 2", n)
	}
}

// A request that runs out of time is refused, but only the read itself can say
// that the policy cannot be read.
func TestGuardrailBudgetOfOneRequestIsNotAProblemOfThePolicy(t *testing.T) {
	e, store := setup(t), newPolicyRow()
	release := store.hold(1)
	defer release()
	first := startLoads(t, e.g, t.Context(), store, 1)
	<-store.got
	if got := loadGuard(e.g, t.Context(), store); !errors.Is(got.err, errGuardrailPolicyUnread) || got.rev != 0 {
		t.Errorf("a request that waited for more than a second: %+v", got)
	}
	if problem := guardrailProblem(e.g); problem != "" {
		t.Errorf("the policy counts as unread while its read still runs: %q", problem)
	}
	release()
	<-first
	if got := loadGuard(e.g, t.Context(), store); got != (loadedGuard{rev: 1}) {
		t.Errorf("after the slow read: %+v", got)
	}
}

func TestGuardrailFailedReadIsNotKept(t *testing.T) {
	e, store := setup(t), newPolicyRow()
	release := store.hold(1)
	defer release()
	first := startLoads(t, e.g, t.Context(), store, 1)
	<-store.got
	store.set(1, errors.New("connection lost"))
	rest := startLoads(t, e.g, t.Context(), store, 5)
	release()
	<-first
	for range 5 {
		if got := <-rest; got != (loadedGuard{err: errGuardrailPolicyUnread}) {
			t.Errorf("a request of the failed read: %+v", got)
		}
	}
	if n := store.count(); n != 2 {
		t.Errorf("%d reads, want 2", n)
	}
	store.set(1, nil)
	if got := loadGuard(e.g, t.Context(), store); got != (loadedGuard{rev: 1}) || store.count() != 3 {
		t.Errorf("the next request: %+v after %d reads, want revision 1 from a third read", got, store.count())
	}
}

func TestGuardrailReadsBesideChanges(t *testing.T) {
	e, store := setup(t), newPolicyRow()
	var committed atomic.Int64
	committed.Store(1)
	stop := make(chan struct{})
	var changes, requests sync.WaitGroup
	changes.Go(func() {
		for rev := int64(2); ; rev++ {
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Microsecond):
			}
			store.set(rev, nil)
			committed.Store(rev)
		}
	})
	for i := range 16 {
		requests.Go(func() {
			for n := range 100 {
				ctx, cancel := context.WithCancel(t.Context())
				if (i+n)%10 == 0 {
					go cancel()
				}
				want := committed.Load()
				got := loadGuard(e.g, ctx, store)
				if got.err == nil && got.rev < want {
					t.Errorf("served revision %d, but %d was saved before the request", got.rev, want)
				}
				if got.err != nil && !errors.Is(got.err, context.Canceled) {
					t.Errorf("refused beside changes of another replica: %v", got.err)
				}
				cancel()
			}
		})
	}
	requests.Wait()
	close(stop)
	changes.Wait()
	waitForReads(t)
}

func waitForReads(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); len(stacksWith("GuardrailReads(")) != 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a read goes on although nobody waits")
		}
	}
}

// Two reads overlap: the poller, a request and a change on this replica do not
// wait for each other. The state belongs to the one that started last, whatever
// arrives last.
func TestGuardrailStateFollowsTheOrderOfReads(t *testing.T) {
	lost := errors.New("connection lost")
	for _, tc := range []struct {
		name           string
		firstRev       int64
		first          error
		secondRev      int64
		second         error
		problem        string
		want, wantLate loadedGuard
	}{
		{"an earlier success does not end a later failure", 1, nil, 1, lost,
			guardrailsUnread, loadedGuard{err: errGuardrailPolicyUnread}, loadedGuard{err: errGuardrailPolicyUnread}},
		{"an earlier failure does not hide a later success", 1, lost, 1, nil,
			"", loadedGuard{rev: 1}, loadedGuard{rev: 1}},
		{"an earlier failure is answered with the later policy", 1, lost, 2, nil,
			"", loadedGuard{rev: 2}, loadedGuard{rev: 2}},
		{"an earlier policy does not replace the later one", 1, nil, 2, nil,
			"", loadedGuard{rev: 2}, loadedGuard{rev: 2}},
		{"an earlier missing row does not hide a later success", 0, nil, 2, nil,
			"", loadedGuard{rev: 2}, loadedGuard{rev: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, store := setup(t), newPolicyRow()
			read := func() loadedGuard {
				guard, err := e.g.readGuardrails(t.Context(), t.Context(), store, true)
				return loadedGuard{guardRev(guard), err}
			}
			if got := read(); got != (loadedGuard{rev: 1}) {
				t.Fatalf("first policy: %+v", got)
			}
			release := store.hold(2)
			defer release()
			store.set(tc.firstRev, tc.first)
			earlier := make(chan loadedGuard, 1)
			go func() { earlier <- read() }()
			<-store.got
			store.set(tc.secondRev, tc.second)
			if got := read(); got != tc.wantLate {
				t.Errorf("the later read: %+v, want %+v", got, tc.wantLate)
			}
			release()
			if got := <-earlier; got != tc.want {
				t.Errorf("the earlier read: %+v, want %+v", got, tc.want)
			}
			if problem := guardrailProblem(e.g); problem != tc.problem {
				t.Errorf("recorded problem %q, want %q", problem, tc.problem)
			}
			if n := store.count(); n != 3 {
				t.Errorf("%d reads, want 3", n)
			}
		})
	}
}

// A request waits for the rest of the read in flight and then for its own, so a
// database that is slower than half of the budget cannot serve all of them. A
// change that is saved here during the read in flight makes that one run twice.
func TestGuardrailBudgetHasRoomForTwoReads(t *testing.T) {
	for _, tc := range []struct {
		name    string
		latency time.Duration
		change  bool
		served  bool
	}{
		{"just under a half", guardrailReadBudget/2 - time.Millisecond, false, true},
		{"just over a half", guardrailReadBudget/2 + time.Millisecond, false, false},
		{"just under a third beside a change", guardrailReadBudget/3 - time.Millisecond, true, true},
		{"just over a third beside a change", guardrailReadBudget/3 + time.Millisecond, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) { // the clock moves only while everybody waits
				g, store := &Gateway{}, newPolicyRow()
				g.initGuardrails()
				if got := loadGuard(g, t.Context(), store); got != (loadedGuard{rev: 1}) {
					t.Fatalf("first policy: %+v", got)
				}
				store.latency = tc.latency
				st := &g.guardrails
				st.mu.Lock()
				number := st.startGuardrailRead() // of the change, which begins before the read
				st.mu.Unlock()
				load := func() <-chan loadedGuard {
					out := make(chan loadedGuard, 1)
					go func() { out <- loadGuard(g, t.Context(), store) }()
					synctest.Wait()
					return out
				}
				first, second := load(), load()
				want := loadedGuard{rev: 1}
				if tc.change {
					time.Sleep(tc.latency / 2)
					store.set(2, nil)
					want.rev = 2
					st.mu.Lock()
					err := g.activateGuardrailsLocked(store, savedGuardrailPolicy{Policy: guardrails.Policy{
						Action: guardrails.ActionBlock, CustomPatterns: []string{"rev-2"}}}, 2, `{"action":"block","custom_patterns":["rev-2"]}`)
					st.recordedRead = number
					st.mu.Unlock()
					if err != nil {
						t.Fatal(err)
					}
				}
				if got := <-first; got != want {
					t.Errorf("the request whose read is in flight: %+v, want %+v", got, want)
				}
				if !tc.served {
					want = loadedGuard{err: errGuardrailWaitOver}
				}
				if got := <-second; got != want {
					t.Errorf("the request that came during that read: %+v, want %+v", got, want)
				}
				if problem := guardrailProblem(g); problem != "" {
					t.Errorf("problem %q, although every read succeeded", problem)
				}
				time.Sleep(3 * guardrailReadBudget) // the last read ends although nobody waits
			})
		})
	}
}

// A shared read has a goroutine of its own, where a panic would end the process.
func TestGuardrailPanicOfASharedReadOnlyRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, logged string
		cause        func(*policyRow) context.Context
	}{
		{"in the store", "marker of the store", func(store *policyRow) context.Context {
			store.panic = "marker of the store"
			return context.Background()
		}},
		// The row is in hand, so the value of the panic can have a part of it.
		{"with the row in hand", "string, not shown", func(*policyRow) context.Context {
			return context.WithValue(context.Background(), guardrailReadObserverKey{}, func(rev int64) {
				panic(fmt.Sprintf("SECRET_LEAK_TOKEN rev-%d", rev))
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelError})))
			defer slog.SetDefault(previous)

			e, store := setup(t), newPolicyRow()
			release := store.hold(1)
			defer release()
			first := startLoads(t, e.g, t.Context(), store, 1)
			<-store.got
			store.mu.Lock()
			ctx := tc.cause(store)
			store.mu.Unlock()
			rest := startLoads(t, e.g, ctx, store, 5)
			release()
			if got := <-first; got != (loadedGuard{rev: 1}) {
				t.Errorf("the read before the panic: %+v", got)
			}
			for range 5 {
				if got := <-rest; got != (loadedGuard{err: errGuardrailPolicyUnread}) {
					t.Errorf("a request of the read that panicked: %+v", got)
				}
			}
			if problem := guardrailProblem(e.g); problem != guardrailsUnread {
				t.Errorf("recorded problem %q", problem)
			}
			text := logs.String()
			if strings.Count(text, "level=ERROR") != 1 || !strings.Contains(text, tc.logged) || !strings.Contains(text, "readGuardrails") ||
				strings.Contains(text, "SECRET_LEAK_TOKEN") || strings.Contains(text, "rev-1") {
				t.Errorf("log: %s", text)
			}
			store.mu.Lock()
			store.panic = nil
			store.mu.Unlock()
			if got := loadGuard(e.g, t.Context(), store); got != (loadedGuard{rev: 1}) || store.count() != 3 || guardrailProblem(e.g) != "" {
				t.Errorf("the next request: %+v after %d reads, problem %q", got, store.count(), guardrailProblem(e.g))
			}
		})
	}
}
