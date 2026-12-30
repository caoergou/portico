package gateway

import "github.com/caoergou/tollarch/internal/provider"

type channelProtocol struct {
	ID       string              `json:"id"`
	Name     string              `json:"name"`
	Path     string              `json:"request_path"`
	Examples []provider.Endpoint `json:"examples"`
}

var channelProtocols = []channelProtocol{
	{"openai-chat", "Chat Completions", "/chat/completions", provider.Endpoints("openai-chat")},
	{"openai-responses", "Responses", "/responses", provider.Endpoints("openai-responses")},
	{"anthropic", "Anthropic Messages", "/v1/messages", provider.Endpoints("anthropic")},
	{"gemini", "Google Gemini", "/models/{model}:generateContent", provider.Endpoints("gemini")},
	{"tollarch-decision", "Tollarch Decision API", "/v1/decisions", provider.Endpoints("tollarch-decision")},
}

var channelPresets = provider.Presets()

func supportsChannelProtocol(id string) bool {
	for _, protocol := range channelProtocols {
		if protocol.ID == id {
			return true
		}
	}
	return false
}
