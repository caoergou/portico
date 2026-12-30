package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
)

func passwordRequest(h http.Handler, remote, forwarded, email, password string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"email": email, "password": password})
	return setupRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.RemoteAddr = remote
		r.Header.Set("X-Forwarded-For", forwarded)
		h.ServeHTTP(w, r)
	}), "POST", "/auth/password/login", setupOrigin, string(body), nil)
}

func TestPasswordLoginSurvivesSingleSourceFlood(t *testing.T) {
	g, h, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 200)
	const floodSource = "192.0.2.1"
	l := &g.setup.login
	l.work = make(chan struct{}, 4)
	// One unrelated task and two same-source logins hold slots; one slot stays free.
	l.work <- struct{}{}
	defer func() { <-l.work }()
	for range 2 {
		if !l.reserveSource(floodSource, time.Now()) {
			t.Fatal("could not reserve a flood request")
		}
		l.work <- struct{}{}
		defer l.releaseSource(floodSource)
		defer func() { <-l.work }()
	}

	flood := func(i int) *httptest.ResponseRecorder {
		return passwordRequest(h, floodSource+":1000", "", fmt.Sprintf("missing-%d@example.test", i), "incorrect")
	}
	expectSetupStatus(t, flood(0), 429)
	start := make(chan struct{})
	done := make(chan *httptest.ResponseRecorder, 31)
	for i := 1; i < 32; i++ {
		go func() {
			<-start
			done <- flood(i)
		}()
	}
	close(start)
	good := passwordRequest(h, "192.0.2.2:2000", "", "admin@example.test", setupPassword)
	for range 31 {
		w := <-done
		if w.Code != 429 {
			t.Errorf("flood status = %d, want 429", w.Code)
		}
	}
	expectSetupStatus(t, good, 204)
}

func TestPasswordLoginFloodCompetesForRemainingSourceSlot(t *testing.T) {
	g, h, _ := localAccountFixture(t)
	const source = "192.0.2.1"
	l := &g.setup.login
	l.work = make(chan struct{}, 4)
	if !l.reserveSource(source, time.Now()) {
		t.Fatal("could not reserve the first flood request")
	}
	defer l.releaseSource(source)
	l.work <- struct{}{}
	defer func() { <-l.work }()

	const n = 16
	start, resume := make(chan struct{}), make(chan struct{})
	ready, done := make(chan struct{}, n), make(chan int, n)
	var requests sync.WaitGroup
	release := sync.OnceFunc(func() { close(resume) })
	defer requests.Wait()
	defer release()
	gated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(&loginAdmissionGate{Context: r.Context(), ready: ready, resume: resume}))
	})
	for i := range n {
		requests.Add(1)
		go func() {
			defer requests.Done()
			<-start
			done <- passwordRequest(gated, source+":1000", "", fmt.Sprintf("missing-%d@example.test", i), "incorrect").Code
		}()
	}
	close(start)
	admitted := 0
	for range n {
		select {
		case <-ready:
			admitted++
		case status := <-done:
			if status != 429 {
				t.Errorf("rejected flood request returned %d, want 429", status)
			}
		}
	}
	l.mu.Lock()
	inFlight := l.sources[source].inFlight
	l.mu.Unlock()
	if admitted != 1 || inFlight != 2 {
		t.Fatalf("flood requests reached admission: %d, same-source in-flight: %d; want 1 and 2", admitted, inFlight)
	}
	good := passwordRequest(h, "192.0.2.2:2000", "", "admin@example.test", setupPassword)
	expectSetupStatus(t, good, 204)
	release()
	if status := <-done; status != 401 {
		t.Fatalf("admitted flood request returned %d, want 401", status)
	}
}

func TestPasswordSourceReservesAtMostTwoWorkers(t *testing.T) {
	var l loginLimit
	now := time.Now()
	if !l.reserveSource("one", now) || !l.reserveSource("one", now) || l.reserveSource("one", now) {
		t.Fatal("one source can reserve more than two workers")
	}
	if !l.reserveSource("two", now) {
		t.Fatal("the other source cannot reserve a worker")
	}
	l.releaseSource("one")
	if !l.reserveSource("one", now) {
		t.Fatal("released reservation was not reusable")
	}
}

func TestPasswordLoginSharedProxySource(t *testing.T) {
	g, h, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 200)
	l := &g.setup.login
	for range 60 {
		if !l.reserveSource("192.0.2.10", time.Now()) {
			t.Fatal("source limit reached early")
		}
		l.releaseSource("192.0.2.10")
	}
	for i := range 2 {
		expectSetupStatus(t, passwordRequest(h, fmt.Sprintf("192.0.2.10:%d", 2000+i), fmt.Sprintf("198.51.100.%d", i+1), "admin@example.test", setupPassword), 429)
	}
	expectSetupStatus(t, passwordRequest(h, "192.0.2.11:2000", "198.51.100.1", "admin@example.test", setupPassword), 204)
}

func TestPasswordWorkerWaitsForSlotAndRespectsCancellation(t *testing.T) {
	l := loginLimit{work: make(chan struct{}, 1)}
	l.work <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := l.admit(ctx, loginPair{}, time.Now()); ok {
		t.Fatal("admitted cancelled request")
	}
	time.AfterFunc(20*time.Millisecond, func() { <-l.work })
	release, ok := l.admit(context.Background(), loginPair{}, time.Now())
	if !ok {
		t.Fatal("did not wait for worker slot")
	}
	release()
}

func localAccountFixture(t *testing.T) (*Gateway, http.Handler, *http.Cookie) {
	t.Helper()
	g, h, _, token := setupFixture(t)
	g.Cfg.Groups["test-members"] = config.Group{Allow: []string{"model:fixture/*"}}
	w := setupSubmit(h, token, setupOrigin)
	expectSetupStatus(t, w, 200)
	return g, h, w.Result().Cookies()[0]
}

func issueLink(t *testing.T, h http.Handler, admin *http.Cookie, path, body string) string {
	t.Helper()
	w := setupRequest(h, "POST", path, setupOrigin, body, admin)
	expectSetupStatus(t, w, 201)
	var result struct{ URL string }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	link, err := url.Parse(result.URL)
	if err != nil || link.Fragment == "" || strings.Contains(link.Path, link.Fragment) {
		t.Fatal("missing private link fragment")
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("link response can be cached")
	}
	expectSetupStatus(t, setupRequest(h, "GET", link.Path, "", "", nil), 200)
	return link.Fragment
}

func redeemLink(h http.Handler, kind, token, password string) *httptest.ResponseRecorder {
	path := "/auth/invite/accept"
	if kind == "reset" {
		path = "/auth/password/reset"
	}
	b, _ := json.Marshal(map[string]string{"token": token, "password": password})
	return setupRequest(h, "POST", path, setupOrigin, string(b), nil)
}

func TestSetupPageImageCSP(t *testing.T) {
	_, h, _, _ := setupFixture(t)
	page := setupRequest(h, "GET", "/setup", setupOrigin, "", nil)
	expectSetupStatus(t, page, 200)
	if !strings.Contains(page.Header().Get("Content-Security-Policy"), "img-src 'self' data:;") {
		t.Fatal("setup page must allow its bundled and embedded icons")
	}
}

func TestAuth1InviteFlow(t *testing.T) {
	g, h, admin := localAccountFixture(t)
	page := setupRequest(h, "GET", "/invite/accept", setupOrigin, "", nil)
	expectSetupStatus(t, page, 200)
	if !strings.Contains(page.Header().Get("Content-Security-Policy"), "img-src 'self' data:;") {
		t.Fatal("invite page must allow its bundled and embedded icons")
	}
	const path = "/admin/api/invites"
	const input = `{"email":"invitee@example.test","group":"test-members"}`
	expectSetupStatus(t, setupRequest(h, "POST", path, setupOrigin, input, nil), 401)
	expectSetupStatus(t, setupRequest(h, "POST", path, setupOrigin, `{"email":"invitee@example.test","group":"tollarch-local-admin"}`, admin), 400)
	expired := issueLink(t, h, admin, path, input)
	db := g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`UPDATE account_tokens SET expires=0 WHERE digest=?`, accountDigest(expired)); err != nil {
		t.Fatal(err)
	}
	expectSetupStatus(t, redeemLink(h, "invite", expired, setupPassword), 404)
	token := issueLink(t, h, admin, path, input)
	prior := token
	token = issueLink(t, h, admin, path, input)
	expectSetupStatus(t, redeemLink(h, "invite", prior, setupPassword), 404)
	expectSetupStatus(t, redeemLink(h, "invite", token, "short"), 400)
	status := accountStatus(t, h, token, "invite")
	if len(status) != 2 || status["email"] != "invitee@example.test" || status["group"] != "test-members" {
		t.Fatal("unexpected invite status fields")
	}
	var stored string
	var expires int64
	if err := db.QueryRow(`SELECT digest,expires FROM account_tokens WHERE kind='invite'`).Scan(&stored, &expires); err != nil || stored == token || stored != accountDigest(token) || time.Until(time.Unix(expires, 0)) < 7*24*time.Hour-time.Minute {
		t.Fatal("invite storage or lifetime is incorrect")
	}
	expectSetupStatus(t, redeemLink(h, "reset", token, setupPassword), 404)
	expectSetupStatus(t, redeemLink(h, "invite", token, setupPassword), 204)
	expectSetupStatus(t, redeemLink(h, "invite", token, setupPassword), 404)
	expectSetupStatus(t, setupRequest(h, "POST", path, setupOrigin, input, admin), 409)
	var issued, rejected int
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action='account.invite.issue' AND auth_method='oidc_session'`).Scan(&issued); err != nil || issued != 3 {
		t.Fatal("expected exactly one audit row per issuance")
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM audit_events WHERE action='account.invite.redeem'`).Scan(&rejected); err != nil || rejected != 1 {
		t.Fatal("expected exactly one audit row for successful redemption")
	}
	w := passwordRequest(h, "192.0.2.4:1", "", "invitee@example.test", setupPassword)
	expectSetupStatus(t, w, 204)
	member := w.Result().Cookies()[0]
	expectSetupStatus(t, setupRequest(h, "POST", path, setupOrigin, input, member), 403)
	subject, _, err := g.Access.SQLiteStore().LocalAccount(context.Background(), "invitee@example.test")
	if err != nil {
		t.Fatal(err)
	}
	p, err := g.Access.PrincipalFor(subject)
	if err != nil || p.Admin || !g.Access.Entitled(p, "model:fixture/demo") {
		t.Fatal("invited member did not receive the selected group")
	}
}

func TestAuth1ResetAndDisable(t *testing.T) {
	g, h, admin := localAccountFixture(t)
	token := issueLink(t, h, admin, "/admin/api/invites", `{"email":"member@example.test","group":"test-members"}`)
	expectSetupStatus(t, redeemLink(h, "invite", token, setupPassword), 204)
	login := func(password string) *httptest.ResponseRecorder {
		return passwordRequest(h, "192.0.2.7:9", "", "member@example.test", password)
	}
	w := login(setupPassword)
	expectSetupStatus(t, w, 204)
	old := w.Result().Cookies()[0]
	user, _, err := g.Access.SQLiteStore().LocalAccount(context.Background(), "member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	person := "/admin/api/people/" + user
	resetPath := person + "/password-reset"
	expectSetupStatus(t, setupRequest(h, "POST", resetPath, setupOrigin, "{}", nil), 401)
	expectSetupStatus(t, setupRequest(h, "POST", resetPath, setupOrigin, "{}", old), 403)
	key, _, err := g.Access.CreateKey(user, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	bearer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+key)
		h.ServeHTTP(w, r)
	})
	expectSetupStatus(t, setupRequest(bearer, "POST", resetPath, setupOrigin, "{}", nil), 403)
	reset := issueLink(t, h, admin, person+"/password-reset", "{}")
	info := accountStatus(t, h, reset, "reset")
	if len(info) != 1 || info["email"] != "member@example.test" {
		t.Fatal("unexpected reset status fields")
	}
	expectSetupStatus(t, redeemLink(h, "reset", reset, "too-short"), 400)
	const replacement = "fixture replacement password"
	expectSetupStatus(t, redeemLink(h, "reset", reset, replacement), 204)
	expectSetupStatus(t, redeemLink(h, "reset", reset, replacement), 404)
	expectSetupStatus(t, setupRequest(h, "GET", "/portal/api/me", "", "", old), 401)
	expectSetupStatus(t, login(setupPassword), 401)
	w = login(replacement)
	expectSetupStatus(t, w, 204)
	fresh := w.Result().Cookies()[0]
	if _, err := g.Access.Authenticate(key); err != nil {
		t.Fatal("reset invalidated a personal key")
	}
	pending := issueLink(t, h, admin, person+"/password-reset", "{}")
	expectSetupStatus(t, setupRequest(h, "POST", person+"/offboard", setupOrigin, "{}", admin), 200)
	expectSetupStatus(t, setupRequest(h, "POST", resetPath, setupOrigin, "{}", admin), 404)
	expectSetupStatus(t, setupRequest(h, "GET", "/portal/api/me", "", "", fresh), 401)
	if _, err := g.Access.Authenticate(key); err == nil {
		t.Fatal("disabled key remained authorized")
	}
	expectSetupStatus(t, setupRequest(h, "POST", person+"/restore", setupOrigin, "{}", admin), 200)
	expectSetupStatus(t, setupRequest(h, "GET", "/portal/api/me", "", "", fresh), 401)
	expectSetupStatus(t, redeemLink(h, "reset", pending, replacement), 404)
	if _, err := g.Access.Authenticate(key); err == nil {
		t.Fatal("revoked key revived")
	}
	expectSetupStatus(t, login(replacement), 204)
}

func accountStatus(t *testing.T, h http.Handler, token, kind string) map[string]string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"token": token, "kind": kind})
	w := setupRequest(h, "POST", "/auth/account-link/status", setupOrigin, string(body), nil)
	expectSetupStatus(t, w, 200)
	var data map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAuth1SourceTableEvictsOldestIdleIPv6(t *testing.T) {
	var l loginLimit
	now := time.Now()
	for i := range 4096 {
		source := requestPeer(fmt.Sprintf("[2001:db8:%x::1]:1000", i))
		if !l.reserveSource(source, now.Add(time.Duration(i)*time.Nanosecond)) {
			t.Fatal("distinct source rejected", i)
		}
		l.releaseSource(source)
	}
	if !l.reserveSource(requestPeer("[2001:db8:1000::1]:1000"), now.Add(time.Millisecond)) {
		t.Fatal("full table blocked new source")
	}
	if _, exists := l.sources["2001:db8::/64"]; exists || len(l.sources) != 4096 {
		t.Fatal("did not evict oldest idle source")
	}
}

func TestAuth1OneIPv6SubnetSharesAllowance(t *testing.T) {
	var l loginLimit
	now := time.Now()
	for i := range 4096 {
		source := requestPeer(fmt.Sprintf("[2001:db8::%x]:1000", i+1))
		if allowed := l.reserveSource(source, now); allowed != (i < 60) {
			t.Fatal("unexpected allowance for same subnet", i)
		}
		if i < 60 {
			l.releaseSource(source)
		}
	}
	if len(l.sources) != 1 || requestPeer("[::ffff:192.0.2.2]:80") != "192.0.2.2" || requestPeer("invalid") != "" {
		t.Fatal("incorrect source normalization")
	}
}

type loginAdmissionGate struct {
	context.Context
	once   sync.Once
	ready  chan<- struct{}
	resume <-chan struct{}
}

func (c *loginAdmissionGate) Err() error {
	// admit checks for cancellation after reserving the source and before timing a worker slot.
	c.once.Do(func() {
		c.ready <- struct{}{}
		<-c.resume
	})
	return c.Context.Err()
}

func TestAuth1ThirdConcurrentLoginFromSourceIsRejected(t *testing.T) {
	g, h, _ := localAccountFixture(t)
	g.setup.login.work = make(chan struct{}, 2)
	ready := make(chan struct{}, 2)
	resume := make(chan struct{})
	done := make(chan int, 2)
	var requests sync.WaitGroup
	release := sync.OnceFunc(func() { close(resume) })
	defer requests.Wait()
	defer release()
	gated := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(&loginAdmissionGate{Context: r.Context(), ready: ready, resume: resume}))
	})
	for i := range 2 {
		requests.Add(1)
		go func() {
			defer requests.Done()
			done <- passwordRequest(gated, fmt.Sprintf("[2001:db8::%d]:1", i+1), "", "admin@example.test", setupPassword).Code
		}()
	}
	for range 2 {
		select {
		case <-ready:
		case status := <-done:
			t.Fatalf("request returned %d before reaching worker admission", status)
		}
	}
	w := passwordRequest(h, "[2001:db8::3]:1", "", "admin@example.test", setupPassword)
	expectSetupStatus(t, w, 429)
	release()
	if a, b := <-done, <-done; a != 204 || b != 204 {
		t.Fatalf("reserved requests: %d and %d", a, b)
	}
}

func TestAuth1SessionSignaturePrecedesVersionLookup(t *testing.T) {
	m := auth.NewLocalSession("https://localhost", strings.Repeat("f", 32))
	calls := 0
	current := ""
	m.UseSessions(func(context.Context, string, string) (string, time.Time, error) {
		calls++
		return current, time.Time{}, nil
	})
	w := httptest.NewRecorder()
	m.IssueSession(w, auth.Session{User: "legacy|subject", ExpiresAt: time.Now().Add(time.Hour)})
	old := w.Result().Cookies()[0]
	w = httptest.NewRecorder()
	m.IssueSession(w, auth.Session{User: "local:member", Version: "version-one", ExpiresAt: time.Now().Add(time.Hour)})
	valid := w.Result().Cookies()[0]
	request := func(cookie *http.Cookie) string {
		r := httptest.NewRequest("GET", "https://localhost/", nil)
		r.AddCookie(cookie)
		return m.SessionUser(r)
	}
	if request(old) != "legacy|subject" {
		t.Fatal("legacy cookie failed")
	}
	current = "version-one"
	if request(valid) != "local:member" || request(old) != "" {
		t.Fatal("session generation not respected")
	}
	payload, sig, _ := strings.Cut(valid.Value, ".")
	raw, _ := base64.RawURLEncoding.DecodeString(payload)
	forged := *valid
	forged.Value = base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(raw), "local:member", "local:other", 1))) + "." + sig
	calls = 0
	if request(&forged) != "" || calls != 0 {
		t.Fatal("forged cookie reached session lookup")
	}
}

func TestInviteDisplayNameDynamicGroupAndAutoSession(t *testing.T) {
	g, h, admin := localAccountFixture(t)
	// 1. Dynamically create a new group via /admin/api/budget-pools/qa-team and verify GroupList + invite accept it.
	createGroup := setupRequest(h, "PUT", "/admin/api/budget-pools/qa-team", setupOrigin, `{"name":"QA Team"}`, admin)
	expectSetupStatus(t, createGroup, 200)
	if !g.Access.IsKnownGroup("qa-team") {
		t.Fatal("expected dynamically created qa-team to be a known group")
	}

	// 2. Issue invite with admin-supplied display name into dynamically created group.
	token := issueLink(t, h, admin, "/admin/api/invites", `{"email":"bob@example.test","group":"qa-team","name":"Bob Invited"}`)
	status := accountStatus(t, h, token, "invite")
	if status["email"] != "bob@example.test" || status["group"] != "qa-team" || status["name"] != "Bob Invited" || status["group_label"] != "QA Team" {
		t.Fatalf("unexpected invite status fields: %+v", status)
	}

	// 3. Redeem invite with invitee-edited display name and confirm immediate browser session cookie + persisted principal name.
	body := fmt.Sprintf(`{"token":%q,"password":%q,"name":"Bob Builder"}`, token, setupPassword)
	redeem := setupRequest(h, "POST", "/auth/invite/accept", setupOrigin, body, nil)
	expectSetupStatus(t, redeem, 204)
	cookies := redeem.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected /auth/invite/accept to set a session cookie so the invitee is signed straight in")
	}

	me := setupRequest(h, "GET", "/portal/api/me", "", "", cookies[0])
	expectSetupStatus(t, me, 200)
	var mePayload struct {
		Principal struct {
			User   string   `json:"user"`
			Name   string   `json:"name"`
			Email  string   `json:"email"`
			Groups []string `json:"groups"`
		} `json:"principal"`
	}
	if err := json.Unmarshal(me.Body.Bytes(), &mePayload); err != nil {
		t.Fatalf("decode /portal/api/me: %v", err)
	}
	if mePayload.Principal.Name != "Bob Builder" || mePayload.Principal.Email != "bob@example.test" {
		t.Fatalf("unexpected principal after invite accept: %+v", mePayload.Principal)
	}
}
