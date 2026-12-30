package main

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

func TestDemoEditedFixedNames(t *testing.T) {
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	ctx, now := t.Context(), demoStarts["before UTC midnight"]
	store, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, h, err := seedDemo(ctx, store, testDemoCatalog(), "http://127.0.0.1:1", now)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.NewWithStore(store)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	if a := h.attempt(h.running, demoModelNamed(h.running.model), demoStepTakes); a.SlotNeeds == nil || *a.SlotNeeds != (meter.SlotNeeds{}) {
		t.Error("synthetic text request has no compatibility evidence")
	}
	// The simulator only knows revision one. A visitor can replace or delete it.
	for name := range demoFixedNames {
		if _, err := store.WriteModelSlot(ctx, access.ModelSlot{Name: name, Revision: 1}, access.AuditEvent{Actor: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	start, end := now, now.Add(6*time.Hour)
	err = h.runTasks(ctx, ledger, store, func() time.Time { return now }, func(d time.Duration) bool {
		now = now.Add(d)
		return now.Before(end)
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := ledger.QueryHistory(ctx, meter.UsageFilter{From: start.Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	other := false
	for _, row := range rows {
		if row.SlotRevision > 0 {
			t.Fatal("simulator still used deleted fixed name", row.RequestedModel)
		}
		if row.UserID == "alex" && row.Status == "ok" {
			other = true
		}
	}
	if !other {
		t.Fatal("other demo callers stopped after a fixed name changed")
	}
}
