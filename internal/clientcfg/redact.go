package clientcfg

import (
	"regexp"
	"strings"
)

var (
	// Matches Tollarch API keys (tla_*) and common provider keys (sk-*).
	tlaKeyPattern    = regexp.MustCompile(`\b(?:ptc|tla)_[A-Za-z0-9._-]+`)
	skKeyPattern     = regexp.MustCompile(`\bsk-[A-Za-z0-9._-]{8,}`)
	bearerPattern    = regexp.MustCompile(`(?i)(\bBearer\s+)([A-Za-z0-9._~+/=-]{4,})`)
	jsonSecretKVRe   = regexp.MustCompile(`(?i)("(?:[^"]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|secret_?key|password)[^"]*)"\s*:\s*")([^"]*)(")`)
	tomlSecretDQRe   = regexp.MustCompile(`(?i)(\b[A-Za-z0-9_-]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|secret_?key|password|bearer_?token|private_?key)\b\s*=\s*")([^"]*)(")`)
	tomlSecretSQRe   = regexp.MustCompile(`(?i)(\b[A-Za-z0-9_-]*(?:api_?key|auth_?token|access_?token|refresh_?token|client_?secret|secret_?key|password|bearer_?token|private_?key)\b\s*=\s*')([^']*)(')`)
	plainEnvVarName  = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	placeholderValue = regexp.MustCompile(`^<[^>]+>$|^\$\{?[A-Za-z_][A-Za-z0-9_]*\}?$`)
)

// RedactSecrets masks Tollarch API keys (tla_*), Bearer tokens, and obvious credential
// values so no plaintext secret appears in a preview or an error.
func RedactSecrets(s string) string {
	out := tlaKeyPattern.ReplaceAllString(s, "tla_****")
	out = skKeyPattern.ReplaceAllString(out, "sk-****")
	out = bearerPattern.ReplaceAllString(out, "${1}****")
	out = jsonSecretKVRe.ReplaceAllStringFunc(out, func(match string) string {
		parts := jsonSecretKVRe.FindStringSubmatch(match)
		if len(parts) != 4 {
			return match
		}
		val := parts[2]
		if val == "" || strings.HasPrefix(val, "tla_****") || strings.HasPrefix(val, "sk-****") || placeholderValue.MatchString(val) {
			return match
		}
		return parts[1] + "****" + parts[3]
	})
	redactTOML := func(re *regexp.Regexp, in string) string {
		return re.ReplaceAllStringFunc(in, func(match string) string {
			parts := re.FindStringSubmatch(match)
			if len(parts) != 4 {
				return match
			}
			val := parts[2]
			if val == "" || strings.HasPrefix(val, "tla_****") || strings.HasPrefix(val, "sk-****") || placeholderValue.MatchString(val) || plainEnvVarName.MatchString(val) {
				return match
			}
			return parts[1] + "****" + parts[3]
		})
	}
	out = redactTOML(tomlSecretDQRe, out)
	out = redactTOML(tomlSecretSQRe, out)
	return out
}
