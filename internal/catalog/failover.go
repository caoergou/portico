package catalog

// FailoverTier identifies the tier within a model's three-tier failover ladder.
type FailoverTier string

const (
	// TierPrimary is Tier 1: same-model primary pool (multi-account / weighted / HRW).
	TierPrimary FailoverTier = "primary"
	// TierSameModelFailover is Tier 2: same-model cross-cloud failover (e.g. Bedrock / Vertex).
	TierSameModelFailover FailoverTier = "failover"
	// TierCrossModelFallback is Tier 3: cross-model fallback when all same-model routes fail.
	TierCrossModelFallback FailoverTier = "fallback"
)

// HealthStatus represents the availability state of a deployment candidate.
// An empty string is treated as healthy.
type HealthStatus string

const (
	HealthHealthy     HealthStatus = "healthy"
	HealthUnhealthy   HealthStatus = "unhealthy"
	HealthRateLimited HealthStatus = "rate_limited"
	HealthCircuitOpen HealthStatus = "circuit_open"
)

func isHealthy(status HealthStatus) bool {
	return status == "" || status == HealthHealthy
}
