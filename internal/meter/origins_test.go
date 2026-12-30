package meter

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// A request that is recorded before it is sent keeps its origin when it is
// settled, with and without a database.
func TestSettledAttemptKeepsItsOrigin(t *testing.T) {
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stored, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	for name, l := range map[string]*Ledger{"memory": New(), "SQLite": stored} {
		for _, origin := range []string{OriginClient, OriginTrial, ""} {
			ctx := WithSource(context.Background(), Source{Origin: origin})
			id, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "r-" + origin, UserID: "u", Capability: "model:m", CreatedAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			if err := l.SettleAttempt(context.Background(), AttemptSettlement{ID: id, Status: "ok"}); err != nil {
				t.Fatal(err)
			}
			var outline Row
			var refs []RowRef
			if err := l.EachOutline(context.Background(), UsageFilter{RequestID: "r-" + origin}, func(ref RowRef, r Row) {
				if r.RequestID == "r-"+origin {
					outline, refs = r, append(refs, ref)
				}
			}); err != nil {
				t.Fatal(err)
			}
			rows, err := l.Rows(context.Background(), refs)
			if err == nil {
				err = l.AddSources(context.Background(), rows)
			}
			if err != nil || len(rows) != 1 || outline.Origin != origin || rows[0].Origin != origin {
				t.Errorf("%s: outline %q, rows %+v, %v, want %q", name, outline.Origin, rows, err, origin)
			}
		}
	}
}
