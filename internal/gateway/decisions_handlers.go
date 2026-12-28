package gateway

import (
	"errors"
	"io"
	"net/http"

	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/model"
)

const (
	maxDecisionRequestBytes = 1 << 20 // 1 MiB inbound request body cap
)

// handleDecisions implements POST /v1/decisions (calibrated structured judgment:
// boolean yes/no, bounded choice routing, and multi-criteria rubric scoring).
//
// Dual-mode execution:
//  1. Native pass-through when every resolved route declares protocol == "portico-decision".
//  2. Direct Canonical IR projection (OriginProtocol: ProtocolDecision) onto Portico's
//     universal multi-protocol model dispatcher (Chat / Responses / Anthropic Messages / Gemini),
//     automatically inheriting entitlements, ReserveTx quota holds, B7 billing policies,
//     GUARD1b text redaction/restoration, failover, and ledger audit traces with zero
//     intermediate chatAPI HTTP loopback serialization.
func (g *Gateway) handleDecisions(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxDecisionRequestBytes)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if isMaxBytesError(err) {
			writeActionableError(w, http.StatusRequestEntityTooLarge, "request_too_large", "invalid_request_error", false, nil)
			return
		}
		g.failBody(w, r, "model:", badRequestCause("Send a valid JSON object.", err), writeErr)
		return
	}
	body, err := decodeStrictJSONObject(raw)
	if err != nil {
		writeErr(w, badRequestHint("Send a valid JSON object."))
		return
	}

	ir, spec, decErr := model.DecodeDecisionToCanonical(body)
	if decErr != nil {
		var verr *model.DecisionValidationError
		if errors.As(decErr, &verr) {
			writeErr(w, decisionValidationHint(verr.Code))
			return
		}
		writeErr(w, badRequestHint("Invalid decision request."))
		return
	}

	show := g.showProviders()
	if err := hiddenProviderFieldError(show, body); err != nil {
		writeRoutingPolicyError(w, decisionAPI, err)
		return
	}
	bodyCopy := copyBody(body)
	pp, ppErr := extractMemberRoutingPolicy(show, bodyCopy)
	if ppErr != nil {
		writeRoutingPolicyError(w, decisionAPI, ppErr)
		return
	}

	// Mode 1: Native portico-decision upstream passthrough.
	if nativeCands := g.peekNativeDecisionCandidates(r, ir.PublicModel, pp, show); len(nativeCands) > 0 {
		r = g.withTask(r, nil)
		asked := recordedModelName(ir.PublicModel)
		first := nativeCands[0]
		if first.slotRevision != 0 && asked != "" {
			w.Header().Set("X-Portico-Slot", asked)
		}
		if g.rejectPausedSession(w, r, first, asked, decisionAPI, writeErr) {
			return
		}
		outbound := map[string]any{
			"mode":  spec.Mode,
			"input": spec.Input,
		}
		if spec.Context != "" {
			outbound["context"] = spec.Context
		}
		if len(spec.Options) > 0 {
			outbound["options"] = spec.Options
		}
		if len(spec.Rubric) > 0 {
			outbound["rubric"] = spec.Rubric
		}
		g.dispatchRetrievalRequest(w, r, asked, nativeCands, pp, show, outbound, "/decisions", parseEmbeddingsUsage, nil)
		return
	}

	// Mode 2: Direct Canonical IR dispatch across Chat / Responses / Anthropic Messages / Gemini.
	var pid string
	if p := principalFrom(r.Context()); p != nil {
		pid = p.User
		if pid == "" {
			pid = p.KeyID
		}
	}
	q := modelRequest{
		api:           decisionAPI,
		header:        r.Header,
		showProviders: show,
		principalID:   pid,
		stream:        false,
		body:          bodyCopy,
		ir:            ir,
	}
	g.runModelRequest(w, r, &q, ir.PublicModel, pp, writeErr)
}

// Only inspect candidates here. Admission and its ledger side effects belong to the selected mode.
func (g *Gateway) peekNativeDecisionCandidates(r *http.Request, asked string, pp ProviderPrefs, show bool) []candidate {
	cands, err := g.requestCandidates(r, asked, pp, requestPin(r.Header), show)
	if err != nil {
		return nil
	}
	for _, c := range cands {
		if c.m == nil || c.m.Upstream.Protocol != catalog.ProtocolDecision {
			return nil
		}
	}
	return cands
}

func decisionValidationHint(code string) error {
	switch code {
	case "missing_model":
		return badRequestHint("Specify a model name in the \"model\" field.")
	case "missing_input":
		return badRequestHint("Specify a non-empty evaluation prompt in \"input\" or \"prompt\".")
	case "choice_min_options":
		return badRequestHint("Choice mode requires at least 2 non-empty strings in \"options\".")
	case "rubric_min_criteria":
		return badRequestHint("Rubric mode requires at least 1 criterion in \"rubric\".")
	case "invalid_mode":
		return badRequestHint("Invalid \"mode\": must be one of \"boolean\", \"choice\", or \"rubric\".")
	case "options_type":
		return badRequestHint("\"options\" must be an array of strings.")
	case "options_max":
		return badRequestHint("\"options\" may contain at most 64 items.")
	case "options_entry":
		return badRequestHint("Each entry in \"options\" must be a non-empty string.")
	case "rubric_type":
		return badRequestHint("\"rubric\" must be an array of criterion objects.")
	case "rubric_max":
		return badRequestHint("\"rubric\" may contain at most 32 criteria.")
	case "rubric_entry":
		return badRequestHint("Each entry in \"rubric\" must be an object with a \"name\" field.")
	case "rubric_name":
		return badRequestHint("Each criterion in \"rubric\" requires a non-empty \"name\".")
	default:
		return badRequestHint("Send a valid JSON object.")
	}
}
