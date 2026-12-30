package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/guardrails"
)

type guardrailPolicyResponse struct {
	Action               guardrails.Action `json:"action"`
	EnableSecrets        bool              `json:"enable_secrets"`
	EnablePII            bool              `json:"enable_pii"`
	ExemptPrivateChannel bool              `json:"exempt_private_channel"`
	CustomPatterns       []string          `json:"custom_patterns,omitempty"`
	Revision             int64             `json:"revision"`
	OffKinds             []string          `json:"off_kinds"`
	// Rules is what this policy looks for, from the rules themselves.
	Rules []guardrailRule `json:"rules"`
}

type guardrailRule struct {
	guardrails.RuleInfo
	// TurnedOffBy and TurnedOffAt are kept with the policy. They are missing
	// for a kind that was never turned off.
	TurnedOffBy string     `json:"turned_off_by,omitempty"`
	TurnedOffAt *time.Time `json:"turned_off_at,omitempty"`
}

// guardrailPolicyInput changes the fields it holds and keeps the others.
type guardrailPolicyInput struct {
	Action               *string  `json:"action"`
	EnableSecrets        *bool    `json:"enable_secrets"`
	EnablePII            *bool    `json:"enable_pii"`
	OffKinds             []string `json:"off_kinds"`
	ExemptPrivateChannel *bool    `json:"exempt_private_channel"`
	CustomPatterns       []string `json:"custom_patterns"`
	MinScore             *float64 `json:"min_score"`
}

func (in guardrailPolicyInput) apply(pol guardrails.Policy) (guardrails.Policy, error) {
	if in.Action != nil {
		act, err := guardrails.ParseAction(*in.Action)
		if err != nil {
			return pol, badRequestHint("Choose guardrail action off, audit, redact_only, redact_restore, or block.")
		}
		if pol.Action == guardrails.ActionOff && act != guardrails.ActionOff {
			// An older console cleared this flag when it turned the guardrail off.
			pol.EnableSecrets = true
		}
		pol.Action = act
	}
	if in.EnableSecrets != nil {
		pol.EnableSecrets = *in.EnableSecrets
	}
	if in.EnablePII != nil {
		pol.EnablePII = *in.EnablePII
	}
	if in.OffKinds != nil {
		pol.OffKinds = slices.Clone(in.OffKinds)
	}
	if in.ExemptPrivateChannel != nil {
		pol.ExemptPrivateChannel = *in.ExemptPrivateChannel
	}
	if in.CustomPatterns != nil {
		pol.CustomPatterns = slices.Clone(in.CustomPatterns)
	}
	if in.MinScore != nil {
		pol.MinScore = *in.MinScore
	}
	return pol, nil
}

func (g *Gateway) guardrailAdmin(next http.HandlerFunc) http.HandlerFunc {
	check := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		w.Header().Set("Cache-Control", "no-store")
		check(w, r)
	}
}

func (g *Gateway) guardrailPolicyResponse(p savedGuardrailPolicy, rev int64) guardrailPolicyResponse {
	return guardrailPolicyResponse{
		Action:               p.Action,
		EnableSecrets:        p.EnableSecrets,
		EnablePII:            p.EnablePII,
		ExemptPrivateChannel: p.ExemptPrivateChannel,
		CustomPatterns:       p.CustomPatterns,
		Revision:             rev,
		OffKinds:             nonNil(p.OffKinds),
		Rules:                g.guardrailRules(p),
	}
}

// guardrailRules adds who turned a kind off.
func (g *Gateway) guardrailRules(p savedGuardrailPolicy) []guardrailRule {
	var names map[string]string
	if len(p.TurnedOff) > 0 && g.Access != nil {
		names = map[string]string{}
		for _, person := range g.Access.People() {
			names[person.User] = person.Name
		}
	}
	var out []guardrailRule
	for _, r := range p.Rules() {
		rule := guardrailRule{RuleInfo: r}
		if off, ok := p.TurnedOff[r.Category]; ok && !r.Selected {
			rule.TurnedOffBy, rule.TurnedOffAt = firstNonEmptyStr(names[off.By], off.By), &off.At
		}
		out = append(out, rule)
	}
	return out
}

// guardrailRemainsView is what an administrator can still learn of a damaged policy.
func (g *Gateway) guardrailRemainsView() *guardrailRemainsView {
	g.guardrails.mu.RLock()
	defer g.guardrails.mu.RUnlock()
	return g.guardrails.remains.view()
}

func (g *Gateway) handleGetGuardrails(w http.ResponseWriter, r *http.Request) {
	saved, rev, err := g.savedGuardrails(r.Context())
	if err != nil {
		if alert := g.GuardrailAlert(r.Context()); alert != nil && alert.State == "unusable" {
			ensureRequestID(w)
			id := w.Header().Get("X-Tollarch-Request-Id")
			lang := negotiateServerLocale(r.Header.Get("Accept-Language"))
			w.Header().Add("Vary", "Accept-Language")
			msg := localized(errorCatalog["guardrail_policy_unusable"], lang)
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error": map[string]any{
					"type":       "guardrail_policy_unusable",
					"code":       "guardrail_policy_unusable",
					"message":    msg.message,
					"next_step":  msg.next,
					"request_id": id,
				},
				"revision": alert.Revision,
				"enforced": alert.Enforced,
				"saved":    g.guardrailRemainsView(),
			})
			return
		}
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, g.guardrailPolicyResponse(saved, rev))
}

// guardrailKindError explains a refused choice of kinds, or returns nil.
func guardrailKindError(err error) error {
	switch {
	case errors.Is(err, guardrails.ErrInvalidKind):
		return badRequestHint("List only kinds in off_kinds that GET /admin/api/guardrails returns with can_turn_off. The Tollarch key is always checked.")
	case errors.Is(err, guardrails.ErrRequiredKind):
		return badRequestHint("Tollarch keys are always checked while the guardrail is on. Keep enable_secrets true and list the kinds to turn off in off_kinds.")
	}
	return nil
}

func (g *Gateway) handlePutGuardrails(w http.ResponseWriter, r *http.Request) {
	var in struct {
		guardrailPolicyInput
		Revision       *int64 `json:"revision"`
		ReplaceDamaged bool   `json:"replace_damaged"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), &in); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, err)
			return
		}
		writeErr(w, badRequestHint("Send a valid guardrail policy JSON object."))
		return
	}
	if in.Action == nil || (in.Revision != nil && *in.Revision < 0) {
		writeErr(w, badRequestHint("Specify a valid guardrail action."))
		return
	}
	saved, rev, err := g.updateGuardrailPolicy(r.Context(), in.apply, in.Revision, in.ReplaceDamaged, g.auditActor(w, r))
	var bad badRequestError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, g.guardrailPolicyResponse(saved, rev))
	case errors.As(err, &bad):
		writeErr(w, err)
	case errors.Is(err, access.ErrQuotaSettingsConflict):
		writeErr(w, err)
	case guardrailKindError(err) != nil:
		writeErr(w, guardrailKindError(err))
	case errors.Is(err, guardrails.ErrInvalidPattern), errors.Is(err, guardrails.ErrInvalidAction), errors.Is(err, guardrails.ErrInvalidPolicy):
		writeErr(w, badRequestHint("Review the guardrail policy action, score, and custom patterns."))
	default:
		writeErr(w, errLedgerUnavailable)
	}
}

func (g *Gateway) handleDryRunGuardrails(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text   *string               `json:"text"`
		IsJSON *bool                 `json:"is_json"`
		Policy *guardrailPolicyInput `json:"policy"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 64<<10), &in); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, err)
			return
		}
		writeErr(w, badRequestHint("Send a valid guardrail dry-run JSON request."))
		return
	}
	if in.Text == nil {
		writeErr(w, badRequestHint("Provide sample text for the guardrail dry-run."))
		return
	}

	saved, _, err := g.savedGuardrails(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	cur := saved.Policy
	pol := cur
	if in.Policy != nil {
		if pol, err = in.Policy.apply(cur); err != nil {
			writeErr(w, err)
			return
		}
		if g.PublicDemo != nil {
			if err := guardrails.ValidatePublicDemoPatterns(pol.CustomPatterns); err != nil {
				writeErr(w, badRequestHint("Review the guardrail dry-run sample and custom patterns."))
				return
			}
		}
		if err = guardrailKindError(cur.ValidateChange(pol)); err != nil {
			writeErr(w, err)
			return
		}
	}

	sample := []byte(*in.Text)
	isJSON := false
	if in.IsJSON != nil {
		isJSON = *in.IsJSON
	} else {
		trimmed := bytes.TrimSpace(sample)
		if (bytes.HasPrefix(trimmed, []byte("{")) || bytes.HasPrefix(trimmed, []byte("["))) && json.Valid(trimmed) {
			isJSON = true
		}
	}

	res, err := DryRunEgressGuard(pol, "dry-run-sandbox", sample, isJSON)
	if err != nil {
		writeErr(w, badRequestHint("Review the guardrail dry-run sample and custom patterns."))
		return
	}

	writeJSON(w, http.StatusOK, struct {
		DryRunGuardrailResult
		RedactedText      string   `json:"redacted_text"`
		MatchedCategories []string `json:"matched_categories,omitempty"`
		Count             int      `json:"count"`
	}{
		DryRunGuardrailResult: res,
		RedactedText:          res.Preview,
		MatchedCategories:     res.RuleCategories,
		Count:                 res.RedactedCount,
	})
}
