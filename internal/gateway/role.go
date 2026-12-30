package gateway

import (
	"fmt"
	"strings"
	"time"
)

// Role controls which HTTP surface and background tasks a tollarch-server
// process mounts. The exact same single binary supports all-in-one, stateless
// data-plane (proxy), and control-plane (admin) deployments.
type Role string

const (
	// RoleAll mounts both data-plane and control-plane routes (default).
	RoleAll Role = "all"
	// RoleProxy mounts only data-plane routes (/healthz, /readyz, /metrics,
	// /.well-known/*, /v1/*, /v1beta/*, /mcp) and disables background writers.
	RoleProxy Role = "proxy"
	// RoleAdmin mounts control-plane, portal, admin, auth, setup, and UI routes
	// alongside health/metrics endpoints, skipping inference routes.
	RoleAdmin Role = "admin"
)

// ParseRole normalizes and validates a role string (empty defaults to RoleAll).
func ParseRole(raw string) (Role, error) {
	switch Role(strings.ToLower(strings.TrimSpace(raw))) {
	case "", RoleAll:
		return RoleAll, nil
	case RoleProxy:
		return RoleProxy, nil
	case RoleAdmin:
		return RoleAdmin, nil
	default:
		return "", fmt.Errorf("invalid role %q: must be one of all, proxy, admin", raw)
	}
}

// DefaultDrainTimeout returns the graceful HTTP shutdown drain timeout for role.
// Proxy replicas default to 180s to protect long-lived SSE inference streams;
// admin replicas default to 10s for fast control-plane rollouts.
func DefaultDrainTimeout(role Role) time.Duration {
	switch role {
	case RoleProxy:
		return 180 * time.Second
	case RoleAdmin:
		return 10 * time.Second
	default:
		return 15 * time.Second
	}
}

// SetRole configures the active process role (empty defaults to RoleAll).
func (g *Gateway) SetRole(role Role) {
	if role == "" {
		role = RoleAll
	}
	g.role = role
}

// Role returns the active process role.
func (g *Gateway) Role() Role {
	if g == nil || g.role == "" {
		return RoleAll
	}
	return g.role
}

func (g *Gateway) servesDataPlane() bool {
	r := g.Role()
	return r == RoleAll || r == RoleProxy
}

func (g *Gateway) servesControlPlane() bool {
	r := g.Role()
	return r == RoleAll || r == RoleAdmin
}
