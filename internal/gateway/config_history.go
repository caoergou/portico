package gateway

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
)

// configEvent is one row of the change history. The gateway decides every name
// on it, so the search finds what the page shows.
type configEvent struct {
	access.AuditEvent
	// Label is the action that the page names. It is more precise than the
	// recorded action where one action covers several kinds of change.
	Label string `json:"label"`
	// ActorName and TargetPerson are present names. TargetPerson is set only
	// for a record that holds no name of its own.
	ActorName    string `json:"actor_name,omitempty"`
	TargetPerson string `json:"target_person,omitempty"`
}

// configFilter selects rows of the change history. The texts of the page are in
// its dictionaries, one per language, so the page sends the keys of the texts
// that contain the search as words: "action.grant.revoke", "field.limit_monthly".
type configFilter struct {
	access.AuditQuery
	labels map[string]bool
	search string // lower case
	words  map[string]bool
}

func wordSet(list string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' }) {
		set[word] = true
	}
	return set
}

// configHistory returns one page of the change history and the number of rows
// on all pages. A label and a name are not columns, so a selection by them
// reads every record of the period.
func (g *Gateway) configHistory(ctx context.Context, f configFilter) ([]configEvent, int, error) {
	if g.Access == nil || g.Access.Store() == nil {
		return nil, 0, nil
	}
	names, err := g.auditNames(ctx)
	if err != nil {
		// Without names a search could miss a record and look complete.
		if f.search != "" {
			return nil, 0, err
		}
		slog.Warn("could not read all names for the change history", "err", err)
	}
	var page []configEvent
	if len(f.labels) == 0 && f.search == "" {
		total, err := g.Access.CountAuditEvents(ctx, f.AuditQuery)
		if err != nil {
			return nil, 0, err
		}
		err = g.Access.EachAuditEvent(ctx, f.AuditQuery, func(ev access.AuditEvent) { page = append(page, newConfigEvent(ev, names)) })
		return page, total, err
	}
	all, total := f.AuditQuery, 0
	all.Limit, all.Offset = 0, 0
	err = g.Access.EachAuditEvent(ctx, all, func(raw access.AuditEvent) {
		ev := newConfigEvent(raw, names)
		if len(f.labels) != 0 && !f.labels[ev.Label] || f.search != "" && !ev.contains(f.search, f.words) {
			return
		}
		if total >= f.Offset && len(page) < f.Limit {
			page = append(page, ev)
		}
		total++
	})
	return page, total, err
}

// auditNames maps everyone who can act or be acted on to a present name. With an
// error it returns the names that it could read.
func (g *Gateway) auditNames(ctx context.Context) (map[string]string, error) {
	names := map[string]string{}
	for _, p := range g.Access.People() {
		names[p.User] = p.Name
	}
	accounts, accountsErr := g.Access.ServiceAccounts(ctx)
	for _, a := range accounts {
		names[a.ID] = a.Name
	}
	tokens, tokensErr := g.Access.ListIntegrationTokens(ctx)
	for _, t := range tokens {
		names[integrationActor(t.ID)] = t.Name
	}
	return names, errors.Join(accountsErr, tokensErr)
}

func newConfigEvent(ev access.AuditEvent, names map[string]string) configEvent {
	out := configEvent{AuditEvent: ev, Label: auditLabel(ev), ActorName: names[ev.Actor]}
	if ev.TargetName == "" {
		switch ev.TargetKind {
		case "person", "principal", quotaMember, "service_account":
			out.TargetPerson = names[ev.TargetID]
		case "grant":
			user, _, _ := strings.Cut(ev.TargetID, "/")
			out.TargetPerson = names[user]
		}
	}
	out.Changes = slices.Clone(ev.Changes)
	for i, c := range out.Changes {
		out.Changes[i].From, out.Changes[i].To = nameMembers(c, c.From, names), nameMembers(c, c.To, names)
	}
	return out
}

// nameMembers replaces the member IDs that earlier versions recorded as a value.
func nameMembers(c access.AuditChange, value string, names map[string]string) string {
	if c.Named || value == "" || c.Field != "members_added" && c.Field != "members_removed" && c.Field != "owner" {
		return value
	}
	members := strings.Split(value, ", ")
	for i, id := range members {
		members[i] = firstNonEmptyStr(names[id], id)
	}
	return strings.Join(members, ", ")
}

// auditLabel names what a change did. Turning one route on or off is the whole
// change, and the currency settings are not a limit although they share a record.
func auditLabel(ev access.AuditEvent) string {
	switch ev.Action {
	case "channel.update":
		if len(ev.Changes) == 1 && ev.MoreChanges == 0 && ev.Changes[0].Field == "enabled" {
			if ev.Changes[0].To == "true" {
				return "channel.enable"
			}
			return "channel.disable"
		}
	case "quota.settings.update":
		fields := slices.Clone(ev.ChangedFields)
		for _, c := range ev.Changes {
			fields = append(fields, c.Field)
		}
		other := func(field string) bool {
			return field != "display_currency" && field != "exchange_rates" && field != "timezone"
		}
		if ev.TargetKind == quotaGateway || len(fields) != 0 && !slices.ContainsFunc(fields, other) {
			return "settings.billing.update"
		}
	}
	return ev.Action
}

// valueWord is the text that the page shows in place of a recorded value, or "".
func valueWord(field, value string) string {
	switch {
	case value == "":
		if field == "primary_billing_group_id" {
			return "billing_group.unassigned"
		}
	case field == "enabled" && value == "true":
		return "enabled"
	case field == "enabled" && value == "false":
		return "disabled"
	case value == "true":
		return "on"
	case value == "false":
		return "off"
	case field == "status", field == "session_version", field == "connect_codes":
		return "status." + value
	case field == "browser_session" && value == unknownValue:
		return "device.unknown"
	case value == unknownValue:
		return "unknown"
	case field == "guardrail_action":
		return "guardrail." + value
	case field == "billing_mode":
		return "billing." + value
	case value == auditUnlimited && strings.HasPrefix(field, "limit_"):
		return "unlimited"
	}
	return ""
}

// shownChange is one line of a row: the keys of its texts, and what stands
// there as it is.
func shownChange(c access.AuditChange) (words, texts []string) {
	texts = []string{c.Subject}
	switch c.Field {
	case "route_rank", "priority": // the line says what became of the route, not which field changed
		first := c.To == "1"
		if c.Field == "priority" {
			from, _ := strconv.Atoi(c.From)
			to, _ := strconv.Atoi(c.To)
			first = to > from
		} else if c.From != "" && c.To != "" {
			texts = append(texts, "#"+c.From+" → #"+c.To)
		} else if c.To != "" && !first {
			texts = append(texts, "#"+c.To)
		}
		if first {
			return []string{"route.primary"}, texts
		}
		return []string{"route.backup"}, texts
	case guardrailKindField:
		words, texts = []string{"rule." + c.Subject}, nil
	default:
		words = []string{"field." + c.Field}
	}
	if c.Replaced {
		return append(words, "replaced"), texts
	}
	for _, value := range []string{c.From, c.To} {
		word := valueWord(c.Field, value)
		switch {
		case word != "":
			words = append(words, word)
		case c.Field == "cost_factor_bps" && value != "":
			factor, _ := strconv.ParseFloat(value, 64)
			texts = append(texts, strconv.FormatFloat(factor/float64(pricing.DefaultCostFactorBPS), 'f', -1, 64))
		default:
			texts = append(texts, value)
		}
	}
	return words, texts
}

// contains looks for the search in everything the row shows, and in the IDs
// behind it. A code that the page shows as a word counts only as that word.
func (ev configEvent) contains(search string, words map[string]bool) bool {
	texts := []string{ev.Actor, ev.ActorName, ev.Action, ev.TargetID, ev.TargetName, ev.TargetPerson, ev.RequestID}
	shown := []string{"action." + ev.Label, "kind." + ev.TargetKind}
	switch {
	case ev.Failure != "":
		shown = append(shown, "failure."+ev.Failure)
	case len(ev.Changes) == 0 && !strings.HasSuffix(ev.Action, ".update") && ev.Action != "connection.sync":
		shown = append(shown, "summary."+ev.Label)
	}
	for _, c := range ev.Changes {
		lineWords, lineTexts := shownChange(c)
		shown, texts = append(shown, lineWords...), append(texts, lineTexts...)
	}
	return slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(strings.ToLower(text), search) }) ||
		slices.ContainsFunc(shown, func(word string) bool { return words[word] })
}
