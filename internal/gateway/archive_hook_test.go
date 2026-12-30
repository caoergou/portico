package gateway

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/plugins/archive"
)

func TestGatewayOptInArchiveDisabledByDefaultAndIsolatedWhenEnabled(t *testing.T) {
	base := t.TempDir()
	arcDir := filepath.Join(base, "arc-vol")
	ledger := meter.New()
	defer ledger.Close()

	// 1. Default config leaves g.Archive == nil (INV-08 off by default).
	defaultGw := New(&config.Config{}, nil, ledger, catalog.New())
	if defaultGw.Archive != nil {
		t.Fatal("expected Archive plugin to be nil by default")
	}

	// 2. Opt-in config wires admission & completion and enforces principal-scoped Reader queries.
	cfg := &config.Config{
		Users: map[string]config.User{
			"alice": {Groups: []string{"eng"}},
			"bob":   {Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"eng": {Allow: []string{"tool:mock"}},
		},
		Archive: &config.ArchiveConfig{
			Enabled:     true,
			Dir:         arcDir,
			DefaultTier: "best_effort",
		},
	}
	gw := New(cfg, []*manifest.Manifest{{ID: "mock", Kind: manifest.KindTool}}, ledger, catalog.New())
	if gw.Archive == nil {
		t.Fatal("expected Archive plugin to be wired when Archive.Enabled is true")
	}
	alice := &access.Principal{User: "alice", Groups: []string{"eng"}, KeyID: "key-alice"}
	call, err := gw.beginCall(context.Background(), alice, "tool:mock", "mock", "cli", 0, false)
	if err != nil {
		t.Fatalf("beginCall: %v", err)
	}
	gw.finish(context.Background(), call, &manifest.Manifest{ID: "mock", Kind: manifest.KindTool}, "mock", nil, nil)
	gw.Bus.Wait()

	reader := archive.NewReader(arcDir)
	aliceRecs, err := reader.Query(archive.Query{Principal: "alice"})
	if err != nil || len(aliceRecs) != 1 || aliceRecs[0].RequestID != call.RequestID {
		t.Fatalf("expected 1 archived record for alice, got %+v (err=%v)", aliceRecs, err)
	}
	bobRecs, err := reader.Query(archive.Query{Principal: "bob"})
	if err != nil || len(bobRecs) != 0 {
		t.Fatalf("expected 0 archived records for bob, got %+v (err=%v)", bobRecs, err)
	}
}
