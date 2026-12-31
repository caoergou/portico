package access

import (
	"regexp"
	"strings"
)

// Names for a caller that is not one of knownClients.
const (
	ClientOther   = "other" // it sent a User-Agent nobody knows
	ClientMissing = "none"  // it sent no User-Agent
)

type knownClient struct {
	name string
	// ua finds the client's product name in a User-Agent. Its group is the
	// version: one to four short numbers. Everything else is dropped.
	ua *regexp.Regexp
	// version overrides the version extracted from ua when the product name
	// does not put the version directly after it.
	version *regexp.Regexp
}

const clientVersion = `/(?:[a-z]+ )?v?([0-9]{1,6}(?:\.[0-9]{1,6}){0,3})(?:[^0-9.]|$)`

// knownClients is searched in order: some clients also name the SDK they use.
var knownClients = []knownClient{
	// Tools built around Claude Code have names such as claude-code-router.
	{"claude-code", regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])claude-(?:code|cli)(?:` + clientVersion + `|[^a-z0-9_-]|$)`), nil},
	// The editions of the others extend the name: codex_cli_rs, Codex Desktop, AsyncOpenAI.
	{"codex", regexp.MustCompile(`(?i)codex(?: desktop|[a-z_-]*)(?:` + clientVersion + `)?`), nil},
	// Gemini CLI in a Cursor terminal names its surface "cursor", so it has to
	// be checked before the cursor rule.
	{"gemini-cli", regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])gemini[-_ ]?cli[a-z0-9_-]*(?:` + clientVersion + `|[^a-z0-9_-]|$)`),
		regexp.MustCompile(`(?i)(?:cloudcodevscode|geminicli|gemini[-_ ]?cli)(?:/[a-z][a-z_-]*)?` + clientVersion)},
	{"cursor", regexp.MustCompile(`(?i)cursor[a-z_-]*(?:` + clientVersion + `)?`), nil},
	{"opencode", regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])opencode(?:/[a-z][a-z_-]*)?(?:` + clientVersion + `|[^a-z0-9_-]|$)`), nil},
	{"pi", regexp.MustCompile(`(?i)(?:^\s*(?:pi|pi-coding-agent)(?:[ \t]|$)|(?:^|[^a-z0-9_-])(?:pi|pi-coding-agent)(?:` + clientVersion + `|/))`), nil},
	{"deepseek-harness", regexp.MustCompile(`(?i)(?:^|[^a-z0-9_-])(?:deepseek[-_ ]?harness|dsh)(?:` + clientVersion + `|[^a-z0-9_-]|$)`), nil},
	{"anthropic-sdk", regexp.MustCompile(`(?i)anthropic[a-z_-]*(?:` + clientVersion + `)?`), nil},
	{"openai-sdk", regexp.MustCompile(`(?i)openai[a-z_-]*(?:` + clientVersion + `)?`), nil},
	{"curl", regexp.MustCompile(`(?i)curl[a-z_-]*(?:` + clientVersion + `)?`), nil},
}

// IdentifyClient turns a User-Agent into a fixed name and a version of digits
// and dots, empty when the client reports none. The header itself is never kept.
func IdentifyClient(userAgent string) (name, version string) {
	if strings.TrimSpace(userAgent) == "" {
		return ClientMissing, ""
	}
	for _, c := range knownClients {
		if m := c.ua.FindStringSubmatch(userAgent); m != nil {
			version := m[1]
			if c.version != nil {
				version = ""
				if vm := c.version.FindStringSubmatch(userAgent); vm != nil {
					version = vm[1]
				}
			}
			// A copy: the match shares the memory of the whole header.
			return c.name, strings.Clone(version)
		}
	}
	return ClientOther, ""
}

// KnownClient reports whether a recorded name is one of a client Tollarch knows.
func KnownClient(name string) bool {
	for _, c := range knownClients {
		if c.name == name {
			return true
		}
	}
	return false
}
