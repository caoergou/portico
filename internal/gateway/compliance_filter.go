package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/caoergou/tollarch/internal/catalog"
)

const RequireZDRHeader = "X-Tollarch-Require-ZDR"

var errZDRPolicyBlocked = errors.New("zdr_policy_blocked")

type complianceRuntime struct {
	mu          sync.RWMutex
	policy      catalog.CompliancePolicy
	deployments map[string]catalog.ComplianceProfile
}

func (g *Gateway) initCompliance() {
	g.compliance.deployments = make(map[string]catalog.ComplianceProfile)
}

func (g *Gateway) CompliancePolicy() catalog.CompliancePolicy {
	g.compliance.mu.RLock()
	defer g.compliance.mu.RUnlock()
	pol := g.compliance.policy
	if len(pol.AllowedRegions) > 0 {
		pol.AllowedRegions = slices.Clone(pol.AllowedRegions)
	}
	return pol
}

func (g *Gateway) SetCompliancePolicy(policy catalog.CompliancePolicy) {
	if len(policy.AllowedRegions) > 0 {
		policy.AllowedRegions = slices.Clone(policy.AllowedRegions)
	}
	g.compliance.mu.Lock()
	g.compliance.policy = policy
	g.compliance.mu.Unlock()
}

func (g *Gateway) SetDeploymentCompliance(deploymentID string, profile catalog.ComplianceProfile) {
	id := strings.TrimSpace(deploymentID)
	if id == "" {
		return
	}
	g.compliance.mu.Lock()
	if g.compliance.deployments == nil {
		g.compliance.deployments = make(map[string]catalog.ComplianceProfile)
	}
	g.compliance.deployments[id] = profile
	g.compliance.mu.Unlock()
}

func (g *Gateway) DeploymentCompliance(deploymentID string) catalog.ComplianceProfile {
	g.compliance.mu.RLock()
	prof, ok := g.compliance.deployments[strings.TrimSpace(deploymentID)]
	g.compliance.mu.RUnlock()
	if ok {
		return prof
	}
	return catalog.DefaultComplianceProfile()
}

func (g *Gateway) candidateComplianceProfile(c candidate) catalog.ComplianceProfile {
	if c.deploymentID != "" {
		g.compliance.mu.RLock()
		prof, ok := g.compliance.deployments[c.deploymentID]
		g.compliance.mu.RUnlock()
		if ok {
			return prof
		}
	}
	if c.m != nil {
		g.compliance.mu.RLock()
		prof, ok := g.compliance.deployments[c.m.ID]
		g.compliance.mu.RUnlock()
		if ok {
			return prof
		}
		out := catalog.DefaultComplianceProfile()
		if ret, ok := c.m.Supply["retention_policy"].(string); ok && ret != "" {
			out.RetentionPolicy = catalog.RetentionPolicy(strings.TrimSpace(ret))
		} else if zdr, ok := c.m.Supply["zdr_verified"].(bool); ok && zdr {
			out.RetentionPolicy = catalog.RetentionZDRVerified
		}
		if tp, ok := c.m.Supply["training_policy"].(string); ok && tp != "" {
			out.TrainingPolicy = catalog.TrainingPolicy(strings.TrimSpace(tp))
		}
		if reg, ok := c.m.Supply["data_region"].(string); ok && reg != "" {
			out.DataRegion = catalog.DataRegion(strings.TrimSpace(reg))
		}
		return out
	}
	return catalog.DefaultComplianceProfile()
}

func compliancePolicyActive(p catalog.CompliancePolicy) bool {
	return p.RequireZDR || p.RequireNoTraining || len(p.AllowedRegions) > 0
}

func (g *Gateway) effectiveRequestCompliancePolicy(r *http.Request) (catalog.CompliancePolicy, error) {
	pol := g.CompliancePolicy()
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

func (g *Gateway) filterCompliantCandidates(cands []candidate, pol catalog.CompliancePolicy) ([]candidate, error) {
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
			Compliance:   g.candidateComplianceProfile(c),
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
