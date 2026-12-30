package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/meter"
)

const spendService = "svc_0123456789abcdef0123456789abcdef"

var spendPages = []struct{ user, path string }{
	{"bob", "/portal/api/usage/daily"}, {"carol", "/portal/api/usage/daily"}, {"dan", "/portal/api/usage/daily"}, {"alice", "/portal/api/usage/daily"},
	{"bob", "/portal/api/usage?n=500"}, {"carol", "/portal/api/usage?n=500"}, {"alice", "/portal/api/usage?n=500"},
	{"alice", "/admin/api/usage"}, {"alice", "/admin/api/overview"}, {"alice", "/admin/api/people"},
}

// spendRows has every kind of row that the totals treat differently.
func spendRows() []meter.Row {
	micros := func(n int64) *int64 { return &n }
	tokens := func(currency, status string, cost float64) []meter.Dim {
		return []meter.Dim{{Dim: "input_tokens", Quantity: 11, Currency: currency, Cost: cost, PriceStatus: status}, {Dim: "output_tokens", Quantity: 7, Currency: currency, Cost: cost / 3, PriceStatus: status}}
	}
	answered := []meter.Attempt{{ID: "a", ConnectionID: "conn", DeploymentID: "dep", Plugin: "channel-dep", Status: "ok", HTTPStatus: 200, Dims: tokens("USD", "known", 0.1)}}
	limited := []meter.Attempt{{ID: "a", ConnectionID: "conn", DeploymentID: "dep", Plugin: "channel-dep", Status: "error", HTTPStatus: 429}}
	uncertain := []meter.Attempt{{ID: "a", ConnectionID: "conn", DeploymentID: "dep", Plugin: "channel-dep", Status: "unknown"}}
	service := access.PrincipalKindService
	return []meter.Row{
		{Capability: "model:managed/m", Status: "ok", Microdollars: micros(123_457), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", "known", 0.1), Attempts: answered},
		{Capability: "model:managed/m", Status: "succeeded", Microdollars: micros(77_001), Currency: "CNY", PriceSource: "catalog", Dims: tokens("CNY", "known", 0.2), Attempts: answered},
		{Capability: "model:mock/echo", Plugin: "model-mock", Status: "ok", Dims: tokens("USD", "known", 0.3)},
		{Capability: "model:mock/echo", Plugin: "model-mock", Status: "ok", Dims: append(tokens("USD", "known", 0.3), tokens("CNY", "known", 0.4)...)},
		{Capability: "model:managed/unpriced", Status: "ok", Dims: tokens("", "unknown", 0), Attempts: answered},
		{Capability: "model:managed/free", Status: "ok", Microdollars: micros(0), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", "known", 0), Attempts: answered},
		{Capability: "model:managed/m", Status: "denied", Error: "not_entitled"},
		{Capability: "model:managed/m", Status: "error", Error: "provider failed", CostPending: true, Attempts: limited},
		{Capability: "model:managed/m", Status: "error", Error: "provider failed", Microdollars: micros(5_003), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", "known", 0.1), Attempts: answered},
		{Capability: "model:managed/m", Status: "error", Error: "no route", CostPending: true, Skipped: []meter.SkippedChannel{{Plugin: "channel-dep", Reason: "rate_limited"}}},
		{Capability: "model:managed/m", Status: "unknown", Error: "acceptance", Attempts: uncertain},
		{Capability: "model:managed/m", Status: "aborted", CostPending: true, Attempts: answered},
		{Capability: "model:managed/m", RequestedModel: "tollarch/coding", SlotRevision: 1, Status: "ok", Microdollars: micros(31), Currency: "USD", PriceSource: "provider", Dims: tokens("USD", "known", 0.1), Attempts: answered},
		{Capability: "model:managed/n", RequestedModel: "tollarch/coding", SlotRevision: 2, Status: "denied", Error: "not_entitled"},
		{Capability: "skill:demo", Plugin: "skill-demo", Status: "ok"},
		{Capability: "mcp:docs", Plugin: "mcp-demo-docs", Status: "error", Error: "boom"},
		{Capability: "tool:web-search", Plugin: "search-mock", Status: "ok", Dims: []meter.Dim{{Dim: "calls", Quantity: 2, Currency: "CNY", Cost: 0.07, PriceStatus: "known"}}},
		{Capability: meter.ProbeCapability + "dep", Plugin: "channel-dep", Status: "ok", Microdollars: micros(900_001), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", "known", 0.9), Attempts: answered},
		{Capability: meter.ProbeCapability + "dep", Plugin: "channel-dep", Status: "error", Error: "x", CostPending: true, Attempts: uncertain},
		{User: spendService, PrincipalKind: &service, Capability: "model:managed/m", Status: "ok", Microdollars: micros(400_009), Currency: "USD", PriceSource: "rate_card", Dims: tokens("USD", "known", 0.4), Attempts: answered},
		{User: spendService, Capability: "model:managed/unpriced", Status: "ok", Dims: tokens("", "unknown", 0), Attempts: answered}, // from before rows had a kind
	}
}

// seedSpend writes every kind of row for every member around each boundary that
// a page has: the UTC month, the 30 days, the trend of the overview.
func seedSpend(t *testing.T, e *env) {
	t.Helper()
	now := time.Now().UTC()
	today := now.Truncate(24 * time.Hour)
	monthStart, monthEnd := keyMonthWindow(now)
	n := 0
	record := func(row meter.Row, at time.Time) {
		t.Helper()
		n++
		row.RequestID, row.Time = fmt.Sprintf("spend-%04d", n), at
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	// No two rows share a time, so that sums of floats have one order.
	after := func(at time.Time) time.Time { return at.Add(time.Duration(n) * time.Microsecond) }
	before := func(at time.Time) time.Time { return at.Add(-time.Duration(n+1) * time.Microsecond) }
	for _, at := range []func() time.Time{
		func() time.Time { return after(today.AddDate(0, 0, -400)) },
		func() time.Time { return before(today.AddDate(0, 0, -29)) }, func() time.Time { return after(today.AddDate(0, 0, -29)) },
		func() time.Time { return before(monthStart) }, func() time.Time { return after(monthStart) },
		func() time.Time { return after(today) },
		func() time.Time { return before(monthEnd) }, func() time.Time { return after(monthEnd) },
	} {
		for _, user := range []string{"alice", "bob", "carol", "dan"} {
			for _, row := range spendRows() {
				if row.User == "" {
					row.User = user
				}
				// carol only ever used the console, and dan sent no client name.
				row.KeyID, row.Key, row.Client = "key-"+user, "laptop", map[string]string{"alice": "codex", "bob": "claude-code", "carol": portalClient}[user]
				record(row, at())
			}
		}
	}
	for i, user := range []string{"bob", "carol", spendService} {
		if _, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{ID: fmt.Sprintf("att-%d", i), RequestID: fmt.Sprintf("running-%d", i), UserID: user,
			Capability: "model:managed/m", CreatedAt: after(today).Add(time.Duration(i+1) * time.Second)}); err != nil {
			t.Fatal(err)
		}
	}
	// A record from before rows had a plugin of their own.
	if err := e.g.Access.Store().WithTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(rebindFor(e, `UPDATE ledger_events SET plugin = '', channel_id = '', deployment_id = '' WHERE request_id IN (?, ?)`), "spend-0421", "spend-0429")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// spendPage is the answer of a page. Lists whose order is not decided by the
// server are sorted; the limits of a member are not read from the ledger.
func spendPage(t *testing.T, e *env, user, path string) string {
	t.Helper()
	var body any
	if w := limitsResponse(e, http.MethodGet, path, user, "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil {
		t.Fatalf("GET %s: %d %.300s", path, w.Code, w.Body)
	}
	var tidy func(any)
	tidy = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			delete(v, "limits")
			delete(v, "limit_state")
			for _, field := range v {
				tidy(field)
			}
		case []any:
			for _, item := range v {
				tidy(item)
			}
			slices.SortStableFunc(v, func(a, b any) int {
				x, _ := json.Marshal(a)
				y, _ := json.Marshal(b)
				return strings.Compare(string(x), string(y))
			})
		}
	}
	tidy(body)
	raw, err := json.MarshalIndent(body, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The pages read a few columns and leave the evidence of most rows in the
// database. A ledger in memory holds the complete rows, so the same rows there
// must give the same page, field by field.
func TestSpendPagesMatchCompleteRows(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		seedSpend(t, e)
		stored := e.g.Ledger
		whole := meter.New()
		if err := stored.Each(func(row meter.Row) {
			if err := whole.Record(row); err != nil {
				t.Error(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		for _, page := range spendPages {
			e.g.Ledger = stored
			narrow := spendPage(t, e, page.user, page.path)
			e.g.Ledger = whole
			complete := spendPage(t, e, page.user, page.path)
			if narrow == complete {
				continue
			}
			a, b := strings.Split(narrow, "\n"), strings.Split(complete, "\n")
			for i := range min(len(a), len(b)) {
				if a[i] != b[i] {
					t.Errorf("%s of %s, line %d: %s, complete rows give %s", page.path, page.user, i, a[i], b[i])
					break
				}
			}
		}
		e.g.Ledger = stored
		limit := int64(3_000_000)
		for _, scope := range []meter.SpendScope{{}, {UserID: "alice"}, {UserID: "bob"}, {UserID: spendService}, {UserID: "bob", DeploymentID: "dep"}, {UserID: "bob", ChannelID: "conn"}} {
			narrow, err := stored.CheckSoftBudget(t.Context(), scope, &limit)
			complete, wholeErr := whole.CheckSoftBudget(t.Context(), scope, &limit)
			if err != nil || wholeErr != nil || !reflect.DeepEqual(narrow, complete) || narrow.SpentMicrodollars == 0 {
				t.Errorf("soft budget of %+v: %+v, complete rows give %+v (%v, %v)", scope, narrow, complete, err, wholeErr)
			}
		}

		// The fixture reaches what it is for.
		daily := spendPage(t, e, "bob", "/portal/api/usage/daily")
		overview := spendPage(t, e, "alice", "/admin/api/overview")
		usage := spendPage(t, e, "alice", "/admin/api/usage")
		for want, in := range map[string]string{
			`"has_external_request": true`: daily, `"tollarch/coding"`: daily, `"unpriced_rows"`: daily, `"CNY"`: daily,
			`"user": "dan"`: overview, `"channel-dep"`: overview, `"` + spendService + `"`: usage,
		} {
			if !strings.Contains(in, want) {
				t.Errorf("no %s in the fixture", want)
			}
		}
		if page := spendPage(t, e, "carol", "/portal/api/usage/daily"); !strings.Contains(page, `"has_external_request": false`) {
			t.Error("a request from the console counts as an external one")
		}
	})
}

// The query for the mark must agree with auditOutcome, and look at all history.
func TestExternalRequestMarkFollowsTheOutcome(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if err := e.g.Ledger.Record(meter.Row{Time: time.Now().AddDate(-2, 0, 0), RequestID: "old", User: "bob", KeyID: "k", Client: "codex", Capability: "model:mock/echo", Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		check := func(column, value string, want bool) {
			t.Helper()
			if err := e.g.Access.Store().WithTx(t.Context(), func(tx *sql.Tx) error {
				_, err := tx.Exec(rebindFor(e, `UPDATE ledger_events SET `+column+` = ?`), value)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if page := spendPage(t, e, "bob", "/portal/api/usage/daily"); !strings.Contains(page, fmt.Sprintf(`"has_external_request": %v`, want)) {
				t.Errorf("%s %q: want %v", column, value, want)
			}
		}
		for _, status := range []string{"succeeded", "success", "error", "failed", "aborted", "pending", "inflight", "denied", "unknown", "", "ok"} {
			check("status", status, auditOutcome(status) == "ok")
		}
		check("client", portalClient, false)
		check("client", "", true)
		check("capability", meter.ProbeCapability+"d", false)
		check("capability", "model:mock/echo", true)
		check("key_id", "", false)
		check("key_id", "k", true)
		check("user_id", "carol", false)
	})
}

// ledgerReadCounter counts the reads of the ledger. It offers no read connection,
// so each read is one transaction.
type ledgerReadCounter struct {
	store access.Store
	reads int
}

func (s *ledgerReadCounter) Dialect() db.Dialect {
	return s.store.(interface{ Dialect() db.Dialect }).Dialect()
}

func (s *ledgerReadCounter) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.reads++
	return s.store.WithTx(ctx, fn)
}

// No page reads the ledger once per member.
func TestSpendPagesReadTheLedgerAFixedNumberOfTimes(t *testing.T) {
	const members, requests = 60, 6000
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Now().UTC()
		monthStart, _ := keyMonthWindow(now)
		attempts, err := json.Marshal([]meter.Attempt{{ID: "a", ConnectionID: "conn", DeploymentID: "dep", Plugin: "channel-dep", Status: "ok", HTTPStatus: 200, Warnings: []string{strings.Repeat("w", 900)}}})
		if err != nil {
			t.Fatal(err)
		}
		const dims = `[{"dim":"input_tokens","quantity":11,"unit_price":1,"currency":"USD","cost":0.1},{"dim":"output_tokens","quantity":7,"unit_price":1,"currency":"USD","cost":0.1}]`
		if err := e.g.Access.Store().WithTx(t.Context(), func(tx *sql.Tx) error {
			for i := range members {
				if _, err := tx.Exec(rebindFor(e, `INSERT INTO principals (id, name, provisioned, principal_kind, created_at, updated_at) VALUES (?, ?, 1, 'human', ?, ?)`),
					fmt.Sprintf("m%d", i), fmt.Sprintf("Member %d", i), now.Format(time.RFC3339), now.Format(time.RFC3339)); err != nil {
					return err
				}
			}
			insert, err := tx.Prepare(rebindFor(e, `INSERT INTO ledger_events (id, request_id, user_id, key_id, client, capability, plugin, channel_id, deployment_id, status,
				microdollars, currency, price_source, cost_pending, latency_ms, dims_json, attempts_json, raw_json, created_at)
				VALUES (?, ?, ?, 'k', 'codex', 'model:managed/m', 'channel-dep', 'conn', 'dep', 'ok', 1000, 'USD', 'rate_card', 0, 5, ?, ?, ?, ?)`))
			if err != nil {
				return err
			}
			defer insert.Close()
			for i := range requests {
				id, at := fmt.Sprintf("r%d", i), monthStart.Add(time.Duration(i)*time.Millisecond)
				if i%2 == 1 {
					at = at.AddDate(0, -3, 0)
				}
				user := fmt.Sprintf("m%d", i/2%members)
				if i%5 == 0 {
					user = "bob"
				}
				if _, err := insert.Exec(id, id, user, dims, string(attempts), strings.Repeat("r", 2000), at.Format("2006-01-02T15:04:05.000000000Z")); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		counted := &ledgerReadCounter{store: e.g.Access.Store()}
		if err := e.g.Ledger.AttachStore(counted); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			user, path string
			reads      int
		}{
			{"bob", "/portal/api/usage/daily", 2}, {"bob", "/portal/api/usage", 2},
			{"alice", "/admin/api/usage", 2}, {"alice", "/admin/api/overview", 4}, // the range, and three for the month and the limits as in Members
			{"alice", "/admin/api/people", 4}, // one for the requests without a known cost beside all limits
		} {
			best := time.Hour
			for range 3 {
				counted.reads = 0
				start := time.Now()
				if w := limitsResponse(e, http.MethodGet, tc.path, tc.user, "", ""); w.Code != http.StatusOK {
					t.Fatalf("GET %s: %d %.300s", tc.path, w.Code, w.Body)
				}
				best = min(best, time.Since(start))
			}
			t.Logf("%-26s %3d reads of the ledger, %v", tc.path, counted.reads, best.Round(100*time.Microsecond))
			if counted.reads != tc.reads {
				t.Errorf("%s read the ledger %d times, want %d", tc.path, counted.reads, tc.reads)
			}
		}
	})
}
