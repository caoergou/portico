package meter

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestRequestEventsSnapshot(t *testing.T) {
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ledger, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	through := time.Now().UTC()
	from := through.Add(-24 * time.Hour)
	for _, r := range []Row{
		{RequestID: "first", Time: from},
		{RequestID: "last", Time: through},
		{RequestID: "old", Time: from.Add(-time.Nanosecond)},
		{RequestID: "future", Time: through.Add(time.Nanosecond)},
	} {
		r.Capability, r.Status = "model:x", "error"
		if err := ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var ids []string
	err = ledger.VisitRequestEvents(ctx, from, through, func(row Row) {
		ids = append(ids, row.RequestID)
		if len(ids) != 1 {
			return
		}
		written := make(chan error, 1)
		go func() {
			written <- ledger.Record(Row{RequestID: "mid", Time: through.Add(-time.Hour), Capability: "model:x", Status: "error"})
		}()
		select {
		case err := <-written:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("reading events blocked a ledger write")
		}
	})
	if err != nil || !slices.Equal(ids, []string{"last", "first"}) {
		t.Fatalf("snapshot returned %q, %v", ids, err)
	}
	ids = nil
	err = ledger.VisitRequestEvents(ctx, from, through, func(row Row) { ids = append(ids, row.RequestID) })
	if err != nil || !slices.Equal(ids, []string{"last", "mid", "first"}) {
		t.Fatalf("next snapshot returned %q, %v", ids, err)
	}
}

func TestRequestEventsCancel(t *testing.T) {
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC()
	for _, store := range []LedgerStore{nil, st} {
		ledger, err := NewWithStore(store)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"a", "b"} {
			if err := ledger.Record(Row{RequestID: id, Time: now, Capability: "model:x", Status: "error"}); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		count := 0
		err = ledger.VisitRequestEvents(ctx, now.Add(-time.Minute), now, func(Row) {
			count++
			cancel()
		})
		cancel()
		if !errors.Is(err, context.Canceled) || count != 1 {
			t.Errorf("store=%T: canceled at first row, visited %d rows, err=%v", store, count, err)
		}
	}
}
