package meter

import (
	"context"
	"database/sql"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func failedRow(id string) Row {
	return Row{Time: time.Now(), RequestID: id, User: "bob", Capability: "model:x", Status: "error",
		Attempts: []Attempt{{ID: "a-" + id, Status: "error", Exchange: &AttemptExchange{Reply: &WireText{Body: "text of " + id}}}}}
}

func held(t *testing.T, l *Ledger, id string) int {
	t.Helper()
	got, err := l.AttemptExchanges(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

// Without a store the text leaves the memory together with its row.
func TestReplyTextLeavesWithItsEvictedRow(t *testing.T) {
	l := New()
	l.max = 2
	for _, id := range []string{"one", "two"} {
		if err := l.Record(failedRow(id)); err != nil {
			t.Fatal(err)
		}
	}
	if held(t, l, "one") != 1 {
		t.Fatal("the text was not kept")
	}
	if err := l.Record(Row{Time: time.Now(), RequestID: "three", User: "bob", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	if held(t, l, "one") != 0 || held(t, l, "two") != 1 {
		t.Errorf("one %d, two %d", held(t, l, "one"), held(t, l, "two"))
	}
}

type fakeStore struct {
	with func(ctx context.Context) error
}

func (s fakeStore) WithTx(ctx context.Context, _ func(*sql.Tx) error) error { return s.with(ctx) }

func TestAttachingAStoreForgetsTheTextInMemory(t *testing.T) {
	l := New()
	if err := l.Record(failedRow("one")); err != nil {
		t.Fatal(err)
	}
	if err := l.AttachStore(fakeStore{func(context.Context) error { return nil }}); err != nil {
		t.Fatal(err)
	}
	if len(l.exchanges) != 0 {
		t.Error("the text is still in memory")
	}
}

// Writing the text cannot fail a row or hold it up for long, not even when the
// store waits for a lock and ignores the time limit.
func TestReplyTextNeverHoldsUpARow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		l := New()
		l.store = fakeStore{func(context.Context) error {
			if calls.Add(1) == 1 {
				return nil // the row itself
			}
			<-release
			return errors.New("late")
		}}
		start := time.Now()
		if err := l.Record(failedRow("one")); err != nil {
			t.Errorf("the row failed: %v", err)
		}
		if took := time.Since(start); took != exchangeWriteLimit {
			t.Errorf("the row waited %s", took)
		}
		if calls.Load() != 2 || l.WriteError() != nil {
			t.Errorf("%d writes, error %v", calls.Load(), l.WriteError())
		}
		close(release)
	})
}
