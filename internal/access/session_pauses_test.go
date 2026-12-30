package access

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func pauseStore(t *testing.T, dir string) *SQLiteStore {
	t.Helper()
	s, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func pauseIntent(t *testing.T, s *SQLiteStore, a AttemptIntent) {
	t.Helper()
	if _, err := s.InsertAttemptIntent(t.Context(), a); err != nil {
		t.Fatal(err)
	}
}

func pauseAudit(actor, request string) AuditEvent {
	return AuditEvent{Actor: actor, RequestID: request, AuthMethod: "oidc_session"}
}

func TestSessionPauseLedgerScope(t *testing.T) {
	ctx := t.Context()
	s := pauseStore(t, "")
	now := time.Now().UTC()
	base := AttemptIntent{RequestID: "r", UserID: "alice", Capability: "model:a", SessionSource: "header"}
	service, unknown := PrincipalKindService, "other"
	for i, tc := range []struct {
		name   string
		change func(*AttemptIntent)
		mixed  bool
	}{
		{"unbound", func(a *AttemptIntent) { a.UserID = "" }, false},
		{"no request", func(a *AttemptIntent) { a.RequestID = "" }, false},
		{"wrong capability", func(a *AttemptIntent) { a.Capability = "tool:read" }, false},
		{"unknown kind", func(a *AttemptIntent) { a.PrincipalKind = &unknown }, false},
		{"inferred", func(a *AttemptIntent) { a.SessionSource = "inferred" }, false},
		{"invalid digest", func(a *AttemptIntent) { a.SessionKeyHash = strings.Repeat("z", 64) }, false},
		{"raw", func(a *AttemptIntent) { a.SessionKeyHash = "run-1" }, false},
		{"mixed owners", func(a *AttemptIntent) { a.UserID = "bob" }, true},
		{"mixed kinds", func(a *AttemptIntent) { a.PrincipalKind = &service }, true},
		{"mixed sources", func(a *AttemptIntent) { a.SessionSource = "client_native" }, true},
		{"partial source", func(a *AttemptIntent) { a.SessionSource = "" }, true},
	} {
		a := base
		a.SessionKeyHash = fmt.Sprintf("%064x", i)
		if tc.mixed {
			pauseIntent(t, s, a)
		}
		tc.change(&a)
		pauseIntent(t, s, a)
		for _, member := range []string{"alice", ""} {
			_, err := s.ChangeSessionPause(ctx, a.SessionKeyHash, member, 0, now.Add(time.Hour), now, pauseAudit("alice", "r"))
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("%s member=%q: %v", tc.name, member, err)
			}
		}
	}
	base.PrincipalKind, base.SessionSource, base.SessionKeyHash = &service, "client_native", strings.Repeat("a", 64)
	pauseIntent(t, s, base)
	for _, hash := range []string{base.SessionKeyHash, strings.Repeat("f", 64)} {
		if _, err := s.ChangeSessionPause(ctx, hash, "alice", 0, now.Add(time.Hour), now, pauseAudit("alice", "r")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("service or missing digest: %v", err)
		}
	}
	p, err := s.ChangeSessionPause(ctx, base.SessionKeyHash, "", 0, now.Add(time.Hour), now, pauseAudit("admin", "allowed"))
	if err != nil || p.UserID != "alice" || p.PrincipalKind != service || p.Source != "client_native" {
		t.Fatalf("admin service pause: %+v %v", p, err)
	}
	if rows, err := s.QueryAuditEvents(ctx, AuditQuery{}); err != nil || len(rows) != 1 || rows[0].RequestID != "allowed" {
		t.Fatalf("expected only the admin audit, got %+v %v", rows, err)
	}
}

func TestSessionPauseRevisionRestartAndExpiry(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := pauseStore(t, dir)
	hash := strings.Repeat("b", 64)
	a := AttemptIntent{RequestID: "r1", UserID: "alice", Capability: "model:a", SessionSource: "header", SessionKeyHash: hash}
	pauseIntent(t, s, a)
	human := "human"
	a.RequestID, a.PrincipalKind = "r2", &human
	pauseIntent(t, s, a)
	now := time.Now().UTC()
	until := now.Add(time.Minute)
	ev := pauseAudit("alice", "pause")
	ev.Summary, ev.RunID = "run-marker", new(string)
	*ev.RunID = ev.Summary
	p, err := s.ChangeSessionPause(ctx, hash, "alice", 0, until, now, ev)
	want := SessionPause{Hash: hash, UserID: "alice", PrincipalKind: human, Source: "header", CreatedBy: "alice", CreatedAt: now, PausedUntil: until, Reason: "manual", Revision: 1}
	if err != nil || p != want {
		t.Fatalf("pause: %+v %v", p, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = pauseStore(t, dir)
	if rows, err := s.SessionPauses(ctx); err != nil || !slices.Equal(rows, []SessionPause{want}) {
		t.Fatalf("reloaded: %+v %v", rows, err)
	}
	if _, err := s.ChangeSessionPause(ctx, hash, "bob", 0, time.Time{}, now, pauseAudit("bob", "other")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-member resume exposed revision: %v", err)
	}
	resumed, err := s.ChangeSessionPause(ctx, hash, "", 1, time.Time{}, now.Add(time.Second), pauseAudit("admin", "resume"))
	if err != nil || resumed.Revision != 2 || !resumed.PausedUntil.IsZero() {
		t.Fatalf("resume: %+v %v", resumed, err)
	}
	if _, err := s.ChangeSessionPause(ctx, hash, "alice", 0, until, now, ev); !errors.Is(err, ErrSessionPauseConflict) {
		t.Fatalf("stale create: %v", err)
	}
	p, err = s.ChangeSessionPause(ctx, hash, "alice", 2, until, now.Add(2*time.Second), pauseAudit("alice", "again"))
	if err != nil || p.Revision != 3 {
		t.Fatalf("pause again: %+v %v", p, err)
	}
	if rows, err := s.ExpireSessionPauses(ctx, until.Add(-time.Nanosecond)); err != nil || len(rows) != 0 {
		t.Fatalf("early expiry: %+v %v", rows, err)
	}
	expired, err := s.ExpireSessionPauses(ctx, until)
	if err != nil || len(expired) != 1 || expired[0].Revision != 4 || !expired[0].PausedUntil.IsZero() {
		t.Fatalf("expiry: %+v %v", expired, err)
	}
	if rows, err := s.SessionPauses(ctx); err != nil || !slices.Equal(rows, expired) {
		t.Fatalf("tombstone: %+v %v", rows, err)
	}
	events, err := s.QueryAuditEvents(ctx, AuditQuery{TargetKind: "session", TargetID: hash})
	if err != nil || len(events) != 4 {
		t.Fatalf("audit count: %d %v", len(events), err)
	}
	for i, action := range []string{"session.expire", "session.pause", "session.resume", "session.pause"} {
		e := events[i]
		if e.Action != action || e.Actor != []string{"system", "alice", "admin", "alice"}[i] || e.RequestID == "" || e.AuthMethod == "" ||
			e.RunID != nil || strings.Contains(e.Summary, ev.Summary) || !slices.Contains(e.ChangedFields, "revision") {
			t.Fatalf("audit %d: %+v", i, e)
		}
	}
}

func TestSessionPauseConcurrentRenewalAndExpiry(t *testing.T) {
	ctx := t.Context()
	s := pauseStore(t, "")
	hash := strings.Repeat("c", 64)
	pauseIntent(t, s, AttemptIntent{RequestID: "r", UserID: "alice", Capability: "model:a", SessionSource: "header", SessionKeyHash: hash})
	now := time.Now().UTC()
	until := now.Add(time.Minute)
	if _, err := s.ChangeSessionPause(ctx, hash, "alice", 0, until, now, pauseAudit("alice", "create")); err != nil {
		t.Fatal(err)
	}

	// Competing renewals use the same snapshot. Only one claims revision 2.
	start := make(chan struct{})
	results := make(chan error, 2)
	renewed := until.Add(time.Minute)
	for i := range 2 {
		go func() {
			<-start
			_, err := s.ChangeSessionPause(ctx, hash, "alice", 1, renewed, now.Add(time.Second), pauseAudit("alice", fmt.Sprintf("renew-%d", i)))
			results <- err
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first == nil {
		first, second = second, first
	}
	if !errors.Is(first, ErrSessionPauseConflict) || second != nil {
		t.Fatalf("expected one conflict, got %v and %v", first, second)
	}
	if rows, err := s.ExpireSessionPauses(ctx, until); err != nil || len(rows) != 0 {
		t.Fatalf("previous deadline expired renewal: %+v %v", rows, err)
	}
	if rows, err := s.SessionPauses(ctx); err != nil || len(rows) != 1 || rows[0].Revision != 2 || rows[0].PausedUntil != renewed {
		t.Fatalf("lost renewal: %+v %v", rows, err)
	}
	if _, err := s.ChangeSessionPause(ctx, hash, "alice", 2, time.Time{}, renewed, pauseAudit("alice", "too-late")); !errors.Is(err, ErrSessionPauseConflict) {
		t.Fatalf("resume stole the expiry audit: %v", err)
	}

	// A periodic sweep and a lazy sweep can observe the same deadline.
	counts := make(chan int, 2)
	for range 2 {
		go func() {
			rows, err := s.ExpireSessionPauses(ctx, renewed)
			if err != nil || len(rows) > 0 && (rows[0].Revision != 3 || !rows[0].PausedUntil.IsZero()) {
				t.Errorf("expiry: %+v %v", rows, err)
			}
			counts <- len(rows)
		}()
	}
	if total := <-counts + <-counts; total != 1 {
		t.Fatalf("two sweeps returned %d updates", total)
	}
	if _, err := s.ChangeSessionPause(ctx, hash, "alice", 2, renewed.Add(time.Hour), renewed, pauseAudit("alice", "stale")); !errors.Is(err, ErrSessionPauseConflict) {
		t.Fatalf("stale renewal after expiry: %v", err)
	}
	events, err := s.QueryAuditEvents(ctx, AuditQuery{})
	if err != nil || len(events) != 3 || events[0].Action != "session.expire" || events[1].Action != "session.pause" {
		t.Fatalf("duplicate or missing audit: %+v %v", events, err)
	}
}

func TestSessionPauseAuditRollback(t *testing.T) {
	ctx := t.Context()
	s := pauseStore(t, "")
	// Reject the second expiry so the whole batch, including its first audit,
	// must roll back and return no cache updates.
	_, err := s.db.Exec(`CREATE TRIGGER reject_pause_audit BEFORE INSERT ON audit_events
		WHEN NEW.request_id='fail' OR NEW.action='session.resume' OR
			(NEW.action='session.expire' AND EXISTS(SELECT 1 FROM audit_events WHERE action='session.expire'))
		BEGIN SELECT RAISE(ABORT, 'audit failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	until := now.Add(time.Minute)
	var want []SessionPause
	for _, user := range []string{"alice", "bob"} {
		hash := strings.Repeat(user[:1], 64)
		pauseIntent(t, s, AttemptIntent{RequestID: user, UserID: user, Capability: "model:a", SessionSource: "header", SessionKeyHash: hash})
		if p, err := s.ChangeSessionPause(ctx, hash, user, 0, until, now, pauseAudit(user, "fail")); err == nil || p != (SessionPause{}) {
			t.Fatalf("published unaudited pause: %+v %v", p, err)
		}
		p, err := s.ChangeSessionPause(ctx, hash, user, 0, until, now, pauseAudit(user, user))
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, p)
		if resumed, err := s.ChangeSessionPause(ctx, hash, user, 1, time.Time{}, now, pauseAudit(user, "resume")); err == nil || resumed != (SessionPause{}) {
			t.Fatalf("published unaudited resume: %+v %v", resumed, err)
		}
	}
	if rows, err := s.ExpireSessionPauses(ctx, until); err == nil || len(rows) != 0 {
		t.Fatalf("published partial expiry: %+v %v", rows, err)
	}
	if rows, err := s.SessionPauses(ctx); err != nil || !slices.Equal(rows, want) {
		t.Fatalf("failed writes changed state: %+v %v", rows, err)
	}
	if events, err := s.QueryAuditEvents(ctx, AuditQuery{}); err != nil || len(events) != 2 {
		t.Fatalf("failed writes changed audit: %+v %v", events, err)
	}
	if _, err := s.db.Exec("DROP TRIGGER reject_pause_audit"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.ExpireSessionPauses(ctx, until); err != nil || len(rows) != 2 {
		t.Fatalf("could not retry expiry: %+v %v", rows, err)
	}
	events, err := s.QueryAuditEvents(ctx, AuditQuery{Action: "session.expire"})
	if err != nil || len(events) != 2 || events[0].RequestID == events[1].RequestID || events[0].TargetID == events[1].TargetID {
		t.Fatalf("system expiry audit: %+v %v", events, err)
	}
}

func TestSessionPauseRejectsInvalidWritesAndUnreadableState(t *testing.T) {
	ctx := t.Context()
	s := pauseStore(t, "")
	hash := strings.Repeat("d", 64)
	pauseIntent(t, s, AttemptIntent{RequestID: "r", UserID: "alice", Capability: "model:a", SessionSource: "client_native", SessionKeyHash: hash})
	now := time.Now().UTC()
	until := now.Add(time.Minute)
	ev := pauseAudit("alice", "pause")
	for _, tc := range []struct {
		until time.Time
		event AuditEvent
		want  error
	}{
		{time.Time{}, ev, ErrSessionPauseConflict},
		{now, ev, ErrInvalidSessionPause},
		{now.Add(-time.Second), ev, ErrInvalidSessionPause},
		{until, pauseAudit("alice", ""), ErrInvalidSessionPause},
		{until, pauseAudit("bob", "other"), ErrNotFound},
	} {
		if _, err := s.ChangeSessionPause(ctx, hash, "alice", 0, tc.until, now, tc.event); !errors.Is(err, tc.want) {
			t.Fatalf("invalid write error: %v, want %v", err, tc.want)
		}
	}
	if _, err := s.ChangeSessionPause(ctx, hash, "alice", 0, until, now, ev); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE ledger_events SET user_id='bob'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeSessionPause(ctx, hash, "bob", 1, time.Time{}, now, pauseAudit("bob", "resume")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("digest was reassigned to another owner: %v", err)
	}
	if _, err := s.db.Exec("UPDATE session_pauses SET paused_until=''"); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.SessionPauses(ctx); err == nil || rows != nil {
		t.Fatalf("invalid deadline looked like a tombstone: %+v %v", rows, err)
	}
}

func TestSessionPauseIgnoresModelUploadFailures(t *testing.T) {
	ctx := t.Context()
	s := pauseStore(t, "")
	now := time.Now().UTC()
	until := now.Add(time.Hour)

	// A task with a model row and a bare "model:" upload-failure row stays pausable and resumable.
	mixed := strings.Repeat("1", 64)
	pauseIntent(t, s, AttemptIntent{RequestID: "ok-1", UserID: "alice", Capability: "model:a", SessionSource: "header", SessionKeyHash: mixed})
	pauseIntent(t, s, AttemptIntent{RequestID: "up-1", UserID: "alice", Capability: "model:", SessionSource: "header", SessionKeyHash: mixed})
	p, err := s.ChangeSessionPause(ctx, mixed, "alice", 0, until, now, pauseAudit("alice", "pause-1"))
	if err != nil || p.Revision != 1 || p.UserID != "alice" || p.Source != "header" {
		t.Fatalf("pause with upload failure row: %+v %v", p, err)
	}
	pauseIntent(t, s, AttemptIntent{RequestID: "up-2", UserID: "alice", Capability: "model:", SessionSource: "header", SessionKeyHash: mixed})
	resumed, err := s.ChangeSessionPause(ctx, mixed, "alice", 1, time.Time{}, now.Add(time.Second), pauseAudit("alice", "resume-1"))
	if err != nil || resumed.Revision != 2 || !resumed.PausedUntil.IsZero() {
		t.Fatalf("resume after upload failure row: %+v %v", resumed, err)
	}

	// A task that only has bare "model:" upload-failure rows has no pausable session scope.
	onlyUpload := strings.Repeat("2", 64)
	pauseIntent(t, s, AttemptIntent{RequestID: "up-only", UserID: "alice", Capability: "model:", SessionSource: "header", SessionKeyHash: onlyUpload})
	for _, member := range []string{"alice", ""} {
		if _, err := s.ChangeSessionPause(ctx, onlyUpload, member, 0, until, now, pauseAudit("alice", "pause-only")); !errors.Is(err, ErrNotFound) {
			t.Fatalf("upload-only task member=%q: got %v, want ErrNotFound", member, err)
		}
	}

	// Non-upload invalid rows still make the digest fail closed.
	badCap := strings.Repeat("3", 64)
	pauseIntent(t, s, AttemptIntent{RequestID: "ok-2", UserID: "alice", Capability: "model:a", SessionSource: "header", SessionKeyHash: badCap})
	pauseIntent(t, s, AttemptIntent{RequestID: "bad-cap", UserID: "alice", Capability: "", SessionSource: "header", SessionKeyHash: badCap})
	if _, err := s.ChangeSessionPause(ctx, badCap, "alice", 0, until, now, pauseAudit("alice", "pause-bad")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty capability row must stay rejected: %v", err)
	}
}

func TestSessionPauseChecksModelUploadScope(t *testing.T) {
	s := pauseStore(t, "")
	now := time.Now().UTC()
	service := PrincipalKindService
	for i, tc := range []AttemptIntent{
		{RequestID: "other-user", UserID: "bob", SessionSource: "header"},
		{RequestID: "other-kind", UserID: "alice", PrincipalKind: &service, SessionSource: "header"},
		{RequestID: "other-source", UserID: "alice", SessionSource: "client_native"},
		{RequestID: "", UserID: "alice", SessionSource: "header"},
	} {
		hash := fmt.Sprintf("%064x", i)
		pauseIntent(t, s, AttemptIntent{RequestID: "ok-" + tc.RequestID, UserID: "alice", Capability: "model:a", SessionSource: "header", SessionKeyHash: hash})
		tc.Capability, tc.SessionKeyHash = "model:", hash
		pauseIntent(t, s, tc)
		for _, member := range []string{"alice", ""} {
			if _, err := s.ChangeSessionPause(t.Context(), hash, member, 0, now.Add(time.Hour), now, pauseAudit("alice", "pause")); !errors.Is(err, ErrNotFound) {
				t.Fatalf("inconsistent upload %q member=%q: got %v, want ErrNotFound", tc.RequestID, member, err)
			}
		}
	}
}
