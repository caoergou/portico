package catalog

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// TrainingPolicy classifies whether an upstream provider may train on prompts.
type TrainingPolicy string

const (
	TrainingNoTraining TrainingPolicy = "no_training"
	TrainingMayTrain   TrainingPolicy = "may_train"
	TrainingUnknown    TrainingPolicy = "unknown"
)

// RetentionPolicy classifies upstream prompt/response data retention.
// "no_training" and "zero data retention" are strictly distinct dimensions.
type RetentionPolicy string

const (
	RetentionInHouse        RetentionPolicy = "in_house"
	RetentionZDRVerified    RetentionPolicy = "zdr_verified"
	RetentionZDRClaimed     RetentionPolicy = "zdr_claimed"
	RetentionShortRetention RetentionPolicy = "short_retention"
	RetentionUnknown        RetentionPolicy = "unknown"
)

// IsZDRQualified reports whether r satisfies enterprise strict ZDR requirements.
// Only in_house and admin-confirmed zdr_verified qualify.
func (r RetentionPolicy) IsZDRQualified() bool {
	return r == RetentionInHouse || r == RetentionZDRVerified
}

// DataRegion classifies the data residency boundary of a specific deployment.
type DataRegion string

const (
	RegionInHouse DataRegion = "in_house"
	RegionCN      DataRegion = "CN"
	RegionUS      DataRegion = "US"
	RegionEU      DataRegion = "EU"
	RegionJP      DataRegion = "JP"
	RegionGlobal  DataRegion = "global"
	RegionUnknown DataRegion = "unknown"
)

// GatewayRetentionPolicy classifies Tollarch gateway's own storage behavior.
// Defaults to GatewayRetentionMetadataOnly (zero prompt/response body storage).
type GatewayRetentionPolicy string

const (
	GatewayRetentionMetadataOnly GatewayRetentionPolicy = "metadata_only"
	GatewayRetentionFullBody     GatewayRetentionPolicy = "full_body"
)

// ComplianceProfile captures the 4D enterprise compliance posture of a deployment.
type ComplianceProfile struct {
	TrainingPolicy   TrainingPolicy         `json:"training_policy"`
	RetentionPolicy  RetentionPolicy        `json:"retention_policy"`
	RetentionDays    int                    `json:"retention_days,omitempty"`
	DataRegion       DataRegion             `json:"data_region"`
	GatewayRetention GatewayRetentionPolicy `json:"gateway_retention,omitempty"`
	ZDRCacheMode     string                 `json:"zdr_cache_mode,omitempty"`
	DPANote          string                 `json:"dpa_note,omitempty"`
	VerifiedByAdmin  bool                   `json:"verified_by_admin,omitempty"`
	VerifiedAt       string                 `json:"verified_at,omitempty"`
}

// EffectiveGatewayRetention returns GatewayRetentionMetadataOnly when unset.
func (p ComplianceProfile) EffectiveGatewayRetention() GatewayRetentionPolicy {
	if p.GatewayRetention == "" {
		return GatewayRetentionMetadataOnly
	}
	return p.GatewayRetention
}

// DefaultComplianceProfile returns a conservative compliance profile with
// metadata_only gateway retention and unknown upstream policies.
func DefaultComplianceProfile() ComplianceProfile {
	return ComplianceProfile{
		TrainingPolicy:   TrainingUnknown,
		RetentionPolicy:  RetentionUnknown,
		DataRegion:       RegionUnknown,
		GatewayRetention: GatewayRetentionMetadataOnly,
	}
}

// SanitizeExternalCompliance enforces ZDR Iron Law 1:
// External catalogs (e.g. OpenRouter /endpoints, models.dev) may at most mark a
// deployment as zdr_claimed and can NEVER auto-promote it to zdr_verified.
func SanitizeExternalCompliance(profile ComplianceProfile) ComplianceProfile {
	if profile.TrainingPolicy == "" {
		profile.TrainingPolicy = TrainingUnknown
	}
	switch profile.RetentionPolicy {
	case "", RetentionInHouse:
		// External catalogs can never declare a deployment as in_house.
		profile.RetentionPolicy = RetentionUnknown
	case RetentionZDRVerified:
		profile.RetentionPolicy = RetentionZDRClaimed
	}
	switch DataRegion(strings.TrimSpace(string(profile.DataRegion))) {
	case "", RegionInHouse:
		profile.DataRegion = RegionUnknown
	default:
		profile.DataRegion = DataRegion(strings.TrimSpace(string(profile.DataRegion)))
	}
	// External catalogs can never enable full-body gateway retention.
	profile.GatewayRetention = GatewayRetentionMetadataOnly
	profile.VerifiedByAdmin = false
	profile.VerifiedAt = ""
	return profile
}

// CompliantDeployment represents an upstream deployment candidate annotated
// with its tier, health status, and 4D compliance profile.
type CompliantDeployment struct {
	DeploymentID string            `json:"deployment_id"`
	Provider     string            `json:"provider"`
	ModelID      string            `json:"model_id"`
	Tier         FailoverTier      `json:"tier,omitempty"`
	Health       HealthStatus      `json:"health,omitempty"`
	Compliance   ComplianceProfile `json:"compliance"`
}

// CompliancePolicy defines hard veto guardrails enforced before model exposure
// and before failover selection.
type CompliancePolicy struct {
	RequireZDR        bool         `json:"require_zdr,omitempty"`
	RequireNoTraining bool         `json:"require_no_training,omitempty"`
	AllowedRegions    []DataRegion `json:"allowed_regions,omitempty"`
}

// ErrComplianceBlocked is returned when no deployment satisfies the caller's
// compliance policy (hard block — never fail over across compliance boundaries).
var ErrComplianceBlocked = errors.New("catalog: no compliant deployment available")

// ComplianceRejection records why a specific deployment was excluded.
type ComplianceRejection struct {
	DeploymentID string   `json:"deployment_id"`
	Provider     string   `json:"provider"`
	Reasons      []string `json:"reasons"`
}

// ComplianceBlockedError is the structured error returned when compliance hard
// guardrails eliminate all candidate deployments or all healthy compliant routes.
type ComplianceBlockedError struct {
	Policy     CompliancePolicy      `json:"policy"`
	Total      int                   `json:"total"`
	Rejections []ComplianceRejection `json:"rejections,omitempty"`
	Reason     string                `json:"reason"`
}

func (e *ComplianceBlockedError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("%v: %s", ErrComplianceBlocked, e.Reason)
	}
	return fmt.Sprintf("%v: 0 of %d deployment(s) satisfied compliance policy", ErrComplianceBlocked, e.Total)
}

func (e *ComplianceBlockedError) Unwrap() error { return ErrComplianceBlocked }

// FilterCompliantDeployments enforces ZDR Iron Law 2 ("auth/compliance before
// failover"):
//   - When RequireZDR is true, only RetentionInHouse and RetentionZDRVerified
//     are allowed; zdr_claimed, short_retention, and unknown are strictly rejected.
//   - When RequireNoTraining is true, only TrainingNoTraining is allowed.
//   - When AllowedRegions is non-empty, cross-region deployments as well as
//     RegionUnknown and RegionGlobal are strictly rejected.
//
// If zero deployments survive filtering, a structured *ComplianceBlockedError
// is returned so callers never silently fail over across compliance boundaries.
func FilterCompliantDeployments(deployments []CompliantDeployment, policy CompliancePolicy) ([]CompliantDeployment, error) {
	allowedRegions := make(map[DataRegion]struct{}, len(policy.AllowedRegions))
	for _, r := range policy.AllowedRegions {
		trimmed := DataRegion(strings.TrimSpace(string(r)))
		if trimmed == "" || trimmed == RegionUnknown || trimmed == RegionGlobal {
			continue
		}
		allowedRegions[trimmed] = struct{}{}
	}
	enforceRegion := len(policy.AllowedRegions) > 0

	eligible := make([]CompliantDeployment, 0, len(deployments))
	rejections := make([]ComplianceRejection, 0)

	for _, d := range deployments {
		var reasons []string
		if policy.RequireZDR && !d.Compliance.RetentionPolicy.IsZDRQualified() {
			ret := d.Compliance.RetentionPolicy
			if ret == "" {
				ret = RetentionUnknown
			}
			reasons = append(reasons, fmt.Sprintf("retention_policy=%s is not ZDR-verified or in_house", ret))
		}
		if policy.RequireNoTraining && d.Compliance.TrainingPolicy != TrainingNoTraining {
			tp := d.Compliance.TrainingPolicy
			if tp == "" {
				tp = TrainingUnknown
			}
			reasons = append(reasons, fmt.Sprintf("training_policy=%s does not guarantee no_training", tp))
		}
		if enforceRegion {
			reg := DataRegion(strings.TrimSpace(string(d.Compliance.DataRegion)))
			if reg == "" {
				reg = RegionUnknown
			}
			if reg == RegionUnknown || reg == RegionGlobal {
				reasons = append(reasons, fmt.Sprintf("data_region=%s is forbidden when allowed_regions is set", reg))
			} else if _, ok := allowedRegions[reg]; !ok {
				reasons = append(reasons, fmt.Sprintf("data_region=%s not in allowed_regions", reg))
			}
		}

		if len(reasons) > 0 {
			rejections = append(rejections, ComplianceRejection{
				DeploymentID: d.DeploymentID,
				Provider:     d.Provider,
				Reasons:      reasons,
			})
			continue
		}
		eligible = append(eligible, d)
	}

	if len(eligible) == 0 {
		return nil, &ComplianceBlockedError{
			Policy:     policy,
			Total:      len(deployments),
			Rejections: rejections,
			Reason:     fmt.Sprintf("all %d candidate deployment(s) rejected by compliance guardrails", len(deployments)),
		}
	}
	return eligible, nil
}

// SelectCompliantRoute enforces compliance filtering BEFORE failover selection.
// It orders compliant deployments by failover tier (Primary -> SameModelFailover
// -> CrossModelFallback) and returns the first healthy compliant route. If all
// compliant routes are unhealthy, it returns a *ComplianceBlockedError instead
// of leaking traffic to a non-compliant backup.
func SelectCompliantRoute(deployments []CompliantDeployment, policy CompliancePolicy) (*CompliantDeployment, error) {
	compliant, err := FilterCompliantDeployments(deployments, policy)
	if err != nil {
		return nil, err
	}

	tierRank := func(t FailoverTier) int {
		switch t {
		case "", TierPrimary:
			return 0
		case TierSameModelFailover:
			return 1
		case TierCrossModelFallback:
			return 2
		default:
			return 3
		}
	}

	ordered := make([]CompliantDeployment, len(compliant))
	copy(ordered, compliant)
	sort.SliceStable(ordered, func(i, j int) bool {
		return tierRank(ordered[i].Tier) < tierRank(ordered[j].Tier)
	})

	for i := range ordered {
		if isHealthy(ordered[i].Health) {
			selected := ordered[i]
			return &selected, nil
		}
	}

	return nil, &ComplianceBlockedError{
		Policy: policy,
		Total:  len(deployments),
		Reason: fmt.Sprintf("all %d compliant deployment(s) are unhealthy; failover to non-compliant routes is blocked", len(compliant)),
	}
}
