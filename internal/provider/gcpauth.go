package provider

// 官方文档，核实于 2026-12-10：
// https://docs.cloud.google.com/vertex-ai/generative-ai/docs/migrate/openai/examples
// https://developers.google.com/identity/protocols/oauth2/service-account
// 服务账号 JSON 经 JWT RS256 assertion 向固定官方源 https://oauth2.googleapis.com/token
// 换取 OAuth access token（scope cloud-platform），按 expires_in 缓存并提前刷新。
// 仅使用标准库；token 请求本身经 Transport（即 egress 收口点）出站，沿用同一代理 profile。
// assertion 与 access token 都不得进入日志、错误文本或任何持久化存储。

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/manifest"
)

const (
	gcpOAuthTokenURL       = "https://oauth2.googleapis.com/token"
	gcpCloudPlatformScope  = "https://www.googleapis.com/auth/cloud-platform"
	gcpAssertionLifetime   = time.Hour
	maxGCPTokenBytes       = 1 << 20
	maxGCPAccessTokenLen   = 4096
	gcpTokenRequestTimeout = 15 * time.Second
)

// gcpTokenRefreshMargin 让缓存提前于实际过期刷新，避免边界时刻携带过期 token 出站。
var gcpTokenRefreshMargin = 60 * time.Second

var (
	ErrServiceAccountCredential = errors.New("the stored Google service account credential is invalid")
	ErrServiceAccountToken      = errors.New("could not obtain a Google access token for the stored service account")
)

type serviceAccountKey struct {
	Type         string `json:"type"`
	ProjectID    string `json:"project_id"`
	PrivateKeyID string `json:"private_key_id"`
	PrivateKey   string `json:"private_key"`
	ClientEmail  string `json:"client_email"`
	TokenURI     string `json:"token_uri"`
}

// IsServiceAccountJSON 判断凭证是否为可解析的 GCP 服务账号 JSON（不校验密钥内容）。
func IsServiceAccountJSON(credential string) bool {
	trimmed := strings.TrimSpace(credential)
	if !strings.HasPrefix(trimmed, "{") {
		return false
	}
	var sa serviceAccountKey
	if json.Unmarshal([]byte(trimmed), &sa) != nil {
		return false
	}
	return sa.Type == "service_account" && sa.ClientEmail != "" && sa.PrivateKey != ""
}

// parseServiceAccountKey 严格解析并校验 RSA 私钥；任何失败都返回固定错误，不回显凭证内容。
func parseServiceAccountKey(credential string) (*serviceAccountKey, *rsa.PrivateKey, error) {
	trimmed := strings.TrimSpace(credential)
	var sa serviceAccountKey
	if !strings.HasPrefix(trimmed, "{") || json.Unmarshal([]byte(trimmed), &sa) != nil ||
		sa.Type != "service_account" || sa.ClientEmail == "" || sa.PrivateKey == "" {
		return nil, nil, ErrServiceAccountCredential
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, nil, ErrServiceAccountCredential
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rsaKey, ok := key.(*rsa.PrivateKey); ok {
			return &sa, rsaKey, nil
		}
		return nil, nil, ErrServiceAccountCredential
	}
	rsaKey, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, nil, ErrServiceAccountCredential
	}
	return &sa, rsaKey, nil
}

type gcpTokenEntry struct {
	token  string
	expiry time.Time
}

var gcpTokenCache = struct {
	sync.Mutex
	entries map[string]gcpTokenEntry
}{entries: make(map[string]gcpTokenEntry)}

type gcpTokenFlight struct {
	done  chan struct{}
	token string
	err   error
}

var gcpTokenFlights = struct {
	sync.Mutex
	calls map[string]*gcpTokenFlight
}{calls: make(map[string]*gcpTokenFlight)}

// ServiceAccountToken 返回缓存的 OAuth access token；缓存未命中或已到期时，
// 用服务账号 JSON 签出 JWT assertion 并经 do（egress 收口点）向官方 token 端点换取。
// channel 只用于继承出站代理 profile；token 请求不携带任何上游鉴权头。
func ServiceAccountToken(ctx context.Context, credential string, channel *manifest.Manifest, do Transport) (string, error) {
	sa, key, err := parseServiceAccountKey(credential)
	if err != nil {
		return "", err
	}
	if do == nil {
		return "", ErrServiceAccountToken
	}
	cacheKey := sha256.Sum256([]byte(strings.TrimSpace(credential)))
	cacheID := hex.EncodeToString(cacheKey[:])

	gcpTokenCache.Lock()
	entry, cached := gcpTokenCache.entries[cacheID]
	gcpTokenCache.Unlock()
	if cached && entry.token != "" && time.Now().Before(entry.expiry) {
		return entry.token, nil
	}

	gcpTokenFlights.Lock()
	if flight, running := gcpTokenFlights.calls[cacheID]; running {
		gcpTokenFlights.Unlock()
		select {
		case <-flight.done:
			return flight.token, flight.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	flight := &gcpTokenFlight{done: make(chan struct{})}
	gcpTokenFlights.calls[cacheID] = flight
	gcpTokenFlights.Unlock()

	token, entry, exchangeErr := exchangeGCPAccessToken(ctx, sa, key, channel, do)
	flight.token, flight.err = token, exchangeErr
	if exchangeErr == nil {
		gcpTokenCache.Lock()
		gcpTokenCache.entries[cacheID] = entry
		gcpTokenCache.Unlock()
	}
	gcpTokenFlights.Lock()
	delete(gcpTokenFlights.calls, cacheID)
	gcpTokenFlights.Unlock()
	close(flight.done)
	return flight.token, flight.err
}

func exchangeGCPAccessToken(ctx context.Context, sa *serviceAccountKey, key *rsa.PrivateKey, channel *manifest.Manifest, do Transport) (string, gcpTokenEntry, error) {
	assertion, err := signGCPAssertion(sa, key)
	if err != nil {
		return "", gcpTokenEntry{}, err
	}
	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	reqCtx, cancel := context.WithTimeout(ctx, gcpTokenRequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, gcpOAuthTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", gcpTokenEntry{}, ErrServiceAccountToken
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	tokenChannel := &manifest.Manifest{ID: "gcp-oauth-token"}
	if channel != nil {
		tokenChannel.ProxyProfile = channel.ProxyProfile
		tokenChannel.ProxyURL = channel.ProxyURL
	}
	resp, err := do(tokenChannel, req)
	if err != nil {
		return "", gcpTokenEntry{}, ErrServiceAccountToken
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return "", gcpTokenEntry{}, ErrServiceAccountToken
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxGCPTokenBytes+1))
	if err != nil || len(raw) > maxGCPTokenBytes {
		return "", gcpTokenEntry{}, ErrServiceAccountToken
	}
	var token struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if json.Unmarshal(raw, &token) != nil || token.AccessToken == "" ||
		len(token.AccessToken) > maxGCPAccessTokenLen ||
		strings.ContainsFunc(token.AccessToken, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) ||
		!strings.EqualFold(token.TokenType, "Bearer") || token.ExpiresIn <= 0 {
		return "", gcpTokenEntry{}, ErrServiceAccountToken
	}
	expiry := time.Now().Add(time.Duration(token.ExpiresIn) * time.Second).Add(-gcpTokenRefreshMargin)
	return token.AccessToken, gcpTokenEntry{token: token.AccessToken, expiry: expiry}, nil
}

// signGCPAssertion 生成并签名 JWT（RS256）。aud 固定为官方 token 端点，
// 忽略 JSON 中的 token_uri，防止把 assertion 发往任意地址。
func signGCPAssertion(sa *serviceAccountKey, key *rsa.PrivateKey) (string, error) {
	now := time.Now()
	header := map[string]string{"alg": "RS256", "typ": "JWT"}
	if sa.PrivateKeyID != "" {
		header["kid"] = sa.PrivateKeyID
	}
	claims := map[string]any{
		"iss":   sa.ClientEmail,
		"scope": gcpCloudPlatformScope,
		"aud":   gcpOAuthTokenURL,
		"iat":   now.Unix(),
		"exp":   now.Add(gcpAssertionLifetime).Unix(),
	}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", ErrServiceAccountCredential
	}
	claimsJSON, err := json.Marshal(claims)
	if err != nil {
		return "", ErrServiceAccountCredential
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		return "", ErrServiceAccountCredential
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}
