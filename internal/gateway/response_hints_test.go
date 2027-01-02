package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func TestAccountRateLimitRetryAfter(t *testing.T) {
	g, h, admin := localAccountFixture(t)
	invite := func(email string) string {
		return issueLink(t, h, admin, "/admin/api/invites", `{"email":"`+email+`","group":"test-members"}`)
	}
	expectSetupStatus(t, redeemLink(h, "invite", invite("member@example.test"), setupPassword), 204)
	user, _, err := g.Access.SQLiteStore().LocalAccount(t.Context(), "member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	reset := issueLink(t, h, admin, "/admin/api/people/"+user+"/password-reset", "{}")
	other := invite("other@example.test")
	check := func(action string, w *httptest.ResponseRecorder, lo, hi int) {
		t.Helper()
		expectSetupStatus(t, w, http.StatusTooManyRequests)
		delay, err := strconv.Atoi(w.Header().Get("Retry-After"))
		if err != nil || delay < lo || delay > hi || !strings.Contains(w.Body.String(), `"try_later"`) {
			t.Errorf("%s: want try_later with Retry-After between %d and %d, got %q", action, lo, hi, w.Header().Get("Retry-After"))
		}
	}
	// Simulate admission pressure without making repeated requests.
	l := &g.setup.login
	l.work = make(chan struct{})
	check("invitation", redeemLink(h, "invite", other, setupPassword), 1, 1)
	check("reset", redeemLink(h, "reset", reset, setupPassword), 1, 1)
	check("busy", passwordRequest(h, "192.0.2.7:9", "", "member@example.test", setupPassword), 1, 1)
	l.sources["192.0.2.7"] = sourceLoginAttempts{count: 60, expires: time.Now().Add(time.Minute)}
	check("source window", passwordRequest(h, "192.0.2.7:9", "", "member@example.test", setupPassword), 2, 60)
	l.failures = map[loginPair]loginAttempts{{"member@example.test", "192.0.2.8"}: {retry: time.Now().Add(30 * time.Second)}}
	check("backoff", passwordRequest(h, "192.0.2.8:9", "", "member@example.test", setupPassword), 2, 30)
	l.work = make(chan struct{}, 4)
	for _, w := range []*httptest.ResponseRecorder{redeemLink(h, "invite", other, setupPassword), redeemLink(h, "reset", reset, setupPassword)} {
		expectSetupStatus(t, w, 204)
		if w.Header().Get("Retry-After") != "" {
			t.Error("successful response suggested a retry")
		}
	}
}
func TestMCPBodyErrorsCarryRequestID(t *testing.T) {
	e := setup(t)
	seen := map[string]bool{}
	for _, tc := range []struct {
		body   io.Reader
		status int
	}{
		{iotest.ErrReader(io.ErrUnexpectedEOF), http.StatusRequestTimeout},
		{strings.NewReader(strings.Repeat(" ", (4<<20)+1)), http.StatusRequestEntityTooLarge},
	} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", tc.body)
		r.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		id := w.Result().Header.Get("X-Tollarch-Request-Id")
		if w.Code != tc.status || id == "" || seen[id] {
			t.Errorf("MCP response %d, want %d with a distinct request ID", w.Code, tc.status)
		}
		seen[id] = true
	}
}
