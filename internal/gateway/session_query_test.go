package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSessionQueryScopesAndCharges(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "secret-route", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"secret-route","revision":0}`, 200)
	const member = "/portal/api/sessions"
	const admin = "/admin/api/sessions"
	for _, url := range []string{member, admin} {
		limitsRequest(t, e, "GET", url, "", "", "", 401)
		limitsRequest(t, e, "GET", url, "", "kb", "", 403)
		limitsRequest(t, e, "GET", url, "alice", "kb", "", 403)
	}
	limitsRequest(t, e, "GET", admin, "bob", "", "", 403)
	limitsRequest(t, e, "GET", member+"?user=alice", "bob", "", "", 400)
	for _, invalid := range []string{"offset=-1", "limit=101", "infer=maybe", "from=2026-01-01", "limit=1&limit=2"} {
		limitsRequest(t, e, "GET", member+"?"+invalid, "bob", "", "", 400)
	}
	var ids []string
	for i := 0; i < 3; i++ {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(slotChat))
		r.Header.Set("Authorization", "Bearer kb")
		r.Header.Set("X-Tollarch-Session-Id", "internal-task-key")
		r.Header.Set("User-Agent", "codex/1")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != 200 {
			t.Fatalf("inference %d %s", w.Code, w.Body)
		}
		ids = append(ids, w.Header().Get("X-Tollarch-Request-Id"))
	}
	get := func(path string) string {
		t.Helper()
		w := limitsRequest(t, e, "GET", path, "bob", "", "", 200)
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("cacheable session")
		}
		for _, secret := range []string{"internal-task-key", "secret-route", "managed/", "bob", "key_id", "channel_id", "attempts_json", "upstream_model", "principal_kind"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Fatalf("member received %q", secret)
			}
		}
		return w.Body.String()
	}
	var list struct {
		Sessions []struct {
			ID, Source, Model, Client string
			Requests                  int
			Costs                     map[string]int64 `json:"cost_microdollars"`
		}
	}
	body := get(member)
	if json.Unmarshal([]byte(body), &list) != nil || len(list.Sessions) != 1 {
		t.Fatalf("list %s", body)
	}
	s := list.Sessions[0]
	if len(s.ID) != 64 || s.Source != "header" || s.Model != "tollarch/coding" || s.Client != "codex" || s.Requests != 3 || s.Costs["USD"] != 54 {
		t.Fatalf("summary %s", body)
	}
	detail := get(member + "/" + s.ID + "?limit=1&offset=1")
	var page struct {
		Steps []struct {
			ID string `json:"request_id"`
		}
		Total int
	}
	if json.Unmarshal([]byte(detail), &page) != nil || page.Total != 3 || len(page.Steps) != 1 || page.Steps[0].ID != ids[1] {
		t.Fatalf("page %s", detail)
	}
	for _, id := range []string{s.ID, strings.Repeat("b", 64), "bad-id"} {
		w := limitsRequest(t, e, "GET", member+"/"+id, "carol", "", "", 404)
		if strings.Contains(w.Body.String(), s.ID) {
			t.Fatal("disclosed foreign task")
		}
	}
	if other := limitsRequest(t, e, "GET", member, "carol", "", "", 200); !strings.Contains(other.Body.String(), `"sessions": []`) && !strings.Contains(other.Body.String(), `"sessions":[]`) {
		t.Fatal("mixed owners")
	}
	if w := limitsRequest(t, e, "GET", admin+"/"+s.ID, "alice", "", "", 200); !strings.Contains(w.Body.String(), "bob") {
		t.Fatal("missing admin owner")
	}
}

func TestSessionQueryInferredWindows(t *testing.T) {
	e := limitsFixture(t)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	svc := access.PrincipalKindService
	for i, minute := range []int{0, 14, 28, 44, 45, 46, 47, 48, 49} {
		row := meter.Row{Time: start.Add(time.Duration(minute) * time.Minute), RequestID: string(rune('a' + i)), Status: "denied", User: "bob", KeyID: "key1", Client: "codex", Capability: "model:managed/demo", RequestedModel: "demo", PriceSource: "no_egress", Microdollars: new(int64)}
		switch i {
		case 4:
			row.PrincipalKind = &svc
		case 5:
			row.Client = "cursor"
		case 6:
			row.KeyID = "key2"
		case 7:
			row.RequestedModel = "other"
		case 8:
			row.KeyID = ""
		}
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	const url = "/portal/api/sessions"
	const dates = "?from=2026-07-01&to=2026-07-01"
	get := func(path string) string { return limitsRequest(t, e, "GET", path, "bob", "", "", 200).Body.String() }
	if strings.Contains(get(url+dates), "inferred") {
		t.Fatal("inference enabled by default")
	}
	var list struct {
		Sessions []struct {
			ID, Source string
			Requests   int
		}
		Total int
	}
	raw := get(url + dates + "&infer=1&limit=1&offset=4")
	if json.Unmarshal([]byte(raw), &list) != nil || list.Total != 5 || len(list.Sessions) != 1 || list.Sessions[0].Requests != 3 || list.Sessions[0].Source != "inferred" {
		t.Fatalf("wrong grouping %s", raw)
	}
	id := list.Sessions[0].ID
	limitsRequest(t, e, "GET", url+"/"+id+dates, "bob", "", "", 404)
	if detail := get(url + "/" + id + dates + "&infer=1"); strings.Count(detail, `"request_id"`) != 3 {
		t.Fatalf("wrong inferred timeline %s", detail)
	}
}

func TestTaskRangeAcceptsExactTimes(t *testing.T) {
	now := time.Date(2026, 12, 23, 2, 21, 0, 0, time.UTC)
	for query, want := range map[string][2]string{
		"from=2026-12-22T16:00:00Z&to=2026-12-23T16:00:00Z":               {"2026-12-22T16:00:00Z", "2026-12-23T16:00:00Z"},
		"from=2026-12-23T00:00:00%2B08:00&to=2026-12-24T00:00:00%2B08:00": {"2026-12-22T16:00:00Z", "2026-12-23T16:00:00Z"},
		"from=2026-12-22&to=2026-12-23":                                   {"2026-12-22T00:00:00Z", "2026-12-24T00:00:00Z"},
		"":                                                                {"2026-12-01T00:00:00Z", "2026-12-24T00:00:00Z"},
	} {
		page, ok := parseTaskPage(query, now)
		if got := [2]string{page.From.Format(time.RFC3339), page.To.Format(time.RFC3339)}; !ok || got != want {
			t.Errorf("%q = %v %v, want %v", query, got, ok, want)
		}
	}
	// Days in the reader's zone are counted as UTC days are, over a clock change too.
	for query, want := range map[string]int{
		"from=2026-12-22&to=2026-12-23":                     2,
		"from=2026-12-22T16:00:00Z&to=2026-12-23T16:00:00Z": 1,
		"from=2026-12-01T16:00:00Z&to=2026-12-23T16:00:00Z": 22,
		"from=2026-03-07T05:00:00Z&to=2026-03-09T04:00:00Z": 2, // 47 hours
		"from=2026-11-01T04:00:00Z&to=2026-11-02T05:00:00Z": 1, // 25 hours
	} {
		if page, ok := parseTaskPage(query, now); !ok || page.Days != want {
			t.Errorf("%q = %d days %v, want %d", query, page.Days, ok, want)
		}
	}
	// Both forms share the limit of five years.
	for query, want := range map[string]bool{
		"from=2021-12-23&to=2026-12-23":                     true,
		"from=2021-12-22&to=2026-12-23":                     false,
		"from=2021-12-23T16:00:00Z&to=2026-12-24T16:00:00Z": true,
		"from=2021-12-23T16:00:00Z&to=2026-12-24T16:00:01Z": false,
	} {
		if _, ok := parseTaskPage(query, now); ok != want {
			t.Errorf("%q accepted = %v, want %v", query, ok, want)
		}
	}
	for _, query := range []string{"from=2026-12-22T16:00:00Z", "to=2026-12-22T16:00:00Z", "from=2026-12-23T16:00:00Z&to=2026-12-23T16:00:00Z",
		"from=2026-12-22T16:00&to=2026-12-23T16:00:00Z", "from=2020-12-22T16:00:00Z&to=2026-12-23T16:00:00Z"} {
		if _, ok := parseTaskPage(query, now); ok {
			t.Errorf("%q was accepted", query)
		}
	}
}

func TestSessionTimelineProjectsUsageAndActivity(t *testing.T) {
	e := limitsFixture(t)
	hash := strings.Repeat("a", 64)
	now := time.Now().UTC()
	start := now.Add(-time.Hour)
	path := "/portal/api/sessions/" + hash + "?from=" + start.Add(-time.Hour).Format(time.DateOnly) + "&to=" + now.Format(time.DateOnly)
	for i := range 6 {
		row := meter.Row{RequestID: string(rune('a' + i)), Time: start.Add(time.Duration(i) * time.Minute), User: "bob",
			Capability: "model:managed/private-target", RequestedModel: "tollarch/coding", SlotRevision: 1,
			SessionKeyHash: hash, SessionSource: "header", Status: "ok", Plugin: "private-provider"}
		if i > 0 {
			row.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 100}, {Dim: "output_tokens", Quantity: 11}, {Dim: "cache_read_tokens", Quantity: 0}}
		}
		if i == 1 {
			row.Dims = row.Dims[:2]
			row.Attempts = []meter.Attempt{{}, {Dims: row.Dims, CacheReadZero: true}}
		}
		if i == 2 {
			row.Dims[2].Quantity = 20
		}
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	check := func(active bool) {
		t.Helper()
		w := limitsRequest(t, e, "GET", path, "bob", "", "", 200)
		var body struct {
			Session struct {
				Active  *bool
				Warning int `json:"cache_warning_since"`
			}
			Steps []map[string]any
		}
		if json.Unmarshal(w.Body.Bytes(), &body) != nil || len(body.Steps) < 6 ||
			body.Session.Active == nil || *body.Session.Active != active || body.Session.Warning != 6 ||
			body.Steps[0]["input_tokens"] != nil || body.Steps[0]["cache_read_tokens"] != nil ||
			body.Steps[1]["input_tokens"] != float64(100) || body.Steps[1]["cache_read_tokens"] != float64(0) ||
			body.Steps[2]["input_tokens"] != float64(120) || body.Steps[2]["cache_read_tokens"] != float64(20) ||
			body.Steps[1]["output_tokens"] != float64(11) || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("unexpected timeline %s", w.Body)
		}
	}
	check(false)
	seedPendingSlot(t, e, "tollarch/coding")
	_, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: "still-running", UserID: "bob", CreatedAt: start.Add(30 * time.Minute),
		Capability: "model:managed/private-target", RequestedModel: "tollarch/coding", SlotRevision: 1, SessionKeyHash: hash, SessionSource: "header"})
	if err != nil {
		t.Fatal(err)
	}
	check(true)
}
