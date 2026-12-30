package subscription

import (
	"crypto/sha256"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/extension"
)

var subjectID = regexp.MustCompile(`^(acct|proj)_[0-9a-f]{32}$`)
var allowanceID = regexp.MustCompile(`^limit_[0-9a-f]{32}$`)

// Receipt binds one reader to its resource, origin and original validity.
// AllowanceReceipt compares observations across different readers.
func (r Report) Receipt() [32]byte {
	r.Plugin = ""
	r.Observed = r.Observed.UTC()
	r.ValidUntil = r.ValidUntil.UTC()
	body, _ := json.Marshal(r)
	return sha256.Sum256(body)
}

// Metadata supplied by the reader never authorizes inference or a purchase.
// The series identifies the plan revision, including a purchase or early renewal.
// SharedEvidence preserves a confirmed supplier withdrawal as ordering evidence
// past its display TTL. Absence from a roster or a reader failure affects
// only that reader. Neither can withdraw another reader's balance.
func (r Report) supplierOrigin() bool { return r.Origin == "provider_api" || r.Origin == "import" }

func (r Report) SharedEvidence(now time.Time) bool {
	return r.Allowance != "" && r.Entitlement != "" && r.supplierOrigin() &&
		(r.State == "ok" && now.Before(r.ValidUntil) || r.State == "unavailable" && r.Withdrawn)
}

// A linked receipt represents a single billing subject. Different scopes
// require separate allowance IDs, even when one export describes both.
func (r Report) AllowanceSubject() string {
	if len(r.Windows) == 0 {
		return ""
	}
	return r.Windows[0].Subject
}

func (r Report) validTerms() bool {
	if r.Allowance != "" {
		for _, w := range r.Windows {
			if w.Subject != r.AllowanceSubject() || (w.Scope == "account" || w.Scope == "project") && w.Subject == "" {
				return false
			}
		}
	}
	if r.Withdrawn && (r.State != "unavailable" || r.Entitlement == "" || !r.supplierOrigin()) {
		return false
	}
	if r.Entitlement != "" && !extension.ValidID(r.Entitlement) || r.Allowance != "" && (r.Entitlement == "" || !allowanceID.MatchString(r.Allowance)) || !slices.Contains([]string{"", "import", "provider_api", "local_estimate"}, r.Origin) ||
		r.Series != "" && !extension.ValidID(r.Series) || len(r.DebitOrder) > 6 {
		return false
	}
	for i, v := range r.DebitOrder {
		if !slices.Contains([]string{"included", "bonus", "prepaid", "shared", "metered", "stop"}, v) ||
			slices.Contains(r.DebitOrder[:i], v) || (v == "stop" || v == "metered") && i+1 != len(r.DebitOrder) ||
			v == "metered" && r.Overage == "off" || v == "stop" && r.Overage == "on" {
			return false
		}
	}
	return true
}

func (w Window) validScope() bool {
	if w.RollingSeconds != nil && (w.Kind != "rolling" || *w.RollingSeconds <= 0 || *w.RollingSeconds > 366*24*3600) {
		return false
	}
	if w.Subject != "" && (!subjectID.MatchString(w.Subject) ||
		!(w.Scope == "account" && strings.HasPrefix(w.Subject, "acct_") || w.Scope == "project" && strings.HasPrefix(w.Subject, "proj_"))) {
		return false
	}
	if (w.Unit == "currency") != (w.Currency != "") || w.Currency != "" && !feeCurrency.MatchString(w.Currency) ||
		!slices.Contains([]string{"", "organization", "project", "account", "model", "tool"}, w.Scope) ||
		!slices.Contains([]string{"", "calendar", "anniversary", "first_use"}, w.Schedule) ||
		w.Schedule != "" && w.Kind != "fixed" && w.Kind != "resetting" {
		return false
	}
	if w.Timezone != "" {
		if len(w.Timezone) > 64 || w.Timezone == "Local" {
			return false
		}
		if _, err := time.LoadLocation(w.Timezone); err != nil {
			return false
		}
	}
	if len(w.Models) > 64 || w.Scope == "model" && len(w.Models) == 0 ||
		(w.Scope == "tool") != (w.Tool != "") || w.Tool != "" && !extension.ValidID(w.Tool) {
		return false
	}
	for i, id := range w.Models {
		if id == "" || len(id) > 128 || strings.IndexFunc(id, func(c rune) bool {
			return !unicode.IsPrint(c) || unicode.IsSpace(c)
		}) != -1 || slices.Contains(w.Models[:i], id) {
			return false
		}
	}
	// Activity summaries have no capacity or recovery semantics.
	return w.Kind != "usage" || (!w.Blocked && (w.Start == nil) == (w.End == nil))
}

func (g Grant) validTerms(observed time.Time) bool {
	if g.ConsumedAt != nil && (g.ConsumedAt.IsZero() || g.ConsumedAt.After(observed)) {
		return false
	}
	return g.Usable == nil || (*g.Usable >= 0 && *g.Usable <= *g.Count &&
		(g.Available == nil || (*g.Usable > 0) == *g.Available))
}

func (g Grant) usable() *int {
	if g.Usable != nil {
		return g.Usable
	}
	if *g.Count == 0 || g.Available != nil && !*g.Available {
		return new(int)
	}
	if g.Available == nil {
		return nil
	}
	return g.Count
}
