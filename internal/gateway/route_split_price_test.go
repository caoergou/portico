package gateway

import (
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
)

// Changing the address of one route on a shared account moves it to its own
// account. Its price must follow unless the write clears or replaces it.
func TestRouteKeepsItsPriceWhenItMovesToItsOwnAccount(t *testing.T) {
	card := func(input int64) *pricing.RateCard {
		return &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &input, OutputMicrodollarsPer1M: new(input * 3)}
	}
	for _, tc := range []struct {
		name           string
		route, account *pricing.RateCard
		edit           func(*Channel)
		want           int64 // zero means no saved price
	}{
		{name: "route price", route: card(3_000_000), want: 3_000_000},
		{name: "account default", account: card(2_000_000), want: 2_000_000},
		{name: "route price wins", route: card(3_000_000), account: card(2_000_000), want: 3_000_000},
		{name: "replaced", route: card(3_000_000), edit: func(c *Channel) { c.RateCard = card(5_000_000) }, want: 5_000_000},
		{name: "cleared", route: card(3_000_000), account: card(2_000_000), edit: func(c *Channel) { c.ClearRateCard = true }},
		{name: "never had one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := connectionTestGateway(t)
			d := Deployment{ID: "one", Name: "One", Protocol: "openai-chat", PublicModel: "team-a", UpstreamModel: "m1", RateCard: tc.route}
			sibling := Deployment{ID: "two", Name: "Two", Protocol: "openai-chat", PublicModel: "team-b", UpstreamModel: "m2"}
			if _, err := g.saveConnection(Connection{ID: "lab", Name: "Lab", BaseURL: "https://models.example/v1", RateCard: tc.account, Deployments: []Deployment{d, sibling}}, true); err != nil {
				t.Fatal(err)
			}
			var edit Channel
			for _, row := range g.channels.snapshot() {
				if row.ID == "one" {
					edit = row
				}
			}
			edit.BaseURL, edit.RateCard = "https://independent.example/v1", nil
			if tc.edit != nil {
				tc.edit(&edit)
			}
			moved, err := g.saveChannel(edit, false)
			if err != nil || moved.ConnectionID == "lab" {
				t.Fatalf("the route did not move: %+v %v", moved, err)
			}
			for _, row := range g.channels.snapshot() {
				if row.ID != "one" {
					continue
				}
				if got := row.RateCard; tc.want == 0 && got != nil || tc.want != 0 && (got == nil || *got.InputMicrodollarsPer1M != tc.want) {
					t.Fatalf("price after the move: %+v, want %d", got, tc.want)
				}
			}
		})
	}
}
