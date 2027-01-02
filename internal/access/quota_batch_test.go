package access

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

func TestQuotaSettingsBatch(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Seed 250 quota_settings rows to cross quotaBatchChunkSize (200).
	const total = 250
	if err := st.WithQuotaTx(ctx, func(tx QuotaTx) error {
		for i := range total {
			target := fmt.Sprintf("g-%03d", i)
			ev := AuditEvent{
				RequestID:  fmt.Sprintf("req-%03d", i),
				Actor:      "alice",
				AuthMethod: "session",
				Action:     "limits.update",
				TargetKind: "group",
				TargetID:   target,
			}
			if _, err := tx.WriteSetting(ctx, 0, map[string]int{"idx": i}, ev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed settings: %v", err)
	}

	keys := make([]QuotaSettingKey, 0, total+4)
	for i := range total {
		keys = append(keys, QuotaSettingKey{Kind: "group", Target: fmt.Sprintf("g-%03d", i)})
	}
	// Include duplicates, missing key, and _watermark (must be skipped).
	keys = append(keys,
		QuotaSettingKey{Kind: "group", Target: "g-000"},
		QuotaSettingKey{Kind: "group", Target: "g-249"},
		QuotaSettingKey{Kind: "group", Target: "missing"},
		QuotaSettingKey{Kind: configWatermarkKind, Target: ""},
	)

	if err := st.WithQuotaRead(ctx, func(tx QuotaTx) error {
		empty, err := tx.ReadSettings(ctx, nil)
		if err != nil || len(empty) != 0 {
			return fmt.Errorf("empty ReadSettings = (%+v, %v)", empty, err)
		}
		onlyWM, err := tx.ReadSettings(ctx, []QuotaSettingKey{{Kind: configWatermarkKind, Target: ""}})
		if err != nil || len(onlyWM) != 0 {
			return fmt.Errorf("watermark ReadSettings = (%+v, %v)", onlyWM, err)
		}
		got, err := tx.ReadSettings(ctx, keys)
		if err != nil {
			return err
		}
		if len(got) != total {
			return fmt.Errorf("got %d rows, want %d", len(got), total)
		}
		for i := range total {
			k := QuotaSettingKey{Kind: "group", Target: fmt.Sprintf("g-%03d", i)}
			row, ok := got[k]
			if !ok || row.Revision != 1 {
				return fmt.Errorf("key %+v row=%+v ok=%v", k, row, ok)
			}
			var decoded map[string]int
			if err := json.Unmarshal([]byte(row.Raw), &decoded); err != nil || decoded["idx"] != i {
				return fmt.Errorf("key %+v raw=%q err=%v", k, row.Raw, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestReadEnabledGroupSharedPoolsBatchAndCache(t *testing.T) {
	ctx := context.Background()
	st, err := OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	// Seed 215 enabled groups to cross quotaBatchChunkSize (200), plus disabled and zero-amount groups.
	const enabledCount = 215
	for i := range enabledCount {
		id := fmt.Sprintf("pool-%03d", i)
		if err := st.UpsertGroupSharedPool(ctx, GroupSharedPool{
			GroupID:                 id,
			Name:                    "Pool " + id,
			SharedPoolEnabled:       true,
			SharedPoolMonthlyMicros: int64(i + 1),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range []GroupSharedPool{
		{GroupID: "disabled", Name: "Disabled", SharedPoolEnabled: false, SharedPoolMonthlyMicros: 500},
		{GroupID: "zero", Name: "Zero", SharedPoolEnabled: true, SharedPoolMonthlyMicros: 0},
	} {
		if err := st.UpsertGroupSharedPool(ctx, g); err != nil {
			t.Fatal(err)
		}
	}

	// Empty input returns nil without error.
	if err := st.WithQuotaRead(ctx, func(tx QuotaTx) error {
		pools, err := tx.ReadEnabledGroupSharedPools(ctx, []string{"", "   "})
		if err != nil || len(pools) != 0 {
			return fmt.Errorf("empty pools = (%+v, %v)", pools, err)
		}
		// Reverse order with whitespace, duplicates, missing, disabled, and zero-amount groups.
		input := make([]string, 0, enabledCount+6)
		input = append(input, " ", "disabled", "zero", "missing", " pool-214 ", "pool-214")
		for i := enabledCount - 2; i >= 0; i-- {
			input = append(input, fmt.Sprintf("pool-%03d", i))
		}
		first, err := tx.ReadEnabledGroupSharedPools(ctx, input)
		if err != nil {
			return err
		}
		if len(first) != enabledCount {
			return fmt.Errorf("got %d pools, want %d", len(first), enabledCount)
		}
		if first[0].GroupID != "pool-214" || first[enabledCount-1].GroupID != "pool-000" {
			return fmt.Errorf("order not preserved: first=%s last=%s", first[0].GroupID, first[enabledCount-1].GroupID)
		}
		// Mutating returned slice must not corrupt tx-local cache.
		origName := first[0].Name
		first[0].Name = "MUTATED"
		second, err := tx.ReadEnabledGroupSharedPools(ctx, input)
		if err != nil {
			return err
		}
		if len(second) != enabledCount || second[0].Name != origName {
			return fmt.Errorf("cache corrupted: second[0].Name=%q want %q", second[0].Name, origName)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Verify caching on WithReservationTx as well (clone isolation).
	p := &Principal{User: "bob", Groups: []string{"pool-001", "pool-002"}}
	if err := st.WithReservationTx(ctx, p, func(ctx context.Context, tx QuotaTx) error {
		first, err := tx.ReadEnabledGroupSharedPools(ctx, p.Groups)
		if err != nil || len(first) != 2 || first[0].GroupID != "pool-001" || first[1].GroupID != "pool-002" {
			return fmt.Errorf("reservation first=(%+v, %v)", first, err)
		}
		first[0].Name = "MUTATED"
		second, err := tx.ReadEnabledGroupSharedPools(ctx, p.Groups)
		if err != nil || len(second) != 2 || second[0].Name != "Pool pool-001" {
			return fmt.Errorf("reservation cache corrupted: (%+v, %v)", second, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
