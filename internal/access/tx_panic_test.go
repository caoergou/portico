package access

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// A handler that panics inside a transaction must not keep the lock of the store.
func TestPanicInTransactionReleasesTheLock(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		func() {
			defer func() { _ = recover() }()
			_ = s.SQLiteStore().WithTx(t.Context(), func(tx *sql.Tx) error {
				if _, err := tx.Exec(`DELETE FROM tool_pins`); err != nil {
					t.Error(err)
				}
				panic("test")
			})
		}()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := s.CheckPin(ctx, "docs/search", "v1", "v1", time.Now(), time.Now()); err != nil {
			t.Fatalf("the next write: %v", err)
		}
	})
}
