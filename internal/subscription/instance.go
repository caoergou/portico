package subscription

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"

	"github.com/caoergou/tollarch/internal/extension"
)

// Instance contains non-secret, opaque references from the operator's
// provisioning system. It is never accepted from an API connection form.
// Two accounts may draw from one plan. A shared allowance alone does not
// imply that the accounts belong to the same plan or can exchange history.
type Instance struct {
	// Omission leaves the relation between several resources unknown.
	LimitPolicy  string   `json:"limit_policy,omitempty"`
	Issuer       string   `json:"issuer"`
	Organization string   `json:"organization"`
	Subscription string   `json:"subscription"`
	Account      string   `json:"account"`
	Project      string   `json:"project"`
	Allowances   []string `json:"allowances,omitempty"`
}

func (i *Instance) valid() bool {
	if i == nil {
		return true
	}
	for _, id := range []string{i.Issuer, i.Organization, i.Subscription, i.Account, i.Project} {
		if !extension.ValidID(id) {
			return false
		}
	}
	if len(i.Allowances) > 32 || i.LimitPolicy != "" && (i.LimitPolicy != "simultaneous" || len(i.Allowances) < 2) {
		return false
	}
	for idx, id := range i.Allowances {
		if !extension.ValidID(id) || slices.Contains(i.Allowances[:idx], id) {
			return false
		}
	}
	return true
}

// Attribution is the public-to-operators projection. It contains neither
// credential material nor the provisioning system's identifiers.
type Attribution struct {
	Subscription string   `json:"subscription_id"`
	Account      string   `json:"account_ref,omitempty"`
	Project      string   `json:"project_ref,omitempty"`
	Allowances   []string `json:"allowance_refs,omitempty"`
	Product      string   `json:"product"`
}

// Attribution is called after checking the issuer's agreement. Without
// instance evidence a local history is scoped to a single reviewed agreement.
// Keeping the same key cannot prove continuity across a change of plan.
func (a Agreement) Attribution() Attribution {
	result := Attribution{Product: a.Product}
	i := a.Instance
	if i == nil {
		sum := sha256.Sum256([]byte("local:" + a.Reference()))
		result.Subscription = fmt.Sprintf("sub_%x", sum[:16])
		return result
	}
	issuer, err := url.Parse(a.TermsURL)
	if err != nil || !i.valid() {
		return Attribution{}
	}
	ref := func(kind, id string) string {
		raw, _ := json.Marshal([]string{kind, issuer.Host, i.Issuer, i.Organization, a.Region, id})
		sum := sha256.Sum256(raw)
		return fmt.Sprintf("%s_%x", kind, sum[:16])
	}
	result.Subscription = ref("sub", i.Subscription)
	result.Account = ref("acct", i.Account)
	result.Project = ref("proj", i.Project)
	for _, id := range i.Allowances {
		result.Allowances = append(result.Allowances, ref("limit", id))
	}
	slices.Sort(result.Allowances)
	return result
}

// AllowanceSubjects links the private entitlement identified in the agreement
// to its scoped operator reference. Keep this mapping out of the admin API.
func (a Agreement) AllowanceSubjects() map[string]string {
	result := map[string]string{}
	if a.Instance == nil || !a.Instance.valid() {
		return result
	}
	one := *a.Instance
	a.Instance = &one
	for _, id := range one.Allowances {
		one.Allowances = []string{id}
		if refs := a.Attribution().Allowances; len(refs) == 1 {
			result[refs[0]] = id
		}
	}
	return result
}

// Matches checks the frozen projection as well as the agreement digest.
// This also prevents a damaged settings row from supplying another ID.
func (a Agreement) Matches(recorded *Attribution) bool {
	if recorded == nil {
		return a.Instance == nil
	}
	actual := a.Attribution()
	return actual.Subscription != "" && actual.Subscription == recorded.Subscription && actual.Product == recorded.Product && actual.Account == recorded.Account && actual.Project == recorded.Project && slices.Equal(actual.Allowances, recorded.Allowances)
}
