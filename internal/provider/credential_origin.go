package provider

import (
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var ErrCredentialOrigin = errors.New("this preset credential is restricted to its official HTTPS origin; select an official endpoint or use a separate credential for this custom endpoint")

// templateLabelPatterns 约束每个占位符只能替换成一个符合对应命名规则的 DNS 标签。
// {workspace} 为单标签资源名；{region}/{location} 允许出现在主机任意标签位置或与固定前后缀拼接；
// {project} 目前只出现在路径中，源匹配只比较主机，定义其形状以保持模板契约完整。
var templateLabelPatterns = map[string]string{
	"workspace": `[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?`,
	"region":    `[a-z]{2}(-[a-z]{1,16}){1,3}-[0-9]{1,2}`,
	"location":  `global|us|eu|[a-z]{2,16}(-[a-z]{2,16}){1,3}[0-9]{1,3}`,
	"project":   `[a-z][a-z0-9-]{4,28}[a-z0-9]`,
}

var templatePlaceholder = regexp.MustCompile(`\{([a-z]+)\}`)

// compileHostTemplate 把注册的主机模板编译为整主机锚定的正则；未知占位符返回 nil（永不匹配，失败关闭）。
func compileHostTemplate(host string) *regexp.Regexp {
	var builder strings.Builder
	builder.WriteString("^")
	last := 0
	for _, match := range templatePlaceholder.FindAllStringSubmatchIndex(host, -1) {
		builder.WriteString(regexp.QuoteMeta(host[last:match[0]]))
		pattern, ok := templateLabelPatterns[host[match[2]:match[3]]]
		if !ok {
			return nil
		}
		builder.WriteString("(?:")
		builder.WriteString(pattern)
		builder.WriteString(")")
		last = match[1]
	}
	builder.WriteString(regexp.QuoteMeta(host[last:]))
	builder.WriteString("$")
	return regexp.MustCompile(builder.String())
}

// hostTemplatePatterns 预编译注册表中所有含占位符的官方主机模板，供源白名单与端点识别共用。
var hostTemplatePatterns = func() map[string]*regexp.Regexp {
	patterns := make(map[string]*regexp.Regexp)
	add := func(endpoint string) {
		raw, ok := strings.CutPrefix(endpoint, "https://")
		if !ok {
			return
		}
		host, _, _ := strings.Cut(raw, "/")
		host = strings.ToLower(host)
		if !strings.Contains(host, "{") {
			return
		}
		if _, seen := patterns[host]; seen {
			return
		}
		patterns[host] = compileHostTemplate(host)
	}
	for _, vendor := range definitions {
		for _, base := range vendor.endpoints {
			add(base)
		}
		for _, deployment := range vendor.Deployments {
			add(deployment.BaseURL)
		}
		add(vendor.CatalogURL)
		for _, region := range vendor.Regions {
			for _, base := range region.Endpoints {
				add(base)
			}
			add(region.catalogURL)
		}
	}
	return patterns
}()

// reservedCredentialEnvName 是无共享环境变量云预设的保留变量名，防止用全局环境变量向任意资源发凭。
func reservedCredentialEnvName(id string) string {
	return "TOLLARCH_CHANNEL_KEY_" + strings.ToUpper(strings.ReplaceAll(id, "-", "_"))
}

// IdentifyEndpoint recognizes a registered supplier by the configured origin.
// An operator-defined relay may serve the same model through a different supplier.
func IdentifyEndpoint(rawURL string) (supplier, catalogID string) {
	if vendor := supplierAt(rawURL); vendor != nil {
		return vendor.ID, vendor.catalogIDFor(rawURL)
	}
	return "", ""
}

func supplierAt(rawURL string) *Definition {
	for i := range definitions {
		vendor := &definitions[i]
		if vendor.CredentialEnv == "" {
			// 不暴露共享环境变量的云预设（azure/bedrock/vertex）按官方 HTTPS 源显式识别，
			// 含 {workspace}/{region}/{location} 等模板主机；未替换的模板本身不是合法源。
			if vendor.matchesOfficialOrigin(rawURL) {
				return vendor
			}
			continue
		}
		registered := vendor.CredentialEnv != "" && CheckCredentialOrigin(vendor.CredentialEnv, rawURL) == nil
		for _, region := range vendor.Regions {
			if region.CredentialEnv == "" || CheckCredentialOrigin(region.CredentialEnv, rawURL) != nil {
				continue
			}
			registered = true
		}
		if registered {
			return vendor
		}
	}
	return nil
}

// catalogIDFor names the price catalog entry that applies to one address.
func (d Definition) catalogIDFor(rawURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	for _, region := range d.Regions {
		if region.catalogID != "" && region.matchesBase(trimmed) {
			return region.catalogID
		}
	}
	for _, region := range d.Regions {
		if region.catalogID != "" && region.catalogURL != "" && matchesHTTPSOrigin(rawURL, region.catalogURL) {
			return region.catalogID
		}
	}
	host, _ := parseHTTPSOriginHost(rawURL)
	applies := d.ID
	for _, list := range d.priceLists {
		if list.origin == "" {
			applies = list.catalogID
		} else if strings.HasPrefix(rawURL, list.origin) || matchesRegisteredHost(list.origin, host) {
			// The prefix covers an address form whose workspace is not filled in yet.
			return list.catalogID
		}
	}
	return applies
}

// CatalogIDs lists the price catalog entries that describe a supplier's models.
// The entry for the address comes first, and only its prices apply there. An
// unregistered ID is returned as it is.
func CatalogIDs(id, baseURL string) []string {
	id = strings.ToLower(strings.TrimSpace(id))
	if id == "" {
		return nil
	}
	supplier, ok := Lookup(id)
	if !ok {
		return []string{id}
	}
	ids := []string{supplier.catalogIDFor(baseURL)}
	for _, list := range supplier.priceLists {
		if !slices.Contains(ids, list.catalogID) {
			ids = append(ids, list.catalogID)
		}
	}
	if !slices.Contains(ids, id) {
		ids = append(ids, id)
	}
	return ids
}

// matchesRegisteredHost compares a lowercase host with the host of a registered
// HTTPS endpoint, which may be a template.
func matchesRegisteredHost(endpoint, host string) bool {
	raw, ok := strings.CutPrefix(endpoint, "https://")
	if !ok || host == "" {
		return false
	}
	registered, _, _ := strings.Cut(raw, "/")
	registered = strings.ToLower(registered)
	pattern := hostTemplatePatterns[registered]
	return registered == host || pattern != nil && pattern.MatchString(host)
}

// Build from the same registry as the portal. Each regional workspace template
// is an individual pattern; it authorizes one DNS label in that region.
var credentialOrigins = func() map[string]map[string]bool {
	origins := make(map[string]map[string]bool, len(definitions))
	register := func(credential, endpoint string) {
		if credential == "" {
			return
		}
		if origins[credential] == nil {
			origins[credential] = make(map[string]bool)
		}
		if raw, ok := strings.CutPrefix(endpoint, "https://"); ok {
			host, _, _ := strings.Cut(raw, "/")
			origins[credential][strings.ToLower(host)] = true
		}
	}
	for _, vendor := range definitions {
		if vendor.CredentialEnv == "" {
			// 保留自然环境变量名并注册为空主机集合，禁止通过全局环境变量向任意云资源发凭。
			origins[reservedCredentialEnvName(vendor.ID)] = map[string]bool{}
		}
		for _, base := range vendor.endpoints {
			register(vendor.CredentialEnv, base)
		}
		for _, deployment := range vendor.Deployments {
			register(deployment.CredentialEnv, deployment.BaseURL)
		}
		register(vendor.CredentialEnv, vendor.CatalogURL)
		for _, region := range vendor.Regions {
			for _, base := range region.Endpoints {
				register(region.CredentialEnv, base)
			}
		}
	}
	return origins
}()

// credentialOriginTemplates 为每个受限凭证收集其注册主机模板的编译结果。
var credentialOriginTemplates = func() map[string][]*regexp.Regexp {
	templates := make(map[string][]*regexp.Regexp)
	for credential, hosts := range credentialOrigins {
		for host := range hosts {
			if pattern := hostTemplatePatterns[host]; pattern != nil {
				templates[credential] = append(templates[credential], pattern)
			}
		}
	}
	return templates
}()

// CheckCredentialOrigin leaves operator-defined channel credentials available
// for custom providers. Built-in credential references only work at their own
// registered HTTPS origins, with the default HTTPS port.
func CheckCredentialOrigin(credential, rawURL string) error {
	hosts, reserved := credentialOrigins[credential]
	if !reserved {
		return nil
	}
	host, ok := parseHTTPSOriginHost(rawURL)
	if !ok {
		return ErrCredentialOrigin
	}
	if hosts[host] {
		return nil
	}
	for _, pattern := range credentialOriginTemplates[credential] {
		if pattern.MatchString(host) {
			return nil
		}
	}
	return ErrCredentialOrigin
}

// parseHTTPSOriginHost 校验 rawURL 为无用户信息、纯 ASCII 且仅使用默认 443 端口的 HTTPS 源，并返回小写主机名。
func parseHTTPSOriginHost(rawURL string) (string, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return "", false
	}
	for _, char := range u.Host {
		if char > 127 {
			return "", false
		}
	}
	host := strings.ToLower(u.Hostname())
	authority := strings.ToLower(u.Host)
	if authority != host && authority != host+":443" {
		return "", false
	}
	return host, true
}

// matchesOfficialOrigin 判断地址是否落在该预设注册的官方 HTTPS 源上（含模板主机）。
// 只比较 scheme/host/port；路径中的 {project} 等占位符不影响源归属。
func (d Definition) matchesOfficialOrigin(rawURL string) bool {
	host, ok := parseHTTPSOriginHost(rawURL)
	if !ok {
		return false
	}
	matches := func(endpoint string) bool { return matchesRegisteredHost(endpoint, host) }
	for _, base := range d.endpoints {
		if matches(base) {
			return true
		}
	}
	for _, region := range d.Regions {
		for _, base := range region.Endpoints {
			if matches(base) {
				return true
			}
		}
	}
	for _, deployment := range d.Deployments {
		if matches(deployment.BaseURL) {
			return true
		}
	}
	return false
}

// IsOfficialHost reports whether rawURL belongs to the preset's registered
// official HTTPS origins, template hosts included. Unknown presets fail closed.
func IsOfficialHost(id, rawURL string) bool {
	vendor, ok := Lookup(id)
	return ok && vendor.matchesOfficialOrigin(rawURL)
}

func matchesHTTPSOrigin(baseURL, catalogURL string) bool {
	base, baseErr := url.Parse(baseURL)
	catalog, catalogErr := url.Parse(catalogURL)
	return baseErr == nil && catalogErr == nil && base.Scheme == "https" && catalog.Scheme == "https" &&
		base.Hostname() != "" && strings.EqualFold(base.Hostname(), catalog.Hostname()) &&
		(base.Port() == "" || base.Port() == "443") && (catalog.Port() == "" || catalog.Port() == "443") &&
		base.User == nil && catalog.User == nil
}
