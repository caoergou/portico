package gateway

import (
	"net/http"
	"os"
	"strings"
)

// EnvExperimentalCapabilityHub controls whether experimental Capability Hub
// routes (/v1/images/generations, /mcp, /portal/api/vault/{plugin},
// and portal tryout equivalents) are enabled. Production defaults to false.
const EnvExperimentalCapabilityHub = "TOLLARCH_EXPERIMENTAL_CAPABILITY_HUB"

const (
	errCodeExperimentalCapabilityHubDisabled = "experimental_capability_hub_disabled"
	errMsgExperimentalCapabilityHubDisabled  = "Experimental Capability Hub routes are disabled. Set TOLLARCH_EXPERIMENTAL_CAPABILITY_HUB=true to enable them."
)

// ExperimentalCapabilityHubEnabledFromEnv parses TOLLARCH_EXPERIMENTAL_CAPABILITY_HUB.
// Only "1", "true", "yes", and "on" (case-insensitive, surrounding whitespace ignored)
// return true; unset or any other value returns false.
func ExperimentalCapabilityHubEnabledFromEnv() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvExperimentalCapabilityHub))) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ExperimentalCapabilityHubEnabled reports whether experimental Capability Hub
// routes are enabled on this gateway instance.
func (g *Gateway) ExperimentalCapabilityHubEnabled() bool {
	if g == nil {
		return false
	}
	return g.experimentalCapabilityHub.Load()
}

// SetExperimentalCapabilityHubEnabled explicitly enables or disables
// experimental Capability Hub routes on this gateway instance.
func (g *Gateway) SetExperimentalCapabilityHubEnabled(enabled bool) {
	if g == nil {
		return
	}
	g.experimentalCapabilityHub.Store(enabled)
}

func (g *Gateway) experimentalCapabilityHubGuard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !g.ExperimentalCapabilityHubEnabled() {
			writeExperimentalCapabilityHubDisabled(w)
			return
		}
		next(w, r)
	}
}

func writeExperimentalCapabilityHubDisabled(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotFound, map[string]any{
		"error": map[string]string{
			"type":    "not_found",
			"code":    errCodeExperimentalCapabilityHubDisabled,
			"message": errMsgExperimentalCapabilityHubDisabled,
		},
	})
}
