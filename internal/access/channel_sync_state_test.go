package access

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func syncStateTestChannel(id string) ChannelRecord {
	return ChannelRecord{
		ID: id, ProviderID: "qwen", Name: "Bailian team", BaseURL: "https://ws.cn-beijing.maas.aliyuncs.com/compatible-mode/v1",
		Revision: 3, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		Deployments: []DeploymentRecord{{
			ID: id + "-chat", ChannelID: id, Name: "Qwen Plus", Protocol: "openai-chat",
			PublicModel: "qwen-plus", UpstreamModel: "qwen-plus", Enabled: true, Revision: 1,
		}},
	}
}

func TestChannelSyncColumnsRoundTripAndDefaults(t *testing.T) {
	store, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()

	rec := syncStateTestChannel("conn-roundtrip")
	rec.DefaultGroups = []string{"eng", "design"}
	rec.AutoSync = true
	state := `{"last_synced_at":"2026-12-10T02:00:00Z","upstream":[{"id":"qwen-plus","status":"configured"}]}`
	rec.SyncStateJSON = &state
	if err := store.UpsertChannel(ctx, rec); err != nil {
		t.Fatal(err)
	}

	bare := syncStateTestChannel("conn-bare")
	if err := store.UpsertChannel(ctx, bare); err != nil {
		t.Fatal(err)
	}

	got, err := store.ListChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]ChannelRecord{}
	for _, c := range got {
		byID[c.ID] = c
	}
	rt := byID["conn-roundtrip"]
	if len(rt.DefaultGroups) != 2 || rt.DefaultGroups[0] != "eng" || rt.DefaultGroups[1] != "design" {
		t.Fatalf("default groups did not round trip: %#v", rt.DefaultGroups)
	}
	if !rt.AutoSync || rt.SyncStateJSON == nil || *rt.SyncStateJSON != state {
		t.Fatalf("sync metadata did not round trip: autosync=%t state=%v", rt.AutoSync, rt.SyncStateJSON)
	}
	bareGot := byID["conn-bare"]
	if bareGot.DefaultGroups == nil || len(bareGot.DefaultGroups) != 0 {
		t.Fatalf("omitted default groups must persist as an empty list, got %#v", bareGot.DefaultGroups)
	}
	if bareGot.AutoSync {
		t.Fatal("omitted auto_sync must persist as false when the record says false")
	}
	if bareGot.SyncStateJSON != nil {
		t.Fatal("omitted sync state must stay unknown (nil), not an empty object")
	}
}

func TestUpdateChannelSyncStateCASAndAtomicAudit(t *testing.T) {
	store, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	rec := syncStateTestChannel("conn-cas")
	if err := store.UpsertChannel(ctx, rec); err != nil {
		t.Fatal(err)
	}
	state := `{"last_synced_at":"2026-12-10T03:00:00Z","upstream":[]}`
	ev := AuditEvent{
		RequestID: "req-sync-1", Actor: "admin", AuthMethod: "oidc_session",
		Action: "connection.sync", TargetKind: "connection", TargetID: "conn-cas",
		ChangedFields: []string{"sync_state"}, Summary: "synced upstream directory", CreatedAt: time.Now().UTC(),
	}

	applied, err := store.UpdateChannelSyncState(ctx, "conn-cas", 99, &state, ev)
	if err != nil || applied {
		t.Fatalf("stale revision must write nothing: applied=%t err=%v", applied, err)
	}
	got, err := store.ListChannels(ctx)
	if err != nil || len(got) != 1 || got[0].SyncStateJSON != nil {
		t.Fatalf("stale write leaked state: %#v %v", got, err)
	}
	events, err := store.QueryAuditEvents(ctx, AuditQuery{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 10})
	if err != nil || len(events) != 0 {
		t.Fatalf("stale write must leave no audit: %d %v", len(events), err)
	}

	applied, err = store.UpdateChannelSyncState(ctx, "conn-cas", 3, &state, ev)
	if err != nil || !applied {
		t.Fatalf("current revision must apply: applied=%t err=%v", applied, err)
	}
	got, err = store.ListChannels(ctx)
	if err != nil || len(got) != 1 || got[0].SyncStateJSON == nil || *got[0].SyncStateJSON != state {
		t.Fatalf("sync state not persisted: %#v %v", got, err)
	}
	if got[0].Revision != 3 {
		t.Fatalf("directory refresh must not advance the configuration revision: %d", got[0].Revision)
	}
	if len(got[0].Deployments) != 1 || !got[0].Deployments[0].Enabled {
		t.Fatal("directory refresh must not touch deployments")
	}
	events, err = store.QueryAuditEvents(ctx, AuditQuery{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 10})
	if err != nil || len(events) != 1 || events[0].Action != "connection.sync" {
		t.Fatalf("expected exactly one connection.sync audit: %#v %v", events, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(*got[0].SyncStateJSON), &payload); err != nil {
		t.Fatalf("persisted sync state is not valid JSON: %v", err)
	}
}

func TestProviderSnapshotCAS(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, svc *Service) {
		s := svc.SQLiteStore()
		ctx := t.Context()
		c := syncStateTestChannel("snapshot")
		if err := s.UpsertChannel(ctx, c); err != nil {
			t.Fatal(err)
		}
		first, second := "{}", `{"changes":[]}`
		for i, tc := range []struct {
			before, after *string
			want          bool
		}{
			{nil, &first, true}, {nil, &second, false}, {&first, &second, true}, {&first, &first, false},
		} {
			ev := AuditEvent{Actor: "admin", Action: "connection.sync", TargetKind: "connection", TargetID: c.ID, CreatedAt: time.Now().UTC()}
			ok, err := s.UpdateChannelSyncState(ctx, c.ID, c.Revision, tc.after, ev, tc.before)
			if err != nil || ok != tc.want {
				t.Fatalf("step %d: applied %t: %v", i, ok, err)
			}
		}
		events, err := s.QueryAuditEvents(ctx, AuditQuery{Action: "connection.sync", Limit: 10})
		if err != nil || len(events) != 2 {
			t.Fatalf("audits %d: %v", len(events), err)
		}
	})
}
