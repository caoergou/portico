package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/hooks"
)

func TestManagedModelRecheckWritesKeyTelemetryOnce(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failover    bool
		narrowCIDR  bool
		wantStatus  int
		wantStandby int32
	}{
		{name: "primary succeeds", wantStatus: http.StatusOK},
		{name: "standby succeeds", failover: true, wantStatus: http.StatusOK, wantStandby: 1},
		{name: "CIDR narrowed before standby", failover: true, narrowCIDR: true, wantStatus: http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			attachTempSQLiteStore(t, e, false)
			key, meta, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "test", access.ScopedKeyOptions{
				IPAllowlistCIDR: "192.0.2.0/24",
			})
			if err != nil {
				t.Fatal(err)
			}
			db := e.g.Access.SQLiteStore().DB()
			// Count committed key updates. Each telemetry transaction updates
			// last_used_at once, even if the new timestamp equals the old one.
			if _, err := db.Exec(`
				CREATE TABLE key_telemetry_updates (key_id TEXT NOT NULL);
				CREATE TRIGGER count_key_telemetry AFTER UPDATE OF last_used_at ON api_keys
				BEGIN
					INSERT INTO key_telemetry_updates VALUES (NEW.id);
				END;
			`); err != nil {
				t.Fatal(err)
			}
			checkUpdates := func(stage string) {
				if err := e.g.Access.FlushKeyUse(context.Background()); err != nil {
					t.Errorf("%s: flush key telemetry: %v", stage, err)
					return
				}
				var n int
				if err := db.QueryRow(`SELECT count(*) FROM key_telemetry_updates WHERE key_id = ?`, meta.ID).Scan(&n); err != nil {
					t.Errorf("%s: read telemetry count: %v", stage, err)
					return
				}
				t.Logf("%s: %d cumulative telemetry updates", stage, n)
				if n != 1 {
					t.Errorf("%s: got %d telemetry updates, want 1", stage, n)
				}
			}
			_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
				checkUpdates("at primary")
				if !tc.failover {
					poolReply(chatAPI)(w, r)
					return
				}
				if tc.narrowCIDR {
					if _, err := db.Exec(`UPDATE api_keys SET ip_allowlist_cidr = ? WHERE id = ?`, "198.51.100.0/24", meta.ID); err != nil {
						t.Error(err)
					}
				}
				w.WriteHeader(http.StatusTooManyRequests)
			})
			_, standby := addPoolDeployment(t, e, "b", chatAPI, 5, func(w http.ResponseWriter, r *http.Request) {
				checkUpdates("at standby")
				poolReply(chatAPI)(w, r)
			})
			e.g.Bus.On(hooks.QuotaReserve, "test/count-key-telemetry", 0, func(context.Context, any) (any, error) {
				checkUpdates("at quota reservation")
				return nil, nil
			})

			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(poolChat))
			req.RemoteAddr = "192.0.2.10:12345"
			req.Header.Set("Authorization", "Bearer "+key)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "curl/8.5.0")
			rec := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(rec, req)
			e.g.Bus.Wait()
			if rec.Code != tc.wantStatus || primary.Load() != 1 || standby.Load() != tc.wantStandby {
				t.Errorf("HTTP %d, primary/standby hits %d/%d, want %d and 1/%d: %s",
					rec.Code, primary.Load(), standby.Load(), tc.wantStatus, tc.wantStandby, rec.Body)
			}
			checkUpdates("after request")

			var usedAt, ip, ua, client string
			if err := db.QueryRow(`
				SELECT k.last_used_at, k.last_used_ip, k.last_used_ua, c.last_client
				FROM api_keys k JOIN api_key_clients c ON c.key_id = k.id WHERE k.id = ?
			`, meta.ID).Scan(&usedAt, &ip, &ua, &client); err != nil {
				t.Fatal(err)
			}
			if usedAt == "" || ip != "192.0.2.10" || ua != "curl" || client != "curl" {
				t.Errorf("entry telemetry: used at %q, IP %q, user agent %q, client %q", usedAt, ip, ua, client)
			}
		})
	}
}
