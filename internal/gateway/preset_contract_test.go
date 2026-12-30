package gateway

import (
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/provider"
)

// Every option in the portal must produce a valid channel when given a region's workspace.
func TestProviderPresetsCreateValidChannels(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range provider.Presets() {
		if seen[p.ID] || len(p.Deployments) == 0 {
			t.Fatalf("invalid preset %q", p.ID)
		}
		seen[p.ID] = true
		for _, d := range p.Deployments {
			c := Channel{ID: d.ChannelID, Name: d.Name, Protocol: d.Protocol, BaseURL: strings.ReplaceAll(d.BaseURL, "{workspace}", "pilot-001"), PublicModel: d.PublicModel, UpstreamModel: d.Model, CredentialEnv: d.CredentialEnv}
			if err := c.validate(); err != nil {
				t.Fatalf("%s / %s: %v", p.ID, d.Label, err)
			}
			if d.CredentialEnv != p.CredentialEnv {
				t.Fatalf("%s / %s has inconsistent credential reference", p.ID, d.Label)
			}
		}
	}
}
