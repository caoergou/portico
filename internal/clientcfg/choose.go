package clientcfg

import (
	"regexp"
	"slices"
	"strings"
)

// Which model a client starts with when the member names none. Client setup has
// the same rule in web/src/pages/tools/presets.ts; testdata/model-choice.json
// holds the cases for both.

var (
	codingName   = regexp.MustCompile(`(?i)^tollarch/(?:coding|code|default)$`)
	tollarchName = regexp.MustCompile(`(?i)^tollarch/`)
	smallWords   = []string{"haiku", "mini", "flash", "fast", "nano", "lite", "small", "micro", "instant"}
	deepWords    = []string{"opus", "o1", "o3", "o4", "r1", "reasoner", "reasoning", "thinking", "pro", "ultra", "max"}
)

func (m Model) words() []string {
	return strings.FieldsFunc(strings.ToLower(m.ID), func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
}

func (m Model) has(words ...string) bool {
	return slices.ContainsFunc(m.words(), func(word string) bool { return slices.Contains(words, word) })
}

func (m Model) small() bool { return m.has(smallWords...) }

// fixed also knows the names of a gateway that does not mark them.
func (m Model) fixed() bool { return m.Fixed || tollarchName.MatchString(m.ID) }

// first returns the first model that passes one of the tests, in their order.
func first(models []Model, tests ...func(Model) bool) string {
	for _, test := range tests {
		if i := slices.IndexFunc(models, test); i >= 0 {
			return models[i].ID
		}
	}
	return ""
}

// forClaude leaves out models of other providers when Claude Code has its own.
func forClaude(models []Model) []Model {
	own := slices.DeleteFunc(slices.Clone(models), func(m Model) bool { return !m.ClaudeCode })
	if len(own) == 0 {
		return models
	}
	return own
}

// WithProtocol keeps the models that a client of this protocol can use.
func WithProtocol(models []Model, protocol string) []Model {
	var out []Model
	for _, m := range models {
		if slices.Contains(m.Protocols, protocol) {
			out = append(out, m)
		}
	}
	return out
}

// DefaultModel recommends one of the models that work with a client.
func DefaultModel(client string, models []Model) string {
	if name := first(models,
		func(m Model) bool { return codingName.MatchString(m.ID) },
		func(m Model) bool { return m.fixed() && !m.small() },
	); name != "" {
		return name
	}
	if client == "claude" {
		models = forClaude(models)
	}
	return first(models,
		func(m Model) bool { return client == "claude" && m.has("sonnet") && !m.small() },
		func(m Model) bool { return !m.small() },
		func(Model) bool { return true })
}

// DefaultTiers fills in the tiers of Claude Code that the member did not choose.
func DefaultTiers(models []Model, chosen ClaudeSlots) ClaudeSlots {
	models = forClaude(models)
	fill := func(slot *string, otherwise string, tests ...func(Model) bool) {
		for _, name := range []string{first(models, tests...), otherwise} {
			if *slot == "" {
				*slot = name
			}
		}
	}
	if chosen.Sonnet == "" {
		otherwise := chosen.Model
		if (Model{ID: chosen.Model}).small() {
			if other := first(models, func(m Model) bool { return !m.small() }); other != "" {
				otherwise = other
			}
		}
		fill(&chosen.Sonnet, otherwise,
			func(m Model) bool { return m.has("sonnet") },
			func(m Model) bool { return codingName.MatchString(m.ID) },
			func(m Model) bool { return !m.small() && !m.has(deepWords...) })
	}
	fill(&chosen.Opus, chosen.Sonnet,
		func(m Model) bool { return m.has("opus") },
		func(m Model) bool { return m.has(deepWords...) && !m.small() && !m.fixed() },
		func(m Model) bool { return m.has("sonnet") && !m.small() && !m.fixed() },
		func(m Model) bool { return !m.small() && !m.fixed() })
	fill(&chosen.Haiku, chosen.Sonnet,
		func(m Model) bool { return m.has("haiku") },
		func(m Model) bool { return m.small() && !m.fixed() },
		Model.small)
	fill(&chosen.Subagent, chosen.Haiku)
	return chosen
}
