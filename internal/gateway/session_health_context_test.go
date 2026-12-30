package gateway

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSessionHealthContextCliffBoundaries(t *testing.T) {
	for _, tc := range []struct {
		threshold   string
		input, read int64
		want        string
	}{
		{"272000", 231199, 0, ""}, {"272000", 200000, 31200, "approaching"},
		{"272000", 271999, 0, "approaching"}, {"272000", 272000, 0, "triggered"},
		{"272000", 0, 272000, "triggered"}, {"272000", 1<<53 - 1, 1, ""},
		{"0", 300000, 0, ""}, {"-1", 300000, 0, ""}, {"1.5", 300000, 0, ""},
		{"9007199254740992", 1<<53 - 1, 0, ""}, {"null", 300000, 0, ""},
	} {
		var s sessionTotals
		ev := healthEvent("ignored", tc.input, tc.read)
		ev.AttemptsJSON = fmt.Sprintf(`[{"upstream_model":"private","context_threshold_tokens":%s}]`, tc.threshold)
		step, err := s.addProjected(ev, "tollarch/coding", false)
		if err != nil {
			t.Fatal(err)
		}
		c := step.ContextCliff
		if c != s.ContextCliff || (c == nil) != (tc.want == "") || c != nil && (c.Model != "tollarch/coding" || c.Status != tc.want ||
			c.ThresholdTokens != 272000 || c.InputTokens != tc.input+tc.read) {
			t.Fatalf("%+v got %+v", tc, c)
		}
	}
}

func TestSessionHealthContextCliffAttribution(t *testing.T) {
	var s sessionTotals
	const failed = `{"upstream_model":"hidden-a","http_status":429,"context_threshold_tokens":200}`
	const second = `{"upstream_model":"hidden-b","context_threshold_tokens":100,"dims":[{"dim":"input_tokens","quantity":100},{"dim":"cache_write_tokens","quantity":99}],"cache_read_zero":true}`
	ev := meter.LedgerEvent{Status: "ok", AttemptsJSON: "[" + failed + "," + second + "]"}
	first, err := s.addProjected(ev, "tollarch/coding", true)
	if err != nil || s.CacheInputReports != 1 || first.ContextCliff == nil ||
		*first.ContextCliff != (sessionCliff{Status: "triggered", Model: "hidden-b", InputTokens: 199, ThresholdTokens: 100}) {
		t.Fatalf("wrong settled model %+v %v", first.ContextCliff, err)
	}
	ev.AttemptsJSON = "[" + strings.Replace(second, `"context_threshold_tokens":100`, `"context_threshold_tokens":300`, 1) + "]"
	next, err := s.addProjected(ev, "tollarch/coding", false)
	if err != nil || next.ContextCliff != nil || s.ContextCliff != nil || first.ContextCliff == nil {
		t.Fatal("threshold carried across turns")
	}
	ev.AttemptsJSON = "[" + second + "]"
	step, err := s.addProjected(ev, "tollarch/coding", false)
	if err != nil || step.ContextCliff == nil || step.ContextCliff.Model != "tollarch/coding" {
		t.Fatal("missing public alias")
	}
	raw, err := json.Marshal([]any{step, s})
	if err != nil || strings.Contains(string(raw), "hidden") || !strings.Contains(string(raw), `"context_cliff"`) {
		t.Fatalf("projection %s %v", raw, err)
	}
	for _, ev := range []meter.LedgerEvent{
		{Status: "pending", AttemptsJSON: "[" + second + "]"},
		{Status: "denied", AttemptsJSON: "[" + second + "]"},
		{AttemptsJSON: "[" + second + "," + second + "]"},
		{AttemptsJSON: "[" + failed + "," + strings.Replace(second, `"context_threshold_tokens":100,`, "", 1) + "]"},
		{AttemptsJSON: "[" + failed + "]", CacheReadTokens: new(int64)},
	} {
		step, err := s.addProjected(ev, "tollarch/coding", false)
		if err != nil || step.ContextCliff != nil || s.ContextCliff != nil {
			t.Fatalf("unsupported cliff %+v %v", step.ContextCliff, err)
		}
	}
}

func TestSessionHealthHistoryProjection(t *testing.T) {
	e := limitsFixture(t)
	st := e.g.Access.SQLiteStore()
	hash := strings.Repeat("b", 64)
	start := time.Now().UTC().Add(-time.Minute)
	for i := 0; i < 5; i++ {
		const slot = "tollarch/coding"
		if _, err := st.WriteModelSlot(t.Context(), modelSlot{Name: slot, PrimaryModel: "secret-target", Revision: int64(i)}, access.AuditEvent{Actor: "alice"}); err != nil {
			t.Fatal(err)
		}
		id, err := st.InsertAttemptIntent(t.Context(), access.AttemptIntent{
			RequestID: fmt.Sprintf("call-%d", i), UserID: "bob", Capability: "model:managed/secret-target",
			SessionKeyHash: hash, SessionSource: "header", RequestedModel: slot, SlotRevision: int64(i + 1),
			CreatedAt: start.Add(time.Duration(i) * time.Second),
		})
		if err != nil {
			t.Fatal(err)
		}
		threshold, input := 200, 100
		if i == 0 {
			threshold = 100
		}
		if i == 4 {
			input = 170
		}
		raw := fmt.Sprintf(`[{"upstream_model":"secret-%d","supplier_id":"secret-vendor","context_threshold_tokens":%d,"cache_read_zero":%t,"dims":[{"dim":"input_tokens","quantity":%d}]}]`, i, threshold, i == 0, input)
		if err := st.SettleAttempt(t.Context(), access.AttemptSettlement{ID: id, Status: "ok", PriceSource: "unknown", CostPending: true, AttemptsJSON: raw}); err != nil {
			t.Fatal(err)
		}
	}
	type item struct {
		Turns    int             `json:"total_turns"`
		Reports  int             `json:"cache_input_reports"`
		Coverage float64         `json:"sample_coverage"`
		Rate     *float64        `json:"cache_input_fraction"`
		Health   string          `json:"cache_health"`
		Extra    json.RawMessage `json:"estimated_extra_microdollars"`
		Cliff    *sessionCliff   `json:"context_cliff"`
	}
	dates := "&from=" + start.Format(dayLayout) + "&to=" + start.Add(time.Minute).Format(dayLayout)
	for i, show := range []bool{false, true} {
		e.g.setVisibilityCache(st, show, int64(i+1))
		for _, admin := range []bool{false, true} {
			base, user, first, last := "/portal/api/sessions", "bob", "tollarch/coding", "tollarch/coding"
			if admin {
				base, user, first, last = "/admin/api/sessions", "alice", "secret-0", "secret-4"
			}
			for _, suffix := range []string{"/live", "/" + hash + "?limit=2" + dates} {
				w := limitsRequest(t, e, "GET", base+suffix, user, "", "", 200)
				var doc struct {
					Sessions []item
					Session  item
					Steps    []item
				}
				if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
					t.Fatal(err)
				}
				if !admin && strings.Contains(w.Body.String(), "secret-") {
					t.Fatal("disclosed private route")
				}
				s := doc.Session
				if suffix == "/live" {
					if len(doc.Sessions) != 1 {
						t.Fatalf("missing live summary %s", w.Body)
					}
					s = doc.Sessions[0]
				} else if len(doc.Steps) != 2 || doc.Steps[0].Cliff == nil || doc.Steps[1].Cliff != nil ||
					*doc.Steps[0].Cliff != (sessionCliff{Status: "triggered", Model: first, InputTokens: 100, ThresholdTokens: 100}) {
					t.Fatalf("wrong historical projection %s", w.Body)
				}
				if s.Turns != 5 || s.Reports != 1 || s.Coverage != 0.2 || s.Rate == nil || *s.Rate != 0 || s.Health != "insufficient" || string(s.Extra) != "null" ||
					s.Cliff == nil || *s.Cliff != (sessionCliff{Status: "approaching", Model: last, InputTokens: 170, ThresholdTokens: 200}) {
					t.Fatalf("wrong latest evidence %s", w.Body)
				}
			}
		}
	}
}

func TestSessionHealthLatestModelWithoutWarning(t *testing.T) {
	for _, admin := range []bool{false, true} {
		var s sessionTotals
		for _, model := range []string{"private-first", "private-second"} {
			ev := healthEvent(model, 90, 10)
			ev.Status = "ok"
			ev.AttemptsJSON = fmt.Sprintf(`[{"upstream_model":%q,"context_threshold_tokens":1000}]`, model)
			if _, err := s.addProjected(ev, "tollarch/coding", admin); err != nil {
				t.Fatal(err)
			}
		}
		want := "tollarch/coding"
		if admin {
			want = "private-second"
		}
		if s.DiagnosticModel != want || s.ContextCliff != nil {
			t.Fatalf("projection admin=%v model=%q cliff=%+v", admin, s.DiagnosticModel, s.ContextCliff)
		}
		if raw, err := json.Marshal(s); err != nil || !admin && strings.Contains(string(raw), "private-") {
			t.Fatalf("unsafe model projection %s %v", raw, err)
		}
		if _, err := s.addProjected(meter.LedgerEvent{Status: "denied"}, "tollarch/coding", admin); err != nil || s.DiagnosticModel != "" {
			t.Fatalf("model carried across a refusal: %q %v", s.DiagnosticModel, err)
		}
	}
}

func TestSessionHealthContradictoryReadIsNotSavings(t *testing.T) {
	var s sessionTotals
	ev := meter.LedgerEvent{Status: "ok", AttemptsJSON: `[{"cache_read_zero":true,"dims":[{"dim":"input_tokens","quantity":200,"currency":"USD","unit_price":0.000002},{"dim":"cache_read_tokens","quantity":800,"currency":"USD","unit_price":0.000001}]}]`}
	if _, err := s.add(ev); err != nil {
		t.Fatal(err)
	}
	s.finish()
	if s.CacheInputReports != 0 || s.CacheInputFraction != nil || s.CacheSavingsMicrodollars != nil || s.CacheSavingsPending != 1 {
		t.Fatalf("conflicting cache receipt: %+v", s)
	}
}
