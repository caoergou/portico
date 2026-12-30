package gateway

import "github.com/caoergou/tollarch/internal/meter"

// Read the original declaration before any protocol conversion. A tool
// result in the conversation does not declare a tool for this request.
func (q *modelRequest) slotNeeds(revision int64, pin string, prefs ProviderPrefs, requiresZDR bool) *meter.SlotNeeds {
	if revision == 0 || q.ir == nil {
		return nil
	}
	tools, _ := q.body["tools"].([]any)
	return &meter.SlotNeeds{
		Hosted:     q.ir.HasHostedTools || q.body["web_search_options"] != nil,
		Tools:      len(tools) > 0,
		Bound:      pin != "" || q.ir.HasServerStateItems || q.boundHistory(),
		Restricted: !prefs.IsZero() || requiresZDR,
	}
}
