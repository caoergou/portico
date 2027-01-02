package clientcfg

import (
	"encoding/json"
	"slices"
	"strings"
)

type Model struct {
	ID             string   `json:"id"`
	Protocols      []string `json:"protocols"`
	ClaudeCode     bool     `json:"claude_code"`
	CodexWebSearch bool     `json:"codex_web_search,omitempty"`
	Fixed          bool     `json:"-"` // a name that the administrator points at a model
}

type Config struct {
	Path    string            `json:"path"`
	Snippet string            `json:"snippet,omitempty"`
	Omitted map[string]string `json:"omitted,omitempty"`
}

func modelFor(models []Model, protocol string) string {
	for _, model := range models {
		if slices.Contains(model.Protocols, protocol) {
			return model.ID
		}
	}
	return ""
}

// ClaudeSlots 定义成员覆盖 Claude Code 各能力档位的显式模型 ID。
type ClaudeSlots struct {
	Model    string // the default model; empty picks the first one that fits
	Opus     string
	Sonnet   string
	Haiku    string
	Subagent string
}

// Claude Code 变量依据（2026-12-05）：https://code.claude.com/docs/en/env-vars
// 模型槽位：https://code.claude.com/docs/en/model-config#environment-variables
func Claude(base string, models []Model) Config {
	return ClaudeWithSlots(base, models, ClaudeSlots{})
}

// ClaudeWithSlots 生成 Claude Code env 配置，并在校验合法后应用成员指定的四档位模型覆盖。
func ClaudeWithSlots(base string, models []Model, slots ClaudeSlots) Config {
	out := Config{Path: "~/.claude/settings.json", Omitted: map[string]string{}}
	var anthropicModels []Model
	var compatible []Model
	for _, model := range models {
		if slices.Contains(model.Protocols, "anthropic") {
			anthropicModels = append(anthropicModels, model)
			if model.ClaudeCode {
				compatible = append(compatible, model)
			}
		}
	}
	if len(compatible) == 0 {
		compatible = anthropicModels
	}
	if len(compatible) == 0 {
		out.Omitted["client"] = "No granted model supports Anthropic Messages for Claude Code."
		return out
	}
	env := map[string]string{
		"ANTHROPIC_BASE_URL":   base,
		"ANTHROPIC_AUTH_TOKEN": "<TOLLARCH_API_KEY>",
		"ANTHROPIC_MODEL":      compatible[0].ID,
	}
	for _, slot := range []struct{ key, family string }{
		{"ANTHROPIC_DEFAULT_OPUS_MODEL", "opus"},
		{"ANTHROPIC_DEFAULT_SONNET_MODEL", "sonnet"},
		{"ANTHROPIC_DEFAULT_HAIKU_MODEL", "haiku"},
		{"CLAUDE_CODE_SUBAGENT_MODEL", "haiku"},
	} {
		for _, candidate := range compatible {
			parts := strings.FieldsFunc(strings.ToLower(candidate.ID), func(r rune) bool {
				return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
			})
			if slices.Contains(parts, slot.family) {
				env[slot.key] = candidate.ID
				break
			}
		}
		// Without a family match, the slot uses the default model so Claude Code
		// never asks the gateway for a model the member was not granted.
		if env[slot.key] == "" {
			env[slot.key] = compatible[0].ID
		}
	}
	for _, override := range []struct{ key, model string }{
		{"ANTHROPIC_MODEL", slots.Model},
		{"ANTHROPIC_DEFAULT_OPUS_MODEL", slots.Opus},
		{"ANTHROPIC_DEFAULT_SONNET_MODEL", slots.Sonnet},
		{"ANTHROPIC_DEFAULT_HAIKU_MODEL", slots.Haiku},
		{"CLAUDE_CODE_SUBAGENT_MODEL", slots.Subagent},
	} {
		if override.model == "" {
			continue
		}
		if slices.ContainsFunc(anthropicModels, func(m Model) bool { return m.ID == override.model }) {
			env[override.key] = override.model
		}
	}
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	_ = enc.Encode(map[string]any{"env": env})
	out.Snippet = b.String()
	return out
}
