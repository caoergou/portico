package access

import (
	"context"
	"errors"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestUpdateSettingRejectsMismatchedAuditTarget(t *testing.T) {
	svc := New(&config.Config{})
	if err := svc.UseStore(""); err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	st := svc.SQLiteStore()
	ctx := context.Background()
	update := func(kind, target string, expected int64) (int64, error) {
		return st.UpdateSetting(ctx, "gateway", "catalog_sync", func(int64, func(any) error) (int64, any, AuditEvent, error) {
			return expected, "direct", AuditEvent{Actor: "alice", Action: "proxy.update", TargetKind: kind, TargetID: target}, nil
		})
	}
	for _, key := range [][2]string{{"other", "catalog_sync"}, {"gateway", "other"}, {"catalog_sync", "gateway"}} {
		if _, err := update(key[0], key[1], 0); err == nil {
			t.Errorf("accepted mismatched audit key %v", key)
		}
	}
	if wm, err := st.ConfigRevisionWatermark(ctx); err != nil || wm != (ConfigRevisionWatermark{}) {
		t.Fatalf("mismatch changed settings: %+v %v", wm, err)
	}
	if rev, err := update("gateway", "catalog_sync", 0); err != nil || rev != 1 {
		t.Fatalf("valid update: %d %v", rev, err)
	}
	if _, err := update("gateway", "catalog_sync", 0); !errors.Is(err, ErrQuotaSettingsConflict) {
		t.Fatalf("stale revision: %v", err)
	}
	if rows, err := st.QueryAuditEvents(ctx, AuditQuery{Action: "proxy.update"}); err != nil || len(rows) != 1 {
		t.Fatalf("expected just one audit: %d %v", len(rows), err)
	}
}
