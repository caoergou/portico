package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestReplaceMemberKey(t *testing.T) {
	for _, hours := range []int{0, 1, 24} {
		t.Run(fmt.Sprint(hours), func(t *testing.T) {
			g, h, _ := newMemberKeysTestEnv(t, "selfhost")
			bob := issueSessionCookie(t, g, "bob", time.Hour)
			alice := issueSessionCookie(t, g, "alice", time.Hour)
			cap := int64(125000)
			expires := time.Now().Add(48 * time.Hour).UTC()
			old, k, err := g.Access.CreateScopedKey(t.Context(), "bob", "work", access.ScopedKeyOptions{
				SubBudgetMicros: &cap, SubBudgetCurrency: "CNY", AllowedModels: []string{"mock/*"}, IPAllowlistCIDR: "192.0.2.0/24", ExpiresAt: &expires,
			})
			if err != nil {
				t.Fatal(err)
			}
			request := func(cookie *http.Cookie, bearer, origin string, hours int, want int) *httptest.ResponseRecorder {
				t.Helper()
				payload := fmt.Sprintf(`{"prefix":%q,"grace_hours":%d}`, k.Prefix, hours)
				r := httptest.NewRequest("POST", "/portal/api/keys/"+k.ID+"/replace", strings.NewReader(payload))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Origin", origin)
				if cookie != nil {
					r.AddCookie(cookie)
				}
				if bearer != "" {
					r.Header.Set("Authorization", "Bearer "+bearer)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
					t.Fatalf("replace status %d, want %d with no-store and request ID", w.Code, want)
				}
				return w
			}
			const origin = "https://portal.example.test"
			request(nil, "", origin, hours, 401)
			request(bob, old, origin, hours, 403)
			request(nil, old, origin, hours, 403)
			request(alice, "", origin, hours, 404)
			request(bob, "", "https://other.example.test", hours, 403)
			request(bob, "", origin, -1, 400)
			request(bob, "", origin, 25, 400)
			db := g.Access.SQLiteStore().DB()
			exec := func(q string) {
				t.Helper()
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			check := func(value, ip string, ok bool) {
				t.Helper()
				r := httptest.NewRequest("GET", "/v1/models", nil)
				r.RemoteAddr = ip + ":1234"
				r.Header.Set("Authorization", "Bearer "+value)
				p, err := g.Access.AuthenticateRequest(r)
				if (err == nil) != ok {
					t.Fatalf("unexpected authentication result, want success %v", ok)
				}
				if ok && (p.KeyID != k.ID || p.KeyName != k.Name || p.KeySubBudgetMicros == nil || *p.KeySubBudgetMicros != cap || p.KeySubBudgetCurrency != "CNY" || !slices.Equal(p.KeyAllowedModels, k.AllowedModels)) {
					t.Fatal("key identity or scope changed")
				}
			}
			const ip = "192.0.2.9"
			exec(`CREATE TRIGGER reject_create BEFORE INSERT ON audit_events WHEN NEW.action='person.key.create' BEGIN SELECT RAISE(ABORT, 'simulated audit failure'); END`)
			request(bob, "", origin, hours, 500)
			check(old, ip, true)
			exec("DROP TRIGGER reject_create")
			w := request(bob, "", origin, hours, 201)
			var got struct {
				Key  string `json:"key"`
				Meta struct {
					ID string `json:"id"`
				} `json:"meta"`
			}
			if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Key == old || !access.ValidateKeyFormat(got.Key) || got.Meta.ID != k.ID {
				t.Fatal("invalid one-time response")
			}
			request(bob, "", origin, hours, 404) // stale prefix
			check(old, ip, hours > 0)
			check(got.Key, ip, true)
			check(got.Key, "198.51.100.1", false)
			keys := g.Access.ListKeys("bob")
			if len(keys) != 1 || keys[0].Prefix == k.Prefix || keys[0].ExpiresAt == nil || !keys[0].ExpiresAt.Equal(expires) || keys[0].IPAllowlistCIDR != k.IPAllowlistCIDR {
				t.Fatal("list lost expiry, IP limit or new prefix")
			}
			events, err := g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetID: "bob"})
			revoke := "person.key.revoke"
			if hours > 0 {
				revoke = "person.key.schedule_revoke"
			}
			if err != nil || len(events) != 3 || events[0].Action != "person.key.create" || events[1].Action != revoke || events[2].Action != "person.key.create" {
				t.Fatal("expected exactly one revocation and one creation after the first key")
			}
			for _, ev := range events[:2] {
				if ev.Actor != "bob" || ev.RequestID != w.Header().Get("X-Tollarch-Request-Id") || !strings.Contains(ev.Summary, k.ID) || strings.Contains(ev.Summary, old) || strings.Contains(ev.Summary, got.Key) {
					t.Fatal("incorrect or unsafe audit details")
				}
			}
			if hours > 0 {
				var until int64
				if err := db.QueryRow("SELECT until_ms FROM api_key_grace WHERE key_id=?", k.ID).Scan(&until); err != nil || time.Until(time.UnixMilli(until).Add(-time.Duration(hours)*time.Hour)).Abs() > time.Minute {
					t.Fatal("wrong grace deadline")
				}
				// The prior secret must not bypass a subsequently tightened restriction.
				exec("UPDATE api_keys SET ip_allowlist_cidr='198.51.100.0/24' WHERE user_id='bob'")
				check(old, ip, false)
				check(got.Key, ip, false)
				exec("UPDATE api_keys SET ip_allowlist_cidr='192.0.2.0/24' WHERE user_id='bob'")
			}
			if hours == 1 {
				exec("UPDATE api_key_grace SET until_ms=0")
				check(old, ip, false)
				check(got.Key, ip, true)
			}
			k.Prefix = keys[0].Prefix
			if hours == 0 {
				exec("UPDATE api_keys SET expires_at='2020-01-01T00:00:00Z' WHERE user_id='bob'")
				request(bob, "", origin, hours, 404)
				check(got.Key, ip, false)
			}
			if ok, err := g.Access.RevokeKey("bob", k.ID); err != nil || !ok {
				t.Fatal("could not revoke")
			}
			check(old, ip, false)
			check(got.Key, ip, false)
			request(bob, "", origin, hours, 404)
		})
	}
}

func TestPostgresReplaceMemberKeyAcrossReplicas(t *testing.T) {
	dsn := postgresTestDSN(t)
	a, b := postgresFixture(t, dsn), postgresFixture(t, dsn)
	old, k, err := a.g.Access.CreateKey("bob", "work")
	if err != nil {
		t.Fatal(err)
	}
	var successes atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			svc := []*access.Service{a.g.Access, b.g.Access}[i%2]
			fresh, err := svc.ReplacePersonalKey(t.Context(), "bob", k.ID, k.Prefix, 1, access.AuditEvent{Actor: "bob", AuthMethod: "oidc_session", RequestID: "rotate"})
			if err == nil && fresh != "" {
				successes.Add(1)
				for _, replica := range []*env{a, b} {
					for _, secret := range []string{old, fresh} {
						if p, err := replica.g.Access.Authenticate(secret); err != nil || p.KeyID != k.ID {
							t.Error("replicas disagree on key identity")
						}
					}
				}
			} else if !errors.Is(err, access.ErrNotFound) || fresh != "" {
				t.Errorf("unexpected stale rotation result: %v", err)
			}
		})
	}
	wg.Wait()
	if successes.Load() != 1 {
		t.Fatalf("got %d successful rotations, want one", successes.Load())
	}
	next := b.g.Access.ListKeys("bob")[0]
	if _, err := b.g.Access.ReplacePersonalKey(t.Context(), "bob", k.ID, next.Prefix, 1, access.AuditEvent{Actor: "bob", AuthMethod: "oidc_session", RequestID: "next"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.g.Access.Authenticate(old); err == nil {
		t.Fatal("rotating twice kept the oldest secret active")
	}
}
