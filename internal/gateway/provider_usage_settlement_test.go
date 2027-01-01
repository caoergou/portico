package gateway

import (
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestProviderUsageAndCacheSettlement(t *testing.T) {
	t.Parallel()

	readFixture := func(t *testing.T, rel string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "model", "testdata", filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read fixture %s: %v", rel, err)
		}
		return b
	}

	int64Ptr := func(v int64) *int64 { return &v }
	attachSQLiteLedger := func(t *testing.T, e *env) {
		t.Helper()
		if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.json")); err != nil {
			t.Fatal(err)
		}
		ledger, err := meter.NewWithStore(e.g.Access.SQLiteStore())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ledger.Close() })
		e.g.Ledger = ledger
	}

	t.Run("moonshot_stream_choice_usage_and_top_level_cached_tokens", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		attachSQLiteLedger(t, e)
		e.g.Catalog = catalog.NewEmbedded()

		choiceStream := readFixture(t, "moonshot/stream_choice_usage.sse")
		cachedJSON := readFixture(t, "moonshot/reasoning_cached.json")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if s, _ := body["stream"].(bool); s {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write(choiceStream)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(cachedJSON)
		}))
		t.Cleanup(srv.Close)

		// Verify official Moonshot endpoint catalog rate lookup, then mirror those rates on the loopback test channel.
		moonDest := e.g.describeDestination("https://api.moonshot.ai/v1", "kimi-k2.6")
		if moonDest.CatalogID != "moonshotai" {
			t.Fatalf("moonshot CatalogID = %q, want moonshotai", moonDest.CatalogID)
		}
		catRates := pricing.ResolveModelRates(nil, e.g.Catalog, moonDest.CatalogID, "kimi-k2.6")

		ch := Channel{
			ID:            "moonshot-k26",
			Name:          "moonshot-account",
			Protocol:      string(chatAPI),
			BaseURL:       srv.URL + "/v1",
			PublicModel:   "pool",
			UpstreamModel: "kimi-k2.6",
			Priority:      10,
			Enabled:       true,
			RateCard: &pricing.RateCard{
				Currency:                   "USD",
				InputMicrodollarsPer1M:     catRates.InputMicrodollarsPer1M,
				OutputMicrodollarsPer1M:    catRates.OutputMicrodollarsPer1M,
				CacheReadMicrodollarsPer1M: catRates.CacheReadMicrodollarsPer1M,
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
			t.Fatalf("create moonshot channel: %d %s", code, raw)
		}

		// 1. Streaming request with usage inside choices[0].usage across Chat, Responses, Messages, and Gemini client surfaces.
		for _, clientPath := range []struct {
			name string
			path string
			body string
		}{
			{"chat", "/v1/chat/completions", `{"model":"pool","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
			{"responses", "/v1/responses", `{"model":"pool","stream":true,"input":"hi"}`},
			{"messages", "/v1/messages", `{"model":"pool","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`},
			{"gemini", "/v1beta/models/pool:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		} {
			req := httptest.NewRequest(http.MethodPost, clientPath.path, strings.NewReader(clientPath.body))
			switch clientPath.name {
			case "messages":
				req.Header.Set("x-api-key", "kb")
				req.Header.Set("anthropic-version", "2023-06-01")
			case "gemini":
				req.Header.Set("x-goog-api-key", "kb")
			default:
				req.Header.Set("Authorization", "Bearer kb")
			}
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			if w.Code != http.StatusOK {
				t.Fatalf("%s status=%d body=%s", clientPath.name, w.Code, w.Body.String())
			}
			reqID := w.Header().Get("X-Tollarch-Request-Id")
			var micro sql.NullInt64
			var pending int
			var inTok, outTok sql.NullInt64
			err := e.g.Access.SQLiteStore().DB().QueryRow(
				`SELECT microdollars, cost_pending, input_tokens, output_tokens FROM ledger_events WHERE request_id = ?`,
				reqID,
			).Scan(&micro, &pending, &inTok, &outTok)
			if err != nil {
				t.Fatalf("%s query ledger_events: %v", clientPath.name, err)
			}
			if !micro.Valid || micro.Int64 != 31 || pending != 0 || inTok.Int64 != 12 || outTok.Int64 != 5 {
				t.Fatalf("%s settled (%v, pending=%d, in=%v, out=%v), want (31, pending=0, in=12, out=5)",
					clientPath.name, micro, pending, inTok, outTok)
			}
		}

		// 2. Non-streaming completion with Moonshot top-level usage.cached_tokens.
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("moonshot cached completion status=%d body=%s", w.Code, w.Body.String())
		}
		row := waitForAuditRow(t, e, w.Header().Get("X-Tollarch-Request-Id"))
		gotQuantities := map[string]float64{}
		for _, d := range row.Dims {
			gotQuantities[d.Dim] = d.Quantity
		}
		wantQuantities := map[string]float64{"input_tokens": 10, "cache_read_tokens": 10, "output_tokens": 30}
		if !maps.Equal(gotQuantities, wantQuantities) {
			t.Fatalf("moonshot cached dims=%v, want %v", gotQuantities, wantQuantities)
		}
		var micro sql.NullInt64
		var pending int
		if err := e.g.Access.SQLiteStore().DB().QueryRow(
			`SELECT microdollars, cost_pending FROM ledger_events WHERE request_id = ?`,
			row.RequestID,
		).Scan(&micro, &pending); err != nil {
			t.Fatal(err)
		}
		if !micro.Valid || micro.Int64 != 131 || pending != 0 {
			t.Fatalf("moonshot cached settlement = (%v, pending=%d), want (131, pending=0)", micro, pending)
		}
	})

	t.Run("alibaba_cache_writes_priced_from_catalog_and_unquoted_or_missing_stays_unknown", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		attachSQLiteLedger(t, e)
		e.g.Catalog = catalog.NewEmbedded()

		explicitCacheJSON := readFixture(t, "alibaba/explicit_cache_write.json")
		noUsageStream := readFixture(t, "moonshot/stream_no_usage.sse")

		// 1. Direct official Model Studio destination resolves catalog cache-write price ($0.50/1M = 500_000 µ$/1M).
		aliBase := "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
		aliDest := e.g.describeDestination(aliBase, "qwen-plus")
		if aliDest.CatalogID != "alibaba" {
			t.Fatalf("alibaba CatalogID = %q, want alibaba", aliDest.CatalogID)
		}
		aliCand := candidate{
			m:        (&Channel{ID: "ali-official", Revision: 1, Protocol: string(chatAPI), BaseURL: aliBase, UpstreamModel: "qwen-plus"}).manifest(),
			upstream: "qwen-plus",
			revision: 1,
		}
		aliRates := e.g.resolveAttemptRates(aliCand, aliDest.CatalogID)
		if aliRates.managed.Source != pricing.SourceCatalog || aliRates.managed.CacheWriteMicrodollarsPer1M == nil || *aliRates.managed.CacheWriteMicrodollarsPer1M != 500_000 {
			t.Fatalf("unexpected catalog cache_write rate: %+v", aliRates.managed)
		}
		_, catMicro, catCur, catSrc, catPending := priceAttempt(aliCand, aliRates, pricing.Usage{
			"input_tokens": 256, "cache_read_tokens": 0, "cache_write_tokens": 2048, "output_tokens": 128,
		})
		if catPending || catMicro == nil || *catMicro != 1280 || catCur != "USD" || catSrc != "catalog" {
			t.Fatalf("official catalog cache-write priceAttempt = (%v, %s, %s, pending=%v), want (1280, USD, catalog, false)", catMicro, catCur, catSrc, catPending)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if s, _ := body["stream"].(bool); s {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write(noUsageStream)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(explicitCacheJSON)
		}))
		t.Cleanup(srv.Close)

		// 2. Full HTTP -> SQLite ledger settlement with cache_write_tokens priced at $0.50/1M.
		qwenCh := Channel{
			ID:            "alibaba-qwen-plus",
			Name:          "alibaba-intl",
			Protocol:      string(chatAPI),
			BaseURL:       srv.URL + "/v1",
			PublicModel:   "pool",
			UpstreamModel: "qwen-plus",
			Priority:      20,
			Enabled:       true,
			RateCard: &pricing.RateCard{
				Currency:                    "USD",
				InputMicrodollarsPer1M:      aliRates.managed.InputMicrodollarsPer1M,
				OutputMicrodollarsPer1M:     aliRates.managed.OutputMicrodollarsPer1M,
				CacheReadMicrodollarsPer1M:  aliRates.managed.CacheReadMicrodollarsPer1M,
				CacheWriteMicrodollarsPer1M: aliRates.managed.CacheWriteMicrodollarsPer1M,
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", qwenCh); code != http.StatusCreated {
			t.Fatalf("create alibaba channel: %d %s", code, raw)
		}

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"summarise"}]}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("alibaba status=%d body=%s", w.Code, w.Body.String())
		}
		reqID := w.Header().Get("X-Tollarch-Request-Id")
		var micro sql.NullInt64
		var pending int
		var priceSrc string
		var inTok, outTok, crTok, cwTok sql.NullInt64
		if err := e.g.Access.SQLiteStore().DB().QueryRow(
			`SELECT microdollars, cost_pending, price_source, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens FROM ledger_events WHERE request_id = ?`,
			reqID,
		).Scan(&micro, &pending, &priceSrc, &inTok, &outTok, &crTok, &cwTok); err != nil {
			t.Fatal(err)
		}
		if !micro.Valid || micro.Int64 != 1280 || pending != 0 || priceSrc != "rate_card" ||
			inTok.Int64 != 256 || crTok.Int64 != 0 || cwTok.Int64 != 2048 || outTok.Int64 != 128 {
			t.Fatalf("alibaba explicit cache write settled (%v, pending=%d, src=%s, in=%v, cr=%v, cw=%v, out=%v), want (1280, 0, rate_card, 256, 0, 2048, 128)",
				micro, pending, priceSrc, inTok, crTok, cwTok, outTok)
		}

		// 3. Stream with NO usage fields at all must settle with microdollars=NULL, price_source='unknown', cost_pending=1 (never 0, INV-03).
		req3 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","stream":true,"messages":[{"role":"user","content":"hi"}]}`))
		req3.Header.Set("Authorization", "Bearer kb")
		w3 := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w3, req3)
		e.g.Bus.Wait()
		if w3.Code != http.StatusOK {
			t.Fatalf("no-usage stream status=%d body=%s", w3.Code, w3.Body.String())
		}
		if err := e.g.Access.SQLiteStore().DB().QueryRow(
			`SELECT microdollars, cost_pending, price_source, input_tokens, output_tokens FROM ledger_events WHERE request_id = ?`,
			w3.Header().Get("X-Tollarch-Request-Id"),
		).Scan(&micro, &pending, &priceSrc, &inTok, &outTok); err != nil {
			t.Fatal(err)
		}
		if micro.Valid || pending != 1 || priceSrc != "unknown" || inTok.Valid || outTok.Valid {
			t.Fatalf("stream without usage settled as (%v, pending=%d, src=%s, in=%v, out=%v), want (NULL, 1, unknown, NULL, NULL)",
				micro, pending, priceSrc, inTok, outTok)
		}

		// 4. Explicit RateCard WITHOUT CacheWriteMicrodollarsPer1M must mark non-zero cache writes unknown/cost_pending (INV-03).
		qwenCh.Revision = 1
		qwenCh.Enabled = false
		if code, _, raw := e.do("PUT", "/admin/api/channels/alibaba-qwen-plus", "ka", qwenCh); code != http.StatusOK {
			t.Fatalf("disable alibaba channel: %d %s", code, raw)
		}
		unquotedCh := Channel{
			ID:            "unquoted-cache-write",
			Name:          "custom-relay",
			Protocol:      string(chatAPI),
			BaseURL:       srv.URL + "/v1",
			PublicModel:   "pool",
			UpstreamModel: "qwen-plus",
			Priority:      10,
			Enabled:       true,
			RateCard: &pricing.RateCard{
				Currency:                   "USD",
				InputMicrodollarsPer1M:     int64Ptr(400_000),
				OutputMicrodollarsPer1M:    int64Ptr(1_200_000),
				CacheReadMicrodollarsPer1M: int64Ptr(80_000),
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", unquotedCh); code != http.StatusCreated {
			t.Fatalf("create unquoted channel: %d %s", code, raw)
		}
		req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"summarise"}]}`))
		req2.Header.Set("Authorization", "Bearer kb")
		w2 := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w2, req2)
		e.g.Bus.Wait()
		if w2.Code != http.StatusOK {
			t.Fatalf("unquoted status=%d body=%s", w2.Code, w2.Body.String())
		}
		if err := e.g.Access.SQLiteStore().DB().QueryRow(
			`SELECT microdollars, cost_pending, cache_write_tokens FROM ledger_events WHERE request_id = ?`,
			w2.Header().Get("X-Tollarch-Request-Id"),
		).Scan(&micro, &pending, &cwTok); err != nil {
			t.Fatal(err)
		}
		if micro.Valid || pending != 1 || cwTok.Int64 != 2048 {
			t.Fatalf("unquoted cache_write_tokens must stay cost_pending: micro=%v pending=%d cw=%v", micro, pending, cwTok)
		}
	})
}

func TestMessagesInvalidFinalSettlement(t *testing.T) {
	const stream = `event: message_start
data: {"type":"message_start","message":{"id":"msg_mock","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{"input_tokens":8,"output_tokens":100}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":-1}}

event: message_stop
data: {"type":"message_stop"}

`
	const chat = `{"model":"pool","max_tokens":200,"stream":true,"messages":[{"role":"user","content":"hello"}]}`
	cacheStream := strings.NewReplacer(`"output_tokens":100`, `"output_tokens":100,"cache_read_input_tokens":2`,
		`"output_tokens":-1`, `"cache_read_input_tokens":-1`).Replace(stream)
	const cacheJSON = `{"id":"msg_mock","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":8,"output_tokens":100,"cache_read_input_tokens":-1}}`
	const cacheError = `{"type":"error","error":{"type":"overloaded_error","message":"try later"},"usage":{"input_tokens":8,"output_tokens":100,"cache_read_input_tokens":-1}}`
	badReadType := strings.Replace(cacheError, `"cache_read_input_tokens":-1`, `"cache_read_input_tokens":"bad"`, 1)
	duplicateRead := strings.Replace(badReadType, `"bad"`, `"bad","cache_read_input_tokens":2`, 1)
	plain := strings.Replace(chat, `"stream":true`, `"stream":false`, 1)
	for _, tc := range []struct{ name, path, body, receipt string }{
		{"messages", "/v1/messages", chat, stream},
		{"chat/completions", "/v1/chat/completions", chat, stream},
		{"responses", "/v1/responses", `{"model":"pool","max_output_tokens":200,"stream":true,"input":"hello"}`, stream},
		{"messages/cache-read", "/v1/messages", chat, cacheStream},
		{"chat/completions/cache-read", "/v1/chat/completions", chat, cacheStream},
		{"messages/cache-read/plain", "/v1/messages", plain, cacheJSON},
		{"messages/cache-read/error", "/v1/messages", plain, cacheError},
		{"messages/cache-read/error-string", "/v1/messages", plain, badReadType},
		{"messages/cache-read/error-duplicate", "/v1/messages", plain, duplicateRead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			upstreamError := tc.receipt == cacheError || tc.receipt == badReadType || tc.receipt == duplicateRead
			var hits atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.Method != "POST" || r.URL.Path != "/v1/messages" {
					t.Error("unexpected endpoint")
				}
				if tc.receipt == cacheJSON || upstreamError {
					w.Header().Set("Content-Type", "application/json")
				} else {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if upstreamError {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				_, _ = w.Write([]byte(tc.receipt))
			}))
			t.Cleanup(server.Close)
			input, output, read := int64(1_000_000), int64(2_000_000), int64(3_000_000)
			ch := Channel{
				ID: "local-usage", Name: "local-usage", Protocol: string(messagesAPI),
				BaseURL: server.URL, PublicModel: "pool", UpstreamModel: "claude-sonnet-4-6", Priority: 10, Enabled: true,
				RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &input, OutputMicrodollarsPer1M: &output, CacheReadMicrodollarsPer1M: &read},
			}
			if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
				t.Fatalf("add channel: %d %s", code, raw)
			}
			w := limitsResponse(e, "POST", tc.path, "", "kb", tc.body)
			success := w.Code == 200 && strings.Contains(w.Body.String(), `"ok"`)
			if hits.Load() != 1 || (!upstreamError && !success) || (upstreamError && w.Code != http.StatusServiceUnavailable) {
				t.Fatalf("hits=%d status=%d, body=%s", hits.Load(), w.Code, w.Body)
			}
			id := w.Header().Get("X-Tollarch-Request-Id")
			if id == "" {
				t.Fatal("missing request ID")
			}
			first := waitForAuditRow(t, e, id)
			rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: id})
			if err != nil || len(rows) != 1 {
				t.Fatalf("ledger rows=%d err=%v", len(rows), err)
			}
			row := rows[0]
			if upstreamError {
				if len(first.Attempts) != 1 {
					t.Fatalf("unexpected attempts: %d", len(first.Attempts))
				}
				for _, group := range [][]meter.Dim{first.Dims, first.Attempts[0].Dims} {
					for _, dim := range group {
						if dim.PriceStatus != "unknown" || dim.Cost != 0 {
							t.Errorf("damaged error receipt priced %s at %v", dim.Dim, dim.Cost)
						}
					}
				}
				if row.Status != "unknown" {
					t.Errorf("expected unknown status, got %s", row.Status)
				}
			}
			if row.Microdollars != nil {
				t.Errorf("settled %d microdollars despite invalid final usage", *row.Microdollars)
			}
			if !row.CostPending || !first.CostPending || first.Microdollars != nil || row.InputTokens == nil || *row.InputTokens != 8 {
				t.Error("want known input and a pending cost in both ledger and audit")
			}
			if tc.receipt == stream {
				if row.OutputTokens != nil {
					t.Error("invalid final output count was used")
				}
				return
			}
			if summary := first.CostSummary(); len(summary.Cost) != 0 || summary.PendingCostRows != 1 {
				t.Errorf("damaged cache read contributed to cost summary: %+v", summary)
			}
			if row.OutputTokens == nil || *row.OutputTokens != 100 || strings.Contains(w.Body.String(), pricing.InvalidCacheRead) {
				t.Error("damaged cache read changed the output or leaked a billing marker")
			}
			hasRead := tc.receipt == cacheStream || tc.receipt == duplicateRead
			if hasRead && (row.CacheReadTokens == nil || *row.CacheReadTokens != 2) || !hasRead && row.CacheReadTokens != nil {
				t.Error("retain only the known read quantity")
			}
			export := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv?request_id="+id, "alice", "", "", 200)
			byID, cols := failureReconciliationCSVRows(t, export, "x_tollarch_request_id")
			if line := byID[id]; len(byID) != 1 || line == nil || line[cols["x_tollarch_cost_pending"]] != "true" || line[cols["BilledCost"]] != "" || line[cols["EffectiveCost"]] != "" {
				t.Error("expected one matching CSV row with pending cost and no amount")
			}
		})
	}
}
