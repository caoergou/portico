package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

type historyPage struct {
	Events []struct {
		access.AuditEvent
		Label        string `json:"label"`
		ActorName    string `json:"actor_name"`
		TargetPerson string `json:"target_person"`
	} `json:"events"`
	Total int `json:"total"`
}

func readHistory(t *testing.T, e *env, query url.Values) historyPage {
	t.Helper()
	query.Set("kind", "config")
	rec := limitsResponse(e, http.MethodGet, "/admin/api/audit?"+query.Encode(), "alice", "", "")
	var page historyPage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%s: %d %v", query.Encode(), rec.Code, err)
	}
	return page
}

// "Member" in the filter of the change history stands for the kinds member and
// person. A sign-in is always that of a person.
func TestHistoryFindsASignInUnderMember(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.OIDC = &config.OIDC{GroupsClaim: "groups", GroupMap: map[string]string{"employee": "eng"}}
	if ok, err := e.g.Access.SyncOIDCIdentity(t.Context(), "erin", "Erin", "", nil, []string{"employee"}, "req-sign-in"); !ok || err != nil {
		t.Fatalf("sign-in = %t, %v", ok, err)
	}
	page := readHistory(t, e, url.Values{"target_kind": {"member,person"}})
	if len(page.Events) != 1 || page.Events[0].Action != "oidc.sign_in" || page.Events[0].TargetID != "erin" {
		t.Fatalf("changes of members = %+v, want the sign-in of erin", page.Events)
	}
}

// checkHistoryFindsWhatThePageShows covers the filters and the search of the
// change history on both databases (#507).
func checkHistoryFindsWhatThePageShows(t *testing.T, e *env) {
	t.Helper()
	for id, name := range map[string]string{"alice": "Alice Admin", "bob": "Bob Builder"} {
		user := e.g.Cfg.Users[id]
		user.Name = name
		e.g.Cfg.Users[id] = user
	}
	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	record := func(id string, ev access.AuditEvent) {
		t.Helper()
		at = at.Add(time.Minute)
		ev.ID, ev.RequestID, ev.CreatedAt = id, "req-"+id, at
		if ev.Actor == "" {
			ev.Actor = "alice"
		}
		if _, err := e.g.Access.InsertAuditEvent(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	toggle := func(to string) []access.AuditChange {
		from := map[string]string{"true": "false", "false": "true"}[to]
		return []access.AuditChange{{Field: "enabled", From: from, To: to}}
	}
	record("on", access.AuditEvent{Action: "channel.update", TargetKind: "channel", TargetID: "dep_1", TargetName: "Fast", Changes: toggle("true")})
	record("off", access.AuditEvent{Action: "channel.update", TargetKind: "channel", TargetID: "dep_1", TargetName: "Fast", Changes: toggle("false")})
	record("edit", access.AuditEvent{Action: "channel.update", TargetKind: "channel", TargetID: "dep_1", TargetName: "Fast",
		Changes: append(toggle("true"), access.AuditChange{Field: "priority", From: "0", To: "1"})})
	record("rates", access.AuditEvent{Action: "quota.settings.update", TargetKind: quotaGateway, TargetID: quotaGateway,
		Changes: []access.AuditChange{{Field: "display_currency", From: "USD", To: "CNY"}}})
	record("limit", access.AuditEvent{Action: "quota.settings.update", TargetKind: quotaMember, TargetID: "bob",
		Changes: []access.AuditChange{{Field: "limit_monthly", To: "USD 5"}}})
	record("signin", access.AuditEvent{Actor: "bob", Action: "oidc.sign_in", TargetKind: "principal", TargetID: "bob"})
	record("grant", access.AuditEvent{Action: "grant.revoke", TargetKind: "grant", TargetID: "bob/model:managed/demo-gpt-5"})
	record("person", access.AuditEvent{Action: "person.offboard", TargetKind: "person", TargetID: "carol", TargetName: "Carol Then",
		Changes: []access.AuditChange{{Field: "status", From: "active", To: "suspended"}}})
	record("terms", access.AuditEvent{Action: "connection.update", TargetKind: "connection", TargetID: "c1", TargetName: "Relay",
		Changes: []access.AuditChange{{Field: "route_rank", Subject: "gpt", From: "2", To: "1"}, {Field: "cost_factor_bps", From: "10000", To: "12000"}}})

	ids := func(page historyPage) []string {
		var out []string
		for _, ev := range page.Events {
			out = append(out, ev.ID)
		}
		slices.Sort(out)
		return out
	}
	for name, tc := range map[string]struct {
		query url.Values
		want  []string
	}{
		"enabled a route":                {url.Values{"label": {"channel.enable"}}, []string{"on"}},
		"disabled a route":               {url.Values{"label": {"channel.disable"}}, []string{"off"}},
		"changed a route":                {url.Values{"label": {"channel.update"}}, []string{"edit"}},
		"billing settings":               {url.Values{"label": {"settings.billing.update"}}, []string{"rates"}},
		"limits":                         {url.Values{"label": {"quota.settings.update"}}, []string{"limit"}},
		"the recorded action":            {url.Values{"action": {"channel.update"}}, []string{"edit", "off", "on"}},
		"three kinds with one label":     {url.Values{"target_kind": {"member,person,principal"}}, []string{"limit", "person", "signin"}},
		"the name of an actor":           {url.Values{"q": {"bob builder"}, "label": {"oidc.sign_in"}}, []string{"signin"}},
		"a member without a stored name": {url.Values{"q": {"Bob Builder"}}, []string{"grant", "limit", "signin"}},
		"the stored name of a member":    {url.Values{"q": {"carol then"}}, []string{"person"}},
		"a word of an action":            {url.Values{"q": {"撤销"}, "q_labels": {"action.grant.revoke action.person.key.revoke"}}, []string{"grant"}},
		"a word of a field":              {url.Values{"q": {"monthly"}, "q_labels": {"field.limit_monthly"}}, []string{"limit"}},
		"a word of a status":             {url.Values{"q": {"已停用"}, "q_labels": {"status.suspended"}}, []string{"person"}},
		"a word of a kind":               {url.Values{"q": {"使用权限"}, "q_labels": {"kind.grant"}}, []string{"grant"}},
		"a word for the order of routes": {url.Values{"q": {"主用"}, "q_labels": {"route.primary"}}, []string{"edit", "terms"}},
		"a contract multiplier":          {url.Values{"q": {"1.2"}}, []string{"terms"}},
		"a request ID":                   {url.Values{"q": {"req-off"}}, []string{"off"}},
		"a value":                        {url.Values{"q": {"usd 5"}}, []string{"limit"}},
		"storage words are not text":     {url.Values{"q": {"target_name"}}, nil},
		"a switch is a word, not true":   {url.Values{"q": {"true"}}, nil},
		"a period with a label":          {url.Values{"label": {"channel.enable"}, "from": {"2026-12-21"}}, nil},
	} {
		page := readHistory(t, e, tc.query)
		if got := ids(page); !slices.Equal(got, tc.want) || page.Total != len(tc.want) {
			t.Errorf("%s: %v (total %d), want %v", name, got, page.Total, tc.want)
		}
	}

	byID := map[string]int{}
	all := readHistory(t, e, url.Values{})
	for i, ev := range all.Events {
		byID[ev.ID] = i
	}
	if grant := all.Events[byID["grant"]]; grant.ActorName != "Alice Admin" || grant.TargetPerson != "Bob Builder" || grant.Label != "grant.revoke" {
		t.Errorf("names of a record without one: %+v", grant)
	}
	if person := all.Events[byID["person"]]; person.TargetPerson != "" || person.TargetName != "Carol Then" {
		t.Errorf("a stored name was not kept as it is: %+v", person)
	}

	// Pages of a filtered list hold every match once and count all of them.
	for i := range 25 {
		record(fmt.Sprintf("many-%02d", i), access.AuditEvent{Action: "channel.update", TargetKind: "channel", TargetID: "dep_2", Changes: toggle("true")})
		record(fmt.Sprintf("other-%02d", i), access.AuditEvent{Action: "channel.update", TargetKind: "channel", TargetID: "dep_2", Changes: toggle("false")})
	}
	seen := map[string]bool{}
	for offset := 0; offset < 30; offset += 10 {
		page := readHistory(t, e, url.Values{"label": {"channel.enable"}, "limit": {"10"}, "offset": {fmt.Sprint(offset)}})
		if page.Total != 26 {
			t.Fatalf("total %d at offset %d, want 26", page.Total, offset)
		}
		for _, ev := range page.Events {
			seen[ev.ID] = true
		}
	}
	if len(seen) != 26 {
		t.Errorf("the pages hold %d different records, want 26", len(seen))
	}
}

func TestHistoryFindsWhatThePageShows(t *testing.T) {
	checkHistoryFindsWhatThePageShows(t, limitsFixture(t))
}

func TestPostgresHistoryFindsWhatThePageShows(t *testing.T) {
	checkHistoryFindsWhatThePageShows(t, postgresFixture(t, postgresTestDSN(t)))
}

// A value that the page writes in another way is found as the page writes it.
func TestHistoryFindsValuesAsThePageWritesThem(t *testing.T) {
	for name, tc := range map[string]struct {
		change      access.AuditChange
		words       []string // the keys of the texts on the row
		texts, none []string // a search that finds the row, and one that does not
	}{
		"moved to the first place": {access.AuditChange{Field: "route_rank", Subject: "gpt", From: "2", To: "1"},
			[]string{"route.primary"}, []string{"gpt", "#2 → #1"}, []string{"route.backup", "field.route_rank"}},
		"moved back": {access.AuditChange{Field: "route_rank", From: "1", To: "3"},
			[]string{"route.backup"}, []string{"#3"}, []string{"route.primary"}},
		"added as a backup":   {access.AuditChange{Field: "route_rank", To: "3"}, []string{"route.backup"}, []string{"#3"}, nil},
		"added as the first":  {access.AuditChange{Field: "route_rank", To: "1"}, []string{"route.primary"}, nil, []string{"#1"}},
		"a higher priority":   {access.AuditChange{Field: "priority", From: "9", To: "10"}, []string{"route.primary"}, nil, []string{"10", "route.backup"}},
		"a lower priority":    {access.AuditChange{Field: "priority", From: "10", To: "9"}, []string{"route.backup"}, nil, []string{"route.primary"}},
		"a multiplier":        {access.AuditChange{Field: "cost_factor_bps", From: "8500", To: "12000"}, []string{"field.cost_factor_bps"}, []string{"0.85", "1.2"}, []string{"12000"}},
		"a settlement mode":   {access.AuditChange{Field: "billing_mode", From: "paygo", To: "free_pool"}, []string{"billing.paygo", "billing.free_pool"}, nil, []string{"free_pool"}},
		"no limit":            {access.AuditChange{Field: "limit_monthly", From: "USD 5", To: "unlimited"}, []string{"unlimited"}, []string{"usd 5"}, nil},
		"a guardrail action":  {access.AuditChange{Field: "guardrail_action", From: "unknown", To: "block"}, []string{"unknown", "guardrail.block"}, nil, []string{"block"}},
		"a kind of guardrail": {access.AuditChange{Field: "guardrail_kind", Subject: "STRIPE_KEY", From: "true", To: "false"}, []string{"rule.STRIPE_KEY", "off"}, nil, []string{"stripe_key"}},
		"an unknown browser":  {access.AuditChange{Field: "browser_session", From: "unknown"}, []string{"field.browser_session", "device.unknown"}, nil, []string{"unknown"}},
		"a known browser":     {access.AuditChange{Field: "browser_session", From: "Chrome, Windows"}, []string{"field.browser_session"}, []string{"chrome"}, []string{"device.unknown"}},
		"a replaced key":      {access.AuditChange{Field: "secret", Replaced: true}, []string{"field.secret", "replaced"}, nil, nil},
		"unassigned billing":  {access.AuditChange{Field: "primary_billing_group_id", From: "", To: "eng"}, []string{"field.primary_billing_group_id", "billing_group.unassigned"}, []string{"eng"}, nil},
	} {
		ev := newConfigEvent(access.AuditEvent{Action: "connection.update", Changes: []access.AuditChange{tc.change}}, nil)
		found := func(term string) bool { return ev.contains(term, map[string]bool{term: true}) }
		for _, term := range append(tc.words, tc.texts...) {
			if !found(term) {
				t.Errorf("%s: %q finds nothing", name, term)
			}
		}
		for _, term := range tc.none {
			if found(term) {
				t.Errorf("%s: %q is not on the row", name, term)
			}
		}
	}
}

// Records of earlier versions hold member IDs. They are named when they are read.
func TestHistoryNamesMembersOfOlderRecords(t *testing.T) {
	names := map[string]string{"431": "Bob Builder", "Bob Builder": "somebody else"}
	old := newConfigEvent(access.AuditEvent{Action: "group.members.update", Changes: []access.AuditChange{{Field: "members_added", To: "431, 442"}}}, names)
	if got := old.Changes[0].To; got != "Bob Builder, 442" {
		t.Errorf("older record: %q", got)
	}
	named := newConfigEvent(access.AuditEvent{Action: "group.members.update", Changes: []access.AuditChange{{Field: "members_added", To: "Bob Builder", Named: true}}}, names)
	if got := named.Changes[0].To; got != "Bob Builder" {
		t.Errorf("a recorded name was looked up as an ID: %q", got)
	}
}
