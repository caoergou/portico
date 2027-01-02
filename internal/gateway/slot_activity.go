package gateway

import "github.com/caoergou/tollarch/internal/meter"

// A write rechecks the ledger outside the configuration mutex. A request
// with additional requirements can still start and finish during that scan.
// Compare the slot's generation again under the publication lock. Do not
// hold this lock while making a provider call or reading the usage history.
type slotActivity struct {
	generation uint64
	pending    int
}

func (s *modelSlotState) activityFor(name string) slotActivity {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.activity[name]
}

// Ordinary in-flight text keeps its selected route. Keep special requirements
// visible until the ledger listener publishes the observation.
func (s *modelSlotState) observe(c *Call, needs *meter.SlotNeeds, stream bool, protocol string) {
	if c.slotRevision == 0 || c.slotObserved {
		return
	}
	significant := !publicFormat(protocol) || stream || needs == nil || *needs != (meter.SlotNeeds{}) || len(c.Principal.KeyAllowedModels) != 0 || c.Principal.KeySubBudgetMicros != nil
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activity == nil {
		s.activity = map[string]slotActivity{}
	}
	a := s.activity[c.RequestedModel]
	a.generation++
	c.slotObserved = true
	if significant {
		a.pending++
	} else {
		if s.plain == nil {
			s.plain = make(map[string]string)
		}
		s.plain[c.RequestID] = protocol
	}
	s.activity[c.RequestedModel] = a
}

func (s *modelSlotState) recorded(c *Call) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := s.activity[c.RequestedModel]
	if _, ok := s.plain[c.RequestID]; ok {
		delete(s.plain, c.RequestID)
	} else if a.pending > 0 {
		a.pending--
		s.activity[c.RequestedModel] = a
	}
}

func (s *modelSlotState) plainProtocol(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plain[id]
}
