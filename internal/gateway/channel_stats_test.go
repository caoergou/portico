package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestAdminChannelsProxyProfilesAndCachePairing(t *testing.T) {
	e := setup(t)
	ch := testChannel("https://provider.example")
	ch.CredentialEnv = ""
	ch.ID = "primary"
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.do("GET", "/admin/api/channels", "kb", nil); code != 403 {
		t.Fatalf("member saw admin channels: %d", code)
	}
	t.Setenv("TOLLARCH_CHANNEL_PROXY_PILOT", "https://private-proxy-address.example")
	code, body, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != 200 || strings.Contains(raw, "private-proxy-address") {
		t.Fatalf("unexpected admin status or proxy address disclosure: %d", code)
	}
	if _, hasLegacyStats := body["stats"]; hasLegacyStats {
		t.Fatalf("expected retired full-ledger stats field omitted from /admin/api/channels")
	}
	var result struct {
		Profiles []string `json:"proxy_profiles"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		t.Fatal(err)
	}
	if !in(result.Profiles, "PILOT") || !in(result.Profiles, "direct") || !in(result.Profiles, "system") {
		t.Fatalf("missing proxy profiles: %v", result.Profiles)
	}

	var s channelStats
	s.addCacheUsage([]meter.Dim{{Dim: "input_tokens", Quantity: 2}, {Dim: "cache_read_tokens", Quantity: 6}})
	s.addCacheUsage([]meter.Dim{{Dim: "input_tokens", Quantity: 4}, {Dim: "cache_read_tokens", Quantity: 0}})
	s.addCacheUsage([]meter.Dim{{Dim: "input_tokens", Quantity: 99}})
	s.addCacheUsage([]meter.Dim{{Dim: "cache_read_tokens", Quantity: 3}})
	if s.CacheReports != 3 || s.CacheInputReports != 2 || s.CacheReadTokens == nil || *s.CacheReadTokens != 9 || s.pairedCached != 6 || s.pairedInput != 12 {
		t.Fatalf("unexpected cache pairing totals: %+v", s)
	}
}
