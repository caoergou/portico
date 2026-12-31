package clientcfg

import (
	"fmt"
	"slices"
	"strings"
)

// Codex answers the one-time code exchange. Released versions of tollarch check
// for env_key and build the settings themselves; what they write is CodexTOML.
func Codex(base string, models []Model) Config {
	out := Config{Path: "~/.codex/config.toml"}
	var selected *Model
	for i := range models {
		if slices.Contains(models[i].Protocols, "openai-responses") {
			selected = &models[i]
			break
		}
	}
	if selected == nil {
		out.Omitted = map[string]string{"client": "No granted model has an available Responses route for Codex."}
		return out
	}
	searchLine := CodexWebSearchOff
	if selected.CodexWebSearch {
		searchLine = ""
	}
	out.Snippet = fmt.Sprintf(`model = %s
model_provider = "tollarch"
%s
[model_providers.tollarch]
name = "Tollarch"
base_url = %s
env_key = "TOLLARCH_API_KEY"
wire_api = "responses"
`, quoted(selected.ID), searchLine, quoted(base+"/v1"))
	return out
}

type APIExamples struct {
	Curl    string `json:"curl,omitempty"`
	Python  string `json:"python,omitempty"`
	Node    string `json:"node,omitempty"`
	Omitted string `json:"omitted,omitempty"`
}

func Examples(base string, models []Model) APIExamples {
	model := modelFor(models, "openai-responses")
	path, method, field := "/responses", "responses.create", "input"
	if model == "" {
		model = modelFor(models, "openai-chat")
		path, method, field = "/chat/completions", "chat.completions.create", "messages"
	}
	if model == "" {
		return APIExamples{Omitted: "No granted model has an available OpenAI-compatible route."}
	}
	value := `"hi"`
	if field == "messages" {
		value = `[{"role":"user","content":"hi"}]`
	}
	base += "/v1"
	body := `{"model":` + quoted(model) + `,"` + field + `":` + value + `}`
	return APIExamples{
		Curl:   fmt.Sprintf("curl --fail-with-body %s -H \"Authorization: Bearer $TOLLARCH_API_KEY\" -H 'Content-Type: application/json' --data-binary %s", shellQuote(base+path), shellQuote(body)),
		Python: fmt.Sprintf("import os\nfrom openai import OpenAI\n\nclient = OpenAI(base_url=%s, api_key=os.environ[\"TOLLARCH_API_KEY\"])\nprint(client.%s(model=%s, %s=%s))", quoted(base), method, quoted(model), field, value),
		Node:   fmt.Sprintf("import OpenAI from 'openai';\n\nconst client = new OpenAI({baseURL: %s, apiKey: process.env.TOLLARCH_API_KEY});\nconsole.log(await client.%s(%s));", quoted(base), method, body),
	}
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
