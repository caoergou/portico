package gateway

import (
	"bytes"
	"encoding/json"
	"math"

	"github.com/caoergou/tollarch/internal/pricing"
)

// Keep repeated fields in wire order. A later empty object must never erase
// an earlier charge. Ignore the (potentially large) vectors and documents.
type retrievalFields []json.RawMessage

func (f *retrievalFields) UnmarshalJSON(raw []byte) error {
	*f = append(*f, bytes.Clone(raw))
	return nil
}

// A receipt can give a valid token count and still omit part of the cost.
// Return both the known quantities and whether the total is uncertain.
func readRetrievalReceipt(raw []byte) (pricing.Usage, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, false
	}
	receipt := retrievalReceipt{}
	receipt.read(raw, 0)
	return receipt.known, receipt.incomplete
}

type retrievalReceipt struct {
	known      pricing.Usage
	incomplete bool
}

func (r *retrievalReceipt) read(raw []byte, depth int) {
	var fields struct {
		Usage         retrievalFields `json:"usage"`
		UsageMetadata retrievalFields `json:"usageMetadata"`
		Meta          struct {
			Tokens retrievalFields `json:"tokens"`
			Billed retrievalFields `json:"billed_units"`
		} `json:"meta"`
		Error    retrievalFields `json:"error"`
		Response retrievalFields `json:"response"`
		Message  retrievalFields `json:"message"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.UsageMetadata != nil {
		r.incomplete = true
	}
	r.counts(fields.Usage, false)
	r.counts(fields.Meta.Tokens, false)
	r.counts(fields.Meta.Billed, true)
	for _, group := range []retrievalFields{fields.Error, fields.Response, fields.Message} {
		for _, child := range group {
			switch child[0] {
			case '"': // ordinary error text
			case '{':
				// A nested response is evidence of execution, not a clean
				// rejection. Retain its counters within a bounded depth.
				if depth > 0 {
					r.incomplete = true
				}
				if depth < 3 {
					r.read(child, depth+1)
				}
			default:
				r.incomplete = true
			}
		}
	}
}

func (r *retrievalReceipt) counts(fields retrievalFields, billed bool) {
	if len(fields) > 1 {
		r.incomplete = true
	}
	for _, raw := range fields {
		counts, err := decodeStrictJSONObject(raw)
		if err != nil || len(counts) == 0 {
			r.incomplete = true
			continue
		}
		for name, value := range counts {
			switch {
			case !billed && (name == "prompt_tokens" || name == "input_tokens" || name == "total_tokens"):
				name = "input_tokens"
			case billed && name == "search_units":
			default:
				r.incomplete = true
				continue
			}
			number, ok := value.(json.Number)
			n, err := number.Float64()
			if !ok || err != nil || n < 0 || n > 1<<53-1 || math.Trunc(n) != n {
				r.incomplete = true
				continue
			}
			if r.known == nil {
				r.known = pricing.Usage{}
			}
			if prior, exists := r.known[name]; exists && prior != n {
				r.incomplete = true
				n = max(n, prior)
			}
			r.known[name] = n
		}
	}
}
