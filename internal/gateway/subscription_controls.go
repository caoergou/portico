package gateway

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
)

const subscriptionControlSetting = "subscription_controls"

// A model pause also covers future approvals. Store the reviewed account
// alongside its local connection so a relogin cannot drop a manual stop
// and an equivalent credential cannot route around it.
type subscriptionStops struct {
	Models   map[string]bool   `json:"models"`
	Accounts map[string]string `json:"accounts"`
}

func (g *Gateway) readSubscriptionStops(ctx context.Context) (subscriptionStops, int64, error) {
	var s subscriptionStops
	repo := g.configRepo()
	if repo == nil {
		return s, 0, errLedgerUnavailable
	}
	rev, err := repo.ReadSetting(ctx, "gateway", subscriptionControlSetting, &s)
	if err != nil {
		return s, rev, err
	}
	if rev == 0 {
		return subscriptionStops{map[string]bool{}, map[string]string{}}, 0, nil
	}
	if s.Models == nil || s.Accounts == nil {
		return s, rev, errLedgerUnavailable
	}
	for model, v := range s.Models {
		if model == "" || !v {
			return s, rev, errLedgerUnavailable
		}
	}
	for id, v := range s.Accounts {
		if id == "" || v == "" {
			return s, rev, errLedgerUnavailable
		}
	}
	return s, rev, nil
}

func stopSubject(id string, c access.SubscriptionConsent) string {
	if a := c.Attribution; a != nil && a.Account != "" {
		return a.Account
	}
	return "connection/" + id
}

func (s subscriptionStops) owner(id, subject string) string {
	if _, ok := s.Accounts[id]; ok {
		return id
	}
	owner := ""
	for k, v := range s.Accounts {
		if v == subject && (owner == "" || k < owner) {
			owner = k
		}
	}
	return owner
}

func (s subscriptionStops) blocked(model, id string, c access.SubscriptionConsent) bool {
	return s.Models[model] || s.owner(id, stopSubject(id, c)) != ""
}

type subscriptionImpact struct {
	Incompatible bool     `json:"incompatible,omitempty"`
	Stopping     []string `json:"stopping,omitempty"`
	Restoring    []string `json:"restoring,omitempty"`
	Held         []string `json:"held,omitempty"`
	Unavailable  []string `json:"unavailable,omitempty"`
	ModelPaused  bool     `json:"model_paused,omitempty"`
	Model        string   `json:"model"`
	Total        int      `json:"total"`
	Available    int      `json:"available"`
	After        int      `json:"after"`
	Independent  []string `json:"independent"`
}
type subscriptionControl struct {
	Kind           string               `json:"kind"`
	ID             string               `json:"id"`
	Paused         bool                 `json:"paused"`
	CanResume      bool                 `json:"can_resume"`
	Connections    []string             `json:"connections,omitempty"`
	Models         []subscriptionImpact `json:"models"`
	Preview        string               `json:"preview"`
	owner, subject string
}
type subscriptionSwitch struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision *int64 `json:"revision"`
	Paused   *bool  `json:"paused"`
	Preview  string `json:"preview"`
}

func (s subscriptionStops) changed(c subscriptionControl) subscriptionStops {
	next := subscriptionStops{maps.Clone(s.Models), maps.Clone(s.Accounts)}
	if c.Kind == "model" {
		if c.Paused {
			delete(next.Models, c.ID)
		} else {
			next.Models[c.ID] = true
		}
	} else if c.Paused {
		delete(next.Accounts, c.owner)
	} else {
		next.Accounts[c.ID] = c.subject
	}
	return next
}

func (c *subscriptionControl) seal(stamp access.ConfigRevisionWatermark) {
	slices.Sort(c.Connections)
	slices.SortFunc(c.Models, func(a, b subscriptionImpact) int { return strings.Compare(a.Model, b.Model) })
	raw, _ := json.Marshal([]any{stamp, c, c.owner, c.subject})
	c.Preview = planRouteRef("control", string(raw))
}
