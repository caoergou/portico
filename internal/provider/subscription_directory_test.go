package provider

import (
	"encoding/json"
	"testing"
)

// Every plan shown before credential entry must give the same restriction
// and terms as the approval check for its canonical endpoint.
func TestSubscriptionDirectory(t *testing.T) {
	b, err := json.Marshal(Presets())
	if err != nil {
		t.Fatal(err)
	}
	var directory []struct {
		ID      string
		Regions []struct {
			Mode       string `json:"default_billing_mode"`
			Terms      string `json:"subscription_terms"`
			Restricted bool   `json:"restricted"`
			Endpoints  map[string]string
		}
	}
	if err = json.Unmarshal(b, &directory); err != nil {
		t.Fatal(err)
	}
	var open, held int
	for _, p := range directory {
		for _, r := range p.Regions {
			if r.Mode != "subscription_quota" {
				continue
			}
			base := r.Endpoints["openai-chat"]
			block, terms := SubscriptionPolicy(base, false)
			if base == "" || r.Restricted != (block != "") || r.Terms != terms {
				t.Errorf("%s: directory disagrees with subscription review", p.ID)
			}
			if r.Restricted {
				held++
			} else {
				open++
			}
		}
	}
	if open == 0 || held == 0 {
		t.Fatal("expected both organization plans and restricted products")
	}
}
