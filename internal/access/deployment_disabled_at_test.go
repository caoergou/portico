package access

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

func deploymentByID(t *testing.T, channels []ChannelRecord, channelID, deploymentID string) DeploymentRecord {
	t.Helper()
	for _, ch := range channels {
		if ch.ID != channelID {
			continue
		}
		for _, d := range ch.Deployments {
			if d.ID == deploymentID {
				return d
			}
		}
	}
	t.Fatalf("deployment %s/%s not found", channelID, deploymentID)
	return DeploymentRecord{}
}

func TestDeploymentDisabledAtPersistsAndClears(t *testing.T) {
	dir := t.TempDir()
	store, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	ctx := context.Background()
	t1 := time.Date(2026, 12, 31, 17, 20, 0, 123456789, time.UTC)
	base := func(id, model string, enabled bool, at *time.Time) DeploymentRecord {
		return DeploymentRecord{
			ID: id, ChannelID: "ch-disabled-at", Name: model, Protocol: "openai-chat",
			PublicModel: model, UpstreamModel: model, Enabled: enabled, DisabledAt: at,
			Revision: 1, CreatedAt: t1, UpdatedAt: t1,
		}
	}
	rec := ChannelRecord{
		ID: "ch-disabled-at", ProviderID: "custom-relay", Name: "Disabled at", BaseURL: "https://relay.example.test/v1",
		Proxy: "direct", Revision: 1, CreatedAt: t1, UpdatedAt: t1,
		Deployments: []DeploymentRecord{
			base("off", "m-off", false, &t1),
			base("on", "m-on", true, &t1),
			base("unknown", "m-unknown", false, nil),
		},
	}
	if err := store.UpsertChannel(ctx, rec); err != nil {
		t.Fatalf("UpsertChannel: %v", err)
	}
	list := func() []ChannelRecord {
		t.Helper()
		got, err := store.ListChannels(ctx)
		if err != nil {
			t.Fatalf("ListChannels: %v", err)
		}
		return got
	}
	got := deploymentByID(t, list(), rec.ID, "off")
	if got.DisabledAt == nil || !got.DisabledAt.Equal(t1) {
		t.Fatalf("disabled route time = %v, want %v", got.DisabledAt, t1)
	}
	if got := deploymentByID(t, list(), rec.ID, "on"); got.DisabledAt != nil {
		t.Fatalf("enabled route kept a disable time: %v", got.DisabledAt)
	}
	if got := deploymentByID(t, list(), rec.ID, "unknown"); got.DisabledAt != nil {
		t.Fatalf("disabled route without a time got one: %v", got.DisabledAt)
	}

	// A later write of an already disabled route without a time keeps the saved one.
	rec.Deployments[0].Name, rec.Deployments[0].DisabledAt = "renamed", nil
	if err := store.UpsertChannel(ctx, rec); err != nil {
		t.Fatalf("UpsertChannel without time: %v", err)
	}
	if got := deploymentByID(t, list(), rec.ID, "off"); got.DisabledAt == nil || !got.DisabledAt.Equal(t1) {
		t.Fatalf("saved disable time was lost: %v", got.DisabledAt)
	}

	// Enabling clears the time; disabling again records the new time.
	rec.Deployments[0].Enabled, rec.Deployments[0].DisabledAt = true, nil
	if err := store.UpsertChannel(ctx, rec); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if got := deploymentByID(t, list(), rec.ID, "off"); got.DisabledAt != nil {
		t.Fatalf("enabled route kept its disable time: %v", got.DisabledAt)
	}
	t2 := t1.Add(3 * time.Hour)
	rec.Deployments[0].Enabled, rec.Deployments[0].DisabledAt = false, &t2
	if err := store.UpsertChannel(ctx, rec); err != nil {
		t.Fatalf("disable again: %v", err)
	}
	if got := deploymentByID(t, list(), rec.ID, "off"); got.DisabledAt == nil || !got.DisabledAt.Equal(t2) {
		t.Fatalf("new disable time = %v, want %v", got.DisabledAt, t2)
	}

	// A database from before this table existed gets it when opened again.
	if _, err := store.DB().Exec(`DROP TABLE deployments_disabled_at`); err != nil {
		t.Fatalf("drop side table: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	reopened, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer reopened.Close()
	if got := deploymentByID(t, listFrom(t, reopened), rec.ID, "off"); got.DisabledAt != nil {
		t.Fatalf("route after upgrading without the side table: %v", got.DisabledAt)
	}
	rec.Deployments[0].DisabledAt = &t2
	if err := reopened.UpsertChannel(ctx, rec); err != nil {
		t.Fatalf("disable after reopen: %v", err)
	}
	if got := deploymentByID(t, listFrom(t, reopened), rec.ID, "off"); got.DisabledAt == nil || !got.DisabledAt.Equal(t2) {
		t.Fatalf("disable time after reopen = %v, want %v", got.DisabledAt, t2)
	}
}

func listFrom(t *testing.T, s *SQLiteStore) []ChannelRecord {
	t.Helper()
	rows, err := s.ListChannels(context.Background())
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	return rows
}

func TestDeploymentDisabledAtSchemaSharedAcrossDialects(t *testing.T) {
	for _, dialect := range []db.Dialect{db.DialectSQLite, db.DialectPostgres} {
		found := false
		for _, stmt := range schemaDomainDDL(dialect) {
			if strings.Contains(stmt, "deployments_disabled_at") && strings.Contains(stmt, "disabled_at TEXT NOT NULL") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s schema does not create deployments_disabled_at", dialect)
		}
	}
}
