package meter

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestUploadsAreStoredReadAndPruned(t *testing.T) {
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	m := NewUploadMeter(start)
	m.Add(3000, start.Add(time.Second))
	m.Add(200, start.Add(17*time.Second))
	ctx := WithUploadMeter(context.Background(), m)
	// Two attempts of one request share its upload.
	for range 2 {
		if _, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "sent", UserID: "u", Capability: "model:m", CreatedAt: start}); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.Record(Row{Time: start, RequestID: "refused", User: "u", Capability: "model:m", Status: "error", Upload: &Upload{Bytes: 5, MS: 9}}); err != nil {
		t.Fatal(err)
	}
	if err := l.Record(Row{Time: start, RequestID: "old", User: "u", Capability: "model:m", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	read := func() map[string]Upload {
		rows := []Row{{RequestID: "sent"}, {RequestID: "refused"}, {RequestID: "old"}, {RequestID: "sent"}}
		if err := l.AddUploads(context.Background(), rows); err != nil {
			t.Fatal(err)
		}
		if (rows[0].Upload == nil) != (rows[3].Upload == nil) {
			t.Fatal("only one of two rows has the upload")
		}
		out := map[string]Upload{}
		for _, r := range rows {
			if r.Upload != nil {
				out[r.RequestID] = *r.Upload
			}
		}
		return out
	}
	if got := read(); len(got) != 2 || got["sent"] != (Upload{3200, 17000}) || got["refused"] != (Upload{5, 9}) {
		t.Fatalf("uploads %+v", got)
	}
	if err := l.AddUploads(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := l.PruneLedgerEvents(context.Background(), 10, start.AddDate(0, 0, 30)); err != nil {
		t.Fatal(err)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("kept past retention: %+v", got)
	}
}

func TestUploadMeterWithoutABody(t *testing.T) {
	if UploadFrom(context.Background()) != nil || NewUploadMeter(time.Now()).Upload() != nil {
		t.Fatal("an upload without bytes")
	}
	m := NewUploadMeter(time.Now())
	m.Fail(errors.New("cut"), time.Now())
	if m.Upload() == nil || m.Err() == nil {
		t.Fatal("a failure before the first byte is lost")
	}
}
