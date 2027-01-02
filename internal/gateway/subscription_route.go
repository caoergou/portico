package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
)

// A credential, a scheduling share and a server-side history have different
// lifetimes. Only an approved identity can keep a binding across key rotation.
// Route keys are internal and never become caller-visible deployment names.
type subscriptionRoute struct {
	capacity planCapacity
	boundary string
	account  string
	history  string
}

func planRouteRef(parts ...string) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return fmt.Sprintf("plan/%x", sum[:16])
}

func subscriptionRouteFor(c Channel, consent access.SubscriptionConsent) subscriptionRoute {
	u, err := url.Parse(c.BaseURL)
	origin := c.BaseURL
	if err == nil {
		origin = u.Scheme + "://" + u.Host
	}
	account := planRouteRef("local", c.ConnectionID, consent.AgreementRef)
	plan := consent.AgreementRef
	if a := consent.Attribution; a != nil && a.Account != "" && a.Project != "" {
		// Both references include the reviewed issuer, organization and region.
		account = planRouteRef("verified", a.Account, a.Project)
		plan = a.Subscription
	}
	key := planRouteRef(account, origin, c.UpstreamModel)
	boundary := planForReview(c, consent).boundary
	if boundary != "" {
		key = planRouteRef(account, boundary)
	} else {
		// One independently approved account may serve multiple protocols.
		boundary = planRouteRef("single", c.ConnectionID, consent.AgreementRef)
	}
	return subscriptionRoute{account: key, boundary: boundary, history: planRouteRef("history", key, plan, c.ID, c.Protocol, c.BaseURL)}
}

func (c candidate) historyTarget() string {
	if c.planRoute.history != "" {
		return c.planRoute.history
	}
	return c.deploymentID
}

func hasPlanRoute(rows []candidate) bool {
	return slices.ContainsFunc(rows, func(c candidate) bool { return c.planRoute.history != "" })
}

// Independently validate the combination at dispatch. A stale replica cannot
// combine two individually valid approvals from incompatible reviews.
type routingBoundary struct {
	first    string
	conflict bool
}

func (b routingBoundary) with(next string) routingBoundary {
	if next == "" || b.first != "" && b.first != next {
		b.conflict = true
	}
	b.first = next
	return b
}

func compatiblePlans(rows []candidate) bool {
	var current routingBoundary
	for _, c := range rows {
		if c.planRoute.history != "" {
			current = current.with(c.planRoute.boundary)
		}
	}
	return !current.conflict
}
