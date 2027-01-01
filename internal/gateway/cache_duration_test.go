package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

// Standard Messages prices from https://platform.claude.com/docs/en/about-claude/pricing
// (2026-12-29). The synthetic receipts all have the same total cache write count.
func TestAnthropicCacheWriteSettlement(t *testing.T) {
	const name = "claude-sonnet-4-6"
	model, found := catalog.NewEmbedded().Lookup("anthropic", name)
	if !found {
		t.Fatal("missing Anthropic model")
	}
	for _, tc := range []struct {
		name   string
		hour   int64
		stream bool
		want   int64
	}{{"5m", 0, false, 378660}, {"1h", 100000, false, 603660}, {"mixed", 25000, false, 434910}, {"mixed-stream", 25000, true, 434910},
		{"bad-receipt", 25000, false, -1}, {"bad-stream", 25000, true, -1}} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			var hits atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Method != "POST" || r.URL.Path != "/v1/messages" {
					t.Error("unexpected endpoint")
				}
				var body struct {
					Model  string
					Stream bool
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != name || body.Stream != tc.stream {
					t.Error("wrong request")
				}
				usage := fmt.Sprintf(`{"input_tokens":700,"output_tokens":100,"cache_read_input_tokens":200,"cache_creation_input_tokens":100000,"cache_creation":{"ephemeral_5m_input_tokens":%d,"ephemeral_1h_input_tokens":%d}}`, 100000-tc.hour, tc.hour)
				if tc.want < 0 {
					usage = strings.Replace(usage, `"ephemeral_1h_input_tokens":25000`, `"ephemeral_1h_input_tokens":"bad"`, 1)
				}
				if !tc.stream {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"id":"msg_mock","type":"message","role":"assistant","model":%q,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":%s}`, name, usage)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				event := func(kind, data string) { fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, data) }
				event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":%q,"content":[],"usage":%s}}`, name, strings.Replace(usage, `"output_tokens":100`, `"output_tokens":1`, 1)))
				event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
				event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`)
				event("content_block_stop", `{"type":"content_block_stop","index":0}`)
				event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":100}}`)
				event("message_stop", `{"type":"message_stop"}`)
			}))
			t.Cleanup(server.Close)
			ch := Channel{ID: "local-usage", Name: "local-usage", Protocol: string(messagesAPI), BaseURL: server.URL, PublicModel: "pool", UpstreamModel: name, Priority: 10, Enabled: true}
			if code, _, _ := e.do("POST", "/admin/api/channels", "ka", ch); code != 201 {
				t.Fatalf("add local channel %d", code)
			}
			e.g.Catalog.SetModels("", model)
			block := func(ttl string) string {
				return fmt.Sprintf(`{"type":"text","text":"example","cache_control":{"type":"ephemeral","ttl":%q}}`, ttl)
			}
			var parts []string
			if tc.hour > 0 {
				parts = append(parts, block("1h"))
			}
			if tc.hour < 100000 {
				parts = append(parts, block("5m"))
			}
			payload := fmt.Sprintf(`{"model":"pool","max_tokens":200,"stream":%t,"messages":[{"role":"user","content":[%s]}]}`, tc.stream, strings.Join(parts, ","))
			req := httptest.NewRequest("POST", "/v1/messages", strings.NewReader(payload))
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			id := w.Header().Get("X-Tollarch-Request-Id")
			if w.Code != 200 || id == "" || hits.Load() != 1 || !strings.Contains(w.Body.String(), "ok") {
				t.Fatalf("status=%d hits=%d", w.Code, hits.Load())
			}
			first := waitForAuditRow(t, e, id)
			rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: id})
			if err != nil || len(rows) != 1 {
				t.Fatalf("ledger rows=%d err=%v", len(rows), err)
			}
			row := rows[0]
			if tc.want < 0 {
				if row.RequestID != id || !row.CostPending || row.Microdollars != nil || row.CacheWriteTokens == nil || *row.CacheWriteTokens != 100000 || row.InputTokens == nil || *row.InputTokens != 700 || row.OutputTokens == nil || *row.OutputTokens != 100 {
					t.Fatal("malformed split must preserve the answer and known usage without inventing a cost")
				}
				return
			}
			if row.RequestID != id || row.CostPending || row.Microdollars == nil || row.PriceSource != "catalog" || row.Currency != "USD" || first.Microdollars == nil || *first.Microdollars != *row.Microdollars || row.UpstreamModel != name {
				t.Fatalf("ledger pending=%v price=%s currency=%s upstream=%s", row.CostPending, row.PriceSource, row.Currency, row.UpstreamModel)
			}
			export := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv?request_id="+id, "alice", "", "", 200)
			table, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(export.Body.String(), "\ufeff"))).ReadAll()
			if err != nil || len(table) != 2 {
				t.Fatalf("csv rows=%d err=%v", len(table), err)
			}
			field := func(key string) string {
				i := slices.Index(table[0], key)
				if i < 0 {
					t.Fatalf("missing %s", key)
				}
				return table[1][i]
			}
			if field("x_tollarch_request_id") != id || field("x_tollarch_cost_pending") != "false" || field("BillingCurrency") != "USD" || field("x_tollarch_price_source") != "catalog" || field("BilledCost") != fmt.Sprintf("0.%06d", tc.want) || *row.Microdollars != tc.want {
				t.Errorf("stored %d micro-USD, CSV %s, want %d micro-USD", *row.Microdollars, field("BilledCost"), tc.want)
			}
			idx := slices.IndexFunc(first.Dims, func(d meter.Dim) bool { return d.Dim == "cache_write_tokens" })
			if idx < 0 || first.Dims[idx].CacheWrite == nil {
				t.Fatalf("missing split in audit: %+v", first.Dims)
			}
			split := first.Dims[idx].CacheWrite
			if split.FiveMinuteTokens != 100000-tc.hour || split.OneHourTokens != tc.hour || split.FiveMinuteRate == nil || *split.FiveMinuteRate != 3750000 || split.OneHourRate == nil || *split.OneHourRate != 6000000 {
				t.Fatalf("wrong breakdown: %+v", split)
			}
			member := limitsRequest(t, e, "GET", "/portal/api/usage?request_id="+id, "bob", "", "", 200)
			body := member.Body.String()
			if !strings.Contains(body, id) || !strings.Contains(body, `"cache_write_tokens"`) || strings.Contains(body, `"cache_write":`) {
				t.Error("member usage must show aggregate writes without the internal breakdown")
			}
			total := row.CacheWriteTokens
			if total == nil || *total != 100000 {
				t.Errorf("wrong cache writes: %+v", first.Dims)
			}
		})
	}
}

func TestCacheWriteHoldAndSettlementCurrency(t *testing.T) {
	r := pricing.Resolve(pricing.Request{Catalog: catalog.NewEmbedded(), CatalogID: "moonshotai-cn", Model: "kimi-k3.1-pro", Policy: pricing.AccountBillingPolicy{PreferredCurrency: "CNY"}})
	hold, err := quota.ManagedAmount(r, 100000, 0, 1)
	micros, dims, pending := pricing.ComputeMicrodollars(r, pricing.Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 100000, pricing.Write1h: 100000})
	if err != nil || pending || micros == nil || *micros != 2600000 || hold < *micros {
		t.Fatalf("one-hour CNY price must fit the hold: hold=%d, pending=%v, err=%v", hold, pending, err)
	}
	g := &Gateway{}
	call := &Call{holdRates: map[string]float64{"CNY": 0.2}}
	ds, usd, currency := g.settleCurrency(t.Context(), call, dims, micros, r.Currency)
	if usd == nil || *usd != 520000 || currency != "USD" || ds[2].Currency != "USD" || ds[2].CacheWrite == nil || ds[2].CacheWrite.RateCurrency != "CNY" || *ds[2].CacheWrite.OneHourRate != 26000000 {
		t.Errorf("converted charge must preserve original tariff: %+v", ds)
	}
}
