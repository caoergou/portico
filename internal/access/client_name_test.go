package access

import (
	"strings"
	"testing"
	"unsafe"
)

func TestIdentifyClient(t *testing.T) {
	for _, tc := range []struct{ ua, name, version string }{
		{"claude-cli/2.1.44 (external, cli)", "claude-code", "2.1.44"},
		{"claude-code/2.1", "claude-code", "2.1"},
		{"codex_cli_rs/0.46.0 (Ubuntu 24.4.0; x86_64)", "codex", "0.46.0"},
		{"Codex-CLI/0.8 (openai)", "codex", "0.8"},
		{"Mozilla/5.0 (X11) Cursor/1.7.2 Chrome/138.0.0.0", "cursor", "1.7.2"},
		{"Anthropic/JS 0.30.0", "anthropic-sdk", "0.30.0"},
		{"AsyncOpenAI/Python 1.55.0", "openai-sdk", "1.55.0"},
		{"curl/8.5.0", "curl", "8.5.0"},
		{"Codex Desktop/0.108.0 (Mac OS 26.1)", "codex", "0.108.0"},
		{"codex-tui/0.90.1", "codex", "0.90.1"},
		{"GeminiCLI/0.74.1/gemini-2.5-pro (linux; x64; cli)", "gemini-cli", "0.74.1"},
		{"GeminiCLI/0.74.1/gemini-2.5-pro (linux; x64; cursor)", "gemini-cli", "0.74.1"},
		{"CloudCodeVSCode/0.74.1 (aidev_client; os_type=linux; arch=x64; host_path=VSCode/1.100.0; proxy_client=geminicli)", "gemini-cli", "0.74.1"},
		{"GeminiCLI-acp-zed/0.34.0/gemini-pro (linux; x64; zed)", "gemini-cli", "0.34.0"},
		{"GeminiCLI-a2a-server/0.34.0/gemini-pro (linux; x64; vscode)", "gemini-cli", "0.34.0"},
		{"opencode/1.19.6", "opencode", "1.19.6"},
		{"opencode/local/1.19.6/cli", "opencode", "1.19.6"},
		{"pi/1.10.0 (linux; node/v22.22.0; x64)", "pi", "1.10.0"},
		{"pi", "pi", ""},
		{"pi/" + strings.Repeat("9", 100_000), "pi", ""},
		{"deepseek-harness/0.4.0-rc.1 (+https://github.com/deepseek-ai/deepseek-harness) dsh-profile/desktop", "deepseek-harness", "0.4.0"},
		{"dsh/0.3.0", "deepseek-harness", "0.3.0"},
		{"claude-cli/2.1.44 (external) anthropic-sdk/0.3", "claude-code", "2.1.44"},
		// A tool built around Claude Code is another tool.
		{"claude-code-router/1.2", "other", ""},
		{"my-claude-code/1.2", "other", ""},
		{"codex some-proxy/9.9", "codex", ""},
		{"claude-code/3.0.0-beta.2", "claude-code", "3.0.0"},
		{"", "none", ""},
		{" \t", "none", ""},
		{"SomeTool/9.9 (secret-marker)", "other", ""},
		{"Mozilla/5.0 (X11; Linux armv7l) Raspberry Pi", "other", ""},
		{"windsurf/1.0", "other", ""},
		{"dsh-profile/desktop", "other", ""},
		// Another product's version is not the client's.
		{"codex (node/22.1.0)", "codex", ""},
		// Forged and oversized values lose everything but a plain, short version.
		{`codex/<img src=x onerror=alert(1)>`, "codex", ""},
		{`curl/8.5.0<script>alert(1)</script>`, "curl", "8.5.0"},
		{"curl/" + strings.Repeat("9", 100_000), "curl", ""},
		{"curl/1" + strings.Repeat(".1", 50_000), "curl", ""},
		{"curl/٣.٤", "curl", ""},
	} {
		name, version := IdentifyClient(tc.ua)
		if name != tc.name || version != tc.version {
			t.Errorf("%.60q = %q %q, want %q %q", tc.ua, name, version, tc.name, tc.version)
		}
	}
}

func TestKnownClientMatchesTheTable(t *testing.T) {
	for _, ua := range []string{"claude-code/1", "codex/1", "cursor/1", "gemini-cli/1", "opencode/1", "pi/1", "deepseek-harness/1", "anthropic/1", "openai/1", "curl/1", "x/1", ""} {
		name, version := IdentifyClient(ua)
		if want := name != ClientOther && name != ClientMissing; KnownClient(name) != want || (version == "1") != want {
			t.Errorf("%q: %q %q, known %v", ua, name, version, KnownClient(name))
		}
	}
	if KnownClient("") || KnownClient("codex/1") {
		t.Error("a value that is no recorded name is known")
	}
}

// Records keep the version for a long time, so it must not hold the header.
func TestClientVersionDoesNotKeepTheHeader(t *testing.T) {
	ua := strings.Clone("codex/1.2.3 " + strings.Repeat("x", 4096))
	_, version := IdentifyClient(ua)
	start, at := uintptr(unsafe.Pointer(unsafe.StringData(ua))), uintptr(unsafe.Pointer(unsafe.StringData(version)))
	if version != "1.2.3" || at >= start && at < start+uintptr(len(ua)) {
		t.Errorf("version %q shares the memory of the header", version)
	}
}
