package gateway

import (
	"encoding/json"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota/cost"
)

func TestUsageFactsOnlyStateWhatWasMeasured(t *testing.T) {
	yes, no, first := true, false, int64(400)
	out := []meter.Dim{{Dim: "output_tokens", Quantity: 120}}
	call := func(stream *bool, firstByte *int64, latency int64) meter.Attempt {
		return meter.Attempt{Status: "ok", Stream: stream, FirstByteMS: firstByte, LatencyMS: latency, Dims: out}
	}
	for _, tc := range []struct {
		name     string
		attempts []meter.Attempt
		first    bool
		tps      float64
		tries    int
	}{
		{"streamed", []meter.Attempt{call(&yes, &first, 2400)}, true, 60, 0},
		{"too short for a speed", []meter.Attempt{call(&yes, &first, 1399)}, true, 0, 0},
		{"not streamed", []meter.Attempt{call(&no, &first, 2400)}, false, 0, 0},
		{"first token not recorded", []meter.Attempt{call(&yes, nil, 2400)}, false, 0, 0},
		{"tried again", []meter.Attempt{{Status: "error"}, call(&yes, &first, 2400)}, false, 60, 2},
		{"never sent", nil, false, 0, 0},
	} {
		got := usageFacts(meter.Row{Attempts: tc.attempts}, "")
		if got.Sent != (len(tc.attempts) > 0) || got.Sent && got.Stream != tc.attempts[len(tc.attempts)-1].Stream ||
			got.FirstTokenMS != nil && *got.FirstTokenMS != first {
			t.Errorf("%s: %+v", tc.name, got)
		}
		if (got.FirstTokenMS != nil) != tc.first || got.Tries != tc.tries ||
			(got.OutputTPS != nil) != (tc.tps > 0) || got.OutputTPS != nil && *got.OutputTPS != tc.tps {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
}

func TestRowCacheSaving(t *testing.T) {
	dim := func(name string, quantity, price float64, currency string) meter.Dim {
		return meter.Dim{Dim: name, Quantity: quantity, UnitPrice: price, Currency: currency}
	}
	input, read := dim("input_tokens", 100, 3e-6, "CNY"), dim("cache_read_tokens", 1000, 3e-7, "CNY")
	unknown := read
	unknown.PriceStatus = "unknown"
	for _, tc := range []struct {
		name string
		dims []meter.Dim
		want float64
	}{
		{"cheaper", []meter.Dim{input, read}, 0.0027},
		{"no cache", []meter.Dim{input}, 0},
		{"same price", []meter.Dim{input, dim("cache_read_tokens", 1000, 3e-6, "CNY")}, 0},
		{"dearer", []meter.Dim{input, dim("cache_read_tokens", 1000, 4e-6, "CNY")}, 0},
		{"other currency", []meter.Dim{input, dim("cache_read_tokens", 1000, 3e-7, "USD")}, 0},
		{"unknown price", []meter.Dim{input, unknown}, 0},
		{"currency written another way", []meter.Dim{input, dim("cache_read_tokens", 1000, 3e-7, " cny ")}, 0.0027},
		{"no real currency", []meter.Dim{dim("input_tokens", 1, 3e-6, "x"), dim("cache_read_tokens", 1000, 3e-7, "x")}, 0},
		{"two inputs", []meter.Dim{input, input, read}, 0},
	} {
		got := rowCacheSaving(tc.dims)
		if math.Abs(got["CNY"]-tc.want) > 1e-12 || tc.want == 0 && got != nil {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	// An older record without attempts still has its prices; an unknown cost has no saving.
	row := meter.Row{Dims: []meter.Dim{input, read}}
	if usageFacts(row, "").CacheSaved == nil || usageFacts(row, chargePending).CacheSaved != nil {
		t.Error("the saving does not follow the charge")
	}
}

// A new field of the member's usage has to be added here on purpose (INV-11).
func TestMemberUsageRowFieldAllowlist(t *testing.T) {
	e := limitsFixture(t)
	stream, first := true, int64(300)
	secret := "upstream-secret-text"
	call := meter.Attempt{ID: "a1", Status: "ok", Stream: &stream, FirstByteMS: &first, LatencyMS: 3300, SupplierName: secret, AccountName: secret,
		UpstreamModel: secret, Egress: secret, EgressName: secret, ProviderRequestID: secret, RequestLine: secret, Endpoint: secret,
		ProviderMessage: secret, ErrorCode: secret, Dims: []meter.Dim{{Dim: "output_tokens", Quantity: 90}}}
	failed := call
	failed.ID, failed.Status, failed.HTTPStatus, failed.Dims = "a0", "error", http.StatusServiceUnavailable, nil
	dims := []meter.Dim{{Dim: "input_tokens", Quantity: 10, UnitPrice: 3e-6, Currency: "USD", Cost: 3e-5},
		{Dim: "cache_read_tokens", Quantity: 100, UnitPrice: 3e-7, Currency: "USD", Cost: 3e-5}, {Dim: "output_tokens", Quantity: 90, UnitPrice: 1e-5, Currency: "USD", Cost: 9e-4}}
	for i, row := range []meter.Row{
		{RequestID: "legacy", Status: "denied", Error: access.ErrBudget.Error()},
		{RequestID: "once", Status: "ok", CostEstimated: true, Microdollars: obsInt64Ptr(960), Currency: "USD", PriceSource: "rate_card", Dims: dims, Attempts: []meter.Attempt{call}},
		{RequestID: "twice", Status: "ok", Dims: dims, Attempts: []meter.Attempt{failed, call}},
		{RequestID: "failed", Status: "error", Error: errModelFailure.Error() + ": " + secret, Attempts: []meter.Attempt{failed}},
	} {
		row.Time, row.User, row.Capability, row.RequestedModel = time.Now().UTC().Add(-time.Duration(i+1)*time.Minute), "bob", "model:pool", "pool"
		row.Key, row.KeyID, row.Client, row.LatencyMS, row.Plugin = "laptop", "k1", "codex", 3300, secret
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	w := limitsResponse(e, http.MethodGet, "/portal/api/usage", "bob", "", "")
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("member usage: %d %s", w.Code, w.Body)
	}
	var got struct {
		Recent []map[string]any `json:"recent"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Recent) != 4 {
		t.Fatalf("member usage: %v %s", err, w.Body)
	}
	allowed := map[string]bool{"time": true, "request_id": true, "user": true, "key": true, "key_id": true, "client": true, "capability": true,
		"requested_model": true, "is_slot": true, "status": true, "latency_ms": true, "dims": true, "cost": true, "cost_pending": true, "cost_estimated": true, "charge": true,
		"reason": true, "sent": true, "stream": true, "first_token_ms": true, "output_tps": true, "tries": true, "cache_saved": true, "budget_refusal": true}
	dimFields := map[string]bool{"dim": true, "quantity": true, "unit_price": true, "currency": true, "cost": true, "price_status": true}
	rows := map[string]map[string]any{}
	for _, r := range got.Recent {
		rows[r["request_id"].(string)] = r
		for field := range r {
			if !allowed[field] {
				t.Errorf("member usage carries a field outside the allowlist: %s", field)
			}
		}
		dims, _ := r["dims"].([]any)
		for _, d := range dims {
			for field := range d.(map[string]any) {
				if !dimFields[field] {
					t.Errorf("a usage dimension carries a field outside the allowlist: %s", field)
				}
			}
		}
	}
	for id, row := range rows {
		r, ok := row["budget_refusal"]
		if ok != (id == "legacy") || ok && !reflect.DeepEqual(r, map[string]any{"unrecorded": true}) {
			t.Errorf("unexpected budget decision for %s: %v", id, r)
		}
	}
	once, twice := rows["once"], rows["twice"]
	if once["cost_estimated"] != true || twice["cost_estimated"] != nil {
		t.Errorf("wrong estimate marker: %v, %v", once, twice)
	}
	if once["first_token_ms"] != 300.0 || once["output_tps"] != 30.0 || once["tries"] != nil || once["stream"] != true || once["cache_saved"] == nil {
		t.Errorf("one call: %v", once)
	}
	if twice["tries"] != 2.0 || twice["first_token_ms"] != nil {
		t.Errorf("a retry: %v", twice)
	}
	if rows["failed"]["cache_saved"] != nil || rows["failed"]["reason"] != "provider_failed" {
		t.Errorf("a failure: %v", rows["failed"])
	}
}

func TestBudgetRefusalViews(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsModelUpstream(t, e, true)
		views := func(id string) (map[string]any, map[string]any) {
			t.Helper()
			row := func(path, user, key string) map[string]any {
				t.Helper()
				w := limitsResponse(e, "GET", path+"?request_id="+id, user, "", "")
				var response map[string]json.RawMessage
				var rows []map[string]any
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || json.Unmarshal(response[key], &rows) != nil || len(rows) != 1 {
					t.Fatalf("%s: %s", path, w.Body)
				}
				return rows[0]
			}
			return row("/admin/api/audit", "alice", "rows"), row("/portal/api/usage", "bob", "recent")
		}
		decision := func(row map[string]any) map[string]any {
			t.Helper()
			r, ok := row["budget_refusal"].(map[string]any)
			if !ok {
				t.Fatalf("missing limit decision on %v", row["request_id"])
			}
			return r
		}
		call := func() (string, map[string]any) {
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
			return w.Header().Get("X-Tollarch-Request-Id"), readActionable(t, w, 402, "budget_exhausted")
		}
		setShared(t, e, "eng", 1)
		id, caller := call()
		setShared(t, e, "eng", 50000000)
		admin, member := views(id)
		a, m := decision(admin), decision(member)
		if a["owner_id"] != "eng" || a["limit_micros"] != "1" || a["currency"] != "USD" ||
			a["spent_micros"] != "0" || a["held_micros"] != "0" || a["needed_micros"] == nil {
			t.Fatalf("admin lost the old limit: %v", a)
		}
		if len(m) != 3 || m["layer"] != "group_pool" || m["period"] != "month" ||
			m["resets_at"] != caller["resets_at"] || m["resets_at"] != a["resets_at"] || !reflect.DeepEqual(m, decision(caller)) {
			t.Fatalf("shared decision: member %v, caller %v", m, caller)
		}
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 2), 200)
		id, caller = call()
		admin, member = views(id)
		a, m = decision(admin), decision(member)
		if m["layer"] != "person" || m["limit_micros"] != "2" || m["needed_micros"] == nil || m["needed_micros"] != a["needed_micros"] ||
			!reflect.DeepEqual(m, decision(caller)) || a["owner_id"] != "bob" || m["owner_id"] != nil || len(m) != 8 {
			t.Fatalf("own decision: admin %v, member %v, caller %v", a, m, caller)
		}
		// A pre-upgrade row keeps its short reason. Never infer a limit from current policy.
		if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, "UPDATE ledger_events SET raw_json='' WHERE request_id=?"), id); err != nil {
			t.Fatal(err)
		}
		admin, member = views(id)
		for _, row := range []map[string]any{admin, member} {
			if !reflect.DeepEqual(decision(row), map[string]any{"unrecorded": true}) {
				t.Fatal("invented a historical limit")
			}
		}
		if admin["cause"] != "limit" || member["reason"] != "budget_exceeded" {
			t.Fatal("lost the legacy refusal")
		}
	})
}

func TestBudgetRefusalIsSpecificToSpending(t *testing.T) {
	for _, text := range []string{"principal_rate_limited", access.ErrQuota.Error(), "rate_limited", "not entitled", "provider budget exhausted"} {
		row := meter.Row{Status: "denied", Error: text}
		if usageFacts(row, "").BudgetRefusal != nil || recordedBudgetRefusal(row, true) != nil {
			t.Errorf("invented a spending decision for %q", text)
		}
	}
}

func TestBudgetRefusalLargeAmounts(t *testing.T) {
	row := meter.Row{Status: "denied", Refusal: &cost.Refusal{
		Layer: "group", OwnerID: "eng", OwnerName: "Engineering", Period: "month", Currency: "USD",
		LimitMicros: new(int64(100)), SpentMicros: new(int64(1<<53 + 1)), HeldMicros: new(int64(0)),
		NeededMicros: new(int64(math.MaxInt64)),
	}}
	r := recordedBudgetRefusal(row, false)
	body, err := json.Marshal(r)
	if err != nil || r == nil || r.OwnerName != "Engineering" || r.OwnerID != "" ||
		!strings.Contains(string(body), `"spent_micros":"9007199254740993"`) ||
		!strings.Contains(string(body), `"needed_micros":"9223372036854775807"`) {
		t.Fatalf("inexact refusal: %s, %v", body, err)
	}
}
