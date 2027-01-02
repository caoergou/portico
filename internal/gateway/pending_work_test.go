package gateway

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

type fullDirectory struct {
	Channels []struct {
		ID           string `json:"id"`
		Enabled      bool   `json:"enabled"`
		PublicModel  string `json:"public_model"`
		ConnectionID string `json:"connection_id"`
	} `json:"channels"`
	Status map[string]struct {
		State        string `json:"state"`
		Failing      bool   `json:"failing"`
		ConnectionID string `json:"connection_id"`
	} `json:"channel_status"`
	Models map[string]struct {
		Unpriced    string `json:"unpriced_effect"`
		MissingRate string `json:"missing_rate"`
	} `json:"model_summaries"`
	Alert json.RawMessage `json:"guardrail_alert"`
}

// failing is the rule that the console had before the gateway decided it.
func (d fullDirectory) failing() []string {
	byAccount, byModel := map[string]int{}, map[string]int{}
	for _, r := range d.Channels {
		on := 0
		if r.Enabled {
			on = 1
		}
		byAccount[d.Status[r.ID].ConnectionID] += on
		byModel[r.PublicModel] += on
	}
	bad := strings.Fields("failed cooldown unopenable_credential credential_paused missing_credential missing_proxy credential_origin_mismatch missing_seal_key")
	out := []string{}
	for _, r := range d.Channels {
		st := d.Status[r.ID]
		if r.Enabled && slices.Contains(bad, st.State) ||
			!r.Enabled && (st.ConnectionID != "" && byAccount[st.ConnectionID] == 0 || r.PublicModel != "" && byModel[r.PublicModel] == 0) {
			out = append(out, r.ID)
		}
	}
	return out
}

func (p pendingWork) ids(kind string) []string {
	out := []string{}
	for _, item := range append(slices.Clone(p.Actionable), p.Watch...) {
		if item.Kind == kind {
			out = append(out, item.ID)
		}
	}
	return out
}

// checkPending compares the answer with what the badge and the inbox worked out
// from the complete lists.
func checkPending(t *testing.T, e *env, when string) pendingWork {
	t.Helper()
	var got pendingWork
	readAsAdmin(t, e, "pending", &got)
	var d fullDirectory
	readAsAdmin(t, e, "channels", &d)
	var requests struct {
		Requests []access.Request `json:"requests"`
	}
	readAsAdmin(t, e, "requests?status=pending", &requests)
	waiting := []string{}
	for _, r := range requests.Requests {
		waiting = append(waiting, r.ID)
	}
	models, alerts := []string{}, []string{}
	for name, m := range d.Models {
		if m.Unpriced != "" || m.MissingRate != "" {
			models = append(models, name)
		}
	}
	slices.Sort(models)
	if d.Alert != nil {
		alerts = append(alerts, "")
	}
	equal := func(kind string, want []string) {
		t.Helper()
		have := got.ids(kind)
		slices.Sort(have)
		slices.Sort(want)
		if !slices.Equal(have, want) {
			t.Errorf("%s: %s = %q, the lists have %q", when, kind, have, want)
		}
	}
	equal(pendingRequest, waiting)
	equal(pendingGuardrail, alerts)
	equal(pendingRoute, d.failing())
	equal(pendingModel, models)
	if badge := len(waiting) + len(alerts) + len(d.failing()) + len(models); len(got.Actionable) != badge {
		t.Errorf("%s: %d actionable, the badge had %d", when, len(got.Actionable), badge)
	}
	for _, item := range got.Actionable {
		if m := d.Models[item.ID]; item.Kind == pendingModel && (slices.Contains(item.Reasons, "unpriced") != (m.Unpriced != "") || slices.Contains(item.Reasons, "missing_rate") != (m.MissingRate != "")) {
			t.Errorf("%s: %+v, the summary has %+v", when, item, m)
		}
	}
	// The pages show the verdict of the gateway.
	var status fullDirectory
	readAsAdmin(t, e, "overview/status", &status)
	for _, r := range d.Channels {
		want := slices.Contains(d.failing(), r.ID)
		if d.Status[r.ID].Failing != want || status.Status[r.ID].Failing != want {
			t.Errorf("%s: route %s failing = %v and %v, want %v", when, r.ID, d.Status[r.ID].Failing, status.Status[r.ID].Failing, want)
		}
	}

	var drift struct {
		Drifted map[string]any `json:"drifted"`
	}
	readAsAdmin(t, e, "drift", &drift)
	tools := []string{}
	for key := range drift.Drifted {
		tools = append(tools, key)
	}
	equal(watchTool, tools)
	var overview struct {
		Owners []access.ServiceOwnerPending `json:"service_accounts_needing_owner"`
	}
	readAsAdmin(t, e, "overview", &overview)
	var people struct {
		People []access.Person `json:"people"`
	}
	readAsAdmin(t, e, "people", &people)
	var services struct {
		Accounts []struct {
			access.ServiceAccount
			NeedsOwner bool `json:"needs_owner"`
		} `json:"service_accounts"`
	}
	readAsAdmin(t, e, "service-accounts", &services)
	owners := []string{}
	for _, a := range services.Accounts {
		active := slices.ContainsFunc(people.People, func(p access.Person) bool { return p.User == a.Owner && p.Disabled == nil })
		offboarded := slices.ContainsFunc(overview.Owners, func(o access.ServiceOwnerPending) bool { return o.ID == a.ID })
		want := offboarded || !a.Disabled && !active
		if a.NeedsOwner != want {
			t.Errorf("%s: %s needs_owner = %v, want %v", when, a.Name, a.NeedsOwner, want)
		}
		if want {
			owners = append(owners, a.ID)
		}
	}
	equal(watchOwner, owners)
	var pools struct {
		Pools []adminBudgetPoolView `json:"pools"`
	}
	readAsAdmin(t, e, "budget-pools", &pools)
	for _, p := range pools.Pools {
		near := func(limit int64, spent, held *int64) bool {
			return limit > 0 && spent != nil && float64(*spent+*held)/float64(limit) >= 0.8
		}
		if want := near(p.SharedPoolMonthlyMicros, p.SpentMonthlyMicros, p.HeldMonthlyMicros); (p.MonthlyState == limitNear || p.MonthlyState == limitReached) != want {
			t.Errorf("%s: %s is %q, near = %v", when, p.GroupID, p.MonthlyState, want)
		}
	}
	if len(got.Unknown) != 0 {
		t.Errorf("%s: unknown = %v", when, got.Unknown)
	}
	return got
}

func TestPendingMatchesTheCompleteLists(t *testing.T) {
	e := newPriceEnv(t)
	seen := map[string]int{}
	check := func(when string) {
		t.Helper()
		got := checkPending(t, e.env, when)
		for _, item := range append(got.Actionable, got.Watch...) {
			seen[item.Kind]++
			for _, reason := range item.Reasons {
				seen[reason]++
			}
		}
	}
	put := func(path, body string) {
		t.Helper()
		limitsRequest(t, e.env, "PUT", "/admin/api/"+path, "alice", "", body, 200)
	}
	switchOn := func(account string, on bool) {
		t.Helper()
		refs, _ := json.Marshal(routeRefs(t, e.env, account, "pool"))
		put("suppliers", fmt.Sprintf(`{"routes":%s,"enabled":%t}`, refs, on))
	}
	e.limitEng()
	check("a model without a price")
	pricedPoolDeployment(t, e.env, "b", 5, poolReply(chatAPI))
	check("one provider of two has a price")
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000}}`, 200)
	check("a price without a rate")
	addPoolDeployment(t, e.env, "c", chatAPI, 1, cachedReply)
	check("both problems at once")
	put("limits/models/managed/pool", `{"revision":0,"quota_exempt":true}`)
	check("a model outside the limits")
	switchOn("c", false)
	check("one account is off")
	switchOn("a", false)
	switchOn("b", false)
	check("everything is off")
	switchOn("a", true)

	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "k")
	saveTestConnection(t, e.g, Connection{ID: "keyless", Name: "Keyless", BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
		Deployments: []Deployment{{ID: "keyless-1", Name: "x", Protocol: "openai-chat", PublicModel: "other", UpstreamModel: "gpt-4o", Enabled: true}}}, secretUpdate{})
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "")
	for _, capability := range []string{"model:managed/pool", "model:managed/other"} {
		if _, err := e.g.Access.RequestAccess("bob", capability, "please"); err != nil {
			t.Fatal(err)
		}
	}
	check("a missing key and two requests")

	execOverviewSQL(t, e.env, `INSERT INTO tool_pins (pin_key, hash, pending_hash, pinned_at) VALUES ('docs/search', 'a', 'b', ?), ('docs/read', 'a', '', ?)`, "2026-12-01T00:00:00Z", "2026-12-01T00:00:00Z")
	for _, a := range []struct {
		name, owner string
		disabled    bool
	}{{"kept", "alice", false}, {"left", "bob", false}, {"left and off", "bob", true}, {"nobody", "", false}, {"nobody and off", "", true}, {"stranger", "ghost", false}} {
		account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: a.name, Owner: "alice", Groups: []string{"eng"}}, access.AuditEvent{Actor: "alice"})
		if err != nil {
			t.Fatal(err)
		}
		if a.disabled {
			if _, err := e.g.Access.SetServiceAccountDisabled(t.Context(), account.ID, &account.Revision, true, access.AuditEvent{Actor: "alice"}); err != nil {
				t.Fatal(err)
			}
		}
		execOverviewSQL(t, e.env, `UPDATE service_accounts SET owner=? WHERE id=?`, a.owner, account.ID)
	}
	limitsRequest(t, e.env, "POST", "/admin/api/people/bob/offboard", "alice", "", "{}", 200)
	check("tools and owners")

	put("budget-pools/eng", `{"name":"Eng","shared_pool_enabled":true,"shared_pool_monthly_micros":10000000}`)
	if err := e.g.Ledger.Record(pricedModelRow(time.Now().UTC(), "spent", "bob", "model:managed/pool", "USD", 7.99)); err != nil {
		t.Fatal(err)
	}
	check("a shared limit below 80%")
	if err := e.g.Ledger.Record(pricedModelRow(time.Now().UTC(), "more", "bob", "model:managed/pool", "USD", 0.01)); err != nil {
		t.Fatal(err)
	}
	check("a shared limit at 80%")

	put("guardrails", `{"action":"block","enable_secrets":true}`)
	execOverviewSQL(t, e.env, `UPDATE quota_settings SET value='{"action":"SECRET_LEAK_TOKEN"}', revision=revision+1 WHERE kind='guardrails_policy'`)
	simulateRestart(e.g)
	check("a damaged policy")
	if body := limitsResponse(e.env, "GET", "/admin/api/pending", "alice", "", "").Body.String(); strings.Contains(body, "SECRET_LEAK_TOKEN") {
		t.Error("the answer has the text of a rule")
	}
	for _, kind := range []string{pendingRequest, pendingGuardrail, pendingRoute, pendingModel, "unpriced", "missing_rate", watchTool, watchOwner} {
		if seen[kind] == 0 {
			t.Errorf("no state of this test has %s", kind)
		}
	}
}

func TestFailingRoutesKeepsTheRuleOfTheConsole(t *testing.T) {
	states := strings.Fields("ready failed cooldown unopenable_credential credential_paused missing_credential missing_proxy credential_origin_mismatch missing_seal_key disabled unknown")
	random := rand.New(rand.NewPCG(6, 23))
	for range 3000 {
		var rows []Channel
		raw := map[string]any{}
		var channels []map[string]any
		status := map[string]map[string]string{}
		for i := range random.IntN(7) {
			c := Channel{ID: fmt.Sprint(i), ConnectionID: fmt.Sprint("c", random.IntN(3)), PublicModel: fmt.Sprint("m", random.IntN(3)), Enabled: random.IntN(2) == 0}
			rows = append(rows, c)
			channels = append(channels, map[string]any{"id": c.ID, "enabled": c.Enabled, "public_model": c.PublicModel, "connection_id": c.ConnectionID})
			status[c.ID] = map[string]string{"state": states[random.IntN(len(states))], "connection_id": c.ConnectionID}
		}
		raw["channels"], raw["channel_status"] = channels, status
		encoded, _ := json.Marshal(raw)
		var d fullDirectory
		if err := json.Unmarshal(encoded, &d); err != nil {
			t.Fatal(err)
		}
		if got, want := failingRoutes(rows, func(id string) string { return status[id]["state"] }), d.failing(); !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", encoded, got, want)
		}
	}
}

// INV-03: what cannot be read is named, and what can be read still stands.
func TestPendingNamesWhatItCannotRead(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if _, err := e.g.Access.RequestAccess("bob", "model:managed/any", "please"); err != nil {
			t.Fatal(err)
		}
		execOverviewSQL(t, e, `INSERT INTO tool_pins (pin_key, hash, pending_hash, pinned_at) VALUES ('docs/search', 'a', 'b', ?)`, "2026-12-01T00:00:00Z")
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Eng","shared_pool_enabled":true,"shared_pool_monthly_micros":10000000}`, 200)
		read := func() pendingWork {
			t.Helper()
			var got pendingWork
			readAsAdmin(t, e, "pending", &got)
			return got
		}
		if got := read(); len(got.Unknown) != 0 || len(got.ids(pendingRequest)) != 1 || len(got.ids(watchTool)) != 1 {
			t.Fatalf("readable: %+v", got)
		}
		for table, kind := range map[string]string{"access_requests": pendingRequest, "tool_pins": watchTool, "service_accounts": watchOwner} {
			execOverviewSQL(t, e, `ALTER TABLE `+table+` RENAME TO away`)
			got := read()
			if !slices.Equal(got.Unknown, []string{kind}) || len(got.ids(kind)) != 0 {
				t.Errorf("without %s: %+v", table, got)
			}
			if kind != pendingRequest && len(got.ids(pendingRequest)) != 1 {
				t.Errorf("without %s the request is gone: %+v", table, got)
			}
			execOverviewSQL(t, e, `ALTER TABLE away RENAME TO `+table)
		}
		// Whether another process refuses requests is in the ledger, and nothing else.
		execOverviewSQL(t, e, `ALTER TABLE ledger_events RENAME TO away`)
		if got := read(); !slices.Equal(got.Unknown, []string{pendingGuardrail}) || len(got.ids(pendingGuardrail)) != 0 {
			t.Errorf("without the ledger: %+v", got)
		}
	})
}

func TestPendingNamesUnreadableRates(t *testing.T) {
	e := newPriceEnv(t)
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000}}`, 200)
	execOverviewSQL(t, e.env, `INSERT INTO principals(id,name,groups_json,created_at,updated_at) VALUES('erin','Erin','{','','')`)
	var got pendingWork
	readAsAdmin(t, e.env, "pending", &got)
	if !slices.Equal(got.Unknown, []string{pendingModel}) {
		t.Fatalf("a member can have a limit in any currency: %+v", got)
	}
}

// A limit in USD cannot count a price in CNY, unless the model is outside the
// limits. When nobody can tell, the model still counts, and the answer says so.
func TestPendingNamesAnUnreadableExemption(t *testing.T) {
	e := newPriceEnv(t)
	e.limitEng()
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000}}`, 200)
	read := func() (got pendingWork, unknown bool) {
		t.Helper()
		readAsAdmin(t, e.env, "pending", &got)
		var list struct {
			Unknown bool `json:"missing_rate_unknown"`
		}
		readAsAdmin(t, e.env, "channels", &list)
		return got, list.Unknown
	}
	needsRate := []pendingItem{{Kind: pendingModel, ID: "pool", Reasons: []string{"missing_rate"}}}
	exempt := "/admin/api/limits/models/managed/pool"
	if got, unknown := read(); !reflect.DeepEqual(got.Actionable, needsRate) || len(got.Unknown) != 0 || unknown {
		t.Fatalf("under the limits: %+v, %v", got, unknown)
	}
	limitsRequest(t, e.env, "PUT", exempt, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	if got, unknown := read(); len(got.Actionable) != 0 || len(got.Unknown) != 0 || unknown {
		t.Fatalf("outside the limits: %+v, %v", got, unknown)
	}

	execOverviewSQL(t, e.env, `UPDATE quota_settings SET value='{' WHERE target='managed/pool'`)
	if got, unknown := read(); !reflect.DeepEqual(got.Actionable, needsRate) || !slices.Equal(got.Unknown, []string{pendingModel}) || !unknown {
		t.Errorf("damaged: %+v, %v", got, unknown)
	}
	if d := e.directory(); d.Models["pool"].MissingRate != "CNY" || d.of(t, "a", "pool").MissingRate != "CNY" {
		t.Errorf("the lists: %+v", d.Models["pool"])
	}
	if w := limitsResponse(e.env, "POST", "/v1/chat/completions", "", "kb", priceChat); w.Code != http.StatusServiceUnavailable {
		t.Errorf("a request = %d %s", w.Code, w.Body)
	}

	// Without a missing rate the exemption decides nothing about the count.
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000}}`, 200)
	if got, unknown := read(); len(got.Actionable) != 0 || len(got.Unknown) != 0 || unknown {
		t.Errorf("a price in USD: %+v, %v", got, unknown)
	}
}

// One shared amount can be nearly used while another cannot be added up.
func TestBudgetPoolsSayTheStateOfEachAmount(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Eng","shared_pool_enabled":true,"shared_pool_daily_micros":10000000,"shared_pool_monthly_micros":900000000}`, 200)
		states := func(daily, monthly string) {
			t.Helper()
			var pools struct {
				Pools []adminBudgetPoolView `json:"pools"`
			}
			readAsAdmin(t, e, "budget-pools", &pools)
			i := slices.IndexFunc(pools.Pools, func(p adminBudgetPoolView) bool { return p.GroupID == "eng" })
			if p := pools.Pools[i]; p.DailyState != daily || p.WeeklyState != "" || p.MonthlyState != monthly {
				t.Errorf("states = %q %q %q, want %q, none and %q", p.DailyState, p.WeeklyState, p.MonthlyState, daily, monthly)
			}
		}
		spend := func(id string, at time.Time, currency string, amount float64) {
			t.Helper()
			if err := e.g.Ledger.Record(pricedModelRow(at, id, "bob", "model:managed/m", currency, amount)); err != nil {
				t.Fatal(err)
			}
		}
		spend("a", now, "USD", 7.99)
		states(limitOK, limitOK)
		spend("b", now, "USD", 0.01)
		states(limitNear, limitOK)
		spend("c", now.AddDate(0, 0, -10), "CNY", 1) // without an exchange rate
		states(limitNear, limitUnknown)
		spend("d", now, "USD", 2)
		states(limitReached, limitUnknown)
	})
}

func TestPendingScansNoRecordsAndIsForAdministrators(t *testing.T) {
	e := newPriceEnv(t)
	counter := &countingLedgerStore{SQLiteStore: e.g.Access.SQLiteStore()}
	if err := e.g.Ledger.AttachStore(counter); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e.env, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Eng","shared_pool_enabled":true,"shared_pool_monthly_micros":10000000}`, 200)
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now().UTC(), RequestID: "r", User: "bob", Capability: "model:managed/pool", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	counter.reset()
	w := limitsRequest(t, e.env, "GET", "/admin/api/pending", "alice", "", "", http.StatusOK)
	if n := counter.totalWindowScans(); n != 0 {
		t.Errorf("%d reads of the ledger, want 0", n)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q", w.Header().Get("Cache-Control"))
	}
	var fields map[string][]map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &fields); err != nil || !reflect.DeepEqual(fields["unknown"], []map[string]any{}) {
		t.Fatalf("%v: %s", err, w.Body)
	}
	for _, item := range append(fields["actionable"], fields["watch"]...) {
		for field := range item {
			if !slices.Contains([]string{"kind", "id", "reasons"}, field) {
				t.Errorf("unexpected field %q", field)
			}
		}
	}
	limitsRequest(t, e.env, "GET", "/admin/api/pending", "", "", "", http.StatusUnauthorized)
	limitsRequest(t, e.env, "GET", "/admin/api/pending", "bob", "", "", http.StatusForbidden)
}
