package quota

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/db"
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
