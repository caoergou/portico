package access

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

func TestConfigRevisionWatermarkAdvancesOnEveryMutationAndDeletion(t *testing.T) {
	ctx := context.Background()
	cfg := &config.Config{
		Groups: map[string]config.Group{"eng": {}, "design": {}},
	}
	svc := New(cfg)
	dbPath := filepath.Join(t.TempDir(), "watermark.db")
	if err := svc.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	st := svc.SQLiteStore()

	mustAdvance := func(step string, prev ConfigRevisionWatermark, fn func() error) ConfigRevisionWatermark {
		t.Helper()
		if err := fn(); err != nil {
			t.Fatalf("%s failed: %v", step, err)
		}
		cur, err := st.ConfigRevisionWatermark(ctx)
		if err != nil {
			t.Fatalf("%s watermark read failed: %v", step, err)
		}
		if cur == prev || cur.Sequence <= prev.Sequence {
			t.Fatalf("%s did not advance watermark monotonically: prev=%+v cur=%+v", step, prev, cur)
		}
		// A second read without mutations must return the exact same watermark.
		again, err := st.ConfigRevisionWatermark(ctx)
		if err != nil || again != cur {
			t.Fatalf("%s idle watermark drifted: first=%+v second=%+v err=%v", step, cur, again, err)
		}
		return cur
	}

	wm, err := st.ConfigRevisionWatermark(ctx)
	if err != nil || wm != (ConfigRevisionWatermark{}) {
		t.Fatalf("empty DB watermark = %+v, %v", wm, err)
	}

	// 1. Settings: advance one row to rev 5, then write and update a second row at rev 1 -> 2.
	for rev := int64(0); rev < 5; rev++ {
		wm = mustAdvance("quota everyone", wm, func() error {
			_, err := st.UpdateSetting(ctx, "everyone", "everyone", func(cur int64, _ func(any) error) (int64, any, AuditEvent, error) {
				return cur, map[string]any{"n": rev + 1}, AuditEvent{Actor: "alice", Action: "limit.put", TargetKind: "everyone", TargetID: "everyone"}, nil
			})
			return err
		})
	}
	wm = mustAdvance("guardrails rev 1 (< 5)", wm, func() error {
		_, err := st.UpdateSetting(ctx, "guardrails_policy", "default", func(cur int64, _ func(any) error) (int64, any, AuditEvent, error) {
			return cur, map[string]any{"action": "block"}, AuditEvent{Actor: "alice", Action: "guardrail.put", TargetKind: "guardrails_policy", TargetID: "default"}, nil
		})
		return err
	})
	wm = mustAdvance("member_visibility rev 1 (< 5)", wm, func() error {
		_, err := st.UpdateSetting(ctx, "member_visibility", "default", func(cur int64, _ func(any) error) (int64, any, AuditEvent, error) {
			return cur, map[string]any{"show_providers": false}, AuditEvent{Actor: "alice", Action: "visibility.put", TargetKind: "member_visibility", TargetID: "default"}, nil
		})
		return err
	})

	// 2. Providers, proxies, feature probes, and model group policies (create, update, delete).
	chHigh := ChannelRecord{
		ID: "ch-high", Name: "High", BaseURL: "https://api.example.com/v1", Revision: 5,
		Deployments: []DeploymentRecord{{
			ID: "dep-high", ChannelID: "ch-high", Name: "High", Protocol: "openai-chat",
			PublicModel: "m-high", UpstreamModel: "m-high", Enabled: true, Revision: 5,
		}},
	}
	chLow := ChannelRecord{
		ID: "ch-low", Name: "Low", BaseURL: "https://api.example.com/v1", Revision: 1,
		Deployments: []DeploymentRecord{{
			ID: "dep-low", ChannelID: "ch-low", Name: "Low", Protocol: "openai-chat",
			PublicModel: "m-low", UpstreamModel: "m-low", Enabled: true, Revision: 1,
		}},
	}
	px := ProxyRecord{ID: "px-1", Name: "Proxy 1", Scheme: "http", Address: "127.0.0.1:8080", Revision: 1}

	wm = mustAdvance("commit routing create high+low+proxy", wm, func() error {
		return st.CommitRouting(ctx, nil, []ChannelRecord{chHigh, chLow}, nil, []ProxyRecord{px}, nil)
	})
	wm = mustAdvance("commit routing delete lower-rev channel and proxy", wm, func() error {
		return st.CommitRouting(ctx, nil, []ChannelRecord{chHigh}, nil, nil, nil)
	})
	wm = mustAdvance("feature probe blob sync", wm, func() error {
		return st.SyncFeatureProbeBlobs(ctx, map[string]json.RawMessage{"dep-high": json.RawMessage(`[]`)})
	})
	wm = mustAdvance("model group policy create", wm, func() error {
		_, err := svc.SetModelGroups("model:managed/m-high", 0, []string{"eng"})
		return err
	})
	wm = mustAdvance("model group policy clear", wm, func() error {
		_, err := svc.SetModelGroups("model:managed/m-high", 1, []string{})
		return err
	})
	wm = mustAdvance("models of a group", wm, func() error {
		reach, err := svc.GroupReach()
		if err != nil {
			return err
		}
		_, err = svc.SetGroupModelsWithAudit(ctx, "design", reach.Revision("design"), []string{"m-high"}, nil, AuditEvent{Actor: "alice", AuthMethod: "session"})
		return err
	})
	wm = mustAdvance("shared budget pool upsert", wm, func() error {
		return st.UpsertGroupSharedPool(ctx, GroupSharedPool{GroupID: "eng", SharedPoolEnabled: true, SharedPoolDailyMicros: 1000})
	})

	// 3. Fixed model names (create, update, delete at lower revision than another slot).
	for rev := int64(0); rev < 4; rev++ {
		wm = mustAdvance("slot high", wm, func() error {
			_, err := st.WriteModelSlot(ctx, ModelSlot{Name: "tollarch/high", PrimaryModel: "m-high", Revision: rev}, AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "r"})
			return err
		})
	}
	wm = mustAdvance("slot low create (rev 1 < 4)", wm, func() error {
		_, err := st.WriteModelSlot(ctx, ModelSlot{Name: "tollarch/low", PrimaryModel: "m-high", Revision: 0}, AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "r"})
		return err
	})
	wm = mustAdvance("slot low delete (rev 2 < 4)", wm, func() error {
		_, err := st.WriteModelSlot(ctx, ModelSlot{Name: "tollarch/low", PrimaryModel: "", Revision: 1}, AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "r"})
		return err
	})

	// 4. Session pauses (pause -> resume -> expire).
	const sessHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if _, err := st.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID: "req-sess-seed", UserID: "bob", Capability: "model:m-high",
		SessionKeyHash: sessHash, SessionSource: "header",
	}); err != nil {
		t.Fatal(err)
	}
	wm, err = st.ConfigRevisionWatermark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	ev := AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-p"}
	wm = mustAdvance("session pause", wm, func() error {
		_, err := st.ChangeSessionPause(ctx, sessHash, "", 0, now.Add(time.Minute), now, ev)
		return err
	})
	wm = mustAdvance("session resume", wm, func() error {
		_, err := st.ChangeSessionPause(ctx, sessHash, "", 1, time.Time{}, now, ev)
		return err
	})

	// 5. A provider's model list, which can hold prices, changes no revision.
	if err := st.UpsertChannel(ctx, ChannelRecord{ID: "listed", Name: "Listed", BaseURL: "https://models.example.com/v1", Revision: 1}); err != nil {
		t.Fatal(err)
	}
	if wm, err = st.ConfigRevisionWatermark(ctx); err != nil {
		t.Fatal(err)
	}
	mustAdvance("model list", wm, func() error {
		list := `{}`
		applied, err := st.UpdateChannelSyncState(ctx, "listed", 1, &list, AuditEvent{Actor: "alice", Action: "connection.sync", TargetKind: "connection", TargetID: "listed"})
		if err == nil && !applied {
			err = errors.New("not applied")
		}
		return err
	})

	// 6. Postgres SQL rebinding sanity check on the watermark queries.
	if q := db.Rebind(db.DialectPostgres, configWatermarkSelectSQL); q == "" {
		t.Fatal("empty rebound watermark select SQL")
	}
	if q := db.Rebind(db.DialectPostgres, configWatermarkBumpSQL); q == "" {
		t.Fatal("empty rebound watermark bump SQL")
	}
}
