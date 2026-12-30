package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestModelMetricsRequestsAndSamples(t *testing.T) {
	e := limitsFixture(t)
	addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	record := func(i int, change func(*meter.Row)) {
		t.Helper()
		amount := int64(i)
		dims := []meter.Dim{{Dim: "input_tokens", Quantity: 1}, {Dim: "output_tokens", Quantity: 2}}
		row := meter.Row{Time: now.Add(-time.Hour), RequestID: fmt.Sprintf("fixture-%d", i), User: "bob",
			Capability: "model:managed/pool", RequestedModel: "previous-alias", Status: "ok",
			Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, DeploymentID: "a"}, {Status: "ok", HTTPStatus: 200, DeploymentID: "b", Dims: dims}},
			Dims:     dims, Microdollars: &amount, Currency: "USD", PriceSource: "rate_card"}
		if change != nil {
			change(&row)
		}
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	const path = "/admin/api/channels"
	read := func(suffix string) map[string]any {
		t.Helper()
		w := limitsResponse(e, http.MethodGet, path+suffix, "alice", "", "")
		var out struct {
			Models map[string]map[string]any `json:"model_summaries"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Models["pool"] == nil {
			t.Fatalf("model lookup failed (%d)", w.Code)
		}
		return out.Models["pool"]
	}
	for i := range 19 {
		record(i, nil)
	}
	for i, change := range []func(*meter.Row){
		func(r *meter.Row) { r.Status = "denied"; r.Attempts = nil },
		func(r *meter.Row) { r.Status = "unknown" },
		func(r *meter.Row) { r.Status = "aborted" },
		func(r *meter.Row) { r.Capability = "channel:probe/a" },
		func(r *meter.Row) { r.Capability = "model:managed/old"; r.RequestedModel = "pool" },
		func(r *meter.Row) { r.Time = now.Add(-31 * 24 * time.Hour) },
		func(r *meter.Row) { r.Time = now.Add(time.Hour) },
		func(r *meter.Row) { r.Attempts = nil },
		func(r *meter.Row) { r.Status = "pending"; r.CostPending = true },
	} {
		record(i+100, change)
	}
	const suffix = "?model_metrics=1"
	const count = "sample_count_30d"
	const median = "median_cost_microdollars_30d"
	const availability = "availability_7d"
	if m := read(""); m[count] != nil || m[median] != nil || m[availability] != nil {
		t.Fatal("metrics not requested")
	}
	if m := read(suffix); m[count] != 19.0 || m[median] != nil || m[availability] != nil {
		t.Fatalf("below threshold: %+v", m)
	}
	record(19, func(r *meter.Row) { r.Status = "error"; r.Attempts = r.Attempts[:1]; r.Currency = "EUR" })
	if m := read(suffix); m[count] != 19.0 || m[median] != nil || m[availability] != 0.95 {
		t.Fatalf("different sample sets: %+v", m)
	}
	record(20, func(r *meter.Row) {
		r.Time = now.Add(-9 * 24 * time.Hour)
		r.Status = "error"
		r.Attempts = r.Attempts[:1]
	})
	if m := read(suffix); m[count] != 20.0 || m[median] != 9.5 || m[availability] != 0.95 {
		t.Fatalf("settled failure: %+v", m)
	}
	record(21, func(r *meter.Row) { r.CostPending = true; r.Time = now.Add(-10 * 24 * time.Hour) })
	record(22, func(r *meter.Row) { r.Currency = "CNY"; r.Time = now.Add(-10 * 24 * time.Hour) })
	record(24, func(r *meter.Row) {
		r.Time = now.Add(-10 * 24 * time.Hour)
		r.Dims = append(r.Dims, meter.Dim{Dim: meter.UnpricedSearchFee, PriceStatus: "unknown"})
	})
	record(23, func(r *meter.Row) { r.Time = now.Add(-30 * 24 * time.Hour) })
	if m := read(suffix); m[count] != 21.0 || m[median] != 10.0 || m[availability] != 0.95 {
		t.Fatalf("odd sample: %+v", m)
	}
	if w := limitsResponse(e, "GET", path+suffix, "bob", "", ""); w.Code != 403 {
		t.Fatalf("member status %d", w.Code)
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec("UPDATE ledger_events SET dims_json='broken' WHERE request_id='fixture-0'"); err != nil {
		t.Fatal(err)
	}
	if m := read(suffix); m[count] != nil || m[median] != nil || m[availability] != nil {
		t.Fatal("partial metrics on corrupt snapshot")
	}
}

func TestModelMetricsCancelAndBounds(t *testing.T) {
	e := limitsFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	models := map[string]adminModelSummary{"pool": {}}
	e.g.addModelMetrics(ctx, time.Now(), models)
	if models["pool"].SampleCount30d != nil {
		t.Fatal("canceled query returned a known zero")
	}
	samples := make([]int64, 20)
	for i := range samples {
		samples[i] = math.MaxInt64 - 1
	}
	if median := modelMedian(samples); median == nil || *median != float64(math.MaxInt64-1) {
		t.Fatal("overflow")
	}
}
