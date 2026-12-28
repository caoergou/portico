package provider

import (
	"regexp"
	"strings"
)

// Form describes the account form rules of one supplier. The console reads it
// from the provider list instead of naming suppliers in page code.
type Form struct {
	// ServiceAccountAddresses lists the only addresses that may receive a
	// service account key. Placeholders are {project} and {location}; one
	// placeholder that appears twice must have the same value both times.
	ServiceAccountAddresses []string `json:"service_account_addresses,omitempty"`
	// IAMAddresses lists the only addresses that may receive an AWS IAM
	// credential. Placeholders use {region}.
	IAMAddresses []string `json:"iam_addresses,omitempty"`
	// ModelPrefix is the publisher prefix every model ID carries.
	ModelPrefix string `json:"model_prefix,omitempty"`
	// StageEachModel saves the chosen models disabled and tests each one
	// before enabling it, instead of publishing them in one batch.
	StageEachModel bool `json:"stage_each_model,omitempty"`
}

// AddressPlaceholders is the grammar the console applies to the same templates.
var AddressPlaceholders = map[string]string{
	"project":  `[a-z0-9][a-z0-9-]{0,62}`,
	"location": `[a-z]+-[a-z]+[0-9]+`,
	"region":   `[a-z]{2}(?:[-][a-z]{1,16}){1,3}[-][0-9]{1,2}`,
}

var placeholder = regexp.MustCompile(`\{([a-z]+)\}`)

// addressMatches compares the literal address with a template: an exact
// scheme, host and path, an optional final slash, and nothing else.
func addressMatches(template, base string) bool {
	var pattern strings.Builder
	pattern.WriteString("^")
	names := []string{}
	last := 0
	for _, m := range placeholder.FindAllStringSubmatchIndex(template, -1) {
		name := template[m[2]:m[3]]
		grammar, ok := AddressPlaceholders[name]
		if !ok {
			return false
		}
		pattern.WriteString(regexp.QuoteMeta(template[last:m[0]]))
		pattern.WriteString("(" + grammar + ")")
		names = append(names, name)
		last = m[1]
	}
	pattern.WriteString(regexp.QuoteMeta(template[last:]) + "/?$")
	found := regexp.MustCompile(pattern.String()).FindStringSubmatch(base)
	if found == nil {
		return false
	}
	seen := map[string]string{}
	for i, name := range names {
		if value, ok := seen[name]; ok && value != found[i+1] {
			return false
		}
		seen[name] = found[i+1]
	}
	return true
}

// AcceptsServiceAccount reports whether a supplier may receive a service
// account key at this literal address.
func AcceptsServiceAccount(providerID, base string) bool {
	d, ok := Lookup(providerID)
	if !ok || d.Form == nil {
		return false
	}
	for _, template := range d.Form.ServiceAccountAddresses {
		if addressMatches(template, base) {
			return true
		}
	}
	return false
}

// AcceptsIAMCredential reports whether a supplier may receive an AWS IAM
// credential at this literal address.
func AcceptsIAMCredential(providerID, base string) bool {
	d, ok := Lookup(providerID)
	if !ok || d.Form == nil {
		return false
	}
	for _, template := range d.Form.IAMAddresses {
		if addressMatches(template, base) {
			return true
		}
	}
	return false
}
