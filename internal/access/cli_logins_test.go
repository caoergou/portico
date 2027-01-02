package access

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func cliLoginService(t *testing.T) *Service {
	t.Helper()
	s := New(&config.Config{Users: map[string]config.User{"alice": {}, "bob": {}}})
	if err := s.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func startCLILogin(t *testing.T, s *Service, source string) (code, secret string) {
	t.Helper()
	code, secret, _, err := s.StartCLILogin(context.Background(), "laptop", "Linux", source, "10.0.3.18")
	if err != nil {
		t.Fatal(err)
	}
	return code, secret
}

func wantCLIStatus(t *testing.T, s *Service, secret, want string) {
	t.Helper()
	status, key, _, err := s.CollectCLILogin(context.Background(), secret, "collect")
	if err != nil || status != want || key != "" {
		t.Fatalf("collect = %q key=%t err=%v, want %q without a key", status, key != "", err, want)
	}
}

func TestCLILoginIssuesOneKeyOnlyToTheSecret(t *testing.T) {
	ctx := context.Background()
	s := cliLoginService(t)
	code, secret := startCLILogin(t, s, "peer")
	if !regexp.MustCompile(`^[2-9A-Z]{4}-[2-9A-Z]{4}$`).MatchString(code) || strings.ContainsAny(code, "01ILOU") {
		t.Fatalf("ambiguous code format %q", code)
	}
	var stored int
	if err := s.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM cli_logins WHERE code_hash = ? OR secret_hash = ? OR code_hash = ? OR source_hash = 'peer'`, code, secret, secret).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stored a plain value: %d %v", stored, err)
	}
	wantCLIStatus(t, s, secret, CLILoginPending)
	if err := s.DecideCLILogin(ctx, code, "alice", true, "allow"); err != nil {
		t.Fatal(err)
	}
	// 链接里的 code 不能代替 secret。
	if _, key, _, err := s.CollectCLILogin(ctx, code, "x"); !errors.Is(err, ErrCLILoginUnknown) || key != "" {
		t.Fatalf("the link code collected a key: %v", err)
	}
	var mu sync.Mutex
	var keys []string
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			_, key, user, err := s.CollectCLILogin(ctx, secret, "collect")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Error(err)
			}
			if key != "" {
				keys = append(keys, key+" "+user)
			}
		})
	}
	wg.Wait()
	if len(keys) != 1 || !strings.HasSuffix(keys[0], " alice") {
		t.Fatalf("issued %d keys, want one for alice", len(keys))
	}
	wantCLIStatus(t, s, secret, CLILoginUsed)
	// 两个副本都已读到“已允许”时，后写入的一方也拿不到第二把密钥。
	if key, err := s.issueCLILoginKey(ctx, secret, "alice", CLILogin{Name: "laptop"}, "late"); !errors.Is(err, ErrCLILoginClosed) || key != "" {
		t.Fatalf("a used sign-in issued another key: %v", err)
	}
	key, _, _ := strings.Cut(keys[0], " ")
	if p, err := s.Authenticate(key); err != nil || p.User != "alice" {
		t.Fatalf("key does not work: %v", err)
	}
	listed := s.ListKeys("alice")
	if len(listed) != 1 || listed[0].Name != "laptop-tollarch" {
		t.Fatalf("key missing from the member's list: %+v", listed)
	}
	if ok, err := s.RevokeKey("alice", listed[0].ID); err != nil || !ok {
		t.Fatalf("key cannot be revoked: %v", err)
	}
	for _, action := range []string{"cli_login.allow", "cli_login.collect"} {
		var n int
		if err := s.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM audit_events WHERE action = ? AND actor = 'alice'`, action).Scan(&n); err != nil || n != 1 {
			t.Fatalf("%s audit records = %d %v, want 1", action, n, err)
		}
	}
	events, err := s.QueryAuditEvents(ctx, AuditQuery{Action: "cli_login.collect"})
	if want := SafeKeyLabel(listed[0].Name, listed[0].Prefix); err != nil || len(events) != 1 || events[0].TargetName != want {
		t.Fatalf("the record does not say which key was created: %+v %v, want %q", events, err, want)
	}
}

func TestCLILoginDeniedExpiredCancelledAndClosed(t *testing.T) {
	ctx := context.Background()
	s := cliLoginService(t)

	code, secret := startCLILogin(t, s, "a")
	if err := s.DecideCLILogin(ctx, code, "bob", false, "deny"); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideCLILogin(ctx, code, "alice", true, "late"); !errors.Is(err, ErrCLILoginClosed) {
		t.Fatalf("a denied sign-in was allowed: %v", err)
	}
	wantCLIStatus(t, s, secret, CLILoginDenied)

	code, secret = startCLILogin(t, s, "b")
	if status, err := s.CancelCLILogin(ctx, secret); err != nil || status != CLILoginCancelled {
		t.Fatalf("cancel = %q %v", status, err)
	}
	if err := s.DecideCLILogin(ctx, code, "alice", true, "late"); !errors.Is(err, ErrCLILoginClosed) {
		t.Fatalf("a cancelled sign-in was allowed: %v", err)
	}

	// 允许之前和允许之后过期都不发密钥。
	for _, allowed := range []bool{false, true} {
		code, secret = startCLILogin(t, s, "c")
		if allowed {
			if err := s.DecideCLILogin(ctx, code, "alice", true, "allow"); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.SQLiteStore().DB().Exec(`UPDATE cli_logins SET expires_ms = ? WHERE code_hash = ?`, time.Now().Add(-time.Second).UnixMilli(), hashKey(code)); err != nil {
			t.Fatal(err)
		}
		wantCLIStatus(t, s, secret, CLILoginExpired)
		if err := s.DecideCLILogin(ctx, code, "alice", true, "late"); !errors.Is(err, ErrCLILoginClosed) {
			t.Fatalf("an expired sign-in was allowed: %v", err)
		}
		if got, err := s.LookupCLILogin(ctx, code); err != nil || got.Status != CLILoginExpired {
			t.Fatalf("lookup = %+v %v", got, err)
		}
	}
	if err := s.DecideCLILogin(ctx, "ZZZZ-ZZZZ", "alice", true, "x"); !errors.Is(err, ErrCLILoginUnknown) {
		t.Fatalf("unknown code: %v", err)
	}
	if n := len(s.ListKeys("alice")) + len(s.ListKeys("bob")); n != 0 {
		t.Fatalf("%d keys were created", n)
	}
}

func TestCLILoginNeedsAnEnabledMemberUntilTheKeyIsCollected(t *testing.T) {
	ctx := context.Background()
	s := cliLoginService(t)
	if _, err := s.SQLiteStore().DB().Exec(`INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, created_at, updated_at)
		VALUES ('robot', '', '', '[]', 'service', 1, 'service', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	code, _ := startCLILogin(t, s, "a")
	if err := s.DecideCLILogin(ctx, code, "robot", true, "x"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a service account allowed a sign-in: %v", err)
	}

	signedOut, signedOutSecret := startCLILogin(t, s, "a")
	offboarded, offboardedSecret := startCLILogin(t, s, "a")
	for _, c := range []string{signedOut, offboarded} {
		if err := s.DecideCLILogin(ctx, c, map[string]string{signedOut: "alice", offboarded: "bob"}[c], true, "allow"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SignOut(ctx, "alice", "", AuditEvent{RequestID: "logout", Actor: "alice"}); err != nil {
		t.Fatal(err)
	}
	wantCLIStatus(t, s, signedOutSecret, CLILoginDenied)
	if _, _, err := s.Offboard(t.Context(), "bob", AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	wantCLIStatus(t, s, offboardedSecret, CLILoginDenied)
	if err := s.DecideCLILogin(ctx, code, "bob", true, "x"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("a disabled member allowed a sign-in: %v", err)
	}
}

func TestCLILoginAuditFailureIssuesNoKey(t *testing.T) {
	ctx := context.Background()
	s := cliLoginService(t)
	code, secret := startCLILogin(t, s, "a")
	db := s.SQLiteStore().DB()
	const trigger = `CREATE TRIGGER reject_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'test'); END`
	if _, err := db.Exec(trigger); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideCLILogin(ctx, code, "alice", true, "x"); err == nil {
		t.Fatal("allowed without an audit record")
	}
	wantCLIStatus(t, s, secret, CLILoginPending)
	if _, err := db.Exec(`DROP TRIGGER reject_audit`); err != nil {
		t.Fatal(err)
	}
	if err := s.DecideCLILogin(ctx, code, "alice", true, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(trigger); err != nil {
		t.Fatal(err)
	}
	if _, key, _, err := s.CollectCLILogin(ctx, secret, "x"); err == nil || key != "" || len(s.ListKeys("alice")) != 0 {
		t.Fatalf("issued a key without an audit record: %v", err)
	}
	if _, err := db.Exec(`DROP TRIGGER reject_audit`); err != nil {
		t.Fatal(err)
	}
	if _, key, _, err := s.CollectCLILogin(ctx, secret, "x"); err != nil || key == "" {
		t.Fatalf("a rolled-back collection used up the sign-in: %v", err)
	}
}

func TestCLILoginBoundsWaitingSignIns(t *testing.T) {
	ctx := context.Background()
	s := cliLoginService(t)
	for range maxCLILoginsBySource {
		_, secret := startCLILogin(t, s, "busy")
		// 取消不会腾出名额，否则可以无限发起。
		if _, err := s.CancelCLILogin(ctx, secret); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, _, err := s.StartCLILogin(ctx, "laptop", "Linux", "busy", "10.0.3.18"); !errors.Is(err, ErrCLILoginLimit) {
		t.Fatalf("source limit: %v", err)
	}
	startCLILogin(t, s, "other")
	db := s.SQLiteStore().DB()
	if _, err := db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?)
		INSERT INTO cli_logins SELECT 'c'||i, 's'||i, 'src'||i, 'x', 'x', '', 'pending', '', 0, ? FROM n`, maxCLILogins, time.Now().Add(time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.StartCLILogin(ctx, "laptop", "Linux", "new", "10.0.3.18"); !errors.Is(err, ErrCLILoginLimit) {
		t.Fatalf("overall limit: %v", err)
	}
	// 过期满一小时的记录会被清掉。
	if _, err := db.Exec(`UPDATE cli_logins SET expires_ms = ?`, time.Now().Add(-cliLoginRetention-time.Minute).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	startCLILogin(t, s, "busy")
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM cli_logins`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d records kept, want 1 (%v)", n, err)
	}
}

func TestCLILoginForgetsTheAddressOnceAnswered(t *testing.T) {
	s := cliLoginService(t)
	ctx := context.Background()
	for _, action := range []string{"allow", "deny", "cancel"} {
		code, secret := startCLILogin(t, s, action)
		if login, err := s.LookupCLILogin(ctx, code); err != nil || login.Address != "10.0.3.18" {
			t.Fatalf("%s: before the answer: %+v %v", action, login, err)
		}
		var err error
		if action == "cancel" {
			_, err = s.CancelCLILogin(ctx, secret)
		} else {
			err = s.DecideCLILogin(ctx, code, "alice", action == "allow", "r")
		}
		if err != nil {
			t.Fatal(err)
		}
		if login, err := s.LookupCLILogin(ctx, code); err != nil || login.Address != "" {
			t.Fatalf("%s: the address stayed: %+v %v", action, login, err)
		}
	}
}
