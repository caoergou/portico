package quota

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
)

// The hold of a request keeps its member, also when the row appeared after it was
// looked up.
func TestHoldKeepsItsMember(t *testing.T) {
	check := func(t *testing.T, st *access.SQLiteStore, err error) {
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		now := time.Now()
		put := func(user string, amount int64) error {
			return st.WithTx(t.Context(), func(tx *sql.Tx) error {
				return putHold(t.Context(), tx, "same", user, "USD", amount, now, now.Add(HoldDuration))
			})
		}
		for _, step := range []struct {
			user   string
			amount int64
			want   error
		}{{"bob", 1, nil}, {"fred", 9999, errOwnerChanged}, {"bob", 2, nil}, {"bob", 2, nil}} {
			if err := put(step.user, step.amount); !errors.Is(err, step.want) {
				t.Errorf("%s puts %d: %v, want %v", step.user, step.amount, err, step.want)
			}
		}
		var user string
		var amount int64
		if err := st.DB().QueryRow(`SELECT user_id, amount FROM quota_reservations`).Scan(&user, &amount); err != nil || user != "bob" || amount != 2 {
			t.Errorf("the hold is %d of %s, %v", amount, user, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		st, err := access.OpenSQLiteStore(t.TempDir())
		check(t, st, err)
	})
	t.Run("postgres", func(t *testing.T) {
		st, err := access.OpenPostgresStore(t.Context(), postgresQuotaTestDSN(t), db.PGPoolConfig{})
		check(t, st, err)
	})
}

func TestHoldSnapshotAcrossReaders(t *testing.T) {
	check := func(t *testing.T, st *access.SQLiteStore, err error) {
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		ctx, at := t.Context(), time.Now().UTC()
		start, end := Window(at, time.UTC, Daily)
		limits := []Limit{{Layer: "person", Currency: "USD", Period: Daily, Amount: 1_000_000}}
		if err := Reserve(ctx, st, "one", "alice", "CNY", 6_000_000, at, time.UTC, limits, map[string]float64{"CNY": 0.14}); err != nil {
			t.Fatal(err)
		}
		checkHeld := func(want int64) {
			t.Helper()
			// A different process need not even have the old exchange rate.
			members := ReadMembersSpend(ctx, st, at, Calendar{Location: time.UTC}, map[string][]Limit{"alice": limits}, nil)
			m := members["alice"]
			if m.Err != nil || len(m.Spend) != 1 || m.Spend[0].Held == nil || *m.Spend[0].Held != want {
				t.Fatalf("members want %d held: %+v", want, m)
			}
			if err := st.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
				_, key, err := SumKeySpendAndHoldsInTx(ctx, tx, "key", "alice", "", at, "USD", nil)
				if err != nil || key != want {
					t.Errorf("key hold %d, want %d: %v", key, want, err)
				}
				_, group, err := SumMembersWindowSpendAndHoldsInTx(ctx, tx, []string{"alice"}, "", start, end, at, "USD", nil)
				if err != nil || group != want {
					t.Errorf("group hold %d, want %d: %v", group, want, err)
				}
				_, rollup, err := RollupTotals(ctx, tx.SQLTx(), "alice", "USD", "", start, end, at, nil)
				if err != nil || rollup != want {
					t.Errorf("rollup hold %d, want %d: %v", rollup, want, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		checkHeld(840_000)
		if err := Reserve(ctx, st, "one", "alice", "USD", 100, at, time.UTC, limits); err != nil {
			t.Fatal(err)
		}
		checkHeld(100)
		if err := Reserve(ctx, st, "one", "alice", "CNY", 6_000_000, at, time.UTC, limits, map[string]float64{"CNY": 0.10}); err != nil {
			t.Fatal(err)
		}
		checkHeld(600_000)
		if err := Release(ctx, st, "one"); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := st.DB().QueryRow("SELECT COUNT(*) FROM quota_reservation_usd").Scan(&n); err != nil || n != 0 {
			t.Fatalf("snapshot rows after release: %d, %v", n, err)
		}
	}
	t.Run("sqlite", func(t *testing.T) { st, err := access.OpenSQLiteStore(t.TempDir()); check(t, st, err) })
	t.Run("postgres", func(t *testing.T) {
		st, err := access.OpenPostgresStore(t.Context(), postgresQuotaTestDSN(t), db.PGPoolConfig{})
		check(t, st, err)
	})
}
