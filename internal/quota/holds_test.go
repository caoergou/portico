package quota_test

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

func releaseHold(st *access.SQLiteStore, user, id string, now time.Time) (quota.Hold, error) {
	var h quota.Hold
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		h, err = quota.ReleaseHoldTx(ctx, tx, user, id, now)
		return err
	})
	return h, err
}

func TestManualReleaseFreesCapacityAndBlocksRehold(t *testing.T) {
	st := storeFor(t)
	at := time.Now()
	lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 10}
	if err := reserve(st, "first", 10, at, time.UTC, lim); err != nil {
		t.Fatal(err)
	}
	if err := reserve(st, "second", 1, at, time.UTC, lim); !errors.Is(err, access.ErrBudget) {
		t.Fatalf("full hold did not block: %v", err)
	}
	if _, err := releaseHold(st, "bob", "first", at); !errors.Is(err, quota.ErrHoldNotFound) {
		t.Fatalf("released another member's hold: %v", err)
	}
	h, err := releaseHold(st, "alice", "first", at)
	if err != nil || h.RequestID != "first" || h.Amount != 10 || h.Currency != "USD" {
		t.Fatalf("release: %+v %v", h, err)
	}
	if err := reserve(st, "second", 10, at, time.UTC, lim); err != nil {
		t.Fatalf("release did not free capacity: %v", err)
	}
	if err := reserve(st, "first", 0, at, time.UTC); !errors.Is(err, quota.ErrReservationReleased) {
		t.Fatalf("released request held again: %v", err)
	}
	if _, err := releaseHold(st, "alice", "first", at); !errors.Is(err, quota.ErrHoldNotFound) {
		t.Fatalf("second release: %v", err)
	}
	spend, err := quota.ReadSpend(ctx, st, "alice", at, quota.Calendar{Location: time.UTC}, []quota.Limit{lim}, nil)
	if err != nil || *spend[0].Held != 10 || *spend[0].Spent != 0 {
		t.Fatalf("totals after release: %+v %v", spend, err)
	}
}

func TestManualReleaseRacingSettlementCountsOnce(t *testing.T) {
	st := storeFor(t)
	at := time.Now()
	lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 1_000_000}
	const rounds, charged = 40, int64(4)
	released := 0
	for i := range rounds {
		id := fmt.Sprintf("race-%d", i)
		if err := reserve(st, id, 10, at, time.UTC, lim); err != nil {
			t.Fatal(err)
		}
		row, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: id, UserID: "alice", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var settleErr, releaseErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			amount := charged
			settleErr = st.SettleAttempt(ctx, access.AttemptSettlement{ID: row, Status: "ok", Currency: "USD", Microdollars: &amount})
		}()
		go func() {
			defer wg.Done()
			_, releaseErr = releaseHold(st, "alice", id, at)
		}()
		wg.Wait()
		if settleErr != nil || (releaseErr != nil && !errors.Is(releaseErr, quota.ErrHoldNotFound)) {
			t.Fatalf("round %d: settle=%v release=%v", i, settleErr, releaseErr)
		}
		if releaseErr == nil {
			released++
		}
		spend, err := quota.ReadSpend(ctx, st, "alice", at, quota.Calendar{Location: time.UTC}, []quota.Limit{lim}, nil)
		if err != nil || spend[0].Spent == nil || *spend[0].Spent != charged*int64(i+1) || *spend[0].Held != 0 {
			t.Fatalf("round %d double counted or left a hold: %+v %v", i, spend, err)
		}
	}
	t.Logf("release won %d of %d races", released, rounds)
}

func TestExpiredReleaseTombstoneIsPrunedOnReserve(t *testing.T) {
	st := storeFor(t)
	at := time.Now()
	old := at.Add(-quota.HoldDuration - time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z")
	recent := at.Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := st.DB().Exec(`INSERT INTO quota_released(request_id,user_id,released_at) VALUES('stale','alice',?),('fresh','alice',?)`, old, recent); err != nil {
		t.Fatal(err)
	}
	if err := reserve(st, "fresh", 1, at, time.UTC); !errors.Is(err, quota.ErrReservationReleased) {
		t.Fatalf("recent tombstone did not block: %v", err)
	}
	if err := reserve(st, "stale", 1, at, time.UTC); err != nil {
		t.Fatalf("expired tombstone still blocks: %v", err)
	}
	var left []string
	rows, err := st.DB().Query(`SELECT request_id FROM quota_released ORDER BY request_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if len(left) != 1 || left[0] != "fresh" {
		t.Fatalf("tombstones after reserve: %v", left)
	}
}
