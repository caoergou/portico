package clientcfg

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// What tollarch writes for each client. testdata/client-settings.json records the
// version of each client these settings were tried with; the Client setup page
// shows the same settings. Try the real client again before you change them.

// CodexKeyCommand prints the key from ~/.codex/tollarch.env for Codex, which runs
// it itself. So Codex works in every terminal and in the desktop app, and the key
// stays out of config.toml. Windows has no sh; its key file holds only the key.
func CodexKeyCommand(windows bool) (command string, args []string) {
	if windows {
		return "powershell", []string{"-NoProfile", "-NonInteractive", "-Command", "Get-Content -Raw (Join-Path $HOME .codex/tollarch.env)"}
	}
	return "sh", []string{"-c", `. "$HOME/.codex/tollarch.env" && printf %s "$TOLLARCH_API_KEY"`}
}

// CodexWebSearchOff turns off the web search that Codex adds to every request.
// The provider runs it, so its cost has no maximum: the gateway refuses such a
// request under a spending limit. Setup leaves a choice of the member alone.
const CodexWebSearchOff = "web_search = \"disabled\"\n"

// CodexTOML is a complete Codex configuration for one model of the gateway,
// with web search disabled by default for compatibility with cross-protocol
// and unpriced routes.
func CodexTOML(base, model string, windows bool) string {
	return CodexTOMLWithWebSearch(base, model, windows, false)
}

// CodexTOMLWithWebSearch builds a complete Codex configuration, omitting
// web_search = "disabled" when keepWebSearch is true for a model whose routes
// all support bounded native Responses web search under spending limits.
func CodexTOMLWithWebSearch(base, model string, windows, keepWebSearch bool) string {
	command, args := CodexKeyCommand(windows)
	list := make([]string, len(args))
	for i, arg := range args {
		list[i] = quoted(arg)
	}
	searchLine := CodexWebSearchOff
	if keepWebSearch {
		searchLine = ""
	}
	out := fmt.Sprintf(`model = %s
model_provider = "tollarch"
%s
[model_providers.tollarch]
name = "Tollarch"
base_url = %s
wire_api = "responses"

[model_providers.tollarch.auth]
command = %s
args = [%s]
`, quoted(model), searchLine, quoted(base+"/v1"), quoted(command), strings.Join(list, ", "))
	if windows {
		// PowerShell can take longer to start than the five seconds Codex waits.
		out += "timeout_ms = 15000\n"
	}
	return out
}

// geminiSettings leaves out topK and thinkingConfig, which Gemini CLI adds to
// every request and the gateway cannot translate for a model that is not Gemini.
// The key and the address have no place here; Gemini CLI reads them from .env.
func geminiSettings(model string) map[string]any {
	return map[string]any{
		"security": map[string]any{"auth": map[string]any{"selectedType": "gemini-api-key"}},
		"model":    map[string]any{"name": model},
		"modelConfigs": map[string]any{"customAliases": map[string]any{"chat-base": map[string]any{
			"extends":     "base",
			"modelConfig": map[string]any{"generateContentConfig": map[string]any{"temperature": 1, "topP": 0.95}},
		}}},
	}
}

// pruneGeminiEnv removes the env block of older versions of tollarch. Gemini CLI
// never read it, and it holds a key.
func pruneGeminiEnv(doc map[string]any) {
	env, _ := doc["env"].(map[string]any)
	if key, _ := env["GEMINI_API_KEY"].(string); !tlaKeyPattern.MatchString(key) {
		return
	}
	delete(env, "GEMINI_API_KEY")
	delete(env, "GOOGLE_GEMINI_BASE_URL")
	if len(env) == 0 {
		delete(doc, "env")
	}
}

// dshPatch adds a provider to every dsh profile and makes it the default.
func dshPatch(endpoint, model string, models []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `- insert:
    - id: llm-pi-ai-tollarch
      name: "@deepseek-ai/dsh-llm-pi-ai/provider"
      config:
        provider: tollarch
        displayName: Tollarch
        apiKeyEnv: TOLLARCH_API_KEY
        api: openai-completions
        baseURL: %s
        models:
`, quoted(endpoint))
	for _, id := range models {
		fmt.Fprintf(&b, "          - id: %s\n", quoted(id))
	}
	fmt.Fprintf(&b, `- id: agent-default-model
  config:
    provider: tollarch
    model: %s
`, quoted(model))
	return b.String()
}

// modelList puts the default model first and drops repeated names.
func modelList(model string, models []string) []string {
	out := []string{model}
	for _, id := range models {
		if id != "" && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// VerifyCommand sends one short request from the client that was just set up.
func VerifyCommand(client, model string) string {
	switch client {
	case "claude":
		return `claude -p "hi"`
	case "codex":
		return `codex exec --skip-git-repo-check "hi"`
	case "opencode":
		return `opencode run "hi"`
	case "pi":
		return `pi -p --model tollarch/` + model + ` "hi"`
	case "gemini-cli":
		return `gemini --skip-trust -p "hi"`
	case "dsh":
		return `dsh headless "hi"`
	}
	return ""
}

// SetupNoteForCodex explains Codex setup caveats and native web search status.
func SetupNoteForCodex(ownSearch, boundedSearch bool) string {
	note := `Needs Codex 0.118 or later. If codex exec prints "failed to refresh available models", ignore it; the answer still comes.`
	if ownSearch {
		return note
	}
	if boundedSearch {
		return note + ` Native web search stays enabled; under a spending limit Tollarch caps search calls automatically. For lower cost or cross-model failover, use POST /v1/search.`
	}
	return note + ` Web search is off unless you set web_search = "live" in ~/.codex/config.toml (cross-protocol or unpriced search routes reject it under a spending limit; priced direct OpenAI/DeepSeek Responses models allow it).`
}

// SetupNote says what a member has to know before the client works as expected.
// Codex keeps the web search that the member chose, so ownSearch leaves that part out.
func SetupNote(client string, ownSearch bool) string {
	switch client {
	case "codex":
		return SetupNoteForCodex(ownSearch, false)
	case "pi":
		return "Choose a model of Tollarch with /model in Pi."
	case "gemini-cli":
		return "Gemini CLI uses these settings in folders you trust. In a folder with its own .env file it reads only that file."
	case "dsh":
		return "Needs dsh 0.3.0 or later."
	}
	return ""
}

// writtenByTollarch recognizes a file that a version of tollarch without checksums
// in its backups has written: each held the key or the markers of a managed block.
func writtenByTollarch(content []byte) bool {
	return tlaKeyPattern.Match(content) || strings.Contains(string(content), ManagedBlockStart)
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	out := strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&", "\x7f", `\u007f`).Replace(string(b))
	return out
}
