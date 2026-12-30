package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
	"modernc.org/sqlite"
)

var (
	rtHookOnce       sync.Once
	rtActiveCounters sync.Map // token string -> *sqlOpCounter
	rtTokenSeq       atomic.Uint64
)

type sqlOpSnapshot struct {
	TotalOps     int
	Selects      int
	Inserts      int
	Updates      int
	Deletes      int
	Transactions int
	Commits      int
	TableSelects map[string]int
}

type sqlOpCounter struct {
	mu           sync.Mutex
	totalOps     int
	selects      int
	inserts      int
	updates      int
	deletes      int
	transactions int
	commits      int
	tableSelects map[string]int
}

func newSQLOpCounter() *sqlOpCounter {
	return &sqlOpCounter{tableSelects: map[string]int{}}
}

func (c *sqlOpCounter) Reset() {
	c.mu.Lock()
	c.totalOps = 0
	c.selects = 0
	c.inserts = 0
	c.updates = 0
	c.deletes = 0
	c.transactions = 0
	c.commits = 0
	c.tableSelects = map[string]int{}
	c.mu.Unlock()
}

func (c *sqlOpCounter) Snapshot() sqlOpSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return sqlOpSnapshot{
		TotalOps:     c.totalOps,
		Selects:      c.selects,
		Inserts:      c.inserts,
		Updates:      c.updates,
		Deletes:      c.deletes,
		Transactions: c.transactions,
		Commits:      c.commits,
		TableSelects: maps.Clone(c.tableSelects),
	}
}

func ensureSQLCounterHook() {
	rtHookOnce.Do(func() {
		sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
			var matched *sqlOpCounter
			rtActiveCounters.Range(func(k, v any) bool {
				if strings.Contains(dsn, k.(string)) {
					matched = v.(*sqlOpCounter)
					return false
				}
				return true
			})
			if matched == nil {
				return nil
			}
			authReg, ok := conn.(sqlite.AuthorizerRegisterer)
			if !ok {
				return fmt.Errorf("sqlite connection does not support AuthorizerRegisterer")
			}
			// Track statement epochs per physical SQLite connection so each
			// SELECT FROM <table> counts once regardless of column count.
			var (
				epoch       uint64
				seenInEpoch = map[string]uint64{}
			)
			if err := authReg.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, arg1, _, _, _ string) sqlite.AuthorizerReturnCode {
				switch action {
				case sqlite.AuthSelect:
					epoch++
					matched.mu.Lock()
					matched.totalOps++
					matched.selects++
					matched.mu.Unlock()
				case sqlite.AuthRead:
					if arg1 != "" && seenInEpoch[arg1] != epoch {
						seenInEpoch[arg1] = epoch
						matched.mu.Lock()
						matched.tableSelects[arg1]++
						matched.mu.Unlock()
					}
				case sqlite.AuthInsert:
					matched.mu.Lock()
					matched.totalOps++
					matched.inserts++
					matched.mu.Unlock()
				case sqlite.AuthUpdate:
					matched.mu.Lock()
					matched.totalOps++
					matched.updates++
					matched.mu.Unlock()
				case sqlite.AuthDelete:
					matched.mu.Lock()
					matched.totalOps++
					matched.deletes++
					matched.mu.Unlock()
				case sqlite.AuthTransaction:
					matched.mu.Lock()
					matched.totalOps++
					matched.transactions++
					matched.mu.Unlock()
				}
				return sqlite.AuthorizerOK
			}); err != nil {
				return err
			}
			if hookReg, ok := conn.(sqlite.HookRegisterer); ok {
				hookReg.RegisterCommitHook(func() int32 {
					matched.mu.Lock()
					matched.commits++
					matched.mu.Unlock()
					return 0
				})
			}
			return nil
		})
	})
}

type roundTripFixture struct {
	env     *env
	counter *sqlOpCounter
	apiKey  string
	hits    *atomic.Int32
	snap    *atomic.Pointer[sqlOpSnapshot]
}

func newRoundTripFixture(t *testing.T, protocol modelAPI) *roundTripFixture {
	t.Helper()
	ensureSQLCounterHook()
	token := fmt.Sprintf("rt_tok_%d.db", rtTokenSeq.Add(1))
	counter := newSQLOpCounter()
	rtActiveCounters.Store(token, counter)
	t.Cleanup(func() { rtActiveCounters.Delete(token) })

	e := setup(t)
	e.g.Cfg.Groups["platform"] = config.Group{Allow: []string{"model:*"}}
	dbPath := filepath.Join(t.TempDir(), token)
	if err := e.g.Access.UseStore(dbPath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	statsSession(t, e)
	t.Cleanup(func() {
		e.g.Bus.Wait()
		_ = e.g.Access.Close()
	})
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatalf("AttachStore: %v", err)
	}
	ctx := context.Background()
	for _, gid := range []string{"eng", "platform"} {
		if err := e.g.Access.UpsertGroupSharedPool(ctx, access.GroupSharedPool{
			GroupID: gid,
			Name:    gid,
		}); err != nil {
			t.Fatalf("UpsertGroupSharedPool(%s): %v", gid, err)
		}
	}
	if ok, err := e.g.Access.EnsureUser("eve", "Eve", "", []string{"eng", "platform"}); err != nil || !ok {
		t.Fatalf("EnsureUser(eve): ok=%v err=%v", ok, err)
	}
	rawKey, _, err := e.g.Access.CreateKey("eve", "rt-key")
	if err != nil {
		t.Fatalf("CreateKey(eve): %v", err)
	}

	var hits atomic.Int32
	var beforeProvider atomic.Pointer[sqlOpSnapshot]
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := counter.Snapshot()
		beforeProvider.Store(&s)
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if protocol == messagesAPI {
			_, _ = io.WriteString(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_rt\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"rt-upstream\",\"content\":[],\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n")
			_, _ = io.WriteString(w, "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n")
			_, _ = io.WriteString(w, "event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n")
			_, _ = io.WriteString(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
		} else {
			_, _ = io.WriteString(w, "data: {\"id\":\"chatcmpl-rt\",\"object\":\"chat.completion.chunk\",\"model\":\"rt-upstream\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
	}))
	t.Cleanup(upstream.Close)

	base := upstream.URL
	if protocol != messagesAPI {
		base += "/v1"
	}
	rate := int64(1_000_000)
	ch := Channel{
		ID:            "rt-model",
		Name:          "RT Model",
		Protocol:      string(protocol),
		BaseURL:       base,
		PublicModel:   "rt-model",
		UpstreamModel: "rt-upstream",
		Enabled:       true,
		RateCard:      &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate},
	}
	if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != http.StatusCreated {
		t.Fatalf("create managed channel: %d %s", status, raw)
	}
	return &roundTripFixture{env: e, counter: counter, apiKey: rawKey, hits: &hits, snap: &beforeProvider}
}

func (f *roundTripFixture) sendStream(t *testing.T, path, body string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.env.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp
}

func TestModelRequestDBRoundTrips(t *testing.T) {
	chatBody := `{"model":"rt-model","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`
	msgBody := `{"model":"rt-model","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`

	assertBounds := func(t *testing.T, label string, s sqlOpSnapshot, maxQuota, maxGroups, maxPrincipals, maxKeys, maxGrace, maxGroupPol, maxCapGrants, maxSelects, maxOps, maxCommits int) {
		t.Helper()
		if got := s.TableSelects["quota_settings"]; got > maxQuota {
			t.Errorf("%s quota_settings selects=%d, want <= %d", label, got, maxQuota)
		}
		if got := s.TableSelects["groups"]; got > maxGroups {
			t.Errorf("%s groups selects=%d, want <= %d", label, got, maxGroups)
		}
		if got := s.TableSelects["principals"]; got > maxPrincipals {
			t.Errorf("%s principals selects=%d, want <= %d", label, got, maxPrincipals)
		}
		if got := s.TableSelects["api_keys"]; got > maxKeys {
			t.Errorf("%s api_keys selects=%d, want <= %d", label, got, maxKeys)
		}
		if got := s.TableSelects["api_key_grace"]; got > maxGrace {
			t.Errorf("%s api_key_grace selects=%d, want <= %d", label, got, maxGrace)
		}
		if got := s.TableSelects["model_group_policies"]; got > maxGroupPol {
			t.Errorf("%s model_group_policies selects=%d, want <= %d", label, got, maxGroupPol)
		}
		if got := s.TableSelects["capability_grants"]; got > maxCapGrants {
			t.Errorf("%s capability_grants selects=%d, want <= %d", label, got, maxCapGrants)
		}
		if s.Selects > maxSelects {
			t.Errorf("%s Selects=%d, want <= %d", label, s.Selects, maxSelects)
		}
		if s.TotalOps > maxOps {
			t.Errorf("%s TotalOps=%d, want <= %d", label, s.TotalOps, maxOps)
		}
		if s.Commits > maxCommits {
			t.Errorf("%s Commits=%d, want <= %d", label, s.Commits, maxCommits)
		}
	}

	assertSettleDelta := func(t *testing.T, label string, before, after sqlOpSnapshot, maxSelects, maxDeletes int) {
		t.Helper()
		if d := after.Selects - before.Selects; d > maxSelects {
			t.Errorf("%s settle Selects delta=%d, want <= %d", label, d, maxSelects)
		}
		if d := after.Deletes - before.Deletes; d > maxDeletes {
			t.Errorf("%s settle Deletes delta=%d, want <= %d", label, d, maxDeletes)
		}
	}

	assertTxBounds := func(t *testing.T, label string, s sqlOpSnapshot, maxTx, maxCommits int) {
		t.Helper()
		if s.Transactions > maxTx {
			t.Errorf("%s Transactions=%d, want <= %d", label, s.Transactions, maxTx)
		}
		if s.Commits > maxCommits {
			t.Errorf("%s Commits=%d, want <= %d", label, s.Commits, maxCommits)
		}
	}

	t.Run("chat_completions_monthly_limit", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		limitsRequest(t, f.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`, 200)
		if resp := f.sendStream(t, "/v1/chat/completions", chatBody); resp.StatusCode != http.StatusOK {
			t.Fatalf("warmup got %d", resp.StatusCode)
		}
		f.env.g.Bus.Wait()
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("warmup FlushKeyUse: %v", err)
		}
		var beforeLastUsed string
		if err := f.env.g.Access.SQLiteStore().DB().QueryRow(`SELECT COALESCE(last_used_at, '') FROM api_keys WHERE user_id = 'eve'`).Scan(&beforeLastUsed); err != nil {
			t.Fatal(err)
		}
		f.hits.Store(0)
		f.snap.Store(nil)
		f.counter.Reset()

		resp := f.sendStream(t, "/v1/chat/completions", chatBody)
		f.env.g.Bus.Wait()
		after := f.counter.Snapshot()
		before := f.snap.Load()
		if resp.StatusCode != http.StatusOK || f.hits.Load() != 1 || before == nil {
			t.Fatalf("status=%d hits=%d before=%v", resp.StatusCode, f.hits.Load(), before)
		}
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("post-request FlushKeyUse: %v", err)
		}
		var afterLastUsed string
		if err := f.env.g.Access.SQLiteStore().DB().QueryRow(`SELECT COALESCE(last_used_at, '') FROM api_keys WHERE user_id = 'eve'`).Scan(&afterLastUsed); err != nil {
			t.Fatal(err)
		}
		if afterLastUsed == "" || afterLastUsed == beforeLastUsed {
			t.Fatalf("expected deferred key telemetry to advance after FlushKeyUse: before=%q after=%q", beforeLastUsed, afterLastUsed)
		}
		t.Logf("chat_monthly before=%+v after=%+v", *before, after)
		// model_group_policies/capability_grants=2 come from LEFT JOINs inside the 2 live modelPrincipal queries (0 extra round trips).
		// quota_settings=3: 1 batched quota/exemption read + 2 subscription_only boundary reads (channelCandidates + checkSubscription).
		// reserveTotals' UNION ALL compound select emits +1 SQLite AuthSelect AST callback vs separate queries, while
		// reserveTx's coalesced EXISTS/_probe query emits 0 extra callbacks. Key last_used telemetry is buffered off the
		// request path (Part 2), leaving a single commit before the provider and two commits total.
		assertBounds(t, "before-provider", *before, 3, 1, 3, 3, 3, 2, 2, 19, 31, 1)
		assertBounds(t, "after-reply", after, 3, 1, 3, 3, 3, 2, 2, 19, 69, 2)
		assertTxBounds(t, "before-provider", *before, 2, 1)
		assertTxBounds(t, "after-reply", after, 4, 2)
		assertSettleDelta(t, "chat_monthly", *before, after, 0, 2)
	})

	t.Run("messages_monthly_limit", func(t *testing.T) {
		f := newRoundTripFixture(t, messagesAPI)
		limitsRequest(t, f.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`, 200)
		if resp := f.sendStream(t, "/v1/messages", msgBody); resp.StatusCode != http.StatusOK {
			t.Fatalf("warmup got %d", resp.StatusCode)
		}
		f.env.g.Bus.Wait()
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("warmup FlushKeyUse: %v", err)
		}
		f.hits.Store(0)
		f.snap.Store(nil)
		f.counter.Reset()

		resp := f.sendStream(t, "/v1/messages", msgBody)
		f.env.g.Bus.Wait()
		after := f.counter.Snapshot()
		before := f.snap.Load()
		if resp.StatusCode != http.StatusOK || f.hits.Load() != 1 || before == nil {
			t.Fatalf("status=%d hits=%d before=%v", resp.StatusCode, f.hits.Load(), before)
		}
		t.Logf("messages_monthly before=%+v after=%+v", *before, after)
		assertBounds(t, "before-provider", *before, 3, 1, 3, 3, 3, 2, 2, 19, 31, 1)
		assertBounds(t, "after-reply", after, 3, 1, 3, 3, 3, 2, 2, 19, 69, 2)
		assertTxBounds(t, "before-provider", *before, 2, 1)
		assertTxBounds(t, "after-reply", after, 4, 2)
		assertSettleDelta(t, "messages_monthly", *before, after, 0, 2)
	})

	t.Run("chat_completions_no_limit", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		if resp := f.sendStream(t, "/v1/chat/completions", chatBody); resp.StatusCode != http.StatusOK {
			t.Fatalf("warmup got %d", resp.StatusCode)
		}
		f.env.g.Bus.Wait()
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("warmup FlushKeyUse: %v", err)
		}
		f.hits.Store(0)
		f.snap.Store(nil)
		f.counter.Reset()

		resp := f.sendStream(t, "/v1/chat/completions", chatBody)
		f.env.g.Bus.Wait()
		after := f.counter.Snapshot()
		before := f.snap.Load()
		if resp.StatusCode != http.StatusOK || f.hits.Load() != 1 || before == nil {
			t.Fatalf("status=%d hits=%d before=%v", resp.StatusCode, f.hits.Load(), before)
		}
		t.Logf("chat_no_limit before=%+v after=%+v", *before, after)
		assertBounds(t, "before-provider", *before, 3, 1, 3, 3, 3, 2, 2, 13, 19, 1)
		assertBounds(t, "after-reply", after, 3, 1, 3, 3, 3, 2, 2, 13, 57, 2)
		assertTxBounds(t, "before-provider", *before, 2, 1)
		assertTxBounds(t, "after-reply", after, 4, 2)
		assertSettleDelta(t, "chat_no_limit", *before, after, 0, 2)
	})

	t.Run("chat_completions_refused_402", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		limitsRequest(t, f.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":1}]}`, 200)
		// Warm up pools and guardrail cache consistently with the 200 subtests.
		if resp := f.sendStream(t, "/v1/chat/completions", chatBody); resp.StatusCode != http.StatusPaymentRequired {
			t.Fatalf("warmup 402 got %d", resp.StatusCode)
		}
		f.env.g.Bus.Wait()
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("warmup FlushKeyUse: %v", err)
		}
		f.hits.Store(0)
		f.snap.Store(nil)
		f.counter.Reset()

		resp := f.sendStream(t, "/v1/chat/completions", chatBody)
		f.env.g.Bus.Wait()
		after := f.counter.Snapshot()
		if resp.StatusCode != http.StatusPaymentRequired || f.hits.Load() != 0 {
			t.Fatalf("status=%d hits=%d, want 402 and 0 hits", resp.StatusCode, f.hits.Load())
		}
		t.Logf("chat_402 after=%+v", after)
		// reserveTotals' UNION ALL compound select emits +1 SQLite AuthSelect AST callback vs separate queries,
		// while reserveTx's coalesced EXISTS/_probe query emits 0 extra callbacks. Key last_used telemetry is
		// buffered off the request path (Part 2).
		assertBounds(t, "402", after, 2, 1, 2, 2, 2, 1, 1, 15, 24, 1)
		assertTxBounds(t, "402", after, 4, 1)
	})

	t.Run("chat_completions_portal_group_grant", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		ctx := context.Background()
		if err := f.env.g.Access.UpsertGroupSharedPool(ctx, access.GroupSharedPool{
			GroupID: "portal_team",
			Name:    "Portal Team",
		}); err != nil {
			t.Fatalf("UpsertGroupSharedPool(portal_team): %v", err)
		}
		if _, err := f.env.g.Access.SetModelGroups("model:managed/rt-model", 0, []string{"portal_team"}); err != nil {
			t.Fatalf("SetModelGroups: %v", err)
		}
		if ok, err := f.env.g.Access.EnsureUser("frank", "Frank", "", []string{"portal_team"}); err != nil || !ok {
			t.Fatalf("EnsureUser(frank): ok=%v err=%v", ok, err)
		}
		frankKey, _, err := f.env.g.Access.CreateKey("frank", "rt-frank-key")
		if err != nil {
			t.Fatalf("CreateKey(frank): %v", err)
		}
		f.apiKey = frankKey
		limitsRequest(t, f.env, "PUT", limitsGroup+"portal_team", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`, 200)
		if resp := f.sendStream(t, "/v1/chat/completions", chatBody); resp.StatusCode != http.StatusOK {
			t.Fatalf("warmup got %d", resp.StatusCode)
		}
		f.env.g.Bus.Wait()
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("warmup FlushKeyUse: %v", err)
		}
		f.hits.Store(0)
		f.snap.Store(nil)
		f.counter.Reset()

		resp := f.sendStream(t, "/v1/chat/completions", chatBody)
		f.env.g.Bus.Wait()
		after := f.counter.Snapshot()
		before := f.snap.Load()
		if resp.StatusCode != http.StatusOK || f.hits.Load() != 1 || before == nil {
			t.Fatalf("status=%d hits=%d before=%v", resp.StatusCode, f.hits.Load(), before)
		}
		t.Logf("chat_portal_group before=%+v after=%+v", *before, after)
		// AuthSelect counts each UNION ALL branch inside BaseEntitled and reserveTotals.
		// groups=5 is 1 shared-pool batch + 2 UNION ALL group branches + 2 persisted-group checks in modelPrincipal.
		assertBounds(t, "before-provider", *before, 3, 5, 3, 3, 3, 4, 4, 33, 45, 1)
		assertBounds(t, "after-reply", after, 3, 5, 3, 3, 3, 4, 4, 33, 83, 2)
		assertTxBounds(t, "before-provider", *before, 2, 1)
		assertTxBounds(t, "after-reply", after, 4, 2)
		assertSettleDelta(t, "chat_portal_group", *before, after, 0, 2)
	})

	t.Run("chat_completions_personal_grant", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		ctx := context.Background()
		if err := f.env.g.Access.UpsertGroupSharedPool(ctx, access.GroupSharedPool{
			GroupID: "personal_team",
			Name:    "Personal Team",
		}); err != nil {
			t.Fatalf("UpsertGroupSharedPool(personal_team): %v", err)
		}
		if ok, err := f.env.g.Access.EnsureUser("grace", "Grace", "", []string{"personal_team"}); err != nil || !ok {
			t.Fatalf("EnsureUser(grace): ok=%v err=%v", ok, err)
		}
		req, err := f.env.g.Access.RequestAccess("grace", "model:managed/rt-model", "testing")
		if err != nil {
			t.Fatalf("RequestAccess(grace): %v", err)
		}
		if _, err := f.env.g.Access.DecideWithAudit(ctx, req.ID, true, "alice", "approved", func(r access.Request, name string) access.AuditEvent {
			return access.AuditEvent{
				RequestID:  "req-grant-grace",
				Actor:      "alice",
				AuthMethod: "session",
				Action:     "access_request.approve",
				TargetKind: "person",
				TargetID:   r.User,
				TargetName: name,
			}
		}); err != nil {
			t.Fatalf("DecideWithAudit(grace): %v", err)
		}
		graceKey, _, err := f.env.g.Access.CreateKey("grace", "rt-grace-key")
		if err != nil {
			t.Fatalf("CreateKey(grace): %v", err)
		}
		f.apiKey = graceKey
		limitsRequest(t, f.env, "PUT", limitsMember+"grace", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`, 200)
		if resp := f.sendStream(t, "/v1/chat/completions", chatBody); resp.StatusCode != http.StatusOK {
			t.Fatalf("warmup got %d", resp.StatusCode)
		}
		f.env.g.Bus.Wait()
		if err := f.env.g.Access.FlushKeyUse(context.Background()); err != nil {
			t.Fatalf("warmup FlushKeyUse: %v", err)
		}
		f.hits.Store(0)
		f.snap.Store(nil)
		f.counter.Reset()

		resp := f.sendStream(t, "/v1/chat/completions", chatBody)
		f.env.g.Bus.Wait()
		after := f.counter.Snapshot()
		before := f.snap.Load()
		if resp.StatusCode != http.StatusOK || f.hits.Load() != 1 || before == nil {
			t.Fatalf("status=%d hits=%d before=%v", resp.StatusCode, f.hits.Load(), before)
		}
		t.Logf("chat_personal_grant before=%+v after=%+v", *before, after)
		// groups=3 is 1 shared-pool batch + 2 UNION ALL branches inside the 2 BaseEntitled reads (0 extra round trips).
		assertBounds(t, "before-provider", *before, 3, 3, 3, 3, 3, 4, 4, 29, 41, 1)
		assertBounds(t, "after-reply", after, 3, 3, 3, 3, 3, 4, 4, 29, 79, 2)
		assertTxBounds(t, "before-provider", *before, 2, 1)
		assertTxBounds(t, "after-reply", after, 4, 2)
		assertSettleDelta(t, "chat_personal_grant", *before, after, 0, 2)
	})

	t.Run("slot_conflict_rolls_back_reservation_atomically", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		limitsRequest(t, f.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`, 200)
		limitsRequest(t, f.env, "PUT", "/admin/api/slots", "alice", "", `{"name":"tollarch/rt-slot","primary_model":"rt-model","revision":0}`, 200)
		limitsRequest(t, f.env, "DELETE", "/admin/api/slots", "alice", "", `{"name":"tollarch/rt-slot","revision":1}`, 200)

		p, err := f.env.g.Access.PrincipalFor("eve")
		if err != nil {
			t.Fatal(err)
		}
		c := reserveCandidate(f.env, "USD")
		c.slotRevision = 1
		q := &modelRequest{g: f.env.g, api: chatAPI, asked: "tollarch/rt-slot", body: sizedBody(nil)}
		call := &Call{RequestID: "req-slot-rb", Principal: p, Capability: "model:" + c.id, slotRevision: 1, Started: f.env.g.router().nowTime()}
		dest := f.env.g.describeDestination(c.m.Upstream.URL, c.upstream)
		intent := &meter.AttemptIntent{
			RequestID:      call.RequestID,
			UserID:         p.User,
			Capability:     call.Capability,
			RequestedModel: "tollarch/rt-slot",
			SlotRevision:   1,
			CreatedAt:      call.Started,
		}
		err = f.env.g.reserveModelAttemptWithIntent(context.Background(), q, c, call, f.env.g.ratesForRequest(q, c, dest.CatalogID), dest, true, intent)
		var fie *foldedIntentError
		if !errors.As(err, &fie) || !errors.Is(fie.err, access.ErrSlotConflict) {
			t.Fatalf("reserveModelAttemptWithIntent err = %v, want foldedIntentError wrapping ErrSlotConflict", err)
		}
		if !fie.held {
			t.Fatalf("expected reservation hold to have been placed before slot conflict rollback")
		}
		if call.quotaHeld || call.ledgerIntentID != "" {
			t.Fatalf("expected call untouched on rollback: held=%v intentID=%q", call.quotaHeld, call.ledgerIntentID)
		}
		rec := httptest.NewRecorder()
		if !f.env.g.rejectSlotConflict(context.Background(), call, fie.err, rec, writeErr) || rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "changed before Tollarch sent") {
			t.Fatalf("rejectSlotConflict code=%d body=%s, want 503 binding-changed", rec.Code, rec.Body.String())
		}
		var holds, pending int
		if err := f.env.g.Access.SQLiteStore().DB().QueryRow(`SELECT (SELECT COUNT(*) FROM quota_reservations WHERE request_id='req-slot-rb'), (SELECT COUNT(*) FROM ledger_events WHERE request_id='req-slot-rb' AND status='pending')`).Scan(&holds, &pending); err != nil {
			t.Fatal(err)
		}
		if holds != 0 || pending != 0 {
			t.Fatalf("expected atomic rollback (holds=0, pending=0), got holds=%d pending=%d", holds, pending)
		}
	})

	t.Run("quota_policy_batch_delegation_and_invalidation", func(t *testing.T) {
		f := newRoundTripFixture(t, chatAPI)
		ctx := context.Background()
		limitsRequest(t, f.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`, 200)
		limitsRequest(t, f.env, "PUT", limitsMember+"eve", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)
		if err := f.env.g.quotaRepo().WithQuotaTx(ctx, func(tx access.QuotaTx) error {
			_, err := tx.WriteSetting(ctx, 0, true, access.AuditEvent{
				RequestID:  "req-seed-exempt",
				Actor:      "alice",
				AuthMethod: "session",
				Action:     "limits.update",
				TargetKind: quotaModel,
				TargetID:   "managed/other-model",
			})
			return err
		}); err != nil {
			t.Fatalf("seed model exemption: %v", err)
		}

		p := &access.Principal{User: "eve", Groups: []string{"eng", "platform"}}
		f.counter.Reset()
		if err := f.env.g.withQuotaPolicy(ctx, p, func(tx access.QuotaTx, policy quotaPolicy) error {
			if got := f.counter.Snapshot().TableSelects["quota_settings"]; got != 1 {
				return fmt.Errorf("withQuotaPolicy quota_settings selects=%d, want 1", got)
			}
			if len(policy.limits) != 1 || policy.limits[0].Amount != 50000000 {
				return fmt.Errorf("unexpected prefetched policy limits: %+v", policy.limits)
			}
			// Un-prefetched key must delegate to the underlying tx instead of returning missing.
			exempt, rev, err := readModelQuotaExemption(ctx, tx, "managed/other-model")
			if err != nil || rev != 1 || !exempt {
				return fmt.Errorf("un-prefetched readModelQuotaExemption=(%v, %d, %v), want (true, 1, nil)", exempt, rev, err)
			}
			if got := f.counter.Snapshot().TableSelects["quota_settings"]; got != 2 {
				return fmt.Errorf("after un-prefetched read quota_settings selects=%d, want 2", got)
			}
			// WriteSetting must invalidate the prefetch cache within the same writable tx.
			ev := access.AuditEvent{
				RequestID:  "req-update-eve",
				Actor:      "alice",
				AuthMethod: "session",
				Action:     "limits.update",
				TargetKind: quotaMember,
				TargetID:   "eve",
			}
			if _, err := tx.WriteSetting(ctx, 1, []storedLimit{{Limit: quota.Limit{Period: quota.Monthly, Currency: "USD", Amount: 250000000}}}, ev); err != nil {
				return fmt.Errorf("WriteSetting member:eve: %w", err)
			}
			doc, rev2, err := f.env.g.readLimitsDoc(ctx, tx, quotaMember, "eve")
			if err != nil || rev2 != 2 || len(doc.limits) != 1 || doc.limits[0].Amount != 250000000 {
				return fmt.Errorf("post-write readLimitsDoc=(%+v, %d, %v), want amount=250000000 rev=2", doc, rev2, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
