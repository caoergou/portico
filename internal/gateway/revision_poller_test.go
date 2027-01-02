package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

// replicaPair opens two gateways backed by the same SQLite or PostgreSQL database,
// each holding its own independent in-memory guardrails, visibility, routing,
// fixed-model-name, and session-pause caches.
func replicaStores(t *testing.T, run func(t *testing.T, admin, replica *env)) {
	t.Helper()
	openReplica := func(t *testing.T, base *env, dsn string, separatePool bool) *env {
		t.Helper()
		cfgCopy := *base.g.Cfg
		var acc *access.Service
		var ledger *meter.Ledger
		if separatePool {
			acc = access.New(&cfgCopy)
			if err := acc.UseStore(dsn); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = acc.Close() })
			ledger = meter.New()
			if err := ledger.AttachStore(acc.Store()); err != nil {
				t.Fatal(err)
			}
		} else {
			acc = base.g.Access
			ledger = base.g.Ledger
		}
		g2 := NewWithRuntime(&cfgCopy, acc, base.g.Plugins(), ledger, catalog.New(), testKeyring(t), configSessionSecret(&cfgCopy))
		g2.Auth = base.g.Auth
		t.Cleanup(func() { g2.Bus.Wait() })
		srv2 := httptest.NewServer(g2.Handler())
		t.Cleanup(srv2.Close)
		return &env{t: t, srv: srv2, g: g2, up: base.up}
	}

	t.Run("SQLite", func(t *testing.T) {
		dsn := filepath.Join(t.TempDir(), "tollarch.db")
		admin := setup(t)
		statsSession(t, admin)
		if err := admin.g.Access.UseStore(dsn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.g.Bus.Wait(); _ = admin.g.Access.Close() })
		if err := admin.g.Ledger.AttachStore(admin.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		replica := openReplica(t, admin, dsn, false)
		run(t, admin, replica)
	})

	t.Run("PostgreSQL", func(t *testing.T) {
		dsn := postgresTestDSN(t)
		admin := setup(t)
		statsSession(t, admin)
		if err := admin.g.Access.UseStore(dsn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { admin.g.Bus.Wait(); _ = admin.g.Access.Close() })
		if err := admin.g.Ledger.AttachStore(admin.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		replica := openReplica(t, admin, dsn, true)
		run(t, admin, replica)
	})
}

func slotOnReplica(g *Gateway, name string) (modelSlot, bool) {
	rows := g.slots.rows.Load()
	if rows == nil {
		return modelSlot{}, false
	}
	for _, s := range *rows {
		if s.Name == name {
			return s, true
		}
	}
	return modelSlot{}, false
}

func waitReplica(t *testing.T, pollInterval time.Duration, desc string, cond func() bool) {
	t.Helper()
	// Verify propagation promptly (two poll intervals under normal scheduling,
	// with a bounded ceiling so race-detector scheduling jitter never flakes).
	deadline := time.Now().Add(max(2*pollInterval+250*time.Millisecond, 500*time.Millisecond))
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(pollInterval / 4)
	}
	t.Fatalf("replica did not observe %s within poll window", desc)
}

func TestReplicaPollerAppliesLowerRevisionMutations(t *testing.T) {
	replicaStores(t, func(t *testing.T, admin, replica *env) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()

		// 1. Advance "everyone" limit to revision 5 so quota_settings MAX(revision) == 5 before starting the poller.
		for rev := 0; rev < 5; rev++ {
			body := fmt.Sprintf(`{"revision":%d,"limits":[{"period":"daily","currency":"USD","amount":%d000000}]}`, rev, 100+rev)
			limitsRequest(t, admin, http.MethodPut, "/admin/api/limits/everyone", "alice", "", body, http.StatusOK)
		}
		const pollInterval = 25 * time.Millisecond
		replica.g.StartRevisionPoller(ctx, pollInterval)

		// Set guardrails to revision 1 with STRIPE_KEY turned off.
		putGuardrails(t, admin, "alice", `{"action":"block","off_kinds":["STRIPE_KEY"]}`, http.StatusOK)
		waitReplica(t, pollInterval, "guardrail rev 1 (STRIPE_KEY off)", func() bool {
			pol, rev := replica.g.GuardrailPolicy()
			return rev == 1 && slices.Contains(pol.OffKinds, "STRIPE_KEY")
		})

		stripePrompt := fmt.Sprintf(`{"model":"mock/echo","max_tokens":10,"messages":[{"role":"user","content":"key %s"}]}`, kindOff)
		if w := limitsResponse(replica, http.MethodPost, "/v1/chat/completions", "", "kb", stripePrompt); w.Code != http.StatusOK {
			t.Fatalf("expected replica to allow STRIPE_KEY while off, got %d: %s", w.Code, w.Body.String())
		}

		// Turn STRIPE_KEY on: guardrails moves to revision 2 (< 5 in quota_settings!).
		putGuardrails(t, admin, "alice", `{"action":"block","off_kinds":[]}`, http.StatusOK)
		waitReplica(t, pollInterval, "guardrail rev 2 (STRIPE_KEY on while limit is at rev 5)", func() bool {
			pol, rev := replica.g.GuardrailPolicy()
			return rev == 2 && !slices.Contains(pol.OffKinds, "STRIPE_KEY")
		})
		if w := limitsResponse(replica, http.MethodPost, "/v1/chat/completions", "", "kb", stripePrompt); w.Code != http.StatusBadRequest {
			t.Fatalf("expected replica to block STRIPE_KEY after reload, got %d: %s", w.Code, w.Body.String())
		}

		// 2. Member visibility create/toggle (revisions 1 -> 2 -> 3, all < 5).
		limitsRequest(t, admin, http.MethodPut, "/admin/api/settings/member-visibility", "alice", "", `{"revision":0,"show_providers":false}`, http.StatusOK)
		waitReplica(t, pollInterval, "member visibility hidden (rev 1 < 5)", func() bool {
			return !replica.g.showProviders()
		})
		limitsRequest(t, admin, http.MethodPut, "/admin/api/settings/member-visibility", "alice", "", `{"revision":1,"show_providers":true}`, http.StatusOK)
		waitReplica(t, pollInterval, "member visibility shown (rev 2 < 5)", func() bool {
			return replica.g.showProviders()
		})

		// 3. Limits create, change, and delete/clear on a lower-revision row (revisions 1 -> 2 -> 3 < 5).
		wmBefore, err := replica.g.configRepo().ConfigRevisionWatermark(ctx)
		if err != nil {
			t.Fatal(err)
		}
		limitsRequest(t, admin, http.MethodPut, "/admin/api/limits/members/bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000}]}`, http.StatusOK)
		wmCreate, err := replica.g.configRepo().ConfigRevisionWatermark(ctx)
		if err != nil || wmCreate == wmBefore {
			t.Fatalf("limit create at rev 1 (< 5) did not advance watermark: before=%+v after=%+v err=%v", wmBefore, wmCreate, err)
		}
		limitsRequest(t, admin, http.MethodPut, "/admin/api/limits/members/bob", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":2000000}]}`, http.StatusOK)
		wmUpdate, err := replica.g.configRepo().ConfigRevisionWatermark(ctx)
		if err != nil || wmUpdate == wmCreate {
			t.Fatalf("limit change at rev 2 (< 5) did not advance watermark: before=%+v after=%+v err=%v", wmCreate, wmUpdate, err)
		}
		limitsRequest(t, admin, http.MethodPut, "/admin/api/limits/members/bob", "alice", "", `{"revision":2,"limits":[]}`, http.StatusOK)
		wmDelete, err := replica.g.configRepo().ConfigRevisionWatermark(ctx)
		if err != nil || wmDelete == wmUpdate {
			t.Fatalf("limit deletion at rev 3 (< 5) did not advance watermark: before=%+v after=%+v err=%v", wmUpdate, wmDelete, err)
		}

		// 4. Providers (channels / deployments / model_group_policies): create, change, and delete at lower revision than another provider.
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `{"id":"1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
		}))
		defer up.Close()
		inRate, outRate := int64(1000), int64(2000)
		makeCh := func(id, pub string, enabled bool, rev uint64) Channel {
			return Channel{
				ID: id, Name: id, PublicModel: pub, UpstreamModel: "m", Protocol: "openai-chat",
				BaseURL: up.URL, Enabled: enabled, Revision: rev,
				RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate},
			}
		}
		high, err := admin.g.saveChannel(makeCh("prov-high", "high-m", true, 0), true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := admin.g.saveChannel(makeCh("prov-alt", "alt-m", true, 0), true); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 4; i++ {
			high.UpstreamModel = fmt.Sprintf("m-%d", i)
			if high, err = admin.g.saveChannel(high, false); err != nil {
				t.Fatal(err)
			}
		}
		// high is now at revision 5. Create low at revision 1 (< 5).
		low, err := admin.g.saveChannel(makeCh("prov-low", "low-m", true, 0), true)
		if err != nil {
			t.Fatal(err)
		}
		waitReplica(t, pollInterval, "provider create at rev 1 (< 5)", func() bool {
			return slices.ContainsFunc(replica.g.channels.snapshot(), func(c Channel) bool { return c.ID == "prov-low" && c.Enabled })
		})
		// Change low (disable it at revision 2 < 5).
		low.Enabled = false
		if low, err = admin.g.saveChannel(low, false); err != nil {
			t.Fatal(err)
		}
		waitReplica(t, pollInterval, "provider update at rev 2 (< 5)", func() bool {
			return slices.ContainsFunc(replica.g.channels.snapshot(), func(c Channel) bool { return c.ID == "prov-low" && !c.Enabled })
		})
		// Delete/archive low while high stays at revision 5.
		limitsRequest(t, admin, http.MethodPost, "/admin/api/channels/archive", "alice", "", fmt.Sprintf(`{"routes":[{"id":"prov-low","revision":%d}]}`, low.Revision), http.StatusOK)
		waitReplica(t, pollInterval, "provider deletion while higher-rev provider remains", func() bool {
			return !slices.ContainsFunc(replica.g.channels.snapshot(), func(c Channel) bool { return c.ID == "prov-low" })
		})

		// 5. Fixed model names (model_slots): create, change, and delete at lower revision than another slot.
		limitsRequest(t, admin, http.MethodPut, "/admin/api/slots", "alice", "", `{"name":"tollarch/high","primary_model":"high-m","revision":0}`, http.StatusOK)
		// Omitting the fallback list preserves it. Clear it explicitly so
		// each write changes the binding and advances the revision.
		for rev := 1; rev < 5; rev++ {
			fallback := `["alt-m"]`
			want := []string{"alt-m"}
			if rev%2 == 0 {
				fallback, want = `[]`, nil
			}
			body := fmt.Sprintf(`{"name":"tollarch/high","primary_model":"high-m","fallback_models":%s,"revision":%d}`, fallback, rev)
			limitsRequest(t, admin, http.MethodPut, "/admin/api/slots", "alice", "", body, http.StatusOK)
			waitReplica(t, pollInterval, fmt.Sprintf("high slot rev %d", rev+1), func() bool {
				s, ok := slotOnReplica(replica.g, "tollarch/high")
				return ok && s.Revision == int64(rev+1) && slices.Equal(s.FallbackModels, want)
			})
		}
		// tollarch/high is at revision 5. Create tollarch/low at revision 1 (< 5).
		limitsRequest(t, admin, http.MethodPut, "/admin/api/slots", "alice", "", `{"name":"tollarch/low","primary_model":"high-m","revision":0}`, http.StatusOK)
		waitReplica(t, pollInterval, "slot create at rev 1 (< 5)", func() bool {
			_, ok := slotOnReplica(replica.g, "tollarch/low")
			return ok
		})
		// Change tollarch/low (revision 2 < 5).
		limitsRequest(t, admin, http.MethodPut, "/admin/api/slots", "alice", "", `{"name":"tollarch/low","primary_model":"alt-m","revision":1}`, http.StatusOK)
		waitReplica(t, pollInterval, "slot update at rev 2 (< 5)", func() bool {
			s, ok := slotOnReplica(replica.g, "tollarch/low")
			return ok && s.PrimaryModel == "alt-m"
		})
		// Delete tollarch/low (tombstone revision 3 < 5).
		limitsRequest(t, admin, http.MethodDelete, "/admin/api/slots", "alice", "", `{"name":"tollarch/low","revision":2}`, http.StatusOK)
		waitReplica(t, pollInterval, "slot delete at rev 3 (< 5)", func() bool {
			_, ok := slotOnReplica(replica.g, "tollarch/low")
			return !ok
		})

		// 6. Session pauses: pause -> resume -> re-pause (COUNT(*) stays 1 on resume & re-pause).
		sum := sha256.Sum256([]byte("session-replica-542"))
		hash := hex.EncodeToString(sum[:])
		if _, err := admin.g.Access.SQLiteStore().InsertAttemptIntent(ctx, access.AttemptIntent{
			RequestID: "req-seed-542", UserID: "bob", Capability: "model:mock/echo",
			SessionKeyHash: hash, SessionSource: "header",
		}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC().Truncate(time.Second)
		ev := access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-pause-1"}
		if _, err := admin.g.configRepo().ChangeSessionPause(ctx, hash, "", 0, now.Add(time.Hour), now, ev); err != nil {
			t.Fatal(err)
		}
		activePause := func() bool {
			replica.g.pauses.mu.Lock()
			defer replica.g.pauses.mu.Unlock()
			row, ok := replica.g.pauses.current[hash]
			return ok && !row.PausedUntil.IsZero()
		}
		waitReplica(t, pollInterval, "session pause rev 1", activePause)
		if _, err := admin.g.configRepo().ChangeSessionPause(ctx, hash, "", 1, time.Time{}, now, ev); err != nil {
			t.Fatal(err)
		}
		waitReplica(t, pollInterval, "session resume rev 2", func() bool { return !activePause() })
		if _, err := admin.g.configRepo().ChangeSessionPause(ctx, hash, "", 2, now.Add(time.Hour), now, ev); err != nil {
			t.Fatal(err)
		}
		waitReplica(t, pollInterval, "session re-pause rev 3", activePause)
	})
}

func TestReplicaPollerIdleNoReloadAndUpgradesPreviousDatabase(t *testing.T) {
	replicaStores(t, func(t *testing.T, admin, replica *env) {
		ctx := t.Context()

		// Prepare a database state matching a pre-upgrade installation:
		// a limit at revision 5, guardrails at revision 1 (STRIPE_KEY off), and no _watermark row.
		for rev := 0; rev < 5; rev++ {
			body := fmt.Sprintf(`{"revision":%d,"limits":[{"period":"daily","currency":"USD","amount":%d000000}]}`, rev, 50+rev)
			limitsRequest(t, admin, http.MethodPut, "/admin/api/limits/everyone", "alice", "", body, http.StatusOK)
		}
		putGuardrails(t, admin, "alice", `{"action":"block","off_kinds":["STRIPE_KEY"]}`, http.StatusOK)

		if _, err := admin.g.Access.SQLiteStore().DB().Exec(`DELETE FROM quota_settings WHERE kind = '_watermark'`); err != nil {
			t.Fatal(err)
		}

		// Initial sync on the pre-upgrade database loads state cleanly.
		wm, changed, err := replica.g.RefreshIfChanged(ctx, nil)
		if err != nil || !changed {
			t.Fatalf("initial RefreshIfChanged on pre-upgrade DB: changed=%v err=%v", changed, err)
		}
		if pol, rev := replica.g.GuardrailPolicy(); rev != 1 || !slices.Contains(pol.OffKinds, "STRIPE_KEY") {
			t.Fatalf("expected guardrail rev 1 after initial sync, got rev=%d off=%v", rev, pol.OffKinds)
		}

		// Plant an in-memory sentinel on replica.g.slots; idle polls must NOT reload or overwrite it.
		sentinel := []modelSlot{{Name: "tollarch/idle-sentinel", PrimaryModel: "mock/echo", Revision: 99}}
		replica.g.slots.mu.Lock()
		replica.g.slots.rows.Store(&sentinel)
		replica.g.slots.mu.Unlock()

		for i := 0; i < 5; i++ {
			next, didChange, err := replica.g.RefreshIfChanged(ctx, &wm)
			if err != nil || didChange || next != wm {
				t.Fatalf("idle poll %d unexpectedly reloaded: changed=%v next=%+v wm=%+v err=%v", i, didChange, next, wm, err)
			}
		}
		if _, ok := slotOnReplica(replica.g, "tollarch/idle-sentinel"); !ok {
			t.Fatal("idle RefreshIfChanged overwrote in-memory state when nothing changed")
		}

		// First write on the pre-upgrade database (guardrails rev 1 -> 2, lower than limit rev 5!)
		// initializes the monotonic watermark and reloads the replica.
		putGuardrails(t, admin, "alice", `{"action":"block","off_kinds":[]}`, http.StatusOK)
		next, didChange, err := replica.g.RefreshIfChanged(ctx, &wm)
		if err != nil || !didChange {
			t.Fatalf("expected reload after lower-revision guardrail write on upgraded DB: changed=%v next=%+v wm=%+v err=%v", didChange, next, wm, err)
		}
		wm = next
		if pol, rev := replica.g.GuardrailPolicy(); rev != 2 || slices.Contains(pol.OffKinds, "STRIPE_KEY") {
			t.Fatalf("replica missed guardrail rev 2 on upgraded DB: rev=%d off=%v", rev, pol.OffKinds)
		}

		// Subsequent idle polls after upgrade also do zero reloads.
		if next2, didChange2, err := replica.g.RefreshIfChanged(ctx, &wm); err != nil || didChange2 || next2 != wm {
			t.Fatalf("post-upgrade idle poll reloaded: changed=%v next=%+v wm=%+v err=%v", didChange2, next2, wm, err)
		}
		if strings.TrimSpace(kindOff) == "" {
			t.Fatal("missing stripe fixture")
		}
	})
}
