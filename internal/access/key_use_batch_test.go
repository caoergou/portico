package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func newKeyUseBatchTestService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")
	svc := New(&config.Config{
		Users: map[string]config.User{
			"alice": {Name: "Alice", Groups: []string{"admins"}},
			"bob":   {Name: "Bob", Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
		},
	})
	if err := svc.UseStore(dbPath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	return svc, dbPath
}

func TestKeyUseBatchCoalescesAndPreservesClientFields(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(30 * time.Second)
	db := svc.SQLiteStore().DB()
	if _, err := db.Exec(`
		CREATE TABLE key_use_audit (key_id TEXT NOT NULL);
		CREATE TRIGGER audit_key_use AFTER UPDATE OF last_used_at ON api_keys
		BEGIN
			INSERT INTO key_use_audit VALUES (NEW.id);
		END;
	`); err != nil {
		t.Fatalf("install trigger: %v", err)
	}

	plain, meta, err := svc.CreateKey("bob", "batch-key")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	sendReq := func(ip, ua string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/v1/models", nil)
		req.RemoteAddr = ip + ":12345"
		req.Header.Set("Authorization", "Bearer "+plain)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		if _, err := svc.AuthenticateRequest(req); err != nil {
			t.Fatalf("AuthenticateRequest(%s, %s): %v", ip, ua, err)
		}
	}

	sendReq("192.0.2.10", "curl/8.5.0")
	time.Sleep(2 * time.Millisecond)
	sendReq("192.0.2.11", "claude-code/1.9.0")
	time.Sleep(2 * time.Millisecond)
	sendReq("192.0.2.12", "CustomSecretAgent/999-secret-token")
	time.Sleep(2 * time.Millisecond)
	reqNoIP := httptest.NewRequest("GET", "/v1/models", nil)
	reqNoIP.RemoteAddr = "not-an-ip"
	reqNoIP.Header.Set("Authorization", "Bearer "+plain)
	reqNoIP.Header.Set("User-Agent", "openai/python 1.0")
	if _, err := svc.AuthenticateRequest(reqNoIP); err != nil {
		t.Fatalf("AuthenticateRequest(no-ip): %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	readReq := httptest.NewRequest("GET", "/portal/api/me", nil)
	readReq.RemoteAddr = "198.51.100.1:4444"
	readReq.Header.Set("Authorization", "Bearer "+plain)
	readReq.Header.Set("User-Agent", "cursor/0.50")
	if _, err := svc.AuthenticatePersonalRead(readReq); err != nil {
		t.Fatalf("AuthenticatePersonalRead: %v", err)
	}

	keys := svc.ListKeys("bob")
	if len(keys) != 1 || keys[0].LastClient != "openai-sdk" || keys[0].LastUsedIP != "192.0.2.12" || keys[0].LastUse.IsZero() {
		t.Fatalf("overlay before flush unexpected: %+v", keys)
	}
	if strings.Contains(keys[0].LastUsedUA, "secret-token") {
		t.Fatalf("raw UA leaked in overlay: %q", keys[0].LastUsedUA)
	}

	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatalf("FlushKeyUse: %v", err)
	}
	var triggerCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM key_use_audit WHERE key_id = ?`, meta.ID).Scan(&triggerCount); err != nil {
		t.Fatal(err)
	}
	if triggerCount != 1 {
		t.Fatalf("expected 1 coalesced UPDATE on api_keys, got %d", triggerCount)
	}
	var lastAt, ip, ua, client, ipSeenAt string
	if err := db.QueryRow(`
		SELECT k.last_used_at, k.last_used_ip, k.last_used_ua, c.last_client, t.seen_at
		FROM api_keys k
		JOIN api_key_clients c ON c.key_id = k.id
		JOIN api_key_ip_times t ON t.key_id = k.id
		WHERE k.id = ?
	`, meta.ID).Scan(&lastAt, &ip, &ua, &client, &ipSeenAt); err != nil {
		t.Fatal(err)
	}
	if ip != "192.0.2.12" || client != "openai-sdk" || ua == "" || strings.Contains(ua, "secret-token") {
		t.Fatalf("unexpected persisted telemetry: ip=%q ua=%q client=%q", ip, ua, client)
	}
	if ipSeenAt >= lastAt {
		t.Fatalf("expected ip seen_at (%s) < last_used_at (%s) after non-IP reads", ipSeenAt, lastAt)
	}
}

func TestKeyUseBatchBackgroundTimerAndCloseDrain(t *testing.T) {
	svc, dbPath := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(25 * time.Millisecond)

	plain, meta, err := svc.CreateKey("bob", "timer-key")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.RemoteAddr = "192.0.2.5:1234"
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set("User-Agent", "curl/8.5.0")
	if _, err := svc.AuthenticateRequest(req); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var usedAt sql.NullString
		if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&usedAt); err != nil {
			t.Fatal(err)
		}
		if usedAt.Valid && usedAt.String != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	var usedAt sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&usedAt); err != nil || !usedAt.Valid {
		t.Fatalf("background timer did not flush last_used_at: %+v err=%v", usedAt, err)
	}

	plain2, meta2, err := svc.CreateKey("bob", "close-key")
	if err != nil {
		t.Fatal(err)
	}
	st.keyUses.setFlushInterval(30 * time.Second)
	if _, err := svc.Authenticate(plain2); err != nil {
		t.Fatal(err)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := New(&config.Config{Users: map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}}})
	if err := reopened.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	var closedUsedAt sql.NullString
	if err := reopened.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta2.ID).Scan(&closedUsedAt); err != nil || !closedUsedAt.Valid {
		t.Fatalf("Close did not drain buffered last_used_at: %+v err=%v", closedUsedAt, err)
	}
}

func TestKeyUseBatchBoundedCapacityAndFutureCutoffNoLatch(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(30 * time.Second)

	// Use an isolated batcher marked started so we can verify map capping and
	// in-place coalescing deterministically without spawning a background worker.
	b := newKeyUseBatcher(st)
	b.mu.Lock()
	b.started = true
	b.mu.Unlock()
	now := time.Now().UTC()
	for i := 0; i < keyUseMaxPending+50; i++ {
		b.record(keyUsePending{keyID: fmt.Sprintf("cap-%d", i), usedAt: now, hasClient: true, client: "curl"})
	}
	if got := b.pendingLen(); got != keyUseMaxPending {
		t.Fatalf("pendingLen=%d, want bounded cap %d", got, keyUseMaxPending)
	}
	later := now.Add(time.Second)
	b.record(keyUsePending{keyID: "cap-0", usedAt: later, hasClient: true, client: "openai-sdk"})
	if got, ok := b.lookup("cap-0"); !ok || got.client != "openai-sdk" || !got.usedAt.Equal(later) {
		t.Fatalf("existing key failed to coalesce at capacity: %+v ok=%v", got, ok)
	}

	// Retention sweep removes pre-cutoff buffered IP, preserves last_used_at, and
	// future-dated cutoffs do NOT permanently latch IP suppression for subsequent requests.
	plain, meta, err := svc.CreateKey("bob", "watermark-key")
	if err != nil {
		t.Fatal(err)
	}
	oldTime := now.Add(-48 * time.Hour)
	st.keyUses.record(keyUsePending{
		keyID:     meta.ID,
		usedAt:    oldTime,
		hasClient: true,
		client:    "curl",
		ip:        "198.51.100.42",
		ipSeenAt:  oldTime,
		ua:        "curl",
	})
	if err := svc.ForgetKeyIPs(context.Background(), now.Add(-24*time.Hour)); err != nil {
		t.Fatalf("ForgetKeyIPs(-24h): %v", err)
	}
	var ip, usedAt sql.NullString
	var ipTimesCount int
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_ip, last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&ip, &usedAt); err != nil {
		t.Fatal(err)
	}
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM api_key_ip_times WHERE key_id = ?`, meta.ID).Scan(&ipTimesCount); err != nil {
		t.Fatal(err)
	}
	if (ip.Valid && ip.String != "") || !usedAt.Valid || ipTimesCount != 0 {
		t.Fatalf("after sweep got ip=%+v usedAt=%+v ipTimesCount=%d", ip, usedAt, ipTimesCount)
	}

	if err := svc.ForgetKeyIPs(context.Background(), now.Add(24*time.Hour)); err != nil {
		t.Fatalf("ForgetKeyIPs(+24h): %v", err)
	}
	req := httptest.NewRequest("GET", "/v1/models", nil)
	req.RemoteAddr = "203.0.113.77:1234"
	req.Header.Set("Authorization", "Bearer "+plain)
	req.Header.Set("User-Agent", "curl/8.5.0")
	if _, err := svc.AuthenticateRequest(req); err != nil {
		t.Fatal(err)
	}
	if keys := svc.ListKeys("bob"); len(keys) != 1 || keys[0].LastUsedIP != "203.0.113.77" {
		t.Fatalf("post-sweep overlay lost IP after future cutoff: %+v", keys)
	}
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_ip FROM api_keys WHERE id = ?`, meta.ID).Scan(&ip); err != nil || ip.String != "203.0.113.77" {
		t.Fatalf("post-sweep persisted IP=%+v err=%v, want 203.0.113.77", ip, err)
	}
}

func TestKeyUseBatchStaleClientOrIPDoesNotOverwriteNewerDBRow(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(30 * time.Second)

	_, meta, err := svc.CreateKey("bob", "stale-merge-key")
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().UTC().Add(-20 * time.Second)
	t2 := t1.Add(10 * time.Second)
	t3 := t2.Add(10 * time.Second)

	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: t2, hasClient: true, clientAt: t2,
		client: "openai-sdk", ua: "openai-sdk", uaAt: t2, ip: "203.0.113.9", ipSeenAt: t2,
	})
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Merge an older T1 client/UA/IP entry with a newer T3 hasClient=false entry.
	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: t1, hasClient: true, clientAt: t1,
		client: "curl", ua: "curl", uaAt: t1, ip: "192.0.2.1", ipSeenAt: t1,
	})
	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: t3, hasClient: false,
	})

	if keys := svc.ListKeys("bob"); len(keys) != 1 || !keys[0].LastUse.Equal(t3) || keys[0].LastClient != "openai-sdk" || keys[0].LastUsedIP != "203.0.113.9" {
		t.Fatalf("overlay clobbered newer DB fields: %+v", keys)
	}
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatal(err)
	}
	var gotUsed, gotIP, gotUA, gotClient, gotSeen string
	if err := svc.SQLiteStore().DB().QueryRow(`
		SELECT k.last_used_at, k.last_used_ip, k.last_used_ua, c.last_client, t.seen_at
		FROM api_keys k
		JOIN api_key_clients c ON c.key_id = k.id
		JOIN api_key_ip_times t ON t.key_id = k.id
		WHERE k.id = ?
	`, meta.ID).Scan(&gotUsed, &gotIP, &gotUA, &gotClient, &gotSeen); err != nil {
		t.Fatal(err)
	}
	if gotUsed != formatTimeRFC3339Nano(t3) || gotIP != "203.0.113.9" || gotUA != "openai-sdk" || gotClient != "openai-sdk" || gotSeen != formatTimeRFC3339Nano(t2) {
		t.Fatalf("stale merged entry overwrote DB: used=%s ip=%s ua=%s client=%s seen=%s", gotUsed, gotIP, gotUA, gotClient, gotSeen)
	}
}

func TestKeyUseBatchEmptyUADoesNotPromoteOlderUA(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(30 * time.Second)

	_, meta, err := svc.CreateKey("bob", "empty-ua-key")
	if err != nil {
		t.Fatal(err)
	}
	t1 := time.Now().UTC().Add(-20 * time.Second)
	t2 := t1.Add(10 * time.Second)
	t3 := t2.Add(10 * time.Second)

	// DB baseline at T2 has openai-sdk.
	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: t2, hasClient: true, clientAt: t2,
		client: "openai-sdk", ua: "openai-sdk", uaAt: t2,
	})
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Merge T1 (curl UA) with T3 (empty UA / ClientMissing = "none").
	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: t1, hasClient: true, clientAt: t1,
		client: "curl", ua: "curl", uaAt: t1,
	})
	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: t3, hasClient: true, clientAt: t3,
		client: ClientMissing, ua: "",
	})

	if keys := svc.ListKeys("bob"); len(keys) != 1 || keys[0].LastClient != ClientMissing || keys[0].LastUsedUA != "openai-sdk" {
		t.Fatalf("overlay promoted older UA over newer DB UA: %+v", keys)
	}
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatal(err)
	}
	var gotUA, gotClient string
	if err := svc.SQLiteStore().DB().QueryRow(`
		SELECT k.last_used_ua, c.last_client
		FROM api_keys k
		JOIN api_key_clients c ON c.key_id = k.id
		WHERE k.id = ?
	`, meta.ID).Scan(&gotUA, &gotClient); err != nil {
		t.Fatal(err)
	}
	if gotUA != "openai-sdk" || gotClient != ClientMissing {
		t.Fatalf("DB got ua=%q client=%q, want openai-sdk / %s", gotUA, gotClient, ClientMissing)
	}
}

func TestKeyUseBatchForgetKeyIPsWaitsForNonBackgroundFlight(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(30 * time.Second)

	_, meta, err := svc.CreateKey("bob", "flight-sweep-key")
	if err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().UTC().Add(-48 * time.Hour)
	st.keyUses.record(keyUsePending{
		keyID: meta.ID, usedAt: oldTime, hasClient: true, clientAt: oldTime,
		client: "curl", ua: "curl", uaAt: oldTime, ip: "198.51.100.55", ipSeenAt: oldTime,
	})

	// Pause the non-bg flight BEFORE acquiring st.mu so ForgetKeyIPs cannot be
	// masked by st.mu and must genuinely block inside flush(ctx, true).
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	st.keyUses.setWriteHook(func(ctx context.Context, batch []keyUsePending, skipLocked bool) (bool, []string, error) {
		if !skipLocked {
			var hit bool
			once.Do(func() {
				hit = true
				close(entered)
			})
			if hit {
				<-release
			}
		}
		return false, nil, nil
	})

	flushDone := make(chan error, 1)
	go func() {
		flushDone <- svc.FlushKeyUse(context.Background())
	}()
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("timed out waiting for non-bg flight to enter writeBatch")
	}

	sweepDone := make(chan error, 1)
	go func() {
		sweepDone <- svc.ForgetKeyIPs(context.Background(), time.Now().UTC().Add(-24*time.Hour))
	}()
	select {
	case err := <-sweepDone:
		close(release)
		t.Fatalf("ForgetKeyIPs returned early while non-bg flight was still active (waitAll bypassed): %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	close(release)
	if err := <-flushDone; err != nil {
		t.Fatalf("FlushKeyUse: %v", err)
	}
	if err := <-sweepDone; err != nil {
		t.Fatalf("ForgetKeyIPs: %v", err)
	}
	var ip sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_ip FROM api_keys WHERE id = ?`, meta.ID).Scan(&ip); err != nil {
		t.Fatal(err)
	}
	if ip.Valid && ip.String != "" {
		t.Fatalf("stale IP resurrected after ForgetKeyIPs: %q", ip.String)
	}
}

func TestKeyUseBatchCloseWaitsForConcurrentFlushAndShutdownRequeue(t *testing.T) {
	t.Run("concurrent flush after close waits on done and creates no non-bg flight", func(t *testing.T) {
		svc, _ := newKeyUseBatchTestService(t)
		st := svc.activeStore()

		// Construct an isolated batcher already marked closed with started=true and an
		// unclosed done channel so b.run() cannot mask a broken `if b.closed` guard by
		// draining pending before flush() acquires b.mu.
		b := newKeyUseBatcher(st)
		now := time.Now().UTC()
		b.mu.Lock()
		b.closed = true
		b.started = true
		b.pending["k-pending"] = keyUsePending{keyID: "k-pending", usedAt: now, hasClient: true, clientAt: now, client: "curl"}
		b.mu.Unlock()

		flushDone := make(chan error, 1)
		go func() { flushDone <- b.flush(context.Background(), false) }()
		select {
		case err := <-flushDone:
			t.Fatalf("flush() returned early while b.done was still open: %v", err)
		case <-time.After(30 * time.Millisecond):
		}
		b.mu.Lock()
		pendingLen := len(b.pending)
		nonBGFlights := 0
		for _, f := range b.flights {
			if !f.bg {
				nonBGFlights++
			}
		}
		b.mu.Unlock()
		if nonBGFlights != 0 || pendingLen != 1 {
			close(b.done)
			t.Fatalf("flush() after close mutated state: nonBGFlights=%d pendingLen=%d, want 0 and 1", nonBGFlights, pendingLen)
		}
		close(b.done)
		if err := <-flushDone; err != nil {
			t.Fatalf("flush() after close returned %v", err)
		}
	})

	t.Run("skipped entry during close is requeued for shutdownDrain", func(t *testing.T) {
		svc, dbPath := newKeyUseBatchTestService(t)
		st := svc.activeStore()
		st.keyUses.setFlushInterval(20 * time.Millisecond)

		_, meta, err := svc.CreateKey("bob", "shutdown-requeue-key")
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		var sawBlocking bool
		var mu sync.Mutex
		st.keyUses.setWriteHook(func(ctx context.Context, batch []keyUsePending, skipLocked bool) (bool, []string, error) {
			if skipLocked {
				close(entered)
				<-release
				// Simulate a SKIP LOCKED return after close() already set b.closed=true.
				return true, []string{meta.ID}, nil
			}
			mu.Lock()
			sawBlocking = true
			mu.Unlock()
			return false, nil, nil
		})
		now := time.Now().UTC()
		st.keyUses.record(keyUsePending{keyID: meta.ID, usedAt: now, hasClient: true, clientAt: now, client: "curl"})

		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("timed out waiting for background skipLocked flush")
		}
		closeDone := make(chan error, 1)
		go func() { closeDone <- svc.Close() }()
		deadline := time.Now().Add(2 * time.Second)
		markedClosed := false
		for time.Now().Before(deadline) {
			if st.keyUses.isClosed() {
				markedClosed = true
				break
			}
			time.Sleep(time.Millisecond)
		}
		if !markedClosed {
			close(release)
			t.Fatal("timed out waiting for close() to mark batcher closed")
		}
		close(release)
		if err := <-closeDone; err != nil {
			t.Fatalf("Close: %v", err)
		}
		mu.Lock()
		gotBlocking := sawBlocking
		mu.Unlock()
		if !gotBlocking {
			t.Fatal("shutdownDrain did not retry entry skipped while close() was starting")
		}
		reopened := New(&config.Config{Users: map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}}})
		if err := reopened.UseStore(dbPath); err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		var usedAt sql.NullString
		if err := reopened.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&usedAt); err != nil || !usedAt.Valid {
			t.Fatalf("entry skipped during close was lost: %+v err=%v", usedAt, err)
		}
	})

	t.Run("shutdownDrain waits for non-bg flight requeue on error", func(t *testing.T) {
		svc, dbPath := newKeyUseBatchTestService(t)
		st := svc.activeStore()
		st.keyUses.setFlushInterval(30 * time.Second)

		_, meta, err := svc.CreateKey("bob", "shutdown-nonbg-requeue")
		if err != nil {
			t.Fatal(err)
		}
		entered := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		st.keyUses.setWriteHook(func(ctx context.Context, batch []keyUsePending, skipLocked bool) (bool, []string, error) {
			var fail bool
			if !skipLocked {
				once.Do(func() {
					fail = true
					close(entered)
				})
			}
			if fail {
				<-release
				return true, nil, errors.New("transient non-bg flush failure during shutdown")
			}
			return false, nil, nil
		})
		now := time.Now().UTC()
		st.keyUses.record(keyUsePending{keyID: meta.ID, usedAt: now, hasClient: true, clientAt: now, client: "curl"})

		flushDone := make(chan error, 1)
		go func() { flushDone <- svc.FlushKeyUse(context.Background()) }()
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			close(release)
			t.Fatal("timed out waiting for non-bg flush to enter writeHook")
		}
		closeDone := make(chan error, 1)
		go func() { closeDone <- svc.Close() }()
		deadline := time.Now().Add(2 * time.Second)
		markedClosed := false
		for time.Now().Before(deadline) {
			if st.keyUses.isClosed() {
				markedClosed = true
				break
			}
			time.Sleep(time.Millisecond)
		}
		if !markedClosed {
			close(release)
			t.Fatal("timed out waiting for close() to mark batcher closed")
		}
		select {
		case <-st.keyUses.done:
			close(release)
			t.Fatal("shutdownDrain closed done while non-bg flight was still active")
		case <-time.After(30 * time.Millisecond):
		}
		close(release)
		if err := <-flushDone; err == nil {
			t.Fatal("expected simulated transient non-bg flush error")
		}
		if err := <-closeDone; err != nil {
			t.Fatalf("Close: %v", err)
		}
		reopened := New(&config.Config{Users: map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}}})
		if err := reopened.UseStore(dbPath); err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		var usedAt sql.NullString
		if err := reopened.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&usedAt); err != nil || !usedAt.Valid {
			t.Fatalf("non-bg flight requeued during shutdown was lost: %+v err=%v", usedAt, err)
		}
	})
}

func TestKeyUseBatchRequeueBacksOffAboveTrigger(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	const interval = 100 * time.Millisecond
	st.keyUses.setFlushInterval(interval)

	var (
		mu       sync.Mutex
		attempts []time.Time
		allDone  = make(chan struct{})
	)
	st.keyUses.setWriteHook(func(ctx context.Context, batch []keyUsePending, skipLocked bool) (bool, []string, error) {
		mu.Lock()
		attempts = append(attempts, time.Now())
		n := len(attempts)
		mu.Unlock()
		if n == 2 {
			close(allDone)
		}
		return true, nil, errors.New("simulated transient failure")
	})

	now := time.Now().UTC()
	for i := 0; i < keyUseBatchTrigger; i++ {
		st.keyUses.record(keyUsePending{keyID: fmt.Sprintf("k-%d", i), usedAt: now, hasClient: true, clientAt: now, client: "curl"})
	}
	select {
	case <-allDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for second retry attempt")
	}
	mu.Lock()
	gap := attempts[1].Sub(attempts[0])
	mu.Unlock()
	if gap < 70*time.Millisecond {
		t.Fatalf("requeue above trigger spun without backoff: gap=%v, want >= 70ms (interval=%v)", gap, interval)
	}

	// Verify retry counter semantics on an isolated batcher with no live timer race.
	b := newKeyUseBatcher(st)
	b.mu.Lock()
	b.started = true
	b.mu.Unlock()
	b.requeue(map[string]keyUsePending{"k-0": {keyID: "k-0", usedAt: now, retries: 1}}, []string{"k-0"}, true, false)
	b.requeue(map[string]keyUsePending{"k-0": {keyID: "k-0", usedAt: now.Add(-time.Second), retries: 3}}, []string{"k-0"}, true, false)
	b.mu.Lock()
	keptExistingRetries := b.pending["k-0"].retries
	b.mu.Unlock()
	if keptExistingRetries != 2 {
		t.Fatalf("requeue overwrote existing retries, got %d want 2", keptExistingRetries)
	}
	b.record(keyUsePending{keyID: "k-0", usedAt: now.Add(time.Second), hasClient: true, client: "openai-sdk"})
	b.mu.Lock()
	resetRetries := b.pending["k-0"].retries
	b.mu.Unlock()
	if resetRetries != 0 {
		t.Fatalf("fresh record did not reset retries, got %d", resetRetries)
	}
	// dropAtLimit=false must not burn retry budget.
	b.requeue(map[string]keyUsePending{"k-keep": {keyID: "k-keep", usedAt: now, retries: 4}}, []string{"k-keep"}, false, false)
	b.mu.Lock()
	keepRetries := b.pending["k-keep"].retries
	b.mu.Unlock()
	if keepRetries != 4 {
		t.Fatalf("dropAtLimit=false incremented retries to %d, want 4", keepRetries)
	}
	// Exceeding keyUseMaxSkipRetries drops the entry when not closing.
	b.requeue(map[string]keyUsePending{"k-drop": {keyID: "k-drop", usedAt: now, retries: keyUseMaxSkipRetries}}, []string{"k-drop"}, true, false)
	if _, ok := b.lookup("k-drop"); ok {
		t.Fatal("entry exceeding keyUseMaxSkipRetries was not dropped")
	}
	// Once closing, an entry at the retry cap must still requeue for shutdownDrain.
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	b.requeue(map[string]keyUsePending{"k-shutdown": {keyID: "k-shutdown", usedAt: now, retries: keyUseMaxSkipRetries}}, []string{"k-shutdown"}, true, false)
	if _, ok := b.lookup("k-shutdown"); !ok {
		t.Fatal("entry at retry cap was dropped during shutdown instead of requeued for shutdownDrain")
	}
}

func TestKeyUseBatchOverlayDuringFlightAndDisabledOrRevokedDrop(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()

	_, meta, err := svc.CreateKey("bob", "flight-key")
	if err != nil {
		t.Fatal(err)
	}
	_, revokedMeta, err := svc.CreateKey("bob", "revoked-key")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := svc.RevokeKey("bob", revokedMeta.ID); !ok || err != nil {
		t.Fatalf("RevokeKey: ok=%v err=%v", ok, err)
	}

	t1 := time.Now().UTC()
	flight := &keyUseFlight{
		bg: true,
		entries: map[string]keyUsePending{
			meta.ID: {keyID: meta.ID, usedAt: t1, hasClient: true, clientAt: t1, client: "claude-code", ip: "192.0.2.88", ipSeenAt: t1, ua: "claude-code", uaAt: t1},
		},
		done: make(chan struct{}),
	}
	st.keyUses.mu.Lock()
	st.keyUses.flights = append(st.keyUses.flights, flight)
	st.keyUses.mu.Unlock()
	if keys := svc.ListKeys("bob"); len(keys) != 1 || keys[0].LastClient != "claude-code" || keys[0].LastUsedIP != "192.0.2.88" {
		t.Fatalf("in-flight overlay missing: %+v", keys)
	}
	adminKeys, err := svc.ListMemberKeysForAdmin(context.Background(), "bob")
	if err != nil || len(adminKeys) != 1 || adminKeys[0].LastClient != "claude-code" || adminKeys[0].LastUsedIP != "192.0.2.88" {
		t.Fatalf("admin in-flight overlay missing: %+v err=%v", adminKeys, err)
	}
	comp := CLIComputer{KeyID: meta.ID}
	st.keyUses.applyToCLIComputer(&comp)
	if comp.LastUsedAt == nil || comp.Address != "192.0.2.88" {
		t.Fatalf("CLI computer overlay missing: %+v", comp)
	}
	// People() SQL selects only LastUse; overlay must not transiently populate unselected fields.
	people := svc.People()
	foundInPeople := false
	for _, p := range people {
		for _, k := range p.Keys {
			if k.ID == meta.ID {
				foundInPeople = !k.LastUse.IsZero()
				if k.LastClient != "" || k.LastUsedIP != "" || k.LastUsedUA != "" {
					t.Fatalf("People overlay populated unselected fields: %+v", k)
				}
			}
		}
	}
	if !foundInPeople {
		t.Fatalf("People overlay missing key %s: %+v", meta.ID, people)
	}
	st.keyUses.removeFlight(flight)

	// Revoked key queued for flush must be silently dropped without re-queuing or updating DB.
	st.keyUses.record(keyUsePending{keyID: revokedMeta.ID, usedAt: time.Now().UTC(), hasClient: true, client: "curl", ip: "192.0.2.99", ipSeenAt: time.Now().UTC()})
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatalf("FlushKeyUse(revoked): %v", err)
	}
	if got := st.keyUses.pendingLen(); got != 0 {
		t.Fatalf("revoked key stayed in pending: %d", got)
	}
	var usedAt sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, revokedMeta.ID).Scan(&usedAt); err != nil {
		t.Fatal(err)
	}
	if usedAt.Valid {
		t.Fatalf("revoked key updated last_used_at: %q", usedAt.String)
	}

	// Disabled principal's queued key must be dropped cleanly without updating api_keys or api_key_clients.
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	if _, err := svc.SQLiteStore().DB().Exec(`
		INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, disabled_at, created_at, updated_at)
		VALUES ('bob', 'Bob', '', '["eng"]', 'config', 0, 'human', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET disabled_at = excluded.disabled_at
	`, nowStr, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	st.keyUses.record(keyUsePending{keyID: meta.ID, usedAt: time.Now().UTC(), hasClient: true, client: "curl", ua: "curl", ip: "192.0.2.77"})
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatalf("FlushKeyUse(disabled): %v", err)
	}
	if got := st.keyUses.pendingLen(); got != 0 {
		t.Fatalf("disabled principal key stayed in pending: %d", got)
	}
	var disabledUsedAt sql.NullString
	var disabledClientRows int
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&disabledUsedAt); err != nil {
		t.Fatal(err)
	}
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM api_key_clients WHERE key_id = ?`, meta.ID).Scan(&disabledClientRows); err != nil {
		t.Fatal(err)
	}
	if disabledUsedAt.Valid || disabledClientRows != 0 {
		t.Fatalf("disabled principal key wrote DB telemetry: usedAt=%+v clientRows=%d", disabledUsedAt, disabledClientRows)
	}
}

func TestKeyUseBatchFlushCanceledContextRequeues(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	st := svc.activeStore()
	st.keyUses.setFlushInterval(30 * time.Second)

	_, meta, err := svc.CreateKey("bob", "cancel-key")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	st.keyUses.record(keyUsePending{keyID: meta.ID, usedAt: now, hasClient: true, clientAt: now, client: "curl"})

	blocker := &keyUseFlight{bg: true, entries: map[string]keyUsePending{meta.ID: {keyID: meta.ID}}, done: make(chan struct{})}
	st.keyUses.mu.Lock()
	st.keyUses.flights = append(st.keyUses.flights, blocker)
	st.keyUses.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := svc.FlushKeyUse(ctx); err == nil {
		st.keyUses.removeFlight(blocker)
		t.Fatal("expected context deadline error")
	}
	st.keyUses.removeFlight(blocker)
	if got := st.keyUses.pendingLen(); got != 1 {
		t.Fatalf("expected canceled flush to requeue entry, pendingLen=%d", got)
	}
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatal(err)
	}
	var usedAt sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, meta.ID).Scan(&usedAt); err != nil || !usedAt.Valid {
		t.Fatalf("retried flush after cancellation did not persist last_used_at: %+v err=%v", usedAt, err)
	}
}

func TestKeyUseBatchConcurrentStress(t *testing.T) {
	svc, _ := newKeyUseBatchTestService(t)
	plain, _, err := svc.CreateKey("bob", "race-key")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				req := httptest.NewRequest("GET", "/v1/models", nil)
				req.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", 1+(id*20+j)%200)
				req.Header.Set("Authorization", "Bearer "+plain)
				req.Header.Set("User-Agent", "curl/8.5.0")
				_, _ = svc.AuthenticateRequest(req)
				_ = svc.ListKeys("bob")
				if j%5 == 0 {
					_ = svc.FlushKeyUse(context.Background())
				}
				if j == 10 && id == 0 {
					_ = svc.ForgetKeyIPs(context.Background(), time.Now().UTC().Add(-time.Hour))
				}
			}
		}(i)
	}
	wg.Wait()
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatalf("final FlushKeyUse: %v", err)
	}
}
