package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
)

const RequireZDRHeader = "X-Tollarch-Require-ZDR"

var errZDRPolicyBlocked = errors.New("zdr_policy_blocked")

func candidateComplianceProfile(c candidate) catalog.ComplianceProfile {
	if c.m == nil {
		return catalog.DefaultComplianceProfile()
	}
	out := catalog.DefaultComplianceProfile()
	if ret, ok := c.m.Supply["retention_policy"].(string); ok && strings.TrimSpace(ret) != "" {
		out.RetentionPolicy = catalog.RetentionPolicy(strings.TrimSpace(ret))
	} else if zdr, ok := c.m.Supply["zdr_verified"].(bool); ok && zdr {
		out.RetentionPolicy = catalog.RetentionZDRVerified
	}
	if tp, ok := c.m.Supply["training_policy"].(string); ok && strings.TrimSpace(tp) != "" {
		out.TrainingPolicy = catalog.TrainingPolicy(strings.TrimSpace(tp))
	}
	if reg, ok := c.m.Supply["data_region"].(string); ok && strings.TrimSpace(reg) != "" {
		out.DataRegion = catalog.DataRegion(strings.TrimSpace(reg))
	}
	return out
}

func compliancePolicyActive(p catalog.CompliancePolicy) bool {
	return p.RequireZDR || p.RequireNoTraining || len(p.AllowedRegions) > 0
}

func effectiveRequestCompliancePolicy(r *http.Request) (catalog.CompliancePolicy, error) {
	var pol catalog.CompliancePolicy
	if r == nil {
		return pol, nil
	}
	raw := strings.TrimSpace(r.Header.Get(RequireZDRHeader))
	if raw == "" {
		return pol, nil
	}
	switch strings.ToLower(raw) {
	case "true", "1":
		pol.RequireZDR = true
	case "false", "0":
	default:
		return catalog.CompliancePolicy{}, badRequestHint("Set X-Tollarch-Require-ZDR to true or false.")
	}
	return pol, nil
}

func filterCompliantCandidates(cands []candidate, pol catalog.CompliancePolicy) ([]candidate, error) {
	if !compliancePolicyActive(pol) {
		return cands, nil
	}
	if len(cands) == 0 {
		return nil, &catalog.ComplianceBlockedError{Policy: pol, Total: 0}
	}
	deps := make([]catalog.CompliantDeployment, len(cands))
	for i, c := range cands {
		depKey := c.deploymentID
		if depKey == "" {
			depKey = fmt.Sprintf("static:%d:%s", i, c.id)
		}
		deps[i] = catalog.CompliantDeployment{
			DeploymentID: depKey,
			Provider:     c.routingProviderID(),
			ModelID:      c.id,
			Compliance:   candidateComplianceProfile(c),
		}
	}
	allowed, err := catalog.FilterCompliantDeployments(deps, pol)
	if err != nil {
		return nil, err
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, a := range allowed {
		allowedSet[a.DeploymentID] = true
	}
	out := make([]candidate, 0, len(allowed))
	for i, c := range cands {
		depKey := c.deploymentID
		if depKey == "" {
			depKey = fmt.Sprintf("static:%d:%s", i, c.id)
		}
		if allowedSet[depKey] {
			out = append(out, c)
		}
	}
	return out, nil
}
