package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func seedReadOnlyFixture(t *testing.T, svc *Service) (plainKey string, keyMeta StoredKey) {
	t.Helper()
	ctx := context.Background()

	ok, err := svc.EnsureUser("erin", "Erin", "erin@example.invalid", []string{"eng"})
	if err != nil || !ok {
		t.Fatalf("EnsureUser(erin) = (%v, %v), want (true, nil)", ok, err)
	}
	plainKey, keyMeta, err = svc.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	erinCap := int64(250_000)
	if _, _, err := svc.CreateScopedKey(ctx, "erin", "budget-eur", ScopedKeyOptions{
		SubBudgetMicros:   &erinCap,
		SubBudgetCurrency: "EUR",
	}); err != nil {
		t.Fatalf("CreateScopedKey(erin): %v", err)
	}
	if err := svc.CheckPin(ctx, "mcp:demo/search", "hash-v1", "v1", time.Now(), time.Now()); err != nil {
		t.Fatalf("initial CheckPin: %v", err)
	}
	if err := svc.CheckPin(ctx, "mcp:demo/search", "hash-v2", "v2", time.Now(), time.Now()); err != nil {
		t.Fatalf("drifted CheckPin: %v", err)
	}
	if _, err := svc.SetModelGroups("model:managed/gpt-test", 0, []string{"eng"}); err != nil {
		t.Fatalf("SetModelGroups: %v", err)
	}
	req, err := svc.RequestAccess("bob", "model:managed/extra", "need access")
	if err != nil {
		t.Fatalf("RequestAccess: %v", err)
	}
	if _, err := decide(svc, req.ID, true, "alice", "approved"); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if _, err := svc.RequestAccess("erin", "model:managed/other", "pending request"); err != nil {
		t.Fatalf("RequestAccess(erin): %v", err)
	}

	st := svc.SQLiteStore()
	if err := st.SyncFeatureProbeBlobs(ctx, map[string]json.RawMessage{
		"dep-1": json.RawMessage(`{"streaming":true}`),
	}); err != nil {
		t.Fatalf("SyncFeatureProbeBlobs: %v", err)
	}
	if err := st.WithQuotaTx(ctx, func(qtx QuotaTx) error {
		_, err := qtx.WriteSetting(ctx, 0, map[string]any{"timezone": "UTC"}, AuditEvent{
			Actor:      "alice",
			Action:     "quota.settings.update",
			TargetKind: "gateway",
			TargetID:   "gateway",
		})
		return err
	}); err != nil {
		t.Fatalf("seed quota setting: %v", err)
	}
	if err := svc.UpsertGroupSharedPool(ctx, GroupSharedPool{
		GroupID:               "eng",
		Name:                  "Engineering",
		SharedPoolEnabled:     true,
		SharedPoolDailyMicros: 500_000,
		SharedPoolCurrency:    "USD",
	}); err != nil {
		t.Fatalf("UpsertGroupSharedPool: %v", err)
	}

	now := time.Now().UTC()
	id, err := st.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID:      "req-ro-1",
		UserID:         "bob",
		KeyID:          keyMeta.ID,
		Capability:     "model:managed/gpt-test",
		RequestedModel: "gpt-test",
		SessionKeyHash: "sess-hash-1",
		CreatedAt:      now,
	})
	if err != nil {
		t.Fatalf("InsertAttemptIntent: %v", err)
	}
	cost := int64(250)
	if err := st.SettleAttempt(ctx, AttemptSettlement{
		ID:           id,
		Status:       "succeeded",
		Microdollars: &cost,
		Currency:     "USD",
		PriceSource:  "rate_card",
		AttemptsJSON: `[{"deployment":"dep-1","status":"ok"}]`,
		SettledAt:    now.Add(10 * time.Millisecond),
	}); err != nil {
		t.Fatalf("SettleAttempt: %v", err)
	}
	return plainKey, keyMeta
}

func readOnlyTestConfig() *config.Config {
	return &config.Config{
		Users: map[string]config.User{
			"alice": {Name: "Alice", Groups: []string{"admins"}},
			"bob":   {Name: "Bob", Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:managed/base"}},
		},
	}
}

func runConcurrentReadSuite(t *testing.T, ctx context.Context, svc *Service, plainKey string, keyMeta StoredKey) {
	t.Helper()
	st := svc.SQLiteStore()
	from := time.Now().UTC().Add(-time.Hour)
	to := time.Now().UTC().Add(time.Hour)

	var wg sync.WaitGroup
	errCh := make(chan error, 24)
	run := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				errCh <- fmt.Errorf("%s: %w", name, err)
			}
		}()
	}

	run("lookupStored", func() error {
		k, err := svc.lookupStored(plainKey)
		if err != nil || k.ID != keyMeta.ID || k.User != "bob" {
			return fmt.Errorf("got (%+v, %v), want key %s for bob", k, err, keyMeta.ID)
		}
		return nil
	})
	run("user", func() error {
		u, known, err := svc.user("erin")
		if err != nil || !known || u.Name != "Erin" {
			return fmt.Errorf("got (%+v, %v, %v)", u, known, err)
		}
		return nil
	})
	run("recordedPersonalKey", func() error {
		k, ok := svc.recordedPersonalKey("bob", keyMeta.ID)
		if !ok || k.ID != keyMeta.ID {
			return fmt.Errorf("got (%+v, %v)", k, ok)
		}
		return nil
	})
	run("ListKeys", func() error {
		keys := svc.ListKeys("bob")
		if len(keys) != 1 || keys[0].ID != keyMeta.ID {
			return fmt.Errorf("got %+v", keys)
		}
		return nil
	})
	run("KeyAmountCurrencies", func() error {
		currencies, err := svc.KeyAmountCurrencies(ctx, time.Now().UTC())
		if err != nil || !slices.Contains(currencies, "EUR") {
			return fmt.Errorf("got (%v, %v), want EUR", currencies, err)
		}
		return nil
	})
	run("Drifted", func() error {
		drifted, err := svc.Drifted(ctx)
		if _, ok := drifted["mcp:demo/search"]; !ok || err != nil {
			return fmt.Errorf("missing drifted pin: %+v, %v", drifted, err)
		}
		return nil
	})
	run("ToolPin", func() error {
		if reviewed, pending, err := svc.ToolPin(ctx, "mcp:demo/search"); reviewed != "hash-v1" || pending != "hash-v2" || err != nil {
			return fmt.Errorf("got %q, %q, %v, want a change", reviewed, pending, err)
		}
		return nil
	})
	run("groupGrantApplies", func() error {
		if !svc.groupGrantApplies([]string{"eng"}, "model:managed/gpt-test") {
			return errors.New("expected group grant to apply")
		}
		return nil
	})
	run("modelGrants", func() error {
		grants, err := svc.modelGrants()
		if err != nil || !slices.Contains(grants["model:managed/gpt-test"].Groups, "eng") {
			return fmt.Errorf("got (%+v, %v)", grants, err)
		}
		return nil
	})
	run("ModelGroups", func() error {
		pol := svc.ModelGroups("model:managed/gpt-test")
		if pol.Revision == 0 || !slices.Contains(pol.Groups, "eng") {
			return fmt.Errorf("got %+v", pol)
		}
		return nil
	})
	run("Requests", func() error {
		reqs := svc.Requests("", "")
		if len(reqs) < 2 {
			return fmt.Errorf("got %d requests, want >= 2", len(reqs))
		}
		return nil
	})
	run("Grants", func() error {
		grants := svc.Grants()
		if len(grants["bob"]) != 1 || grants["bob"][0].Capability != "model:managed/extra" {
			return fmt.Errorf("got %+v", grants)
		}
		return nil
	})
	run("personalGrants", func() error {
		caps, err := svc.personalGrants("bob")
		if err != nil || !slices.Contains(caps, "model:managed/extra") {
			return fmt.Errorf("got (%v, %v)", caps, err)
		}
		return nil
	})
	run("disabledState", func() error {
		_, off, err := svc.disabledState("bob")
		if err != nil || off {
			return fmt.Errorf("got (off=%v, err=%v)", off, err)
		}
		return nil
	})
	run("People", func() error {
		people := svc.People()
		if len(people) < 3 {
			return fmt.Errorf("got %d people, want >= 3", len(people))
		}
		return nil
	})
	run("ReadSetting", func() error {
		var doc map[string]any
		rev, err := st.ReadSetting(ctx, "gateway", "gateway", &doc)
		if err != nil || rev != 1 || doc["timezone"] != "UTC" {
			return fmt.Errorf("got (rev=%d, doc=%+v, err=%v)", rev, doc, err)
		}
		return nil
	})
	run("LoadFeatureProbeBlobs", func() error {
		blobs, err := st.LoadFeatureProbeBlobs(ctx)
		if err != nil || string(blobs["dep-1"]) != `{"streaming":true}` {
			return fmt.Errorf("got (%+v, %v)", blobs, err)
		}
		return nil
	})
	run("WithQuotaRead", func() error {
		return svc.QuotaRepo().WithQuotaRead(ctx, func(qtx QuotaTx) error {
			var doc map[string]any
			rev, err := qtx.ReadSetting(ctx, "gateway", "gateway", &doc)
			if err != nil || rev != 1 || doc["timezone"] != "UTC" {
				return fmt.Errorf("ReadSetting got (rev=%d, doc=%+v, err=%v)", rev, doc, err)
			}
			knownGroup, err := qtx.IsKnownGroup(ctx, "eng")
			if err != nil || !knownGroup {
				return fmt.Errorf("IsKnownGroup = (%v, %v)", knownGroup, err)
			}
			memberExists, err := qtx.QuotaMemberExists(ctx, "bob")
			if err != nil || !memberExists {
				return fmt.Errorf("QuotaMemberExists = (%v, %v)", memberExists, err)
			}
			pools, err := qtx.ReadEnabledGroupSharedPools(ctx, []string{"eng"})
			if err != nil || len(pools) != 1 || pools[0].GroupID != "eng" {
				return fmt.Errorf("ReadEnabledGroupSharedPools = (%+v, %v)", pools, err)
			}
			members, err := qtx.ResolveGroupMemberIDs(ctx, "eng", "bob")
			if err != nil || !slices.Contains(members, "bob") || !slices.Contains(members, "erin") {
				return fmt.Errorf("ResolveGroupMemberIDs = (%v, %v)", members, err)
			}
			return nil
		})
	})
	run("VisitAttemptRows", func() error {
		count := 0
		err := st.VisitAttemptRows(ctx, from, to, func(_, reqID string, _ []byte) error {
			if reqID == "req-ro-1" {
				count++
			}
			return nil
		})
		if err != nil || count != 1 {
			return fmt.Errorf("count=%d err=%v", count, err)
		}
		return nil
	})
	run("VisitStatsRows", func() error {
		count := 0
		err := st.VisitStatsRows(ctx, from, to, func(_, reqID, _, _, _, _, _, _ string, _ *int64, _, _ string, _ bool, _ string, _ []byte) error {
			if reqID == "req-ro-1" {
				count++
			}
			return nil
		})
		if err != nil || count != 1 {
			return fmt.Errorf("count=%d err=%v", count, err)
		}
		return nil
	})
	run("VisitSessionRows", func() error {
		count := 0
		err := st.VisitSessionRows(ctx, UsageFilter{UserID: "bob"}, "sess-hash-1", false, func(ev LedgerEvent) error {
			if ev.RequestID == "req-ro-1" {
				count++
			}
			return nil
		})
		if err != nil || count != 1 {
			return fmt.Errorf("count=%d err=%v", count, err)
		}
		return nil
	})

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("read-only access/quota queries blocked behind active write transaction")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// TestReadOnlyAccessAndQuotaPathsDoNotBlockBehindWriteLock 验证文件型 SQLite 持有 st.mu 与 WithQuotaTx 写锁时，所有只读访问/配额路径均不阻塞。
func TestReadOnlyAccessAndQuotaPathsDoNotBlockBehindWriteLock(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	svc := New(readOnlyTestConfig())
	if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	plainKey, keyMeta := seedReadOnlyFixture(t, svc)
	rawStore := svc.activeStore()
	st := svc.SQLiteStore()

	// 同时持有外层 st.mu 与内层 WithQuotaTx 写锁，模拟长写事务。
	writeHeld := make(chan struct{})
	releaseWrite := make(chan struct{})
	var writeErr error
	writeDone := make(chan struct{})
	var releaseOnce sync.Once
	finishWrite := func() error {
		releaseOnce.Do(func() { close(releaseWrite) })
		<-writeDone
		return writeErr
	}
	go func() {
		defer close(writeDone)
		rawStore.mu.Lock()
		defer rawStore.mu.Unlock()
		writeErr = svc.QuotaRepo().WithQuotaTx(ctx, func(qtx QuotaTx) error {
			if _, err := qtx.SQLTx().ExecContext(ctx, `UPDATE quota_settings SET value = '{"timezone":"Asia/Shanghai"}' WHERE kind = 'gateway' AND target = 'gateway'`); err != nil {
				return err
			}
			close(writeHeld)
			<-releaseWrite
			return nil
		})
	}()
	t.Cleanup(func() { _ = finishWrite() })

	select {
	case <-writeHeld:
	case <-writeDone:
		t.Fatalf("write tx exited early: %v", writeErr)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for write lock: %v", ctx.Err())
	}

	writerWaitsBefore := st.db.Stats().WaitCount
	runConcurrentReadSuite(t, ctx, svc, plainKey, keyMeta)

	if delta := st.db.Stats().WaitCount - writerWaitsBefore; delta != 0 {
		t.Fatalf("writer pool WaitCount increased by %d during read-only queries, want 0", delta)
	}

	if err := finishWrite(); err != nil {
		t.Fatalf("write tx commit failed: %v", err)
	}
}

// TestQuotaRepoImplementsWithReadTx 验证 QuotaRepo 实现 quota.readStore 所需的只读事务接口 WithReadTx。
type quotaReadTxStore interface {
	WithReadTx(context.Context, func(*sql.Tx) error) error
}

var (
	_ quotaReadTxStore = (*serviceQuotaCoordinator)(nil)
	_ quotaReadTxStore = (*SQLiteStore)(nil)
)

func TestQuotaRepoImplementsWithReadTx(t *testing.T) {
	svc := New(readOnlyTestConfig())
	if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	repo := svc.QuotaRepo()
	if repo == nil {
		t.Fatal("QuotaRepo() = nil, want non-nil coordinator")
	}
	rs, ok := repo.(quotaReadTxStore)
	if !ok {
		t.Fatalf("QuotaRepo() (%T) does not implement WithReadTx(context.Context, func(*sql.Tx) error) error", repo)
	}
	var one int
	if err := rs.WithReadTx(t.Context(), func(tx *sql.Tx) error {
		return tx.QueryRowContext(t.Context(), `SELECT 1`).Scan(&one)
	}); err != nil || one != 1 {
		t.Fatalf("WithReadTx SELECT 1 = (%d, %v), want (1, nil)", one, err)
	}
}

// TestKeyAmountCurrenciesFailsClosedWhenStoreClosed 验证底层存储关闭后 KeyAmountCurrencies fail-closed 返回错误，不得返回空切片（INV-03）。
func TestKeyAmountCurrenciesFailsClosedWhenStoreClosed(t *testing.T) {
	svc := New(readOnlyTestConfig())
	if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	capMicros := int64(100_000)
	if _, _, err := svc.CreateScopedKey(t.Context(), "bob", "scoped", ScopedKeyOptions{
		SubBudgetMicros:   &capMicros,
		SubBudgetCurrency: "CNY",
	}); err != nil {
		t.Fatalf("CreateScopedKey: %v", err)
	}
	if err := svc.SQLiteStore().Close(); err != nil {
		t.Fatalf("Close SQLiteStore: %v", err)
	}
	currencies, err := svc.KeyAmountCurrencies(t.Context(), time.Now().UTC())
	if err == nil {
		t.Fatalf("KeyAmountCurrencies on closed store = (%v, nil), want error", currencies)
	}
}

// TestWithQuotaReadRejectsMutations 验证 WithQuotaRead 在文件库与内存库上均拒绝一切写方法。
func TestWithQuotaReadRejectsMutations(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "file", path: filepath.Join(t.TempDir(), "tollarch.db")},
		{name: "memory", path: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := New(readOnlyTestConfig())
			if err := svc.UseStore(tc.path); err != nil {
				t.Fatalf("UseStore: %v", err)
			}
			t.Cleanup(func() { _ = svc.Close() })

			ctx := t.Context()
			err := svc.QuotaRepo().WithQuotaRead(ctx, func(qtx QuotaTx) error {
				if _, err := qtx.WriteSetting(ctx, 0, map[string]any{}, AuditEvent{TargetKind: "gateway", TargetID: "gateway"}); !errors.Is(err, errReadOnlyQuotaTx) {
					return fmt.Errorf("WriteSetting err = %v, want errReadOnlyQuotaTx", err)
				}
				if err := qtx.MarkSetting(ctx, "group_from_config", "eng", 1); !errors.Is(err, errReadOnlyQuotaTx) {
					return fmt.Errorf("MarkSetting err = %v, want errReadOnlyQuotaTx", err)
				}
				if _, err := qtx.InsertAuditEvent(ctx, AuditEvent{Actor: "alice", Action: "test"}); !errors.Is(err, errReadOnlyQuotaTx) {
					return fmt.Errorf("InsertAuditEvent err = %v, want errReadOnlyQuotaTx", err)
				}
				if err := qtx.SetPendingQuotaExemption(ctx, "att-1", true); !errors.Is(err, errReadOnlyQuotaTx) {
					return fmt.Errorf("SetPendingQuotaExemption err = %v, want errReadOnlyQuotaTx", err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}
