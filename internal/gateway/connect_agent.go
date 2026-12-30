package gateway

import (
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"strings"
)

//go:embed connect/agent.md
var connectAgentGuide string

func quoteShellURL(raw string) string {
	if strings.Contains(raw, "[") {
		return "'" + raw + "'"
	}
	return raw
}

// buildConnectAgentGuide renders the hosted, zero-secret Markdown guide that a
// coding assistant follows to install tollarch, sign in via browser approval,
// configure a client with automatic backup, verify, and later undo setup.
func buildConnectAgentGuide(base string) string {
	isHTTP := strings.HasPrefix(base, "http://")
	httpFlag := ""
	shInstall := fmt.Sprintf("curl -fsS %s | sh", quoteShellURL(base+"/install.sh"))
	psInstall := fmt.Sprintf("irm %s | iex", quoteShellURL(base+"/install.ps1"))
	if isHTTP {
		httpFlag = " --allow-http"
		shInstall += " -s -- --allow-http"
		psInstall = fmt.Sprintf("& ([scriptblock]::Create((irm %s))) -AllowHttp", quoteShellURL(base+"/install.ps1"))
	}

	return strings.NewReplacer(
		"{{base}}", base,
		"{{login}}", "tollarch login --base "+quoteShellURL(base)+httpFlag,
		"{{login.args}}", "login --base "+base+httpFlag, // the program gets them without a shell
		"{{update}}", "tollarch update --base "+quoteShellURL(base)+httpFlag,
		"{{install.sh}}", shInstall,
		"{{install.ps1}}", psInstall,
	).Replace(connectAgentGuide)
}

// handleConnectAgentGuide serves an unauthenticated, zero-secret Markdown guide
// for coding assistants to install tollarch, sign in via browser approval,
// configure a client with backup, verify, and later undo setup.
func (g *Gateway) handleConnectAgentGuide(w http.ResponseWriter, _ *http.Request) {
	connectRequest(w)
	base := g.connectBaseURL()
	if base == "" {
		writeErr(w, hintPublicURL)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, buildConnectAgentGuide(base))
}
