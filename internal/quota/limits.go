package quota

import (
	"maps"
	"math"
	"math/big"
	"slices"
	"strings"
)

// Layers name where an effective limit comes from.
const (
	LayerPerson   = "person"
	LayerGroup    = "group"
	LayerEveryone = "everyone"
)

// LegacyMonthly reads the existing per-person defaults in each group.
func LegacyMonthly(groups map[string]float64) []Limit {
	var limits []Limit
	for currency, amount := range groups {
		if amount > 0 && amount < float64(math.MaxInt64)/1e6 {
			limits = append(limits, Limit{Layer: LayerGroup, Currency: strings.ToUpper(currency), Period: Monthly, Amount: int64(math.Round(amount * 1e6))})
		}
	}
	return Effective(nil, limits, nil)
}

// WidestGroup picks, from the limits per member that groups set for one period,
// those that apply to a member of all these groups. All amounts of one group
// apply together, so a group allows its lowest amount, and the group that allows
// the most wins. rates makes different currencies comparable. Without a rate
// nothing is guessed: compared is false, and the highest amount of every currency
// applies.
func WidestGroup(limits []Limit, rates map[string]float64) (widest []Limit, compared bool) {
	currencies, groups := map[string]Limit{}, map[string]map[string]Limit{}
	keep := func(highest map[string]Limit, l Limit) {
		if old, ok := highest[l.Currency]; !ok || l.Amount > old.Amount || (l.Amount == old.Amount && l.Source < old.Source) {
			highest[l.Currency] = l
		}
	}
	for _, l := range limits {
		if groups[l.Source] == nil {
			groups[l.Source] = map[string]Limit{}
		}
		keep(groups[l.Source], l)
	}
	// A zero pauses the whole group. Only positive groups compete, so
	// a paused group never needs a rate, including for its other amounts.
	var paused map[string]Limit
	var first string
groupsLoop:
	for source, group := range groups {
		for _, l := range group {
			if l.Amount == 0 {
				if paused == nil || source < first {
					paused, first = group, source
				}
				delete(groups, source)
				continue groupsLoop
			}
		}
		for _, l := range group {
			keep(currencies, l)
		}
	}
	if len(groups) == 0 {
		return slices.Collect(maps.Values(paused)), true
	}
	all := slices.Collect(maps.Values(currencies))
	if len(groups) < 2 || len(currencies) < 2 {
		return all, true
	}
	var most *big.Rat
	for _, group := range slices.Sorted(maps.Keys(groups)) {
		var allows *big.Rat
		for _, l := range groups[group] {
			usd, err := exchange(l.Amount, l.Currency, "USD", rates)
			if err != nil {
				return all, false
			}
			if allows == nil || usd.Cmp(allows) < 0 {
				allows = usd
			}
		}
		if most == nil || allows.Cmp(most) > 0 {
			most, widest = allows, slices.Collect(maps.Values(groups[group]))
		}
	}
	return widest, true
}

// Effective decides one member's limits. For each period a personal entry comes
// first, then the limits per member of the groups, then the default for everyone;
// a level that says something about a period hides the levels below it for that
// period. Of several groups the widest one applies, see WidestGroup. A period no
// level mentions is absent from the result, as is one a personal entry sets free.
func Effective(rates map[string]float64, groups, person []Limit, everyone ...Limit) []Limit {
	type key struct {
		period   Period
		currency string
	}
	selected := make(map[key]Limit)
	decided := make(map[Period]bool)
	for _, l := range person {
		decided[l.Period] = true
		if l.Unlimited {
			continue
		}
		l.Layer, l.Source = LayerPerson, "personal"
		selected[key{l.Period, l.Currency}] = l
	}
	grouped := make(map[Period][]Limit)
	for _, l := range groups {
		if !decided[l.Period] {
			grouped[l.Period] = append(grouped[l.Period], l)
		}
	}
	for period, limits := range grouped {
		widest, _ := WidestGroup(limits, rates)
		for _, l := range widest {
			l.Layer = LayerGroup
			selected[key{period, l.Currency}] = l
		}
	}
	for _, l := range everyone {
		if !decided[l.Period] && grouped[l.Period] == nil {
			l.Layer, l.Source = LayerEveryone, LayerEveryone
			selected[key{l.Period, l.Currency}] = l
		}
	}
	out := make([]Limit, 0, len(selected))
	for _, l := range selected {
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b Limit) int {
		if c := strings.Compare(string(a.Period), string(b.Period)); c != 0 {
			return c
		}
		return strings.Compare(a.Currency, b.Currency)
	})
	return out
}
