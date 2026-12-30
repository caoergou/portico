package manifest

var builtinHarnesses = []HarnessManifest{
	{
		ID:           "claude-code",
		DisplayName:  "Claude Code",
		Protocol:     ProtocolAnthropicMessages,
		ConfigFormat: ConfigFormatJSON,
		ConfigPath:   "~/.claude/settings.json",
		EnvVars: map[string]string{
			"ANTHROPIC_BASE_URL":             "{{base_url}}",
			"ANTHROPIC_AUTH_TOKEN":           "{{api_key}}",
			"ANTHROPIC_MODEL":                "{{model}}",
			"ANTHROPIC_DEFAULT_OPUS_MODEL":   "{{model_opus}}",
			"ANTHROPIC_DEFAULT_SONNET_MODEL": "{{model_sonnet}}",
			"ANTHROPIC_DEFAULT_HAIKU_MODEL":  "{{model_haiku}}",
			"CLAUDE_CODE_SUBAGENT_MODEL":     "{{model_haiku}}",
		},
		ManagedKeys: []string{
			"env.ANTHROPIC_BASE_URL",
			"env.ANTHROPIC_AUTH_TOKEN",
			"env.ANTHROPIC_MODEL",
			"env.ANTHROPIC_DEFAULT_OPUS_MODEL",
			"env.ANTHROPIC_DEFAULT_SONNET_MODEL",
			"env.ANTHROPIC_DEFAULT_HAIKU_MODEL",
			"env.CLAUDE_CODE_SUBAGENT_MODEL",
		},
		Detect: HarnessDetect{
			Bins:        []string{"claude"},
			Paths:       []string{"~/.claude"},
			VersionArgs: []string{"--version"},
		},
		DocsURL: "https://code.claude.com/docs",
		Source:  "builtin",
	},
	{
		ID:           "codex",
		DisplayName:  "OpenAI Codex CLI",
		Protocol:     ProtocolOpenAIResponses,
		ConfigFormat: ConfigFormatTOML,
		ConfigPath:   "~/.codex/config.toml",
		EnvVars: map[string]string{
			"TOLLARCH_API_KEY": "{{api_key}}",
		},
		TOMLBlock: &TOMLBlock{
			StartMarker: "# BEGIN TOLLARCH MANAGED BLOCK",
			EndMarker:   "# END TOLLARCH MANAGED BLOCK",
			Section:     "model_providers.tollarch",
		},
		Detect: HarnessDetect{
			Bins:        []string{"codex"},
			Paths:       []string{"~/.codex"},
			VersionArgs: []string{"--version"},
		},
		DocsURL: "https://developers.openai.com/codex",
		Source:  "builtin",
	},
	{
		ID:           "opencode",
		DisplayName:  "OpenCode",
		Protocol:     ProtocolOpenAIChat,
		ConfigFormat: ConfigFormatJSON,
		ConfigPath:   "$XDG_CONFIG_HOME/opencode/opencode.json",
		EnvVars: map[string]string{
			"TOLLARCH_API_KEY": "{{api_key}}",
		},
		ManagedKeys: []string{
			"model",
			"provider.tollarch",
		},
		Detect: HarnessDetect{
			Bins:        []string{"opencode"},
			Paths:       []string{"$XDG_CONFIG_HOME/opencode"},
			VersionArgs: []string{"--version"},
		},
		DocsURL: "https://opencode.ai/docs",
		Source:  "builtin",
	},
	{
		ID:           "pi",
		DisplayName:  "Pi",
		Protocol:     ProtocolOpenAIResponses,
		ConfigFormat: ConfigFormatJSON,
		ConfigPath:   "~/.pi/agent/models.json",
		EnvVars: map[string]string{
			"TOLLARCH_API_KEY": "{{api_key}}",
		},
		ManagedKeys: []string{
			"providers.tollarch",
		},
		Detect: HarnessDetect{
			Bins:        []string{"pi"},
			Paths:       []string{"~/.pi/agent"},
			VersionArgs: []string{"--version"},
		},
		DocsURL: "https://pi.dev",
		Source:  "builtin",
	},
	{
		ID:           "gemini-cli",
		DisplayName:  "Gemini CLI",
		Protocol:     ProtocolGemini,
		ConfigFormat: ConfigFormatJSON,
		ConfigPath:   "~/.gemini/settings.json",
		KeyFile:      "~/.gemini/.env",
		EnvVars: map[string]string{
			"GEMINI_API_KEY":         "{{api_key}}",
			"GOOGLE_GEMINI_BASE_URL": "{{base_url}}",
		},
		ManagedKeys: []string{
			"security.auth.selectedType",
			"model",
			"modelConfigs.customAliases.chat-base",
		},
		Detect: HarnessDetect{
			Bins:        []string{"gemini"},
			Paths:       []string{"~/.gemini"},
			VersionArgs: []string{"--version"},
		},
		DocsURL: "https://github.com/google-gemini/gemini-cli",
		Source:  "builtin",
	},
	{
		ID:           "dsh",
		DisplayName:  "DeepSeek Harness (dsh)",
		Protocol:     ProtocolOpenAIChat,
		ConfigFormat: ConfigFormatYAML,
		ConfigPath:   "$DSH_HOME/cordis.patch.yml",
		KeyFile:      "$DSH_HOME/.env",
		EnvVars: map[string]string{
			"TOLLARCH_API_KEY": "{{api_key}}",
		},
		Detect: HarnessDetect{
			Bins:        []string{"dsh"},
			Paths:       []string{"$DSH_HOME"},
			VersionArgs: []string{"--version"},
		},
		VersionConstraint: &VersionConstraint{
			MinVersion:   "0.3.0",
			FallbackMode: "manual_only",
			Notes:        "Provider rows in the home patch exist since 0.2.3-alpha.4.",
		},
		DocsURL: "https://github.com/deepseek-ai/deepseek-harness",
		Source:  "builtin",
	},
}

// Builtins returns deep copies of all built-in Tollarch harness manifests.
func Builtins() []HarnessManifest {
	out := make([]HarnessManifest, len(builtinHarnesses))
	for i, m := range builtinHarnesses {
		out[i] = m.Clone()
	}
	return out
}
