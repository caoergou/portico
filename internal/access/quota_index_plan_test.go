package access

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/quota/hold"
)

var quotaIndexes = []string{"idx_api_keys_service_user", "idx_ledger_events_key_created", "idx_quota_reservations_expires", "idx_quota_released_released"}

func queryPlan(t *testing.T, st *SQLiteStore, query string, args ...any) string {
	t.Helper()
	rows, err := st.DB().Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(plan, "; ")
}

// Every reservation runs these while it holds the write lock.
func TestReservationQueriesUseIndexes(t *testing.T) {
	st, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	plan := queryPlan(t, st, hold.UnplacedSQL, "a", "b", "a", "b", "c")
	for _, idx := range []string{"idx_api_keys_service_user", "idx_ledger_events_user_created", "idx_quota_reservations_user"} {
		if !strings.Contains(plan, idx) {
			t.Errorf("missing %s: %s", idx, plan)
		}
	}
	t.Run("postgres", func(t *testing.T) {
		dsn := postgresAccessTestDSN(t)
		svc := New(readOnlyTestConfig())
		defer svc.Close()
		for start := range 2 {
			if err := svc.UseStore(dsn); err != nil {
				t.Fatal(err)
			}
			db := svc.SQLiteStore()
			if start == 0 {
				if _, err := db.DB().Exec("DROP INDEX idx_api_keys_service_user"); err != nil {
					t.Fatal(err)
				}
			}
		}
		st := svc.SQLiteStore()
		if _, err := st.DB().Exec(`
 INSERT INTO api_keys(id,user_id,key_hash,created_at) SELECT i::text,i::text,i::text,'a' FROM generate_series(1,5000) i;
 INSERT INTO ledger_events(id,request_id,user_id,created_at,status,microdollars,price_source)
 SELECT id,id,user_id,'a','ok',10,'rate_card' FROM api_keys;
 INSERT INTO quota_reservations(request_id,user_id,created_at,expires_at,amount,currency)
 SELECT id,user_id,'a','d',1,'USD' FROM api_keys;
 UPDATE api_keys SET principal_kind='service' WHERE id='1';
 ANALYZE api_keys; ANALYZE ledger_events; ANALYZE quota_reservations`); err != nil {
			t.Fatal(err)
		}
		rows, err := st.DB().Query("EXPLAIN "+st.rebind(hold.UnplacedSQL), "a", "b", "a", "b", "c")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan string
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan += line + "\n"
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		t.Log(plan)
		for _, idx := range []string{"idx_api_keys_service_user", "idx_ledger_events_user_created", "idx_quota_reservations_user"} {
			if !strings.Contains(plan, idx) {
				t.Errorf("missing %s: %s", idx, plan)
			}
		}
	})
	for _, tc := range []struct{ name, query, want string }{
		{"expired holds", hold.DeleteExpired, "idx_quota_reservations_expires (expires_at<?)"},
		{"old releases", `DELETE FROM quota_released WHERE released_at <= ?`, "idx_quota_released_released (released_at<?)"},
	} {
		plan := queryPlan(t, st, tc.query, "x")
		t.Logf("%s: %s", tc.name, plan)
		if !strings.Contains(plan, tc.want) || strings.Contains(plan, "SCAN") {
			t.Errorf("%s: plan %q, want %q", tc.name, plan, tc.want)
		}
	}
}

// A database from before these indexes gets them at the next start.
func TestExistingDatabaseGetsQuotaIndexes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tollarch.db")
	for start := range 3 {
		st, err := OpenSQLiteStore(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range append(slices.Clone(quotaIndexes), "idx_ledger_events_status") {
			var n int
			if err := st.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_schema WHERE type='index' AND name=?`, name).Scan(&n); err != nil || n != 1 {
				t.Errorf("start %d: index %s: %d, %v", start, name, n, err)
			}
			if start == 0 && slices.Contains(quotaIndexes, name) {
				if _, err := st.DB().Exec("DROP INDEX " + name); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Several shared limits read the people once, and the next request reads them again.
func TestSharedLimitMembersAreReadOncePerTransaction(t *testing.T) {
	ctx := context.Background()
	s := openIdentityTestStore(t, identitySyncConfig(), filepath.Join(t.TempDir(), "tollarch.db"))
	if _, err := s.SyncOIDCIdentity(ctx, "erin", "", "", nil, []string{"employee", "project"}, "r"); err != nil {
		t.Fatal(err)
	}
	resolve := func(want map[string][]string) {
		t.Helper()
		if err := s.QuotaRepo().WithQuotaTx(ctx, func(tx QuotaTx) error {
			var first map[string]membership
			for _, group := range []string{"staff", "pilot"} {
				got, err := tx.ResolveGroupMemberIDs(ctx, group, "")
				if err != nil {
					return err
				}
				if !slices.Equal(got, want[group]) {
					t.Errorf("%s counts %v, want %v", group, got, want[group])
				}
				people := tx.(*sqliteQuotaTx).resolved
				if first == nil {
					first = people
					people["marker"] = membership{manual: []string{"pilot"}}
				} else if _, kept := people["marker"]; !kept {
					t.Error("the second shared limit read everybody again")
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	resolve(map[string][]string{"staff": {"erin"}, "pilot": {"erin", "manual-user", "marker"}})
	if _, err := s.SyncOIDCIdentity(ctx, "erin", "", "", nil, []string{"employee"}, "r"); err != nil {
		t.Fatal(err)
	}
	resolve(map[string][]string{"staff": {"erin"}, "pilot": {"manual-user", "marker"}})
}
