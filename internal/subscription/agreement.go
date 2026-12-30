package subscription

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/extension"
)

// A deployment operator obtains the agreement from a trusted provisioning
// system. The console may request a review, but cannot write these facts.
// The key is a local reference to a particular saved credential, not its
// value, an email, a display name, or a grant to any caller.
type Scope struct {
	Binding string        `json:"binding"`
	Targets []Destination `json:"targets"`
}

type Destination struct {
	Endpoint string `json:"endpoint"`
	Upstream string `json:"upstream"`
	Protocol string `json:"protocol"`
}

type Fee struct {
	Currency string `json:"currency"`
	Micros   *int64 `json:"micros"`
	Period   string `json:"period"`
}

// Terms of the organization agreement are separate from local per-call
// estimates and from supplier balance reports. An unknown fee stays absent.
type Terms struct {
	Product  string    `json:"product"`
	Region   string    `json:"region"`
	TermsURL string    `json:"terms_url"`
	Reviewed string    `json:"reviewed"`
	Expires  time.Time `json:"expires_at"`
	Use      string    `json:"use"`
	Overage  string    `json:"overage"`
	Purchase string    `json:"automatic_purchase"`
	Prepaid  string    `json:"balance_debit"`
	Fee      *Fee      `json:"plan_fee,omitempty"`
}

// SharedRouting is explicit permission from the operator's contract record.
// A read-only usage report, the API form and a common model name cannot grant it.
type SharedRouting struct {
	Authorized bool   `json:"authorized"`
	DataPolicy string `json:"data_policy"`
}

// ProviderPlugin is the installation reviewed by the deployment operator.
// The activation changes even when the same version is reinstalled.
type ProviderPlugin struct {
	ID         string `json:"id"`
	Origin     string `json:"origin"`
	Digest     string `json:"digest"`
	Version    string `json:"version"`
	Activation int64  `json:"activation"`
}

type Agreement struct {
	Plugin        *ProviderPlugin `json:"provider_plugin,omitempty"`
	SharedRouting *SharedRouting  `json:"shared_routing,omitempty"`
	Instance      *Instance       `json:"instance,omitempty"`
	Schema        int             `json:"schema"`
	Scope
	Terms
}

const (
	MemberAPI          = "organization_members"
	ServiceAPI         = "organization_members_and_services"
	Unverified         = "unverified"
	Expired            = "expired"
	OutOfScope         = "outside_agreement"
	ExtraCost          = "extra_cost"
	AutomationConflict = "automation_conflict"
)

var feeCurrency = regexp.MustCompile(`^[A-Z]{3}$`)
var bindingPattern = regexp.MustCompile(`^sub_[0-9a-f]{32}$`)

// Read only a single regular file under the operator-owned directory.
// Re-read for authorization so replacing or removing a record takes effect
// without a process restart. Never send a model probe to check a spending cap.
func ReadAgreement(path string, scope Scope) Agreement {
	if path == "" || !bindingPattern.MatchString(scope.Binding) {
		return Agreement{}
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return Agreement{}
	}
	defer root.Close()
	data, err := extension.Read(root, scope.Binding+".json")
	var a Agreement
	if err != nil || extension.Decode(data, &a) != nil {
		return Agreement{}
	}
	return a
}

func labelOK(s string) bool {
	return s != "" && len(s) <= 120 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (a Agreement) Check(scope Scope, knownTerms string, now time.Time) string {
	if a.Schema != 1 || !a.Instance.valid() || a.Binding != scope.Binding || !bindingPattern.MatchString(a.Binding) || !labelOK(a.Product) || !labelOK(a.Region) {
		return Unverified
	}
	link, err := url.Parse(a.TermsURL)
	if err != nil || link.Scheme != "https" || link.Hostname() == "" || link.User != nil || link.RawQuery != "" || len(a.TermsURL) > 512 || knownTerms != "" && knownTerms != a.TermsURL {
		return Unverified
	}
	reviewed, err := time.Parse(time.DateOnly, a.Reviewed)
	if err != nil || reviewed.After(now) || !a.Expires.After(reviewed) {
		return Unverified
	}
	if !now.Before(a.Expires) {
		return Expired
	}
	if fee := a.Fee; fee != nil && (fee.Micros == nil || *fee.Micros < 0 || *fee.Micros > 1<<53-1 || !feeCurrency.MatchString(fee.Currency) || !slices.Contains([]string{"hour", "day", "week", "month", "year", "term"}, fee.Period)) {
		return Unverified
	}
	if a.Use != MemberAPI && a.Use != ServiceAPI {
		return OutOfScope
	}
	if a.Overage != "provider_stop" || a.Purchase != "off" || a.Prepaid != "off" {
		return ExtraCost
	}
	if len(scope.Targets) == 0 || len(a.Targets) == 0 {
		return OutOfScope
	}
	for _, d := range scope.Targets {
		if d.Endpoint == "" || d.Upstream == "" || d.Protocol == "" || !slices.Contains(a.Targets, d) {
			return OutOfScope
		}
	}
	return ""
}

func (a Agreement) Reference() string {
	data, err := json.Marshal(a)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
