package meter

// RecordedRow is r as Record stores it, without an ID. It lets a caller that has
// just written r report the stored verdict on usage and cost without reading it
// back.
func RecordedRow(r Row) LedgerEvent {
	r.prepareCost()
	return rowToEvent("", r)
}

// RecordedSettlement is what SettleAttempt stores for intent: where the call went,
// status, HTTP status, token counts, cost and latency. An intent holds no counts
// of its own.
func RecordedSettlement(intent AttemptIntent, s AttemptSettlement) LedgerEvent {
	ev := LedgerEvent{
		Capability: intent.Capability, Plugin: intent.Plugin, ChannelID: intent.ChannelID,
		DeploymentID: intent.DeploymentID, UpstreamModel: intent.UpstreamModel, Protocol: intent.Protocol,
		Status: s.Status, HTTPStatus: s.HTTPStatus, LatencyMS: s.LatencyMS,
		InputTokens: s.InputTokens, OutputTokens: s.OutputTokens,
		CacheReadTokens: s.CacheReadTokens, CacheWriteTokens: s.CacheWriteTokens,
	}
	applySettlementAttribution(&ev, s)
	ev.Microdollars, ev.Currency, ev.PriceSource, ev.CostPending = resolveSettlementCost(s, false)
	if s.markEstimate(ev.Microdollars, ev.CostPending) && isValidSettlementStatus(s.Status) {
		ev.CostEstimated = true
		for _, count := range []*int64{s.InputTokens, s.OutputTokens, s.CacheReadTokens, s.CacheWriteTokens} {
			if _, _, bad := sanitizeTokenInput(count); bad {
				ev.CostEstimated = false
				break
			}
		}
	}
	return ev
}
