package gateway

import (
	"errors"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

const skipFormatRefused = "format_refused"

// formatRefused reports whether a provider refused the request in a way that may
// only concern the wire format it was sent in. A provider can serve one model on
// a Chat and a Messages endpoint that accept different parameters, so an
// unclassified 400 or 422 lets the request try a route of another format once.
// It needs a complete provider answer without usage and nothing sent to the
// client (INV-02); a classified refusal (context length, content) stays final.
func formatRefused(allowFallback, managed, committed, hasFirstByte bool, u pricing.Usage, status int, err, ctxErr error) bool {
	if !allowFallback || !managed || err == nil || committed || hasFirstByte || len(u) > 0 || ctxErr != nil {
		return false
	}
	if status != http.StatusBadRequest && status != http.StatusUnprocessableEntity {
		return false
	}
	if errors.Is(err, model.ErrAcceptanceUnknown) || errors.Is(err, model.ErrRequestTranslation) {
		return false
	}
	var answer *model.ProviderError
	return errors.As(err, &answer) && answer.Status == status && failureClassOf(err) == provider.FailureNone
}

// avoidToolBlindRoutes drops routes whose saved tool-call test failed when the
// request declares tools and another candidate has passed that test. Some
// endpoints answer 200 without ever showing the tools to the model, which no
// retry can detect. Without a passing route the candidates stay as they are:
// a missing or failed test alone never takes a model away.
func (g *Gateway) avoidToolBlindRoutes(q *modelRequest, cands []candidate) []candidate {
	if tools, _ := q.body["tools"].([]any); len(tools) == 0 || len(cands) < 2 {
		return cands
	}
	rows := g.channels.snapshot()
	outcome := func(c candidate) string {
		for _, row := range rows {
			if row.ID != c.deploymentID {
				continue
			}
			for _, p := range g.featureProbeResults(row) {
				if !p.Current || p.Feature != "tool_call" || p.Protocol != row.Protocol {
					continue
				}
				if p.Status == "passed" || p.Status == "failed" && (p.Detail == "no_tool_call" || p.Detail == "upstream_error") {
					return p.Status
				}
			}
		}
		return ""
	}
	results := make([]string, len(cands))
	for i, c := range cands {
		results[i] = outcome(c)
	}
	if !slices.Contains(results, "passed") || !slices.Contains(results, "failed") {
		return cands
	}
	kept := make([]candidate, 0, len(cands))
	for i, c := range cands {
		if results[i] != "failed" {
			kept = append(kept, c)
		}
	}
	return kept
}
