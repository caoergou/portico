package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/ext"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

// meterLog is a sink that keeps what it gets.
type meterLog struct {
	mu     sync.Mutex
	events []ext.MeterEvent
}

func (l *meterLog) ID() string { return "log" }
func (l *meterLog) Emit(_ context.Context, ev ext.MeterEvent) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, ev)
	return nil
}

func logMeterEvents(g *Gateway) *meterLog {
	l := &meterLog{}
	g.MeterOut = ext.NewMeterDispatcher(64, 1, l)
	return l
}

func ledgerRecords(t *testing.T, g *Gateway) []meter.LedgerEvent {
	t.Helper()
	g.Bus.Wait()
	rows, err := g.Ledger.QueryHistoryAsc(t.Context(), meter.UsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// compare ends the queue and requires one event per ledger record, equal to what
// the ledger returns for it. It returns the records, oldest first.
func (l *meterLog) compare(t *testing.T, g *Gateway) []meter.LedgerEvent {
	t.Helper()
	rows := ledgerRecords(t, g)
	g.MeterOut.Close()
	got := map[string]ext.MeterEvent{}
	for _, ev := range l.events {
		got[ev.RequestID] = ev
	}
	if len(rows) == 0 || len(l.events) != len(rows) || len(got) != len(rows) {
		t.Fatalf("%d events with %d request IDs for %d ledger records", len(l.events), len(got), len(rows))
	}
	for _, row := range rows {
		// The requested name stays in the ledger: a caller can write into it.
		model, ok := strings.CutPrefix(row.Capability, "model:")
		model = strings.TrimPrefix(model, "managed/")
		if meter.IsProbe(row.Capability) {
			model = row.RequestedModel // of the tested route
		} else if !ok {
			model = "" // a search, an image or an MCP tool
		}
		want := ext.MeterEvent{
			RequestID: row.RequestID, UserID: row.UserID, KeyID: row.KeyID, Capability: row.Capability, Model: model, Status: row.Status,
			ChannelID: row.ChannelID, InputTokens: row.InputTokens, OutputTokens: row.OutputTokens, CacheRead: row.CacheReadTokens, CacheWrite: row.CacheWriteTokens,
			Currency: row.Currency, CostMicros: row.Microdollars, CostIncomplete: meter.EventRow(row).HasUnpricedSearch(), LatencyMS: row.LatencyMS,
		}
		if row.HTTPStatus != nil {
			want.HTTPStatus = *row.HTTPStatus
		}
		ev := got[row.RequestID]
		if !ev.OccurredAt.Equal(row.CreatedAt) {
			t.Errorf("event at %s, record at %s", ev.OccurredAt, row.CreatedAt)
		}
		ev.OccurredAt = time.Time{}
		if !reflect.DeepEqual(ev, want) {
			a, _ := json.Marshal(ev)
			b, _ := json.Marshal(want)
			t.Errorf("event  %s\nrecord %s", a, b)
		}
	}
	return rows
}

// meterChannel serves the model "pool" at 1 and 2 USD per million tokens.
func meterChannel(t *testing.T, e *env, id string, priority int32, reply http.HandlerFunc) {
	t.Helper()
	upstream := httptest.NewServer(reply)
	t.Cleanup(upstream.Close)
	ch := Channel{ID: id, Name: id, Protocol: string(chatAPI), BaseURL: upstream.URL + "/v1", PublicModel: "pool", UpstreamModel: id + "-model", Priority: priority, Enabled: true,
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(2_000_000))}}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != 201 {
		t.Fatalf("create %s: %d %s", id, code, raw)
	}
}

func meterChat(e *env, key, model, prompt string, stream bool) (int, string) {
	e.t.Helper()
	code, _, raw := e.do("POST", "/v1/chat/completions", key, map[string]any{"model": model, "stream": stream, "messages": []any{map[string]any{"role": "user", "content": prompt}}})
	return code, raw
}

func chatReply(mode string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { writeProtocolReply(w, string(chatAPI), mode) }
}

func TestMeterEventMatchesLedgerRecord(t *testing.T) {
	type record struct {
		status string
		cost   int64 // -1: unknown
		input  int64
	}
	for _, tc := range []struct {
		name     string
		run      func(t *testing.T, e *env) (code int)
		code     int
		records  []record
		attempts int // of the last record
	}{
		{"success", func(t *testing.T, e *env) int {
			meterChannel(t, e, "a", 1, chatReply("completion"))
			code, _ := meterChat(e, "kb", "pool", "hi", false)
			return code
		}, 200, []record{{"ok", 25, 11}}, 1},
		{"stream", func(t *testing.T, e *env) int {
			meterChannel(t, e, "a", 1, chatReply("stream"))
			code, _ := meterChat(e, "kb", "pool", "hi", true)
			return code
		}, 200, []record{{"ok", 25, 11}}, 1},
		{"unpriced model", func(t *testing.T, e *env) int {
			addPoolDeployment(t, e, "a", chatAPI, 1, chatReply("completion"))
			code, _ := meterChat(e, "kb", "pool", "hi", false)
			return code
		}, 200, []record{{"ok", -1, 11}}, 1},
		{"upstream failure", func(t *testing.T, e *env) int {
			meterChannel(t, e, "a", 1, answer(500, `{"error":{"message":"down"}}`))
			code, _ := meterChat(e, "kb", "pool", "hi", false)
			return code
		}, 500, []record{{"unknown", -1, -1}}, 1},
		{"refused before the provider", func(t *testing.T, e *env) int {
			meterChannel(t, e, "a", 1, chatReply("completion"))
			code, _ := meterChat(e, "kc", "pool", "hi", false)
			return code
		}, 403, []record{{"denied", 0, -1}}, 0},
		{"standby after 429", func(t *testing.T, e *env) int {
			meterChannel(t, e, "a", 9, answer(429, `{}`))
			meterChannel(t, e, "b", 1, chatReply("completion"))
			code, _ := meterChat(e, "kb", "pool", "hi", false)
			return code
		}, 200, []record{{"ok", 25, 11}}, 2},
		{"an administrator's test of a route", func(t *testing.T, e *env) int {
			meterChannel(t, e, "a", 1, chatReply("completion"))
			code, _, _ := e.do("POST", "/admin/api/channels/a/probe", "ka", map[string]any{})
			return code
		}, 200, []record{{"ok", 25, 11}}, 1},
		// Known gap S1: a configured model gets one record per attempt.
		{"standby of a configured model", func(_ *testing.T, e *env) int {
			code, _ := meterChat(e, "kb", "echo", "#down:mock", false)
			return code
		}, 200, []record{{"error", -1, -1}, {"ok", -1, 9}}, 1},
	} {
		for _, stored := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stored=%t", tc.name, stored), func(t *testing.T) {
				e := setup(t)
				if stored {
					attachTempSQLiteStore(t, e, true)
				}
				events := logMeterEvents(e.g)
				if code := tc.run(t, e); code != tc.code {
					t.Fatalf("status %d, want %d", code, tc.code)
				}
				rows := events.compare(t, e.g)
				var got []record
				known := func(v *int64) int64 {
					if v == nil {
						return -1
					}
					return *v
				}
				for _, r := range rows {
					got = append(got, record{r.Status, known(r.Microdollars), known(r.InputTokens)})
				}
				if !reflect.DeepEqual(got, tc.records) {
					t.Fatalf("records %+v, want %+v", got, tc.records)
				}
				if n := len(meter.EventRow(rows[len(rows)-1]).Attempts); n != tc.attempts {
					t.Fatalf("%d attempts, want %d", n, tc.attempts)
				}
			})
		}
	}
}

func TestMeterEventForEmbeddings(t *testing.T) {
	down := httptest.NewServer(answer(503, `{}`))
	defer down.Close()
	up := httptest.NewServer(answer(200, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1,2]}],"usage":{"prompt_tokens":5,"total_tokens":5}}`))
	defer up.Close()
	key := "TOLLARCH_TEST_EMBED_KEY"
	plugin := func(id, url string, priority int) *manifest.Manifest {
		return &manifest.Manifest{ID: id, Kind: "model", Catalog: &manifest.Catalog{Provider: "embed-primary"}, Models: []string{"text-embed-3"}, Priority: priority, APIKeyEnv: &key,
			Upstream: manifest.Upstream{URL: url + "/v1", Protocol: "openai-chat"}}
	}
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored=%t", stored), func(t *testing.T) {
			e := newRetrievalTestEnv(t, []*manifest.Manifest{plugin("first", down.URL, 9), plugin("second", up.URL, 1)})
			if stored {
				attachTempSQLiteStore(t, &env{t: t, g: e.g}, true)
			}
			events := logMeterEvents(e.g)
			if resp, raw := e.postJSON("/v1/embeddings", e.aliceKey, `{"model":"text-embed-3","input":"hi"}`); resp.StatusCode != 200 {
				t.Fatalf("%d %s", resp.StatusCode, raw)
			}
			rows := events.compare(t, e.g)
			if len(rows) != 1 || len(meter.EventRow(rows[0]).Attempts) != 2 || rows[0].InputTokens == nil || *rows[0].InputTokens != 5 || rows[0].Microdollars != nil {
				t.Fatalf("records: %+v", rows)
			}
		})
	}
}

// A token count writes no record. The refusal of one for a managed model does.
func TestMeterEventOfATokenCount(t *testing.T) {
	e := setup(t)
	meterChannel(t, e, "a", 1, chatReply("completion"))
	events := logMeterEvents(e.g)
	for key, want := range map[string]int{"kb": 200, "kc": 403} {
		body := map[string]any{"model": "pool", "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
		if code, _, raw := e.do("POST", "/v1/messages/count_tokens", key, body); code != want {
			t.Fatalf("%s: %d %s", key, code, raw)
		}
	}
	if rows := events.compare(t, e.g); len(rows) != 1 || rows[0].Status != "denied" {
		t.Fatalf("records: %+v", rows)
	}
}

// Only a model call names a model: any other capability would pass for one.
func TestMeterEventOfAToolNamesNoModel(t *testing.T) {
	for _, stored := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored=%t", stored), func(t *testing.T) {
			e := setup(t)
			if stored {
				attachTempSQLiteStore(t, e, true)
			}
			events := logMeterEvents(e.g)
			for _, call := range []struct {
				path string
				body map[string]any
			}{
				{"/v1/images/generations", map[string]any{"prompt": "an arch", "size": "1K"}},
				{"/v1/search", map[string]any{"query": "tollarch"}},
				{"/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "mcp-demo-docs__whoami", "arguments": map[string]any{}}}},
			} {
				if code, _, raw := e.do("POST", call.path, "ka", call.body); code != 200 {
					t.Fatalf("%s: %d %s", call.path, code, raw)
				}
				e.g.Bus.Wait()
			}
			events.compare(t, e.g)
			var got []string
			for _, ev := range events.events {
				got = append(got, ev.Capability)
				if raw, _ := json.Marshal(ev); ev.Status != "ok" || strings.Contains(string(raw), `"model"`) {
					t.Errorf("event of a tool: %s", raw)
				}
			}
			if want := []string{"tool:image-generation", "tool:web-search", "mcp:mcp-demo-docs"}; !slices.Equal(got, want) {
				t.Errorf("events of %q, want %q", got, want)
			}
		})
	}
}

// The amount of the record leaves out a fee without a price. The event says so.
func TestMeterEventMarksExcludedFee(t *testing.T) {
	e := limitsFixture(t)
	limitsModelUpstream(t, e, true)
	events := logMeterEvents(e.g)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", strings.TrimSuffix(limitsChat, "}")+`,"enable_search":true}`, 200)
	events.compare(t, e.g)
	if ev := events.events[0]; !ev.CostIncomplete || ev.CostMicros == nil {
		t.Fatalf("event of a search without a price: %+v", ev)
	}
}

// The record stays open when its settlement fails, and there is none when the
// first write fails.
func TestMeterEventFollowsFailedLedgerWrites(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	upstream := httptest.NewServer(chatReply("completion"))
	defer upstream.Close()
	fault := &ledgerTestStore{}
	g := newLedgerTestGateway(t, filepath.Join(t.TempDir(), "state.json"), upstream.URL, fault)
	fault.preCommit = func(ctx context.Context, tx *sql.Tx) error {
		var settled int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM ledger_events WHERE status <> 'pending'`).Scan(&settled); err != nil || settled == 0 {
			return err
		}
		return errors.New("injected write failure")
	}
	// The call has lasted a second. The open record does not know that yet.
	g.Bus.On(hooks.QuotaReserve, "test/earlier", 1, func(_ context.Context, c any) (any, error) {
		c.(*Call).Started = c.(*Call).Started.Add(-time.Second)
		return nil, nil
	})
	events := logMeterEvents(g)
	handler := g.Handler()
	if rec := sendLedgerTestRequest(g, handler); rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	g.Cfg.Groups["test"] = config.Group{}
	if rec := sendLedgerTestRequest(g, handler); rec.Code != 403 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rows := events.compare(t, g); len(rows) != 1 || rows[0].Status != "pending" {
		t.Fatalf("records: %+v", rows)
	}
}

// A static provider can be named "managed". Its model "pool" and the managed model
// "pool" then have the same capability, and the event has to tell them apart. Which
// name leads to which one depends on whether members see the providers.
func TestMeterEventOfAStaticProviderNamedManaged(t *testing.T) {
	const static, managed = "managed/pool", "pool" // what the events call them
	e := setup(t)
	attachTempSQLiteStore(t, e, true)
	meterChannel(t, e, "a", 1, chatReply("completion"))
	e.g.SetPlugins([]*manifest.Manifest{{
		ID: "model-managed", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "managed"},
		Models: []string{"pool", "managed/pool"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}})
	events := logMeterEvents(e.g)
	want := map[string]string{} // model by request ID
	send := func(name, path, key, model, contentType string, body []byte, header ...string) string {
		t.Helper()
		req, _ := http.NewRequest("POST", e.srv.URL+path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("X-Tollarch-Session-Id", "task-"+strings.ReplaceAll(model, "/", "-"))
		for i := 0; i < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		id := resp.Header.Get("X-Tollarch-Request-Id")
		if id == "" {
			t.Fatalf("%s: HTTP %d without a request ID", name, resp.StatusCode)
		}
		want[id] = model
		return id
	}
	request := func(name, path, key, asked, model string, header ...string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"model": asked, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "input": "hi", "voice": "alloy"})
		return send(name, path, key, model, "application/json", body, header...)
	}
	const chat = "/v1/chat/completions"
	for i, show := range []bool{true, false} {
		e.g.setVisibilityCache(e.g.visibilityStore(), show, int64(i+1))
		names := map[string]string{"managed/pool": static, "managed/managed/pool": managed}
		if !show {
			names = map[string]string{"pool": static, "managed/pool": "managed/managed/pool", "managed/managed/pool": managed}
		}
		for asked, model := range names {
			served := request("chat", chat, "kb", asked, model)
			rows := ledgerRecords(t, e.g)
			if row := rows[len(rows)-1]; row.RequestID != served || row.Status != "ok" || row.Capability != "model:managed/"+strings.TrimPrefix(model, "managed/") || (row.DeploymentID != "") != (model == managed) {
				t.Fatalf("show=%t: %q was served as %+v, want %s", show, asked, row, model)
			}
			request("embeddings", "/v1/embeddings", "kb", asked, model)
			request("speech", "/v1/audio/speech", "kb", asked, model)
			request("no route fits", chat, "kb", asked, model, RequireZDRHeader, "true")
			// Both models speak another protocol, and nothing translates this part.
			unknown, _ := json.Marshal(map[string]any{"model": asked, "max_tokens": 9, "messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "unknown"}}}}})
			refused := send("no route takes the format", "/v1/messages", "kb", model, "application/json", unknown)
			rows = ledgerRecords(t, e.g)
			if row := rows[len(rows)-1]; row.RequestID != refused || row.Status != "error" || row.ErrorCode == "" || len(meter.EventRow(row).Attempts) != 0 {
				t.Fatalf("show=%t: a request for %q was not refused for its format: %+v", show, asked, row)
			}
			form, contentType := makeMultipartBody(t, map[string]string{"model": asked}, "file", "a.wav", []byte("RIFF"))
			send("transcription", "/v1/audio/transcriptions", "kb", model, contentType, form)
			send("translation", "/v1/audio/translations", "kb", model, contentType, form)
			if show { // a hidden static model is unknown to the others
				request("not entitled", chat, "kc", asked, model)
			}
		}
	}
	// A paused task is refused before a route is tried.
	e.g.setVisibilityCache(e.g.visibilityStore(), true, 3)
	for asked, model := range map[string]string{"managed/pool": static, "managed/managed/pool": managed} {
		rows := ledgerRecords(t, e.g)
		task := rows[slices.IndexFunc(rows, func(r meter.LedgerEvent) bool { return r.SessionKeyHash != "" && want[r.RequestID] == model })].SessionKeyHash
		if _, err := e.g.savePause(t.Context(), e.g.pauseStore(), task, "", 0, new(5), access.AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "pause"}); err != nil {
			t.Fatal(err)
		}
		request("paused", chat, "kb", asked, model)
		if rows := ledgerRecords(t, e.g); rows[len(rows)-1].ErrorCode != pauseCode {
			t.Fatalf("not refused for the pause: %+v", rows[len(rows)-1])
		}
	}
	e.g.Bus.Wait()
	e.g.MeterOut.Close()
	if len(events.events) != len(want) {
		t.Errorf("%d events for %d requests", len(events.events), len(want))
	}
	for _, ev := range events.events {
		if ev.Model != want[ev.RequestID] {
			t.Errorf("event of the model %q, want %q: %+v", ev.Model, want[ev.RequestID], ev)
		}
	}
}

// The approval of a subscription ends between the intent and the call. Nothing is
// sent, and the record keeps the plan that it was meant for.
func TestMeterEventOfAWithdrawnRequest(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.mustEnable("plan", nil)
	e.approve("plan")
	withdraw := e.decision("plan", map[string]any{"action": "revoke"})
	store := &ledgerTestStore{Store: e.g.Access.Store()}
	if err := e.g.Ledger.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	store.after = func(n int) error {
		if n == 1 { // the intent is stored
			if code, raw := doWaveBJSON(t, e.srv, http.MethodPut, "/admin/api/connections/plan", consentAdmin, withdraw); code != 200 {
				t.Errorf("withdraw: %d %s", code, raw)
			}
		}
		return nil
	}
	events := logMeterEvents(e.g)
	code, raw := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
		"model": "plan-m", "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	if code != 403 || e.calls("plan") != 0 {
		t.Fatalf("%d after %d calls: %s", code, e.calls("plan"), raw)
	}
	rows := events.compare(t, e.g)
	if len(rows) != 1 || rows[0].ChannelID != "plan" || rows[0].AttemptsJSON != "[]" || rows[0].Microdollars == nil || *rows[0].Microdollars != 0 {
		t.Fatalf("records: %+v", rows)
	}
}

// The provider of the intent is down and another one answers. The record of an
// embedding request keeps the capability of its intent, and the event repeats it.
func TestMeterEventKeepsTheCapabilityOfTheIntent(t *testing.T) {
	down := httptest.NewServer(answer(503, `{}`))
	defer down.Close()
	up := httptest.NewServer(answer(200, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[1,2]}],"usage":{"prompt_tokens":5,"total_tokens":5}}`))
	defer up.Close()
	plugin := func(provider, url string, priority int) *manifest.Manifest {
		return &manifest.Manifest{ID: provider, Kind: "model", Catalog: &manifest.Catalog{Provider: provider}, Models: []string{"text-embed-3"}, Priority: priority,
			Upstream: manifest.Upstream{URL: url + "/v1", Protocol: "openai-chat"}}
	}
	e := newRetrievalTestEnv(t, []*manifest.Manifest{plugin("embed-primary", down.URL, 9), plugin("embed-backup", up.URL, 1)})
	attachTempSQLiteStore(t, &env{t: t, g: e.g}, true)
	events := logMeterEvents(e.g)
	if resp, raw := e.postJSON("/v1/embeddings", e.aliceKey, `{"model":"text-embed-3","input":"hi"}`); resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, raw)
	}
	if rows := events.compare(t, e.g); len(rows) != 1 || rows[0].Capability != "model:embed-primary/text-embed-3" || rows[0].Plugin != "embed-backup" {
		t.Fatalf("records: %+v", rows)
	}
}

// The gateway asks the ledger when it does not know how a settlement ended.
func TestMeterEventAfterAnUncertainSettlement(t *testing.T) {
	lost := errors.New("injected: no reply from the database")
	for _, tc := range []struct {
		name   string
		fault  func(t *testing.T, g *Gateway, store *ledgerTestStore)
		status string // of the record and its event; empty: no event
	}{
		// The commit went through, its reply did not. The retry is told that the
		// record is settled (ErrAttemptAlreadySettled).
		{"settled without a reply", func(_ *testing.T, _ *Gateway, store *ledgerTestStore) {
			store.after = func(n int) error {
				if n == 2 {
					return lost
				}
				return nil
			}
		}, "ok"},
		// Another process ended the record, as a start does with old ones.
		{"settled by another process", func(t *testing.T, g *Gateway, store *ledgerTestStore) {
			store.after = func(n int) error {
				if n == 1 {
					if _, err := g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET status = 'unknown', latency_ms = 77`); err != nil {
						t.Error(err)
					}
				}
				return nil
			}
		}, "unknown"},
		// ErrAttemptNotFound
		{"record gone", func(t *testing.T, g *Gateway, store *ledgerTestStore) {
			store.after = func(n int) error {
				if n == 1 {
					if _, err := g.Access.SQLiteStore().DB().Exec(`DELETE FROM ledger_events`); err != nil {
						t.Error(err)
					}
				}
				return nil
			}
		}, ""},
		{"ledger unreadable", func(_ *testing.T, _ *Gateway, store *ledgerTestStore) {
			store.before = func(n int) error {
				if n > 1 {
					return lost
				}
				return nil
			}
		}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
			upstream := httptest.NewServer(chatReply("completion"))
			defer upstream.Close()
			store := &ledgerTestStore{}
			g := newLedgerTestGateway(t, filepath.Join(t.TempDir(), "state.json"), upstream.URL, store)
			tc.fault(t, g, store)
			events := logMeterEvents(g)
			if rec := ledgerTestRequest(g); rec.Code != 200 {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			store.before, store.after = nil, nil
			if tc.status == "" {
				g.MeterOut.Close()
				if len(events.events) != 0 {
					t.Fatalf("an event without a known record: %+v", events.events)
				}
				return
			}
			if rows := events.compare(t, g); len(rows) != 1 || rows[0].Status != tc.status {
				t.Fatalf("records: %+v", rows)
			}
		})
	}
}

// meterEventLog returns the reasons for which the gateway left an event out, by
// request ID. No line of the log may hold private text.
func meterEventLog(t *testing.T, private string) func() map[string][]string {
	t.Helper()
	var logs bytes.Buffer
	old, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() {
		slog.SetDefault(old)
		log.SetOutput(out)
		log.SetFlags(flags)
	})
	return func() map[string][]string {
		t.Helper()
		reasons := map[string][]string{}
		for line := range strings.Lines(logs.String()) {
			var entry map[string]any
			if err := json.Unmarshal([]byte(line), &entry); err != nil {
				t.Fatal(err)
			}
			if private != "" && strings.Contains(line, private) {
				t.Errorf("the log holds %q: %s", private, line)
			}
			if entry["msg"] != "meter event left out" {
				continue
			}
			id, _ := entry["request_id"].(string)
			reason, _ := entry["reason"].(string)
			reasons[id] = append(reasons[id], reason)
			if len(entry) != 5 { // time, level, msg and the two
				t.Errorf("the log says more than the request ID and the reason: %s", line)
			}
		}
		return reasons
	}
}

// The first write of a record is committed and its reply is lost. The gateway
// cannot know that the record is there, so it sends no event for it. To send one
// is a change of the contract in docs/plugin-model.md.
func TestMeterEventNeedsAnAcknowledgedRecord(t *testing.T) {
	lost := errors.New("injected: no reply from the database")
	for _, tc := range []struct {
		name    string
		refused bool
		before  error // of the first write; nil: it is committed and its reply is lost
		busy    int   // deployments that answer 429; the reply to each one's first write is lost too
		code    int
		records []string // status, sorted
		events  []string
		leftOut []string
	}{
		{"record of a refusal", true, nil, 0, 403, []string{"denied"}, nil, []string{"unacknowledged"}},
		// The call goes on without its first record and writes another one.
		{"open record of a call", false, nil, 0, 200, []string{"ok", "pending"}, []string{"ok"}, []string{"unacknowledged"}},
		// Each attempt tries again to open a record, and each lost reply leaves one.
		{"open records of two attempts", false, nil, 1, 200, []string{"ok", "pending", "pending"}, []string{"ok"}, []string{"unacknowledged", "unacknowledged"}},
		// The ledger says that it wrote nothing: there is no record to miss.
		{"open record refused", false, access.ErrSlotConflict, 0, 200, []string{"ok"}, []string{"ok"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
			upstream := httptest.NewServer(chatReply("completion"))
			defer upstream.Close()
			store := &ledgerTestStore{}
			g := newLedgerTestGateway(t, filepath.Join(t.TempDir(), "state.json"), upstream.URL, store)
			if tc.refused {
				g.Cfg.Groups["test"] = config.Group{}
			}
			for i := range tc.busy {
				limited := httptest.NewServer(answer(429, `{}`))
				defer limited.Close()
				ch := g.channels.rows[0]
				ch.ID, ch.BaseURL, ch.Priority = fmt.Sprintf("busy-%d", i), limited.URL+"/v1", 9
				g.channels.rows = append(g.channels.rows, ch)
			}
			first := func(err error) func(int) error {
				return func(n int) error {
					if n <= 1+tc.busy {
						return err
					}
					return nil
				}
			}
			if store.before = first(tc.before); tc.before == nil {
				store.after = first(lost)
			}
			events, leftOut := logMeterEvents(g), meterEventLog(t, "")
			rec := ledgerTestRequest(g)
			store.before, store.after = nil, nil
			g.MeterOut.Close()
			var records, sent []string
			for _, row := range ledgerRecords(t, g) {
				records = append(records, row.Status)
			}
			for _, ev := range events.events {
				sent = append(sent, ev.Status)
			}
			slices.Sort(records)
			if rec.Code != tc.code || !slices.Equal(records, tc.records) || !slices.Equal(sent, tc.events) {
				t.Errorf("HTTP %d, records %v and events %v; want %d, %v and %v", rec.Code, records, sent, tc.code, tc.records, tc.events)
			}
			want := map[string][]string{}
			if tc.leftOut != nil {
				want[rec.Header().Get("X-Tollarch-Request-Id")] = tc.leftOut
			}
			if got := leftOut(); !reflect.DeepEqual(got, want) {
				t.Errorf("left out %v, want %v", got, want)
			}
		})
	}
}

// The gateway reads a record back and cannot. The database repeats stored values
// in its errors, so none of them may reach the log.
func TestMeterEventLogKeepsTheStoreErrorOut(t *testing.T) {
	const marker = "MARKER-5c0d"
	for reason, fault := range map[string]func(t *testing.T, g *Gateway, n int) error{
		"read_failed": func(*testing.T, *Gateway, int) error { return errors.New(marker) },
		"timeout": func(*testing.T, *Gateway, int) error {
			return fmt.Errorf("%s: %w", marker, context.DeadlineExceeded)
		},
		"missing": func(t *testing.T, g *Gateway, n int) error {
			if n == 2 {
				if _, err := g.Access.SQLiteStore().DB().Exec(`DELETE FROM ledger_events`); err != nil {
					t.Error(err)
				}
			}
			return nil
		},
		"read_failed of a malformed value": func(t *testing.T, g *Gateway, n int) error {
			if n == 2 {
				if _, err := g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET status = 'unknown', latency_ms = ?`, marker); err != nil {
					t.Error(err)
				}
			}
			return nil
		},
	} {
		t.Run(reason, func(t *testing.T) {
			t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
			upstream := httptest.NewServer(chatReply("completion"))
			defer upstream.Close()
			store := &ledgerTestStore{}
			g := newLedgerTestGateway(t, filepath.Join(t.TempDir(), "state.json"), upstream.URL, store)
			store.before = func(n int) error {
				if n == 1 { // the intent
					return nil
				}
				return fault(t, g, n)
			}
			events, leftOut := logMeterEvents(g), meterEventLog(t, marker)
			rec := ledgerTestRequest(g)
			g.MeterOut.Close()
			reason, _, _ := strings.Cut(reason, " ")
			want := map[string][]string{rec.Header().Get("X-Tollarch-Request-Id"): {reason}}
			if got := leftOut(); rec.Code != 200 || len(events.events) != 0 || !reflect.DeepEqual(got, want) {
				t.Errorf("HTTP %d, %d events, left out %v; want 200, none and %v", rec.Code, len(events.events), got, want)
			}
		})
	}
}

func TestMeterEventHoldsNoContent(t *testing.T) {
	const marker = "MARKER-b7e1"
	e := setup(t)
	attachTempSQLiteStore(t, e, true)
	e.g.Cfg.ModelAliases = map[string]string{"pool-*": "managed/pool", "mock-*": "mock/echo"}
	meterChannel(t, e, "a", 1, answer(400, `{"error":{"message":"`+marker+`","type":"`+marker+`","code":"`+marker+`"}}`))
	events := logMeterEvents(e.g)
	// With a wildcard alias the caller writes the rest of the name.
	models := map[string]string{"pool": "pool"} // by requested name
	for prefix, model := range map[string]string{"pool-": "pool", "mock-": "mock/echo"} {
		for _, rest := range []string{marker, marker + "\r\n\x00\x1b[31m", marker + strings.Repeat("x", 1024)} {
			models[prefix+rest] = model
		}
	}
	for asked := range models {
		for key, denied := range map[string]bool{"kb": false, "kc": true} {
			body, _ := json.Marshal(map[string]any{"model": asked, "messages": []any{map[string]any{"role": "user", "content": marker}}})
			req, _ := http.NewRequest("POST", e.srv.URL+"/v1/chat/completions", bytes.NewReader(body))
			for name, value := range map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json", "X-Tollarch-Session-Id": marker, "User-Agent": marker} {
				req.Header.Set(name, value)
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if (resp.StatusCode == http.StatusForbidden) != denied {
				t.Fatalf("%.40q with %s: HTTP %d", asked, key, resp.StatusCode)
			}
		}
	}
	rows := events.compare(t, e.g)
	if len(rows) != 2*len(models) {
		t.Fatalf("%d records for %d requests", len(rows), 2*len(models))
	}
	sent := map[string]ext.MeterEvent{}
	for _, ev := range events.events {
		sent[ev.RequestID] = ev
	}
	for _, row := range rows {
		ev := sent[row.RequestID]
		if model, asked := models[row.RequestedModel]; !asked || ev.Model != model {
			t.Errorf("event names the model %.40q for the recorded name %.40q", ev.Model, row.RequestedModel)
		}
		raw, _ := json.Marshal(ev)
		if row.SessionKeyHash == "" || row.ErrorCode == "" && row.Status != "ok" {
			t.Fatalf("the record has no task or error to leave out: %+v", row)
		}
		for _, private := range []string{marker, row.SessionKeyHash, row.ErrorCode, "127.0.0.1", "kb\"", "kc\""} {
			if private != "" && strings.Contains(string(raw), private) {
				t.Errorf("event holds %.40q: %.400s", private, raw)
			}
		}
	}
}
