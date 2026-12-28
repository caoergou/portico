package meter

import (
	"context"
	"testing"
	"time"
)

// EachPersonal returns one member's own rows in the window and no provider tests.
func TestEachPersonalKeepsToOneMemberAndWindow(t *testing.T) {
	l := New()
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 1, 0)
	for _, r := range []Row{
		{Time: from, User: "bob", RequestID: "in-1", Capability: "model:m", Status: "denied"},
		{Time: to.Add(-time.Second), User: "bob", RequestID: "in-2", Capability: "model:m", Status: "denied"},
		{Time: from.Add(-time.Second), User: "bob", RequestID: "before", Capability: "model:m", Status: "denied"},
		{Time: to, User: "bob", RequestID: "after", Capability: "model:m", Status: "denied"},
		{Time: from, User: "alice", RequestID: "other", Capability: "model:m", Status: "denied"},
		{Time: from, User: "bob", RequestID: "probe", Capability: ProbeCapability + "x", Status: "ok"},
	} {
		if err := l.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	if err := l.EachPersonal(context.Background(), "bob", from, to, func(r Row) { got = append(got, r.RequestID) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != "in-1" || got[1] != "in-2" {
		t.Fatalf("rows = %v, want [in-1 in-2]", got)
	}
}
