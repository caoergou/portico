package gateway

import (
	"log/slog"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
)

// memberModel is a model a member can use and everything that gives it.
type memberModel struct {
	ID string `json:"id"`
	access.Reach
}

// memberModels is what one member can use now. A disabled member can use nothing.
type memberModels struct {
	User          string        `json:"user"`
	Disabled      bool          `json:"disabled"`
	GroupsUnknown bool          `json:"groups_unknown"` // Models can then be incomplete
	Models        []memberModel `json:"models"`
}

// handleMemberModels answers with the checks that a request goes through.
func (g *Gateway) handleMemberModels(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	people := g.Access.People()
	i := slices.IndexFunc(people, func(p access.Person) bool { return p.User == user })
	if i < 0 {
		err := errLedgerUnavailable // a member who exists but is not listed: the list is incomplete
		if store := g.quotaRepo(); store != nil {
			if missing := store.WithQuotaRead(r.Context(), func(tx access.QuotaTx) error {
				return quotaTargetExists(r.Context(), tx, quotaMember, user)
			}); missing != nil {
				err = missing
			}
		}
		writeQuotaErr(w, err)
		return
	}
	person := people[i]
	out := memberModels{User: user, Disabled: person.Disabled != nil, GroupsUnknown: person.GroupsUnknown, Models: []memberModel{}}
	if !out.Disabled {
		reach, err := g.Access.MemberReach(person)
		if err != nil {
			slog.Error("could not read what a member may use", "error", err)
			writeErr(w, errLedgerUnavailable)
			return
		}
		_, configured := g.configuredModels()
		for _, id := range g.existingModels(configured) {
			if from := reach.Of("model:" + id); from.Any() {
				out.Models = append(out.Models, memberModel{id, from})
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}
