package gateway

import (
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

// A configured key's ID is an attribution label. Only stored personal and
// service keys can have their own cap. User and group spend remain shared.
func TestConfiguredKeyAttributionDoesNotCreateNewBudget(t *testing.T) {
	svc := access.New(&config.Config{
		Users:  map[string]config.User{"tester": {Groups: []string{"team"}}},
		Groups: map[string]config.Group{"team": {}},
		Keys:   []config.Key{{User: "tester", Name: "stream-test", Key: "pk-stream-test"}},
	})
	p, err := svc.Authenticate("pk-stream-test")
	if err != nil {
		t.Fatal(err)
	}
	if p.User != "tester" || p.KeyID != "cfg_mcphhgrglltdfhlg" || len(p.Groups) != 1 || p.Groups[0] != "team" {
		t.Fatal("wrong user, group or static attribution ID")
	}
	amounts, err := readSpendAmountsTx(t.Context(), nil, p)
	if err != nil || amounts.key || p.KeySubBudgetMicros != nil {
		t.Fatalf("configured key acquired an independent budget: %v", err)
	}
}
