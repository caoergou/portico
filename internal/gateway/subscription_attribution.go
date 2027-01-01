package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

// A local subscription reference identifies one key-backed binding, never
// the provider's shared allowance. Rename and reseal retain it. With no
// provider proof of continuity, replacement starts a new history.
func subscriptionID(id string, plan access.SubscriptionPlan) string {
	b, _ := json.Marshal([]string{id, plan.CreatedAt.UTC().Format("2006-01-02T15:04:05.999999999Z"), plan.Provider, plan.BaseURL, plan.Credential})
	hash := sha256.Sum256(b)
	return fmt.Sprintf("sub_%x", hash[:16])
}

func (c Channel) fundingSource() *meter.FundingSource {
	mode := c.billingPolicy.Mode
	if mode == "" {
		mode = pricing.BillingPayGo
	}
	src := &meter.FundingSource{Mode: string(mode)}
	if mode == pricing.BillingSubscriptionQuota {
		src.SubscriptionID = subscriptionID(c.ConnectionID, c.plan)
		src.Label = c.accountName
		src.Provider = c.plan.Provider
		src.Plan = c.plan.Name
	}
	return src
}

func (c Channel) approvedFunding(consent access.SubscriptionConsent, simulated bool) *meter.FundingSource {
	src := c.fundingSource()
	src.ApprovalRevision = consent.Revision
	if a := consent.Attribution; a != nil {
		src.SubscriptionID, src.Product = a.Subscription, a.Product
		src.AccountRef, src.ProjectRef = a.Account, a.Project
		src.AllowanceRefs = slices.Clone(a.Allowances)
		// The built-in simulator generates distinct accounts for one
		// generic product. Keep its user-facing name from the request.
		if a.Account != "" && !simulated {
			src.Label = a.Product
		}
	}
	return src
}

// referenceFunding records what the reported usage would have cost at the
// model's metered rates. Keep the reference out of reservations and settlement.
// Do not infer a unit price from a plan fee or a quota percentage.
func referenceFunding(source *meter.FundingSource, rates *pricing.ResolvedRates, usage pricing.Usage) *meter.FundingSource {
	if source == nil || source.Mode != "subscription_quota" || rates == nil {
		return source
	}
	micros, _, pending := pricing.ComputeMicrodollars(*rates, usage)
	if pending || micros == nil || *micros <= 0 || !pricing.ValidCurrency(rates.Currency) {
		return source
	}
	copy := *source
	copy.MeteredEquivalent = meter.Amounts{rates.Currency: *micros}.Cost()
	return &copy
}

// A spend limit can refuse a model before it has a reservable price.
// Keep the ledger amount absent. The recorded local reason, unlike a
// missing price or an empty attempt list alone, rules out provider use.
func requestFunding(row meter.Row) meter.FundingSource {
	src := row.Funding()
	if src.Mode == "unknown" && row.Status == "denied" && row.Microdollars == nil &&
		len(row.Attempts) == 0 && len(row.Dims) == 0 && unsentForCost(row) {
		return meter.FundingSource{Mode: "unsent"}
	}
	return src
}

// The estimate is an administrative valuation of the subscription usage.
// Only the dispatch-time price can value a historical request. An actual
// charge, missing receipt or mixed source must never be valued twice.
func subscriptionEstimate(row meter.Row, src meter.FundingSource) map[string]float64 {
	if src.Mode != "subscription_quota" || row.Status != "ok" || !fundingModel(row) || row.HasUnpricedSearch() || len(src.MeteredEquivalent) != 1 {
		return nil
	}
	if actual, _, settled := row.SettledAmount(); !settled || actual != 0 {
		return nil
	}
	for currency, amount := range src.MeteredEquivalent {
		if pricing.ValidCurrency(currency) && amount > 0 {
			return src.MeteredEquivalent
		}
	}
	return nil
}

// Each model attempt has one reference currency. Keep an absent estimate
// blank in financial exports and preserve the recorded billed columns.
func subscriptionEstimateCSV(row meter.Row, src meter.FundingSource) (string, string) {
	for currency, value := range subscriptionEstimate(row, src) {
		return strconv.FormatFloat(value, 'f', 6, 64), currency
	}
	return "", ""
}

// The summary has its own representation. Per-attempt receipt validation
// and account-specific evidence must not be applied to a group.
type fundingGroup struct {
	Mode              string             `json:"mode"`
	SubscriptionID    string             `json:"subscription_id,omitempty"`
	Label             string             `json:"label,omitempty"`
	Provider          string             `json:"provider,omitempty"`
	Plan              string             `json:"plan,omitempty"`
	MeteredEquivalent map[string]float64 `json:"metered_equivalent,omitempty"`
}

func (g fundingGroup) Key() string {
	return (meter.FundingSource{Mode: g.Mode, SubscriptionID: g.SubscriptionID}).Key()
}

type fundingTotal struct {
	fundingGroup
	User          string             `json:"user,omitempty"`
	PrincipalKind string             `json:"principal_kind,omitempty"`
	Calls         int                `json:"calls"`
	Quantities    map[string]float64 `json:"quantities,omitempty"`
	meter.CostSummary
	SubscriptionEstimate map[string]float64 `json:"subscription_estimate,omitempty"`
	estimated            int
	incompletePlan       bool
	amounts              meter.Amounts
	equivalent           meter.Amounts
	compared             int
}

type fundingKey struct{ kind, user, id string }
type fundingTotals map[fundingKey]*fundingTotal

// The source chart, its drill-down, and the CSV must select the same
// population even when the surrounding log includes administrator tests.
func fundingModel(row meter.Row) bool {
	return row.Origin != meter.OriginTest && strings.HasPrefix(row.Capability, "model:") && !meter.IsProbe(row.Capability)
}

// Unknown dispatch evidence can hide a subscription. A partial selection
// amount must not appear as the complete plan estimate. Confirmed local
// refusals and known metered or included attempts do not affect it.
func uncertainPlan(src meter.FundingSource, row meter.Row) bool {
	if src.Mode == "unknown" {
		return true
	}
	return src.Mode == "mixed" && slices.ContainsFunc(row.Attempts, func(a meter.Attempt) bool {
		return a.FailureStage != "not_sent" && (a.Funding == nil || a.Funding.Mode != "paygo" && a.Funding.Mode != "free_pool")
	})
}

func (totals fundingTotals) add(row meter.Row, byUser bool) {
	totals.addSelection(row, row, byUser)
}

// A selected attempt contributes its own quantities and costs. Only the
// full receipt can establish the source and a single-attempt plan value.
func (totals fundingTotals) addSelection(row, measures meter.Row, byUser bool) {
	if !fundingModel(row) {
		return
	}
	src := requestFunding(row)
	// A local refusal has no usage source. Keep it in the request log.
	if src.Mode == "unsent" {
		return
	}
	key := fundingKey{id: src.Key()}
	if byUser {
		key.kind = usagePrincipalKind(row.PrincipalKind, row.User)
		key.user = row.User
	}
	t := totals[key]
	if t == nil {
		t = &fundingTotal{fundingGroup: fundingGroup{Mode: src.Mode, SubscriptionID: src.SubscriptionID, Label: src.Label, Provider: src.Provider, Plan: src.Plan}, User: key.user, PrincipalKind: key.kind, Quantities: map[string]float64{}, amounts: meter.Amounts{}, equivalent: meter.Amounts{}}
		totals[key] = t
	}
	t.Calls++
	t.incompletePlan = t.incompletePlan || uncertainPlan(src, row)
	if src.Mode == "subscription_quota" && len(src.MeteredEquivalent) > 0 {
		t.equivalent.AddCost(src.MeteredEquivalent)
		t.compared++
		if subscriptionEstimate(row, src) != nil {
			t.estimated++
		}
	}
	cost := requestCost(measures)
	t.amounts.AddCost(cost.Cost)
	t.PendingCostRows += cost.PendingCostRows
	t.EstimatedRequests += cost.EstimatedRequests
	for _, d := range measures.Dims {
		if d.Counted() {
			t.Quantities[d.Dim] += d.Quantity
		}
	}
}

// The ring covers the complete selection. Never label a partial estimate
// as the total, and never include a metered API charge in the plan subtotal.
func subscriptionSubtotal(groups []fundingTotal) map[string]float64 {
	total := meter.Amounts{}
	for _, group := range groups {
		if group.incompletePlan {
			return nil
		}
		if group.Mode != "subscription_quota" {
			continue
		}
		if len(group.SubscriptionEstimate) == 0 {
			return nil
		}
		total.AddCost(group.SubscriptionEstimate)
	}
	if len(total) == 0 {
		return nil
	}
	return total.Cost()
}

func (totals fundingTotals) list() []fundingTotal {
	out := make([]fundingTotal, 0, len(totals))
	for _, t := range totals {
		t.Cost = t.amounts.Cost()
		t.SubscriptionEstimate = nil
		if t.estimated == t.Calls {
			t.SubscriptionEstimate = t.equivalent.Cost()
		}
		t.MeteredEquivalent = nil
		if t.compared == t.Calls {
			t.MeteredEquivalent = t.equivalent.Cost()
		}
		out = append(out, *t)
	}
	slices.SortFunc(out, func(a, b fundingTotal) int {
		if a.Calls != b.Calls {
			return b.Calls - a.Calls
		}
		return strings.Compare(a.User+"/"+a.PrincipalKind+"/"+a.Key(), b.User+"/"+b.PrincipalKind+"/"+b.Key())
	})
	return out
}
