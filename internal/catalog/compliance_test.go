package catalog

import (
	"errors"
	"testing"
)

// ---------------------------------------------------------------------------
// CI Invariant 3: compliance_zdr_and_region_no_failover_leak
// ---------------------------------------------------------------------------
func TestInvariant_compliance_zdr_and_region_no_failover_leak(t *testing.T) {
	// External catalog claims zdr_verified -> SanitizeExternalCompliance must cap at zdr_claimed.
	externalClaim := SanitizeExternalCompliance(ComplianceProfile{
		TrainingPolicy:  TrainingNoTraining,
		RetentionPolicy: RetentionZDRVerified,
		DataRegion:      RegionUS,
		VerifiedByAdmin: true,
		VerifiedAt:      "2026-12-14",
	})
	if externalClaim.RetentionPolicy != RetentionZDRClaimed {
		t.Fatalf("SanitizeExternalCompliance retention = %q, want %q", externalClaim.RetentionPolicy, RetentionZDRClaimed)
	}
	if externalClaim.VerifiedByAdmin {
		t.Fatal("SanitizeExternalCompliance must clear VerifiedByAdmin")
	}
	if externalClaim.EffectiveGatewayRetention() != GatewayRetentionMetadataOnly {
		t.Fatalf("default gateway retention = %q, want %q", externalClaim.EffectiveGatewayRetention(), GatewayRetentionMetadataOnly)
	}

	deployments := []CompliantDeployment{
		{
			DeploymentID: "cn-zdr-primary",
			Provider:     "volcengine-private",
			ModelID:      "deepseek-r1",
			Tier:         TierPrimary,
			Health:       HealthHealthy,
			Compliance: ComplianceProfile{
				TrainingPolicy:  TrainingNoTraining,
				RetentionPolicy: RetentionZDRVerified,
				DataRegion:      RegionCN,
				VerifiedByAdmin: true,
			},
		},
		{
			DeploymentID: "openrouter-claimed",
			Provider:     "openrouter",
			ModelID:      "deepseek/deepseek-r1",
			Tier:         TierSameModelFailover,
			Health:       HealthHealthy,
			Compliance:   externalClaim, // zdr_claimed, US
		},
		{
			DeploymentID: "cn-zdr-claimed",
			Provider:     "external-cn-aggregator",
			ModelID:      "deepseek-r1",
			Tier:         TierSameModelFailover,
			Health:       HealthHealthy,
			Compliance: ComplianceProfile{
				TrainingPolicy:  TrainingNoTraining,
				RetentionPolicy: RetentionZDRClaimed,
				DataRegion:      RegionCN,
			},
		},
		{
			DeploymentID: "cn-short-retention",
			Provider:     "dashscope",
			ModelID:      "deepseek-r1",
			Tier:         TierSameModelFailover,
			Health:       HealthHealthy,
			Compliance: ComplianceProfile{
				TrainingPolicy:  TrainingNoTraining,
				RetentionPolicy: RetentionShortRetention,
				RetentionDays:   30,
				DataRegion:      RegionCN,
			},
		},
		{
			DeploymentID: "bedrock-global-zdr",
			Provider:     "bedrock",
			ModelID:      "global.anthropic.claude-sonnet-4-5-v1:0",
			Tier:         TierCrossModelFallback,
			Health:       HealthHealthy,
			Compliance: ComplianceProfile{
				TrainingPolicy:  TrainingNoTraining,
				RetentionPolicy: RetentionZDRVerified,
				DataRegion:      RegionGlobal,
			},
		},
		{
			DeploymentID: "unknown-region-inhouse",
			Provider:     "custom",
			ModelID:      "deepseek-r1",
			Tier:         TierCrossModelFallback,
			Health:       HealthHealthy,
			Compliance: ComplianceProfile{
				TrainingPolicy:  TrainingNoTraining,
				RetentionPolicy: RetentionInHouse,
				DataRegion:      RegionUnknown,
			},
		},
	}

	policy := CompliancePolicy{
		RequireZDR:        true,
		RequireNoTraining: true,
		AllowedRegions:    []DataRegion{RegionCN},
	}

	// Only cn-zdr-primary survives filtering; zdr_claimed, short_retention, global, unknown are strictly pruned.
	filtered, err := FilterCompliantDeployments(deployments, policy)
	if err != nil {
		t.Fatalf("FilterCompliantDeployments unexpected error: %v", err)
	}
	if len(filtered) != 1 || filtered[0].DeploymentID != "cn-zdr-primary" {
		t.Fatalf("filtered deployments = %+v, want only cn-zdr-primary", filtered)
	}

	// Now simulate primary outage: SelectCompliantRoute MUST return *ComplianceBlockedError
	// and NEVER fail over to zdr_claimed, short_retention, US, global, or unknown routes.
	deployments[0].Health = HealthUnhealthy
	selected, err := SelectCompliantRoute(deployments, policy)
	if selected != nil {
		t.Fatalf("expected nil route when only compliant primary is down, got %+v", selected)
	}
	var blockedErr *ComplianceBlockedError
	if !errors.As(err, &blockedErr) || !errors.Is(err, ErrComplianceBlocked) {
		t.Fatalf("expected *ComplianceBlockedError wrapping ErrComplianceBlocked, got %T: %v", err, err)
	}

	// Also verify FilterCompliantDeployments returns *ComplianceBlockedError when 0 routes match.
	_, err = FilterCompliantDeployments(deployments[1:], policy)
	if !errors.As(err, &blockedErr) {
		t.Fatalf("expected *ComplianceBlockedError when zero routes comply, got %T: %v", err, err)
	}
	if len(blockedErr.Rejections) != len(deployments)-1 {
		t.Fatalf("expected %d rejection details, got %d", len(deployments)-1, len(blockedErr.Rejections))
	}
}

func TestSanitizeExternalComplianceBlocksSpoofedInHouse(t *testing.T) {
	spoofed := SanitizeExternalCompliance(ComplianceProfile{
		TrainingPolicy:   TrainingNoTraining,
		RetentionPolicy:  RetentionInHouse,
		DataRegion:       RegionInHouse,
		GatewayRetention: GatewayRetentionFullBody,
		VerifiedByAdmin:  true,
		VerifiedAt:       "2026-12-14T00:00:00Z",
	})
	if spoofed.RetentionPolicy != RetentionUnknown {
		t.Fatalf("spoofed in_house must downgrade to unknown, got %s", spoofed.RetentionPolicy)
	}
	if spoofed.RetentionPolicy.IsZDRQualified() {
		t.Fatalf("sanitized external in_house must not qualify as ZDR")
	}
	if spoofed.DataRegion != RegionUnknown {
		t.Fatalf("spoofed RegionInHouse must downgrade to unknown, got %s", spoofed.DataRegion)
	}
	if spoofed.GatewayRetention != GatewayRetentionMetadataOnly {
		t.Fatalf("external GatewayRetention must be forced to metadata_only, got %s", spoofed.GatewayRetention)
	}
	if spoofed.VerifiedByAdmin || spoofed.VerifiedAt != "" {
		t.Fatalf("external VerifiedByAdmin/VerifiedAt must be cleared: %+v", spoofed)
	}
}
