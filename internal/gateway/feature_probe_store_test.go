package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func TestFeatureProbeEvidenceFollowsConfigurationAndReload(t *testing.T) {
	g := connectionTestGateway(t)
	c := testChannel("https://example.test")
	c.CredentialEnv, c.Proxy = "", "direct"
	c, err := g.saveChannel(c, true)
	if err != nil {
		t.Fatal(err)
	}
	key := featureProbeKey{c.ID, "openai-chat", "tool_call"}
	at := time.Now().UTC()
	result := featureProbeResult{ChannelID: c.ID, Revision: c.Revision, Protocol: key.protocol, Feature: key.feature,
		Status: "passed", Detail: "tool_roundtrip_ok", RequestIDs: []string{"aabb000000000001", "aabb000000000002"}, CheckedAt: at}
	selected, generation, err := g.beginFeatureProbe(key, c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = g.beginFeatureProbe(key, c.Revision); !errors.Is(err, channelConflict) {
		t.Fatalf("duplicate test accepted: %v", err)
	}
	preTestConns := g.listConnections()
	c.UpstreamModel = "new-model"
	updated, err := g.saveChannel(c, false)
	if err != nil {
		t.Fatal(err)
	}
	got, err := g.saveFeatureProbe(selected, generation, result)
	if err != nil || got.Current {
		t.Fatalf("in-flight result claimed revised model: %+v %v", got, err)
	}
	g.endFeatureProbe(key)
	old := g.featureProbeResults(updated)
	if len(old) != 1 || old[0].Current || !slices.Equal(old[0].RequestIDs, result.RequestIDs) || old[0].CheckedAt != at {
		t.Fatalf("lost historical record: %+v", old)
	}
	if _, _, err := g.beginFeatureProbe(key, selected.Revision); !errors.Is(err, channelConflict) {
		t.Fatalf("stale UI accepted: %v", err)
	}
	result.Revision = updated.Revision
	got, err = g.saveFeatureProbe(updated, featureProbeBinding{generation.generation, g.probeConfigHash(updated)}, result)
	if err != nil || !got.Current {
		t.Fatalf("valid record: %+v %v", got, err)
	}
	dbPath := g.Cfg.Database
	if err := g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	result.Status, result.Detail = "failed", "no_tool_call"
	if _, err := g.saveFeatureProbe(updated, featureProbeBinding{generation.generation, g.probeConfigHash(updated)}, result); err == nil {
		t.Fatal("unwritable evidence reported success")
	}
	another := New(&config.Config{Database: dbPath}, nil, nil, nil)
	if err := another.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := another.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	records := another.featureProbeResults(another.channels.snapshot()[0])
	if len(records) != 2 || !records[0].Current || records[0].Status != "passed" || records[1].Current {
		t.Fatalf("bad restart/failure behavior: %+v", records)
	}
	records[0].RequestIDs[0] = "mutated"
	if another.featureProbeResults(updated)[0].RequestIDs[0] != result.RequestIDs[0] {
		t.Fatal("reader mutated stored evidence")
	}
	if err := another.Access.Close(); err != nil {
		t.Fatal(err)
	}
	// Replace the whole state, keeping the same ID and revision. A late result
	// from the old lifetime must not attach to the restored deployment.
	if err := g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	if err := commitRoutingRepo(context.Background(), g.Access.SQLiteStore(), preTestConns, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	if len(g.featureProbeResults(selected)) != 0 {
		t.Fatal("restored pre-test snapshot inherited evidence")
	}
	result.Revision = selected.Revision
	if _, err := g.saveFeatureProbe(selected, generation, result); !errors.Is(err, channelConflict) {
		t.Fatalf("old in-flight probe attached after reload: %v", err)
	}
}

func TestFeatureProbeRetentionPerProtocolAndFeature(t *testing.T) {
	g := connectionTestGateway(t)
	c := testChannel("https://example.test")
	c.CredentialEnv, c.Proxy = "", "direct"
	c, err := g.saveChannel(c, true)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	run := func(protocol, feature string) {
		t.Helper()
		at = at.Add(time.Second)
		_, err := g.saveFeatureProbe(c, featureProbeBinding{0, g.probeConfigHash(c)}, featureProbeResult{
			ChannelID: c.ID, Revision: c.Revision, Protocol: protocol, Feature: feature,
			Status: "unsupported", Detail: "input_blocked", CheckedAt: at,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	run("anthropic", "vision")
	for i := 0; i < revisionsPerProbe+1; i++ {
		run("openai-chat", "vision")
		run("openai-chat", "vision")
		c, err = g.saveChannel(c, false)
		if err != nil {
			t.Fatal(err)
		}
	}
	records := g.featureProbeResults(c)
	if len(records) != revisionsPerProbe+1 || records[len(records)-1].Protocol != "anthropic" || records[0].Revision != c.Revision-1 {
		t.Fatalf("wrong retention: %+v", records)
	}
}

func TestFeatureProbeRuntimeChangesInvalidateEvidence(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "tollarch.db")
	cfg := &config.Config{
		Database: dbPath,
		OIDC:     &config.OIDC{SessionSecret: strings.Repeat("fixture", 6)},
	}
	g := New(cfg, nil, nil, nil)
	if err := g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	c := testChannel("https://provider.example")
	c.Proxy = "REGION"
	t.Setenv(c.CredentialEnv, "fixture-credential-1")
	t.Setenv("TOLLARCH_CHANNEL_PROXY_REGION", "http://fixture:proxy-secret@proxy.example:8888")
	c, err := g.saveChannel(c, true)
	if err != nil {
		t.Fatal(err)
	}
	key := featureProbeKey{c.ID, "openai-chat", "reasoning"}
	_, binding, err := g.beginFeatureProbe(key, c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	g.endFeatureProbe(key)
	r := featureProbeResult{ChannelID: c.ID, Revision: c.Revision, Protocol: key.protocol, Feature: key.feature, Status: "passed", Detail: "reasoning_observed", CheckedAt: time.Now().UTC(), RequestIDs: []string{"cc00000000000001"}}
	t.Setenv(c.CredentialEnv, "fixture-credential-2")
	result, err := g.saveFeatureProbe(c, binding, r)
	if err != nil || result.Current {
		t.Fatalf("changed credential accepted after in-flight test: %+v %v", result, err)
	}
	if err := g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	fresh := New(cfg, nil, nil, nil)
	if err := fresh.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.Access.Close() })
	if err := fresh.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	current := func() bool { return fresh.featureProbeResults(c)[0].Current }
	if current() {
		t.Fatal("old credential retained its verified badge")
	}
	t.Setenv(c.CredentialEnv, "fixture-credential-1")
	if !current() {
		t.Fatal("same saved runtime was not recognized after restart")
	}
	t.Setenv("TOLLARCH_CHANNEL_PROXY_REGION", "http://fixture:proxy-secret-2@proxy.example:8888")
	if current() {
		t.Fatal("rotated password on same named proxy retained its verified badge")
	}
	raw, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("fixture-credential")) || bytes.Contains(raw, []byte("proxy-secret")) {
		t.Fatal("runtime credentials in saved evidence")
	}
	direct := c
	direct.Proxy = "direct"
	stable := g.probeConfigHash(direct)
	t.Setenv("TOLLARCH_CHANNEL_PROXY_REGION", "http://different:1234")
	if g.probeConfigHash(direct) != stable {
		t.Fatal("unused named proxy invalidated a direct route")
	}
	cfg.OIDC = nil
	transientA, transientB := New(cfg, nil, nil, nil), New(cfg, nil, nil, nil)
	if transientA.probeConfigHash(direct) == transientB.probeConfigHash(direct) {
		t.Fatal("secret-backed evidence persisted without a stable signing key")
	}
}

func TestFeatureProbeSystemProxyAcrossRestarts(t *testing.T) {
	// Go caches ProxyFromEnvironment at first use. Separate processes mirror
	// the operator's real restart and prove the resolved outbound proxy is bound.
	if os.Getenv("TOLLARCH_FIXTURE_PROXY_CHILD") == "1" {
		g := New(&config.Config{OIDC: &config.OIDC{SessionSecret: strings.Repeat("x", 32)}}, nil, nil, nil)
		c := testChannel("https://provider.example")
		c.Proxy, c.CredentialEnv = "system", ""
		if err := os.WriteFile(os.Getenv("TOLLARCH_FIXTURE_TAG_PATH"), []byte(g.probeConfigHash(c)), 0600); err != nil {
			t.Fatal(err)
		}
		return
	}
	tag := func(proxy, bypass string) string {
		t.Helper()
		path := t.TempDir() + "/tag"
		cmd := exec.Command(os.Args[0], "-test.run=^TestFeatureProbeSystemProxyAcrossRestarts$")
		cmd.Env = []string{"TOLLARCH_FIXTURE_PROXY_CHILD=1", "TOLLARCH_FIXTURE_TAG_PATH=" + path, "HTTPS_PROXY=" + proxy, "NO_PROXY=" + bypass}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("proxy helper: %v %s", err, out)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	a := tag("http://alpha.example:8080", "")
	b := tag("http://beta.example:8080", "")
	direct := tag("http://beta.example:8080", "provider.example")
	if a == b || b == direct || direct != tag("http://alpha.example:8080", "provider.example") {
		t.Fatal("fingerprint did not follow the effective system proxy and bypass")
	}
}

func TestFeatureProbeDuplicateHistoryRejected(t *testing.T) {
	g := connectionTestGateway(t)
	c := testChannel("https://example.test")
	c.CredentialEnv, c.Proxy = "", "direct"
	c, err := g.saveChannel(c, true)
	if err != nil {
		t.Fatal(err)
	}
	r := featureProbeResult{ChannelID: c.ID, Revision: c.Revision, Protocol: "openai-chat", Feature: "vision", Status: "failed", Detail: "image_answer_mismatch", RequestIDs: []string{"bb00000000000001"}, CheckedAt: time.Now().UTC()}
	if _, err := g.saveFeatureProbe(c, featureProbeBinding{0, g.probeConfigHash(c)}, r); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT probes_json FROM channel_feature_probes WHERE deployment_id = ?`, c.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var saved []savedFeatureProbe
	if err := json.Unmarshal([]byte(raw), &saved); err != nil {
		t.Fatal(err)
	}
	saved = append(saved, saved[0])
	dupRaw, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Access.SQLiteStore().DB().Exec(`UPDATE channel_feature_probes SET probes_json = ? WHERE deployment_id = ?`, string(dupRaw), c.ID); err != nil {
		t.Fatal(err)
	}
	if err := g.LoadChannels(); err == nil || len(g.featureProbeResults(c)) != 1 {
		t.Fatal("duplicate reload replaced valid in-memory evidence")
	}
}
