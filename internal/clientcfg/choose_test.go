package clientcfg

import (
	"encoding/json"
	"os"
	"testing"
)

// client-settings.test.ts checks Client setup against the same cases.
func TestDefaultModelAndTiers(t *testing.T) {
	raw, err := os.ReadFile("testdata/model-choice.json")
	var file struct {
		Cases []struct {
			Name, Client, Model string
			Tiers               []string
			Chosen              ClaudeSlots
			Models              []struct {
				ID     string
				Claude bool `json:"claude_code"`
				Fixed  bool `json:"fixed_name"`
			}
		}
	}
	if err == nil {
		err = json.Unmarshal(raw, &file)
	}
	if err != nil || len(file.Cases) == 0 {
		t.Fatalf("no cases: %v", err)
	}
	for _, c := range file.Cases {
		t.Run(c.Name, func(t *testing.T) {
			var models []Model
			for _, m := range c.Models {
				models = append(models, Model{ID: m.ID, Protocols: []string{"anthropic", "gemini", "openai-chat", "openai-responses"}, ClaudeCode: m.Claude, Fixed: m.Fixed})
			}
			model := DefaultModel(c.Client, models)
			if model != c.Model {
				t.Errorf("model %q, want %q", model, c.Model)
			}
			if c.Tiers == nil {
				return
			}
			want := ClaudeSlots{Model: c.Model, Opus: c.Tiers[0], Sonnet: c.Tiers[1], Haiku: c.Tiers[2], Subagent: c.Tiers[3]}
			c.Chosen.Model = model
			if got := DefaultTiers(models, c.Chosen); got != want {
				t.Errorf("tiers %+v, want %+v", got, want)
			}
		})
	}
}

// A model that the member named is used even when it has no native route.
func TestClaudeUsesTheNamedModel(t *testing.T) {
	models := []Model{{ID: "claude-sonnet-4", Protocols: []string{"anthropic"}, ClaudeCode: true}, {ID: "gpt-5", Protocols: []string{"anthropic"}}}
	var got struct{ Env map[string]string }
	if err := json.Unmarshal([]byte(ClaudeWithSlots(testBase, models, ClaudeSlots{Model: "gpt-5"}).Snippet), &got); err != nil || got.Env["ANTHROPIC_MODEL"] != "gpt-5" {
		t.Errorf("%v %+v", err, got)
	}
}
