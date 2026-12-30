package gateway

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestDirectoryNamesSecurityMatrix(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, aliceCookie, bobCookie := newSelfhostSecurityEnv(t, publicURL)

	type credKind string
	const (
		credAnon           credKind = "anonymous"
		credMemberKey      credKind = "member_key"
		credAdminKey       credKind = "admin_key"
		credMemberCookie   credKind = "member_cookie"
		credAdminCookie    credKind = "admin_cookie"
		credAdminCookieKey credKind = "admin_cookie_plus_key"
		credXAPIKeyAdmin   credKind = "x_api_key_admin"
	)

	send := func(cred credKind) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/admin/api/directory/names", nil)
		switch cred {
		case credMemberKey:
			req.Header.Set("Authorization", "Bearer bob-data-key-marker")
		case credAdminKey:
			req.Header.Set("Authorization", "Bearer alice-data-key-marker")
		case credMemberCookie:
			req.Header.Set("Origin", publicURL)
			req.AddCookie(bobCookie)
		case credAdminCookie:
			req.Header.Set("Origin", publicURL)
			req.AddCookie(aliceCookie)
		case credAdminCookieKey:
			req.Header.Set("Origin", publicURL)
			req.AddCookie(aliceCookie)
			req.Header.Set("Authorization", "Bearer alice-data-key-marker")
		case credXAPIKeyAdmin:
			req.Header.Set("x-api-key", "alice-data-key-marker")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		g.Bus.Wait()
		return w
	}

	cases := []struct {
		cred credKind
		want int
	}{
		{credAnon, http.StatusUnauthorized},
		{credMemberKey, http.StatusForbidden},
		{credAdminKey, http.StatusForbidden},
		{credXAPIKeyAdmin, http.StatusForbidden},
		{credMemberCookie, http.StatusForbidden},
		{credAdminCookieKey, http.StatusForbidden},
		{credAdminCookie, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(string(tc.cred), func(t *testing.T) {
			w := send(tc.cred)
			if w.Code != tc.want {
				t.Fatalf("GET /admin/api/directory/names (%s) = %d, want %d: %s", tc.cred, w.Code, tc.want, w.Body.String())
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Fatalf("Cache-Control = %q, want no-store", got)
			}
			if w.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatal("missing X-Tollarch-Request-Id")
			}
		})
	}
}

func TestDirectoryNamesCompactAndSkipsLedgerAndQuota(t *testing.T) {
	e, _ := storedEnv(t)
	e.g.Cfg.Users["alice"] = config.User{Name: "Alice Admin", Email: "alice@example.test", Groups: []string{"admins"}}
	e.g.Cfg.Users["bob"] = config.User{Name: "Bob Member", Email: "bob@example.test", Groups: []string{"eng"}}

	ctx := context.Background()
	zeroRev := uint64(0)
	svc, err := e.g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{
		Revision: &zeroRev,
		Name:     "Nightly Report",
		Owner:    "alice",
		Groups:   []string{"eng"},
	}, access.AuditEvent{Actor: "alice", Action: "service_account.create", RequestID: "req-sa-1"})
	if err != nil {
		t.Fatal(err)
	}

	// Prove zero ledger/quota reads: remove ledger_events and quota tables and detach Ledger.
	db := e.g.Access.Store().(*access.SQLiteStore).DB()
	for _, table := range []string{"ledger_events", "quota_reservations", "usage_window_rollups"} {
		if _, err := db.Exec("DROP TABLE IF EXISTS " + table); err != nil {
			t.Fatal(err)
		}
	}
	e.g.Ledger = nil

	code, body, raw := e.do(http.MethodGet, "/admin/api/directory/names", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/directory/names = %d: %s", code, raw)
	}

	// Ensure response contains ONLY people[{user,name}] and service_accounts[{id,name}].
	for key := range body {
		if key != "people" && key != "service_accounts" {
			t.Fatalf("unexpected top-level key %q in directory response: %s", key, raw)
		}
	}
	peopleList, ok := body["people"].([]any)
	if !ok || len(peopleList) < 2 {
		t.Fatalf("expected >= 2 people, got %s", raw)
	}
	foundNames := map[string]string{}
	for _, item := range peopleList {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("person entry is not an object: %#v", item)
		}
		if len(m) != 2 {
			t.Fatalf("person entry has unexpected extra fields (must only have user and name): %#v", m)
		}
		u, _ := m["user"].(string)
		n, _ := m["name"].(string)
		foundNames[u] = n
	}
	if foundNames["alice"] != "Alice Admin" || foundNames["bob"] != "Bob Member" {
		t.Fatalf("unexpected people names: %#v", foundNames)
	}

	svcList, ok := body["service_accounts"].([]any)
	if !ok || len(svcList) != 1 {
		t.Fatalf("expected 1 service account, got %s", raw)
	}
	svcObj := svcList[0].(map[string]any)
	if len(svcObj) != 2 || svcObj["id"] != svc.ID || svcObj["name"] != "Nightly Report" {
		t.Fatalf("unexpected service_account entry: %#v", svcObj)
	}

	// INV-03: when service_accounts cannot be read, omit the field instead of returning an empty slice.
	if _, err := db.Exec("DROP TABLE service_accounts"); err != nil {
		t.Fatal(err)
	}
	code, body2, raw2 := e.do(http.MethodGet, "/admin/api/directory/names", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/directory/names with unreadable service_accounts = %d: %s", code, raw2)
	}
	if _, exists := body2["service_accounts"]; exists {
		t.Fatalf("INV-03 violation: service_accounts should be omitted when unreadable, got %s", raw2)
	}
	if _, ok := body2["people"].([]any); !ok {
		t.Fatalf("people should still be present when service_accounts is unreadable: %s", raw2)
	}
}

// A list with people missing must not look complete (INV-03).
func TestDirectoryNamesRefusesAnIncompletePeopleList(t *testing.T) {
	e, _ := storedEnv(t)
	db := e.g.Access.Store().(*access.SQLiteStore).DB()
	add := `INSERT INTO principals(id, name, email, provisioned, created_at, updated_at) VALUES(?, ?, '', ?, '', '')`
	if _, err := db.Exec(add, "carol", "Carol Member", 1); err != nil {
		t.Fatal(err)
	}
	if code, _, raw := e.do(http.MethodGet, "/admin/api/directory/names", "ka", nil); code != http.StatusOK || !strings.Contains(raw, "Carol Member") {
		t.Fatalf("directory before the damage = %d: %s", code, raw)
	}
	if _, err := db.Exec(add, "damaged", "Damaged", "not a number"); err != nil {
		t.Fatal(err)
	}
	code, body, raw := e.do(http.MethodGet, "/admin/api/directory/names", "ka", nil)
	if code != http.StatusServiceUnavailable || !strings.Contains(raw, `"ledger_unavailable"`) {
		t.Fatalf("directory with a damaged row = %d: %s, want 503 ledger_unavailable", code, raw)
	}
	if _, listed := body["people"]; listed {
		t.Fatalf("a failed read must not list people: %s", raw)
	}
	// The full list keeps its behavior.
	if code, _, raw := e.do(http.MethodGet, "/admin/api/people", "ka", nil); code != http.StatusOK {
		t.Fatalf("/admin/api/people with a damaged row = %d: %s", code, raw)
	}
}

// auditEventReads counts the statements that read audit_events once
// countAuditEventReads has put a view in its place.
var auditEventReads atomic.Int64

func init() {
	sqlite.MustRegisterScalarFunction("test_count_audit_read", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		auditEventReads.Add(1)
		return int64(1), nil
	})
}

func countAuditEventReads(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, stmt := range []string{
		`ALTER TABLE audit_events RENAME TO audit_events_stored`,
		`CREATE VIEW audit_events AS SELECT * FROM audit_events_stored WHERE test_count_audit_read() = 1`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAuditIncludeConfigOptOutAndLegacyParity(t *testing.T) {
	e, _ := storedEnv(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)

	recordRequests(t, e,
		meter.Row{Time: now, RequestID: "req-1", User: "bob", Capability: "model:gpt-5", RequestedModel: "gpt-5", Status: "ok"},
		meter.Row{Time: now.Add(time.Minute), RequestID: "req-2", User: "alice", Capability: "channel:probe/dep", RequestedModel: "gpt-5", Origin: meter.OriginTest, Status: "ok"},
	)
	if _, err := e.g.Access.InsertAuditEvent(context.Background(), access.AuditEvent{
		ID:         "cfg-1",
		RequestID:  "req-cfg-1",
		Actor:      "alice",
		Action:     "group.create",
		TargetKind: "group",
		TargetID:   "eng",
		CreatedAt:  now,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Default /admin/api/audit preserves legacy config_events and config_matched.
	code, legacy, legacyRaw := e.do(http.MethodGet, "/admin/api/audit?limit=50", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("legacy /admin/api/audit = %d: %s", code, legacyRaw)
	}
	cfgEvents, ok := legacy["config_events"].([]any)
	if !ok || len(cfgEvents) != 1 {
		t.Fatalf("expected 1 legacy config_event, got %s", legacyRaw)
	}
	if legacy["config_matched"] != float64(1) {
		t.Fatalf("expected config_matched=1, got %v", legacy["config_matched"])
	}

	// 2. Opt-out via include_config=0 and include_config=false omits config_events/config_matched
	// and preserves identical request-record fields.
	for _, opt := range []string{"include_config=0", "include_config=false", "include_config=FALSE"} {
		code, optOut, raw := e.do(http.MethodGet, "/admin/api/audit?limit=50&"+opt, "ka", nil)
		if code != http.StatusOK {
			t.Fatalf("/admin/api/audit?%s = %d: %s", opt, code, raw)
		}
		if _, has := optOut["config_events"]; has {
			t.Fatalf("%s should omit config_events, got %s", opt, raw)
		}
		if _, has := optOut["config_matched"]; has {
			t.Fatalf("%s should omit config_matched, got %s", opt, raw)
		}
		for _, field := range []string{"matched", "hidden_tests", "unknown_origin"} {
			if optOut[field] != legacy[field] {
				t.Fatalf("%s field %q = %v, want %v", opt, field, optOut[field], legacy[field])
			}
		}
	}

	// 3. kind=config remains unchanged even if include_config=0 is passed alongside it.
	code, cfgOnly, cfgRaw := e.do(http.MethodGet, "/admin/api/audit?kind=config&include_config=0", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("kind=config = %d: %s", code, cfgRaw)
	}
	if events, ok := cfgOnly["config_events"].([]any); !ok || len(events) != 1 {
		t.Fatalf("kind=config lost config_events: %s", cfgRaw)
	}

	// 4. CSV export remains unchanged.
	code, _, csvRaw := e.do(http.MethodGet, "/admin/api/audit.csv", "ka", nil)
	if code != http.StatusOK || !strings.Contains(csvRaw, "req-1") {
		t.Fatalf("/admin/api/audit.csv = %d: %s", code, csvRaw)
	}

	// 5. The opt-out does not read the change history at all; the legacy request does.
	countAuditEventReads(t, e.g.Access.Store().(*access.SQLiteStore).DB())
	for _, tc := range []struct {
		query string
		reads bool
	}{{"", true}, {"&include_config=1", true}, {"&include_config=0", false}, {"&include_config=false", false}} {
		auditEventReads.Store(0)
		code, body, raw := e.do(http.MethodGet, "/admin/api/audit?limit=50"+tc.query, "ka", nil)
		if code != http.StatusOK || body["matched"] != float64(1) {
			t.Fatalf("/admin/api/audit?limit=50%s = %d: %s", tc.query, code, raw)
		}
		if got := auditEventReads.Load(); (got > 0) != tc.reads {
			t.Fatalf("/admin/api/audit?limit=50%s read audit_events %d times, want reads: %v", tc.query, got, tc.reads)
		}
	}
}

func seedMultiMonthTracesFixture(tb testing.TB, days, perDay, configCount int) (*Gateway, time.Time) {
	tb.Helper()
	dir := tb.TempDir()
	path := filepath.Join(dir, "tollarch.db")
	users := map[string]config.User{
		"alice": {Name: "Alice Admin", Groups: []string{"admins"}},
	}
	for i := range 8 {
		uid := fmt.Sprintf("member-%d", i)
		users[uid] = config.User{Name: fmt.Sprintf("Member %d", i), Groups: []string{"eng"}}
	}
	cfg := &config.Config{
		PublicURL: "http://tollarch.test",
		Database:  path,
		Users:     users,
		Keys:      []config.Key{{Key: "ka", User: "alice"}},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
		},
	}
	g := New(cfg, nil, meter.New(), catalog.New())
	if err := g.Access.UseStore(path); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if st := g.Access.Store(); st != nil {
			_ = st.Close()
		}
	})
	if err := g.Ledger.AttachStore(g.Access.Store()); err != nil {
		tb.Fatal(err)
	}
	ctx := context.Background()
	zeroRev := uint64(0)
	for i := range 3 {
		if _, err := g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{
			Revision: &zeroRev,
			Name:     fmt.Sprintf("Worker %d", i),
			Owner:    "alice",
			Groups:   []string{"eng"},
		}, access.AuditEvent{Actor: "alice", Action: "service_account.create", RequestID: fmt.Sprintf("req-sa-%d", i)}); err != nil {
			tb.Fatal(err)
		}
	}

	end := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	start := end.AddDate(0, 0, -days)
	attempts := []meter.Attempt{
		{Status: "error", HTTPStatus: 429, ConnectionID: "conn-a", DeploymentID: "dep-a", SupplierName: "Provider A", AccountName: "Primary", LatencyMS: 90},
		{Status: "ok", HTTPStatus: 200, ConnectionID: "conn-b", DeploymentID: "dep-b", SupplierName: "Provider B", AccountName: "Backup", UpstreamModel: "gpt-5", LatencyMS: 210},
	}
	dims := []meter.Dim{
		{Dim: "input_tokens", Quantity: 1200, UnitPrice: 2e-6, Currency: "USD", Cost: 0.0024},
		{Dim: "output_tokens", Quantity: 300, UnitPrice: 1e-5, Currency: "USD", Cost: 0.003},
	}

	for d := range days {
		dayTime := start.AddDate(0, 0, d)
		for n := range perDay {
			at := dayTime.Add(time.Duration(n) * time.Hour)
			reqID := fmt.Sprintf("req-d%03d-n%02d", d, n)
			origin := meter.OriginClient
			capName := "model:gpt-5"
			if n == perDay-1 {
				origin = meter.OriginTest
				capName = "channel:probe/dep-a"
			}
			srcCtx := meter.WithSource(ctx, meter.Source{Origin: origin})
			id, err := g.Ledger.BeginAttempt(srcCtx, meter.AttemptIntent{
				RequestID:      reqID,
				UserID:         fmt.Sprintf("member-%d", n%8),
				Capability:     capName,
				RequestedModel: "gpt-5",
				Client:         "codex",
				CreatedAt:      at,
			})
			if err != nil {
				tb.Fatal(err)
			}
			status := "ok"
			if n%5 == 1 {
				status = "error"
			}
			micros := int64(5400)
			if err := g.Ledger.SettleAttempt(ctx, meter.AttemptSettlement{
				ID:           id,
				Status:       status,
				LatencyMS:    300,
				Microdollars: &micros,
				Currency:     "USD",
				PriceSource:  "catalog",
				Dims:         dims,
				Attempts:     attempts,
				SettledAt:    at.Add(300 * time.Millisecond),
			}); err != nil {
				tb.Fatal(err)
			}
		}
	}

	for i := range configCount {
		if _, err := g.Access.InsertAuditEvent(ctx, access.AuditEvent{
			ID:         fmt.Sprintf("cfg-%04d", i),
			RequestID:  fmt.Sprintf("req-cfg-%04d", i),
			Actor:      "alice",
			Action:     "group.update",
			TargetKind: "group",
			TargetID:   "eng",
			CreatedAt:  start.Add(time.Duration(i) * time.Hour),
		}); err != nil {
			tb.Fatal(err)
		}
	}
	return g, end
}

func TestTracesMultiMonthFixtureBoundedVsUnbounded(t *testing.T) {
	// 180 days * 10 rows/day = 1,800 rows (9 client + 1 admin test per day) + 200 config events.
	const days, perDay = 180, 10
	g, end := seedMultiMonthTracesFixture(t, days, perDay, 200)
	h := g.Handler()
	sevenDaysAgo := end.AddDate(0, 0, -7)

	getJSON := func(query string) listedRequests {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/api/audit?"+query, nil)
		req.Header.Set("Authorization", "Bearer ka")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var got listedRequests
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil {
			t.Fatalf("GET /admin/api/audit?%s = %d %v %s", query, w.Code, err, w.Body.String())
		}
		return got
	}

	// 1. Bounded 7-day live poll (limit=50, include_config=0, from/to = 7d).
	q7d := url.Values{
		"limit":          {"50"},
		"include_config": {"0"},
		"from":           {sevenDaysAgo.Format(time.RFC3339)},
		"to":             {end.Format(time.RFC3339)},
	}.Encode()
	got7d := getJSON(q7d)
	// 7 days * 9 non-test rows = 63 matched, 50 on page 1.
	if got7d.Matched != 63 || len(got7d.Rows) != 50 || got7d.Summary.Calls != 63 {
		t.Fatalf("7d bounded poll got matched=%d rows=%d summary.calls=%d, want 63/50/63", got7d.Matched, len(got7d.Rows), got7d.Summary.Calls)
	}
	// Page 2 returns remaining 13 rows.
	got7dP2 := getJSON(q7d + "&offset=50")
	if got7dP2.Matched != 63 || len(got7dP2.Rows) != 13 {
		t.Fatalf("7d bounded poll page 2 got matched=%d rows=%d, want 63/13", got7dP2.Matched, len(got7dP2.Rows))
	}

	// 2. Origin filtering within 7-day window: origin=all includes the 7 admin tests (70 total).
	got7dAll := getJSON(q7d + "&origin=all")
	if got7dAll.Matched != 70 || got7dAll.Summary.Calls != 70 {
		t.Fatalf("7d origin=all got matched=%d calls=%d, want 70", got7dAll.Matched, got7dAll.Summary.Calls)
	}

	// 3. Explicit all-history query (no from/to) returns all 180 * 9 = 1,620 non-test rows.
	gotAll := getJSON("limit=50&include_config=0")
	if gotAll.Matched != days*(perDay-1) || len(gotAll.Rows) != 50 || gotAll.Summary.Calls != days*(perDay-1) {
		t.Fatalf("all-history query got matched=%d rows=%d calls=%d, want %d/50/%d", gotAll.Matched, len(gotAll.Rows), gotAll.Summary.Calls, days*(perDay-1), days*(perDay-1))
	}

	// 4. Exact request_id lookup for a 150-day-old record works without date bounds (even for a test).
	oldTestID := "req-d030-n09"
	gotExact := getJSON("request_id=" + oldTestID + "&limit=1&include_config=0")
	if gotExact.Matched != 1 || len(gotExact.Rows) != 1 || gotExact.Rows[0].RequestID != oldTestID {
		t.Fatalf("exact request_id lookup for %s got matched=%d rows=%v", oldTestID, gotExact.Matched, requestIDs(gotExact.Rows))
	}

	// 5. CSV export for 7-day window matches the 63 matched rows (header + 63 data rows).
	csvQuery := url.Values{
		"from": {sevenDaysAgo.Format(time.RFC3339)},
		"to":   {end.Format(time.RFC3339)},
	}.Encode()
	csvReq := httptest.NewRequest(http.MethodGet, "/admin/api/audit.csv?"+csvQuery, nil)
	csvReq.Header.Set("Authorization", "Bearer ka")
	csvW := httptest.NewRecorder()
	h.ServeHTTP(csvW, csvReq)
	if csvW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/audit.csv?%s = %d", csvQuery, csvW.Code)
	}
	records, err := csv.NewReader(strings.NewReader(csvW.Body.String())).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 64 {
		t.Fatalf("7d CSV row count = %d (including header), want 64", len(records))
	}
}

func BenchmarkTracesPollMultiMonth(b *testing.B) {
	const days, perDay = 180, 10
	g, end := seedMultiMonthTracesFixture(b, days, perDay, 200)
	sevenDaysAgo := end.AddDate(0, 0, -7)
	h := g.Handler()

	doGet := func(path string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer ka")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("GET %s = %d: %s", path, w.Code, w.Body.String())
		}
	}

	boundedPath := "/admin/api/audit?" + url.Values{
		"limit":          {"50"},
		"include_config": {"0"},
		"from":           {sevenDaysAgo.Format(time.RFC3339)},
		"to":             {end.Format(time.RFC3339)},
	}.Encode()

	b.Run("before_people_endpoint", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			doGet("/admin/api/people")
		}
	})

	b.Run("after_directory_names_endpoint", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			doGet("/admin/api/directory/names")
		}
	})

	b.Run("before_unbounded_poll_with_config", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			doGet("/admin/api/audit?limit=50")
		}
	})

	b.Run("after_bounded_7d_poll_no_config", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			doGet(boundedPath)
		}
	})

	b.Run("after_bounded_7d_poll_evidence_cost", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			doGet(boundedPath + "&cost=known")
		}
	})

	b.Run("before_unbounded_poll_evidence_cost", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			doGet("/admin/api/audit?limit=50&cost=known")
		}
	})
}

func TestAuditIncludeConfigFlag(t *testing.T) {
	for _, tc := range []struct {
		query string
		want  bool
	}{
		{"/admin/api/audit", true},
		{"/admin/api/audit?include_config=1", true},
		{"/admin/api/audit?include_config=true", true},
		{"/admin/api/audit?include_config=0", false},
		{"/admin/api/audit?include_config=false", false},
		{"/admin/api/audit?include_config=%20False%20", false},
	} {
		f, err := parseAudit(httptest.NewRequest(http.MethodGet, tc.query, nil), 500)
		if err != nil {
			t.Fatalf("parseAudit(%q) err: %v", tc.query, err)
		}
		if f.includeConfig != tc.want {
			t.Fatalf("parseAudit(%q).includeConfig = %v, want %v", tc.query, f.includeConfig, tc.want)
		}
	}
}
