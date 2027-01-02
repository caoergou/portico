package gateway

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/model"
)

type healthClock struct {
	mu  sync.Mutex
	now time.Time
}

func newHealthClock(e *env) *healthClock {
	c := &healthClock{now: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	e.g.SetRouterClock(func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	})
	return c
}

func (c *healthClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *healthClock) at() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func statusPool(t *testing.T, e *env, id string, status *atomic.Int32) *atomic.Int32 {
	t.Helper()
	_, hits := addPoolDeployment(t, e, id, chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
		code := int(status.Load())
		if code == http.StatusOK {
			poolReply(chatAPI)(w, r)
			return
		}
		if code == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "40")
		}
		w.WriteHeader(code)
	})
	return hits
}

// pinnedChatRequest sends a Chat request pinned to one deployment, so that a
// cooling deployment answers 503 instead of moving to its sibling.
func pinnedChatRequest(t *testing.T, e *env, deploymentID string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hello"}]}`))
	request.Header.Set("Authorization", "Bearer kb")
	request.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", deploymentID))
	response := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(response, request)
	e.g.Bus.Wait()
	return response
}

func TestTransientFailureCoolsOnSecondInWindow(t *testing.T) {
	t.Parallel()
	e := setup(t)
	clock := newHealthClock(e)
	var status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	hits := statusPool(t, e, "a", &status)
	// Keeps "a" from being the only selectable Chat route.
	_, standby := addPoolDeployment(t, e, "b", chatAPI, 0, poolReply(chatAPI))
	send := func() *httptest.ResponseRecorder { return pinnedChatRequest(t, e, "a") }
	healthy := func(step string) {
		t.Helper()
		if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 || !h.CooldownUntil.IsZero() {
			t.Fatalf("%s: want healthy without cooldown, got %+v", step, h)
		}
	}

	send()
	healthy("first 503")
	clock.advance(TransientFailureWindow + time.Second)
	send()
	healthy("503 after the window expired")
	clock.advance(10 * time.Second)
	send()
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || h.ConsecutiveFails != 1 || !h.CooldownUntil.Equal(clock.at().Add(DefaultInitialBackoff)) {
		t.Fatalf("second 503 in the window must cool for 15s, got %+v", h)
	}
	if got := send(); got.Code != http.StatusServiceUnavailable || hits.Load() != 3 {
		t.Fatalf("cooling deployment was called: HTTP %d hits %d", got.Code, hits.Load())
	}

	// A half-open probe that fails cools again at once.
	clock.advance(DefaultInitialBackoff)
	send()
	if h := e.g.RouterHealth()["a"]; hits.Load() != 4 || h.State != HealthCooldown || h.ConsecutiveFails != 2 {
		t.Fatalf("failed probe must cool directly: hits %d health %+v", hits.Load(), h)
	}

	// A success clears the recorded failure.
	clock.advance(time.Hour)
	status.Store(http.StatusOK)
	send()
	status.Store(http.StatusBadGateway)
	send()
	status.Store(http.StatusOK)
	send()
	status.Store(http.StatusBadGateway)
	send()
	healthy("502, success, 502")

	// 429 keeps its own rule: the first one cools.
	status.Store(http.StatusTooManyRequests)
	send()
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || !h.CooldownUntil.Equal(clock.at().Add(40*time.Second)) {
		t.Fatalf("429 must cool on the first answer, got %+v", h)
	}
	if standby.Load() != 0 {
		t.Fatalf("a pinned request reached the standby route %d times", standby.Load())
	}
}

func TestSoleRouteNeverCoolsOnTransientFailure(t *testing.T) {
	t.Parallel()
	t.Run("one deployment", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		newHealthClock(e)
		var status atomic.Int32
		status.Store(http.StatusServiceUnavailable)
		hits := statusPool(t, e, "a", &status)
		for i := 1; i <= 3; i++ {
			if got := poolClientRequest(t, e, chatAPI); got.Code != http.StatusServiceUnavailable || hits.Load() != int32(i) {
				t.Fatalf("request %d did not reach the only route: HTTP %d hits %d", i, got.Code, hits.Load())
			}
			if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
				t.Fatalf("only route cooled after %d failures: %+v", i, h)
			}
		}
		status.Store(http.StatusTooManyRequests)
		poolClientRequest(t, e, chatAPI)
		if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown {
			t.Fatalf("429 must still cool the only route, got %+v", h)
		}
	})
	t.Run("other route already cooling", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		newHealthClock(e)
		var aStatus, bStatus atomic.Int32
		aStatus.Store(http.StatusTooManyRequests)
		bStatus.Store(http.StatusServiceUnavailable)
		statusPool(t, e, "a", &aStatus)
		_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(int(bStatus.Load()))
		})
		// a answers 429 and cools; the request fails over to b, which answers 503.
		poolClientRequest(t, e, chatAPI)
		if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown {
			t.Fatalf("a should cool after 429: %+v", h)
		}
		for i := 2; i <= 3; i++ {
			poolClientRequest(t, e, chatAPI)
			if h := e.g.RouterHealth()["b"]; h.State != HealthHealthy || bHits.Load() != int32(i) {
				t.Fatalf("last selectable route cooled: hits %d health %+v", bHits.Load(), h)
			}
		}
	})
}

// routerAttempt runs one attempt on ch through the router's health gate and
// finishes it with the given answer.
func routerAttempt(t *testing.T, e *env, ch Channel, status int, err error, retryAfter string) {
	t.Helper()
	finish, skip := e.g.router().acquireAttempt(e.g, candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision})
	if skip != nil {
		t.Fatalf("attempt on %s skipped: %+v", ch.ID, skip)
	}
	finish(status, err, retryAfter, false)
}

func TestSoleRouteExemptionKeepsPauseAnd429(t *testing.T) {
	t.Parallel()
	failure := errors.New("upstream answer")
	t.Run("half-open probe after 429 answers 503", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		clock := newHealthClock(e)
		a, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
		routerAttempt(t, e, a, http.StatusTooManyRequests, failure, "40")
		clock.advance(40 * time.Second)
		routerAttempt(t, e, a, http.StatusServiceUnavailable, failure, "")
		if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || h.ConsecutiveFails != 2 || !clock.at().Before(h.CooldownUntil) {
			t.Fatalf("a failed probe on the only route must still cool, got %+v", h)
		}
	})
	t.Run("half-open probe after a credential pause answers 503", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		clock := newHealthClock(e)
		a, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
		routerAttempt(t, e, a, http.StatusUnauthorized, failure, "")
		clock.advance(DefaultCredentialPause)
		routerAttempt(t, e, a, http.StatusServiceUnavailable, failure, "")
		if h := e.g.RouterHealth()["a"]; h.State == HealthHealthy || h.ConsecutiveFails != 2 || !clock.at().Before(h.CooldownUntil) {
			t.Fatalf("a failed probe after a credential pause must not clear it, got %+v", h)
		}
	})
	for _, tc := range []struct {
		name   string
		status int
		state  HealthState
		reason string
	}{
		{"429", http.StatusTooManyRequests, HealthCooldown, "rate_limited"},
		{"401", http.StatusUnauthorized, HealthCredentialPaused, upstreamHealthReason(http.StatusUnauthorized)},
	} {
		t.Run("503 in flight while another attempt got "+tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			newHealthClock(e)
			a, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
			rs := e.g.router()
			c := candidate{m: a.manifest(), deploymentID: a.ID, revision: a.Revision}
			first, skip := rs.acquireAttempt(e.g, c)
			second, skip2 := rs.acquireAttempt(e.g, c)
			if skip != nil || skip2 != nil {
				t.Fatalf("healthy route skipped: %+v %+v", skip, skip2)
			}
			first(tc.status, failure, "40", false)
			want := e.g.RouterHealth()["a"]
			second(http.StatusServiceUnavailable, failure, "", false)
			if h := e.g.RouterHealth()["a"]; h != want || h.State != tc.state || h.Reason != tc.reason {
				t.Fatalf("a later 503 changed the %s state: before %+v after %+v", tc.name, want, h)
			}
		})
	}
}

// A sibling counts only for the client protocols it can serve.
func TestSoleRouteCountsProtocolCompatibleSiblings(t *testing.T) {
	t.Parallel()
	e := setup(t)
	clock := newHealthClock(e)
	var status atomic.Int32
	status.Store(http.StatusServiceUnavailable)
	hits := statusPool(t, e, "a", &status)
	r, other := addPoolDeployment(t, e, "r", responsesAPI, 0, poolReply(responsesAPI))
	e.g.channels.mu.Lock()
	rows := slices.Clone(e.g.channels.rows)
	for i := range rows {
		if rows[i].ID == "r" {
			rows[i].Protocol = "embeddings-only"
		}
	}
	e.g.channels.rows = rows
	e.g.channels.mu.Unlock()
	for i := 1; i <= 3; i++ {
		if got := poolClientRequest(t, e, chatAPI); got.Code != http.StatusServiceUnavailable || hits.Load() != int32(i) {
			t.Fatalf("Chat request %d did not reach its only route: HTTP %d hits %d", i, got.Code, hits.Load())
		}
		if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
			t.Fatalf("a Responses-only sibling let the only Chat route cool after %d failures: %+v", i, h)
		}
	}
	if other.Load() != 0 {
		t.Fatalf("Chat requests reached the Responses-only route %d times", other.Load())
	}
	// Restore "r" to responsesAPI: with 4x4 protocol translation, "a" covers every protocol "r" serves, so "r" cools on the second failure.
	e.g.channels.mu.Lock()
	rows = slices.Clone(e.g.channels.rows)
	for i := range rows {
		if rows[i].ID == "r" {
			rows[i].Protocol = string(responsesAPI)
		}
	}
	e.g.channels.rows = rows
	e.g.channels.mu.Unlock()
	failure := errors.New("upstream answer")
	routerAttempt(t, e, r, http.StatusServiceUnavailable, failure, "")
	clock.advance(time.Second)
	routerAttempt(t, e, r, http.StatusServiceUnavailable, failure, "")
	if h := e.g.RouterHealth()["r"]; h.State != HealthCooldown || h.ConsecutiveFails != 1 {
		t.Fatalf("a route with a covering sibling must cool on the second failure, got %+v", h)
	}
}

// A disabled, removed or credential-paused sibling does not stand in for the
// failing route. Deployments have no archived state that routing reads, so an
// archived sibling is covered by the removed and disabled cases.
func TestSoleRouteIgnoresUnavailableSiblings(t *testing.T) {
	t.Parallel()
	failure := errors.New("upstream answer")
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, e *env, b Channel)
		sole  bool
	}{
		{"selectable sibling", func(*testing.T, *env, Channel) {}, false},
		{"disabled sibling", func(t *testing.T, e *env, b Channel) {
			b.Enabled = false
			if _, err := e.g.saveChannel(b, false); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"removed sibling", func(t *testing.T, e *env, b Channel) {
			e.g.channels.mu.Lock()
			defer e.g.channels.mu.Unlock()
			e.g.channels.rows = slices.DeleteFunc(slices.Clone(e.g.channels.rows), func(ch Channel) bool { return ch.ID == b.ID })
		}, true},
		{"credential-paused sibling", func(t *testing.T, e *env, b Channel) {
			routerAttempt(t, e, b, http.StatusUnauthorized, failure, "")
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			clock := newHealthClock(e)
			a, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
			b, _ := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
			tc.setup(t, e, b)
			for i := 1; i <= 3; i++ {
				if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy {
					if tc.sole {
						t.Fatalf("only route cooled after %d failures: %+v", i-1, h)
					}
					if i != 3 || h.State != HealthCooldown {
						t.Fatalf("route with a selectable sibling: %d failures gave %+v", i-1, h)
					}
					return
				}
				routerAttempt(t, e, a, http.StatusServiceUnavailable, failure, "")
				clock.advance(time.Second)
			}
			if !tc.sole {
				t.Fatalf("route with a selectable sibling never cooled: %+v", e.g.RouterHealth()["a"])
			}
		})
	}
}

// A 5xx and a connection failure count toward the same window.
func TestTransientFailureMixedKindsShareWindow(t *testing.T) {
	t.Parallel()
	e := setup(t)
	clock := newHealthClock(e)
	a, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
	routerAttempt(t, e, a, http.StatusServiceUnavailable, errors.New("upstream 503"), "")
	if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.ConsecutiveFails != 0 {
		t.Fatalf("first 503 must only be recorded, got %+v", h)
	}
	clock.advance(TransientFailureWindow - time.Second)
	routerAttempt(t, e, a, 0, model.ErrProviderNotReached, "")
	if h := e.g.RouterHealth()["a"]; h.State != HealthCooldown || h.ConsecutiveFails != 1 || !h.CooldownUntil.Equal(clock.at().Add(DefaultInitialBackoff)) {
		t.Fatalf("a connection failure after a 503 in the window must cool for 15s, got %+v", h)
	}
}
