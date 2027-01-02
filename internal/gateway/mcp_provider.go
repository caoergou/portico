package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

// mcpProvider exposes category tools and upstream MCP servers as one tool list,
// filtered for the caller.
type mcpProvider struct{ g *Gateway }

const sep = "__"

var errMCPBillingGroupUnavailable = errors.New("MCP billing group unavailable")

func withMCPBillingGroup(ctx context.Context) (context.Context, error) {
	ctx, err := withDeferredBillingGroup(ctx)
	if err != nil {
		return ctx, errMCPBillingGroupUnavailable
	}
	return ctx, nil
}

func writeMCPBillingError(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errMCPBillingGroupUnavailable) {
		return false
	}
	writeErr(w, errLedgerUnavailable)
	return true
}

func searchTool() mcp.Tool {
	return mcp.Tool{Name: "web_search", Description: "Search the web through the company's search vendors (web-search@1). Returns results with title, url and content.",
		InputSchema: map[string]any{"type": "object", "required": []string{"query"}, "properties": map[string]any{
			"query":           map[string]any{"type": "string"},
			"max_results":     map[string]any{"type": "integer", "minimum": 1, "maximum": 20},
			"depth":           map[string]any{"type": "string", "enum": []string{"basic", "advanced"}},
			"time_range":      map[string]any{"type": "string", "enum": []string{"day", "week", "month", "year"}},
			"include_domains": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		}}, Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": true}}
}

func imageTool() mcp.Tool {
	return mcp.Tool{Name: "generate_image", Description: "Generate images through the company's image vendors (image-generation@1). Returns image URLs.",
		InputSchema: map[string]any{"type": "object", "required": []string{"prompt"}, "properties": map[string]any{
			"prompt": map[string]any{"type": "string"},
			"size":   map[string]any{"type": "string", "description": "1K, 2K or WIDTHxHEIGHT"},
			"n":      map[string]any{"type": "integer", "minimum": 1, "maximum": 4},
		}}, Annotations: map[string]any{"readOnlyHint": true, "openWorldHint": true}}
}

// allowedTools returns upstream tool names the caller may use on plugin m.
// Tools that belong to no group are never exposed (default deny).
func (g *Gateway) allowedTools(p *access.Principal, m *manifest.Manifest) map[string]bool {
	held := g.Access.ToolGroups(p, m.ID)
	out := map[string]bool{}
	for group, names := range m.Tools {
		if held[group] {
			for _, n := range names {
				out[n] = true
			}
		}
	}
	return out
}

// upstreamHeaders builds the credential headers for one caller.
func (g *Gateway) upstreamHeaders(p *access.Principal, m *manifest.Manifest, allowed map[string]bool) (map[string]string, string, error) {
	h := map[string]string{}
	credKey := m.ID + "|org"
	for k, v := range m.Upstream.Headers {
		h[k] = expandSecrets(m, v)
	}
	if m.Credential == "per_user_oauth" {
		tok := g.Access.VaultToken(m.ID, p.User)
		if tok == "" {
			return nil, "", errNotConnected
		}
		header := "Authorization"
		prefix := "Bearer "
		if m.OAuth != nil && m.OAuth.Inject["header"] != "" {
			header, prefix = m.OAuth.Inject["header"], m.OAuth.Inject["prefix"]
		}
		h[header] = prefix + tok
		credKey = m.ID + "|" + p.User
	}
	if m.Upstream.AllowedToolsHeader != "" {
		if len(allowed) == 0 {
			return nil, "", access.ErrNotEntitled
		}
		var names []string
		for n := range allowed {
			names = append(names, n)
		}
		sort.Strings(names)
		h[m.Upstream.AllowedToolsHeader] = strings.Join(names, ",")
	}
	return h, credKey, nil
}

var errNotConnected = fmt.Errorf("account not connected")

func expandSecrets(m *manifest.Manifest, v string) string {
	for _, f := range m.SecretFields() {
		v = strings.ReplaceAll(v, "${secret:"+f+"}", m.Secret(f))
	}
	return v
}

func (g *Gateway) upstreamTools(ctx context.Context, p *access.Principal, m *manifest.Manifest) ([]mcp.Tool, error) {
	allowed := g.allowedTools(p, m)
	headers, credKey, err := g.upstreamHeaders(p, m, allowed)
	if err != nil {
		return nil, err
	}
	var tools []mcp.Tool
	if c, ok := g.toolCache.Load(credKey); ok && time.Since(c.(cachedTools).at) < time.Minute {
		tools = c.(cachedTools).tools
	} else {
		g.mu.RLock()
		up := g.upstreams[m.ID]
		g.mu.RUnlock()
		asked := time.Now()
		tools, err = up.ListTools(ctx, credKey, headers)
		if err != nil {
			return nil, err
		}
		// A change that was seen is saved also when the member has left. A list with
		// an unsaved version is read again next time.
		if g.saveListedTools(context.WithoutCancel(ctx), m, tools, asked, time.Now()) {
			g.toolCache.Store(credKey, cachedTools{time.Now(), tools})
		}
	}
	var out []mcp.Tool
	for _, t := range tools {
		if allowed[t.Name] {
			// Hide a tool whose description or schema changed since it was
			// pinned, until an admin reviews it (rug-pull protection). The list can
			// be an old one, so it is compared here and changes nothing.
			if reviewed, held := g.toolHeld(ctx, pinKey(m.ID, t.Name)); held || reviewed != fingerprint(t) {
				continue
			}
			t.Name = m.ID + sep + t.Name
			t.Description = "[" + m.Name + "] " + t.Description
			out = append(out, t)
		}
	}
	return out, nil
}

func (pr mcpProvider) ListTools(ctx context.Context) ([]mcp.Tool, error) {
	g, p := pr.g, principalFrom(ctx)
	var tools []mcp.Tool
	if g.Access.Entitled(p, "tool:web-search") && len(g.Router.Vendors(g.Plugins(), "web-search")) > 0 {
		tools = append(tools, searchTool())
	}
	if g.Access.Entitled(p, "tool:image-generation") && len(g.Router.Vendors(g.Plugins(), "image-generation")) > 0 {
		tools = append(tools, imageTool())
	}
	tools = append(tools, g.skillTools(p)...)
	for _, m := range g.Plugins() {
		if m.Kind != manifest.KindMCP || !g.Access.Entitled(p, "mcp:"+m.ID) || len(m.MissingSecrets()) > 0 {
			continue
		}
		ts, err := g.upstreamTools(ctx, p, m)
		if err == errNotConnected {
			text := localized(mcpAccountInstructions, requestLocale(ctx))
			tools = append(tools, mcp.Tool{Name: m.ID + sep + "connect", Description: fmt.Sprintf(text.description, firstNonEmptyStr(m.Name, m.ID)),
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{}}})
			continue
		}
		if err != nil {
			continue // an unreachable server must not hide the others
		}
		tools = append(tools, ts...)
	}
	return tools, nil
}

type hiddenMCPSearchResponse struct {
	Results []category.SearchResult `json:"results"`
	Answer  string                  `json:"answer,omitempty"`
}

type hiddenMCPImageResponse struct {
	Images []category.Image `json:"images"`
}

// What a member reads when a tool did not answer. The error itself can have the
// address of a server and words of its answer, so only the record keeps it.
var (
	toolUnreachable = errorTranslations{
		"en":    {"The tool server cannot be reached, so the call was not sent.", "Try again later. If it keeps failing, give the request ID to your administrator."},
		"zh-CN": {"连不上工具服务器，这次调用没有发出。", "请稍后重试。如果一直失败，请把请求 ID 发给管理员。"},
	}
	toolNotOpened = errorTranslations{
		"en":    {"Tollarch could not open a session with the tool server, so the call was not sent.", "Give the request ID to your administrator, who can check the setup of the server."},
		"zh-CN": {"Tollarch 没能与工具服务器建立会话，这次调用没有发出。", "请把请求 ID 发给管理员，由管理员检查服务器的设置。"},
	}
	toolUnanswered = errorTranslations{
		"en":    {"The tool server did not send a complete answer in time, so the tool may have run.", "Check the result before you call it again. If it keeps failing, give the request ID to your administrator."},
		"zh-CN": {"工具服务器没有及时返回完整结果，工具可能已经执行。", "请先确认结果，再决定是否重试。如果一直失败，请把请求 ID 发给管理员。"},
	}
	toolRefused = errorTranslations{
		"en":    {"The tool server refused the call.", "Check the arguments and try again. If it keeps failing, give the request ID to your administrator."},
		"zh-CN": {"工具服务器拒绝了这次调用。", "请检查参数后重试。如果一直失败，请把请求 ID 发给管理员。"},
	}
	toolUnderReview = errorTranslations{
		"en":    {"This tool changed at its provider, so the call was not sent.", "It can be used again after an administrator has reviewed the change. Give the request ID to your administrator."},
		"zh-CN": {"这个工具在提供方那里有改动，所以没有发送这次调用。", "管理员核对改动后即可继续使用。请把请求 ID 发给管理员。"},
	}
	toolNotCompleted = errorTranslations{
		"en":    {"The tool could not complete the request.", "Check the arguments and try again. If it keeps failing, give the request ID to your administrator."},
		"zh-CN": {"工具没能完成这次请求。", "请检查参数后重试。如果一直失败，请把请求 ID 发给管理员。"},
	}
)

func toolFailureTexts(err error) errorTranslations {
	var paused *pausedSession
	switch {
	case errors.As(err, &paused):
		return errorCatalog[pauseCode]
	case errors.Is(err, mcp.ErrNotReached), errors.Is(err, model.ErrProviderNotReached):
		return toolUnreachable
	case errors.Is(err, mcp.ErrNotOpened):
		return toolNotOpened
	case errors.Is(err, model.ErrAcceptanceUnknown):
		return toolUnanswered
	case errors.Is(err, mcp.ErrRefused):
		return toolRefused
	case errors.Is(err, category.ErrNoVendor):
		return errorCatalog["no_vendor"]
	case errors.Is(err, errLedgerUnavailable), errors.Is(err, access.ErrStoreUnreadable):
		return errorCatalog["ledger_unavailable"]
	case errors.Is(err, quota.ErrMissingExchangeRate):
		return errorCatalog["missing_exchange_rate"]
	}
	return toolNotCompleted
}

func toolText(text errorCopy, locale string) mcp.Result {
	return mcp.TextResult(text.message+localized(errorMessageSeparators, locale)+text.next, true)
}

func memberToolError(err error, show bool, locale string) mcp.Result {
	if advice, ok := searchAdvice(err, locale); ok {
		return toolText(advice, locale)
	}
	var budget *BudgetDetail
	if errors.As(err, &budget) && budget.Paused {
		return toolText(pausedSpending(*budget, locale), locale)
	}
	var invalid badRequestError
	if errors.As(err, &invalid) {
		return mcp.TextResult(string(invalid.hint), true)
	}
	for _, cause := range []error{access.ErrUnauthenticated, access.ErrNotEntitled, access.ErrQuota, access.ErrBudget} {
		if errors.Is(err, cause) {
			if show { // the gateway wrote it, with the amounts and names
				cause = err
			}
			return mcp.TextResult(cause.Error(), true)
		}
	}
	return toolText(localized(toolFailureTexts(err), locale), locale)
}

func withMCPRequestID(res mcp.Result, id string) mcp.Result {
	if !res.IsError || id == "" {
		return res
	}
	at := slices.IndexFunc(res.Content, func(c mcp.Content) bool { return c.Type == "text" })
	if at < 0 { // an image has no place for it
		res.Content = append(res.Content, mcp.Content{Type: "text", Text: "request_id: " + id})
	} else if !strings.Contains(res.Content[at].Text, id) {
		res.Content[at].Text += " (request_id: " + id + ")"
	}
	return res
}

func mcpToolError(ctx context.Context, err error, show bool, id string) mcp.Result {
	return withMCPRequestID(memberToolError(err, show, requestLocale(ctx)), id)
}

var mcpAccountInstructions = map[string]struct{ description, member, service string }{
	"en": {
		description: "[%s] Account setup is required. Call this tool for instructions.",
		member:      "Open %s and add your %s personal access token, then try again.",
		service:     "Service accounts cannot add a personal access token for %s in the console. Contact your administrator.",
	},
	"zh-CN": {
		description: "[%s] 账号尚未配置。请调用此工具查看操作说明。",
		member:      "请打开 %s 添加你的 %s 个人访问令牌，然后重试。",
		service:     "服务账号无法在控制台为 %s 添加个人访问令牌。请联系管理员。",
	},
}

func (pr mcpProvider) accountInstructions(ctx context.Context, m *manifest.Manifest) string {
	text := localized(mcpAccountInstructions, requestLocale(ctx))
	name := firstNonEmptyStr(m.Name, m.ID)
	if p := principalFrom(ctx); p != nil && p.Kind == access.PrincipalKindService {
		return fmt.Sprintf(text.service, name)
	}
	// A self-hosted public URL can end with empty query or fragment delimiters.
	base := strings.TrimRight(pr.g.Cfg.PublicURL, "/?#")
	// The keys page selects a resource by its capability ID.
	link := base + "/keys?open=" + url.QueryEscape("mcp:"+m.ID)
	return fmt.Sprintf(text.member, link, name)
}

func (pr mcpProvider) CallTool(ctx context.Context, name string, args map[string]any) (mcp.Result, error) {
	if name == "" || len(name) > mcp.MaxToolNameBytes {
		return mcp.TextResult("invalid tool name", true), nil
	}
	g, p := pr.g, principalFrom(ctx)
	switch name {
	case "web_search":
		show := g.showProviders()
		var req category.SearchRequest
		remarshal(args, &req)
		r, _ := ctx.Value(mcpRequestKey{}).(*http.Request)
		resp, id, err := g.search(ctx, p, req, r)
		if errors.Is(err, errMCPBillingGroupUnavailable) {
			return mcp.Result{}, err
		}
		if err != nil {
			return mcpToolError(ctx, err, show, id), nil
		}
		var out any = resp
		if !show {
			out = hiddenMCPSearchResponse{Results: resp.Results, Answer: resp.Answer}
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return mcp.Result{Content: []mcp.Content{{Type: "text", Text: string(b)}}, StructuredContent: out}, nil
	case "generate_image":
		show := g.showProviders()
		var req category.ImageRequest
		remarshal(args, &req)
		resp, id, err := g.generate(ctx, p, req)
		if errors.Is(err, errMCPBillingGroupUnavailable) {
			return mcp.Result{}, err
		}
		if err != nil {
			return mcpToolError(ctx, err, show, id), nil
		}
		var out any = resp
		if !show {
			out = hiddenMCPImageResponse{Images: resp.Images}
		}
		b, _ := json.MarshalIndent(out, "", "  ")
		return mcp.Result{Content: []mcp.Content{{Type: "text", Text: string(b)}}, StructuredContent: out}, nil
	case "get_skill":
		return g.callGetSkill(ctx, p, args)
	}
	pluginID, tool, ok := strings.Cut(name, sep)
	m := g.plugin(pluginID)
	if !ok || m == nil || m.Kind != manifest.KindMCP {
		return mcp.TextResult("unknown tool "+name, true), nil
	}
	if tool == "connect" {
		return mcp.TextResult(pr.accountInstructions(ctx, m), false), nil
	}
	ctx, err := withMCPBillingGroup(ctx)
	if err != nil {
		return mcp.Result{}, err
	}
	show := g.showProviders()
	call, err := g.begin(ctx, p, "mcp:"+m.ID)
	if err != nil {
		return mcpToolError(ctx, err, show, callID(call)), nil
	}
	allowed := g.allowedTools(p, m)
	changed, err := g.toolChanged(ctx, pinKey(m.ID, tool))
	if err != nil {
		g.finish(ctx, call, m, "", nil, err)
		return mcpToolError(ctx, err, show, call.RequestID), nil
	}
	if changed {
		err := fmt.Errorf("%w: %s changed its definition upstream and is waiting for an admin to review it", access.ErrNotEntitled, name)
		g.finish(ctx, call, m, "", nil, err)
		locale := requestLocale(ctx)
		return withMCPRequestID(toolText(localized(toolUnderReview, locale), locale), call.RequestID), nil
	}
	if !allowed[tool] {
		err := fmt.Errorf("%w: tool %s on %s", access.ErrNotEntitled, tool, m.ID)
		g.finish(ctx, call, m, "", nil, err)
		return withMCPRequestID(mcp.TextResult(err.Error(), true), call.RequestID), nil
	}
	headers, credKey, err := g.upstreamHeaders(p, m, allowed)
	if err != nil {
		g.finish(ctx, call, m, "", nil, err)
		return withMCPRequestID(mcp.TextResult(pr.accountInstructions(ctx, m), true), call.RequestID), nil
	}
	g.mu.RLock()
	up := g.upstreams[m.ID]
	g.mu.RUnlock()
	res, err := up.CallTool(ctx, credKey, headers, tool, args)
	// Only a call that the tool completed has a quantity and so a price. The
	// text of a tool that reports an error can repeat the arguments, so the
	// record does not keep it.
	failure, usage := err, pricing.Usage{"call": 1}
	if err == nil && res.IsError {
		failure = mcp.ErrToolFailed
	}
	if failure != nil {
		// A failed call has no amount, but one that was sent takes its place in
		// the daily number of calls. Otherwise a tool could be run without end
		// by making it fail.
		if !mcp.NotSent(failure) {
			call.quotaUse = pricing.Quantities(pricing.Price(m, g.Catalog, "", usage))
		}
		usage = nil
	}
	g.finish(ctx, call, m, "", usage, failure)
	if err != nil {
		return mcpToolError(ctx, err, show, call.RequestID), nil
	}
	return withMCPRequestID(res, call.RequestID), nil
}

func remarshal(in any, out any) {
	b, _ := json.Marshal(in)
	_ = json.Unmarshal(b, out)
}

func (g *Gateway) mcpInstructions(ctx context.Context, tools []mcp.Tool) string {
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return "Tollarch: your company's AI capabilities. Tools you may use: " + strings.Join(names, ", ") + "."
}
