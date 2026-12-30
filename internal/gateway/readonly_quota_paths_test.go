package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

func fileBackedLimitsFixture(t *testing.T) *env {
	t.Helper()
	e := setup(t)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	statsSession(t, e)
	t.Cleanup(func() {
		e.g.Bus.Wait()
		_ = e.g.Access.Close()
	})
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	return e
}

func seedGatewayQuotaReadFixture(t *testing.T, e *env) (keyMeta access.StoredKey, revokedKey string) {
	t.Helper()
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14}}}`, 200)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":500}]}`, 200)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"weekly","currency":"USD","amount":1200}]}`, 200)
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	limitsRequest(t, e, "PUT", "/admin/api/limits/everyone", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":2000}]}`, 200)

	now := e.g.router().nowTime()
	if err := e.g.quotaRepo().WithQuotaTx(context.Background(), func(qtx access.QuotaTx) error {
		return quota.ReserveInTx(context.Background(), qtx, "req-hold-ro", "bob", "USD", 50, now, now,
			quota.Calendar{Location: time.UTC},
			[]quota.Limit{{Period: quota.Daily, Currency: "USD", Amount: 500}},
			map[string]float64{},
		)
	}); err != nil {
		t.Fatalf("seed quota hold: %v", err)
	}

	_, keyMeta, err := e.g.Access.CreateKey("bob", "ro-check")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	revokedKey, revMeta, err := e.g.Access.CreateKey("bob", "ro-revoked")
	if err != nil {
		t.Fatalf("CreateKey(revoked): %v", err)
	}
	if ok, err := e.g.Access.RevokeKey("bob", revMeta.ID); !ok || err != nil {
		t.Fatalf("RevokeKey: ok=%v err=%v", ok, err)
	}
	return keyMeta, revokedKey
}

func assertQuotaDisplayReadsNonBlocking(t *testing.T, ctx context.Context, e *env, keyMeta access.StoredKey, revokedKey string) {
	t.Helper()
	p := &access.Principal{User: "bob", Groups: []string{"eng"}}
	endpoints := []struct {
		name string
		path string
		want string
	}{
		{"settings", limitsSettings, `"timezone": "UTC"`},
		{"group", limitsGroup + "eng", `"amount": 500`},
		{"member", limitsMember + "bob", `"amount": 1200`},
		{"model", limitsModel, `"quota_exempt": true`},
		{"everyone", "/admin/api/limits/everyone", `"amount": 2000`},
		{"holds", limitsMember + "bob/holds", `"request_id": "req-hold-ro"`},
		{"people", "/admin/api/people", `"bob"`},
	}

	var wg sync.WaitGroup
	errCh := make(chan error, len(endpoints)+7)

	var stateMu sync.Mutex
	var names []string
	finished := make(map[string]bool, len(endpoints)+7)
	run := func(name string, fn func() error) {
		stateMu.Lock()
		names = append(names, name)
		stateMu.Unlock()
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				stateMu.Lock()
				finished[name] = true
				stateMu.Unlock()
			}()
			if err := fn(); err != nil {
				errCh <- err
			}
		}()
	}

	for _, ep := range endpoints {
		run("GET "+ep.path+" ("+ep.name+")", func() error {
			w := limitsResponse(e, http.MethodGet, ep.path, "alice", "", "")
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), ep.want) {
				return fmt.Errorf("GET %s (%s): status=%d body=%s", ep.path, ep.name, w.Code, w.Body.String())
			}
			return nil
		})
	}

	run("effectiveQuota", func() error {
		policy, err := e.g.effectiveQuota(ctx, p)
		if err != nil || len(policy.limits) == 0 {
			return fmt.Errorf("effectiveQuota: limits=%+v err=%v", policy.limits, err)
		}
		return nil
	})

	run("RecordedKeyPrincipal", func() error {
		got, err := e.g.Access.RecordedKeyPrincipal("bob", keyMeta.ID, "")
		if err != nil || got == nil || got.KeyID != keyMeta.ID {
			return fmt.Errorf("RecordedKeyPrincipal: principal=%+v err=%v", got, err)
		}
		return nil
	})

	run("PrincipalFor", func() error {
		got, err := e.g.Access.PrincipalFor("bob")
		if err != nil || got == nil || got.User != "bob" {
			return fmt.Errorf("PrincipalFor: principal=%+v err=%v", got, err)
		}
		return nil
	})

	run("GET /portal/api/me/limits", func() error {
		w := limitsResponse(e, http.MethodGet, "/portal/api/me/limits", "bob", "", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"limits"`) {
			return fmt.Errorf("GET /portal/api/me/limits: status=%d body=%s", w.Code, w.Body.String())
		}
		return nil
	})

	run("GET /portal/api/models", func() error {
		w := limitsResponse(e, http.MethodGet, "/portal/api/models", "bob", "", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"models"`) {
			return fmt.Errorf("GET /portal/api/models: status=%d body=%s", w.Code, w.Body.String())
		}
		return nil
	})

	run("limitCurrencies", func() error {
		currencies, err := e.g.limitCurrencies(ctx)
		if err != nil || !slices.Contains(currencies, "USD") {
			return fmt.Errorf("limitCurrencies: currencies=%v err=%v", currencies, err)
		}
		return nil
	})

	run("AuthenticatePersonalRead(revoked)", func() error {
		// 已吊销密钥在 lookupStored 阶段即判定无效，不会进入 recordStoredKeyUse 写路径。
		req := httptest.NewRequest(http.MethodGet, "/portal/api/me/limits", nil)
		req.Header.Set("Authorization", "Bearer "+revokedKey)
		if _, err := e.g.Access.AuthenticatePersonalRead(req); err != access.ErrUnauthenticated {
			return fmt.Errorf("AuthenticatePersonalRead(revoked) err=%v, want ErrUnauthenticated", err)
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
		stateMu.Lock()
		var completed, hung []string
		for _, name := range names {
			if finished[name] {
				completed = append(completed, name)
			} else {
				hung = append(hung, name)
			}
		}
		stateMu.Unlock()
		slices.Sort(completed)
		slices.Sort(hung)
		t.Fatalf("quota display reads or stored-key lookup blocked behind active WithQuotaTx write lock: completed=%v hung=%v", completed, hung)
	}
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

// TestGatewayQuotaDisplayAndKeyLookupDoNotBlockBehindWriteTx 验证文件型 SQLite 上 WithQuotaTx 持写锁期间，管理端配额展示与密钥查找不阻塞（有效密钥仍会在 recordStoredKeyUse 阶段写 last_used_at）。
func TestGatewayQuotaDisplayAndKeyLookupDoNotBlockBehindWriteTx(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	e := fileBackedLimitsFixture(t)
	keyMeta, revokedKey := seedGatewayQuotaReadFixture(t, e)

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
		writeErr = e.g.quotaRepo().WithQuotaTx(ctx, func(qtx access.QuotaTx) error {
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
		t.Fatalf("timed out waiting for WithQuotaTx: %v", ctx.Err())
	}

	assertQuotaDisplayReadsNonBlocking(t, ctx, e, keyMeta, revokedKey)

	if err := finishWrite(); err != nil {
		t.Fatalf("write tx commit failed: %v", err)
	}
}

// TestGatewayQuotaDisplayFailsClosedOnStorageError 验证只读配额查询在存储异常时 fail-closed 返回 503 / errLedgerUnavailable（INV-03）。
func TestGatewayQuotaDisplayFailsClosedOnStorageError(t *testing.T) {
	e := fileBackedLimitsFixture(t)
	_, _ = seedGatewayQuotaReadFixture(t, e)

	st := e.g.Access.SQLiteStore()
	if _, err := st.DB().Exec(`ALTER TABLE quota_settings RENAME TO quota_settings_broken`); err != nil {
		t.Fatalf("rename quota_settings: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.DB().Exec(`ALTER TABLE quota_settings_broken RENAME TO quota_settings`)
	})

	for _, path := range []string{
		limitsSettings,
		limitsGroup + "eng",
		limitsMember + "bob",
		limitsModel,
		"/admin/api/limits/everyone",
	} {
		w := limitsResponse(e, http.MethodGet, path, "alice", "", "")
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s with broken quota_settings = %d (%s), want 503", path, w.Code, w.Body.String())
		}
	}

	if _, err := e.g.effectiveQuota(t.Context(), &access.Principal{User: "bob", Groups: []string{"eng"}}); err == nil {
		t.Fatal("effectiveQuota with broken quota_settings returned nil error, want failure")
	}

	// 验证 holds 查询在表损坏时同样 fail-closed 返回 503。
	if _, err := st.DB().Exec(`ALTER TABLE quota_reservations RENAME TO quota_reservations_broken`); err != nil {
		t.Fatalf("rename quota_reservations: %v", err)
	}
	t.Cleanup(func() {
		_, _ = st.DB().Exec(`ALTER TABLE quota_reservations_broken RENAME TO quota_reservations`)
	})
	w := limitsResponse(e, http.MethodGet, limitsMember+"bob/holds", "alice", "", "")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET holds with broken quota_reservations = %d (%s), want 503", w.Code, w.Body.String())
	}
}

// TestPostgresGatewayQuotaDisplayAndKeyLookupDoNotBlockBehindWriteLock 验证 PostgreSQL 持有全局写咨询锁时，跨副本配额展示与密钥查找不阻塞（有效密钥仍会在 recordStoredKeyUse 阶段写 last_used_at）。
func TestPostgresGatewayQuotaDisplayAndKeyLookupDoNotBlockBehindWriteLock(t *testing.T) {
	dsn := postgresTestDSN(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	a := postgresFixture(t, dsn)
	keyMeta, revokedKey := seedGatewayQuotaReadFixture(t, a)
	b := postgresFixture(t, dsn)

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
		writeErr = a.g.quotaRepo().WithQuotaTx(ctx, func(qtx access.QuotaTx) error {
			close(writeHeld)
			<-releaseWrite
			return nil
		})
	}()
	t.Cleanup(func() { _ = finishWrite() })

	select {
	case <-writeHeld:
	case <-writeDone:
		t.Fatalf("postgres WithQuotaTx exited early: %v", writeErr)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for postgres WithQuotaTx: %v", ctx.Err())
	}

	// 同副本与跨副本均必须无阻塞完成只读配额展示与密钥查找。
	assertQuotaDisplayReadsNonBlocking(t, ctx, a, keyMeta, revokedKey)
	assertQuotaDisplayReadsNonBlocking(t, ctx, b, keyMeta, revokedKey)

	if err := finishWrite(); err != nil {
		t.Fatalf("postgres WithQuotaTx commit failed: %v", err)
	}
}
