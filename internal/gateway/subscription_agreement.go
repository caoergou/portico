package gateway

import (
	"context"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/subscription"
)

type agreementSource func(subscription.Scope, string) subscription.Agreement

// The demo can attest only to its own simulator. A key added for a different
// address in the local demo must pass the same checks as on a real gateway.
func (g *Gateway) UseDemoSubscriptionOrigin(origin string) {
	local, err := url.Parse(origin)
	if err != nil || local.Hostname() != "127.0.0.1" || local.Scheme != "http" || local.Port() == "" {
		return
	}
	g.demoSimulator = true
	g.agreements = func(scope subscription.Scope, terms string) subscription.Agreement {
		for _, target := range scope.Targets {
			if !strings.HasPrefix(target.Endpoint, origin+"/") && target.Endpoint != origin {
				return subscription.Agreement{}
			}
		}
		return simulatedAgreement(scope, terms)
	}
}

func simulatedAgreement(scope subscription.Scope, terms string) subscription.Agreement {
	if terms == "" {
		terms = "https://example.org/terms"
	}
	// The simulated accounts have separate identities under one local policy.
	id := "fixture-" + strings.TrimPrefix(scope.Binding, "sub_")
	return subscription.Agreement{Scope: scope, Schema: 1,
		SharedRouting: &subscription.SharedRouting{Authorized: true, DataPolicy: "local"},
		Instance:      &subscription.Instance{Issuer: "simulator", Organization: "demo", Subscription: id, Account: id, Project: "local"},
		Terms: subscription.Terms{
			Use: subscription.ServiceAPI, Product: "Demo API", Region: "Local", TermsURL: terms, Reviewed: "2026-01-01",
			Expires: time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC), Overage: "provider_stop", Purchase: "off", Prepaid: "off",
		}}
}

// The referenced credential, supplier endpoint and every enabled upstream
// model are included in the operator's review. Public aliases and permissions
// remain decisions made in Tollarch.
func agreementScope(id string, c access.SubscriptionConsent) subscription.Scope {
	scope := subscription.Scope{Binding: subscriptionID(id, c.Plan)}
	for _, key := range slices.Sorted(maps.Keys(c.Scope)) {
		r := c.Scope[key]
		scope.Targets = append(scope.Targets, subscription.Destination{Endpoint: r.Endpoint, Upstream: r.Upstream, Protocol: r.Protocol})
	}
	return scope
}

func (g *Gateway) agreement(scope subscription.Scope, plan access.SubscriptionPlan) (subscription.Agreement, string) {
	terms := subscriptionTermsURL(plan)
	for _, target := range scope.Targets {
		if link := subscriptionTermsURL(access.SubscriptionPlan{BaseURL: target.Endpoint}); link != "" {
			if terms != "" && link != terms {
				return subscription.Agreement{}, subscription.Unverified
			}
			terms = link
		}
	}
	var a subscription.Agreement
	if g.agreements != nil {
		a = g.agreements(scope, terms)
	} else {
		a = subscription.ReadAgreement(os.Getenv("TOLLARCH_SUBSCRIPTION_DIR"), scope)
	}
	reason := a.Check(scope, terms, time.Now().UTC())
	if reason == "" && a.Plugin != nil && !g.activePreset(a, plan) {
		reason = "preset_unavailable"
	}
	return a, reason
}

func (g *Gateway) reviewAgreement(id string, next *access.SubscriptionConsent, out *subscriptionPreview) {
	if len(next.Scope) == 0 || out.NeedsSavedKey || out.RestrictedTarget {
		return
	}
	scope := agreementScope(id, *next)
	out.Binding = &scope
	a, reason := g.agreement(scope, next.Plan)
	out.Blocked = reason
	if reason != "" {
		return
	}
	if a.Use == subscription.MemberAPI && out.Automation {
		out.Blocked = subscription.AutomationConflict
	}
	out.Agreement = &a.Terms
	next.Plugin, out.Plugin = a.Plugin, a.Plugin
	snapshot := a.Attribution()
	next.Attribution = &snapshot
	next.RoutingRef = routingPermission(a)
	next.Simultaneous = a.Instance != nil && a.Instance.LimitPolicy == "simultaneous"
	next.AgreementRef = a.Reference()
	next.PlanFee = a.Fee
	next.TermsURL = a.TermsURL
}

// A new service on a member-only model also stops admin keys. Do not
// substitute the owner's groups. The separate approval of automated use
// still applies even when an agreement would allow it.
func (g *Gateway) agreementProblem(id string, consent access.SubscriptionConsent, model string) string {
	if consent.AgreementRef == "" {
		return subscription.Unverified
	}
	a, reason := g.agreement(agreementScope(id, consent), consent.Plan)
	if reason != "" {
		return reason
	}
	if !sameActivation(a.Plugin, consent.Plugin) || !a.Matches(consent.Attribution) || a.Reference() != consent.AgreementRef || a.TermsURL != consent.TermsURL || consent.NoticeSHA256 != subscriptionNoticeSHA256() {
		return "changed"
	}
	if a.Use == subscription.ServiceAPI {
		return ""
	}
	accounts, err := g.Access.ServiceAccounts(context.Background())
	if err != nil {
		return subscription.Unverified
	}
	for _, sa := range accounts {
		if sa.Disabled {
			continue
		}
		p := &access.Principal{Kind: access.PrincipalKindService, User: sa.ID, Groups: sa.Groups}
		for _, t := range consent.Scope {
			if (model == "" || model == t.Model) && g.Access.BaseEntitled(p, "model:managed/"+t.Model) {
				return subscription.AutomationConflict
			}
		}
	}
	return ""
}
