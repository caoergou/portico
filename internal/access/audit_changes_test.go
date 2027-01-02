package access

import (
	"reflect"
	"strings"
	"testing"
)

func TestAuditDetailKeepsOldRowsAndRoundTrips(t *testing.T) {
	for _, old := range []string{"", "enabled=true monthly=200000000", "tollarch-audit/1 not json"} {
		ev := AuditEvent{Summary: old}
		decodeAuditSummary(&ev)
		if ev.Summary != old || ev.Changes != nil || ev.TargetName != "" {
			t.Fatalf("an older row changed: %+v", ev)
		}
		if stored, err := encodeAuditSummary(AuditEvent{Summary: old}); err != nil || stored != old {
			t.Fatalf("a plain row gained structure: %q %v", stored, err)
		}
	}
	want := AuditEvent{Summary: "sync", TargetName: "East", Failure: "timed_out", MoreChanges: 2,
		Changes: []AuditChange{{Subject: "r1", Field: "enabled", From: "true", To: "false"}, {Field: "api_key", Replaced: true}}}
	stored, err := encodeAuditSummary(want)
	if err != nil {
		t.Fatal(err)
	}
	got := AuditEvent{Summary: stored}
	decodeAuditSummary(&got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAuditChangesSkipEqualValuesAndStayBounded(t *testing.T) {
	var c AuditChanges
	c.Add("", "name", "same", "same")
	if len(c.List) != 0 {
		t.Fatalf("an unchanged field was recorded: %+v", c.List)
	}
	for i := range maxAuditChanges + 3 {
		c.Add("r", "name", "", strings.Repeat("x", i+1))
	}
	if len(c.List) != maxAuditChanges || c.More != 3 || !reflect.DeepEqual(c.Fields(), []string{"name"}) {
		t.Fatalf("list=%d more=%d fields=%v", len(c.List), c.More, c.Fields())
	}
}
