package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

type limitsReply struct {
	Revision int64         `json:"revision"`
	Limits   []quota.Limit `json:"limits"` // nil for null
	Paused   bool          `json:"paused"`
}

func limitsDocument(t *testing.T, e *env, method, path, body string) limitsReply {
	t.Helper()
	raw := limitsRequest(t, e, method, path, "alice", "", body, 200).Body.Bytes()
	var out limitsReply
	if err := json.Unmarshal(raw, &out); err != nil || !strings.Contains(string(raw), `"paused"`) {
		t.Fatalf("%s %s: %s, %v", method, path, raw, err)
	}
	return out
}

func setPause(t *testing.T, e *env, path string, revision int64, paused bool) limitsReply {
	t.Helper()
	return limitsDocument(t, e, "PUT", path+"/pause", fmt.Sprintf(`{"revision":%d,"paused":%t}`, revision, paused))
}

func storedDocument(t *testing.T, e *env, kind, target string) (raw string) {
	t.Helper()
	if err := e.g.Access.SQLiteStore().DB().QueryRow(rebindFor(e, `SELECT value FROM quota_settings WHERE kind=? AND target=?`), kind, target).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}

func storeOldDocument(t *testing.T, e *env, kind, target, value string) {
	t.Helper()
	if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `INSERT INTO quota_settings(kind,target,revision,value) VALUES(?,?,1,?)`), kind, target, value); err != nil {
		t.Fatal(err)
	}
}

// previousVersionRefuses reads a stored document as the version before the pause did:
// a plain list of limits, without the field it does not know.
func previousVersionRefuses(t *testing.T, raw string) bool {
	t.Helper()
	var limits []struct {
		Currency  string       `json:"currency"`
		Period    quota.Period `json:"period"`
		Amount    int64        `json:"amount"`
		Unlimited bool         `json:"unlimited,omitempty"`
	}
	if err := json.Unmarshal([]byte(raw), &limits); err != nil {
		t.Fatalf("the previous version cannot read %s: %v", raw, err)
	}
	var person []quota.Limit
	for _, l := range limits {
		person = append(person, quota.Limit{Currency: l.Currency, Period: l.Period, Amount: l.Amount, Unlimited: l.Unlimited})
	}
	return slices.ContainsFunc(quota.Effective(nil, nil, person), func(l quota.Limit) bool { return l.Amount == 0 })
}

func auditOf(t *testing.T, e *env, target string) []access.AuditEvent {
	t.Helper()
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{TargetID: target, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestPauseKeepsThePersonalPolicy(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.125},"display_currency":"CNY"}}`, 200)
		for _, tc := range []struct{ user, key, limits, before, after string }{
			{"bob", "kb", `[]`, limitNone, limitNone},
			{"dan", "kd", `[{"currency":"USD","period":"daily","amount":5000000},{"currency":"CNY","period":"monthly","amount":50000000}]`, limitOK, limitOK},
			{"alice", "ka", `[{"currency":"","period":"daily","amount":0,"unlimited":true},{"currency":"","period":"weekly","amount":0,"unlimited":true},{"currency":"","period":"monthly","amount":0,"unlimited":true}]`, limitExempt, limitExempt},
		} {
			path := limitsMember + tc.user
			state := func() string { people, _ := listMembers(t, e); return people[tc.user].LimitState }
			saved := limitsDocument(t, e, "PUT", path, `{"revision":0,"limits":`+tc.limits+`}`)
			raw := storedDocument(t, e, quotaMember, tc.user)
			if saved.Paused || raw != tc.limits || previousVersionRefuses(t, raw) || state() != tc.before {
				t.Fatalf("%s before the pause: %+v, stored %s, state %s", tc.user, saved, raw, state())
			}

			paused := setPause(t, e, path, 1, true)
			if got := limitsDocument(t, e, "GET", path, ""); !paused.Paused || !got.Paused || got.Revision != 2 || !slices.Equal(got.Limits, saved.Limits) || got.Limits == nil {
				t.Fatalf("%s paused: %+v", tc.user, got)
			}
			if raw := storedDocument(t, e, quotaMember, tc.user); !previousVersionRefuses(t, raw) {
				t.Fatalf("%s: the previous version admits a paused member: %s", tc.user, raw)
			}
			if state() != limitPaused {
				t.Fatalf("%s: state %s while paused", tc.user, state())
			}
			readActionable(t, limitsRequest(t, e, "POST", "/v1/chat/completions", "", tc.key, limitsChat, 402), 402, "budget_exhausted")

			resumed := setPause(t, e, path, 2, false)
			if resumed.Paused || !slices.Equal(resumed.Limits, saved.Limits) || storedDocument(t, e, quotaMember, tc.user) != raw || state() != tc.after {
				t.Fatalf("%s resumed: %+v, stored %s", tc.user, resumed, storedDocument(t, e, quotaMember, tc.user))
			}
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", tc.key, limitsChat, 200)

			events := auditOf(t, e, tc.user)
			if len(events) != 3 || events[0].Action != "quota.spending.resume" || events[1].Action != "quota.spending.pause" || len(events[1].Changes) != 1 ||
				events[1].Changes[0] != (access.AuditChange{Field: "spending_paused", From: "false", To: "true"}) || events[1].Actor != "alice" {
				t.Fatalf("%s audit: %+v", tc.user, events)
			}
		}
	})
}

// Whatever the periods, currencies and levels are, a pause leaves every limit
// that applied at most as wide, or refuses. Without a rate, groups in different
// currencies apply together because none is known to be the highest. A paused
// group is known to be the lowest, so there the other group applies alone.
// TestPauseNeverWidensAConvertedLimit compares such groups at a rate.
func TestPauseNeverWidensALimit(t *testing.T) {
	amount := func(p quota.Period, currency string, amount int64) quota.Limit {
		return quota.Limit{Period: p, Currency: currency, Amount: amount}
	}
	free := func(p quota.Period) quota.Limit { return quota.Limit{Period: p, Unlimited: true} }
	day, week, month := quota.Daily, quota.Weekly, quota.Monthly
	amounts := [][]quota.Limit{
		{}, {amount(month, "USD", 300)}, {amount(month, "CNY", 300)}, {amount(day, "USD", 100)},
		{amount(day, "USD", 100), amount(month, "USD", 300)}, {amount(day, "CNY", 50), amount(week, "USD", 200)},
		{amount(month, "USD", 100), amount(month, "CNY", 900), amount(week, "CNY", 70)},
		{amount(day, "USD", 900), amount(week, "USD", 900), amount(month, "USD", 900)},
	}
	personal := append(slices.Clone(amounts), []quota.Limit{free(month)}, []quota.Limit{free(day), amount(month, "USD", 50)}, []quota.Limit{free(day), free(week), free(month)})
	sourced := func(group string, limits []quota.Limit) (out []quota.Limit) {
		for _, l := range limits {
			l.Source = group
			out = append(out, l)
		}
		return out
	}
	refuses := func(limits []quota.Limit) bool { return slices.ContainsFunc(limits, isZeroLimit) }
	check := func(what string, before, after []quota.Limit) {
		if refuses(after) {
			return
		}
		for _, l := range before {
			if !slices.ContainsFunc(after, func(a quota.Limit) bool {
				return a.Period == l.Period && (a.Currency == l.Currency && a.Amount <= l.Amount ||
					a.Currency != l.Currency && l.Source == "a" && a.Source == "b")
			}) {
				t.Fatalf("%s: %+v no longer applies: before %+v, after %+v", what, l, before, after)
			}
		}
	}
	paused := func(kind string, limits []quota.Limit) []quota.Limit {
		return newLimitsDoc(kind, limits).pause().enforced
	}
	for _, person := range personal {
		for _, first := range amounts {
			for _, second := range amounts {
				for _, everyone := range amounts {
					groups := append(sourced("a", first), sourced("b", second)...)
					before := quota.Effective(nil, groups, person, everyone...)
					check("group", before, quota.Effective(nil, append(sourced("a", paused(quotaGroup, first)), sourced("b", second)...), person, everyone...))
					if !refuses(quota.Effective(nil, groups, paused(quotaMember, person), everyone...)) {
						t.Fatalf("a paused member is admitted: %+v", person)
					}
				}
			}
		}
	}
}

func TestPausedGroupStillRefusesWhoWasRefused(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":100},{"period":"monthly","currency":"USD","amount":300}]}`, 200)
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 50_000_000), 200)
		seedLimitSpend(t, e, "bob", time.Now(), 100)
		for _, step := range []string{"used up", "paused"} {
			if step == "paused" {
				setPause(t, e, limitsGroup+"eng", 1, true)
			}
			readActionable(t, limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402), 402, "budget_exhausted")
		}
	})
}

// A group that follows the configuration file follows it again after a pause.
func TestResumedGroupFollowsTheConfiguration(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		budget := func(group string, usd float64) {
			g := e.g.Cfg.Groups[group]
			g.Budget = map[string]float64{"USD": usd}
			e.g.Cfg.Groups[group] = g
		}
		for i, group := range []string{"frugal", "eng"} { // with and without a budget in the file
			before := limitsDocument(t, e, "GET", limitsGroup+group, "")
			setPause(t, e, limitsGroup+group, 0, true)
			resumed := setPause(t, e, limitsGroup+group, 1, false)
			if resumed.Revision != 2 || !slices.Equal(resumed.Limits, before.Limits) || resumed.Limits == nil {
				t.Fatalf("%s resumed: %+v, want %+v", group, resumed, before)
			}
			raw := storedDocument(t, e, quotaGroup, group)
			// The very bytes that the previous version wrote for these limits.
			if want := map[string]string{"frugal": `[{"currency":"USD","period":"monthly","amount":110}]`, "eng": `[]`}[group]; raw != want {
				t.Fatalf("%s is stored as %s, want %s", group, raw, want)
			}
			var old []quota.Limit
			if err := json.Unmarshal([]byte(raw), &old); err != nil || !slices.Equal(old, before.Limits) || previousVersionRefuses(t, raw) {
				t.Fatalf("%s: the previous version reads %s", group, raw)
			}
			budget(group, float64(7+i))
			if got := limitsDocument(t, e, "GET", limitsGroup+group, ""); len(got.Limits) != 1 || got.Limits[0].Amount != int64(7+i)*1_000_000 {
				t.Fatalf("%s ignores the file after a pause: %+v", group, got)
			}
			// Paused again, it returns to the file as it is by then.
			setPause(t, e, limitsGroup+group, 2, true)
			budget(group, 9)
			if got := setPause(t, e, limitsGroup+group, 3, false); got.Limits[0].Amount != 9_000_000 {
				t.Fatalf("%s after the second pause: %+v", group, got)
			}
			// Limits saved during a pause replace the file, as they do without one.
			setPause(t, e, limitsGroup+group, 4, true)
			limitsDocument(t, e, "PUT", limitsGroup+group, monthly(5, 1_000_000))
			setPause(t, e, limitsGroup+group, 6, false)
			budget(group, 11)
			if got := limitsDocument(t, e, "GET", limitsGroup+group, ""); got.Limits[0].Amount != 1_000_000 {
				t.Fatalf("%s lost its own limits: %+v", group, got)
			}
		}
	})
}

// The display currency can lose its rate. A paused member is still told that spending is blocked.
func TestPauseDoesNotDependOnAnExchangeRate(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.125},"display_currency":"CNY"}}`, 200)
		setPause(t, e, limitsMember+"bob", 0, true)
		seedLimitSpend(t, e, "bob", time.Now(), 5)
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":1,"settings":{"timezone":"UTC","exchange_rates":{},"display_currency":"USD"}}`, 200)
		readActionable(t, limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402), 402, "budget_exhausted")
	})
}

func TestPauseKeepsTheGroupDefault(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		// The default of this group comes from the configuration file.
		before := limitsDocument(t, e, "GET", limitsGroup+"frugal", "")
		if before.Revision != 0 || len(before.Limits) != 1 {
			t.Fatalf("configured default: %+v", before)
		}
		setPause(t, e, limitsGroup+"frugal", 0, true)
		if raw := storedDocument(t, e, quotaGroup, "frugal"); !previousVersionRefuses(t, raw) {
			t.Fatalf("the previous version admits a paused group: %s", raw)
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kd", limitsChat, 402)
		var listed struct {
			Groups []struct {
				Name   string        `json:"name"`
				Limits []quota.Limit `json:"limits"`
				Paused bool          `json:"limits_paused"`
			} `json:"groups"`
		}
		if err := json.Unmarshal(limitsResponse(e, "GET", "/admin/api/entitlements", "alice", "", "").Body.Bytes(), &listed); err != nil {
			t.Fatal(err)
		}
		for _, g := range listed.Groups {
			if g.Paused != (g.Name == "frugal") || g.Name == "frugal" && !slices.Equal(g.Limits, before.Limits) {
				t.Fatalf("listed group: %+v", g)
			}
		}
		if after := setPause(t, e, limitsGroup+"frugal", 1, false); after.Paused || !slices.Equal(after.Limits, before.Limits) {
			t.Fatalf("resumed: %+v", after)
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kd", limitsChat, 200)
	})
}

func TestSavingLimitsWhilePausedDoesNotResume(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		path := limitsMember + "bob"
		limitsDocument(t, e, "PUT", path, monthly(0, 50_000_000))
		setPause(t, e, path, 1, true)
		saved := limitsDocument(t, e, "PUT", path, monthly(2, 75_000_000))
		if !saved.Paused || saved.Revision != 3 || saved.Limits[0].Amount != 75_000_000 {
			t.Fatalf("saved while paused: %+v", saved)
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
		if c := auditOf(t, e, "bob")[0].Changes; len(c) != 1 || c[0].From != "USD 50" || c[0].To != "USD 75" {
			t.Fatalf("audit of the save: %+v", c)
		}
		// An administrator who still sees the page from before that save cannot resume the old amount.
		for _, stale := range []string{`{"revision":2,"paused":false}`, `{"revision":2,"paused":true}`} {
			readActionable(t, limitsRequest(t, e, "PUT", path+"/pause", "alice", "", stale, 409), 409, "conflict")
		}
		// A stale save is a conflict, whatever is wrong with its limits.
		for _, stale := range []string{monthly(2, 0), `{"revision":2,"limits":[{"period":"monthly","currency":"EUR","amount":1}]}`} {
			readActionable(t, limitsRequest(t, e, "PUT", path, "alice", "", stale, 409), 409, "conflict")
		}
		// Pausing again changes and records nothing, and a zero cannot replace the kept limits.
		if again := setPause(t, e, path, 3, true); again.Revision != 3 || again.Limits[0].Amount != 75_000_000 {
			t.Fatalf("paused twice: %+v", again)
		}
		limitsRequest(t, e, "PUT", path, "alice", "", monthly(3, 0), 400)
		if n := len(auditOf(t, e, "bob")); n != 3 {
			t.Fatalf("%d audit records, want 3", n)
		}
		if resumed := setPause(t, e, path, 3, false); resumed.Paused || resumed.Limits[0].Amount != 75_000_000 {
			t.Fatalf("resumed: %+v", resumed)
		}
		// A save from the paused page after the resume is stale too.
		limitsRequest(t, e, "PUT", path, "alice", "", monthly(3, 1), 409)
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 200)
	})
}

func TestOldPauseNeedsAReview(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		for _, tc := range []struct{ kind, target, path string }{{quotaGroup, "eng", limitsGroup + "eng"}, {quotaMember, "bob", limitsMember + "bob"}} {
			storeOldDocument(t, e, tc.kind, tc.target, `[{"currency":"USD","period":"monthly","amount":0}]`)
			if got := limitsDocument(t, e, "GET", tc.path, ""); !got.Paused || got.Limits != nil || got.Revision != 1 {
				t.Fatalf("old pause: %+v", got)
			}
			refused := limitsRequest(t, e, "PUT", tc.path+"/pause", "alice", "", `{"revision":1,"paused":false}`, 400)
			if !strings.Contains(refused.Body.String(), "not known") {
				t.Fatalf("resume without the limits: %s", refused.Body)
			}
			reviewed := limitsDocument(t, e, "PUT", tc.path, monthly(1, 20_000_000))
			if !reviewed.Paused || len(reviewed.Limits) != 1 {
				t.Fatalf("reviewed: %+v", reviewed)
			}
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
			if c := auditOf(t, e, tc.target)[0].Changes; len(c) != 1 || c[0].From != "USD 0" || c[0].To != "USD 20" {
				t.Fatalf("audit: %+v", c)
			}
			if got := setPause(t, e, tc.path, 2, false); got.Paused || got.Limits[0].Amount != 20_000_000 {
				t.Fatalf("resumed: %+v", got)
			}
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 200)
	})
}

// Every credential of rule S6, and a session beside each key header, in every profile.
func TestMemberLimitRoutesAdmitOnlyAdminSessions(t *testing.T) {
	for _, profile := range []string{"selfhost", ""} {
		t.Run("profile="+profile, func(t *testing.T) { checkMemberLimitRoutes(t, profile) })
	}
}

func checkMemberLimitRoutes(t *testing.T, profile string) {
	t.Helper()
	e := limitsFixture(t)
	e.g.Cfg.Profile = profile
	own, _, err := e.g.Access.CreateKey("alice", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range []struct{ method, path, body string }{
		{"PUT", limitsMember + "bob/pause", `{"revision":0,"paused":true}`},
		{"PUT", limitsGroup + "eng/pause", `{"revision":0,"paused":true}`},
		{"GET", limitsMember + "bob/policy", ""},
		{"GET", limitsMember + "bob/policy?limits=[]", ""},
	} {
		for _, c := range []struct {
			name, session, header, value string
			want                         int
		}{
			{"anonymous", "", "", "", 401},
			{"member session", "bob", "", "", 403},
			{"member key", "", "Authorization", "Bearer kb", 403},
			{"administrator's key", "", "Authorization", "Bearer " + own, 403},
			{"administrator's key", "", "X-API-Key", own, 403},
			{"administrator's configured key", "", "Authorization", "Bearer ka", 403},
			{"session with a configured key", "alice", "X-API-Key", "ka", 403},
			{"session with Authorization", "alice", "Authorization", "Bearer " + own, 403},
			{"session with X-API-Key", "alice", "X-API-Key", own, 403},
			{"administrator session", "alice", "", "", 200},
		} {
			r := httptest.NewRequest(route.method, route.path, strings.NewReader(route.body))
			r.Header.Set("Origin", e.g.Cfg.PublicURL)
			r.Header.Set("Content-Type", "application/json")
			if c.session != "" {
				cookies := httptest.NewRecorder()
				setSession(e.g, cookies, c.session, time.Hour)
				for _, cookie := range cookies.Result().Cookies() {
					r.AddCookie(cookie)
				}
			}
			if c.header != "" {
				r.Header.Set(c.header, c.value)
			}
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, r)
			if w.Code != c.want {
				t.Errorf("%s %s with %s: %d, want %d: %s", route.method, route.path, c.name, w.Code, c.want, w.Body)
			}
		}
	}
}

func TestPauseRefusesBadRequests(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: "robot", Owner: "alice", Groups: []string{"eng"}}, access.AuditEvent{Actor: "alice", RequestID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	const pause = `{"revision":0,"paused":true}`
	for _, tc := range []struct {
		path, user, key, body string
		want                  int
	}{
		{limitsMember + "bob/pause", "", "", pause, 401},
		{limitsMember + "bob/pause", "bob", "", pause, 403},
		{limitsMember + "bob/pause", "", "ka", pause, 403},
		{limitsMember + "nobody/pause", "alice", "", pause, 404},
		{limitsMember + account.ID + "/pause", "alice", "", pause, 404},
		{limitsGroup + "nobody/pause", "alice", "", pause, 404},
		{limitsMember + "bob/pause", "alice", "", `{"paused":true}`, 400},
		{limitsMember + "bob/pause", "alice", "", `{"revision":0}`, 400},
		{limitsMember + "bob/pause", "alice", "", `{"revision":0,"paused":true,"limits":[]}`, 400},
		{limitsMember + "bob/pause", "alice", "", `{"revision":4,"paused":true}`, 409},
	} {
		limitsRequest(t, e, "PUT", tc.path, tc.user, tc.key, tc.body, tc.want)
	}
	if got := limitsDocument(t, e, "GET", limitsMember+"bob", ""); got.Paused || got.Revision != 0 {
		t.Fatalf("a refused request changed the member: %+v", got)
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT,'x'); END`); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", limitsMember+"bob/pause", "alice", "", pause, 503)
	if got := limitsDocument(t, e, "GET", limitsMember+"bob", ""); got.Paused {
		t.Fatal("paused without an audit record")
	}
}
