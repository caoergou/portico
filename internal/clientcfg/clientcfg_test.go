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

func TestCodexTOMLWithWebSearchAndNotes(t *testing.T) {
	for _, windows := range []bool{false, true} {
		off := CodexTOMLWithWebSearch(testBase, "gpt-5.4", windows, false)
		if off != CodexTOML(testBase, "gpt-5.4", windows) {
			t.Fatalf("windows=%t: keepWebSearch=false must match CodexTOML exactly:\n%s", windows, off)
		}
		on := CodexTOMLWithWebSearch(testBase, "gpt-5.4", windows, true)
		if strings.Contains(on, "web_search") {
			t.Fatalf("windows=%t: keepWebSearch=true must omit web_search:\n%s", windows, on)
		}
		if !strings.Contains(on, "model_provider = \"tollarch\"\n\n[model_providers.tollarch]\n") {
			t.Fatalf("windows=%t: keepWebSearch=true must keep a single blank line before provider table:\n%s", windows, on)
		}
	}

	bounded := Codex(testBase, []Model{
		{ID: "claude-sonnet-4", Protocols: []string{"anthropic"}, ClaudeCode: true},
		{ID: "gpt-5.4", Protocols: []string{"openai-responses"}, CodexWebSearch: true},
	})
	if strings.Contains(bounded.Snippet, "web_search") || !strings.Contains(bounded.Snippet, `env_key = "TOLLARCH_API_KEY"`) {
		t.Fatalf("bounded Codex model must omit web_search = \"disabled\" and keep env_key:\n%s", bounded.Snippet)
	}
	unbounded := Codex(testBase, []Model{{ID: "claude-sonnet-4", Protocols: []string{"openai-responses"}}})
	if !strings.Contains(unbounded.Snippet, CodexWebSearchOff) {
		t.Fatalf("non-bounded Codex model must keep web_search = \"disabled\":\n%s", unbounded.Snippet)
	}

	noteOwn := SetupNoteForCodex(true, true)
	if strings.Contains(noteOwn, "web_search") || strings.Contains(noteOwn, "Native web search") {
		t.Fatalf("ownSearch=true should omit search note: %q", noteOwn)
	}
	noteBounded := SetupNoteForCodex(false, true)
	if !strings.Contains(noteBounded, "Native web search stays enabled") || !strings.Contains(noteBounded, "POST /v1/search") {
		t.Fatalf("boundedSearch=true note missing details: %q", noteBounded)
	}
	noteOff := SetupNoteForCodex(false, false)
	if noteOff != SetupNote("codex", false) {
		t.Fatalf("SetupNote must match SetupNoteForCodex(false, false):\ngot:  %q\nwant: %q", noteOff, SetupNote("codex", false))
	}
	if !strings.Contains(noteOff, "cross-protocol or unpriced") || strings.Contains(noteOff, "because a spending limit needs a maximum cost") {
		t.Fatalf("off note still uses outdated blanket claim: %q", noteOff)
	}
}
