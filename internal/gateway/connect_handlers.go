package gateway

import (
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/clientcfg"
)

//go:embed connect/connect.sh
var connectScript string

//go:embed connect/connect.ps1
var connectPowerShell string

var (
	connectCodeFormat = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	connectHostFormat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]{0,62}$`)
	connectURLFormat  = regexp.MustCompile(`^https?://[A-Za-z0-9.\-:\[\]]+(/[A-Za-z0-9._~/-]*)?$`)
)

const connectAttemptsPerMinute = 20

type connectWindow struct {
	start time.Time
	count int
}

var connectAttempts = struct {
	sync.Mutex
	peers map[string]connectWindow
}{peers: make(map[string]connectWindow)}

func allowConnectAttempt(peer string, now time.Time) bool {
	if peer == "" {
		return true
	}
	connectAttempts.Lock()
	defer connectAttempts.Unlock()
	window := connectAttempts.peers[peer]
	return now.Sub(window.start) >= time.Minute || window.count < connectAttemptsPerMinute
}

func recordConnectFailure(peer string, now time.Time) {
	if peer == "" {
		return
	}
	connectAttempts.Lock()
	defer connectAttempts.Unlock()
	window, exists := connectAttempts.peers[peer]
	if !exists && len(connectAttempts.peers) >= 4096 {
		var oldest string
		for ip, candidate := range connectAttempts.peers {
			if oldest == "" || candidate.start.Before(connectAttempts.peers[oldest].start) {
				oldest = ip
			}
		}
		delete(connectAttempts.peers, oldest)
	}
	if now.Sub(window.start) >= time.Minute {
		window = connectWindow{start: now}
	}
	window.count++
	connectAttempts.peers[peer] = window
}

func connectRequest(w http.ResponseWriter) string {
	w.Header().Set("Cache-Control", "no-store")
	id := newID()
	w.Header().Set("X-Tollarch-Request-Id", id)
	return id
}

func (g *Gateway) handleIssueConnectCode(w http.ResponseWriter, r *http.Request) {
	id := connectRequest(w)
	if hasKeyHeader(r) {
		writeErr(w, access.ErrNotEntitled)
		return
	}
	if _, err := g.session(r); err != nil {
		writeErr(w, err)
		return
	}
	g.portalAuth(func(w http.ResponseWriter, r *http.Request) {
		code, expires, err := g.Access.IssueConnectCode(r.Context(), principalFrom(r.Context()).User, id)
		if err != nil {
			if errors.Is(err, access.ErrConnectCodeLimit) {
				writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]string{
					"type": "connect_code_limit", "message": "Wait for an unused connect code to expire or redeem one.",
				}})
				return
			}
			if errors.Is(err, access.ErrConnectCodeInvalid) {
				writeErr(w, access.ErrUnauthenticated)
				return
			}
			writeConnectExchangeError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, struct {
			Code      string    `json:"code"`
			ExpiresAt time.Time `json:"expires_at"`
			Command   string    `json:"command,omitempty"`
		}{code, expires, g.connectCommand()})
	})(w, r)
}

type connectExchangeInput struct {
	Model         string `json:"model,omitempty"`
	OpusModel     string `json:"opus_model,omitempty"`
	SonnetModel   string `json:"sonnet_model,omitempty"`
	HaikuModel    string `json:"haiku_model,omitempty"`
	SubagentModel string `json:"subagent_model,omitempty"`
	Code          string `json:"code"`
	Hostname      string `json:"hostname"`
	Client        string `json:"client"`
}

type connectExchangeResponse struct {
	Key      string                `json:"key"`
	Models   []clientcfg.Model     `json:"models"`
	Claude   clientcfg.Config      `json:"claude"`
	Codex    clientcfg.Config      `json:"codex"`
	Examples clientcfg.APIExamples `json:"examples"`
	Warnings []string              `json:"warnings,omitempty"`
}

func (g *Gateway) handleConnectExchange(w http.ResponseWriter, r *http.Request) {
	id := connectRequest(w)
	peer := g.clientPeer(r)
	if !allowConnectAttempt(peer, time.Now()) {
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": map[string]string{
			"type": "connect_rate_limit", "message": "Try again in one minute.",
		}})
		return
	}
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{
			"type": "unsupported_media_type", "message": "Send the request as application/json.",
		}})
		return
	}
	success := false
	defer func() {
		if !success {
			recordConnectFailure(peer, time.Now())
		}
	}()
	var input connectExchangeInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if dec.Decode(&input) != nil || dec.Decode(new(any)) != io.EOF || !connectHostFormat.MatchString(input.Hostname) ||
		(input.Client != "claude" && input.Client != "codex" && input.Client != "api") {
		writeErr(w, hintConnectFields)
		return
	}
	if !connectCodeFormat.MatchString(input.Code) {
		writeConnectExchangeError(w, access.ErrConnectCodeInvalid)
		return
	}
	base := g.connectBaseURL()
	if base == "" {
		writeErr(w, hintPublicURL)
		return
	}
	p, err := g.Access.ConnectCodePrincipal(r.Context(), input.Code)
	if err != nil {
		writeConnectExchangeError(w, err)
		return
	}
	models := g.connectModels(r.Context(), p)
	if input.Model != "" {
		preferred := slices.IndexFunc(models, func(m clientcfg.Model) bool {
			if m.ID != input.Model {
				return false
			}
			return input.Client == "claude" && slices.Contains(m.Protocols, "anthropic") ||
				input.Client == "codex" && slices.Contains(m.Protocols, "openai-responses")
		})
		if preferred == -1 {
			writeErr(w, access.ErrNotEntitled)
			return
		}
		model := models[preferred]
		copy(models[1:preferred+1], models[:preferred])
		models[0] = model
	}
	slots := clientcfg.ClaudeSlots{
		Opus:     input.OpusModel,
		Sonnet:   input.SonnetModel,
		Haiku:    input.HaikuModel,
		Subagent: input.SubagentModel,
	}
	for _, requested := range []string{slots.Opus, slots.Sonnet, slots.Haiku, slots.Subagent} {
		if requested == "" {
			continue
		}
		if input.Client != "claude" || !slices.ContainsFunc(models, func(m clientcfg.Model) bool {
			return m.ID == requested && slices.Contains(m.Protocols, "anthropic")
		}) {
			writeErr(w, access.ErrNotEntitled)
			return
		}
	}
	// Without a named model, the same choice as in 'tollarch setup'.
	forClaude, forCodex := clientcfg.WithProtocol(models, "anthropic"), clientcfg.WithProtocol(models, "openai-responses")
	slots.Model = clientcfg.DefaultModel("claude", forClaude)
	codexModel := clientcfg.DefaultModel("codex", forCodex)
	if input.Model != "" {
		slots.Model, codexModel = input.Model, input.Model
	}
	forCodex = slices.DeleteFunc(forCodex, func(m clientcfg.Model) bool { return m.ID != codexModel })
	out := connectExchangeResponse{
		Models: models, Claude: clientcfg.ClaudeWithSlots(base, forClaude, clientcfg.DefaultTiers(forClaude, slots)),
		Codex: clientcfg.Codex(base, forCodex), Examples: clientcfg.Examples(base, models),
	}
	if strings.HasPrefix(base, "http://") {
		out.Warnings = []string{"Tollarch is using HTTP. Anyone on the network path can read the connect code and personal key. Configure HTTPS before using this endpoint over an untrusted network."}
	}
	out.Key, err = g.Access.ExchangeConnectCode(r.Context(), input.Code, p.User, input.Hostname+"-"+input.Client, id)
	if err != nil {
		writeConnectExchangeError(w, err)
		return
	}
	success = true
	writeJSON(w, http.StatusCreated, out)
}

func writeConnectExchangeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, access.ErrConnectCodeInvalid):
		writeErr(w, hintRenewConnectCode)
	case errors.Is(err, access.ErrKeysDisabled):
		writeErr(w, hintConnectStorage)
	default:
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{
			"type": "internal_error", "message": "Could not save connect credentials. Ask the administrator to check storage.",
		}})
	}
}

func (g *Gateway) connectModels(ctx context.Context, p *access.Principal) []clientcfg.Model {
	caps := g.memberCapabilities(ctx, p)
	sort.SliceStable(caps, func(i, j int) bool {
		if caps[i].Priority != caps[j].Priority {
			return caps[i].Priority > caps[j].Priority
		}
		return caps[i].Name < caps[j].Name
	})
	models := make([]clientcfg.Model, 0)
	seen := map[string]bool{}
	for _, c := range caps {
		if c.Kind == "model" && c.Entitled && c.Available && len(c.ClientProtocols) > 0 && !seen[c.Name] {
			seen[c.Name] = true
			protocols := slices.Clone(c.ClientProtocols)
			slices.Sort(protocols)
			models = append(models, clientcfg.Model{ID: c.Name, Protocols: protocols, ClaudeCode: c.ClaudeCode, CodexWebSearch: c.CodexWebSearch, Fixed: c.fixedName})
		}
	}
	return models
}

func (g *Gateway) connectCommand() string {
	if base := g.connectBaseURL(); strings.HasPrefix(base, "https://") {
		return "curl --proto '=https' -fsS '" + base + "/connect.sh' | sh -s 3</dev/tty"
	}
	return ""
}

func (g *Gateway) connectBaseURL() string {
	base := strings.TrimRight(g.Cfg.ExplicitPublicURL(), "/")
	if !connectURLFormat.MatchString(base) {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return base
}

// handleConnectScript serves one installer under two names. /connect.* sets up a
// client unless told otherwise; /install.* installs tollarch and signs in.
func (g *Gateway) handleConnectScript(w http.ResponseWriter, r *http.Request) {
	connectRequest(w)
	base := g.connectBaseURL()
	if base == "" {
		writeErr(w, hintPublicURL)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	install := strings.HasPrefix(path.Base(r.URL.Path), "install.")
	if strings.HasSuffix(r.URL.Path, ".ps1") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, python, _ := strings.Cut(connectScript, "4<<'TOLLARCH_PY'\n")
		python, _, _ = strings.Cut(python, "\nTOLLARCH_PY\n")
		script := strings.Replace(connectPowerShell, "@@TOLLARCH_PYTHON@@", base64.StdEncoding.EncodeToString([]byte(python)), 1)
		if install {
			script = strings.Replace(script, "$entry = 'connect'", "$entry = 'install'", 1)
		}
		_, _ = io.WriteString(w, strings.Replace(script, "@@TOLLARCH_BASE_URL@@", base, 1))
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	script := connectScript
	if install {
		// 只取到安装结束为止：短脚本能整份进管道，登录等待期间 curl 不会报写入失败。
		script, _, _ = strings.Cut(script, "# /install.sh ends here.")
		script = strings.Replace(script, "entry='connect'", "entry='install'", 1)
	}
	_, _ = io.WriteString(w, strings.Replace(script, "@@TOLLARCH_BASE_URL@@", base, 1))
}
