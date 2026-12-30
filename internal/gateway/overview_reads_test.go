package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

func execOverviewSQL(t *testing.T, e *env, query string, args ...any) {
	t.Helper()
	if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, query), args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// pricedModelRow is a settled model request that cost amount in currency.
func pricedModelRow(at time.Time, id, user, capability, currency string, amount float64) meter.Row {
	micros := int64(amount * 1e6)
	return meter.Row{Time: at, RequestID: id, User: user, Capability: capability, Status: "ok", Microdollars: &micros, Currency: currency, PriceSource: "rate_card",
		Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, Cost: amount, Currency: currency}, {Dim: "output_tokens", Quantity: 1, Currency: currency}}}
}

// A page must not wait for a download, nor the overview for a running write.
func TestInteractiveReadsAnswerWhileConnectionsAreHeld(t *testing.T) {
	// Only a database file has separate connections for pages, exports and writes.
	e := postgresFixture(t, filepath.Join(t.TempDir(), "state.sqlite"))
	store := e.g.Access.SQLiteStore()
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	if err := e.g.Ledger.Record(meter.Row{
		Time: now.Add(-time.Minute), RequestID: "held", User: "bob", Capability: "model:managed/m", Status: "ok",
		Attempts: []meter.Attempt{{ConnectionID: "conn-a", Status: "ok", HTTPStatus: 200}},
	}); err != nil {
		t.Fatal(err)
	}

	// hold runs a reader or writer that keeps its connection until the test lets it go.
	hold := func(t *testing.T, run func(ctx context.Context, held func()) error) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			done <- run(ctx, func() { close(entered); <-release })
		}()
		t.Cleanup(func() {
			close(release)
			if err := <-done; err != nil {
				t.Errorf("the holder failed: %v", err)
			}
			cancel()
		})
		select {
		case <-entered:
		case err := <-done:
			done <- nil
			t.Fatalf("the holder ended early: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("the holder never started")
		}
	}
	answers := func(t *testing.T, path string) {
		t.Helper()
		status := make(chan int, 1)
		go func() { status <- limitsResponse(e, http.MethodGet, path, "alice", "", "").Code }()
		select {
		case code := <-status:
			if code != http.StatusOK {
				t.Errorf("GET %s = %d", path, code)
			}
		case <-time.After(5 * time.Second):
			t.Errorf("GET %s waits for the held connection", path)
		}
	}

	t.Run("export", func(t *testing.T) {
		hold(t, func(ctx context.Context, held func()) error {
			return store.VisitExportRows(ctx, access.UsageFilter{}, func(access.LedgerEvent) error { held(); return nil })
		})
		for _, path := range []string{"/admin/api/stats/upstreams?window=1h&bucket=1m", "/admin/api/channels", "/admin/api/channels?model_metrics=1"} {
			answers(t, path)
		}
	})
	t.Run("write", func(t *testing.T) {
		hold(t, func(ctx context.Context, held func()) error {
			return store.WithTx(ctx, func(*sql.Tx) error { held(); return nil })
		})
		answers(t, "/admin/api/overview/status")
	})
}

// INV-03: a count that cannot be read is absent, never 0.
func TestOverviewLeavesOutCountsItCannotRead(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if _, err := e.g.Access.RequestAccess("bob", "model:managed/any", "please"); err != nil {
			t.Fatal(err)
		}
		execOverviewSQL(t, e, `INSERT INTO tool_pins (pin_key, hash, pending_hash, pinned_at) VALUES ('docs/search', 'a', 'b', ?)`,
			time.Now().UTC().Format(time.RFC3339Nano))
		check := func(name string, pending, drifted any) {
			t.Helper()
			for path, field := range map[string]string{"overview/status": "drifted_count", "overview": "held_tools"} {
				var got map[string]any
				readAsAdmin(t, e, path, &got)
				if got["pending_requests"] != pending || got[field] != drifted {
					t.Errorf("%s: %s has pending_requests=%v %s=%v, want %v and %v", name, path, got["pending_requests"], field, got[field], pending, drifted)
				}
			}
		}
		check("readable", 1.0, 1.0)
		execOverviewSQL(t, e, `ALTER TABLE access_requests RENAME TO access_requests_away`)
		check("no requests", nil, 1.0)
		execOverviewSQL(t, e, `ALTER TABLE access_requests_away RENAME TO access_requests`)
		execOverviewSQL(t, e, `ALTER TABLE tool_pins RENAME TO tool_pins_away`)
		check("no pins", 1.0, nil)
		execOverviewSQL(t, e, `ALTER TABLE tool_pins_away RENAME TO tool_pins`)

		execOverviewSQL(t, e, `ALTER TABLE quota_settings RENAME TO quota_settings_away`)
		if w := limitsResponse(e, http.MethodGet, "/admin/api/overview/status", "alice", "", ""); w.Code != http.StatusServiceUnavailable {
			t.Errorf("unreadable limits = %d %s", w.Code, w.Body)
		}
		execOverviewSQL(t, e, `ALTER TABLE quota_settings_away RENAME TO quota_settings`)
	})
}

func TestOverviewStatusGroupDisplayNames(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Groups["selfhost"] = config.Group{Budget: map[string]float64{"USD": 50}}
	groups := func(path string) map[string]map[string]any {
		t.Helper()
		var got struct {
			Groups []map[string]any `json:"groups"`
		}
		readAsAdmin(t, e, path, &got)
		byID := make(map[string]map[string]any)
		for _, row := range got.Groups {
			id, _ := row["name"].(string)
			if id == "" || byID[id] != nil {
				t.Fatalf("%s: missing or duplicate group ID %q", path, id)
			}
			byID[id] = row
		}
		return byID
	}
	want := map[string]any{"name": "selfhost", "budget": map[string]any{"USD": 50.0}}
	if got := groups("overview/status")["selfhost"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("unnamed default group = %v, want %v", got, want)
	}
	for id, name := range map[string]string{"selfhost": "  Build Team  ", "custom": "  Research  ", "eng": "  "} {
		if err := e.g.Access.UpsertGroupSharedPool(t.Context(), access.GroupSharedPool{GroupID: id, Name: name}); err != nil {
			t.Fatal(err)
		}
	}
	status := groups("overview/status")
	want["display_name"] = "Build Team"
	if !reflect.DeepEqual(status["selfhost"], want) {
		t.Errorf("configured group = %v, want %v", status["selfhost"], want)
	}
	if got := status["custom"]; !reflect.DeepEqual(got, map[string]any{"name": "custom", "display_name": "Research"}) {
		t.Errorf("pool-only group = %v, want custom with display name Research", got)
	}
	if _, ok := status["eng"]["display_name"]; ok {
		t.Error("whitespace-only group name was exposed")
	}
	for id, row := range groups("entitlements") {
		for _, field := range []string{"display_name", "DisplayName"} {
			if _, ok := row[field]; ok {
				t.Errorf("entitlements group %q exposed %s", id, field)
			}
		}
	}
}

func TestOverviewStatusRejectsUnreadableGroupNames(t *testing.T) {
	e := limitsFixture(t)
	configured, err := access.New(e.g.Cfg).GroupListWithNames(t.Context(), nil)
	if err != nil || len(configured) != len(e.g.Cfg.Groups) {
		t.Fatalf("groups without a store = %v, %v", configured, err)
	}
	if err := e.g.Access.UpsertGroupSharedPool(t.Context(), access.GroupSharedPool{GroupID: "eng", Name: "Build Team"}); err != nil {
		t.Fatal(err)
	}
	execOverviewSQL(t, e, `ALTER TABLE groups RENAME COLUMN name TO name_away`)
	w := limitsResponse(e, http.MethodGet, "/admin/api/overview/status", "alice", "", "")
	readActionable(t, w, http.StatusServiceUnavailable, "ledger_unavailable")
	if got := e.g.Access.GroupListOf(nil); !reflect.DeepEqual(got, configured) {
		t.Errorf("best-effort group list changed after a failed read: %v", got)
	}
}

func TestOverviewStatusKeepsUnknownGroupsApart(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"eng"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)
		erin := func() (out overviewPerson) {
			t.Helper()
			var status overviewStatusResponse
			readAsAdmin(t, e, "overview/status", &status)
			for _, p := range status.People {
				if p.User == "erin" {
					out = p
				} else if p.GroupsUnknown || p.MonthlyBudgetUnknown {
					t.Errorf("%s is known: %+v", p.User, p)
				}
			}
			return out
		}
		if got := erin(); got.GroupsUnknown || got.MonthlyBudgetUnknown || got.MonthlyBudget["USD"] != 50 {
			t.Fatalf("known groups: %+v", got)
		}
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='{' WHERE id='erin'`)
		if got := erin(); !got.GroupsUnknown || !got.MonthlyBudgetUnknown || got.MonthlyBudget != nil {
			t.Fatalf("the default for everyone applies only without a group limit, which is unknown: %+v", got)
		}
		// A personal limit decides whatever the groups are.
		limitsRequest(t, e, "PUT", limitsMember+"erin", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":7000000}]}`, 200)
		if got := erin(); !got.GroupsUnknown || got.MonthlyBudgetUnknown || got.MonthlyBudget["USD"] != 7 {
			t.Fatalf("personal limit: %+v", got)
		}
	})
}

// Of several groups the highest limit applies, and only the exchange rate tells
// which one that is. The overview and Members must name the same one.
func TestOverviewMonthlyLimitsMatchMembersAcrossCurrencies(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		put("/admin/api/groups/design/members", `{"members":["bob"]}`)
		put("/admin/api/groups/eng/members", `{"members":["bob"]}`)
		put(limitsSettings, `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.2}}}`)
		put(limitsGroup+"design", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":200000000}]}`)
		put(limitsGroup+"eng", `{"revision":0,"limits":[{"period":"monthly","currency":"CNY","amount":700000000}]}`)
		type limits struct {
			User          string             `json:"user"`
			MonthlyBudget map[string]float64 `json:"monthly_budget"`
		}
		of := func(path string) map[string]float64 {
			t.Helper()
			var got struct {
				People []limits `json:"people"`
			}
			readAsAdmin(t, e, path, &got)
			for _, p := range got.People {
				if p.User == "bob" {
					return p.MonthlyBudget
				}
			}
			t.Fatalf("%s has no bob", path)
			return nil
		}
		for _, tc := range []struct {
			settings string
			want     map[string]float64
		}{
			{`{"revision":1,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14}}}`, map[string]float64{"USD": 200}},
			{`{"revision":2,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.5}}}`, map[string]float64{"CNY": 700}},
		} {
			put(limitsSettings, tc.settings)
			if members, overview := of("people"), of("overview/status"); !reflect.DeepEqual(members, tc.want) || !reflect.DeepEqual(overview, tc.want) {
				t.Errorf("%s: members = %v, overview = %v, want %v", tc.settings, members, overview, tc.want)
			}
		}
	})
}

// Limit progress on the overview has the figures of Members in every range.
func TestOverviewMemberMonthMatchesMembers(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Now().UTC()
		month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		const model = "model:managed/m"
		test := pricedModelRow(now, "alice-test", "alice", meter.ProbeCapability+"dep", "USD", 5)
		test.Attempts = []meter.Attempt{{ConnectionID: "a", Status: "ok", HTTPStatus: 200, Test: true, Dims: test.Dims}}
		for _, row := range []meter.Row{
			pricedModelRow(now, "bob-now", "bob", model, "USD", 3),
			pricedModelRow(month, "bob-first", "bob", model, "CNY", 7),
			pricedModelRow(month.Add(-time.Second), "bob-before", "bob", model, "USD", 90),
			pricedModelRow(now, "alice-own", "alice", model, "USD", 1),
			test,
			{Time: now, RequestID: "bob-unpriced", User: "bob", Capability: "model:managed/m", Status: "ok", CostPending: true,
				Attempts: []meter.Attempt{{ConnectionID: "a", Status: "ok", HTTPStatus: 200}}},
			// The ledger marks it as pending, but the provider refused it: nothing is unknown.
			{Time: now, RequestID: "bob-refused", User: "bob", Capability: "model:managed/m", Status: "error", CostPending: true,
				Attempts: []meter.Attempt{{ConnectionID: "a", Status: "error", HTTPStatus: 429}}},
		} {
			if err := e.g.Ledger.Record(row); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.g.Access.SQLiteStore().InsertAttemptIntent(t.Context(), access.AttemptIntent{
			RequestID: "bob-running", UserID: "bob", Capability: "model:managed/m", RequestedModel: "m", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		execOverviewSQL(t, e, `UPDATE ledger_events SET dims_json='[{"dim":"output_tokens","quantity":1,"currency":"USD","cost":5,"price_status":"known"}]' WHERE request_id='bob-running'`)

		type spend struct {
			User    string             `json:"user"`
			Spent   map[string]float64 `json:"spent"`
			Pending int                `json:"pending_cost_rows"`
		}
		var directory struct {
			People []spend `json:"people"`
		}
		readAsAdmin(t, e, "people", &directory)
		if len(directory.People) == 0 {
			t.Fatal("no members")
		}
		last := month.AddDate(0, 0, -1).Format(dayLayout)
		for _, query := range []string{"", "?from=" + last + "&to=" + last} {
			var got struct {
				Budget struct {
					Members []spend `json:"members"`
				} `json:"budget"`
			}
			readAsAdmin(t, e, "overview"+query, &got)
			if !reflect.DeepEqual(got.Budget.Members, directory.People) {
				t.Errorf("overview%s: members = %+v, want %+v", query, got.Budget.Members, directory.People)
			}
			for _, own := range got.Budget.Members {
				if own.User == "alice" && own.Spent["USD"] != 1 {
					t.Errorf("a test counted as personal spend: %+v", own)
				}
				if own.User == "bob" && (own.Spent["USD"] != 3 || own.Spent["CNY"] != 7 || own.Pending != 2) {
					t.Errorf("bob = %+v", own)
				}
			}
		}
	})
}

func TestLiveStatsRefuseADamagedRecord(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	if err := e.g.Ledger.Record(meter.Row{Time: now.Add(-time.Minute), RequestID: "damaged", User: "bob", Capability: "model:managed/m", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	execOverviewSQL(t, e, `UPDATE ledger_events SET attempts_json='{' WHERE request_id='damaged'`)
	w := limitsResponse(e, http.MethodGet, "/admin/api/stats/upstreams?window=1h&bucket=1m", "alice", "", "")
	var body struct {
		Requests []statsBucket `json:"requests"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusServiceUnavailable || err != nil || body.Requests != nil {
		t.Fatalf("a scan that failed part way = %d %s", w.Code, w.Body)
	}
}

// A settled request without attempts names its route itself, so that one scan is
// enough. An old record with empty dims does not hide the other 30 days.
func TestListChannelsReadsRowsWithoutAttemptsInOneScan(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		counter := &countingLedgerStore{SQLiteStore: e.g.Access.SQLiteStore()}
		if err := e.g.Ledger.AttachStore(counter); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-key-zero-attempts")
		saveTestConnection(t, e.g, Connection{ID: "conn-a", Name: "Vendor A", BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			Deployments: []Deployment{{ID: "dep-a", Name: "Primary", Protocol: "openai-chat", PublicModel: "pool", UpstreamModel: "gpt-4o", Enabled: true}}}, secretUpdate{})
		row := pricedModelRow(now.Add(-time.Hour), "by-deployment", "bob", "model:managed/pool", "USD", 2)
		row.DeploymentID = "dep-a"
		legacy, denied := row, row
		legacy.RequestID, legacy.DeploymentID, legacy.Plugin = "by-plugin", "", "channel-dep-a"
		denied.RequestID, denied.Status, denied.Time, denied.Microdollars, denied.Dims = "denied", "denied", now.AddDate(0, 0, -10), nil, nil
		for _, r := range []meter.Row{row, legacy, denied} {
			if err := e.g.Ledger.Record(r); err != nil {
				t.Fatal(err)
			}
		}
		execOverviewSQL(t, e, `UPDATE ledger_events SET dims_json='', attempts_json='' WHERE request_id='denied'`)

		for _, path := range []string{"channels", "channels?model_metrics=1"} {
			counter.reset()
			var got struct {
				RouteStats map[string]adminRouteStats `json:"route_stats"`
				Stats30d   adminModelsOverview30d     `json:"stats_30d"`
			}
			readAsAdmin(t, e, path, &got)
			if n := counter.totalWindowScans(); n != 1 {
				t.Errorf("%s: %d ledger reads, want 1", path, n)
			}
			if s := got.Stats30d; !s.Available || s.Requests == nil || *s.Requests != 2 || s.Cost["USD"] != 4 {
				t.Errorf("%s: stats_30d = %+v", path, s)
			}
			if r := got.RouteStats["dep-a"]; r.Requests == nil || *r.Requests != 2 || *r.Succeeded != 2 {
				t.Errorf("%s: route = %+v", path, r)
			}
		}

		// Damaged dims stay an error: what they said is unknown.
		execOverviewSQL(t, e, `UPDATE ledger_events SET dims_json='{' WHERE request_id='denied'`)
		if err := e.g.Ledger.VisitRequestEvents(t.Context(), now.AddDate(0, 0, -30), now, func(meter.Row) {}); err == nil || errors.Is(err, context.Canceled) {
			t.Errorf("damaged dims were read as %v", err)
		}
	})
}

// The limits on the overview are those of Members, and so is who is near one.
func TestOverviewLimitsMatchMembers(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		for _, user := range []string{"dora", "erin"} {
			if ok, err := e.g.Access.EnsureUser(user, "", "", []string{"eng"}); !ok || err != nil {
				t.Fatal(ok, err)
			}
		}
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_daily_micros":4000000}`)
		put(limitsMember+"dora", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":2000000},{"period":"daily","currency":"USD","amount":1000000}]}`)
		now := time.Now().UTC()
		if err := e.g.Ledger.Record(pricedModelRow(now, "dora-settled", "dora", "model:managed/m", "USD", 1)); err != nil {
			t.Fatal(err)
		}
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "dora-running", "dora", "USD", 800_000, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		type member struct {
			User   string           `json:"user"`
			Limits []memberLimitRow `json:"limits"`
			State  string           `json:"limit_state"`
		}
		check := func(shared int) {
			t.Helper()
			var directory struct {
				People []member `json:"people"`
			}
			readAsAdmin(t, e, "people", &directory)
			var got struct {
				Budget struct {
					Zone    string   `json:"month_timezone"`
					Members []member `json:"members"`
					Near    []struct {
						User  string  `json:"user"`
						Spent float64 `json:"spent"`
						Limit float64 `json:"limit"`
					} `json:"near_budget"`
				} `json:"budget"`
			}
			readAsAdmin(t, e, "overview", &got)
			if got.Budget.Zone != "UTC" || len(got.Budget.Members) != len(directory.People) {
				t.Fatalf("budget: %+v", got.Budget)
			}
			for i, want := range directory.People {
				own := got.Budget.Members[i]
				if own.User != want.User || own.State != want.State {
					t.Errorf("%s is %s, Members says %s", own.User, own.State, want.State)
				}
				if want.User != "dora" {
					if len(own.Limits) != 0 { // nobody else is listed
						t.Errorf("%s: %+v", own.User, own.Limits)
					}
					continue
				}
				if len(own.Limits) != 2+shared || len(want.Limits) != 2+shared || own.Limits[0].Period != quota.Daily || own.Limits[0].State != limitReached {
					t.Fatalf("dora: %+v, Members has %+v", own.Limits, want.Limits)
				}
				for _, l := range own.Limits {
					if !slices.ContainsFunc(want.Limits, func(m memberLimitRow) bool { return reflect.DeepEqual(l, m) }) {
						t.Errorf("Members has no %+v", l)
					}
					if l.Layer == quota.LayerPerson && l.Period == quota.Monthly && (*l.UsedPercent != 90 || l.State != limitNear) {
						t.Errorf("dora: %d%% %s", *l.UsedPercent, l.State)
					}
				}
			}
			for _, own := range got.Budget.Members {
				if own.User == "erin" && (own.State == limitUnknown) != (shared == 0) {
					t.Errorf("erin is %s", own.State)
				}
			}
			// Settled money alone is half of the limit. The daily limit has no month.
			if near := got.Budget.Near; len(near) != 1 || near[0].User != "dora" || near[0].Spent != 1.8 || near[0].Limit != 2 {
				t.Errorf("near a limit: %+v", near)
			}
		}
		check(1)
		// Unread groups of one member leave the shared limit of the group unknown.
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='{' WHERE id='erin'`)
		check(0)
		// The personal limit of a member applies whatever the groups are, so it still warns.
		// The daily one is spent, which alone would settle the state.
		put(limitsMember+"dora", `{"revision":1,"limits":[{"period":"monthly","currency":"USD","amount":2000000}]}`)
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='{' WHERE id='dora'`)
		var got struct {
			Budget struct {
				Members []member `json:"members"`
				Near    []struct {
					User  string  `json:"user"`
					Spent float64 `json:"spent"`
				} `json:"near_budget"`
			} `json:"budget"`
		}
		readAsAdmin(t, e, "overview", &got)
		if near := got.Budget.Near; len(near) != 1 || near[0].User != "dora" || near[0].Spent != 1.8 {
			t.Errorf("near a limit without groups: %+v", near)
		}
		if !slices.ContainsFunc(got.Budget.Members, func(m member) bool { return m.User == "dora" && m.State == limitUnknown && len(m.Limits) == 0 }) {
			t.Errorf("dora without groups: %+v", got.Budget.Members)
		}
	})
}

// The answer has limits only for the people that the page can list.
func TestOverviewLimitsOnlyForListedPeople(t *testing.T) {
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":10000000}]}`, 200)
	for i := range overviewMembersShown + 5 {
		user := fmt.Sprintf("m%02d", i)
		if ok, err := e.g.Access.EnsureUser(user, "", "", []string{"eng"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		if err := e.g.Ledger.Record(pricedModelRow(time.Now(), "r-"+user, user, "model:managed/m", "USD", 9-float64(i)/100)); err != nil {
			t.Fatal(err)
		}
	}
	var got struct {
		ByPerson []struct {
			User string `json:"user"`
		} `json:"by_person"`
		Budget struct {
			Members []struct {
				User   string           `json:"user"`
				Limits []memberLimitRow `json:"limits"`
			} `json:"members"`
			Near []struct{} `json:"near_budget"`
		} `json:"budget"`
	}
	readAsAdmin(t, e, "overview", &got)
	listed := map[string]bool{}
	for _, p := range got.ByPerson[:overviewMembersShown] {
		listed[p.User] = true
	}
	for _, m := range got.Budget.Members {
		if listed[m.User] != (len(m.Limits) == 1) {
			t.Errorf("%s: listed %v, %d limits", m.User, listed[m.User], len(m.Limits))
		}
	}
	if len(got.Budget.Near) != overviewMembersShown+5 {
		t.Errorf("%d people near a limit", len(got.Budget.Near))
	}
}
