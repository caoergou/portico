package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode"
)

const (
	maxProberSubRequestsAuth   = 2
	maxProberSubRequestsUnauth = 4
	maxProberResponseBytes     = 512 << 10      // 512 KiB per prober sub-response
	maxSuggestedMicrosPer1M    = 10_000_000_000 // $10,000 / 1M tokens upper bound
	maxSaneTokenLimit          = 100_000_000    // 100M tokens upper bound
	maxDiscoveredDisplayRunes  = 128            // display_name rune cap
	maxDiscoveredModalities    = 16             // modality list cap
)

var (
	errProberBudgetExceeded = errors.New("prober sub-request budget exceeded")
	errProberPathViolation  = errors.New("prober path outside configured boundary")
	errProberAuthForbidden  = errors.New("prober operation forbidden when credential is present")
)

// ProberAuthPolicy declares whether a scoped sub-request may attach the
// configured endpoint credential.
type ProberAuthPolicy int

const (
	ProberAuthNone ProberAuthPolicy = iota
	ProberAuthScoped
)

// ProberSandbox is a capability-restricted HTTP execution host for RelayDialectProber
// implementations. It makes path-prefix credential escape, public-endpoint secret
// leakage, unbounded request amplification, and oversized responses structurally
// impossible regardless of individual prober logic.
type ProberSandbox struct {
	q         directoryQuery
	maxCalls  int
	usedCalls int
}

func newProberSandbox(q directoryQuery) *ProberSandbox {
	budget := maxProberSubRequestsUnauth
	if q.key != "" {
		budget = maxProberSubRequestsAuth
	}
	return &ProberSandbox{
		q:        q,
		maxCalls: budget,
	}
}

// HasCredential reports whether the active discovery query carries an API key.
func (s *ProberSandbox) HasCredential() bool {
	return s != nil && s.q.key != ""
}

func (s *ProberSandbox) consumeBudget() error {
	if s == nil || s.usedCalls >= s.maxCalls {
		return errProberBudgetExceeded
	}
	s.usedCalls++
	return nil
}

// GetScoped performs a GET strictly within the configured base_url / models directory
// path prefix. Any attempt to traverse upward (".."), jump to root ("/..."), or
// switch scheme/host/port is rejected before consuming transport.
func (s *ProberSandbox) GetScoped(ctx context.Context, relPath string, auth ProberAuthPolicy) ([]byte, http.Header, error) {
	rel := strings.TrimSpace(relPath)
	if rel == "" || strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") ||
		strings.ContainsAny(rel, "?#") || strings.Contains(rel, "://") {
		return nil, nil, errProberPathViolation
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return nil, nil, errProberPathViolation
		}
	}

	baseU, err := url.Parse(strings.TrimSpace(s.q.url))
	if err != nil || (baseU.Scheme != "http" && baseU.Scheme != "https") || baseU.Host == "" || baseU.User != nil {
		return nil, nil, errProberPathViolation
	}
	baseDir := strings.TrimSuffix(baseU.Path, "/models")
	baseDir = strings.TrimRight(baseDir, "/")

	cleaned := path.Clean(baseDir + "/" + rel)
	requiredPrefix := baseDir + "/"
	if baseDir == "" {
		requiredPrefix = "/"
	}
	if !strings.HasPrefix(cleaned, requiredPrefix) {
		return nil, nil, errProberPathViolation
	}

	if err := s.consumeBudget(); err != nil {
		return nil, nil, err
	}

	target := &url.URL{
		Scheme: baseU.Scheme,
		Host:   baseU.Host,
		Path:   cleaned,
	}
	hdr := http.Header{}
	if auth == ProberAuthScoped && s.q.key != "" {
		switch s.q.supplier.CatalogAuth {
		case "anthropic":
			hdr = s.q.keyHeader("x-api-key", "")
			hdr.Set("anthropic-version", "2023-06-01")
		case "api-key":
			hdr = s.q.keyHeader("api-key", "")
		default:
			hdr = s.q.keyHeader("Authorization", "Bearer ")
		}
	}
	return s.doBounded(ctx, http.MethodGet, target.String(), hdr, nil)
}

// GetPublicOrigin performs an unauthenticated GET against an origin-root path
// (e.g. "/api/pricing"). Credentials are NEVER attached.
func (s *ProberSandbox) GetPublicOrigin(ctx context.Context, rootPath string) ([]byte, http.Header, error) {
	p := strings.TrimSpace(rootPath)
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "\\") || strings.ContainsAny(p, "?#") {
		return nil, nil, errProberPathViolation
	}
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if seg == "." || seg == ".." {
			return nil, nil, errProberPathViolation
		}
	}
	origin, ok := endpointOriginRoot(s.q.url)
	if !ok {
		return nil, nil, errProberPathViolation
	}
	if err := s.consumeBudget(); err != nil {
		return nil, nil, err
	}
	return s.doBounded(ctx, http.MethodGet, origin+path.Clean(p), http.Header{}, nil)
}

// PostLocalUnauthJSON performs an unauthenticated JSON POST against an origin-root
// path ONLY when no credential was supplied (e.g. local Ollama /api/show). If the
// query carries any credential, this method fails closed with zero network calls.
func (s *ProberSandbox) PostLocalUnauthJSON(ctx context.Context, rootPath string, payload any) ([]byte, http.Header, error) {
	if s.HasCredential() {
		return nil, nil, errProberAuthForbidden
	}
	p := strings.TrimSpace(rootPath)
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "\\") || strings.ContainsAny(p, "?#") {
		return nil, nil, errProberPathViolation
	}
	for _, seg := range strings.Split(strings.TrimPrefix(p, "/"), "/") {
		if seg == "." || seg == ".." {
			return nil, nil, errProberPathViolation
		}
	}
	origin, ok := endpointOriginRoot(s.q.url)
	if !ok {
		return nil, nil, errProberPathViolation
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	if err := s.consumeBudget(); err != nil {
		return nil, nil, err
	}
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/json")
	return s.doBounded(ctx, http.MethodPost, origin+path.Clean(p), hdr, bytes.NewReader(bodyBytes))
}

func (s *ProberSandbox) doBounded(ctx context.Context, method, targetURL string, hdr http.Header, body io.Reader) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return nil, nil, err
	}
	for k, vals := range hdr {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.q.do(s.q.channel, req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.Header, errors.New("non-200 prober response")
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxProberResponseBytes+1))
	if err != nil || len(raw) > maxProberResponseBytes {
		return nil, resp.Header, errors.New("prober response exceeded size limit")
	}
	return raw, resp.Header, nil
}

// safeMicrosPer1M converts a floating-point microdollars-per-1M-tokens figure
// into a bounded int64 pointer, rejecting NaN, Inf, negatives, and values above
// maxSuggestedMicrosPer1M ($10,000 / 1M tokens) so int64 overflow is impossible.
func safeMicrosPer1M(microsFloat float64) *int64 {
	if math.IsNaN(microsFloat) || math.IsInf(microsFloat, 0) || microsFloat < 0 {
		return nil
	}
	rounded := math.Round(microsFloat)
	if rounded < 0 || rounded > float64(maxSuggestedMicrosPer1M) {
		return nil
	}
	v := int64(rounded)
	return &v
}

func sanitizeDiscoveredDisplayName(raw string) string {
	var b strings.Builder
	lastSpace := false
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !lastSpace && b.Len() > 0 {
				b.WriteByte(' ')
				lastSpace = true
				count++
			}
		} else {
			b.WriteRune(r)
			lastSpace = false
			count++
		}
		if count >= maxDiscoveredDisplayRunes {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeDiscoveredModelType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "chat", "decision", "embedding", "rerank", "image", "audio":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return ""
	}
}

func sanitizeModalitySlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	var out []string
	for _, raw := range in {
		if len(out) >= maxDiscoveredModalities {
			break
		}
		v := strings.ToLower(strings.TrimSpace(raw))
		if v == "" || len(v) > 32 {
			continue
		}
		valid := true
		for _, r := range v {
			if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
				valid = false
				break
			}
		}
		if valid {
			out = append(out, v)
		}
	}
	return out
}

// SanitizeDiscoveredCard clamps and scrubs untrusted model metadata discovered
// from upstream /models or relay dialect endpoints.
func SanitizeDiscoveredCard(c ModelCard) (ModelCard, bool) {
	c.Name = sanitizeDiscoveredDisplayName(c.Name)
	c.ModelType = sanitizeDiscoveredModelType(c.ModelType)
	if c.Context < 0 || c.Context > maxSaneTokenLimit {
		c.Context = 0
	}
	if c.MaxInput < 0 || c.MaxInput > maxSaneTokenLimit {
		c.MaxInput = 0
	}
	if c.MaxOutput < 0 || c.MaxOutput > maxSaneTokenLimit {
		c.MaxOutput = 0
	}
	c.InputModalities = sanitizeModalitySlice(c.InputModalities)
	c.OutputModalities = sanitizeModalitySlice(c.OutputModalities)
	c.EndpointTypes = sanitizeModalitySlice(c.EndpointTypes)

	if c.SuggestedInputMicrosPer1M != nil || c.SuggestedOutputMicrosPer1M != nil {
		inOK := c.SuggestedInputMicrosPer1M != nil && *c.SuggestedInputMicrosPer1M >= 0 && *c.SuggestedInputMicrosPer1M <= maxSuggestedMicrosPer1M
		outOK := c.SuggestedOutputMicrosPer1M != nil && *c.SuggestedOutputMicrosPer1M >= 0 && *c.SuggestedOutputMicrosPer1M <= maxSuggestedMicrosPer1M
		if !inOK || !outOK {
			c.SuggestedInputMicrosPer1M = nil
			c.SuggestedOutputMicrosPer1M = nil
			c.SuggestedRateSource = ""
		}
	} else {
		c.SuggestedRateSource = ""
	}

	hasAny := c.Name != "" || c.ModelType != "" || c.Context > 0 || c.MaxInput > 0 || c.MaxOutput > 0 ||
		c.Reasoning != nil || c.ToolCall != nil || c.StructuredOutput != nil ||
		len(c.InputModalities) > 0 || len(c.OutputModalities) > 0 || len(c.EndpointTypes) > 0 ||
		c.SuggestedInputMicrosPer1M != nil
	return c, hasAny
}
