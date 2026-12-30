package clientcfg

import (
	"os"
	"strings"
	"testing"
)

const testBase = "https://gateway.example"

func TestClientConfigGoldens(t *testing.T) {
	models := []Model{
		{ID: "claude-opus-translated", Protocols: []string{"anthropic"}},
		{ID: "claude-sonnet-4", Protocols: []string{"anthropic"}, ClaudeCode: true},
		{ID: "claude-haiku-4", Protocols: []string{"anthropic"}, ClaudeCode: true},
		{ID: "granted-gpt", Protocols: []string{"openai-responses"}},
	}
	for name, got := range map[string]Config{"claude": Claude(testBase, models), "codex": Codex(testBase, models)} {
		t.Run(name, func(t *testing.T) {
			want, err := os.ReadFile("testdata/" + name + ".golden")
			if err != nil || string(want) != got.Snippet {
				t.Fatalf("golden mismatch: %v\n%s", err, got.Snippet)
			}
		})
	}
	if out := Claude(testBase, models); len(out.Omitted) != 0 || !strings.Contains(out.Snippet, `"ANTHROPIC_DEFAULT_OPUS_MODEL": "claude-sonnet-4"`) {
		t.Fatalf("an unmatched slot should fall back to the default model: %+v\n%s", out.Omitted, out.Snippet)
	}
	if out := Claude(testBase, []Model{{ID: "gpt-5-translated", Protocols: []string{"anthropic", "openai-responses"}}}); len(out.Omitted) != 0 || strings.Count(out.Snippet, `"gpt-5-translated"`) != 5 {
		t.Fatalf("translated anthropic model should work when no native route exists: %+v\n%s", out.Omitted, out.Snippet)
	}
	if out := Claude(testBase, []Model{{ID: "qwen3.8-max", Protocols: []string{"anthropic"}, ClaudeCode: true}}); strings.Count(out.Snippet, `"qwen3.8-max"`) != 5 {
		t.Fatalf("every Claude Code slot should use the only granted model:\n%s", out.Snippet)
	}
	if out := Codex(testBase, models[:3]); out.Snippet != "" || out.Omitted["client"] == "" {
		t.Fatal("Codex needs a Responses model and an explanation when unavailable")
	}

	// 验证 ClaudeWithSlots：允许合法已授权 anthropic 模型覆盖指定档位，忽略未授权模型。
	custom := ClaudeWithSlots(testBase, models, ClaudeSlots{
		Opus:     "claude-opus-translated",
		Subagent: "claude-sonnet-4",
		Haiku:    "ungranted-secret-model",
	})
	for _, want := range []string{
		`"ANTHROPIC_DEFAULT_OPUS_MODEL": "claude-opus-translated"`,
		`"ANTHROPIC_DEFAULT_SONNET_MODEL": "claude-sonnet-4"`,
		`"ANTHROPIC_DEFAULT_HAIKU_MODEL": "claude-haiku-4"`,
		`"CLAUDE_CODE_SUBAGENT_MODEL": "claude-sonnet-4"`,
	} {
		if !strings.Contains(custom.Snippet, want) {
			t.Fatalf("missing expected slot %s in:\n%s", want, custom.Snippet)
		}
	}
	if strings.Contains(custom.Snippet, "ungranted-secret-model") {
		t.Fatal("ungranted model leaked into ClaudeWithSlots output")
	}
}

func TestConfigAndExamplesEscapeModel(t *testing.T) {
	models := []Model{{ID: "model\"'\nnext", Protocols: []string{"openai-responses"}}}
	if out := Codex(testBase, models); !strings.Contains(out.Snippet, `model = "model\"'\nnext"`) {
		t.Fatal("model is not a quoted TOML string")
	}
	for name, snippet := range map[string]string{"curl": Examples(testBase, models).Curl, "python": Examples(testBase, models).Python, "node": Examples(testBase, models).Node} {
		if !strings.Contains(snippet, "TOLLARCH_API_KEY") || strings.Contains(snippet, "'\nnext") {
			t.Errorf("%s must reference the environment and escape model newlines", name)
		}
	}
	models[0].Protocols = []string{"openai-chat"}
	if out := Examples(testBase, models); !strings.Contains(out.Curl, "/chat/completions") || !strings.Contains(out.Python, "messages=") || !strings.Contains(out.Node, "chat.completions.create") {
		t.Fatal("API examples must support a chat-only grant")
	}
}
