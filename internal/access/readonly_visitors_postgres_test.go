package access

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestInteractiveVisitorsDoNotBlockBehindSlowExport 验证文件型 SQLite 上慢导出占用 exportDB 时，交互式统计/尝试/会话遍历不阻塞。
func TestInteractiveVisitorsDoNotBlockBehindSlowExport(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	st, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	now := time.Now().UTC()
	for i := range 2 {
		id, err := st.InsertAttemptIntent(ctx, AttemptIntent{
			RequestID:      fmt.Sprintf("req-vis-%d", i),
			UserID:         "bob",
			Capability:     "model:managed/gpt-test",
			RequestedModel: "gpt-test",
			SessionKeyHash: "sess-interactive",
			CreatedAt:      now.Add(time.Duration(i) * time.Second),
		})
		if err != nil {
			t.Fatalf("InsertAttemptIntent(%d): %v", i, err)
		}
		micro := int64(100 + i)
		if err := st.SettleAttempt(ctx, AttemptSettlement{
			ID:           id,
			Status:       "succeeded",
			Microdollars: &micro,
			Currency:     "USD",
			PriceSource:  "rate_card",
			AttemptsJSON: `[{"deployment":"dep-1","status":"ok"}]`,
			SettledAt:    now.Add(time.Duration(i+1) * time.Second),
		}); err != nil {
			t.Fatalf("SettleAttempt(%d): %v", i, err)
		}
	}

	// 启动慢导出占满单连接 exportDB，并同时占用单写连接 db。
	exportEntered := make(chan struct{})
	releaseExport := make(chan struct{})
	var exportErr error
	exportDone := make(chan struct{})
	var exportOnce sync.Once
	finishExport := func() error {
		exportOnce.Do(func() { close(releaseExport) })
		<-exportDone
		return exportErr
	}
	go func() {
		defer close(exportDone)
		paused := false
		exportErr = st.VisitExportRows(ctx, UsageFilter{}, func(LedgerEvent) error {
			if !paused {
				paused = true
				close(exportEntered)
				<-releaseExport
			}
			return nil
		})
	}()

	writeEntered := make(chan struct{})
	releaseWrite := make(chan struct{})
	var writeErr error
	writeDone := make(chan struct{})
	var writeOnce sync.Once
	finishWrite := func() error {
		writeOnce.Do(func() { close(releaseWrite) })
		<-writeDone
		return writeErr
	}
	go func() {
		defer close(writeDone)
		writeErr = st.WithTx(ctx, func(tx *sql.Tx) error {
			close(writeEntered)
			<-releaseWrite
			return nil
		})
	}()

	t.Cleanup(func() {
		_ = finishExport()
		_ = finishWrite()
	})

	select {
	case <-exportEntered:
	case <-exportDone:
		t.Fatalf("export exited early: %v", exportErr)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for export to start: %v", ctx.Err())
	}
	select {
	case <-writeEntered:
	case <-writeDone:
		t.Fatalf("write tx exited early: %v", writeErr)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for write tx to start: %v", ctx.Err())
	}

	if got := st.exportDB.Stats().InUse; got != 1 {
		t.Fatalf("exportDB InUse = %d, want 1", got)
	}
	exportWaitsBefore := st.exportDB.Stats().WaitCount
	writerWaitsBefore := st.db.Stats().WaitCount

	from := now.Add(-time.Minute)
	to := now.Add(time.Minute)
	var wg sync.WaitGroup
	errCh := make(chan error, 4)

	wg.Add(4)
	go func() {
		defer wg.Done()
		if _, _, err := st.RecentRouteHealth(ctx, now); err != nil {
			errCh <- fmt.Errorf("RecentRouteHealth: %w", err)
		}
	}()
	go func() {
		defer wg.Done()
		count := 0
		if err := st.VisitStatsRows(ctx, from, to, func(_, _, _, _, _, _, _, _ string, _ *int64, _, _ string, _ bool, _ string, _ []byte) error {
			count++
			return nil
		}); err != nil {
			errCh <- fmt.Errorf("VisitStatsRows: %w", err)
			return
		}
		if count != 2 {
			errCh <- fmt.Errorf("VisitStatsRows count = %d, want 2", count)
		}
	}()
	go func() {
		defer wg.Done()
		count := 0
		if err := st.VisitAttemptRows(ctx, from, to, func(_, _ string, _ []byte) error {
			count++
			return nil
		}); err != nil {
			errCh <- fmt.Errorf("VisitAttemptRows: %w", err)
			return
		}
		if count != 2 {
			errCh <- fmt.Errorf("VisitAttemptRows count = %d, want 2", count)
		}
	}()
	go func() {
		defer wg.Done()
		count := 0
		if err := st.VisitSessionRows(ctx, UsageFilter{UserID: "bob"}, "sess-interactive", false, func(LedgerEvent) error {
			count++
			return nil
		}); err != nil {
			errCh <- fmt.Errorf("VisitSessionRows: %w", err)
			return
		}
		if count != 2 {
			errCh <- fmt.Errorf("VisitSessionRows count = %d, want 2", count)
		}
	}()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("interactive RecentRouteHealth/VisitStatsRows/VisitAttemptRows/VisitSessionRows blocked behind slow export or write tx")
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	if delta := st.exportDB.Stats().WaitCount - exportWaitsBefore; delta != 0 {
		t.Fatalf("exportDB WaitCount increased by %d during interactive reads, want 0", delta)
	}
	if delta := st.db.Stats().WaitCount - writerWaitsBefore; delta != 0 {
		t.Fatalf("writer db WaitCount increased by %d during interactive reads, want 0", delta)
	}

	if err := finishExport(); err != nil {
		t.Fatalf("VisitExportRows: %v", err)
	}
	if err := finishWrite(); err != nil {
		t.Fatalf("write tx: %v", err)
	}
}

// TestReadOnlyPathsFailClosedOnStorageFailure 验证存储不可读或已关闭时，只读路径保持 fail-closed / unknown（INV-03）。
func TestReadOnlyPathsFailClosedOnStorageFailure(t *testing.T) {
	ctx := t.Context()
	svc := New(readOnlyTestConfig())
	if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	plainKey, _ := seedReadOnlyFixture(t, svc)
	st := svc.SQLiteStore()

	// 1. 表损坏/缺失时 ReadSetting、LoadFeatureProbeBlobs、WithQuotaRead 必须返回错误，不得返回空值或 0 版本。
	if _, err := st.DB().ExecContext(ctx, `ALTER TABLE quota_settings RENAME TO quota_settings_away`); err != nil {
		t.Fatalf("rename quota_settings: %v", err)
	}
	var doc map[string]any
	if _, err := st.ReadSetting(ctx, "gateway", "gateway", &doc); err == nil {
		t.Fatal("ReadSetting on missing table returned nil error, want failure")
	}
	if err := svc.QuotaRepo().WithQuotaRead(ctx, func(qtx QuotaTx) error {
		_, err := qtx.ReadSetting(ctx, "gateway", "gateway", &doc)
		return err
	}); err == nil {
		t.Fatal("WithQuotaRead.ReadSetting on missing table returned nil error, want failure")
	}
	if _, err := st.DB().ExecContext(ctx, `ALTER TABLE quota_settings_away RENAME TO quota_settings`); err != nil {
		t.Fatalf("restore quota_settings: %v", err)
	}

	if _, err := st.DB().ExecContext(ctx, `ALTER TABLE channel_feature_probes RENAME TO probes_away`); err != nil {
		t.Fatalf("rename channel_feature_probes: %v", err)
	}
	if _, err := st.LoadFeatureProbeBlobs(ctx); err == nil {
		t.Fatal("LoadFeatureProbeBlobs on missing table returned nil error, want failure")
	}
	if _, err := st.DB().ExecContext(ctx, `ALTER TABLE probes_away RENAME TO channel_feature_probes`); err != nil {
		t.Fatalf("restore channel_feature_probes: %v", err)
	}

	// 2. 存储关闭后，所有只读访问/配额/遍历路径均返回错误或 fail-closed。
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := st.ReadSetting(ctx, "gateway", "gateway", &doc); err == nil {
		t.Fatal("ReadSetting on closed store succeeded")
	}
	if _, err := st.LoadFeatureProbeBlobs(ctx); err == nil {
		t.Fatal("LoadFeatureProbeBlobs on closed store succeeded")
	}
	if err := svc.QuotaRepo().WithQuotaRead(ctx, func(QuotaTx) error { return nil }); err == nil {
		t.Fatal("WithQuotaRead on closed store succeeded")
	}
	if _, err := svc.lookupStored(plainKey); !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("lookupStored on closed store = %v, want ErrStoreUnreadable", err)
	}
	if _, _, err := svc.user("erin"); !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("user on closed store = %v, want ErrStoreUnreadable", err)
	}
	if _, off, err := svc.disabledState("bob"); !off || !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("disabledState on closed store = (off=%v, err=%v), want (true, ErrStoreUnreadable)", off, err)
	}
	if _, err := svc.modelGrants(); err == nil {
		t.Fatal("modelGrants on closed store succeeded")
	}
	if _, err := svc.personalGrants("bob"); err == nil {
		t.Fatal("personalGrants on closed store succeeded")
	}
	for _, p := range svc.People() {
		if !p.GroupsUnknown {
			t.Fatalf("People() on closed store did not mark GroupsUnknown for %s", p.User)
		}
	}
	now := time.Now().UTC()
	if err := st.VisitStatsRows(ctx, now.Add(-time.Hour), now, func(_, _, _, _, _, _, _, _ string, _ *int64, _, _ string, _ bool, _ string, _ []byte) error {
		return nil
	}); err == nil {
		t.Fatal("VisitStatsRows on closed store succeeded")
	}
	if err := st.VisitAttemptRows(ctx, now.Add(-time.Hour), now, func(_, _ string, _ []byte) error { return nil }); err == nil {
		t.Fatal("VisitAttemptRows on closed store succeeded")
	}
	if err := st.VisitSessionRows(ctx, UsageFilter{}, "", false, func(LedgerEvent) error { return nil }); err == nil {
		t.Fatal("VisitSessionRows on closed store succeeded")
	}
}

func postgresAccessTestDSN(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("TOLLARCH_TEST_POSTGRES_URL")
	if admin == "" {
		t.Skip("set TOLLARCH_TEST_POSTGRES_URL to run PostgreSQL integration tests")
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "tollarch_ro_" + hex.EncodeToString(b[:])
	conn, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c, err := sql.Open("pgx", admin); err == nil {
			_, _ = c.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			_ = c.Close()
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// TestPostgresReadOnlyAccessAndQuotaDoNotBlockBehindWriteLock 验证 PostgreSQL 持有全局写咨询锁时，所有只读访问/配额路径均不阻塞。
func TestPostgresReadOnlyAccessAndQuotaDoNotBlockBehindWriteLock(t *testing.T) {
	dsn := postgresAccessTestDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	svc := New(readOnlyTestConfig())
	if err := svc.UseStore(dsn); err != nil {
		t.Fatalf("UseStore(postgres): %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	plainKey, keyMeta := seedReadOnlyFixture(t, svc)

	// 持有 PostgreSQL 全局写咨询锁（WithQuotaTx -> WithTx -> pg_advisory_xact_lock）。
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
		writeErr = svc.QuotaRepo().WithQuotaTx(ctx, func(qtx QuotaTx) error {
			close(writeHeld)
			<-releaseWrite
			return nil
		})
	}()
	t.Cleanup(func() { _ = finishWrite() })

	select {
	case <-writeHeld:
	case <-writeDone:
		t.Fatalf("postgres write tx exited early: %v", writeErr)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for postgres write lock: %v", ctx.Err())
	}

	runConcurrentReadSuite(t, ctx, svc, plainKey, keyMeta)

	if err := finishWrite(); err != nil {
		t.Fatalf("postgres write tx commit failed: %v", err)
	}
}

// TestPostgresPeopleIndependentReadQueriesOnTableFailure ensures a failing
// oidc_group_claims query on PostgreSQL does not abort a shared transaction and
// blank principals, API keys, or capability grants (INV-03).
func TestPostgresPeopleIndependentReadQueriesOnTableFailure(t *testing.T) {
	dsn := postgresAccessTestDSN(t)
	cfg := readOnlyTestConfig()
	cfg.OIDC = &config.OIDC{GroupsClaim: "groups"}

	svc := New(cfg)
	if err := svc.UseStore(dsn); err != nil {
		t.Fatalf("UseStore(postgres): %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	if _, _, err := svc.CreateKey("bob", "bob-key"); err != nil {
		t.Fatalf("CreateKey(bob): %v", err)
	}
	req, err := svc.RequestAccess("bob", "model:managed/extra", "need access")
	if err != nil {
		t.Fatalf("RequestAccess(bob): %v", err)
	}
	if _, err := decide(svc, req.ID, true, "alice", "approved"); err != nil {
		t.Fatalf("Decide(bob): %v", err)
	}
	if ok, err := svc.EnsureUser("erin", "Erin", "erin@example.invalid", []string{"eng"}); err != nil || !ok {
		t.Fatalf("EnsureUser(erin) = (%v, %v), want (true, nil)", ok, err)
	}
	if _, _, err := svc.Offboard(t.Context(), "erin", AuditEvent{
		Actor:      "alice",
		Action:     "member.disable",
		TargetKind: "member",
		TargetID:   "erin",
	}); err != nil {
		t.Fatalf("Offboard(erin): %v", err)
	}

	if _, err := svc.SQLiteStore().DB().Exec(`DROP TABLE oidc_group_claims`); err != nil {
		t.Fatalf("DROP TABLE oidc_group_claims: %v", err)
	}

	people := svc.People()
	byUser := map[string]Person{}
	for _, p := range people {
		byUser[p.User] = p
	}

	bob, ok := byUser["bob"]
	if !ok {
		t.Fatalf("bob missing from People(): %+v", people)
	}
	if !bob.GroupsUnknown {
		t.Fatalf("bob.GroupsUnknown = false, want true when oidc_group_claims is missing")
	}
	if len(bob.Keys) != 1 || len(bob.Grants) != 1 {
		t.Fatalf("bob lost independent rows: keys=%d grants=%d, want 1 and 1", len(bob.Keys), len(bob.Grants))
	}

	erin, ok := byUser["erin"]
	if !ok {
		t.Fatalf("erin missing from People(): %+v", people)
	}
	if erin.Disabled == nil || !erin.GroupsUnknown {
		t.Fatalf("erin unexpected state: disabled=%v groups_unknown=%v", erin.Disabled, erin.GroupsUnknown)
	}
}
