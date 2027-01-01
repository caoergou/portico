package gateway

import (
	"maps"
	"net/http"

	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

// Observe bytes accepted by the final writer, after protocol translation,
// model name projection and any restoration of redacted text.
type countedStream struct {
	http.ResponseWriter
	output *model.StreamOutputCounter
}

func (w countedStream) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	if n > 0 && n <= len(p) {
		w.output.Feed(p[:n])
	}
	return n, err
}

func (w countedStream) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Only visible text can be sized locally. A remote prompt, previous response,
// attachment or hosted tool may stand for an arbitrary amount of input.
func (q *modelRequest) textInputTokens() int {
	q.ensureDefaultIR()
	if q.ir == nil || !q.costBoundable() || !q.clientExecuted() || len(q.ir.Tools) > 0 || q.ir.Output != nil && q.ir.Output.Schema != nil {
		return 0
	}
	total := 0
	add := func(parts []model.IRPart) bool {
		for _, p := range parts {
			if p.Kind != model.PartText {
				return false
			}
			total += model.EstimateTextTokens(p.Text)
		}
		return true
	}
	if !add(q.ir.System) {
		return 0
	}
	for _, turn := range q.ir.Turns {
		if !add(turn.Parts) {
			return 0
		}
	}
	return total
}

// Keep the receipt separate from the pricing input. A guessed count must
// never affect replay decisions or replace even an explicit zero.
func (q *modelRequest) interruptedUsage(receipt pricing.Usage, delivered int) (pricing.Usage, bool) {
	_, hasIn := receipt["input_tokens"]
	_, hasOut := receipt["output_tokens"]
	if delivered <= 0 || hasIn && hasOut {
		return receipt, false
	}
	input := 0
	if !hasIn {
		// Counts for cached input may overlap the text. Do not bill it twice.
		if receipt["cache_read_tokens"] > 0 || receipt["cache_write_tokens"] > 0 {
			return receipt, false
		}
		input = q.textInputTokens()
		if input == 0 {
			return receipt, false
		}
	}
	usage := make(pricing.Usage, len(receipt)+2)
	maps.Copy(usage, receipt)
	if !hasIn {
		usage["input_tokens"] = float64(input)
	}
	if !hasOut {
		usage["output_tokens"] = float64(delivered)
	}
	return usage, true
}
